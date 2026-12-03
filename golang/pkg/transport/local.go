// cspell:ignore pgid Setpgid ESRCH EAGAIN EPIPE unwatch unwatched

// Package transport is documented in transport.go.
package transport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// killDelay is the time between SIGTERM and SIGKILL to the process group after the
// cancellation of the context. It also bounds how long the output of a finished process
// stays open for its background children. Internal tests shorten it.
var killDelay = 10 * time.Second

// killTimer starts the wait for SIGKILL after SIGTERM. Internal tests replace it to
// fire the timer themselves.
var killTimer = time.After

// sendSignal sends SIGTERM and SIGKILL to the process group. Internal tests replace it to
// see the signals.
var sendSignal = syscall.Kill

// groupPoll is the interval of the checks whether the process group is gone.
const groupPoll = 10 * time.Millisecond

// pipeLimit bounds the data kept from the stdout pipe of Pipe at the end of the stream;
// it is not less than the default maximum size of a pipe on Linux.
const pipeLimit = 1 << 20

// Local runs programs on the host of mega-doub.
type Local struct{}

var _ Transport = (*Local)(nil)

// NewLocal returns the local transport.
func NewLocal() *Local {
	return &Local{}
}

// Kind returns KindLocal.
func (*Local) Kind() string {
	return KindLocal
}

// Run starts c in its own process group and waits for it. The cancellation of ctx
// before Run returns sends SIGTERM to the group and SIGKILL killDelay later to what is
// left of it, also when only background children of a finished process are left; Run
// then returns when the group is gone or killed.
//
// The result is the error of ctx only when the process had not finished before the
// cancellation. Without /proc, for example on macOS, a cancellation exactly at the exit
// of the process, before it is reaped, may give the error of ctx instead of its result.
//
// Run returns only after a started read of Cmd.Stdin and a started write to Cmd.Stdout
// and Cmd.Stderr end. A stream of the caller that blocks forever holds Run also after
// the cancellation, because nothing can interrupt its Read or Write.
//
// Under Sudo, sudo passes signals on only to the command it starts. So the descendants
// of the command that run as root, and the command itself when it ignores SIGTERM, may
// outlive the cancellation and SIGKILL to the group.
func (*Local) Run(ctx context.Context, c Cmd) error {
	p, err := newProcess(ctx, c)
	if err != nil {
		return err
	}
	if err := p.start(); err != nil {
		return err
	}
	err = p.osCmd.Wait()
	p.setWaited()
	p.unwatch()
	return p.result(err)
}

// Pipe starts c with its stdin and stdout as the returned stream. The process is reaped
// as soon as it exits, so a cancellation after its exit keeps its own result. Without
// /proc, for example on macOS, a cancellation exactly at the exit, before the process is
// reaped, may give the error of ctx instead of its result.
//
// The stream ends killDelay after the exit or right after the end of the group that a
// cancellation has stopped, even if other processes keep the stdout open; the data
// already in the pipe is kept. Until the wait function returns or the group is empty,
// the cancellation also stops the processes left in the group after the exit, and the
// wait function returns after their end.
//
// Under Sudo, sudo passes signals on only to the command it starts. So the descendants
// of the command that run as root, and the command itself when it ignores SIGTERM, may
// outlive the cancellation and SIGKILL to the group.
func (*Local) Pipe(ctx context.Context, c Cmd) (io.ReadWriteCloser, func() error, error) {
	if c.Stdin != nil || c.Stdout != nil {
		return nil, nil, callError(c, errPipeStream)
	}
	p, err := newProcess(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	if p.wrapped {
		return nil, nil, fmt.Errorf("%s: %w", p.text(), errEnvStdin)
	}
	// Own pipes for all three streams: exec.Cmd.Wait then returns right at the exit and
	// closes nothing that the caller still reads.
	var ends [6]*os.File
	for i := 0; i < len(ends); i += 2 {
		if ends[i], ends[i+1], err = os.Pipe(); err != nil {
			closeFiles(ends[:i]...)
			return nil, nil, fmt.Errorf("%s: %w", p.text(), err)
		}
	}
	stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW := ends[0], ends[1], ends[2],
		ends[3], ends[4], ends[5]
	p.osCmd.Stdin, p.osCmd.Stdout, p.osCmd.Stderr = stdinR, stdoutW, stderrW
	err = p.start()
	// The parent copies of the child ends would keep stdin open and hide the EOF of
	// stdout and stderr.
	closeFiles(stdinR, stdoutW, stderrW)
	if err != nil {
		closeFiles(stdinW, stdoutR, stderrR)
		return nil, nil, err
	}
	stderrDone := make(chan struct{})
	var stderrErr error
	go func() {
		defer close(stderrDone)
		stderrErr = copyStderr(p.stderr, stderrR)
		// After a failed write nobody reads the pipe: the close gives the process EPIPE
		// instead of a block, as with Run.
		_ = stderrR.Close()
	}()
	out := &stdoutReader{f: stdoutR}
	done := make(chan error, 1)
	go func() {
		err := p.osCmd.Wait()
		p.setWaited()
		go p.unwatchWhenEmpty()
		end := make(chan struct{})
		go func() {
			timer := time.NewTimer(p.killDelay)
			select {
			case <-timer.C:
			case <-p.stopped:
			}
			timer.Stop()
			close(end)
			out.expire()
		}()
		select {
		case <-stderrDone:
		case <-end:
			// After SIGKILL the pipe ends at once unless a process outside the group
			// keeps it; groupPoll lets the rest of the data through.
			select {
			case <-stderrDone:
			case <-time.After(groupPoll):
				_ = stderrR.SetReadDeadline(time.Now())
				<-stderrDone
			}
		}
		if p.isTerminated() {
			<-p.stopped
		}
		if err == nil {
			err = stderrErr
		}
		done <- p.result(err)
	}()
	closeStdin := sync.OnceValue(stdinW.Close)
	wait := sync.OnceValue(func() error {
		_ = closeStdin()
		err := <-done
		p.unwatch()
		_ = stdoutR.Close()
		return err
	})
	return stream{Reader: out, Writer: stdinW, closeStdin: closeStdin}, wait, nil
}

// stdoutReader reads the stdout of a Pipe process. After expire the next read takes what
// the pipe holds without waiting, at most pipeLimit bytes, and closes the pipe; the
// stream ends when these data are read.
type stdoutReader struct {
	f       *os.File
	expired atomic.Bool
	drained bool
	rest    []byte
}

// expire ends the stream and wakes a read that waits for data.
func (r *stdoutReader) expire() {
	r.expired.Store(true)
	_ = r.f.SetReadDeadline(time.Now())
}

// Read reads from the pipe until expire, then from the data kept at the end.
func (r *stdoutReader) Read(b []byte) (int, error) {
	if !r.drained {
		n, err := r.f.Read(b)
		if n > 0 || !r.expired.Load() || !errors.Is(err, os.ErrDeadlineExceeded) {
			return n, err
		}
		r.drain()
	}
	if len(r.rest) == 0 {
		return 0, io.EOF
	}
	n := copy(b, r.rest)
	r.rest = r.rest[n:]
	return n, nil
}

// drain keeps what the pipe holds and closes it. The reads go around the deadline set by
// expire, because a passed deadline fails a read before it looks into the pipe; the pipe
// is in the non-blocking mode, so an empty pipe gives EAGAIN at once.
func (r *stdoutReader) drain() {
	r.drained = true
	defer func() { _ = r.f.Close() }()
	if r.f.SetReadDeadline(time.Time{}) != nil {
		return
	}
	raw, err := r.f.SyscallConn()
	if err != nil {
		return
	}
	buf := make([]byte, 32*1024)
	for len(r.rest) < pipeLimit {
		var n int
		var readErr error
		err := raw.Read(func(fd uintptr) bool {
			n, readErr = syscall.Read(int(fd), buf[:min(len(buf), pipeLimit-len(r.rest))])
			return true
		})
		if err != nil || readErr != nil || n <= 0 {
			return
		}
		r.rest = append(r.rest, buf[:n]...)
	}
}

// copyStderr copies the pipe to w until its end. The read deadline that Pipe sets on the
// pipe ends the copy without an error; a write error, also os.ErrDeadlineExceeded of w,
// is returned as Run does.
func copyStderr(w io.Writer, r *os.File) error {
	buf := make([]byte, 32*1024)
	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return err
			}
		}
		switch {
		case readErr == nil:
		case errors.Is(readErr, io.EOF), errors.Is(readErr, os.ErrDeadlineExceeded):
			return nil
		default:
			return readErr
		}
	}
}

// closeFiles closes the files and drops the errors: they are ends of unused pipes.
func closeFiles(files ...*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}

// Dial opens a connection from this host.
func (*Local) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, address)
}

// ReadFile reads the file with os.ReadFile, under sudo through Run.
func (l *Local) ReadFile(ctx context.Context, path string, opts ...ReadOption) (
	[]byte, error,
) {
	if !newReadOptions(opts...).sudo {
		return os.ReadFile(path)
	}
	var out bytes.Buffer
	// The path "-" would make cat read stdin, so it goes as the file "./-".
	if path == "-" {
		path = "./-"
	}
	c := Cmd{Path: "cat", Args: []string{"--", path}, Sudo: true, Stdout: &out}
	if err := l.Run(ctx, c); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Close does nothing: the local transport holds no connection.
func (*Local) Close() error {
	return nil
}

// stream joins the stdout and the stdin of a process; Close closes the stdin once.
type stream struct {
	io.Reader
	io.Writer
	closeStdin func() error
}

// Close closes the stdin of the process; a repeated call returns the first result.
func (s stream) Close() error {
	return s.closeStdin()
}

// lockedWriter serializes the writes of the stdout and the stderr of one process, which
// exec.Cmd copies in separate goroutines.
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

// Write writes b under the shared lock.
func (l lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

// process is one command of the local transport from the preparation to the result.
type process struct {
	ctx   context.Context
	cmd   Cmd
	osCmd *exec.Cmd
	tail  tailBuffer
	// stderr receives the stderr of the process: the tail and Cmd.Stderr.
	stderr io.Writer
	// wrapped tells that the environment wrapper takes stdin.
	wrapped bool
	// killDelay, killTimer and sendSignal are the values of the package variables at
	// the preparation: goroutines that outlive Run and Pipe do not read the variables.
	killDelay  time.Duration
	killTimer  func(time.Duration) <-chan time.Time
	sendSignal func(int, syscall.Signal) error
	// stopWatch stops the reaction to the cancellation of ctx; watchDone is closed when
	// that reaction has run.
	stopWatch   func() bool
	watchDone   chan struct{}
	unwatchOnce sync.Once
	// unwatched is closed when unwatch has returned.
	unwatched chan struct{}
	// stopped is closed after SIGTERM, when the group is gone or killed, or at once when
	// the group was already gone.
	stopped chan struct{}
	mu      sync.Mutex
	// signaled tells that the cancellation has been handled; waited, that exec.Cmd.Wait
	// has returned; terminated, that the process had not been reaped before SIGTERM.
	signaled, waited, terminated bool
	cancelErr                    error
}

// newProcess checks c and sets up the command without starting it.
func newProcess(ctx context.Context, c Cmd) (*process, error) {
	// The copy keeps the text of the errors of a started command when the caller changes
	// its slice.
	c.Args = slices.Clone(c.Args)
	inv, err := prepare(c, c.Sudo)
	if err != nil {
		return nil, callError(c, err)
	}
	p := &process{
		ctx:        ctx,
		cmd:        c,
		wrapped:    inv.wrapped,
		killDelay:  killDelay,
		killTimer:  killTimer,
		sendSignal: sendSignal,
		watchDone:  make(chan struct{}),
		unwatched:  make(chan struct{}),
		stopped:    make(chan struct{}),
	}
	stdout, stderr := c.Stdout, c.Stderr
	if stdout != nil && stderr != nil {
		mu := &sync.Mutex{}
		stdout, stderr = lockedWriter{mu: mu, w: stdout}, lockedWriter{mu: mu, w: stderr}
	}
	p.stderr = &p.tail
	if stderr != nil {
		p.stderr = io.MultiWriter(&p.tail, stderr)
	}
	e := exec.CommandContext(ctx, inv.argv[0], inv.argv[1:]...)
	e.Dir = c.Dir
	if len(inv.env) > 0 {
		e.Env = append(os.Environ(), inv.env...)
	}
	e.Stdin = inv.stdin
	e.Stdout = stdout
	e.Stderr = p.stderr
	e.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	e.Cancel = p.cancel
	e.WaitDelay = p.killDelay
	p.osCmd = e
	return p, nil
}

// text is the command for errors.
func (p *process) text() string {
	return commandText(p.cmd.Path, p.cmd.Args)
}

// start starts the process and watches ctx until unwatch. A failure, also the error of
// ctx canceled before the start, is an error of the start: no signal has been sent.
func (p *process) start() error {
	// exec.Cmd.Start looks for the program before it looks at ctx, so a missing program
	// would hide the cancellation.
	if err := p.ctx.Err(); err != nil {
		return fmt.Errorf("start %s: %w", p.text(), err)
	}
	if err := p.osCmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", p.text(), err)
	}
	// exec.Cmd calls Cancel only until it has reaped the process; this call also covers
	// the background children that live on after the exit.
	p.stopWatch = context.AfterFunc(p.ctx, func() {
		defer close(p.watchDone)
		_ = p.cancel()
	})
	return nil
}

// cancel is exec.Cmd.Cancel and the reaction to the cancellation of ctx; the first call
// sends SIGTERM to the process group and starts stopGroup, the next ones only return its
// result. The process group ID is the process ID, because the process starts with
// Setpgid.
func (p *process) cancel() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.signaled {
		return p.cancelErr
	}
	p.signaled = true
	pgid := p.osCmd.Process.Pid
	// A process that has exited, reaped or not, has finished by itself and keeps its
	// result.
	running := !p.waited && !exited(pgid)
	if err := p.sendSignal(-pgid, syscall.SIGTERM); err != nil {
		close(p.stopped)
		p.cancelErr = err
		if errors.Is(err, syscall.ESRCH) {
			p.cancelErr = os.ErrProcessDone
		}
		return p.cancelErr
	}
	go p.stopGroup(pgid)
	p.terminated = running
	if !running {
		// exec.Cmd then keeps the result of the process.
		p.cancelErr = os.ErrProcessDone
	}
	return p.cancelErr
}

// stopGroup waits until the process group is gone or the timer of killDelay fires,
// sends SIGKILL to what is left of the group and closes p.stopped.
func (p *process) stopGroup(pgid int) {
	defer close(p.stopped)
	kill := p.killTimer(p.killDelay)
	ticker := time.NewTicker(groupPoll)
	defer ticker.Stop()
	for !errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
		select {
		case <-kill:
			_ = p.sendSignal(-pgid, syscall.SIGKILL)
			return
		case <-ticker.C:
		}
	}
}

// setWaited records that exec.Cmd.Wait has returned: the process ID may belong to
// another process from now on.
func (p *process) setWaited() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.waited = true
}

// isTerminated tells that SIGTERM came before the process was reaped.
func (p *process) isTerminated() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.terminated
}

// unwatch stops the reaction to the cancellation of ctx and waits for the end of the
// group that has got SIGTERM. Repeated calls wait for the first one.
func (p *process) unwatch() {
	p.unwatchOnce.Do(func() {
		if !p.stopWatch() {
			<-p.watchDone
		}
		p.mu.Lock()
		signaled := p.signaled
		p.mu.Unlock()
		if signaled {
			<-p.stopped
		}
		close(p.unwatched)
	})
}

// exited tells that the process has exited: its ID is free or it is a zombie that
// exec.Cmd.Wait has not reaped yet. A process of another user under sudo still exists.
func exited(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	}
	// The state follows the name in parentheses, which may hold any characters.
	i := bytes.LastIndexByte(stat, ')')
	return i >= 0 && i+2 < len(stat) && stat[i+2] == 'Z'
}

// unwatchWhenEmpty calls unwatch as soon as the group of the reaped leader is empty or
// unwatch has returned: the number of an empty group may go to a group of other
// processes, which must not get the signals of the cancellation.
func (p *process) unwatchWhenEmpty() {
	pgid := p.osCmd.Process.Pid
	ticker := time.NewTicker(groupPoll)
	defer ticker.Stop()
	for !errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
		select {
		case <-p.unwatched:
			return
		case <-ticker.C:
		}
	}
	p.unwatch()
}

// result turns the outcome of exec.Cmd.Wait into the error of the transport. It is
// called after setWaited, when terminated does not change any more.
func (p *process) result(err error) error {
	if p.isTerminated() {
		return fmt.Errorf("%s: %w", p.text(), p.ctx.Err())
	}
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return &ExitError{
			Path:   p.cmd.Path,
			Args:   slices.Clone(p.cmd.Args),
			Code:   exitErr.ExitCode(),
			Stderr: p.tail.String(),
		}
	}
	// The process exited with success, but its background children kept stdout or
	// stderr open until WaitDelay closed the pipes: the result of the process stands.
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return fmt.Errorf("%s: %w", p.text(), err)
}
