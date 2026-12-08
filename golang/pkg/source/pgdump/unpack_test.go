// cspell:ignore pgdump PGDMP

package pgdump

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/source"
)

// unpackConfig is the configuration of the tests of unpack, without globals.
func unpackConfig(unpack bool) Config {
	return Config{Format: ptr("tar"), Unpack: ptr(unpack), Globals: ptr(false)}
}

func TestSource_Run_unpack(t *testing.T) {
	members := []string{"toc.dat", "3424.dat", "restore.sql"}
	stream := tarDump(t, members...)
	var size int64
	for _, name := range members {
		size += int64(len("PGDMP " + name))
	}
	f := newFake(t)
	f.databases = []string{"alpha", "alpha.tar"}
	f.outcomes = map[string]outcome{"alpha": {stdout: stream},
		"alpha.tar": {stdout: stream}}
	dst := t.TempDir()
	got, _, err := runWith(t, unpackConfig(true), f, dst)
	if err != nil {
		t.Fatalf("Source.Run() error = %v", err)
	}
	dirs := []string{"alpha.dir", "alpha.tar.dir"}
	var want []source.Artifact
	for _, dir := range dirs {
		want = append(want, source.Artifact{Path: filepath.Join(dst, dir),
			Kind: source.KindTree, Bytes: size})
	}
	if !reflect.DeepEqual(got.Artifacts, want) {
		t.Errorf("Report.Artifacts = %#v, want %#v", got.Artifacts, want)
	}
	if got.Bytes != 2*size || got.Files != 2*int64(len(members)) {
		t.Errorf("Report.Bytes, Files = %d, %d, want %d, %d", got.Bytes, got.Files,
			2*size, 2*len(members))
	}
	if names := entries(t, dst); !reflect.DeepEqual(names, dirs) {
		t.Errorf("dst holds %v, want %v", names, dirs)
	}
	for _, dir := range dirs {
		names := entries(t, filepath.Join(dst, dir))
		if !reflect.DeepEqual(names, []string{"3424.dat", "restore.sql", "toc.dat"}) {
			t.Errorf("%s holds %v, want the members of the dump", dir, names)
		}
		for _, name := range members {
			file := filepath.Join(dst, dir, name)
			if got := readFile(t, file); got != "PGDMP "+name {
				t.Errorf("file %s = %q, want %q", file, got, "PGDMP "+name)
			}
		}
	}
	wantArgs := []string{"--format=tar", "-w"}
	wantCalls := []call{{database: "alpha", args: wantArgs},
		{database: "alpha.tar", args: wantArgs}}
	if calls := readCalls(t, f); !reflect.DeepEqual(calls, wantCalls) {
		t.Errorf("pg_dump runs = %#v, want %#v", calls, wantCalls)
	}
}

// corruptSecond returns the stream with the header of its second member overwritten.
func corruptSecond(stream []byte) []byte {
	out := bytes.Clone(stream)
	copy(out[2*blockSize:3*blockSize], bytes.Repeat([]byte("x"), blockSize))
	return out
}

func TestSource_Run_unpackFailed(t *testing.T) {
	stream := tarDump(t, "toc.dat", "restore.sql")
	tests := []struct {
		name   string
		out    outcome
		fresh  bool     // dst has no previous alpha.dir
		wantIn []string // parts of the error of the record source item failed
	}{
		{name: "without toc.dat", out: outcome{stdout: tarDump(t, "restore.sql")},
			wantIn: []string{"check toc.dat failed"}},
		{name: "cut stream", out: outcome{stdout: stream[:700]},
			wantIn: []string{"unpack: "}},
		{
			name: "failed pg_dump",
			out: outcome{stdout: stream[:512], stderr: "pg_dump: error: boom\n",
				code: 3},
			wantIn: []string{"unpack: ", "exit code 3"},
		},
		{
			name: "corrupt header, pg_dump waits", fresh: true,
			out:    outcome{stdout: corruptSecond(stream), tail: "exec sleep 120"},
			wantIn: []string{"unpack: "},
		},
		{
			name: "corrupt header, pg_dump keeps writing", fresh: true,
			out:    outcome{stdout: corruptSecond(stream), tail: "exec yes PGDMP"},
			wantIn: []string{"unpack: "},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.out.tail != "" {
				requirePrograms(t, "sleep", "yes")
			}
			f := newFake(t)
			f.databases = []string{"alpha"}
			f.outcomes = map[string]outcome{"alpha": tt.out}
			dst := t.TempDir()
			dir := filepath.Join(dst, "alpha.dir")
			if !tt.fresh {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(dir, "old.dat"), "old")
			}
			start := time.Now()
			_, rec, err := runWith(t, unpackConfig(true), f, dst)
			if time.Since(start) > time.Minute {
				t.Errorf("Source.Run() took %v, want pg_dump stopped", time.Since(start))
			}
			if err == nil || err.Error() != "1 items failed: alpha" {
				t.Fatalf("Source.Run() error = %v, want 1 items failed: alpha", err)
			}
			if tt.fresh {
				if names := entries(t, dst); len(names) != 0 {
					t.Errorf("dst holds %v, want nothing, not even alpha.dir", names)
				}
			} else {
				if names := entries(t, dst); !reflect.DeepEqual(names,
					[]string{"alpha.dir"}) {
					t.Errorf("dst holds %v, want only alpha.dir", names)
				}
				if names := entries(t, dir); !reflect.DeepEqual(names,
					[]string{"old.dat"}) {
					t.Errorf("alpha.dir holds %v, want the previous artifact", names)
				}
			}
			failed := rec.records(t, "source item failed")
			if len(failed) != 1 || failed[0]["item"] != "alpha" {
				t.Fatalf("records source item failed = %v, want one of alpha", failed)
			}
			for _, part := range tt.wantIn {
				if msg := fmt.Sprint(failed[0]["error"]); !strings.Contains(msg, part) {
					t.Errorf("error of alpha = %q, want %q in it", msg, part)
				}
			}
		})
	}
}

func TestSource_Run_unpackSwitch(t *testing.T) {
	stream := tarDump(t, "toc.dat", "restore.sql")
	f := newFake(t)
	f.databases = []string{"alpha"}
	f.outcomes = map[string]outcome{"alpha": {stdout: stream}}
	dst := t.TempDir()
	steps := []struct {
		unpack  bool
		want    string // the only entry of dst after the run
		removed string // the entry that the cleanup removed, none when empty
	}{
		{unpack: false, want: "alpha.tar"},
		{unpack: true, want: "alpha.dir", removed: "alpha.tar"},
		{unpack: false, want: "alpha.tar", removed: "alpha.dir"},
	}
	for i, step := range steps {
		_, rec, err := runWith(t, unpackConfig(step.unpack), f, dst)
		if err != nil {
			t.Fatalf("run %d: Source.Run() error = %v", i, err)
		}
		if names := entries(t, dst); !reflect.DeepEqual(names, []string{step.want}) {
			t.Errorf("run %d: dst holds %v, want only %s", i, names, step.want)
		}
		var removed []string
		for _, r := range rec.records(t, "source item removed") {
			removed = append(removed, fmt.Sprint(r["item"], " ", r["path"]))
		}
		var wantRemoved []string
		if step.removed != "" {
			wantRemoved = []string{"alpha " + filepath.Join(dst, step.removed)}
		}
		if !reflect.DeepEqual(removed, wantRemoved) {
			t.Errorf("run %d: records source item removed = %q, want %q", i, removed,
				wantRemoved)
		}
	}
}
