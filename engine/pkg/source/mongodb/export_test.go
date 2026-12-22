// cspell:ignore mongoconn mongoexport oplog

package mongodb

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// docLine is a document of canonical extended JSON with an ObjectId, a Date and a
// Decimal128, as mongoexport writes it.
const docLine = `{"_id":{"$oid":"6650a1b2c3d4e5f601234567"},` +
	`"at":{"$date":{"$numberLong":"1714979289123"}},` +
	`"price":{"$numberDecimal":"1234.5678"}}` + "\n"

// errExport is the error of a failed fake export.
var errExport = errors.New("export failed")

// jsonSteps returns steps whose dump writes data into w, or fails with err.
func jsonSteps(w io.Writer, data string, err error) steps {
	return steps{
		tool: toolExport,
		init: func() (func(), error) { return func() {}, nil },
		dump: func() error {
			if err != nil {
				return err
			}
			_, writeErr := io.WriteString(w, data)
			return writeErr
		},
		interrupt: func() {},
		tracker:   newTracker(),
	}
}

// newExporter returns an exporter over the lister with the exclusions of the
// collections whose steps write the data of the collection by its name or fail with
// errExport for a collection in fail.
func newExporter(t *testing.T, l lister, exclude []string, data map[string]string,
	fail ...string) exporter {
	t.Helper()
	return exporter{srv: l, filter: filter(t, nil, exclude), log: slog.New(&records{}),
		steps: func(_, collection string, w io.Writer) steps {
			if slices.Contains(fail, collection) {
				return jsonSteps(w, "", errExport)
			}
			return jsonSteps(w, data[collection], nil)
		}}
}

func TestJSONProblems(t *testing.T) {
	tests := []struct {
		name    string
		archive *bool
		oplog   *bool
		want    []config.Problem
	}{
		{name: "absent"},
		{name: "false", archive: ptr(false), oplog: ptr(false)},
		{
			name:    "archive",
			archive: ptr(true),
			want: []config.Problem{{Path: "format",
				Message: "json does not support archive"}},
		},
		{
			name:  "oplog",
			oplog: ptr(true),
			want: []config.Problem{{Path: "format",
				Message: "json does not support oplog"}},
		},
		{
			name:    "both",
			archive: ptr(true),
			oplog:   ptr(true),
			want: []config.Problem{{Path: "format",
				Message: "json does not support archive and oplog"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := jsonProblems(tt.archive, tt.oplog)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("jsonProblems() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestSteps_run_exportNotStopped(t *testing.T) {
	shortTimes(t)
	f := newFake(t)
	f.never = true
	st := f.steps()
	st.tool = toolExport
	rec := &records{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := st.run(ctx, slog.New(rec), "db")
	if !errors.Is(err, errExportNotStopped) || errors.Is(err, errNotStopped) {
		t.Errorf("run() error = %v, want %v and not %v", err, errExportNotStopped,
			errNotStopped)
	}
	if !strings.HasPrefix(err.Error(), "mongoexport did not stop within ") {
		t.Errorf("run() error = %q, want the text of mongoexport", err)
	}
	if !rec.has(msgExportNotStopped) || rec.has(msgNotStopped) {
		t.Errorf("records = %v, want %q only", rec.msgs, msgExportNotStopped)
	}
}

func TestExporter_exportDatabase_notStopped(t *testing.T) {
	shortTimes(t)
	f := newFake(t)
	f.never = true
	started := make(chan struct{})
	e := newExporter(t, fakeLister{"app": {{Name: "items", Type: "collection"}}}, nil,
		nil)
	e.steps = func(_, _ string, _ io.Writer) steps {
		st := f.steps()
		st.tool = toolExport
		inner := st.dump
		st.dump = func() error {
			close(started)
			return inner()
		}
		return st
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	dst := t.TempDir()
	_, _, _, err := e.exportDatabase(ctx, dst, "app", plan{})
	if !errors.Is(err, errExportNotStopped) {
		t.Fatalf("exportDatabase() error = %v, want %v", err, errExportNotStopped)
	}
	if _, statErr := os.Stat(filepath.Join(dst, "app.part")); statErr != nil {
		t.Errorf("the part of the instance that did not stop: %v, want it in place",
			statErr)
	}
	key, err := physical(dst, "app")
	if err != nil {
		t.Fatal(err)
	}
	if _, held := running.Load(key); !held {
		t.Error("the key of the database is free, want it held by the instance")
	}
}

func TestExporter_run(t *testing.T) {
	list := []mongoconn.Collection{{Name: "items", Type: "collection"},
		{Name: "empty", Type: "collection"}, {Name: "tmp_x", Type: "collection"},
		{Name: "recent", Type: typeView}, {Name: "ts", Type: typeTimeseries},
		{Name: "system.views", Type: "collection"}}
	dst := t.TempDir()
	stale := filepath.Join(dst, "gone_db")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	e := newExporter(t, fakeLister{"app": list,
		"views": {{Name: "v", Type: typeView}}}, []string{"tmp_.*"},
		map[string]string{"items": docLine + docLine, "ts": docLine})
	report, err := e.run(context.Background(), dst, []string{"app", "views"}, nil)
	if err != nil {
		t.Fatalf("run() error = %v", err)
	}
	if got, want := names(t, dst), []string{"app"}; !slices.Equal(got, want) {
		t.Errorf("entries of dst = %v, want %v: the stale directory is removed", got,
			want)
	}
	want := []string{"empty.json", "items.json", "ts.json"}
	if got := names(t, filepath.Join(dst, "app")); !slices.Equal(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}
	for _, sk := range []source.SkippedItem{
		{Name: "app.recent", Reason: reasonView},
		{Name: "views.v", Reason: reasonView},
		{Name: "app.tmp_x", Reason: "matched by collections_exclude"},
		{Name: "views", Reason: reasonNoCollections},
	} {
		if !slices.Contains(report.SkippedItems, sk) {
			t.Errorf("skipped items %v have no %v", report.SkippedItems, sk)
		}
	}
	if report.Files != 3 || len(report.Artifacts) != 1 ||
		report.Artifacts[0].Kind != source.KindTree {
		t.Errorf("report = %+v, want 3 files in one directory", report)
	}
}

func TestExporter_run_vanished(t *testing.T) {
	both := []mongoconn.Collection{{Name: "items", Type: "collection"},
		{Name: "gone", Type: "collection"}}
	// The lists: the plan, the start of the database, the check after the failure.
	e := newExporter(t, newScripted(map[string][][]mongoconn.Collection{
		"app": {both, both, both[:1]}}), nil, map[string]string{"items": docLine},
		"gone")
	dst := t.TempDir()
	report, err := e.run(context.Background(), dst, []string{"app"}, nil)
	if err != nil {
		t.Fatalf("run() error = %v", err)
	}
	got, want := names(t, filepath.Join(dst, "app")), []string{"items.json"}
	if !slices.Equal(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}
	warnings := []string{"app: collections dropped during the dump: gone"}
	if !slices.Equal(report.Warnings, warnings) {
		t.Errorf("warnings = %v, want %v", report.Warnings, warnings)
	}
}

func TestExporter_run_droppedEmpty(t *testing.T) {
	both := []mongoconn.Collection{{Name: "empty", Type: "collection"},
		{Name: "gone", Type: "collection"}, {Name: "items", Type: "collection"}}
	// The lists: the plan, the start of the database, the checks of the empty files of
	// empty and of gone, which an empty query exports after its drop.
	e := newExporter(t, newScripted(map[string][][]mongoconn.Collection{
		"app": {both, both, both, {both[0], both[2]}}}), nil,
		map[string]string{"items": docLine})
	dst := t.TempDir()
	report, err := e.run(context.Background(), dst, []string{"app"}, nil)
	if err != nil {
		t.Fatalf("run() error = %v", err)
	}
	got, want := names(t, filepath.Join(dst, "app")), []string{"empty.json", "items.json"}
	if !slices.Equal(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}
	warnings := []string{"app: collections dropped during the dump: gone"}
	if !slices.Equal(report.Warnings, warnings) {
		t.Errorf("warnings = %v, want %v", report.Warnings, warnings)
	}
}

func TestExporter_run_failed(t *testing.T) {
	list := []mongoconn.Collection{{Name: "items", Type: "collection"},
		{Name: "bad", Type: "collection"}}
	dst := t.TempDir()
	previous := filepath.Join(dst, "app")
	if err := os.MkdirAll(previous, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(previous, "items.json")
	if err := os.WriteFile(marker, []byte(docLine), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newExporter(t, fakeLister{"app": list}, nil,
		map[string]string{"items": docLine}, "bad")
	_, _, _, err := e.exportDatabase(context.Background(), dst, "app", plan{})
	if !errors.Is(err, errExport) ||
		!strings.Contains(err.Error(), `collection "bad"`) {
		t.Fatalf("exportDatabase() error = %v, want %v of the collection bad", err,
			errExport)
	}
	if got, want := names(t, dst), []string{"app"}; !slices.Equal(got, want) {
		t.Errorf("entries of dst = %v, want %v: no temporary directory", got, want)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != docLine {
		t.Errorf("previous file = %q, %v, want it kept", data, err)
	}
}

func TestExporter_run_badFile(t *testing.T) {
	e := newExporter(t, fakeLister{"app": {{Name: "items", Type: "collection"}}}, nil,
		map[string]string{"items": "not json\n"})
	dst := t.TempDir()
	_, _, _, err := e.exportDatabase(context.Background(), dst, "app", plan{})
	if !errors.Is(err, errNotExtJSON) {
		t.Fatalf("exportDatabase() error = %v, want %v", err, errNotExtJSON)
	}
	if got := names(t, dst); len(got) != 0 {
		t.Errorf("entries of dst = %v, want none", got)
	}
}

func TestExporter_run_onlyViews(t *testing.T) {
	e := newExporter(t, fakeLister{"views": {{Name: "v", Type: typeView}}}, nil, nil)
	report, err := e.run(context.Background(), t.TempDir(), []string{"views"}, nil)
	if !errors.Is(err, dump.ErrNoItems) {
		t.Errorf("run() error = %v, want %v", err, dump.ErrNoItems)
	}
	want := source.SkippedItem{Name: "views.v", Reason: reasonView}
	if !slices.Contains(report.SkippedItems, want) {
		t.Errorf("skipped items %v have no %v", report.SkippedItems, want)
	}
}

func TestCheckJSONFile(t *testing.T) {
	long := `{"s":"` + strings.Repeat("x", 3*lastChunk) + `"}` + "\n"
	tests := []struct {
		name    string
		data    *string // nil makes a directory instead of the file
		wantErr error
	}{
		{name: "empty", data: ptr("")},
		{name: "one document", data: ptr(docLine)},
		{name: "documents",
			data: ptr(docLine + `{"n":{"$numberInt":"1"}}` + "\n" + docLine)},
		{name: "long last line", data: ptr(docLine + long)},
		{name: "long first line", data: ptr(long + docLine)},
		{name: "no line break", data: ptr(strings.TrimSuffix(docLine, "\n")),
			wantErr: errNoNewline},
		{name: "no final line break", data: ptr(docLine + `{"n":1}`),
			wantErr: errNoNewline},
		{name: "bad first line", data: ptr("{\n" + docLine), wantErr: errNotExtJSON},
		{name: "bad last line", data: ptr(docLine + `{"a":` + "\n"),
			wantErr: errNotExtJSON},
		{name: "relaxed date", data: ptr(`{"d":{"$date":"2024-05-06T07:08:09.123Z"}}` +
			"\n"), wantErr: errNotExtJSON},
		{name: "directory", wantErr: errNoFile},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "c.json")
			if tt.data == nil {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte(*tt.data), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := checkJSONFile(path); !errors.Is(err, tt.wantErr) {
				t.Errorf("checkJSONFile() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestLastLine(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{name: "one line", data: "a\n", want: "a"},
		{name: "empty last line", data: "a\n\n", want: ""},
		{name: "line of a chunk", data: "a\n" + strings.Repeat("b", lastChunk) + "\n",
			want: strings.Repeat("b", lastChunk)},
		{name: "line over chunks",
			data: "a\n" + strings.Repeat("c", 2*lastChunk+7) + "\n",
			want: strings.Repeat("c", 2*lastChunk+7)},
		{name: "whole file", data: strings.Repeat("d", lastChunk+1) + "\n",
			want: strings.Repeat("d", lastChunk+1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := lastLine(strings.NewReader(tt.data), int64(len(tt.data)))
			if err != nil {
				t.Fatalf("lastLine() error = %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("lastLine() = %d bytes, want %d", len(got), len(tt.want))
			}
		})
	}
}

func TestStoppable_Write(t *testing.T) {
	var buf strings.Builder
	s := &stoppable{w: &buf}
	if _, err := s.Write([]byte("a")); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	s.stop()
	s.stop()
	if _, err := s.Write([]byte("b")); !errors.Is(err, errExportStopped) {
		t.Errorf("Write() after stop error = %v, want %v", err, errExportStopped)
	}
	if buf.String() != "a" {
		t.Errorf("written = %q, want a", buf.String())
	}
}

func TestHangup(t *testing.T) {
	tests := []struct {
		name      string
		set       bool // set the client
		setFirst  bool // before the stops
		stopCount int
		want      int32
	}{
		{name: "stop without client", stopCount: 2},
		{name: "set, then stop", set: true, setFirst: true, stopCount: 2, want: 1},
		{name: "stop, then set", set: true, stopCount: 2, want: 1},
		{name: "set without stop", set: true, setFirst: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			done := make(chan struct{}, 2)
			disconnect := func() {
				calls.Add(1)
				done <- struct{}{}
			}
			h := &hangup{}
			if tt.set && tt.setFirst {
				h.set(disconnect)
			}
			for range tt.stopCount {
				h.stop()
			}
			if tt.set && !tt.setFirst {
				h.set(disconnect)
			}
			if tt.want > 0 {
				<-done
			}
			// A second call, if any, would come as quickly as the first.
			time.Sleep(10 * time.Millisecond)
			if got := calls.Load(); got != tt.want {
				t.Errorf("disconnections = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestSteps_run_interruptBeforeAttach(t *testing.T) {
	// A started tracker, as that of exportSteps: the stop interrupts at the cancel,
	// with no Attach, long before disconnectAfter.
	tr := newTracker()
	tr.once.Do(func() { close(tr.started) })
	released := make(chan struct{})
	var once sync.Once
	st := steps{
		tool: toolExport,
		init: func() (func(), error) { return func() {}, nil },
		dump: func() error {
			<-released
			return errExportStopped
		},
		interrupt: func() { once.Do(func() { close(released) }) },
		tracker:   tr,
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, cancel)
	start := time.Now()
	err := st.run(ctx, slog.New(&records{}), "db")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("run() error = %v, want %v", err, context.Canceled)
	}
	if elapsed := time.Since(start); elapsed >= disconnectAfter/2 {
		t.Errorf("run() returned after %v, want well within %v", elapsed,
			disconnectAfter)
	}
}

func TestExportSteps_interruptBeforeInit(t *testing.T) {
	st := exportSteps(nil, slog.New(&records{}), "db", "c", io.Discard)
	select {
	case <-st.tracker.started:
	default:
		t.Fatal("tracker not started: the stop would wait for Attach")
	}
	// The stop and the wait of run call interrupt even when init failed: no client, no
	// panic.
	st.interrupt()
	st.interrupt()
}
