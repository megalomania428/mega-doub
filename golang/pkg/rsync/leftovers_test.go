// cspell:ignore rsync ENOLCK

package rsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/lock"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// holdByChild starts a process with the lock of the source name of the state directory
// as its stdin and drops the lock of this process, as SIGKILL of a run does. It returns
// the function that ends the process.
func holdByChild(t *testing.T, state, name string) func() {
	t.Helper()
	requirePrograms(t, "sleep")
	held, err := lock.Acquire(filepath.Join(state, lockRoot, name))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "300")
	cmd.Stdin = held.File()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	end := func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	t.Cleanup(end)
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	return end
}

func Test_locks_busy(t *testing.T) {
	noLocks := func(string) (*lock.Lock, error) {
		return nil, fmt.Errorf("acquire lock: %w", syscall.ENOLCK)
	}
	tests := []struct {
		name string
		free []string
		held []string
		// link is the path below the state directory that is moved away and replaced with
		// a symbolic link.
		link    string
		acquire func(dir string) (*lock.Lock, error)
		want    []string
		wantErr error
	}{
		{name: "no directory of the locks"},
		{name: "locks of ended runs", free: []string{"t/a", "t/b"}},
		{name: "held among free", free: []string{"t/a", "u/a"}, held: []string{"t/b"},
			want: []string{"t/b"}},
		{name: "source with the name of the lock file", held: []string{"t/lock"},
			want: []string{"t/lock"}},
		{name: "linked directory of the locks", held: []string{"t/b"}, link: lockRoot,
			want: []string{"t/b"}},
		{name: "linked directory of a target", held: []string{"t/b"},
			link: lockRoot + "/t", want: []string{"t/b"}},
		{name: "linked directory of a source", held: []string{"t/b"},
			link: lockRoot + "/t/b", want: []string{"t/b"}},
		{name: "file system without flock", free: []string{"t/a"}, acquire: noLocks,
			wantErr: syscall.ENOLCK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := t.TempDir()
			for _, name := range tt.free {
				l, err := lock.Acquire(filepath.Join(state, lockRoot, name))
				if err != nil {
					t.Fatal(err)
				}
				if err := l.Release(); err != nil {
					t.Fatal(err)
				}
			}
			var ends []func()
			for _, name := range tt.held {
				ends = append(ends, holdByChild(t, state, name))
			}
			if tt.link != "" {
				path, moved := filepath.Join(state, tt.link), filepath.Join(t.TempDir(), "moved")
				if err := os.Rename(path, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(moved, path); err != nil {
					t.Fatal(err)
				}
			}
			l := newLocks(state)
			if tt.acquire != nil {
				l.acquire = tt.acquire
			}
			l.ps = func(context.Context) []byte {
				return []byte("  42 rsync --partial-dir=" +
					filepath.Join(state, partialRoot, "t", "b") + " --stats\n")
			}
			got, err := l.busy(context.Background())
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("locks.busy() error = %v, want %v", err, tt.wantErr)
			}
			var names []string
			for _, b := range got {
				names = append(names, b.Target+"/"+b.Source)
				if b.RunPID != os.Getpid() {
					t.Errorf("RunPID = %d, want %d", b.RunPID, os.Getpid())
				}
				if want := b.Source == "b"; slices.Equal(b.PIDs, []int{42}) != want {
					t.Errorf("PIDs of %s = %v", b.Source, b.PIDs)
				}
			}
			if !slices.Equal(names, tt.want) {
				t.Errorf("locks.busy() = %q, want %q", names, tt.want)
			}
			for _, end := range ends {
				end()
			}
			if tt.acquire != nil {
				return
			}
			if got, err := l.busy(context.Background()); err != nil || len(got) > 0 {
				t.Errorf("locks.busy() after the end = %v, %v, want none", got, err)
			}
		})
	}
}

func Test_findPartial(t *testing.T) {
	const dir = "/s/rsync-partial/t/a"
	tests := []struct {
		name string
		ps   string
		want []int
	}{
		{name: "no output", want: []int{}},
		{name: "option in the middle and at the end",
			ps: "    7 sudo -n -- rsync --partial-dir=" + dir + " --stats x\n" +
				"12345 rsync --partial-dir=" + dir + "\n", want: []int{7, 12345}},
		{name: "source with a longer name", ps: "8 rsync --partial-dir=" + dir + "-b x\n",
			want: []int{}},
		{name: "directory without the option", ps: "9 ls " + dir + " x\n", want: []int{}},
		{name: "line without a number", ps: "PID --partial-dir=" + dir + " x\n",
			want: []int{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := findPartial([]byte(tt.ps), dir); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("findPartial() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func Test_job_release(t *testing.T) {
	held, err := lock.Acquire(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The close of a closed file fails.
	if err := held.File().Close(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	j := &job{log: slog.New(slog.NewTextHandler(&out, nil)), held: held}
	j.release()
	want := `level=WARN msg="lock release failed" lock=` + held.File().Name() + " error="
	if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, want) {
		t.Errorf("records of job.release() = %q, want one with %q", got, want)
	}
}

func TestRemoveKeyDirs(t *testing.T) {
	tests := []struct {
		name  string
		dirs  []string
		files []string
		links []string
		want  []string // what stays
	}{
		{name: "only the prefixes with digits",
			dirs: []string{"files-1", "xtrabackup-22", "files-", "files-1a", "files-x",
				"other-3", "rsync-partial"},
			files: []string{"files-4", "lock"}, links: []string{"files-5"},
			want: []string{"files-", "files-1a", "files-4", "files-5", "files-x", "lock",
				"other-3", "rsync-partial"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state, outside := t.TempDir(), t.TempDir()
			for _, dir := range tt.dirs {
				if err := os.Mkdir(filepath.Join(state, dir), 0o700); err != nil {
					t.Fatal(err)
				}
				key := filepath.Join(state, dir, "key")
				if err := os.WriteFile(key, []byte("k"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, file := range tt.files {
				if err := os.WriteFile(filepath.Join(state, file), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, link := range tt.links {
				if err := os.Symlink(outside, filepath.Join(state, link)); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			RemoveKeyDirs(slog.New(slog.NewTextHandler(&out, nil)), state, "files-",
				"xtrabackup-")
			entries, err := os.ReadDir(state)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range entries {
				got = append(got, e.Name())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("the state directory holds %q, want %q", got, tt.want)
			}
			removed := len(tt.dirs) + len(tt.files) + len(tt.links) - len(tt.want)
			if n := strings.Count(out.String(), "key directory removed"); n != removed {
				t.Errorf("%d records of a removal, want %d:\n%s", n, removed, out.String())
			}
		})
	}
}

func TestRun_busy(t *testing.T) {
	tests := []struct {
		name string
		held bool
		// wantCall tells whether rsync starts.
		wantCall bool
	}{
		{name: "rsync of a previous run", held: true},
		{name: "free source", wantCall: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := t.TempDir()
			state := filepath.Join(base, "state")
			if tt.held {
				holdByChild(t, state, "t/s")
			}
			calls := &callTransport{Transport: transport.NewLocal()}
			_, err := Run(context.Background(), WithPaths(filepath.Join(base, "src")),
				WithDestination(filepath.Join(base, "copy")), WithProgram("rsync"),
				WithTarget(config.TargetSettings{Name: "t", Transport: "local"}),
				WithTransport(calls), WithStateDir(state),
				WithPartialDir(filepath.Join(state, partialRoot, "t", "s")))
			var busy *BusyError
			if errors.As(err, &busy) != tt.held {
				t.Fatalf("Run() error = %v, want a busy source %v", err, tt.held)
			}
			if tt.held && (busy.Target != "t" || busy.Source != "s") {
				t.Errorf("Run() error = %+v, want the source t/s", busy)
			}
			if calls.copied != tt.wantCall {
				t.Errorf("rsync started = %v, want %v", calls.copied, tt.wantCall)
			}
			if tt.wantCall && !calls.locked {
				t.Error("rsync got no locked stdin")
			}
		})
	}
}

// callTransport notes the start of the copy, which it does not run.
type callTransport struct {
	transport.Transport
	copied bool
	// locked tells that the stdin of the copy was the file of a held lock.
	locked bool
}

// Run records the copy and leaves out rsync.
func (c *callTransport) Run(_ context.Context, cmd transport.Cmd) error {
	if cmd.Control {
		return nil
	}
	c.copied = true
	if file, ok := cmd.Stdin.(*os.File); ok {
		_, err := lock.Acquire(filepath.Dir(file.Name()))
		var busy *lock.BusyError
		c.locked = errors.As(err, &busy)
	}
	return nil
}
