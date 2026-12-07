// cspell:ignore doub printf setsid EPIPE Getpgid Getpgrp

package transport

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// skipOrFail skips the test; in GitHub Actions the test fails instead.
func skipOrFail(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}

// requirePrograms skips the test when a program is not in PATH; in GitHub Actions the
// test fails instead.
func requirePrograms(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			skipOrFail(t, fmt.Sprintf("%s is not in PATH: %v", name, err))
		}
	}
}

// requireProc skips the test when /proc does not show processes, which gone needs; in
// GitHub Actions the test fails instead.
func requireProc(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		skipOrFail(t, fmt.Sprintf("/proc is not available: %v", err))
	}
}

func TestLocal_Run(t *testing.T) {
	requirePrograms(t, "sh")
	t.Setenv("MEGA_DOUB_TEST_VAR", "outer")
	long := strings.Repeat("a", 1000) + strings.Repeat("b", stderrLimit)
	type args struct {
		c Cmd
	}
	tests := []struct {
		name       string
		args       args
		wantStdout string
		wantStderr string // what the Stderr of the command receives
		wantErr    func(t *testing.T, err error)
	}{
		{
			name: "success",
			args: args{c: Cmd{
				Path: "sh", Args: []string{"-c", "printf out; printf err >&2"},
			}},
			wantStdout: "out",
			wantStderr: "err",
		},
		{
			name: "exit code with the stderr tail",
			args: args{c: Cmd{
				Path: "sh",
				Args: []string{"-c", `printf %s "$1" >&2; exit 3`, "sh", long},
			}},
			wantStderr: long,
			wantErr: func(t *testing.T, err error) {
				var exitErr *ExitError
				if !errors.As(err, &exitErr) {
					t.Fatalf("Run() error = %v, want *ExitError", err)
				}
				if exitErr.Code != 3 {
					t.Errorf("Code = %d, want 3", exitErr.Code)
				}
				if want := strings.Repeat("b", stderrLimit); exitErr.Stderr != want {
					t.Errorf("Stderr has %d bytes, want the last %d", len(exitErr.Stderr),
						stderrLimit)
				}
				if exitErr.Path != "sh" || len(exitErr.Args) != 4 {
					t.Errorf("command = %s %q", exitErr.Path, exitErr.Args)
				}
			},
		},
		{
			name: "program is missing",
			args: args{c: Cmd{Path: "mega-doub-test-no-such-program"}},
			wantErr: func(t *testing.T, err error) {
				var exitErr *ExitError
				if err == nil || errors.As(err, &exitErr) {
					t.Fatalf("Run() error = %v, want a start error", err)
				}
				prefix := "start mega-doub-test-no-such-program: "
				if !strings.HasPrefix(err.Error(), prefix) {
					t.Errorf("Run() error = %q", err)
				}
			},
		},
		{
			name: "env wins over the environment of the process",
			args: args{c: Cmd{
				Path: "sh",
				Args: []string{"-c", `printf %s "$MEGA_DOUB_TEST_VAR"`},
				Env:  []string{"MEGA_DOUB_TEST_VAR=inner"},
			}},
			wantStdout: "inner",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			c := tt.args.c
			c.Stdout, c.Stderr = &stdout, &stderr
			err := NewLocal().Run(context.Background(), c)
			if tt.wantErr != nil {
				tt.wantErr(t, err)
			} else if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if stdout.String() != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.wantStdout)
			}
			if stderr.String() != tt.wantStderr {
				t.Errorf("stderr has %d bytes, want %d", stderr.Len(), len(tt.wantStderr))
			}
		})
	}
}

// TestLocal_noPath checks that the error of a call without a program starts with no
// colon, as there is no command to name.
func TestLocal_noPath(t *testing.T) {
	const want = "command path is required"
	ctx := context.Background()
	if err := NewLocal().Run(ctx, Cmd{}); err == nil || err.Error() != want {
		t.Errorf("Run() error = %v, want %q", err, want)
	}
	_, _, err := NewLocal().Pipe(ctx, Cmd{})
	if err == nil || err.Error() != want {
		t.Errorf("Pipe() error = %v, want %q", err, want)
	}
	_, _, err = NewLocal().Pipe(ctx, Cmd{Stdin: strings.NewReader("")})
	if err == nil || strings.HasPrefix(err.Error(), ":") {
		t.Errorf("Pipe() error = %v, want no leading colon", err)
	}
}

// TestLocal_Run_refused checks the calls that fail without a start: the program would
// create the marker file.
func TestLocal_Run_refused(t *testing.T) {
	requirePrograms(t, "sh")
	fakeSudo(t)
	tests := []struct {
		name     string
		path     string // the program; empty means sh
		env      []string
		stdin    io.Reader
		sudo     bool
		canceled bool
		wantErr  error
	}{
		{name: "invalid variable name", env: []string{"1BAD=x"}},
		{name: "context canceled", canceled: true, wantErr: context.Canceled},
		{
			name:     "context canceled and the program is missing",
			path:     "mega-doub-test-no-such-program",
			canceled: true,
			wantErr:  context.Canceled,
		},
		{
			name:    "env and stdin under the wrapper",
			env:     []string{"GOOD=x"},
			stdin:   strings.NewReader("data"),
			sudo:    true,
			wantErr: errEnvStdin,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "ran")
			c := Cmd{
				Path:  cmp.Or(tt.path, "sh"),
				Args:  []string{"-c", `: > "$1"`, "sh", marker},
				Env:   tt.env,
				Stdin: tt.stdin,
				Sudo:  tt.sudo,
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.canceled {
				cancel()
			}
			err := NewLocal().Run(ctx, c)
			if err == nil {
				t.Fatal("Run() error = nil")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("Run() error = %v, want %v", err, tt.wantErr)
			}
			if tt.canceled && !strings.HasPrefix(err.Error(), "start "+c.Path+" -c ") {
				t.Errorf("Run() error = %v, want an error of the start", err)
			}
			if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("the program ran: stat error = %v", statErr)
			}
		})
	}
}

// fakeSudo puts first into PATH a sudo that checks the arguments -n -- or -n -u <user> --
// and runs the rest without a change of the user. It appends the rest, after "-u <user> "
// when the user is given, one line per call, to the log file that it returns.
func fakeSudo(t *testing.T) (log string) {
	t.Helper()
	dir := t.TempDir()
	if strings.ContainsRune(dir, os.PathListSeparator) {
		t.Fatalf("temporary directory %q holds the PATH separator %q: the fake sudo "+
			"would be skipped; set TMPDIR to a path without it", dir, os.PathListSeparator)
	}
	log = filepath.Join(dir, "calls")
	script := `#!/bin/sh
[ "$1" = -n ] || { echo "sudo: unexpected $*" >&2; exit 99; }
shift
user=
if [ "$1" = -u ] && [ $# -ge 2 ]; then user=$2; shift 2; fi
[ "$1" = -- ] || { echo "sudo: unexpected $*" >&2; exit 99; }
shift
echo "${user:+-u $user }$*" >> ` + Quote(log) + `
exec "$@"
`
	path := filepath.Join(dir, "sudo")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// TestLocal_Run_sudoEnv runs the environment wrapper under the sudo of fakeSudo: the
// value reaches the program.
func TestLocal_Run_sudoEnv(t *testing.T) {
	requirePrograms(t, "sh")
	fakeSudo(t)
	value := `it's a "quoted" $HOME value`
	var out bytes.Buffer
	c := Cmd{
		Path:   "sh",
		Args:   []string{"-c", `printf %s "$MEGA_DOUB_TEST_VAR"`},
		Env:    []string{"MEGA_DOUB_TEST_VAR=" + value},
		Sudo:   true,
		Stdout: &out,
	}
	if err := NewLocal().Run(context.Background(), c); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if out.String() != value {
		t.Errorf("output = %q, want %q", out.String(), value)
	}
}

// groupScript makes a process group that survives SIGTERM: the leader and its child
// record SIGTERM in the file $1 as "leader" and "child", the child also runs sleep that
// ignores SIGTERM. The child writes its process ID to the file $2 after its traps are
// set. All of them keep the stdout and the stderr of the command open.
const groupScript = `trap 'echo leader >> "$1"' TERM
sh -c 'trap "" TERM
sleep 30 &
trap "echo child >> \"\$1\"" TERM
echo $$ > "$2"
wait
wait' sh "$1" "$2" &
wait
wait`

// backgroundScript leaves a child that keeps the stdout and the stderr open, writes
// "leader" to stdout and exits with the code $3. The child writes its process ID to the
// file $1, the leader its own to the file $2.
const backgroundScript = `sleep 30 &
echo $! > "$1"
echo $$ > "$2"
printf leader
exit "$3"`

// setKillDelay shortens killDelay for one test.
func setKillDelay(t *testing.T, d time.Duration) {
	t.Helper()
	saved := killDelay
	killDelay = d
	t.Cleanup(func() { killDelay = saved })
}

// async runs f in a goroutine and delivers its result.
func async[T any](f func() T) <-chan T {
	done := make(chan T, 1)
	go func() { done <- f() }()
	return done
}

// receive waits for the result of a call until the deadline.
func receive[T any](t *testing.T, done <-chan T, deadline time.Time, call string) T {
	t.Helper()
	select {
	case v := <-done:
		return v
	case <-time.After(time.Until(deadline)):
		t.Fatalf("%s did not return in time", call)
		var zero T
		return zero
	}
}

// checkCanceled checks the result after the cancellation: only the error of the context.
func checkCanceled(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	var exitErr *ExitError
	if errors.As(err, &exitErr) {
		t.Errorf("error = %v is an exit error", err)
	}
}

// checkResult checks the result of a process that exited with code before any
// cancellation.
func checkResult(t *testing.T, err error, code int) {
	t.Helper()
	if errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the result of the process", err)
	}
	var exitErr *ExitError
	switch {
	case code == 0 && err != nil:
		t.Errorf("error = %v, want nil", err)
	case code != 0 && (!errors.As(err, &exitErr) || exitErr.Code != code):
		t.Errorf("error = %v, want exit code %d", err, code)
	}
}

// gone tells that the process has ended: it is reaped or is a zombie that its new parent
// has not reaped yet.
func gone(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	fields := strings.Fields(string(stat))
	return err == nil && len(fields) > 2 && fields[2] == "Z"
}

// TestKillDelay checks the delay of decision q4 and the real timer of SIGKILL, which the
// other tests replace.
func TestKillDelay(t *testing.T) {
	if killDelay != 10*time.Second {
		t.Errorf("killDelay = %v, want 10s", killDelay)
	}
	if reflect.ValueOf(killTimer).Pointer() != reflect.ValueOf(time.After).Pointer() {
		t.Error("killTimer is not time.After")
	}
}

// killSwitch replaces the timer of SIGKILL for one test: the test learns the requested
// delay and fires the timer itself, so the order of SIGTERM and SIGKILL does not depend
// on the time.
type killSwitch struct {
	requests chan time.Duration
	fire     chan time.Time
}

// newKillSwitch installs a killSwitch until the end of the test.
func newKillSwitch(t *testing.T) *killSwitch {
	t.Helper()
	k := &killSwitch{requests: make(chan time.Duration, 1), fire: make(chan time.Time)}
	saved := killTimer
	killTimer = func(d time.Duration) <-chan time.Time {
		k.requests <- d
		return k.fire
	}
	t.Cleanup(func() { killTimer = saved })
	return k
}

// holdThenKill checks that the group waits for SIGKILL: the timer is requested for
// killDelay, after a pause the process pid that ignores SIGTERM still runs and the call
// has not returned. Then it fires the timer and waits for the end of the process.
func holdThenKill[T any](t *testing.T, k *killSwitch, pid int, done <-chan T) {
	t.Helper()
	d := receive(t, k.requests, time.Now().Add(5*time.Second), "the SIGKILL timer")
	if d != killDelay {
		t.Errorf("SIGKILL timer for %v, want killDelay %v", d, killDelay)
	}
	time.Sleep(200 * time.Millisecond)
	if gone(pid) {
		t.Fatalf("process %d ended before SIGKILL", pid)
	}
	select {
	case <-done:
		t.Fatal("returned before SIGKILL")
	default:
	}
	close(k.fire)
	waitGone(t, pid)
}

// waitMarker waits until the file has all the words, one per line.
func waitMarker(t *testing.T, path string, words ...string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, _ := os.ReadFile(path)
		lines := strings.Fields(string(data))
		if !slices.ContainsFunc(words, func(w string) bool {
			return !slices.Contains(lines, w)
		}) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s has %q, want %q", path, data, words)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// killGroupAtCleanup kills the process group of pid at the end of the test, so a failed
// test leaves no processes behind. A process in the group of the test itself is not the
// process of a command that leads its own group: the test fails and no signal is sent.
func killGroupAtCleanup(t *testing.T, pid int) {
	t.Helper()
	pgid, err := syscall.Getpgid(pid)
	if err != nil {
		t.Fatalf("Getpgid(%d): %v", pid, err)
	}
	if pgid <= 1 || pgid == syscall.Getpgrp() {
		t.Fatalf("process %d is in group %d, not in the group of a command", pid, pgid)
	}
	t.Cleanup(func() { _ = syscall.Kill(-pgid, syscall.SIGKILL) })
}

// TestLocal_Run_cancel cancels groupScript: both processes record SIGTERM, the child
// that ignores it lives until SIGKILL after the timer of killDelay ends the group.
func TestLocal_Run_cancel(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	requireProc(t)
	k := newKillSwitch(t)
	dir := t.TempDir()
	marker, pidFile := filepath.Join(dir, "term"), filepath.Join(dir, "child")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := Cmd{Path: "sh", Args: []string{"-c", groupScript, "sh", marker, pidFile}}
	done := async(func() error { return NewLocal().Run(ctx, c) })
	child := waitPID(t, pidFile)
	killGroupAtCleanup(t, child)
	cancel()
	waitMarker(t, marker, "leader", "child")
	holdThenKill(t, k, child, done)
	checkCanceled(t, receive(t, done, time.Now().Add(5*time.Second), "Run()"))
}

// TestLocal_Run_cancelDetached cancels a command whose child ignores SIGTERM and keeps
// neither the stdout nor the stderr: Run returns only after SIGKILL ends the group.
func TestLocal_Run_cancelDetached(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	requireProc(t)
	k := newKillSwitch(t)
	pidFile := filepath.Join(t.TempDir(), "child")
	script := `sh -c 'trap "" TERM; echo $$ > "$1"; exec sleep 30' sh "$1" \
	>/dev/null 2>&1 &
wait`
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := Cmd{Path: "sh", Args: []string{"-c", script, "sh", pidFile}}
	done := async(func() error { return NewLocal().Run(ctx, c) })
	child := waitPID(t, pidFile)
	killGroupAtCleanup(t, child)
	cancel()
	holdThenKill(t, k, child, done)
	checkCanceled(t, receive(t, done, time.Now().Add(5*time.Second), "Run()"))
}

// TestLocal_Pipe_emptyGroup cancels the context after the group of the reaped leader has
// become empty and before the wait function: the number of the group may belong to other
// processes by then, so no signal goes to it and the leader keeps its result.
func TestLocal_Pipe_emptyGroup(t *testing.T) {
	requirePrograms(t, "sh")
	var mu sync.Mutex
	var sent []syscall.Signal
	saved := sendSignal
	sendSignal = func(pid int, sig syscall.Signal) error {
		mu.Lock()
		sent = append(sent, sig)
		mu.Unlock()
		return syscall.Kill(pid, sig)
	}
	t.Cleanup(func() { sendSignal = saved })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := Cmd{Path: "sh", Args: []string{"-c", "printf leader"}}
	stream, wait, err := NewLocal().Pipe(ctx, c)
	if err != nil {
		t.Fatalf("Pipe() error = %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	got := receive(t, readAll(stream), deadline, "reading the stream")
	if got.err != nil || string(got.data) != "leader" {
		t.Errorf("read %q, %v, want %q", got.data, got.err, "leader")
	}
	// The pause lets the reaped leader and the check of its empty group pass.
	time.Sleep(50 * groupPoll)
	cancel()
	checkResult(t, receive(t, async(wait), deadline, "wait()"), 0)
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 0 {
		t.Errorf("signals %v after the group was empty", sent)
	}
}

// readResult is the outcome of reading a whole stream.
type readResult struct {
	data []byte
	err  error
}

// readAll reads the stream to the end in a goroutine.
func readAll(r io.Reader) <-chan readResult {
	return async(func() readResult {
		data, err := io.ReadAll(r)
		return readResult{data: data, err: err}
	})
}

// TestLocal_Pipe_cancel cancels groupScript while the caller reads the stream and has
// not called the wait function: SIGKILL after the timer of killDelay ends the group and
// the read.
func TestLocal_Pipe_cancel(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	requireProc(t)
	k := newKillSwitch(t)
	dir := t.TempDir()
	marker, pidFile := filepath.Join(dir, "term"), filepath.Join(dir, "child")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := Cmd{Path: "sh", Args: []string{"-c", groupScript, "sh", marker, pidFile}}
	stream, wait, err := NewLocal().Pipe(ctx, c)
	if err != nil {
		t.Fatalf("Pipe() error = %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	child := waitPID(t, pidFile)
	killGroupAtCleanup(t, child)
	cancel()
	read := readAll(stream)
	waitMarker(t, marker, "leader", "child")
	holdThenKill(t, k, child, read)
	deadline := time.Now().Add(5 * time.Second)
	if got := receive(t, read, deadline, "reading the stream"); got.err != nil {
		t.Errorf("read: %v", got.err)
	}
	checkCanceled(t, receive(t, async(wait), deadline, "wait()"))
}

// TestLocal_Pipe_cancelBeforeWait cancels the context after the leader has exited and
// the stream has ended, before the wait function: the child records SIGTERM in the
// file $3, survives it with its sleep that keeps stdout open and gets SIGKILL; the wait
// function returns after it with the result of the leader.
func TestLocal_Pipe_cancelBeforeWait(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	requireProc(t)
	setKillDelay(t, 300*time.Millisecond)
	k := newKillSwitch(t)
	dir := t.TempDir()
	childFile, leaderFile := filepath.Join(dir, "child"), filepath.Join(dir, "leader")
	marker := filepath.Join(dir, "term")
	script := `sh -c 'trap "" TERM
sleep 30 &
trap "echo child >> \"\$2\"" TERM
echo $$ > "$1"
wait
wait' sh "$1" "$3" &
echo $$ > "$2"
printf leader`
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	args := []string{"-c", script, "sh", childFile, leaderFile, marker}
	c := Cmd{Path: "sh", Args: args}
	stream, wait, err := NewLocal().Pipe(ctx, c)
	if err != nil {
		t.Fatalf("Pipe() error = %v", err)
	}
	child := waitPID(t, childFile)
	killGroupAtCleanup(t, child)
	waitReaped(t, waitPID(t, leaderFile))
	deadline := time.Now().Add(5 * time.Second)
	got := receive(t, readAll(stream), deadline, "reading the stream")
	if got.err != nil || string(got.data) != "leader" {
		t.Errorf("read %q, %v, want %q", got.data, got.err, "leader")
	}
	cancel()
	waited := async(wait)
	waitMarker(t, marker, "child")
	holdThenKill(t, k, child, waited)
	checkResult(t, receive(t, waited, time.Now().Add(5*time.Second), "wait()"), 0)
}

// TestLocal_Pipe_cancelOutside cancels a command whose child has left the process group
// and keeps stdout open: the stream ends right after the end of the group, well before
// killDelay.
func TestLocal_Pipe_cancelOutside(t *testing.T) {
	requirePrograms(t, "sh", "setsid", "sleep")
	setKillDelay(t, time.Second)
	pidFile := filepath.Join(t.TempDir(), "child")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	script := `setsid sleep 30 &
echo $! > "$1"
wait`
	c := Cmd{Path: "sh", Args: []string{"-c", script, "sh", pidFile}}
	stream, wait, err := NewLocal().Pipe(ctx, c)
	if err != nil {
		t.Fatalf("Pipe() error = %v", err)
	}
	child := waitPID(t, pidFile)
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	deadline := time.Now().Add(killDelay / 2)
	cancel()
	got := receive(t, readAll(stream), deadline, "reading the stream")
	if got.err != nil {
		t.Errorf("read: %v", got.err)
	}
	err = receive(t, async(wait), deadline, "wait()")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("wait() error = %v, want context.Canceled", err)
	}
}

// eventually waits until cond holds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen in time", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestLocal_cancelZombie cancels the context after the process has exited and before
// exec.Cmd.Wait has reaped it: the zombie has finished by itself, so the result is its
// exit code and not the error of the context.
func TestLocal_cancelZombie(t *testing.T) {
	requirePrograms(t, "sh")
	requireProc(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p, err := newProcess(ctx, Cmd{Path: "sh", Args: []string{"-c", "exit 3"}})
	if err != nil {
		t.Fatalf("newProcess() error = %v", err)
	}
	if err := p.start(); err != nil {
		t.Fatalf("start() error = %v", err)
	}
	pid := p.osCmd.Process.Pid
	exit := fmt.Sprintf("the exit of process %d", pid)
	eventually(t, exit, func() bool { return gone(pid) })
	cancel()
	eventually(t, "the reaction to the cancellation", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.signaled
	})
	err = p.osCmd.Wait()
	p.setWaited()
	p.unwatch()
	checkResult(t, p.result(err), 3)
}

// TestLocal_Pipe_exitBeforeCancel cancels the context after the process has exited and
// before the wait function: the result of the process stands.
func TestLocal_Pipe_exitBeforeCancel(t *testing.T) {
	requirePrograms(t, "sh")
	tests := []struct {
		name string
		code int
	}{
		{name: "success", code: 0},
		{name: "exit code", code: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			script := fmt.Sprintf("echo $$; exit %d", tt.code)
			c := Cmd{Path: "sh", Args: []string{"-c", script}}
			deadline := time.Now().Add(killDelay)
			stream, wait, err := NewLocal().Pipe(ctx, c)
			if err != nil {
				t.Fatalf("Pipe() error = %v", err)
			}
			got := receive(t, readAll(stream), deadline, "reading the stream")
			if got.err != nil {
				t.Fatalf("read: %v", got.err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(got.data)))
			if err != nil {
				t.Fatalf("pid %q: %v", got.data, err)
			}
			waitReaped(t, pid)
			cancel()
			checkResult(t, receive(t, async(wait), deadline, "wait()"), tt.code)
		})
	}
}

// waitReaped waits until the process is reaped: a zombie still accepts signal 0.
func waitReaped(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process %d is not reaped", pid)
}

// startBackground waits for the processes of a background script, kills the child at
// the end of the test, waits until the leader is reaped and returns the child.
func startBackground(t *testing.T, childFile, leaderFile string) int {
	t.Helper()
	child := waitPID(t, childFile)
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	waitReaped(t, waitPID(t, leaderFile))
	return child
}

// backgroundCases are the cases of the tests with background children: the exit code of
// the leader and the cancellation after its exit, which also ends the child.
var backgroundCases = []struct {
	name   string
	code   int
	cancel bool
}{
	{name: "success", code: 0},
	{name: "exit code", code: 3},
	{name: "success and cancellation after the exit", code: 0, cancel: true},
	{name: "exit code and cancellation after the exit", code: 3, cancel: true},
}

// backgroundCmd runs backgroundScript with the files in a new temporary directory.
func backgroundCmd(t *testing.T, code int) (c Cmd, childFile, leaderFile string) {
	t.Helper()
	dir := t.TempDir()
	childFile = filepath.Join(dir, "child")
	leaderFile = filepath.Join(dir, "leader")
	args := []string{"-c", backgroundScript, "sh", childFile, leaderFile}
	args = append(args, strconv.Itoa(code))
	return Cmd{Path: "sh", Args: args}, childFile, leaderFile
}

// TestLocal_Run_background runs backgroundScript: Run returns the result of the leader
// and its output within killDelay after its exit; a cancellation ends the child.
func TestLocal_Run_background(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	requireProc(t)
	setKillDelay(t, time.Second)
	for _, tt := range backgroundCases {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c, childFile, leaderFile := backgroundCmd(t, tt.code)
			var stdout bytes.Buffer
			c.Stdout = &stdout
			done := async(func() error { return NewLocal().Run(ctx, c) })
			child := startBackground(t, childFile, leaderFile)
			deadline := time.Now().Add(killDelay + killDelay/2)
			if tt.cancel {
				cancel()
			}
			checkResult(t, receive(t, done, deadline, "Run()"), tt.code)
			if stdout.String() != "leader" {
				t.Errorf("stdout = %q, want %q", stdout.String(), "leader")
			}
			if tt.cancel {
				waitGone(t, child)
			}
		})
	}
}

// TestLocal_Pipe_background runs backgroundScript through Pipe: the stream ends within
// killDelay after the exit of the leader with its output, wait returns its result; a
// cancellation ends the child.
func TestLocal_Pipe_background(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	requireProc(t)
	setKillDelay(t, time.Second)
	for _, tt := range backgroundCases {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c, childFile, leaderFile := backgroundCmd(t, tt.code)
			stream, wait, err := NewLocal().Pipe(ctx, c)
			if err != nil {
				t.Fatalf("Pipe() error = %v", err)
			}
			child := startBackground(t, childFile, leaderFile)
			deadline := time.Now().Add(killDelay + killDelay/2)
			if tt.cancel {
				cancel()
			}
			got := receive(t, readAll(stream), deadline, "reading the stream")
			if got.err != nil || string(got.data) != "leader" {
				t.Errorf("read %q, %v, want %q", got.data, got.err, "leader")
			}
			checkResult(t, receive(t, async(wait), deadline, "wait()"), tt.code)
			if tt.cancel {
				waitGone(t, child)
			}
		})
	}
}

// TestLocal_Pipe_endless runs a command whose child writes to stdout without an end: the
// stream still ends soon after killDelay after the exit of the leader.
func TestLocal_Pipe_endless(t *testing.T) {
	requirePrograms(t, "sh", "yes")
	setKillDelay(t, 300*time.Millisecond)
	dir := t.TempDir()
	childFile, leaderFile := filepath.Join(dir, "child"), filepath.Join(dir, "leader")
	script := `yes &
echo $! > "$1"
echo $$ > "$2"`
	c := Cmd{Path: "sh", Args: []string{"-c", script, "sh", childFile, leaderFile}}
	stream, wait, err := NewLocal().Pipe(context.Background(), c)
	if err != nil {
		t.Fatalf("Pipe() error = %v", err)
	}
	startBackground(t, childFile, leaderFile)
	deadline := time.Now().Add(killDelay + 2*time.Second)
	copied := async(func() error {
		_, err := io.Copy(io.Discard, stream)
		return err
	})
	if err := receive(t, copied, deadline, "reading the stream"); err != nil {
		t.Errorf("read: %v", err)
	}
	if err := receive(t, async(wait), deadline, "wait()"); err != nil {
		t.Errorf("wait() error = %v", err)
	}
}

// errWrite is the error of errWriter.
var errWrite = errors.New("writer failed")

// errWriter fails every write with err.
type errWriter struct {
	err error
}

func (w errWriter) Write([]byte) (int, error) {
	return 0, w.err
}

// TestLocal_stderrWriteError gives Run and Pipe a Cmd.Stderr that fails: the result of
// a successful exit is the write error, also os.ErrDeadlineExceeded of a connection, and
// a program that keeps writing to stderr ends on EPIPE instead of a block.
func TestLocal_stderrWriteError(t *testing.T) {
	requirePrograms(t, "sh", "yes")
	modes := []struct {
		name  string
		start func(t *testing.T, c Cmd) <-chan error
	}{
		{
			name: "Run",
			start: func(_ *testing.T, c Cmd) <-chan error {
				return async(func() error {
					return NewLocal().Run(context.Background(), c)
				})
			},
		},
		{
			name: "Pipe",
			start: func(t *testing.T, c Cmd) <-chan error {
				_, wait, err := NewLocal().Pipe(context.Background(), c)
				if err != nil {
					t.Fatalf("Pipe() error = %v", err)
				}
				return async(wait)
			},
		},
	}
	tests := []struct {
		name     string
		script   string
		writeErr error
		wantExit bool
	}{
		{name: "success", script: "printf err >&2", writeErr: errWrite},
		{
			name:     "success with a write timeout",
			script:   "printf err >&2",
			writeErr: os.ErrDeadlineExceeded,
		},
		{
			name:     "endless stderr",
			script:   "yes >&2",
			writeErr: errWrite,
			wantExit: true,
		},
	}
	for _, mode := range modes {
		for _, tt := range tests {
			t.Run(mode.name+" "+tt.name, func(t *testing.T) {
				c := Cmd{
					Path:   "sh",
					Args:   []string{"-c", tt.script},
					Stderr: errWriter{err: tt.writeErr},
				}
				deadline := time.Now().Add(killDelay)
				err := receive(t, mode.start(t, c), deadline, mode.name)
				var exitErr *ExitError
				isExit := errors.As(err, &exitErr)
				switch {
				case tt.wantExit && !isExit:
					t.Errorf("error = %v, want *ExitError", err)
				case !tt.wantExit && (!errors.Is(err, tt.writeErr) || isExit):
					t.Errorf("error = %v, want %v", err, tt.writeErr)
				}
			})
		}
	}
}

// TestLocal_Run_sharedWriter gives Run one writer as Stdout and Stderr, while the program
// writes to both at the same time: no write is lost or torn.
func TestLocal_Run_sharedWriter(t *testing.T) {
	requirePrograms(t, "sh", "yes", "head")
	const lines = 20000
	script := `yes out | head -n "$1" &
yes err | head -n "$1" >&2
wait`
	var out bytes.Buffer
	c := Cmd{
		Path:   "sh",
		Args:   []string{"-c", script, "sh", strconv.Itoa(lines)},
		Stdout: &out,
		Stderr: &out,
	}
	if err := NewLocal().Run(context.Background(), c); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	got := out.String()
	for _, word := range []string{"out", "err"} {
		if n := strings.Count(got, word+"\n"); n != lines {
			t.Errorf("%q lines = %d, want %d", word, n, lines)
		}
	}
	if len(got) != 2*lines*len("out\n") {
		t.Errorf("output has %d bytes, want %d", len(got), 2*lines*len("out\n"))
	}
}

// waitPID waits until the script has written a process ID to the file.
func waitPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && strings.HasSuffix(string(data), "\n") {
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil {
				t.Fatalf("pid %q: %v", data, err)
			}
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the script did not write %s", path)
	return 0
}

// waitGone waits until the process is gone or is a zombie that its new parent has not
// reaped yet.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if gone(pid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("child process %d is still running", pid)
}

func TestLocal_Pipe(t *testing.T) {
	requirePrograms(t, "sh", "cat")
	tests := []struct {
		name  string
		c     Cmd
		input string
		want  string
	}{
		{name: "cat", c: Cmd{Path: "cat"}, input: "one\ntwo\n", want: "one\ntwo\n"},
		{
			name: "env without sudo",
			c: Cmd{
				Path: "sh",
				Args: []string{"-c", `printf '%s\n' "$MEGA_DOUB_TEST_VAR"; cat`},
				Env:  []string{"MEGA_DOUB_TEST_VAR=inner"},
			},
			input: "data",
			want:  "inner\ndata",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deadline := time.Now().Add(killDelay)
			stream, wait, err := NewLocal().Pipe(context.Background(), tt.c)
			if err != nil {
				t.Fatalf("Pipe() error = %v", err)
			}
			if _, err := io.WriteString(stream, tt.input); err != nil {
				t.Fatalf("write: %v", err)
			}
			if err := stream.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}
			got := receive(t, readAll(stream), deadline, "reading the stream")
			if got.err != nil {
				t.Fatalf("read: %v", got.err)
			}
			if string(got.data) != tt.want {
				t.Errorf("read %q, want %q", got.data, tt.want)
			}
			if err := receive(t, async(wait), deadline, "wait()"); err != nil {
				t.Errorf("wait() error = %v", err)
			}
			if err := receive(t, async(wait), deadline, "second wait()"); err != nil {
				t.Errorf("second wait() error = %v", err)
			}
		})
	}
}

// TestLocal_Pipe_refused checks the calls that fail without a start: the program would
// create the marker file.
func TestLocal_Pipe_refused(t *testing.T) {
	requirePrograms(t, "sh")
	fakeSudo(t)
	tests := []struct {
		name     string
		path     string // the program; empty means sh
		stdin    io.Reader
		stdout   io.Writer
		env      []string
		sudo     bool
		canceled bool
		wantErr  error
	}{
		{name: "stdin", stdin: strings.NewReader(""), wantErr: errPipeStream},
		{name: "context canceled", canceled: true, wantErr: context.Canceled},
		{
			name:     "context canceled and the program is missing",
			path:     "mega-doub-test-no-such-program",
			canceled: true,
			wantErr:  context.Canceled,
		},
		{name: "stdout", stdout: io.Discard, wantErr: errPipeStream},
		{
			name:    "env under the wrapper",
			env:     []string{"A=1"},
			sudo:    true,
			wantErr: errEnvStdin,
		},
		{name: "invalid variable name", env: []string{"1BAD=x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "ran")
			c := Cmd{
				Path:   cmp.Or(tt.path, "sh"),
				Args:   []string{"-c", `: > "$1"`, "sh", marker},
				Env:    tt.env,
				Sudo:   tt.sudo,
				Stdin:  tt.stdin,
				Stdout: tt.stdout,
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.canceled {
				cancel()
			}
			stream, wait, err := NewLocal().Pipe(ctx, c)
			if err == nil {
				t.Fatal("Pipe() error = nil")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("Pipe() error = %v, want %v", err, tt.wantErr)
			}
			if stream != nil || wait != nil {
				t.Error("Pipe() returned a stream with an error")
			}
			if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("the program ran: stat error = %v", statErr)
			}
		})
	}
}

func TestLocal_ReadFile(t *testing.T) {
	requirePrograms(t, "sh", "cat")
	sudoLog := fakeSudo(t)
	dir := t.TempDir()
	for _, name := range []string{"data", "-n", "-"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name     string
		path     string
		opts     []ReadOption
		want     string
		wantCode int
	}{
		{name: "direct", path: filepath.Join(dir, "data"), want: "data"},
		{
			name: "sudo",
			path: filepath.Join(dir, "data"),
			opts: []ReadOption{WithSudo()},
			want: "data",
		},
		{
			name: "sudo relative path with a dash",
			path: "-n",
			opts: []ReadOption{WithSudo()},
			want: "-n",
		},
		{
			name: "sudo relative path of one dash",
			path: "-",
			opts: []ReadOption{WithSudo()},
			want: "-",
		},
		{
			name:     "sudo missing file",
			path:     filepath.Join(dir, "missing"),
			opts:     []ReadOption{WithSudo()},
			wantCode: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !filepath.IsAbs(tt.path) {
				t.Chdir(dir)
			}
			if err := os.Remove(sudoLog); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			got, err := NewLocal().ReadFile(context.Background(), tt.path, tt.opts...)
			// Only a call with WithSudo goes through sudo, and then it runs cat.
			calls, _ := os.ReadFile(sudoLog)
			viaSudo := strings.HasPrefix(string(calls), "cat -- ")
			if viaSudo != (len(tt.opts) > 0) {
				t.Errorf("sudo calls = %q, with options %d", calls, len(tt.opts))
			}
			if tt.wantCode != 0 {
				var exitErr *ExitError
				if !errors.As(err, &exitErr) || exitErr.Code != tt.wantCode ||
					exitErr.Path != "cat" {
					t.Errorf("ReadFile() error = %v, want cat with exit code %d", err,
						tt.wantCode)
				}
				return
			}
			if err != nil || string(got) != tt.want {
				t.Errorf("ReadFile() = %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}

func TestNewLocal(t *testing.T) {
	if got := NewLocal(); got == nil {
		t.Error("NewLocal() = nil")
	}
}

func TestLocal_Kind(t *testing.T) {
	if got := NewLocal().Kind(); got != KindLocal {
		t.Errorf("Local.Kind() = %q, want %q", got, KindLocal)
	}
}

func TestLocal_Close(t *testing.T) {
	l := NewLocal()
	for i := range 2 {
		if err := l.Close(); err != nil {
			t.Errorf("call %d: Local.Close() error = %v", i+1, err)
		}
	}
}

func TestLocal_Dial(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	accepted := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			_, err = io.WriteString(conn, "hello")
			_ = conn.Close()
		}
		accepted <- err
	}()
	conn, err := NewLocal().Dial(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("Local.Dial() error = %v", err)
	}
	defer func() { _ = conn.Close() }()
	got, err := io.ReadAll(conn)
	if err != nil || string(got) != "hello" {
		t.Errorf("read %q, %v, want %q", got, err, "hello")
	}
	if err := <-accepted; err != nil {
		t.Errorf("accept: %v", err)
	}
}
