// cspell:ignore rsync

package command

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/lock"
	"github.com/megalomania428/mega-doub/pkg/model"
)

func Test_handle_backupLeftovers(t *testing.T) {
	const source = "gone/old"
	tests := []struct {
		name string
		// targets is false for a configuration without targets.
		targets bool
		// prepare changes the directory of the lock of source.
		prepare func(t *testing.T, dir string)
		want    int
		// wantRecord returns the pattern of the record of the refusal.
		wantRecord func(t *testing.T, dir string) string
	}{
		{name: "held lock with targets", targets: true, prepare: holdDir,
			want: model.ExitStorage, wantRecord: rsyncBusyRecord},
		{name: "held lock without targets", prepare: holdDir, want: model.ExitStorage,
			wantRecord: rsyncBusyRecord},
		{
			name: "lock that can not be checked", targets: true,
			prepare: func(t *testing.T, dir string) {
				if err := os.Symlink("elsewhere", lock.Path(dir)); err != nil {
					t.Fatal(err)
				}
			},
			want: model.ExitStorage,
			wantRecord: func(*testing.T, string) string {
				return `level=ERROR msg="check of the previous rsync failed" error=.*` + source +
					`.*`
			},
		},
		{name: "free lock with targets", targets: true},
		{name: "free lock without targets"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			s.fill(t)
			s.initialize(t)
			dir := filepath.Join(s.stateDir, "rsync-lock", source)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if tt.prepare != nil {
				tt.prepare(t, dir)
			}
			keys := []string{filepath.Join(s.stateDir, "files-123"),
				filepath.Join(s.stateDir, "xtrabackup-456")}
			for _, key := range keys {
				if err := os.Mkdir(key, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFiles(t, map[string]string{filepath.Join(key, "key"): "fake-key\n"})
			}
			targets := ""
			if tt.targets {
				targets = targetLocal("[{type: test, id: data, path: /srv/data}]")
			}
			r := &recorder{}
			code, stdout, stderr := execute(t, r.deps(), "backup", "-c",
				s.writeTargets(t, targets))
			if code != tt.want {
				t.Fatalf("backup = %d, want %d: %s", code, tt.want, stderr)
			}
			checkOutput(t, stdout, stderr)
			revision := filepath.Join(s.storage, "snapshots", "init-main", "1")
			if tt.want == model.ExitOK {
				exist(t, revision)
				for _, key := range keys {
					notExist(t, key)
				}
				return
			}
			findRecords(t, storageRecords(stderr), []string{tt.wantRecord(t, dir)})
			if events := r.list(); len(events) > 0 {
				t.Errorf("events = %q, want no transport and no source", events)
			}
			notExist(t, revision)
			for _, key := range keys {
				exist(t, key)
			}
		})
	}
}

// holdDir holds the lock of the directory until the end of the test.
func holdDir(t *testing.T, dir string) {
	t.Helper()
	l, err := lock.Acquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Release() })
}

// rsyncBusyRecord returns the pattern of the record of the lock in dir held by this
// process.
func rsyncBusyRecord(t *testing.T, dir string) string {
	t.Helper()
	return `level=ERROR msg="rsync of a previous run is still running" target=gone ` +
		`source=old lock=` + slogValue(t, lock.Path(dir)) + ` run_pid=` +
		strconv.Itoa(os.Getpid()) + ` rsync_pids=\[\]`
}
