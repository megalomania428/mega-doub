// cspell:ignore pipesession subshell

// Package pipesession keeps a session with a program that reads its queries from stdin
// in the pipe of a transport, such as psql or mysql. Every query is followed by the
// request of a marker, a random line that the program prints after the answer, so the
// answer is the lines of stdout up to the marker. The package knows no database: the
// caller gives the command, the text of the requests and the cleanup of what the
// session holds besides the program.
package pipesession

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/lines"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// MaxAnswer bounds the lines of one answer before its marker, in bytes with their line
// feeds, as the limits of the configuration and of Vault.
const MaxAnswer = 1 << 20

// The defaults of Config.Timeout and Config.Grace.
const (
	defaultTimeout = 10 * time.Second
	defaultGrace   = 2 * time.Second
)

// MarkerPrefix starts the marker, which ends with crypto/rand.Text(). A dash is outside
// the alphabet of base64, of base32 and of the digits, so no line of such data equals the
// marker.
var MarkerPrefix = project.Name + "-end-"

// The errors of a session; Config replaces them with errors of its own.
var (
	ErrHung     = errors.New("the program did not end in time")
	ErrTooLarge = fmt.Errorf("the answer of the program is larger than %d bytes", MaxAnswer)
	ErrEnded    = errors.New("the program ended before the end of the answer")
)

// Config is the configuration of a session.
type Config struct {
	// Program names the program in the errors.
	Program string
	// Request returns the text that sends sql, which may be empty, to the program and
	// makes it print the marker on a line of its own after the answer.
	Request func(sql, marker string) string
	// MarkerLines is the number of the lines equal to the marker that end an answer, one
	// when it is zero; a line between them is an error.
	MarkerLines int
	// Stderr gets stderr of the program and is flushed when a wait for the program
	// ends; nil leaves Stderr of the command.
	Stderr *lines.Writer
	// Cancel cancels the context of the program and of what the session holds.
	Cancel context.CancelFunc
	// Cleanup closes what the session holds besides the program, such as a place; nil
	// closes nothing.
	Cleanup func() error
	// Timeout bounds the whole work of Close and of the wait for the program after a
	// broken exchange, from the start of the call, and Grace is the reserve inside it:
	// the session is aborted Grace before Timeout. Zero takes 10s and 2s.
	Timeout, Grace time.Duration
	// Hung, TooLarge and Ended replace ErrHung, ErrTooLarge and ErrEnded when set.
	Hung, TooLarge, Ended error
	// CloseInput makes Abort close stdin of the program too, once a write in progress
	// ends: a program that the signal of the transport misses, such as one in a subshell
	// of a wrapper under sudo, ends at the end of its stdin.
	CloseInput bool
	// Control starts the program as a service command, see transport.Cmd.Control, so an
	// open session takes no data session of an ssh target; false leaves Control of the
	// command.
	Control bool
}

// Session is a session in a process of a program. A failed query that ends the program
// gives the end of stdout and the result of the program with the tail of its stderr.
// Its methods except Abort run one at a time.
type Session struct {
	cfg    Config
	marker string
	// stream, wait and lines are set once the program is started.
	stream io.ReadWriteCloser
	// writeMu keeps a write to stream and its closing apart: stdin of an ssh session
	// must not be closed during a write.
	writeMu sync.Mutex
	wait    func() error
	lines   *bufio.Scanner
	closed  bool
	// finishOnce starts the goroutine of finish; done closes when it ends and result is
	// set before that.
	finishOnce sync.Once
	done       chan struct{}
	result     error
	// hung is set when bounded gave up on the work of Close or of broken.
	hung atomic.Bool
	// shutdownDone closes when the work of shutdown, which may outlive Close, ends.
	shutdownDone chan struct{}
}

// New returns the session of cfg with a new marker; Launch starts its program.
func New(cfg Config) *Session {
	if cfg.MarkerLines == 0 {
		cfg.MarkerLines = 1
	}
	if cfg.Timeout == 0 {
		cfg.Timeout, cfg.Grace = defaultTimeout, defaultGrace
	}
	if cfg.Hung == nil {
		cfg.Hung = ErrHung
	}
	if cfg.TooLarge == nil {
		cfg.TooLarge = ErrTooLarge
	}
	if cfg.Ended == nil {
		cfg.Ended = ErrEnded
	}
	return &Session{cfg: cfg, marker: MarkerPrefix + rand.Text()}
}

// WithContextError returns err with the error of ctx when ctx has ended and err does not
// hold it, so that errors.Is finds the cause of a wait that the end of ctx cut.
func WithContextError(ctx context.Context, err error) error {
	if cause := ctx.Err(); cause != nil && !errors.Is(err, cause) {
		return fmt.Errorf("%w: %w", cause, err)
	}
	return err
}

// Launch starts cmd in the pipe of tr on life, the context that Cancel cancels, writes
// password, the first line of stdin of a wrapper sh when it is not empty, and waits for
// the first marker, which proves the connection. The end of ctx aborts the wait.
func (s *Session) Launch(ctx, life context.Context, tr transport.Transport,
	cmd transport.Cmd, password string) error {
	if s.cfg.Stderr != nil {
		cmd.Stderr = s.cfg.Stderr
	}
	if s.cfg.Control {
		cmd.Control = true
	}
	stream, wait, err := tr.Pipe(life, cmd)
	if err != nil {
		return fmt.Errorf("start %s: %w", s.cfg.Program, err)
	}
	s.stream, s.wait = stream, wait
	s.lines = bufio.NewScanner(stream)
	s.lines.Buffer(make([]byte, 0, 64<<10), MaxAnswer)
	if password != "" {
		if err := s.write(password); err != nil {
			return s.broken(fmt.Errorf("write password to sh: %w", err))
		}
	}
	if _, err := s.Query(ctx, ""); err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	return nil
}

// Discard aborts a session whose opening failed with err and closes it within Timeout.
// It returns err joined with the error Hung when the closing did not end in time, and
// the program and the cleanup then end in the background, and with the error of
// Cleanup; the result of the program after the abort does not join it.
func (s *Session) Discard(err error) error {
	s.Abort()
	s.closed = true
	endErr, cleanupErr := s.shutdown()
	if !errors.Is(endErr, s.cfg.Hung) {
		endErr = nil
	}
	return errors.Join(err, endErr, cleanupErr)
}

// Query sends sql, which may be empty, and returns the lines of its answer. The end of
// ctx aborts the session, and Query then returns the error of ctx.
func (s *Session) Query(ctx context.Context, sql string) ([]string, error) {
	stop := context.AfterFunc(ctx, s.Abort)
	lines, err := s.exchange(sql)
	if !stop() {
		return nil, fmt.Errorf("%s session: %w", s.cfg.Program, ctx.Err())
	}
	return lines, err
}

// exchange writes the request of sql to the program and reads the lines up to the
// markers, at most MaxAnswer bytes of them; a line that holds the marker with other text
// is not the end. A failed write means that the program has ended or is ending, so its
// result is awaited as at the end of stdout.
func (s *Session) exchange(sql string) ([]string, error) {
	if err := s.write(s.cfg.Request(sql, s.marker)); err != nil {
		return nil, s.broken(fmt.Errorf("write to %s: %w", s.cfg.Program, err))
	}
	var lines []string
	size, markers := 0, 0
	for s.lines.Scan() {
		line := s.lines.Text()
		if line == s.marker {
			if markers++; markers == s.cfg.MarkerLines {
				return lines, nil
			}
			continue
		}
		if markers > 0 {
			s.Abort()
			return nil, s.broken(fmt.Errorf("unexpected line of %s after the marker",
				s.cfg.Program))
		}
		size += len(line) + 1
		if size > MaxAnswer {
			s.Abort()
			return nil, s.broken(s.cfg.TooLarge)
		}
		lines = append(lines, line)
	}
	err := s.lines.Err()
	switch {
	case errors.Is(err, bufio.ErrTooLong):
		s.Abort()
		return nil, s.broken(s.cfg.TooLarge)
	case err != nil:
		s.Abort()
		return nil, s.broken(fmt.Errorf("read from %s: %w", s.cfg.Program, err))
	}
	return nil, s.broken(s.cfg.Ended)
}

// broken awaits the end of the program with await, within Timeout of bounded, and
// returns err with its result, which holds the tail of stderr. A program that does not
// end within Timeout less Grace is aborted, and one that has not ended within Timeout
// gives the error Hung in the result.
func (s *Session) broken(err error) error {
	if result := s.bounded(s.await); result != nil {
		return fmt.Errorf("%w: %w", err, result)
	}
	return err
}

// bounded runs work in a goroutine and returns its result, or the error Hung when work
// has not returned Timeout after the call. At Timeout less Grace it aborts the session,
// so the transport and what the session holds can end. The stderr that the program
// wrote until then goes to Stderr. A work that outlives the call ends in the background
// when what it waits for returns, and its result is dropped; later calls that wait for
// the result of the program then do not wait again.
func (s *Session) bounded(work func() error) error {
	timer := time.AfterFunc(s.cfg.Timeout-s.cfg.Grace, s.Abort)
	defer timer.Stop()
	if s.cfg.Stderr != nil {
		defer s.cfg.Stderr.Flush()
	}
	result := make(chan error, 1)
	go func() { result <- work() }()
	limit := time.NewTimer(s.cfg.Timeout)
	defer limit.Stop()
	select {
	case err := <-result:
		return err
	case <-limit.C:
		s.hung.Store(true)
		return s.cfg.Hung
	}
}

// finish reads stdout of the program to the end, at most MaxAnswer bytes before the
// abort, and waits for the transport, once in a goroutine that ends with the result of
// wait; later calls return the same channel.
func (s *Session) finish() <-chan struct{} {
	s.finishOnce.Do(func() {
		s.done = make(chan struct{})
		go func() {
			defer close(s.done)
			n, _ := io.Copy(io.Discard, io.LimitReader(s.stream, MaxAnswer))
			if n == MaxAnswer {
				s.Abort()
				_, _ = io.Copy(io.Discard, s.stream)
			}
			s.result = s.wait()
		}()
	})
	return s.done
}

// Finished returns the channel that closes when the goroutine that awaits the result of
// the program ends.
func (s *Session) Finished() <-chan struct{} {
	return s.finish()
}

// await returns the result of the program from finish. It has no limit of its own,
// bounded limits it; once bounded has given up, await returns the result only when it is
// there already and the error Hung otherwise, so a later call does not wait again. The
// goroutine of finish ends when the transport returns, and its result is dropped then.
func (s *Session) await() error {
	if s.hung.Load() {
		select {
		case <-s.finish():
			return s.result
		default:
			return s.cfg.Hung
		}
	}
	<-s.finish()
	return s.result
}

// write writes text to stdin of the program.
func (s *Session) write(text string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := io.WriteString(s.stream, text)
	return err
}

// closeInput closes stdin of the program after a write in progress.
func (s *Session) closeInput() {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.stream.Close()
}

// Abort cancels the context of the session, so the transport ends the program and what
// the session holds ends too; with CloseInput it also closes stdin of the program. It
// does not wait for a write in progress: stdin then closes in the background when the
// write ends.
func (s *Session) Abort() {
	s.cfg.Cancel()
	if !s.cfg.CloseInput || s.stream == nil {
		return
	}
	if !s.writeMu.TryLock() {
		go s.closeInput()
		return
	}
	defer s.writeMu.Unlock()
	_ = s.stream.Close()
}

// Close ends the program with end, which also ends a wrapper sh, and runs Cleanup, both
// inside shutdown. It returns within Timeout of its call, even when the closing of
// stdin, the transport or Cleanup does not return; the rest of the work then ends in the
// background. A repeated call returns nil.
func (s *Session) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return errors.Join(s.shutdown())
}

// shutdown runs end and then cleanup in bounded and returns their errors; when bounded
// gives up it returns the error Hung as the first one. The work goes on in the
// background, and shutdownDone closes when it ends.
func (s *Session) shutdown() (endErr, cleanupErr error) {
	s.shutdownDone = make(chan struct{})
	var cleanup error
	endErr = s.bounded(func() error {
		defer close(s.shutdownDone)
		err := s.end()
		cleanup = s.cleanup()
		return err
	})
	if errors.Is(endErr, s.cfg.Hung) && !s.shutdownEnded() {
		return endErr, nil
	}
	return endErr, cleanup
}

// ShutdownDone returns the channel that closes when the work of Close or of Discard
// ends, which may be after their return; it is nil before them.
func (s *Session) ShutdownDone() <-chan struct{} {
	return s.shutdownDone
}

// shutdownEnded tells whether the work of shutdown has ended.
func (s *Session) shutdownEnded() bool {
	select {
	case <-s.shutdownDone:
		return true
	default:
		return false
	}
}

// end closes stdin of the program and returns the result of the program after await.
// bounded aborts the session at its time, and finish aborts it after MaxAnswer bytes of
// stdout.
func (s *Session) end() error {
	if s.stream == nil {
		return nil
	}
	s.closeInput()
	return s.await()
}

// cleanup runs Cleanup and cancels the context of the session.
func (s *Session) cleanup() error {
	var err error
	if s.cfg.Cleanup != nil {
		err = s.cfg.Cleanup()
	}
	s.cfg.Cancel()
	return err
}
