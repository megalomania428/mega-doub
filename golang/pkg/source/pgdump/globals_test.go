// cspell:ignore dumpall PGDM PGDMP pgconn pgdump unrestrict

package pgdump

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// globalsCut is globalsDump without the marker of its end.
const globalsCut = "--\n-- PostgreSQL database cluster dump\n--\n\n\\restrict k2\n\n" +
	"CREATE ROLE app;\n\n\\unrestrict k2\n\n"

// globalsArgs are the arguments of every run of pg_dumpall.
var globalsArgs = []string{"--globals-only", "-w"}

// itemRecords returns the records with the message msg and the field item.
func itemRecords(t *testing.T, rec *logRecorder, msg, item string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range rec.records(t, msg) {
		if r["item"] == item {
			out = append(out, r)
		}
	}
	return out
}

func TestSource_Run_globals(t *testing.T) {
	alpha := customDump("alpha")
	tests := []struct {
		name        string
		c           Config
		globals     *outcome
		alphaFails  bool   // pg_dump prints a custom dump without PGDMP
		old         bool   // dst holds the previous _globals.sql "old"
		wantErr     string // the whole error, nil when empty and wantErrPart is empty
		wantErrPart string // the end of the error after "_globals: "
		wantFile    string // _globals.sql after the run
		wantFailed  string // a part of the error of the record of _globals that failed
		wantCalls   []call
		wantStderr  []string // lines of postgres output of pg_dumpall
	}{
		{
			name: "by default, with password and without args",
			c: Config{Config: pgconn.Config{Password: passRef},
				Args: []string{"--no-owner"}},
			old: true, wantFile: globalsDump,
			wantCalls: []call{{password: testPassword, args: globalsArgs}},
		},
		{
			name: "explicit true", c: Config{Globals: ptr(true)}, wantFile: globalsDump,
			wantCalls: []call{{args: globalsArgs}},
		},
		{
			name: "without the marker", globals: &outcome{stdout: []byte(globalsCut)},
			old: true, wantErr: "_globals: check tail failed", wantFile: "old",
			wantFailed: "check tail failed", wantCalls: []call{{args: globalsArgs}},
		},
		{
			name: "failed pg_dumpall",
			globals: &outcome{stdout: []byte(globalsCut),
				stderr: "pg_dumpall: error: permission denied\n", code: 1},
			old: true, wantErrPart: "exit code 1", wantFile: "old",
			wantFailed: "exit code 1", wantCalls: []call{{args: globalsArgs}},
			wantStderr: []string{"pg_dumpall: error: permission denied"},
		},
		{
			name: "both fail", globals: &outcome{stdout: []byte(globalsCut)},
			alphaFails: true, wantErr: "_globals: check tail failed\n1 items failed: alpha",
			wantFile: "<absent>", wantFailed: "check tail failed",
			wantCalls: []call{{args: globalsArgs}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.databases = []string{"alpha"}
			f.outcomes = map[string]outcome{"alpha": {stdout: alpha}}
			if tt.alphaFails {
				f.outcomes["alpha"] = outcome{stdout: []byte("PGDM")}
			}
			f.globals = tt.globals
			dst := t.TempDir()
			file := filepath.Join(dst, "_globals.sql")
			if tt.old {
				writeFile(t, file, "old")
			}
			got, rec, err := runWith(t, tt.c, f, dst)
			switch {
			case tt.wantErrPart != "":
				if err == nil || !strings.HasPrefix(err.Error(), "_globals: ") ||
					!strings.Contains(err.Error(), tt.wantErrPart) {
					t.Errorf("Source.Run() error = %v, want _globals: ... %s", err,
						tt.wantErrPart)
				}
			case tt.wantErr != "":
				if err == nil || err.Error() != tt.wantErr {
					t.Errorf("Source.Run() error = %v, want %q", err, tt.wantErr)
				}
			case err != nil:
				t.Errorf("Source.Run() error = %v", err)
			}
			if got == nil {
				t.Fatal("Source.Run() report = nil")
			}
			if content := readFile(t, file); content != tt.wantFile {
				t.Errorf("file _globals.sql = %q, want %q", content, tt.wantFile)
			}
			var want []source.Artifact
			if tt.wantFailed == "" {
				want = append(want,
					artifact(dst, "_globals.sql", source.KindSQL, []byte(globalsDump)))
			}
			if !tt.alphaFails {
				want = append(want, artifact(dst, "alpha.dump", source.KindArchive, alpha))
			}
			if !reflect.DeepEqual(got.Artifacts, want) {
				t.Errorf("Report.Artifacts = %#v, want %#v", got.Artifacts, want)
			}
			var size int64
			for _, a := range want {
				size += a.Bytes
			}
			if got.Bytes != size || got.Files != int64(len(want)) {
				t.Errorf("Report.Bytes, Files = %d, %d, want %d, %d", got.Bytes, got.Files,
					size, len(want))
			}
			for _, name := range entries(t, dst) {
				if strings.HasSuffix(name, ".part") {
					t.Errorf("dst holds the part %s", name)
				}
			}
			completed := itemRecords(t, rec, "source item completed", "_globals")
			failed := itemRecords(t, rec, "source item failed", "_globals")
			if tt.wantFailed == "" {
				if len(completed) != 1 || completed[0]["bytes"] != float64(len(globalsDump)) ||
					len(failed) != 0 {
					t.Errorf("records of _globals = %v, %v, want one completed with bytes %d",
						completed, failed, len(globalsDump))
				}
			} else if len(failed) != 1 || len(completed) != 0 ||
				!strings.Contains(fmt.Sprint(failed[0]["error"]), tt.wantFailed) {
				t.Errorf("records of _globals = %v, %v, want one failed with %q",
					completed, failed, tt.wantFailed)
			}
			if calls := readGlobalsCalls(t, f); !reflect.DeepEqual(calls, tt.wantCalls) {
				t.Errorf("pg_dumpall runs = %#v, want %#v", calls, tt.wantCalls)
			}
			var lines []string
			for _, r := range rec.records(t, "postgres output") {
				if r["program"] != "pg_dumpall" {
					continue
				}
				if r["item"] != "_globals" || r["stream"] != "stderr" || r["level"] != "INFO" {
					t.Errorf("record postgres output = %v, want item _globals, stderr, INFO", r)
				}
				lines = append(lines, fmt.Sprint(r["line"]))
			}
			if !reflect.DeepEqual(lines, tt.wantStderr) {
				t.Errorf("stderr lines of pg_dumpall = %q, want %q", lines, tt.wantStderr)
			}
		})
	}
}

func TestSource_Run_globalsOff(t *testing.T) {
	tests := []struct {
		name        string
		prepare     func(t *testing.T, file string)
		wantRemoved bool // the record source item removed of _globals
		wantWarning bool // the warning of a failed removal
		wantLeft    bool // file is still there
	}{
		{
			name:        "previous file removed",
			prepare:     func(t *testing.T, file string) { writeFile(t, file, "old") },
			wantRemoved: true,
		},
		{name: "no previous file", prepare: func(*testing.T, string) {}},
		{
			name: "previous part removed without a record",
			prepare: func(t *testing.T, file string) {
				writeFile(t, file+".part", "part")
			},
		},
		{
			name: "failed removal is a warning",
			prepare: func(t *testing.T, file string) {
				if err := os.Mkdir(file, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(file, "inside"), "x")
			},
			wantWarning: true, wantLeft: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			alpha := customDump("alpha")
			f := newFake(t)
			f.databases = []string{"alpha"}
			f.outcomes = map[string]outcome{"alpha": {stdout: alpha}}
			dst := t.TempDir()
			file := filepath.Join(dst, "_globals.sql")
			tt.prepare(t, file)
			got, rec, err := runWith(t, Config{Globals: ptr(false)}, f, dst)
			if err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			if calls := readGlobalsCalls(t, f); calls != nil {
				t.Errorf("pg_dumpall runs = %#v, want none", calls)
			}
			want := []source.Artifact{artifact(dst, "alpha.dump", source.KindArchive, alpha)}
			if !reflect.DeepEqual(got.Artifacts, want) {
				t.Errorf("Report.Artifacts = %#v, want %#v", got.Artifacts, want)
			}
			if got.Files != 1 {
				t.Errorf("Report.Files = %d, want 1", got.Files)
			}
			removed := itemRecords(t, rec, "source item removed", "_globals")
			if tt.wantRemoved {
				if len(removed) != 1 || removed[0]["path"] != file {
					t.Errorf("records source item removed = %v, want one with %s", removed,
						file)
				}
			} else if len(removed) != 0 {
				t.Errorf("records source item removed = %v, want none", removed)
			}
			if tt.wantWarning {
				if len(got.Warnings) != 1 ||
					!strings.HasPrefix(got.Warnings[0], "remove "+file+": ") {
					t.Errorf("Report.Warnings = %q, want one about the removal of %s",
						got.Warnings, file)
				}
			} else if len(got.Warnings) != 0 {
				t.Errorf("Report.Warnings = %q, want none", got.Warnings)
			}
			if _, err := os.Lstat(file); (err == nil) != tt.wantLeft {
				t.Errorf("Lstat(%s) error = %v, want the file left %v", file, err,
					tt.wantLeft)
			}
			if _, err := os.Lstat(file + ".part"); err == nil {
				t.Errorf("part %s.part is left", file)
			}
		})
	}
}

func TestRemoveGlobals_canceled(t *testing.T) {
	tests := []struct {
		name       string
		cancelWhen string // "before" the first removal or "afterPart", after its removal
		wantPart   bool   // _globals.sql.part is left
		wantFile   bool   // _globals.sql is left
	}{
		{name: "canceled before the part", cancelWhen: "before", wantPart: true,
			wantFile: true},
		{name: "canceled after the part", cancelWhen: "afterPart", wantFile: true},
		{name: "not canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "_globals.sql")
			writeFile(t, file+".part", "part")
			writeFile(t, file, "old")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.cancelWhen == "before" {
				cancel()
			}
			orig := removeFile
			t.Cleanup(func() { removeFile = orig })
			removeFile = func(path string) error {
				err := orig(path)
				if tt.cancelWhen == "afterPart" && path == file+".part" {
					cancel()
				}
				return err
			}
			rec := &logRecorder{}
			if got := removeGlobals(ctx, rec.logger(), file); got != nil {
				t.Errorf("removeGlobals() = %q, want no warnings", got)
			}
			for path, want := range map[string]bool{file + ".part": tt.wantPart,
				file: tt.wantFile} {
				if _, err := os.Lstat(path); (err == nil) != want {
					t.Errorf("Lstat(%s) error = %v, want the file left %v", path, err, want)
				}
			}
			removed := itemRecords(t, rec, "source item removed", "_globals")
			wantRemoved := 0
			if !tt.wantFile {
				wantRemoved = 1
			}
			if len(removed) != wantRemoved {
				t.Errorf("records source item removed = %v, want %d", removed, wantRemoved)
			}
		})
	}
}

// cancelOnLine is a handler of records that calls cancel at the first record postgres
// output with the line.
type cancelOnLine struct {
	slog.Handler
	line   string
	cancel context.CancelFunc
}

// Handle passes r on and cancels on the record with the line.
func (h *cancelOnLine) Handle(ctx context.Context, r slog.Record) error {
	err := h.Handler.Handle(ctx, r)
	if r.Message == "postgres output" {
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "line" && a.Value.String() == h.line {
				h.cancel()
			}
			return true
		})
	}
	return err
}

func TestSource_Run_globalsCanceled(t *testing.T) {
	f := newFake(t)
	f.databases = []string{"alpha"}
	f.outcomes = map[string]outcome{"alpha": {stdout: customDump("alpha")}}
	f.globals = &outcome{stdout: []byte(globalsCut),
		tail: "printf 'ready\\n' >&2\nexec sleep 120"}
	f.write(t)
	dst := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := &logRecorder{}
	log := slog.New(&cancelOnLine{Handler: rec.logger().Handler(), line: "ready",
		cancel: cancel})
	rt := &source.Runtime{Log: log, Transport: transport.NewLocal(),
		Secrets: mapResolver{passRef: testPassword}}
	start := time.Now()
	_, err := newSource(Config{Config: pgconn.Config{BinDir: &f.bin}}).Run(ctx, rt, dst)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Source.Run() error = %v, want %v", err, context.Canceled)
	}
	if err != nil && strings.Contains(err.Error(), "_globals") {
		t.Errorf("Source.Run() error = %v, want none about _globals", err)
	}
	if time.Since(start) > time.Minute {
		t.Errorf("Source.Run() took %v, want it to stop pg_dumpall", time.Since(start))
	}
	if failed := itemRecords(t, rec, "source item failed", "_globals"); len(failed) != 0 {
		t.Errorf("records source item failed of _globals = %v, want none", failed)
	}
	if names := entries(t, dst); len(names) != 0 {
		t.Errorf("dst holds %v, want nothing, not even _globals.sql", names)
	}
	if calls := readGlobalsCalls(t, f); len(calls) != 1 {
		t.Errorf("pg_dumpall runs = %#v, want one", calls)
	}
	if calls := readCalls(t, f); calls != nil {
		t.Errorf("pg_dump runs = %#v, want none", calls)
	}
}
