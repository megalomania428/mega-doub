// cspell:ignore synctest

package dump

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// itemLog returns a logger that writes JSON records to a buffer and a function that
// returns the records without the time, with a set duration_ms as "set".
func itemLog(t *testing.T) (*slog.Logger, func() []map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	log := logging.New(&buf, slog.LevelDebug, logging.FormatJSON)
	return log, func() []map[string]any {
		var records []map[string]any
		dec := json.NewDecoder(bytes.NewReader(buf.Bytes()))
		for dec.More() {
			var r map[string]any
			if err := dec.Decode(&r); err != nil {
				t.Fatalf("decode record: %v", err)
			}
			delete(r, "time")
			if d, ok := r["duration_ms"].(float64); ok && d >= 0 {
				r["duration_ms"] = "set"
			}
			records = append(records, r)
		}
		return records
	}
}

// writeItem returns a Work that writes <dir>/<item>.sql with the name of the item.
func writeItem(dir string) Work {
	return func(_ context.Context, item string) ([]source.Artifact, error) {
		path, err := Path(dir, item, Form{Suffix: ".sql"})
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, []byte(item), 0o600); err != nil {
			return nil, err
		}
		return []source.Artifact{{Path: path, Kind: source.KindSQL,
			Bytes: int64(len(item))}}, nil
	}
}

// TestRunItems_parallel checks the limit by the number of the running calls of work:
// every call waits at a gate until the test sees the running calls.
func TestRunItems_parallel(t *testing.T) {
	tests := []struct {
		name     string
		items    int
		parallel int
	}{
		{name: "over the limit", items: 5, parallel: 2},
		{name: "one at a time", items: 3, parallel: 1},
		{name: "under the limit", items: 2, parallel: 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				running, highest, calls := 0, 0, 0
				gate := make(chan struct{})
				work := func(context.Context, string) ([]source.Artifact, error) {
					mu.Lock()
					running++
					calls++
					highest = max(highest, running)
					mu.Unlock()
					defer func() {
						mu.Lock()
						running--
						mu.Unlock()
					}()
					<-gate
					return nil, nil
				}
				var items []string
				for i := range tt.items {
					items = append(items, fmt.Sprintf("i%d", i))
				}
				done := make(chan error)
				go func() {
					_, err := RunItems(t.Context(), t.TempDir(), items, work,
						WithParallel(tt.parallel))
					done <- err
				}()
				synctest.Wait()
				mu.Lock()
				want := min(tt.items, tt.parallel)
				if running != want || calls != want {
					t.Errorf("running = %d, calls = %d, want %d", running, calls, want)
				}
				mu.Unlock()
				close(gate)
				if err := <-done; err != nil {
					t.Errorf("RunItems() error = %v", err)
				}
				if highest != want || calls != tt.items {
					t.Errorf("highest = %d, calls = %d, want %d, %d", highest, calls,
						want, tt.items)
				}
			})
		})
	}
}

// TestRunItems_failure checks that a failed item does not stop the others, the report
// and the error with the failed items, and the records of the items.
func TestRunItems_failure(t *testing.T) {
	dir := t.TempDir()
	log, records := itemLog(t)
	write := writeItem(dir)
	work := func(ctx context.Context, item string) ([]source.Artifact, error) {
		switch item {
		case "b":
			return nil, errors.New("boom")
		case "c":
			artifacts, _ := write(ctx, item)
			return artifacts, fmt.Errorf("sync: %w", ErrPublished)
		}
		return write(ctx, item)
	}
	report, err := RunItems(t.Context(), dir, []string{"a", "b", "c", "dd"}, work,
		WithLogger(log))
	if err == nil || err.Error() != "2 items failed: b, c" {
		t.Errorf("RunItems() error = %v, want 2 items failed: b, c", err)
	}
	want := &source.Report{Artifacts: []source.Artifact{
		{Path: filepath.Join(dir, "a.sql"), Kind: source.KindSQL, Bytes: 1},
		{Path: filepath.Join(dir, "dd.sql"), Kind: source.KindSQL, Bytes: 2}},
		Bytes: 3, Files: 2}
	if !reflect.DeepEqual(report, want) {
		t.Errorf("RunItems() report = %+v, want %+v", report, want)
	}
	wantRecords := []map[string]any{
		{"level": "INFO", "msg": "source item completed", "item": "a", "bytes": 1.0,
			"duration_ms": "set"},
		{"level": "ERROR", "msg": "source item failed", "item": "b", "error": "boom"},
		{"level": "ERROR", "msg": "source item failed", "item": "c",
			"error": "sync: artifact published"},
		{"level": "INFO", "msg": "source item completed", "item": "dd", "bytes": 2.0,
			"duration_ms": "set"},
	}
	if got := records(); !reflect.DeepEqual(got, wantRecords) {
		t.Errorf("records = %v, want %v", got, wantRecords)
	}
}

// TestRunItems_failedNames checks that the error names only the first failed items.
func TestRunItems_failedNames(t *testing.T) {
	work := func(context.Context, string) ([]source.Artifact, error) {
		return nil, errors.New("boom")
	}
	_, err := RunItems(t.Context(), t.TempDir(), []string{"a", "b", "c", "d", "e"}, work,
		WithParallel(3))
	if err == nil || err.Error() != "5 items failed: a, b, c" {
		t.Errorf("RunItems() error = %v, want 5 items failed: a, b, c", err)
	}
}

// TestRunItems_cancelBefore checks that no item starts after the cancellation.
func TestRunItems_cancelBefore(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "old.sql")
	writeFile(t, stale, "old")
	log, records := itemLog(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	called := false
	work := func(context.Context, string) ([]source.Artifact, error) {
		called = true
		return nil, nil
	}
	_, err := RunItems(ctx, dir, []string{"a"}, work, WithLogger(log),
		WithForms(Form{Suffix: ".sql"}))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("RunItems() error = %v, want context.Canceled", err)
	}
	if called {
		t.Error("work was called after the cancellation")
	}
	if got := records(); len(got) != 0 {
		t.Errorf("records = %v, want none", got)
	}
	if got := readFile(t, stale); got != "old" {
		t.Errorf("stale artifact = %q, want it kept", got)
	}
}

// TestRunItems_cancelDuring checks that the started item gets the cancelled context,
// writes no failed record, the next items do not start and the cleanup does not run.
func TestRunItems_cancelDuring(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		stale := filepath.Join(dir, "old.sql")
		writeFile(t, stale, "old")
		log, records := itemLog(t)
		ctx, cancel := context.WithCancel(t.Context())
		var started []string
		work := func(ctx context.Context, item string) ([]source.Artifact, error) {
			started = append(started, item)
			<-ctx.Done()
			return nil, fmt.Errorf("dump %s: %w", item, ctx.Err())
		}
		done := make(chan error)
		go func() {
			_, err := RunItems(ctx, dir, []string{"a", "b", "c"}, work, WithLogger(log),
				WithForms(Form{Suffix: ".sql"}))
			done <- err
		}()
		synctest.Wait()
		cancel()
		err := <-done
		if !errors.Is(err, context.Canceled) {
			t.Errorf("RunItems() error = %v, want context.Canceled", err)
		}
		if !reflect.DeepEqual(started, []string{"a"}) {
			t.Errorf("started = %v, want [a]", started)
		}
		if got := records(); len(got) != 0 {
			t.Errorf("records = %v, want none", got)
		}
		if got := readFile(t, stale); got != "old" {
			t.Errorf("stale artifact = %q, want it kept", got)
		}
	})
}

// TestRunItems_cleanup checks the cleanup: the artifacts of a removed or excluded item,
// a broken link of a removed item and the other form of an item that succeeded go; the
// artifacts of a failed item, the own files of the source, the parts and the foreign
// names stay.
func TestRunItems_cleanup(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "target.sql")
	writeFile(t, outside, "target")
	for _, name := range []string{"_globals.sql", "a.sql", "b.sql", "foreign%zz.sql",
		"gone.sql", "notes.txt", "skip.sql", "x.sql.part"} {
		writeFile(t, filepath.Join(dir, name), name)
	}
	for _, name := range []string{".a.old", "a", "b"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, name, "toc.dat"), name)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.sql")); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	if err := os.Symlink(missing, filepath.Join(dir, "dead")); err != nil {
		t.Fatal(err)
	}
	filter, err := NewFilter(Patterns{Key: "databases_include"},
		Patterns{Key: "databases_exclude", Values: []string{"skip"}})
	if err != nil {
		t.Fatal(err)
	}
	log, records := itemLog(t)
	write := writeItem(dir)
	work := func(ctx context.Context, item string) ([]source.Artifact, error) {
		if item == "b" {
			return nil, errors.New("boom")
		}
		return write(ctx, item)
	}
	report, err := RunItems(t.Context(), dir, []string{"a", "b", "skip"}, work,
		WithFilter(filter), WithLogger(log),
		WithForms(Form{Suffix: ".sql"}, Form{Dir: true}))
	if err == nil || err.Error() != "1 items failed: b" {
		t.Errorf("RunItems() error = %v, want 1 items failed: b", err)
	}
	wantSkipped := []source.SkippedItem{{Name: "skip",
		Reason: "matched by databases_exclude"}}
	if !reflect.DeepEqual(report.SkippedItems, wantSkipped) {
		t.Errorf("SkippedItems = %v, want %v", report.SkippedItems, wantSkipped)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	wantNames := []string{".a.old", "_globals.sql", "a.sql", "b", "b.sql",
		"foreign%zz.sql", "notes.txt", "x.sql.part"}
	if !reflect.DeepEqual(names, wantNames) {
		t.Errorf("entries = %v, want %v", names, wantNames)
	}
	if got := readFile(t, outside); got != "target" {
		t.Errorf("target of the link = %q, want it kept", got)
	}
	var removed []map[string]any
	for _, r := range records() {
		if r["msg"] == "source item removed" {
			removed = append(removed, r)
		}
	}
	record := func(item, name string) map[string]any {
		return map[string]any{"level": "INFO", "msg": "source item removed", "item": item,
			"path": filepath.Join(dir, name)}
	}
	wantRemoved := []map[string]any{record("a", "a"), record("dead", "dead"),
		record("gone", "gone.sql"), record("link", "link.sql"),
		record("skip", "skip.sql")}
	if !reflect.DeepEqual(removed, wantRemoved) {
		t.Errorf("removed records = %v, want %v", removed, wantRemoved)
	}
}

// TestRunItems_cleanupDenied checks that a link whose target cannot be checked stays:
// the denied access does not prove that the target is missing.
func TestRunItems_cleanupDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a closed directory")
	}
	dir := t.TempDir()
	closed := filepath.Join(t.TempDir(), "closed")
	if err := os.Mkdir(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(closed, "old.sql"), "old")
	link := filepath.Join(dir, "old.sql")
	if err := os.Symlink(filepath.Join(closed, "old.sql"), link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	_, err := RunItems(t.Context(), dir, []string{"a"}, writeItem(dir),
		WithForms(Form{Suffix: ".sql"}))
	if err != nil {
		t.Fatalf("RunItems() error = %v", err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Errorf("link: %v, want it kept", err)
	}
}

// TestRunItems_noItems checks that an empty selection is ErrNoItems with the skipped
// items, without a call of work and without the cleanup.
func TestRunItems_noItems(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "app.sql")
	writeFile(t, stale, "old")
	filter, err := NewFilter(Patterns{Key: "databases_include", Values: []string{"apx"}},
		Patterns{Key: "databases_exclude"}, "template0")
	if err != nil {
		t.Fatal(err)
	}
	work := func(context.Context, string) ([]source.Artifact, error) {
		t.Error("work was called")
		return nil, nil
	}
	report, err := RunItems(t.Context(), dir, []string{"template0", "app"}, work,
		WithFilter(filter), WithForms(Form{Suffix: ".sql"}))
	if !errors.Is(err, ErrNoItems) {
		t.Errorf("RunItems() error = %v, want ErrNoItems", err)
	}
	want := []source.SkippedItem{{Name: "template0", Reason: ReasonSystem},
		{Name: "app", Reason: "not matched by databases_include"}}
	if report == nil || !reflect.DeepEqual(report.SkippedItems, want) {
		t.Errorf("RunItems() report = %+v, want SkippedItems %v", report, want)
	}
	if got := readFile(t, stale); got != "old" {
		t.Errorf("artifact = %q, want it kept", got)
	}
}

// TestRunItems_cancelNoItems checks that the cancellation wins over an empty selection,
// so the runner sees the interruption.
func TestRunItems_cancelNoItems(t *testing.T) {
	filter, err := NewFilter(Patterns{Key: "databases_include", Values: []string{"x"}},
		Patterns{Key: "databases_exclude"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	work := func(context.Context, string) ([]source.Artifact, error) {
		t.Error("work was called")
		return nil, nil
	}
	_, err = RunItems(ctx, t.TempDir(), []string{"app"}, work, WithFilter(filter))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("RunItems() error = %v, want context.Canceled", err)
	}
}

// TestRunItems_sharedName checks that items with one file name in different forms are
// an error before any call of work, with the old artifacts and without the cleanup.
func TestRunItems_sharedName(t *testing.T) {
	tarFile, dirForm := Form{Suffix: ".tar"}, Form{Dir: true}
	tests := []struct {
		name  string
		items []string
		forms []Form
		want  string
	}{
		{name: "file and directory", items: []string{"foo", "foo.tar"},
			forms: []Form{tarFile, dirForm},
			want:  `items "foo" and "foo.tar" share the name "foo.tar"`},
		{name: "directory and file", items: []string{"foo.tar", "foo"},
			forms: []Form{tarFile, dirForm},
			want:  `items "foo.tar" and "foo" share the name "foo.tar"`},
		{name: "two file forms", items: []string{"a.tar", "a"},
			forms: []Form{{Suffix: ".gz"}, {Suffix: ".tar.gz"}},
			want:  `items "a.tar" and "a" share the name "a.tar.gz"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			old := filepath.Join(dir, "foo.tar")
			gone := filepath.Join(dir, "gone.tar")
			writeFile(t, old, "old")
			writeFile(t, gone, "gone")
			work := func(context.Context, string) ([]source.Artifact, error) {
				t.Error("work was called")
				return nil, nil
			}
			report, err := RunItems(t.Context(), dir, tt.items, work,
				WithForms(tt.forms...))
			if err == nil || err.Error() != tt.want {
				t.Errorf("RunItems() error = %v, want %q", err, tt.want)
			}
			if report == nil || len(report.Artifacts) != 0 {
				t.Errorf("RunItems() report = %+v, want an empty report", report)
			}
			for path, want := range map[string]string{old: "old", gone: "gone"} {
				if got := readFile(t, path); got != want {
					t.Errorf("%s = %q, want %q", path, got, want)
				}
			}
		})
	}
}

// TestRunItems_distinctNames checks that items without a shared file name run as usual,
// also when they differ only by case, and that no forms mean no check.
func TestRunItems_distinctNames(t *testing.T) {
	forms := []Form{{Suffix: ".tar"}, {Dir: true}}
	tests := []struct {
		name  string
		items []string
		opts  []ItemsOption
	}{
		{name: "other names", items: []string{"foo", "bar"},
			opts: []ItemsOption{WithForms(forms...)}},
		{name: "case only", items: []string{"foo", "FOO"},
			opts: []ItemsOption{WithForms(forms...)}},
		{name: "no forms", items: []string{"foo", "foo.tar"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var called []string
			work := func(_ context.Context, item string) ([]source.Artifact, error) {
				mu.Lock()
				defer mu.Unlock()
				called = append(called, item)
				return nil, nil
			}
			if _, err := RunItems(t.Context(), t.TempDir(), tt.items, work,
				tt.opts...); err != nil {
				t.Errorf("RunItems() error = %v, want nil", err)
			}
			slices.Sort(called)
			want := slices.Sorted(slices.Values(tt.items))
			if !slices.Equal(called, want) {
				t.Errorf("work items = %v, want %v", called, want)
			}
		})
	}
}

// TestRunItems_invalid checks the errors of the call.
func TestRunItems_invalid(t *testing.T) {
	work := func(context.Context, string) ([]source.Artifact, error) {
		t.Error("work was called")
		return nil, nil
	}
	tests := []struct {
		name  string
		dir   string
		items []string
		opts  []ItemsOption
		want  string
	}{
		{name: "parallel below 1", items: []string{"a"}, opts: []ItemsOption{
			WithParallel(0)}, want: "parallel is 0, it must be at least 1"},
		{name: "repeated item", items: []string{"a", "b", "a"},
			want: `item "a" is repeated`},
		{name: "relative directory", dir: "dumps", items: []string{"a"},
			want: `directory "dumps" is not absolute`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := tt.dir
			if dir == "" {
				dir = t.TempDir()
			}
			_, err := RunItems(t.Context(), dir, tt.items, work, tt.opts...)
			if err == nil || err.Error() != tt.want {
				t.Errorf("RunItems() error = %v, want %q", err, tt.want)
			}
		})
	}
}

// cancelOnRemoved is a log handler that cancels a context at the record of a removed
// item, as a cancellation that comes during the cleanup does.
type cancelOnRemoved struct{ cancel context.CancelFunc }

func (cancelOnRemoved) Enabled(context.Context, slog.Level) bool { return true }

func (h cancelOnRemoved) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "source item removed" {
		h.cancel()
	}
	return nil
}

func (h cancelOnRemoved) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h cancelOnRemoved) WithGroup(string) slog.Handler { return h }

// TestRunItems_cancelAtCleanupEnd checks that a cancellation during the removal of the
// last entry is an error, while what is already removed stays removed.
func TestRunItems_cancelAtCleanupEnd(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "old.sql")
	writeFile(t, stale, "old")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	log := slog.New(cancelOnRemoved{cancel})
	_, err := RunItems(ctx, dir, []string{"a"}, writeItem(dir),
		WithForms(Form{Suffix: ".sql"}), WithLogger(log))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("RunItems() error = %v, want context.Canceled", err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale artifact: %v, want it removed", err)
	}
}

// TestRunItems_failedThenCanceled checks that an item that failed with its own
// DeadlineExceeded before the cancellation has the record and is counted as failed,
// while the item stopped by the cancellation has neither.
func TestRunItems_failedThenCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log, records := itemLog(t)
		ctx, cancel := context.WithCancel(t.Context())
		work := func(ctx context.Context, item string) ([]source.Artifact, error) {
			if item == "a" {
				return nil, fmt.Errorf("query: %w", context.DeadlineExceeded)
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		done := make(chan error)
		go func() {
			_, err := RunItems(ctx, t.TempDir(), []string{"a", "b"}, work,
				WithParallel(2), WithLogger(log))
			done <- err
		}()
		synctest.Wait()
		cancel()
		err := <-done
		if !errors.Is(err, context.Canceled) {
			t.Errorf("RunItems() error = %v, want context.Canceled", err)
		}
		if want := "1 items failed: a\ncontext canceled"; err == nil ||
			err.Error() != want {
			t.Errorf("RunItems() error = %v, want %q", err, want)
		}
		want := []map[string]any{{"level": "ERROR", "msg": "source item failed",
			"item": "a", "error": "query: context deadline exceeded"}}
		if got := records(); !reflect.DeepEqual(got, want) {
			t.Errorf("records = %v, want %v", got, want)
		}
	})
}

// TestRunItems_cleanupLinkToSpecial checks that a link to a FIFO is not an artifact
// of any form and stays, while a link to a file of a gone item is removed.
func TestRunItems_cleanupLinkToSpecial(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	fifo := filepath.Join(outside, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		if errors.Is(err, errors.ErrUnsupported) {
			t.Skip("no named pipes")
		}
		t.Fatal(err)
	}
	file := filepath.Join(outside, "file.sql")
	writeFile(t, file, "file")
	if err := os.Symlink(fifo, filepath.Join(dir, "old.sql")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fifo, filepath.Join(dir, "legacy")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, filepath.Join(dir, "gone.sql")); err != nil {
		t.Fatal(err)
	}
	_, err := RunItems(t.Context(), dir, []string{"a"}, writeItem(dir),
		WithForms(Form{Suffix: ".sql"}, Form{Dir: true}))
	if err != nil {
		t.Fatalf("RunItems() error = %v", err)
	}
	for name, want := range map[string]bool{"old.sql": true, "legacy": true,
		"gone.sql": false} {
		_, err := os.Lstat(filepath.Join(dir, name))
		if kept := err == nil; kept != want {
			t.Errorf("%s kept = %v, want %v", name, kept, want)
		}
	}
}

// TestRunItems_emptyName checks that an item whose name cannot be encoded is a failed
// item: it gets the record and the place in the error, and work is not called for it.
func TestRunItems_emptyName(t *testing.T) {
	dir := t.TempDir()
	log, records := itemLog(t)
	var called []string
	write := writeItem(dir)
	work := func(ctx context.Context, item string) ([]source.Artifact, error) {
		called = append(called, item)
		return write(ctx, item)
	}
	_, err := RunItems(t.Context(), dir, []string{"", "a"}, work, WithLogger(log))
	if err == nil || err.Error() != "1 items failed: " {
		t.Errorf("RunItems() error = %v, want %q", err, "1 items failed: ")
	}
	if !slices.Equal(called, []string{"a"}) {
		t.Errorf("work items = %v, want [a]", called)
	}
	_, nameErr := FileName("")
	want := []map[string]any{
		{"level": "ERROR", "msg": "source item failed", "item": "",
			"error": nameErr.Error()},
		{"level": "INFO", "msg": "source item completed", "item": "a", "bytes": 1.0,
			"duration_ms": "set"},
	}
	if got := records(); !reflect.DeepEqual(got, want) {
		t.Errorf("records = %v, want %v", got, want)
	}
}
