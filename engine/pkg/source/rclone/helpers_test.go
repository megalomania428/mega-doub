// cspell:ignore configmap fserrors rcat rclonex

package rclone

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/filter"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/fs/operations"

	"github.com/megalomania428/mega-doub/engine/pkg/rclonex"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/retry"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// flakyBackend is a test backend over local: its option mode fails the opening of the
// root or of its objects, its option refresh puts refreshedToken in the section.
const flakyBackend = "flaky"

// The modes of the backend flaky. The first Fs of a root is the one of the first attempt
// of a run: every attempt opens its own Fs.
const (
	modeFirst      = "first"       // the objects of the first Fs of the root fail to open
	modeFatalFirst = "fatal-first" // the same with a fatal error of rclone
	modeAlways     = "always"      // the objects always fail to open
	modeMissing    = "missing"     // NewFs fails with fs.ErrorDirNotFound
)

// refreshedToken is the token that the option refresh puts in the section.
const refreshedToken = `{"access_token":"refreshed","token_type":"Bearer"}`

// flakyOpens counts the Fs of the backend flaky by root, flakyTokens keeps the tokens
// that they got in the section.
var (
	flakyMu     sync.Mutex
	flakyOpens  = map[string]int{}
	flakyTokens = map[string][]string{}
)

func init() {
	local, err := fs.Find("local")
	if err != nil {
		panic(err)
	}
	fs.Register(&fs.RegInfo{
		Name:        flakyBackend,
		Description: "A backend of the tests over local",
		Overview:    local.Overview,
		NewFs:       newFlakyFs,
		Options: fs.Options{
			{Name: "mode", Help: "How the objects fail."},
			{Name: "word", Help: "A word of the errors of the objects."},
			{Name: "token", Help: "The OAuth token."},
			{Name: "refresh", Help: "Whether NewFs refreshes the token."},
		},
	})
}

// newFlakyFs opens the local directory root as the backend flaky.
func newFlakyFs(ctx context.Context, name, root string,
	m configmap.Mapper) (fs.Fs, error) {
	mode, _ := m.Get("mode")
	word, _ := m.Get("word")
	if mode == modeMissing {
		return nil, fs.ErrorDirNotFound
	}
	inner, err := fs.NewFs(ctx, root)
	if err != nil {
		return nil, err
	}
	token, _ := m.Get("token")
	flakyMu.Lock()
	flakyOpens[root]++
	n := flakyOpens[root]
	flakyTokens[root] = append(flakyTokens[root], token)
	flakyMu.Unlock()
	if refresh, _ := m.Get("refresh"); refresh == "true" {
		m.Set("token", refreshedToken)
	}
	f := &flakyFs{Fs: inner, name: name, mode: mode, word: word, first: n == 1}
	return f, nil
}

// flakyFs is an Fs of the backend flaky; its objects are flakyObject.
type flakyFs struct {
	fs.Fs
	name  string
	mode  string
	word  string
	first bool
}

// Name returns the name of the section, so that rclone never copies between it and the
// local destination on the server side.
func (f *flakyFs) Name() string {
	return f.name
}

// Features returns the features of local without the listings other than List.
func (f *flakyFs) Features() *fs.Features {
	features := *f.Fs.Features()
	features.ListR, features.ListP = nil, nil
	return &features
}

// List lists dir of local with its objects wrapped.
func (f *flakyFs) List(ctx context.Context, dir string) (fs.DirEntries, error) {
	entries, err := f.Fs.List(ctx, dir)
	for i, e := range entries {
		if o, ok := e.(fs.Object); ok {
			entries[i] = &flakyObject{Object: o, f: f}
		}
	}
	return entries, err
}

// NewObject returns the wrapped object of local.
func (f *flakyFs) NewObject(ctx context.Context, remote string) (fs.Object, error) {
	o, err := f.Fs.NewObject(ctx, remote)
	if err != nil {
		return nil, err
	}
	return &flakyObject{Object: o, f: f}, nil
}

// flakyObject is an object of local whose Open fails by the mode of its Fs with the error
// "boom <word>".
type flakyObject struct {
	fs.Object
	f *flakyFs
}

// Fs returns the Fs of the backend flaky.
func (o *flakyObject) Fs() fs.Info {
	return o.f
}

// Open opens the object or fails by the mode.
func (o *flakyObject) Open(ctx context.Context, options ...fs.OpenOption) (io.ReadCloser,
	error) {
	err := errors.New("boom " + o.f.word)
	switch {
	case o.f.mode == modeAlways, o.f.mode == modeFirst && o.f.first:
		return nil, err
	case o.f.mode == modeFatalFirst && o.f.first:
		return nil, fserrors.FatalError(err)
	}
	return o.Object.Open(ctx, options...)
}

// brokenFs is a local copy whose root listing fails with listErr, or, with counted,
// counts it and lists nothing as local does on a denied directory; NewObject fails with
// objectErr.
type brokenFs struct {
	fs.Fs
	listErr   error
	counted   bool
	objectErr error
}

// Features returns the features of local without the listings other than List.
func (f *brokenFs) Features() *fs.Features {
	features := *f.Fs.Features()
	features.ListR, features.ListP = nil, nil
	return &features
}

// List lists dir of local or fails on the root.
func (f *brokenFs) List(ctx context.Context, dir string) (fs.DirEntries, error) {
	if dir != "" || f.listErr == nil {
		return f.Fs.List(ctx, dir)
	}
	if f.counted {
		_ = fs.CountError(ctx, f.listErr)
		return nil, nil
	}
	return nil, f.listErr
}

// NewObject returns the object of local or fails.
func (f *brokenFs) NewObject(ctx context.Context, remote string) (fs.Object, error) {
	if f.objectErr != nil {
		return nil, f.objectErr
	}
	return f.Fs.NewObject(ctx, remote)
}

// lateFs is a local source whose first filtered root listing is empty, as if its files
// came after it; the other listings return them. It offers List and the ListR or ListP
// of its route.
type lateFs struct {
	fs.Fs
	route  string
	listed atomic.Bool
}

// Features returns the features of local with the listings of the route only.
func (f *lateFs) Features() *fs.Features {
	features := *f.Fs.Features()
	features.ListR, features.ListP = nil, nil
	switch f.route {
	case "ListR":
		features.ListR = f.ListR
	case "ListP":
		features.ListP = f.ListP
	}
	return &features
}

// late reports whether this is the first filtered listing of the root.
func (f *lateFs) late(ctx context.Context, dir string) bool {
	return dir == "" && filter.GetUseFilter(ctx) && !f.listed.Swap(true)
}

// List lists dir of local; the first filtered listing of the root is empty.
func (f *lateFs) List(ctx context.Context, dir string) (fs.DirEntries, error) {
	if f.late(ctx, dir) {
		return nil, nil
	}
	return f.Fs.List(ctx, dir)
}

// ListP lists dir of local in one tranche; the first filtered listing of the root has
// none.
func (f *lateFs) ListP(ctx context.Context, dir string,
	callback fs.ListRCallback) error {
	if f.late(ctx, dir) {
		return nil
	}
	entries, err := f.Fs.List(ctx, dir)
	if err != nil {
		return err
	}
	return callback(entries)
}

// ListR lists dir of local and its subdirectories; the first filtered listing of the
// root has none.
func (f *lateFs) ListR(ctx context.Context, dir string,
	callback fs.ListRCallback) error {
	if f.late(ctx, dir) {
		return nil
	}
	entries, err := f.Fs.List(ctx, dir)
	if err != nil {
		return err
	}
	if err := callback(entries); err != nil {
		return err
	}
	for _, entry := range entries {
		if d, ok := entry.(fs.Directory); ok {
			if err := f.ListR(ctx, d.Remote(), callback); err != nil {
				return err
			}
		}
	}
	return nil
}

// logRecord is a record that logRecorder keeps, with the attributes of the logger.
type logRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

// logRecorder keeps the records of every level; it is safe for concurrent use.
type logRecorder struct {
	mu   sync.Mutex
	kept []logRecord
}

// recordHandler is the slog.Handler of a logRecorder with the attributes of With.
type recordHandler struct {
	r     *logRecorder
	attrs []slog.Attr
}

func (h recordHandler) Enabled(context.Context, slog.Level) bool {
	return true
}

func (h recordHandler) Handle(_ context.Context, rec slog.Record) error {
	attrs := map[string]any{}
	for _, a := range h.attrs {
		attrs[a.Key] = a.Value.Any()
	}
	rec.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	kept := logRecord{level: rec.Level, msg: rec.Message, attrs: attrs}
	h.r.kept = append(h.r.kept, kept)
	return nil
}

func (h recordHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return recordHandler{r: h.r, attrs: append(slices.Clone(h.attrs), attrs...)}
}

func (h recordHandler) WithGroup(string) slog.Handler {
	return h
}

// records returns the kept records with the msg.
func (r *logRecorder) records(msg string) []logRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []logRecord
	for _, rec := range r.kept {
		if rec.msg == msg {
			found = append(found, rec)
		}
	}
	return found
}

// fileToken returns the token of the token file of rcloneremote, which keeps the value
// of the section as a JSON string in its field token, "" for another content.
func fileToken(data []byte) string {
	var file struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(data, &file) != nil {
		return ""
	}
	return file.Token
}

// tokensOf returns the tokens that the Fs of the backend flaky of root got in turn.
func tokensOf(root string) []string {
	flakyMu.Lock()
	defer flakyMu.Unlock()
	return slices.Clone(flakyTokens[root])
}

// index returns the position of the first kept record with the msg, -1 without it.
func (r *logRecorder) index(msg string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, rec := range r.kept {
		if rec.msg == msg {
			return i
		}
	}
	return -1
}

// testResolver resolves the test references from the map.
type testResolver map[secret.Ref]string

func (m testResolver) Resolve(_ context.Context, ref secret.Ref) (secret.Value, error) {
	value, ok := m[ref]
	if !ok {
		return secret.Value{}, errors.New("unknown reference")
	}
	return secret.NewValue(value), nil
}

// fastRetry keeps the retries of a test within the budget of 20 ms: four attempts with
// pauses of 5 ms. Every field is set: go-lib-ci replaces a backoff value of 0 or below
// with a default of seconds.
func fastRetry() retry.Options {
	return retry.Options{MaxRetriesTime: 20 * time.Millisecond,
		BackoffInitial: 5 * time.Millisecond, BackoffStep: 5 * time.Millisecond,
		BackoffStepAttempts: 3, BackoffCap: 10 * time.Millisecond}
}

// newRuntime returns the runtime of a test run of the source s of the target t: the
// logger writes to rec, the secrets resolve from the map, the retries are fast and the
// state directory is new.
func newRuntime(t *testing.T, rec *logRecorder,
	secrets map[secret.Ref]string) *source.Runtime {
	t.Helper()
	logger := slog.New(recordHandler{r: rec}).With(logging.KeyTarget, "t",
		logging.KeySource, "s")
	return &source.Runtime{Log: logger, Target: config.TargetSettings{Name: "t",
		Transport: "local"}, Secrets: testResolver(secrets), Retry: fastRetry(),
		StateDir: filepath.Join(t.TempDir(), "state")}
}

// testSource returns the source s of the configuration c.
func testSource(c Config) *Source {
	c.SourceBase = config.SourceBase{Type: Type, ID: "s"}
	return newSource(c)
}

// putFiles writes the files by their slash-separated paths under dir with the content.
func putFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// filesOf returns the regular files under dir by their slash-separated paths with the
// content.
func filesOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// dirsOf returns the directories under dir by their slash-separated paths, sorted.
func dirsOf(t *testing.T, dir string) []string {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() || path == dir {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		dirs = append(dirs, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

// mkdirs makes the directories.
func mkdirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// memoryBucket returns a memory bucket of the test that holds only other/x.txt, so its
// other prefixes are empty. The backend keeps buckets per process, hence the unique name
// for -count.
func memoryBucket(t *testing.T) string {
	t.Helper()
	bucket := "rclone-" + strings.ToLower(filepath.Base(filepath.Dir(t.TempDir())))
	s, err := rclonex.Open(context.Background())
	if err != nil {
		t.Fatalf("rclonex.Open() error = %v", err)
	}
	defer func() { _ = s.Close() }()
	ctx := s.Context()
	f, err := fs.NewFs(ctx, ":memory:"+bucket)
	if err != nil {
		t.Fatalf("NewFs(:memory:%s) error = %v", bucket, err)
	}
	body := io.NopCloser(strings.NewReader("x"))
	_, err = operations.RcatSize(ctx, f, "other/x.txt", body, 1, time.Now(), nil)
	if err != nil {
		t.Fatalf("RcatSize(other/x.txt) error = %v", err)
	}
	return bucket
}
