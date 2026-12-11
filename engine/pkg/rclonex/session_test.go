// cspell:ignore bwlimit debugf fdst fsrc infof inplace rcat rclonesync rclonex tpslimit

package rclonex

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/filter"
	"github.com/rclone/rclone/fs/operations"
	rclonesync "github.com/rclone/rclone/fs/sync"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/mask"
)

func TestOpen(t *testing.T) {
	type args struct {
		flags map[string]string
	}
	tests := []struct {
		name          string
		args          args
		wantTransfers int
		wantRetries   int
		wantErr       string
	}{
		{name: "no flags"},
		{
			name: "flags",
			args: args{flags: map[string]string{
				"transfers": "7", "low_level_retries": "3", "inplace": "true",
				"partial_suffix": ".fake",
			}},
			wantTransfers: 7,
			wantRetries:   3,
		},
		{
			name: "flags of the package",
			args: args{flags: map[string]string{
				"log_level": "ERROR", "max_stats_groups": "1", "low_level_retries": "0",
			}},
			wantRetries: 1,
		},
		{
			name: "limits are skipped",
			args: args{flags: map[string]string{
				"bwlimit": "1k", "tpslimit": "1", "tpslimit_burst": "2",
			}},
		},
		{
			name:    "wrong value",
			args:    args{flags: map[string]string{"transfers": "fake-a"}},
			wantErr: `"transfers"`,
		},
		{
			name:    "unknown flag",
			args:    args{flags: map[string]string{"fake_option": "1"}},
			wantErr: `unknown rclone flag "fake_option"`,
		},
		{
			name:    "filter option",
			args:    args{flags: map[string]string{"min_size": "1k"}},
			wantErr: `rclone flag "min_size" is a filter option`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, logger := newRecorder(slog.LevelInfo)
			s, err := Open(context.Background(), WithSessionLogger(logger),
				WithFlags(tt.args.flags))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("Open() error = %v, want one with %s", err, tt.wantErr)
				}
				if s != nil {
					_ = s.Close()
				}
				return
			}
			if err != nil {
				t.Fatalf("Open() error = %v", err)
			}
			defer func() { _ = s.Close() }()
			global := fs.GetConfig(context.Background())
			want, wantRetries := tt.wantTransfers, tt.wantRetries
			if want == 0 {
				want = global.Transfers
			}
			if wantRetries == 0 {
				wantRetries = global.LowLevelRetries
			}
			ci := fs.GetConfig(s.Context())
			if ci == global {
				t.Fatal("the config of the session is the global one")
			}
			if ci.Transfers != want || ci.PartialSuffix != partialSuffix || ci.Inplace ||
				ci.LogLevel != fs.LogLevelNotice {
				t.Errorf("config: transfers %d, partial_suffix %q, inplace %v, log level %v, "+
					"want %d, %q, false, %v", ci.Transfers, ci.PartialSuffix, ci.Inplace,
					ci.LogLevel, want, partialSuffix, fs.LogLevelNotice)
			}
			if ci.MaxStatsGroups != global.MaxStatsGroups || ci.LowLevelRetries != wantRetries {
				t.Errorf("config: max_stats_groups %d, low_level_retries %d, want %d, %d",
					ci.MaxStatsGroups, ci.LowLevelRetries, global.MaxStatsGroups, wantRetries)
			}
			if ci.BwLimit.String() != global.BwLimit.String() || ci.TPSLimit != global.TPSLimit ||
				ci.TPSLimitBurst != global.TPSLimitBurst {
				t.Errorf("limits: %s, %v, %d, want the global %s, %v, %d", ci.BwLimit,
					ci.TPSLimit, ci.TPSLimitBurst, global.BwLimit, global.TPSLimit,
					global.TPSLimitBurst)
			}
			if group, _ := accounting.StatsGroupFromContext(s.Context()); group != s.Name() ||
				!strings.HasPrefix(s.Name(), project.Name+"-") {
				t.Errorf("stats group %q, name %q, want the name %s-<number>", group, s.Name(),
					project.Name)
			}
			if f := filter.GetConfig(s.Context()); f == filter.GetConfig(context.Background()) ||
				!f.InActive() {
				t.Errorf("filter of the session: %v, want its own that takes everything", f)
			}
		})
	}
}

// The options that ConfigInfo.Reload raises to 1 are at least 1 in the config of the
// session, whatever the flags set.
func TestOpen_atLeastOne(t *testing.T) {
	options := map[string]func(*fs.ConfigInfo) int{
		"retries":           func(ci *fs.ConfigInfo) int { return ci.Retries },
		"low_level_retries": func(ci *fs.ConfigInfo) int { return ci.LowLevelRetries },
		"transfers":         func(ci *fs.ConfigInfo) int { return ci.Transfers },
		"checkers":          func(ci *fs.ConfigInfo) int { return ci.Checkers },
	}
	for _, name := range slices.Sorted(maps.Keys(options)) {
		for _, value := range []string{"0", "-1", "-100"} {
			t.Run(name+"="+value, func(t *testing.T) {
				s := openSession(t, WithFlags(map[string]string{name: value}))
				if got := options[name](fs.GetConfig(s.Context())); got != 1 {
					t.Errorf("%s = %d after the flag %s, want 1", name, got, value)
				}
			})
		}
	}
}

// Two sessions have their own configs, names and filters.
func TestOpen_two(t *testing.T) {
	f, err := filter.NewFilter(nil)
	if err != nil {
		t.Fatal(err)
	}
	s1 := openSession(t, WithFlags(map[string]string{"transfers": "3"}), WithFilter(f))
	s2 := openSession(t, WithFlags(map[string]string{"transfers": "5"}))
	if got := fs.GetConfig(s1.Context()).Transfers; got != 3 {
		t.Errorf("transfers of the first session = %d, want 3", got)
	}
	if got := fs.GetConfig(s2.Context()).Transfers; got != 5 {
		t.Errorf("transfers of the second session = %d, want 5", got)
	}
	if s1.Name() == s2.Name() {
		t.Errorf("both sessions are named %s", s1.Name())
	}
	if filter.GetConfig(s1.Context()) != f || filter.GetConfig(s2.Context()) == f {
		t.Error("the filter of WithFilter is not the filter of its session only")
	}
}

func TestWithFlags(t *testing.T) {
	flags := map[string]string{"transfers": "3"}
	first := WithFlags(flags)
	flags["transfers"] = "fake-a"
	var o sessionOptions
	first(&o)
	WithFlags(map[string]string{"checkers": "2"})(&o)
	want := map[string]string{"transfers": "3", "checkers": "2"}
	if !maps.Equal(o.flags, want) {
		t.Errorf("WithFlags() flags = %v, want %v", o.flags, want)
	}
}

func TestWithMasks(t *testing.T) {
	values := []string{"fake-a"}
	first := WithMasks(values...)
	values[0] = "fake-x"
	var o sessionOptions
	first(&o)
	WithMasks("fake-b", "")(&o)
	if want := []string{"fake-a", "fake-b", ""}; !slices.Equal(o.masks, want) {
		t.Errorf("WithMasks() masks = %q, want %q", o.masks, want)
	}
}

// The records of rclone go to the session by the stats group of the context, by the
// attribute fs and as the only open session, else to the base logger with the masks of
// all the sessions of the process.
func TestSession_attribution(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runAttributionChild(t)
		return
	}
	runChild(t, t.Name(), t.TempDir())
}

// runAttributionChild checks the attribution of the records in the child.
func runAttributionChild(t *testing.T) {
	base, baseLogger := newRecorder(slog.LevelDebug)
	if err := Configure(WithLogger(baseLogger)); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}
	r1, l1 := newRecorder(slog.LevelDebug)
	r2, l2 := newRecorder(slog.LevelDebug)
	s1 := openSession(t, WithSessionLogger(l1), WithMasks("fake-one"))
	s2 := openSession(t, WithSessionLogger(l2), WithMasks("fake-two"))
	src := t.TempDir()
	writeFile(t, src, "one.txt", 3)
	writeFile(t, src, "two.txt", 5)
	// The names of the storages have the secrets: the field object of their records too.
	dir1 := filepath.Join(t.TempDir(), "fake-one")
	if err := os.Mkdir(dir1, 0o700); err != nil {
		t.Fatal(err)
	}
	f1 := newFs(t, s1, "local", dir1, nil)
	f2 := newFs(t, s2, "memory", memoryRoot(t)+"-fake-two", nil)
	object1 := strings.ReplaceAll(f1.String(), "fake-one", "***")
	object2 := strings.ReplaceAll(f2.String(), "fake-two", "***")
	if strings.Contains(object1, "fake") || strings.Contains(object2, "fake") {
		t.Fatalf("objects %q, %q, want no secrets", object1, object2)
	}

	// Records with the context of a session and copies, both sessions in parallel.
	var wg sync.WaitGroup
	for i, s := range []*Session{s1, s2} {
		wg.Go(func() {
			for range 50 {
				fs.LogfCtx(s.Context(), nil, "parallel %d fake-one fake-two", i+1)
			}
		})
	}
	copies := []struct {
		s    *Session
		f    fs.Fs
		name string
	}{{s: s1, f: f1, name: "one.txt"}, {s: s2, f: f2, name: "two.txt"}}
	for _, c := range copies {
		wg.Go(func() {
			fsrc, err := fs.NewFs(c.s.Context(), src)
			if err == nil {
				err = operations.CopyFile(c.s.Context(), c.f, fsrc, c.name, c.name)
			}
			if err != nil {
				t.Errorf("copy of %s: %v", c.name, err)
			}
		})
	}
	wg.Wait()
	checkOutputs(t, "first session", r1, "parallel 1 *** fake-two", 50)
	checkOutputs(t, "second session", r2, "parallel 2 fake-one ***", 50)
	for _, text := range []string{"parallel 1 *** ***", "parallel 2 *** ***"} {
		checkOutputs(t, "base", base, text, 0)
	}
	if len(r1.objects("one.txt")) == 0 || len(r1.objects("two.txt")) != 0 ||
		len(r2.objects("two.txt")) == 0 || len(r2.objects("one.txt")) != 0 {
		t.Errorf("records of the copies: first %d one.txt, %d two.txt; second %d two.txt, "+
			"%d one.txt; want each copy with its own session only", len(r1.objects("one.txt")),
			len(r1.objects("two.txt")), len(r2.objects("two.txt")), len(r2.objects("one.txt")))
	}

	// Records of a backend without a context, with the storage as the object.
	fs.Logf(f2, "backend fake-two")
	checkOutput(t, "second session", r2, "backend ***", slog.LevelInfo, "notice", object2)
	fs.Debugf(f1, "backend fake-one")
	checkOutput(t, "first session", r1, "backend ***", slog.LevelDebug, "debug", object1)

	// Records without a session: a nil context with two open sessions.
	var nilCtx context.Context
	fs.LogfCtx(nilCtx, nil, "nil two fake-one fake-two")
	checkOutput(t, "base", base, "nil two *** ***", slog.LevelInfo, "notice", "")
	record := slog.NewRecord(time.Now(), slog.LevelWarn, "direct fake-one", 0)
	if err := (handler{}).Handle(nilCtx, record); err != nil {
		t.Errorf("Handle() error = %v", err)
	}
	checkOutput(t, "base", base, "direct ***", slog.LevelWarn, "warning", "")

	// The level of a session by its logger.
	r3, l3 := newRecorder(slog.LevelInfo)
	s3 := openSession(t, WithSessionLogger(l3))
	fs.DebugfCtx(s3.Context(), nil, "debug three")
	fs.InfofCtx(s3.Context(), nil, "info three")
	fs.LogfCtx(s3.Context(), nil, "notice three")
	fs.ErrorfCtx(s3.Context(), nil, "error three")
	if got := len(r3.records(msgOutput)); got != 2 {
		t.Errorf("records of the third session = %d, want 2: notice and error", got)
	}
	checkOutput(t, "third session", r3, "notice three", slog.LevelInfo, "notice", "")
	checkOutput(t, "third session", r3, "error three", slog.LevelError, "error", "")

	// The only open session, then none: the masks of the closed sessions stay.
	for _, s := range []*Session{s3, s2} {
		if err := s.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	}
	fs.LogfCtx(nilCtx, nil, "nil one fake-one")
	checkOutput(t, "first session", r1, "nil one ***", slog.LevelInfo, "notice", "")
	if err := s1.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	fs.LogfCtx(nilCtx, nil, "after fake-one fake-two")
	checkOutput(t, "base", base, "after *** ***", slog.LevelInfo, "notice", "")
	fs.LogfCtx(s1.Context(), nil, "closed fake-one")
	checkOutput(t, "base", base, "closed ***", slog.LevelInfo, "notice", "")
}

// checkOutputs checks that rec has n records rclone output with the text.
func checkOutputs(t *testing.T, who string, rec *recorder, text string, n int) {
	t.Helper()
	if got := len(rec.outputs(text)); got != n {
		t.Errorf("%s: %d records %q, want %d", who, got, text, n)
	}
}

// checkOutput checks that rec has one record rclone output with the text, the level, the
// field rclone_level and the field object with the value object, or without the field
// when object is empty.
func checkOutput(t *testing.T, who string, rec *recorder, text string, level slog.Level,
	wantLevel, object string,
) {
	t.Helper()
	records := rec.outputs(text)
	if len(records) != 1 {
		t.Errorf("%s: records %q = %v, want one", who, text, records)
		return
	}
	got := records[0]
	gotObject, hasObject := got.attrs[keyObject]
	if got.level != level || got.attrs[keyRcloneLevel] != wantLevel ||
		hasObject != (object != "") || (hasObject && gotObject != object) {
		t.Errorf("%s: record %q = %v %v, want the level %v, rclone_level %s, object %q", who,
			text, got.level, got.attrs, level, wantLevel, object)
	}
}

// An error of a copy counts in the stats of its session only, and ResetErrors clears
// only the errors of its session. The backend memory with discard keeps the objects that
// it takes but fails to read them, and rclone counts the error of the copy itself.
func TestSession_ResetErrors(t *testing.T) {
	s1 := openSession(t)
	s2 := openSession(t)
	src := t.TempDir()
	writeFile(t, src, "a.txt", 3)
	failCopies(t, s1, src, memoryRoot(t)+"-one", 2)
	failCopies(t, s2, src, memoryRoot(t)+"-two", 3)
	for _, tt := range []struct {
		s      *Session
		errors int64
	}{{s: s1, errors: 2}, {s: s2, errors: 3}} {
		got := tt.s.Stats()
		if got.Errors != tt.errors || got.TransferredFiles != 1 || got.TransferredBytes != 3 {
			t.Errorf("Stats() of %s = %+v, want %d errors, 1 file, 3 bytes", tt.s.Name(), got,
				tt.errors)
		}
	}
	s1.ResetErrors()
	got := s1.Stats()
	if got.Errors != 0 || got.TransferredFiles != 1 || got.TransferredBytes != 3 {
		t.Errorf("Stats() after ResetErrors() = %+v, want 0 errors, 1 file, 3 bytes", got)
	}
	got = s2.Stats()
	if got.Errors != 3 || got.TransferredFiles != 1 || got.TransferredBytes != 3 {
		t.Errorf("Stats() of the other session after ResetErrors() = %+v, want 3 errors, "+
			"1 file, 3 bytes", got)
	}
	s2.ResetErrors()
	if got := s2.Stats().Errors; got != 0 {
		t.Errorf("errors of the other session after its ResetErrors() = %d, want 0", got)
	}
}

// failCopies puts a.txt of the local directory src in a bucket with discard of the
// backend memory, which takes the object and fails to read it, and makes n copies of it
// to a local directory in the session: each fails and rclone counts it as an error.
func failCopies(t *testing.T, s *Session, src, root string, n int) {
	t.Helper()
	discard := newFs(t, s, "memory", root, map[string]string{"discard": "true"})
	copyFile(t, s, discard, src, "a.txt")
	fdst, err := fs.NewFs(s.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for range n {
		if err := operations.CopyFile(
			s.Context(), fdst, discard, "a.txt", "a.txt",
		); err == nil {
			t.Fatal("CopyFile() from the backend memory with discard: no error")
		}
	}
}

// Two sessions with different user_agent at the same time each send their own to an HTTP
// server of the test through the backend http.
func TestSession_transport(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(
		w http.ResponseWriter, r *http.Request,
	) {
		dir, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		mu.Lock()
		if seen[dir] == nil {
			seen[dir] = map[string]int{}
		}
		seen[dir][r.UserAgent()]++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<html><body><a href="file.txt">file.txt</a></body></html>`)
	}))
	defer server.Close()
	agents := map[string]string{"one": "fake-agent-one", "two": "fake-agent-two"}
	var wg sync.WaitGroup
	for _, dir := range slices.Sorted(maps.Keys(agents)) {
		s := openSession(t, WithFlags(map[string]string{"user_agent": agents[dir]}))
		f := newFs(t, s, "http", "", map[string]string{"url": server.URL + "/" + dir + "/"})
		wg.Go(func() {
			for range 3 {
				if _, err := f.List(s.Context(), ""); err != nil {
					t.Errorf("List() of %s error = %v", dir, err)
				}
			}
		})
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	for dir, agent := range agents {
		if got := seen[dir]; len(got) != 1 || got[agent] == 0 {
			t.Errorf("user agents of %s = %v, want only %s", dir, got, agent)
		}
	}
}

// The counters of a session and the record rclone stats, which stops with Close: a sync
// copies a.txt, checks b.txt, which the destination has already, and deletes c.txt, which
// rclone counts as a delete and as a check as well (operations.DeleteFile).
func TestSession_Stats(t *testing.T) {
	const interval = 20 * time.Millisecond
	setStatsInterval(t, interval)
	rec, logger := newRecorder(slog.LevelInfo)
	prep := openSession(t)
	s := openSession(t, WithSessionLogger(logger))
	root := memoryRoot(t)
	modTime := time.Now().Add(-time.Hour).Truncate(time.Second)
	fsrc := newFs(t, prep, "memory", root+"-src", nil)
	fdst := newFs(t, prep, "memory", root+"-dst", nil)
	putObject(t, prep, fsrc, "a.txt", 3, modTime)
	putObject(t, prep, fsrc, "b.txt", 5, modTime)
	putObject(t, prep, fdst, "b.txt", 5, modTime)
	putObject(t, prep, fdst, "c.txt", 7, modTime)
	if got := prep.Stats(); got.Checks != 0 || got.Deletes != 0 {
		t.Fatalf("Stats() of the session that fills the storages = %+v, want no checks and "+
			"deletes", got)
	}
	err := rclonesync.Sync(s.Context(), newFs(t, s, "memory", root+"-dst", nil),
		newFs(t, s, "memory", root+"-src", nil), false)
	if err != nil {
		t.Fatalf("Sync() error = %v", err)
	}
	want := Stats{TransferredFiles: 1, TransferredBytes: 3, Checks: 2, Deletes: 1}
	if got := s.Stats(); got != want {
		t.Errorf("Stats() = %+v, want %+v", got, want)
	}
	found := false
	for deadline := time.Now().Add(10 * time.Second); !found &&
		time.Now().Before(deadline); {
		for _, r := range rec.records(msgStats) {
			if r.level == slog.LevelInfo && r.attrs[keyTransferredFiles] == int64(1) &&
				r.attrs[keyTransferredBytes] == int64(3) && r.attrs[keyChecks] == int64(2) &&
				r.attrs[keyDeletes] == int64(1) && r.attrs[keyErrors] == int64(0) {
				found = true
			}
		}
		time.Sleep(interval)
	}
	if !found {
		records := rec.records(msgStats)
		t.Errorf("%d records %q, the last is %v, want one with 1 file, 3 bytes, 2 checks, "+
			"1 delete and no errors", len(records), msgStats, records[max(len(records)-1, 0):])
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	n := len(rec.records(msgStats))
	time.Sleep(5 * interval)
	if got := len(rec.records(msgStats)); got != n {
		t.Errorf("records %q after Close() = %d, want %d", msgStats, got, n)
	}
	if got := s.Stats(); got != want {
		t.Errorf("Stats() after Close() = %+v, want the counters at Close() %+v", got, want)
	}
	if config.Data().HasSection(s.Name()) {
		t.Errorf("the section %s is in the config after Close()", s.Name())
	}
	if err := s.Close(); err != nil {
		t.Errorf("repeated Close() error = %v", err)
	}
	if got := s.Stats(); got != want {
		t.Errorf("Stats() after the repeated Close() = %+v, want %+v", got, want)
	}
}

// putObject puts a file of size bytes with the modification time modTime in f.
func putObject(
	t *testing.T, s *Session, f fs.Fs, name string, size int, modTime time.Time,
) {
	t.Helper()
	data := bytes.Repeat([]byte("x"), size)
	_, err := operations.RcatSize(s.Context(), f, name, io.NopCloser(bytes.NewReader(data)),
		int64(size), modTime, nil)
	if err != nil {
		t.Fatalf("RcatSize(%s) error = %v", name, err)
	}
}

// A mask that several sessions have is kept once for the records that belong to no
// session, which still mask it.
func TestOpen_masks(t *testing.T) {
	// The masks of the process stay until it ends, so each run of the test has its own.
	dup, other := "fake-dup-"+memoryRoot(t), "fake-other-"+memoryRoot(t)
	count := func() int {
		registry.mu.RLock()
		defer registry.mu.RUnlock()
		return len(registry.masks)
	}
	before := count()
	for range 3 {
		openSession(t, WithMasks(dup, dup, other))
	}
	openSession(t, WithMasks(dup))
	openSession(t)
	if got := count() - before; got != 2 {
		t.Errorf("the masks of the process grew by %d, want 2", got)
	}
	_, masks := route(context.Background(), "")
	if got := mask.Apply("none "+dup+" "+other, masks); got != "none *** ***" {
		t.Errorf("a record without a session = %q, want %q", got, "none *** ***")
	}
}

// A record of rclone with an empty object has no field object, as one without an object,
// and the record with an object has it.
func TestSession_emptyObject(t *testing.T) {
	rec, logger := newRecorder(slog.LevelDebug)
	s := openSession(t, WithSessionLogger(logger))
	fs.DebugfCtx(s.Context(), "", "empty object")
	fs.DebugfCtx(s.Context(), nil, "nil object")
	fs.DebugfCtx(s.Context(), "an object", "some object")
	checkOutput(t, "empty", rec, "empty object", slog.LevelDebug, "debug", "")
	checkOutput(t, "nil", rec, "nil object", slog.LevelDebug, "debug", "")
	checkOutput(t, "some", rec, "some object", slog.LevelDebug, "debug", "an object")

	var buf bytes.Buffer
	jsonLogger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	}))
	js := openSession(t, WithSessionLogger(jsonLogger))
	fs.DebugfCtx(js.Context(), "", "json empty object")
	if line := buf.String(); !strings.Contains(line, `"text":"json empty object"`) ||
		strings.Contains(line, `"object"`) {
		t.Errorf("JSON record = %s, want the text and no field object", line)
	}
}

// In the JSON of slog a record rclone output has one level, the level of the record, and
// the level of rclone as rclone_level.
func TestSession_jsonLevel(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	}))
	s := openSession(t, WithSessionLogger(logger))
	fs.LogfCtx(s.Context(), nil, "json notice")
	fs.DebugfCtx(s.Context(), "json object", "json debug")
	fs.ErrorfCtx(s.Context(), nil, "json error")
	want := []struct{ text, level, rcloneLevel, object string }{
		{text: "json notice", level: "INFO", rcloneLevel: "notice"},
		{text: "json debug", level: "DEBUG", rcloneLevel: "debug", object: "json object"},
		{text: "json error", level: "ERROR", rcloneLevel: "error"},
	}
	lines := strings.Split(buf.String(), "\n")
	for _, w := range want {
		var found []string
		for _, line := range lines {
			if strings.Contains(line, `"text":"`+w.text+`"`) {
				found = append(found, line)
			}
		}
		if len(found) != 1 {
			t.Errorf("lines with %q = %q, want one", w.text, found)
			continue
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(found[0]), &got); err != nil {
			t.Fatalf("Unmarshal(%s) error = %v", found[0], err)
		}
		object, _ := got[keyObject].(string)
		if got["msg"] != msgOutput || got["level"] != w.level ||
			got["rclone_level"] != w.rcloneLevel || object != w.object {
			t.Errorf("record %s, want the msg %q, level %s, rclone_level %s, object %q",
				found[0], msgOutput, w.level, w.rcloneLevel, w.object)
		}
		if n := strings.Count(found[0], `"level":`); n != 1 {
			t.Errorf("record %s has %d keys level, want 1", found[0], n)
		}
	}
}

// toSlog is the level of rclone in slog.
var toSlog = fs.LogLevelToSlog

func Test_outputLevel(t *testing.T) {
	type args struct {
		level slog.Level
	}
	tests := []struct {
		name string
		args args
		want slog.Level
	}{
		{name: "below debug", args: args{level: slog.LevelDebug - 4}, want: slog.LevelDebug},
		{name: "debug", args: args{level: toSlog(fs.LogLevelDebug)}, want: slog.LevelDebug},
		{name: "info", args: args{level: toSlog(fs.LogLevelInfo)}, want: slog.LevelInfo},
		{name: "notice", args: args{level: toSlog(fs.LogLevelNotice)}, want: slog.LevelInfo},
		{name: "warning", args: args{level: toSlog(fs.LogLevelWarning)}, want: slog.LevelWarn},
		{name: "error", args: args{level: toSlog(fs.LogLevelError)}, want: slog.LevelError},
		{
			name: "critical",
			args: args{level: toSlog(fs.LogLevelCritical)},
			want: slog.LevelError,
		},
		{
			name: "emergency",
			args: args{level: toSlog(fs.LogLevelEmergency)},
			want: slog.LevelError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := outputLevel(tt.args.level); got != tt.want {
				t.Errorf("outputLevel() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_levelName(t *testing.T) {
	type args struct {
		level slog.Level
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "debug", args: args{level: toSlog(fs.LogLevelDebug)}, want: "debug"},
		{name: "info", args: args{level: toSlog(fs.LogLevelInfo)}, want: "info"},
		{name: "notice", args: args{level: toSlog(fs.LogLevelNotice)}, want: "notice"},
		{name: "warning", args: args{level: toSlog(fs.LogLevelWarning)}, want: "warning"},
		{name: "error", args: args{level: toSlog(fs.LogLevelError)}, want: "error"},
		{name: "critical", args: args{level: toSlog(fs.LogLevelCritical)}, want: "critical"},
		{name: "alert", args: args{level: toSlog(fs.LogLevelAlert)}, want: "alert"},
		{name: "emergency", args: args{level: toSlog(fs.LogLevelEmergency)}, want: "emergency"},
		{name: "not of rclone", args: args{level: slog.LevelInfo + 1}, want: "info+1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := levelName(tt.args.level); got != tt.want {
				t.Errorf("levelName() = %q, want %q", got, tt.want)
			}
		})
	}
}

// A record of rclone with the access token in an address is masked: a token of the masks
// of the session and a token that is not among them.
func TestSession_addressToken(t *testing.T) {
	const known, unknown = "fake-known-access", "fake-unknown-access"
	rec, logger := newRecorder(slog.LevelDebug)
	s := openSession(t, WithSessionLogger(logger), WithMasks(known))
	tests := []struct {
		name   string
		text   string
		object string
		want   string
	}{
		{
			name: "known",
			text: `Get "https://x.invalid/a?access_token=` + known + `&b=1": EOF`,
			want: `Get "https://x.invalid/a?access_token=***&b=1": EOF`,
		},
		{
			name: "unknown",
			text: `Get "https://x.invalid/a?access_token=` + unknown + `&b=1": EOF`,
			want: `Get "https://x.invalid/a?access_token=***&b=1": EOF`,
		},
		{
			name: "refresh token at the end",
			text: "url https://x.invalid/a?refresh_token=" + unknown,
			want: "url https://x.invalid/a?refresh_token=***",
		},
		{
			name: "token before a space",
			text: "url https://x.invalid/a?token=" + unknown + " failed",
			want: "url https://x.invalid/a?token=*** failed",
		},
		{
			name:   "object",
			text:   "with object",
			object: "https://x.invalid/a?token=" + unknown + "&b=1",
			want:   "with object",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := len(rec.records(msgOutput))
			fs.ErrorfCtx(s.Context(), tt.object, "%s", tt.text)
			all := rec.records(msgOutput)
			if len(all) != before+1 {
				t.Fatalf("records = %d, want %d", len(all), before+1)
			}
			got := all[before]
			if got.attrs[keyText] != tt.want {
				t.Errorf("text = %q, want %q", got.attrs[keyText], tt.want)
			}
			if tt.object != "" && got.attrs[keyObject] !=
				"https://x.invalid/a?token=***&b=1" {
				t.Errorf("object = %q, want the masked address", got.attrs[keyObject])
			}
		})
	}
}

// The masks of a session that hold a part of the name of a parameter do not let the
// value of the parameter through.
func TestSession_addressTokenPartMasks(t *testing.T) {
	const unknown = "fake-unknown-access"
	for _, part := range []string{"token", "access", "_"} {
		t.Run(part, func(t *testing.T) {
			rec, logger := newRecorder(slog.LevelDebug)
			s := openSession(t, WithSessionLogger(logger), WithMasks(part))
			fs.ErrorfCtx(s.Context(), "", "Get ?access_token=%s&b=1: EOF", unknown)
			all := rec.records(msgOutput)
			if len(all) != 1 {
				t.Fatalf("records = %d, want 1", len(all))
			}
			if text, _ := all[0].attrs[keyText].(string); strings.Contains(text,
				unknown) {
				t.Errorf("text = %q has %q", text, unknown)
			}
		})
	}
}

// AddMasks hides the added value in the records of the session from then on.
func TestSession_AddMasks(t *testing.T) {
	const added = "fake-added-value"
	rec, logger := newRecorder(slog.LevelDebug)
	s := openSession(t, WithSessionLogger(logger))
	fs.ErrorfCtx(s.Context(), "", "before %s", added)
	s.AddMasks(added, "")
	s.AddMasks(added)
	fs.ErrorfCtx(s.Context(), "", "after %s", added)
	all := rec.records(msgOutput)
	if len(all) != 2 {
		t.Fatalf("records = %d, want 2", len(all))
	}
	if got := all[0].attrs[keyText]; got != "before "+added {
		t.Errorf("text before = %q, want it unmasked", got)
	}
	if got := all[1].attrs[keyText]; got != "after ***" {
		t.Errorf("text after = %q, want %q", got, "after ***")
	}
}
