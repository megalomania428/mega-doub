// cspell:ignore bwlimit configmap newfs rconfig

package rclone

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rclone/rclone/fs"
	rconfig "github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configmap"

	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/retry"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// endsBackend is a test backend over local for the early ends of a run: its option mode
// blocks, fails or panics, its option refresh puts refreshedToken in the section.
const endsBackend = "ends"

// The modes of the backend ends; endsTarget is the object that fails or panics.
const (
	modeBlock         = "block"          // a read waits for its context after blockBytes
	modeHold          = "hold"           // like block, then the read waits for the gate
	modeGate          = "gate"           // a read waits for the gate of the root
	modeFailRead      = "fail-read"      // a read of endsTarget fails after one byte
	modeFailAll       = "fail-all"       // every object fails to open
	modePanicNewFs    = "panic-newfs"    // NewFs panics after the refresh of the token
	modePanicList     = "panic-list"     // the listing of the root panics
	modePanicDir      = "panic-dir"      // Remote of a directory panics
	modePanicDirTime  = "panic-dir-time" // ModTime of a directory panics
	modePanicOpen     = "panic-open"     // the opening of endsTarget panics
	modePanicRead     = "panic-read"     // a read of endsTarget panics
	modePanicShutdown = "panic-shutdown" // Shutdown panics
	modeCancelList    = "cancel-list"    // the listing of the root cancels the run
	// every object fails to open and Shutdown panics
	modeFailPanicShutdown = "fail-panic-shutdown"
)

const (
	endsTarget = "b.txt"
	blockBytes = 64 << 10
	// endsWait bounds every wait of the tests of the early ends.
	endsWait = 10 * time.Second
)

// endsOpens counts the Fs of the backend ends by root, endsShutdowns their shutdowns,
// endsBlocked the reads that wait for their context or gate, endsHeld the reads of the
// mode hold that wait for the gate after their context is done; endsGates are the gates
// of the modes gate and hold by root, endsCancels the cancels of the mode cancel-list by
// root.
var (
	endsMu        sync.Mutex
	endsOpens     = map[string]int{}
	endsShutdowns = map[string]int{}
	endsBlocked   = map[string]int{}
	endsHeld      = map[string]int{}
	endsGates     = map[string]chan struct{}{}
	endsCancels   = map[string]func(){}
)

// partName matches the temporary file of rclone for big.bin.
var partName = regexp.MustCompile(`^big\.bin\.[0-9a-f]{8}\.part$`)

func init() {
	local, err := fs.Find("local")
	if err != nil {
		panic(err)
	}
	fs.Register(&fs.RegInfo{
		Name:        endsBackend,
		Description: "A backend of the tests of the early ends over local",
		Overview:    local.Overview,
		NewFs:       newEndsFs,
		Options: fs.Options{
			{Name: "mode", Help: "How the backend blocks, fails or panics."},
			{Name: "word", Help: "A word of the errors and panics."},
			{Name: "token", Help: "The OAuth token."},
			{Name: "refresh", Help: "Whether NewFs refreshes the token."},
		},
	})
}

// endsAdd adds one to the counter of root.
func endsAdd(counter map[string]int, root string) {
	root = filepath.ToSlash(root)
	endsMu.Lock()
	defer endsMu.Unlock()
	counter[root]++
}

// endsCount returns the counter of root.
func endsCount(counter map[string]int, root string) int {
	root = filepath.ToSlash(root)
	endsMu.Lock()
	defer endsMu.Unlock()
	return counter[root]
}

// endsGate returns the gate of root, which the test closes to let the reads go on.
func endsGate(root string) chan struct{} {
	root = filepath.ToSlash(root)
	endsMu.Lock()
	defer endsMu.Unlock()
	gate, ok := endsGates[root]
	if !ok {
		gate = make(chan struct{})
		endsGates[root] = gate
	}
	return gate
}

// endsSetCancel sets the cancel that the listing of root calls in the mode cancel-list
// until the end of the test.
func endsSetCancel(t *testing.T, root string, cancel func()) {
	t.Helper()
	root = filepath.ToSlash(root)
	endsMu.Lock()
	defer endsMu.Unlock()
	endsCancels[root] = cancel
	t.Cleanup(func() {
		endsMu.Lock()
		defer endsMu.Unlock()
		delete(endsCancels, root)
	})
}

// endsCancel calls the cancel of root, if any.
func endsCancel(root string) {
	root = filepath.ToSlash(root)
	endsMu.Lock()
	cancel := endsCancels[root]
	endsMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// newEndsFs opens the local directory root as the backend ends.
func newEndsFs(ctx context.Context, name, root string,
	m configmap.Mapper) (fs.Fs, error) {
	mode, _ := m.Get("mode")
	word, _ := m.Get("word")
	if refresh, _ := m.Get("refresh"); refresh == "true" {
		m.Set("token", refreshedToken)
	}
	if mode == modePanicNewFs {
		panic("boom " + word)
	}
	inner, err := fs.NewFs(ctx, root)
	if err != nil {
		return nil, err
	}
	endsAdd(endsOpens, root)
	return &endsFs{Fs: inner, name: name, root: root, mode: mode, word: word}, nil
}

// endsFs is an Fs of the backend ends; its objects are endsObject, its directories
// endsDir.
type endsFs struct {
	fs.Fs
	name string
	root string
	mode string
	word string
}

// Name returns the name of the section, so that rclone never copies between it and the
// local destination on the server side.
func (f *endsFs) Name() string {
	return f.name
}

// Features returns the features of local without the listings other than List and with
// a Shutdown that counts; the modes panic-shutdown and fail-panic-shutdown panic in it.
func (f *endsFs) Features() *fs.Features {
	features := *f.Fs.Features()
	features.ListR, features.ListP = nil, nil
	features.Shutdown = func(context.Context) error {
		endsAdd(endsShutdowns, f.root)
		if f.mode == modePanicShutdown || f.mode == modeFailPanicShutdown {
			panic("boom " + f.word)
		}
		return nil
	}
	return &features
}

// List lists dir of local with its entries wrapped; the mode panic-list panics on the
// root, the mode cancel-list cancels the run after local has listed the root.
func (f *endsFs) List(ctx context.Context, dir string) (fs.DirEntries, error) {
	if f.mode == modePanicList && dir == "" {
		panic("boom " + f.word)
	}
	entries, err := f.Fs.List(ctx, dir)
	for i, e := range entries {
		switch e := e.(type) {
		case fs.Object:
			entries[i] = &endsObject{Object: e, f: f}
		case fs.Directory:
			entries[i] = &endsDir{Directory: e, f: f}
		}
	}
	if f.mode == modeCancelList && dir == "" {
		endsCancel(f.root)
	}
	return entries, err
}

// NewObject returns the wrapped object of local.
func (f *endsFs) NewObject(ctx context.Context, remote string) (fs.Object, error) {
	o, err := f.Fs.NewObject(ctx, remote)
	if err != nil {
		return nil, err
	}
	return &endsObject{Object: o, f: f}, nil
}

// endsDir is a directory of local; the mode panic-dir panics in Remote, the mode
// panic-dir-time in ModTime.
type endsDir struct {
	fs.Directory
	f *endsFs
}

// Remote returns the path of the directory or panics by the mode.
func (d *endsDir) Remote() string {
	if d.f.mode == modePanicDir {
		panic("boom " + d.f.word)
	}
	return d.Directory.Remote()
}

// ModTime returns the modification time of the directory or panics by the mode.
func (d *endsDir) ModTime(ctx context.Context) time.Time {
	if d.f.mode == modePanicDirTime {
		panic("boom " + d.f.word)
	}
	return d.Directory.ModTime(ctx)
}

// endsObject is an object of local that fails or panics by the mode of its Fs with the
// text "boom <word>".
type endsObject struct {
	fs.Object
	f *endsFs
}

// Fs returns the Fs of the backend ends.
func (o *endsObject) Fs() fs.Info {
	return o.f
}

// Open opens the object or fails or panics by the mode; the reader follows the mode.
func (o *endsObject) Open(ctx context.Context, options ...fs.OpenOption) (io.ReadCloser,
	error) {
	target := o.Remote() == endsTarget
	switch {
	case o.f.mode == modeFailAll || o.f.mode == modeFailPanicShutdown:
		return nil, errors.New("boom " + o.f.word)
	case o.f.mode == modePanicOpen && target:
		panic("boom " + o.f.word)
	}
	rc, err := o.Object.Open(ctx, options...)
	if err != nil {
		return nil, err
	}
	return &endsReader{ReadCloser: rc, ctx: ctx, o: o, target: target}, nil
}

// endsReader is the reader of an endsObject.
type endsReader struct {
	io.ReadCloser
	ctx    context.Context
	o      *endsObject
	target bool
	read   int
}

// Read reads the object or blocks, fails or panics by the mode.
func (r *endsReader) Read(p []byte) (int, error) {
	mode := r.o.f.mode
	switch {
	case (mode == modeBlock || mode == modeHold) && r.read >= blockBytes:
		endsAdd(endsBlocked, r.o.f.root)
		<-r.ctx.Done()
		if mode == modeHold {
			endsAdd(endsHeld, r.o.f.root)
			<-endsGate(r.o.f.root)
		}
		return 0, r.ctx.Err()
	case (mode == modeBlock || mode == modeHold) && len(p) > blockBytes-r.read:
		p = p[:blockBytes-r.read]
	case mode == modeGate:
		endsAdd(endsBlocked, r.o.f.root)
		<-endsGate(r.o.f.root)
	case mode == modeFailRead && r.target && r.read > 0:
		return 0, errors.New("boom " + r.o.f.word)
	case mode == modeFailRead && r.target && len(p) > 1:
		p = p[:1]
	case mode == modePanicRead && r.target:
		panic("boom " + r.o.f.word)
	}
	n, err := r.ReadCloser.Read(p)
	r.read += n
	return n, err
}

// waitGoroutines waits until at most want goroutines run and fails the test when more
// of them stay for endsWait.
func waitGoroutines(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(endsWait)
	for runtime.NumGoroutine() > want {
		if time.Now().After(deadline) {
			t.Errorf("goroutines = %d, want at most %d", runtime.NumGoroutine(), want)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitFor waits until done reports true and fails the test when it does not for
// endsWait.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(endsWait)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not reached in %v", what, endsWait)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitDone returns the error of a run from done and fails the test when the run does
// not return for endsWait.
func waitDone(t *testing.T, what string, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(endsWait):
		t.Fatalf("%s: Source.Run() did not return in %v", what, endsWait)
		return nil
	}
}

// runAsync runs s in its own goroutine and returns the channel of its error.
func runAsync(ctx context.Context, s *Source, rt *source.Runtime,
	dst string) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := s.Run(ctx, rt, dst)
		done <- err
	}()
	return done
}

// stacks returns the stacks of all goroutines, one string for each.
func stacks() []string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	return strings.Split(string(buf), "\n\n")
}

// pausing reports whether a goroutine of a run waits in the pause of ci.Retry, which
// begins only after the failed attempt returned to retry.
func pausing() bool {
	for _, stack := range stacks() {
		if strings.Contains(stack, "(*runState).retry") &&
			strings.Contains(stack, "ci.Retry") &&
			!strings.Contains(stack, "(*runState).attempt") &&
			strings.Contains(stack, "[select") {
			return true
		}
	}
	return false
}

// waitingTransfers reports whether the goroutine of Source.Run waits for the transfers
// of rclone in stopTransfers. A stack that only passes stopTransfers does not count.
func waitingTransfers() bool {
	for _, stack := range stacks() {
		if strings.Contains(stack, "(*Source).Run(") && blockedInTransfers(stack) {
			return true
		}
	}
	return false
}

// blockedInTransfers reports whether stack is a blocked goroutine whose innermost frame
// outside the runtime is WaitGroup.Wait called by stopTransfers.
func blockedInTransfers(stack string) bool {
	lines := strings.Split(stack, "\n")
	if !strings.Contains(lines[0], "[sync.WaitGroup.Wait") {
		return false
	}
	var frames []string
	for _, line := range lines[1:] {
		if line != "" && !strings.HasPrefix(line, "\t") {
			frames = append(frames, line)
		}
	}
	top := slices.IndexFunc(frames, func(f string) bool {
		return !strings.HasPrefix(f, "runtime.") && !strings.HasPrefix(f, "sync.runtime_")
	})
	return top >= 0 && top+1 < len(frames) &&
		strings.HasPrefix(frames[top], "sync.(*WaitGroup).Wait(") &&
		strings.Contains(frames[top+1], "(*syncCopyMove).stopTransfers(")
}

// gateCloser returns the function that opens the gate of root once, however often it
// is called.
func gateCloser(root string) func() {
	gate := endsGate(root)
	var once sync.Once
	return func() { once.Do(func() { close(gate) }) }
}

// warmUp runs a source once, so that the goroutines of rclone for the process run
// before a test counts the goroutines.
func warmUp(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	putFiles(t, src, map[string]string{"a.txt": "a"})
	s := testSource(Config{Remote: Remote{Type: "local"}, Path: src})
	_, err := s.Run(context.Background(), newRuntime(t, &logRecorder{}, nil),
		filepath.Join(root, "dst"))
	if err != nil {
		t.Fatalf("Source.Run() of the warm-up error = %v", err)
	}
}

// checkClosed checks that no section of rclone is left: the sessions and the remote
// storages of the runs are closed.
func checkClosed(t *testing.T) {
	t.Helper()
	if sections := rconfig.Data().GetSectionList(); len(sections) != 0 {
		t.Errorf("sections of rclone = %q, want none", sections)
	}
}

// checkCanceledEnd checks the error of a canceled run and the absence of completed.
func checkCanceledEnd(t *testing.T, err error, rec *logRecorder) {
	t.Helper()
	if !errors.Is(err, context.Canceled) ||
		!strings.HasPrefix(err.Error(), "rclone t/s: ") {
		t.Errorf("Source.Run() error = %v, want rclone t/s: context canceled", err)
	}
	if got := rec.records(msgCompleted); len(got) != 0 {
		t.Errorf("records %q = %v, want none", msgCompleted, got)
	}
}

// checkCanceled checks the error and the records of a run canceled during an attempt.
func checkCanceled(t *testing.T, err error, rec *logRecorder) {
	t.Helper()
	checkCanceledEnd(t, err, rec)
	if got := rec.records(msgAttemptFailed); len(got) != 0 {
		t.Errorf("records %q = %v, want none", msgAttemptFailed, got)
	}
}

// checkToken checks that the token file of the runtime holds the refreshed token.
func checkToken(t *testing.T, stateDir string) {
	t.Helper()
	path := filepath.Join(stateDir, "rclone", "t", "s.token.json")
	if data, err := os.ReadFile(path); err != nil || fileToken(data) != refreshedToken {
		t.Errorf("token file %s = %q, %v, want the refreshed token", path, data, err)
	}
}

// perAttempt returns the number of the records msg of each attempt: the records of an
// attempt end with its rclone attempt failed, the last attempt of a successful run has
// none.
func perAttempt(rec *logRecorder, msg string) []int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var counts []int
	n, open := 0, false
	for _, r := range rec.kept {
		switch r.msg {
		case msg:
			n++
			open = true
		case msgAttemptFailed:
			counts = append(counts, n)
			n, open = 0, false
		}
	}
	if open {
		counts = append(counts, n)
	}
	return counts
}

// copying reports whether dst has a.txt copied and the *.part of big.bin.
func copying(dst string) bool {
	if data, err := os.ReadFile(filepath.Join(dst, "a.txt")); err != nil ||
		string(data) != "alpha" {
		return false
	}
	entries, err := os.ReadDir(dst)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if partName.MatchString(e.Name()) {
			return true
		}
	}
	return false
}

// A cancel during the copy of a large local file slowed by bwlimit_file: the *.part is
// in dst during the copy; the run returns the error of the context without the records
// of the end, the file copied before stays, the sections are closed, a run of another
// source that reads during the cancel completes after it and no goroutine stays.
func TestSource_Run_cancelCopy(t *testing.T) {
	tests := []struct {
		name          string
		deleteRemoved bool
	}{
		{name: "delete_removed", deleteRemoved: true},
		{name: "copy only", deleteRemoved: false},
	}
	warmUp(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := runtime.NumGoroutine()
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			putFiles(t, src, map[string]string{"a.txt": "alpha",
				"big.bin": strings.Repeat("x", 16<<20)})
			mkdirs(t, dst)
			s := testSource(Config{Remote: Remote{Type: "local"}, Path: src,
				DeleteRemoved: ptr(tt.deleteRemoved),
				Flags:         map[string]string{"bwlimit_file": "1M"}})
			rec := &logRecorder{}
			rt := newRuntime(t, rec, nil)
			otherSrc := filepath.Join(root, "other-src")
			otherDst := filepath.Join(root, "other-dst")
			putFiles(t, otherSrc, map[string]string{"c.txt": "charlie"})
			other := testSource(Config{Remote: Remote{Type: endsBackend,
				Options: map[string]string{"mode": modeGate}}, Path: otherSrc,
				Flags: map[string]string{"transfers": "1"}})
			openOther := gateCloser(otherSrc)
			defer openOther()
			otherRec := &logRecorder{}
			otherRt := newRuntime(t, otherRec, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := runAsync(ctx, s, rt, dst)
			waitFor(t, "a.txt and the *.part of big.bin in dst",
				func() bool { return copying(dst) })
			otherDone := runAsync(context.Background(), other, otherRt, otherDst)
			waitFor(t, "a read of the other source", func() bool {
				return endsCount(endsBlocked, otherSrc) > 0
			})
			cancel()
			checkCanceled(t, waitDone(t, "the canceled run", done), rec)
			openOther()
			if files := filesOf(t, dst); files["a.txt"] != "alpha" {
				t.Errorf("files of dst = %v, want a.txt", files)
			}
			if err := waitDone(t, "the other run", otherDone); err != nil {
				t.Errorf("Source.Run() of the other source error = %v", err)
			}
			if got := otherRec.records(msgCompleted); len(got) != 1 {
				t.Errorf("records %q of the other source = %v, want one", msgCompleted,
					got)
			}
			if files := filesOf(t, otherDst); files["c.txt"] != "charlie" {
				t.Errorf("files of the other dst = %v, want c.txt", files)
			}
			checkClosed(t)
			waitGoroutines(t, before)
		})
	}
}

// A cancel after the listing of a root of 800 entries, more than the buffer of 100
// entries of the listing of rclone: the run returns the error of the context without the
// records of the end, the sections are closed and no goroutine of the listing stays.
func TestSource_Run_cancelList(t *testing.T) {
	warmUp(t)
	before := runtime.NumGoroutine()
	root := t.TempDir()
	src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
	files := map[string]string{}
	for i := range 800 {
		files[fmt.Sprintf("f%04d.txt", i)] = "x"
	}
	putFiles(t, src, files)
	mkdirs(t, dst)
	s := testSource(Config{Remote: Remote{Type: endsBackend,
		Options: map[string]string{"mode": modeCancelList}}, Path: src})
	rec := &logRecorder{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	endsSetCancel(t, src, cancel)
	done := runAsync(ctx, s, newRuntime(t, rec, nil), dst)
	checkCanceled(t, waitDone(t, "the canceled run", done), rec)
	checkClosed(t)
	waitGoroutines(t, before)
}

// waitHeld waits until the run waits for its held transfer: a read of the root at the
// gate after the cancel and Source.Run in the wait for the transfers of rclone. A run
// that returns before fails the test, also if it returns late: the wait ends with the
// return or with endsWait.
func waitHeld(t *testing.T, root string, done <-chan error) {
	t.Helper()
	deadline := time.Now().Add(endsWait)
	for {
		select {
		case err := <-done:
			t.Fatalf("Source.Run() returned %v while a transfer goroutine of rclone "+
				"was alive", err)
		default:
		}
		if endsCount(endsHeld, root) > 0 && waitingTransfers() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the run does not wait for the held transfer in %v", endsWait)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A cancel in the pause between the attempts: the run returns the error of the context
// at once, without rclone completed and without another attempt; the failed attempt
// keeps its record rclone attempt failed of level warn; no goroutine stays.
func TestSource_Run_cancelPause(t *testing.T) {
	tests := []struct {
		name string
		mode string
	}{
		{name: "failed attempt", mode: modeFailAll},
	}
	warmUp(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := runtime.NumGoroutine()
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			putFiles(t, src, map[string]string{"a.txt": "a"})
			mkdirs(t, dst)
			s := testSource(Config{Remote: Remote{Type: endsBackend,
				Options: map[string]string{"mode": tt.mode}}, Path: src,
				Flags: map[string]string{"low_level_retries": "1"}})
			rec := &logRecorder{}
			rt := newRuntime(t, rec, nil)
			rt.Retry = retry.Options{MaxRetriesTime: time.Hour, BackoffInitial: time.Hour,
				BackoffStep: time.Hour, BackoffStepAttempts: 1, BackoffCap: time.Hour}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := runAsync(ctx, s, rt, dst)
			waitFor(t, "the pause after the first attempt", pausing)
			cancel()
			checkCanceledEnd(t, waitDone(t, "the canceled run", done), rec)
			failed := rec.records(msgAttemptFailed)
			var text string
			if len(failed) == 1 {
				text, _ = failed[0].attrs[keyError].(string)
			}
			if len(failed) != 1 || failed[0].level != slog.LevelWarn ||
				failed[0].attrs[logging.KeyAttempt] != int64(1) || text == "" {
				t.Errorf("records %q = %v, want one of level warn for attempt 1 "+
					"with a non-empty %s", msgAttemptFailed, failed, keyError)
			}
			if n := endsCount(endsOpens, src); n != 1 {
				t.Errorf("attempts = %d, want 1", n)
			}
			checkClosed(t)
			waitGoroutines(t, before)
		})
	}
}

// A cancel at the end of the count of the copy after a successful transfer, also when
// the last directory is read and the walk makes no further call: the run returns the
// error of the context without rclone completed.
func TestSource_Run_cancelCount(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
	}{
		{name: "files", files: map[string]string{"a.txt": "a", "sub/b.txt": "b"}},
		{name: "empty root", files: map[string]string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			mkdirs(t, src, dst)
			putFiles(t, src, tt.files)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			countWalked = cancel
			t.Cleanup(func() { countWalked = func() {} })
			rec := &logRecorder{}
			s := testSource(Config{Remote: Remote{Type: "local"}, Path: src})
			done := runAsync(ctx, s, newRuntime(t, rec, nil), dst)
			checkCanceledEnd(t, waitDone(t, "the canceled run", done), rec)
			checkClosed(t)
		})
	}
}

// A cancel during a read that waits for its context: the run returns the error of the
// context and the token that NewFs refreshed is saved. In the mode hold the test keeps
// the transfer goroutine of rclone alive after the cancel at the gate of the root: the
// run must not return before the test opens the gate.
func TestSource_Run_cancelToken(t *testing.T) {
	const tokenRef = "plain:token"
	tests := []struct {
		name          string
		mode          string
		deleteRemoved bool
	}{
		{name: "delete_removed", mode: modeBlock, deleteRemoved: true},
		{name: "copy only", mode: modeBlock, deleteRemoved: false},
		{name: "transfer held after the cancel", mode: modeHold},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			putFiles(t, src, map[string]string{"big.bin": strings.Repeat("x", 1<<20)})
			mkdirs(t, dst)
			rec := &logRecorder{}
			rt := newRuntime(t, rec, map[secret.Ref]string{
				tokenRef: `{"access_token":"initial","token_type":"Bearer"}`})
			s := testSource(Config{Remote: Remote{Type: endsBackend,
				Options: map[string]string{"mode": tt.mode, "refresh": "true"},
				Secrets: map[string]secret.Ref{"token": tokenRef}}, Path: src,
				DeleteRemoved: ptr(tt.deleteRemoved)})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			open := gateCloser(src)
			defer open()
			done := runAsync(ctx, s, rt, dst)
			waitFor(t, "a blocked read", func() bool {
				return endsCount(endsBlocked, src) > 0
			})
			cancel()
			if tt.mode == modeHold {
				waitHeld(t, src, done)
				open()
			}
			checkCanceled(t, waitDone(t, "the canceled run", done), rec)
			if got := rec.records(msgTokenSaved); len(got) != 1 {
				t.Errorf("records %q = %v, want one", msgTokenSaved, got)
			}
			checkToken(t, rt.StateDir)
			checkClosed(t)
		})
	}
}

// A storage error in the middle of the copy: the run fails after its attempts, the
// files copied before stay, the files only in dst are not deleted and the refreshed
// token is saved.
func TestSource_Run_errorMidCopy(t *testing.T) {
	const tokenRef = "plain:token"
	tests := []struct {
		name          string
		deleteRemoved bool
	}{
		{name: "delete_removed", deleteRemoved: true},
		{name: "copy only", deleteRemoved: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			putFiles(t, src, map[string]string{"a.txt": "alpha", endsTarget: "bravo",
				"c.txt": "charlie"})
			putFiles(t, dst, map[string]string{"extra.txt": "extra"})
			rec := &logRecorder{}
			rt := newRuntime(t, rec, map[secret.Ref]string{
				tokenRef: `{"access_token":"initial","token_type":"Bearer"}`})
			s := testSource(Config{Remote: Remote{Type: endsBackend,
				Options: map[string]string{"mode": modeFailRead, "refresh": "true"},
				Secrets: map[string]secret.Ref{"token": tokenRef}}, Path: src,
				DeleteRemoved: ptr(tt.deleteRemoved),
				Flags:         map[string]string{"low_level_retries": "1"}})
			_, err := s.Run(context.Background(), rt, dst)
			if err == nil || !strings.HasPrefix(err.Error(), "rclone finished with ") {
				t.Fatalf("Source.Run() error = %v, want rclone finished with errors", err)
			}
			want := map[string]string{"a.txt": "alpha", "c.txt": "charlie",
				"extra.txt": "extra"}
			if got := filesOf(t, dst); !reflect.DeepEqual(got, want) {
				t.Errorf("files of dst = %v, want %v", got, want)
			}
			failed := rec.records(msgAttemptFailed)
			if len(failed) == 0 || failed[len(failed)-1].level != slog.LevelError {
				t.Errorf("records %q = %v, want the last of level error",
					msgAttemptFailed, failed)
			}
			checkToken(t, rt.StateDir)
			checkClosed(t)
		})
	}
}

// A panic of the backend in NewFs, in the listing, in a directory, in the opening and in
// the reading of an object and in Shutdown: the run fails after its attempts with the
// text of the panic without the stack and the secret, the panic in Shutdown is also
// a record rclone warning, after a failed copy too, the files only in dst are not
// deleted, the refreshed token is saved, the sections are closed and no goroutine stays.
func TestSource_Run_panic(t *testing.T) {
	const (
		tokenRef = "plain:token"
		wordRef  = "plain:word"
		word     = "secret-word-77"
	)
	tests := []struct {
		name string
		mode string
		// wantErr is in the error of the run, the panic for ""
		wantErr string
		// wantWarning is the start of a record rclone warning, "" for none
		wantWarning string
		// copied is a successful copy: dst has the files of src and nothing else
		copied bool
	}{
		{name: "NewFs", mode: modePanicNewFs},
		{name: "listing", mode: modePanicList},
		{name: "directory", mode: modePanicDir},
		{name: "directory time", mode: modePanicDirTime},
		{name: "opening", mode: modePanicOpen},
		{name: "reading", mode: modePanicRead},
		{name: "Shutdown", mode: modePanicShutdown, copied: true,
			wantWarning: "close remote: " + panicPrefix + "boom "},
		{name: "Shutdown after a failed copy", mode: modeFailPanicShutdown,
			wantErr:     "rclone finished with ",
			wantWarning: "close remote: " + panicPrefix + "boom "},
	}
	warmUp(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := runtime.NumGoroutine()
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			putFiles(t, src, map[string]string{"a.txt": "alpha", endsTarget: "bravo",
				"sub/c.txt": "charlie"})
			putFiles(t, dst, map[string]string{"extra.txt": "extra"})
			rec := &logRecorder{}
			rt := newRuntime(t, rec, map[secret.Ref]string{wordRef: word,
				tokenRef: `{"access_token":"initial","token_type":"Bearer"}`})
			s := testSource(Config{Remote: Remote{Type: endsBackend,
				Options: map[string]string{"mode": tt.mode, "refresh": "true"},
				Secrets: map[string]secret.Ref{"token": tokenRef, "word": wordRef}},
				Path: src, Flags: map[string]string{"low_level_retries": "1"}})
			_, err := s.Run(context.Background(), rt, dst)
			wantErr := tt.wantErr
			if wantErr == "" {
				wantErr = panicPrefix + "boom "
			}
			if err == nil || !strings.Contains(err.Error(), wantErr) ||
				strings.Contains(err.Error(), word) ||
				strings.Contains(err.Error(), "goroutine ") {
				t.Fatalf("Source.Run() error = %v, want %q masked without the stack",
					err, wantErr)
			}
			failed := rec.records(msgAttemptFailed)
			if len(failed) < 2 || failed[len(failed)-1].level != slog.LevelError {
				t.Errorf("records %q = %v, want one per attempt, at least two",
					msgAttemptFailed, failed)
			}
			warnings := rec.records(msgWarning)
			hasWarning := slices.ContainsFunc(warnings, func(r logRecord) bool {
				text, _ := r.attrs[keyWarning].(string)
				return r.level == slog.LevelWarn &&
					strings.HasPrefix(text, tt.wantWarning)
			})
			if tt.wantWarning != "" && !hasWarning {
				t.Errorf("records %q = %v, want one of level warn starting with %q",
					msgWarning, warnings, tt.wantWarning)
			}
			records := slices.Concat(failed, rec.records("rclone output"), warnings)
			for _, r := range records {
				for key, value := range r.attrs {
					if text, ok := value.(string); ok && strings.Contains(text, word) {
						t.Errorf("record %q: %s = %q, want the secret masked", r.msg,
							key, text)
					}
				}
			}
			files := filesOf(t, dst)
			if tt.copied {
				want := map[string]string{"a.txt": "alpha", endsTarget: "bravo",
					"sub/c.txt": "charlie"}
				if !reflect.DeepEqual(files, want) {
					t.Errorf("files of dst = %v, want %v", files, want)
				}
			} else if files["extra.txt"] != "extra" {
				t.Errorf("files of dst = %v, want extra.txt kept", files)
			}
			checkToken(t, rt.StateDir)
			checkClosed(t)
			waitGoroutines(t, before)
		})
	}
}

// An error of the saving of the token: a successful run has it in Report.Warnings and
// in the record rclone token save failed; a failed run writes rclone token save failed
// for each error of each attempt and rclone warning for each other warning only.
func TestSource_Run_tokenSaveFailed(t *testing.T) {
	const tokenRef = "plain:token"
	tests := []struct {
		name string
		mode string
		// broken writes a broken token file; otherwise the path of the token file is
		// a directory, which fails the saving.
		broken  bool
		wantErr bool
	}{
		{name: "successful run"},
		{name: "failed run", mode: modeFailAll, wantErr: true},
		{name: "failed run with a broken file", mode: modeFailAll, broken: true,
			wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			putFiles(t, src, map[string]string{"a.txt": "a"})
			mkdirs(t, dst)
			rec := &logRecorder{}
			rt := newRuntime(t, rec, map[secret.Ref]string{
				tokenRef: `{"access_token":"initial","token_type":"Bearer"}`})
			path := filepath.Join(rt.StateDir, "rclone", "t", "s.token.json")
			refresh := "true"
			if tt.broken {
				refresh = ""
				mkdirs(t, filepath.Dir(path))
				if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				mkdirs(t, path)
			}
			s := testSource(Config{Remote: Remote{Type: endsBackend,
				Options: map[string]string{"mode": tt.mode, "refresh": refresh},
				Secrets: map[string]secret.Ref{"token": tokenRef}}, Path: src,
				Flags: map[string]string{"low_level_retries": "1"}})
			got, err := s.Run(context.Background(), rt, dst)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Source.Run() error = %v, want error %v", err, tt.wantErr)
			}
			saveFailed := rec.records(msgTokenSaveFailed)
			warnings := rec.records(msgWarning)
			if tt.broken {
				if len(saveFailed) != 0 {
					t.Errorf("records %q = %v, want none", msgTokenSaveFailed, saveFailed)
				}
				var first string
				if len(warnings) > 0 {
					first, _ = warnings[0].attrs[keyWarning].(string)
				}
				if len(warnings) != 1 || warnings[0].level != slog.LevelWarn ||
					!strings.Contains(first, path) {
					t.Errorf("records %q = %v, want one of level warn about %s",
						msgWarning, warnings, path)
				}
				return
			}
			attempts := endsCount(endsOpens, src)
			if tt.wantErr && attempts < 2 {
				t.Fatalf("attempts = %d, want at least two", attempts)
			}
			// finish saves the token before and after Close, both fail
			wantSaves := slices.Repeat([]int{2}, attempts)
			if saves := perAttempt(rec, msgTokenSaveFailed); !slices.Equal(saves,
				wantSaves) {
				t.Fatalf("records %q per attempt = %v, want %v", msgTokenSaveFailed,
					saves, wantSaves)
			}
			for _, r := range saveFailed {
				if text, _ := r.attrs[keyError].(string); r.level != slog.LevelWarn ||
					text == "" {
					t.Errorf("record %q = %v, want warn with %s", msgTokenSaveFailed, r,
						keyError)
				}
			}
			text, _ := saveFailed[0].attrs[keyError].(string)
			for _, w := range warnings {
				if value, _ := w.attrs[keyWarning].(string); strings.HasPrefix(value,
					"save token: ") {
					t.Errorf("record %q = %v, want no error of the saving", msgWarning, w)
				}
			}
			if tt.wantErr {
				return
			}
			if len(warnings) != 0 {
				t.Errorf("records %q = %v, want none for a successful run", msgWarning,
					warnings)
			}
			want := "save token: " + text
			found := false
			for _, w := range got.Warnings {
				found = found || w == want
			}
			if !found {
				t.Errorf("Warnings = %q, want %q", got.Warnings, want)
			}
		})
	}
}
