//go:build integration

package integration

// cspell:ignore doub

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/lock"
)

// busyLimit bounds the run of repair against a held lock: it ends at once, without
// waiting for the lock.
const busyLimit = 5 * time.Second

// checkRecord holds the fields of the records check completed and check failed that the
// tests compare.
type checkRecord struct {
	CheckLevel    string `json:"check_level"`
	Revisions     int    `json:"revisions"`
	MissingChunks int    `json:"missing_chunks"`
}

// verifyRecord holds the fields of the record verify failed that the tests compare.
type verifyRecord struct {
	ArtifactsFailed    int `json:"artifacts_failed"`
	RestoreFailedFiles int `json:"restore_failed_files"`
}

// runLocalCommands runs the commands check, restore, verify and repair, the flags that
// the command line refuses and the consent of backup to the expensive checks, each
// subtest against its own storage in a local directory.
func runLocalCommands(t *testing.T) {
	bin := megaDoubBinary(t)
	for _, tt := range []struct {
		name string
		run  func(t *testing.T, bin string)
	}{
		{name: "check", run: localCheck},
		{name: "restore", run: localRestore},
		{name: "verify dump", run: localVerifyDump},
		{name: "verify files", run: localVerifyFiles},
		{name: "repair busy", run: localRepairBusy},
		{name: "invalid flags", run: localInvalidFlags},
		{name: "backup consent", run: localBackupConsent},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.run(t, bin)
		})
	}
}

// localCheck checks two revisions, then the same storage without the data chunk of
// revision 2; neither check changes the storage.
func localCheck(t *testing.T, bin string) {
	e := newLocalEnv(t, bin, "")
	e.backUp(t, nil)
	first, err := dataChunks(e.storage, dataChunkMin)
	must(t, err)
	e.change(t)
	e.mustRun(t, "backup")
	var got checkRecord
	must(t, e.checkUnchanged(t, 0).decode("check completed", &got))
	if want := (checkRecord{CheckLevel: "presence", Revisions: 2}); got != want {
		t.Errorf("check completed = %+v, want %+v", got, want)
	}
	// The data chunk of revision 2 is the one that revision 1 does not have: the
	// unchanged files of revision 2 stay in the chunk of revision 1.
	all, err := dataChunks(e.storage, dataChunkMin)
	must(t, err)
	added := slices.DeleteFunc(all, func(p string) bool { return slices.Contains(first, p) })
	if len(added) != 1 {
		t.Fatalf("revision 2 added the data chunks %v, want one", added)
	}
	must(t, os.Remove(added[0]))
	got = checkRecord{}
	must(t, e.checkUnchanged(t, 6).decode("check failed", &got))
	if want := (checkRecord{CheckLevel: "presence", Revisions: 2,
		MissingChunks: 1}); got != want {
		t.Errorf("check failed = %+v, want %+v", got, want)
	}
}

// localRestore restores revision 1 whole and by patterns, refuses a directory that is
// not empty without --overwrite and a directory in the copy directory, and removes the
// extra files with --overwrite --delete.
func localRestore(t *testing.T, bin string) {
	e := newLocalEnv(t, bin, "")
	want := e.backUp(t, nil)
	e.change(t)
	e.mustRun(t, "backup")
	base := t.TempDir()
	restore := func(name string, flags ...string) (string, records, error) {
		dir := filepath.Join(base, name)
		recs, err := e.mega.run("restore", slices.Concat([]string{"--revision", "1",
			"--dir", dir}, flags)...)
		return dir, recs, err
	}

	dir, recs, err := restore("whole")
	must(t, err)
	wantRecord(t, recs, "restore completed", nil)
	wantTree(t, dir, want)

	dir, _, err = restore("some", "--", "+top.txt", `i:^docs/.*\.txt$`)
	must(t, err)
	wantFiles(t, dir, want, func(rel string) bool {
		return rel == "top.txt" || rel == "docs/a.txt"
	})

	dir, _, err = restore("most", "--", `e:\.bin$`)
	must(t, err)
	wantFiles(t, dir, want, func(rel string) bool { return rel != localRandom })

	busy := filepath.Join(base, "busy")
	must(t, os.Mkdir(busy, 0o700))
	must(t, os.WriteFile(filepath.Join(busy, "extra.txt"), []byte("extra\n"), 0o600))
	before, err := scanTree(busy, nil)
	must(t, err)
	_, recs, err = restore("busy")
	wantCode(t, err, 2)
	wantRecord(t, recs, "restore refused", nil)
	wantTree(t, busy, before)

	_, _, err = restore("busy", "--overwrite", "--delete")
	must(t, err)
	wantTree(t, busy, want)

	inside := filepath.Join(e.copyDir(), "restored")
	copyBefore, err := scanTree(e.copyDir(), nil)
	must(t, err)
	recs, err = e.mega.run("restore", "--revision", "1", "--dir", inside)
	wantCode(t, err, 2)
	wantRecord(t, recs, "restore refused", nil)
	if _, err := os.Lstat(inside); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("restore into the copy directory left %s: %v", inside, err)
	}
	wantTree(t, e.copyDir(), copyBefore)
}

// localVerifyDump verifies a revision with a cut dump of the source databases of
// pg_dump: verify fails the dump and leaves no directory of the test restore.
func localVerifyDump(t *testing.T, bin string) {
	e := newLocalEnv(t, bin, "")
	cut, err := os.ReadFile(filepath.Join("..", "..", "golang", "pkg", "artifact",
		"testdata", "plain-cut.sql"))
	must(t, err)
	e.backUp(t, map[string]string{"local/databases/a.sql": string(cut)})
	recs, err := e.with(e.writeConfig(t, "verify.yaml", localTargets)).
		run("verify", "--bytes=-1")
	wantCode(t, err, 6)
	wantRecord(t, recs, "artifact failed",
		map[string]string{"path": "local/databases/a.sql", "kind": "pg-plain"})
	var got verifyRecord
	must(t, recs.decode("verify failed", &got))
	if want := (verifyRecord{ArtifactsFailed: 1}); got != want {
		t.Errorf("verify failed = %+v, want %+v", got, want)
	}
	e.wantNoVerifyDirs(t)
}

// localVerifyFiles verifies a revision whose data chunk is gone: verify fails the tree
// of the source data of files and leaves no directory of the test restore.
func localVerifyFiles(t *testing.T, bin string) {
	e := newLocalEnv(t, bin, "")
	e.backUp(t, nil)
	e.removeDataChunk(t)
	recs, err := e.with(e.writeConfig(t, "verify.yaml", localTargets)).
		run("verify", "--bytes=-1")
	wantCode(t, err, 6)
	trees := recs.find("artifact failed", map[string]string{"kind": "tree"})
	// The removed chunk leaves a file of local/data not restored or of another size.
	if !slices.ContainsFunc(trees, func(fields map[string]any) bool {
		path, _ := fields["path"].(string)
		reason, _ := fields["error"].(string)
		return (path == "local/data" || strings.HasPrefix(path, "local/data/")) &&
			(reason == "not restored" || strings.HasPrefix(reason, "size "))
	}) {
		t.Errorf("no record artifact failed of the tree local/data with a file not restored "+
			"or of another size: %v", trees)
	}
	var got verifyRecord
	must(t, recs.decode("verify failed", &got))
	if got.RestoreFailedFiles == 0 {
		t.Errorf("verify failed = %+v, want files that were not restored", got)
	}
	e.wantNoVerifyDirs(t)
}

// localRepairBusy runs repair while the test holds the lock of the state directory:
// repair ends at once with the exit code 3 and the process ID of the test; after the
// release it succeeds.
func localRepairBusy(t *testing.T, bin string) {
	e := newLocalEnv(t, bin, "")
	e.backUp(t, nil)
	held, err := lock.Acquire(e.stateDir())
	must(t, err)
	// A repair that waits for the lock gets it after busyLimit instead of hanging the
	// test, and fails the checks below.
	release := sync.OnceValue(held.Release)
	t.Cleanup(func() { _ = release() })
	timer := time.AfterFunc(busyLimit, func() { _ = release() })
	start := time.Now()
	recs, err := e.mega.run("repair", "--resurrect")
	took := time.Since(start)
	timer.Stop()
	wantCode(t, err, 3)
	var busy struct {
		PID int `json:"pid"`
	}
	must(t, recs.decode("another run is in progress", &busy))
	if busy.PID != os.Getpid() {
		t.Errorf("another run is in progress with pid %d, want %d", busy.PID, os.Getpid())
	}
	if took > busyLimit {
		t.Errorf("repair took %s against the held lock, want below %s", took, busyLimit)
	}
	must(t, release())
	wantRecord(t, e.mustRun(t, "repair", "--resurrect"), "repair completed", nil)
}

// localInvalidFlags runs check and repair with flags that do not go together and a
// configuration file that does not exist: the command line refuses them before the
// configuration loads.
func localInvalidFlags(t *testing.T, bin string) {
	m := &megaDoub{bin: bin, config: filepath.Join(t.TempDir(), "missing.yaml"),
		env: environ(), commands: &commandLog{}}
	for _, args := range [][]string{
		{"check", "--all", "--id", "other"},
		{"repair", "--resurrect", "--files"},
	} {
		_, err := m.run(args[0], args[1:]...)
		wantCode(t, err, 2)
		// The record is text: the command line refuses the flags before the format of
		// --log-format applies.
		if err == nil || !strings.Contains(err.Error(), `msg="invalid invocation"`) ||
			strings.Contains(err.Error(), "invalid configuration") {
			t.Errorf("%v: want invalid invocation before the configuration: %v", args, err)
		}
	}
}

// localBackupConsent backs up with the check chunks on a new storage: without the flag
// of consent the revision is made and stays in the storage and the check is refused with
// the exit code 6, with the flag the check runs.
func localBackupConsent(t *testing.T, bin string) {
	e := newLocalEnv(t, bin, "check:\n  chunks: true\n")
	e.writeTree(t, nil)
	e.mustRun(t, "init")
	recs, err := e.mega.run("backup")
	wantCode(t, err, 6)
	wantRecord(t, recs, "backup completed", nil)
	wantRecord(t, recs, "check skipped", map[string]string{"level": "ERROR",
		"check_level": "chunks", "reason": "no verified chunks"})
	first, err := scanTree(e.copyDir(), nil)
	must(t, err)
	e.change(t)
	recs = e.mustRun(t, "backup", "--accept-large-expensive-downloads")
	wantRecord(t, recs, "check completed", map[string]string{"check_level": "chunks"})
	dir := filepath.Join(t.TempDir(), "first")
	e.mustRun(t, "restore", "--revision", "1", "--dir", dir)
	wantTree(t, dir, first)
}

func Test_dataChunks(t *testing.T) {
	type args struct {
		files map[string]int // slash-separated paths under the storage to sizes
		limit int64
	}
	tests := []struct {
		name    string
		args    args
		want    []string // slash-separated paths under the storage
		wantErr bool
	}{
		{
			name: "chunks above the limit at any nesting",
			args: args{files: map[string]int{"chunks/ab/cd/ef": 10, "chunks/ab/00": 3,
				"chunks/12/34": 11, "config": 20}, limit: 5},
			want: []string{"chunks/12/34", "chunks/ab/cd/ef"},
		},
		{
			name:    "no chunk above the limit",
			args:    args{files: map[string]int{"chunks/ab/cd": 5, "config": 20}, limit: 5},
			wantErr: true,
		},
		{
			name:    "no directory chunks",
			args:    args{files: map[string]int{"config": 20}, limit: 5},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			storage := t.TempDir()
			for rel, size := range tt.args.files {
				path := filepath.Join(storage, filepath.FromSlash(rel))
				must(t, os.MkdirAll(filepath.Dir(path), 0o700))
				must(t, os.WriteFile(path, make([]byte, size), 0o600))
			}
			got, err := dataChunks(storage, tt.args.limit)
			if (err != nil) != tt.wantErr {
				t.Fatalf("dataChunks() error = %v, wantErr %v", err, tt.wantErr)
			}
			var rels []string
			for _, p := range got {
				rel, err := filepath.Rel(storage, p)
				must(t, err)
				rels = append(rels, filepath.ToSlash(rel))
			}
			if !slices.Equal(rels, tt.want) {
				t.Errorf("dataChunks() = %v, want %v", rels, tt.want)
			}
		})
	}
}

func Test_storageChanges(t *testing.T) {
	file := func(sum string) entry {
		return entry{kind: kindFile, mode: 0o600, size: 1, sha256: sum}
	}
	dir := entry{kind: kindDir, mode: 0o700}
	before := manifest{"config": file("a"), "chunks": dir, "chunks/ab": file("b")}
	with := func(changes manifest, removed ...string) manifest {
		m := manifest{}
		for rel, e := range before {
			if !slices.Contains(removed, rel) {
				m[rel] = e
			}
		}
		for rel, e := range changes {
			m[rel] = e
		}
		return m
	}
	type args struct {
		before manifest
		after  manifest
	}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{name: "unchanged", args: args{before: before, after: with(nil)}},
		{
			name: "new empty directories",
			args: args{before: before, after: with(manifest{"metadata": dir,
				"metadata-fossils": dir, "metadata-fossils/sub": dir})},
		},
		{
			name: "changed, new and removed files",
			args: args{before: before, after: with(manifest{"config": file("c"),
				"snapshots": dir, "snapshots/it/1": file("d")}, "chunks/ab")},
			want: []string{"chunks/ab: missing file",
				"config: sha256 c, want a", "snapshots/it/1: unexpected file"},
		},
		{
			name: "new directory of a snapshot ID",
			args: args{before: with(manifest{"snapshots": dir}),
				after: with(manifest{"snapshots": dir, "snapshots/other": dir})},
			want: []string{"snapshots/other: unexpected dir"},
		},
		{
			name: "changed directory mode",
			args: args{before: before,
				after: with(manifest{"chunks": {kind: kindDir, mode: 0o755}})},
			want: []string{"chunks: mode 0755, want 0700"},
		},
		{
			name: "removed directory",
			args: args{before: with(manifest{"empty": dir}), after: before},
			want: []string{"empty: missing dir"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := storageChanges(tt.args.before, tt.args.after); !slices.Equal(got, tt.want) {
				t.Errorf("storageChanges() = %q, want %q", got, tt.want)
			}
		})
	}
}
