package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/retry"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// testScope is the scope of the guards of the tests.
var testScope = Scope{Instance: "test-instance", RunID: "test-run", Target: "test-target"}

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

// script writes an executable sh script with body to a new temporary directory and
// returns its path.
func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hook")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// outFile returns the path of a file for the output of the scripts in a new temporary
// directory; the file does not exist yet.
func outFile(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "out")
}

// readLines returns the lines of the file at path, none for a missing file.
func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// fastRetry returns the schedule of the tests of the retries: sleeps of 5 ms within the
// budget of 200 ms. Every field is set: go-lib-ci replaces a backoff value of 0 or below
// with a default of seconds.
func fastRetry() retry.Options {
	return retry.Options{MaxRetriesTime: 200 * time.Millisecond,
		BackoffInitial: 5 * time.Millisecond, BackoffStep: 5 * time.Millisecond,
		BackoffStepAttempts: 3, BackoffCap: 5 * time.Millisecond}
}

// recordLog keeps the records of a JSON logger of the debug level.
type recordLog struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	logger *slog.Logger
}

// newRecordLog returns an empty log with its logger.
func newRecordLog() *recordLog {
	l := &recordLog{}
	l.logger = slog.New(slog.NewJSONHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return l
}

// Write implements io.Writer.
func (l *recordLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// text returns the records as they were written.
func (l *recordLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// records returns the records with the message msg in their order.
func (l *recordLog) records(t *testing.T, msg string) []map[string]any {
	t.Helper()
	text := l.text()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("record %q: %v", line, err)
		}
		if record["msg"] == msg {
			records = append(records, record)
		}
	}
	return records
}

// baseOptions returns the options that every guard of the tests takes: the scope, the
// logger of log and no retries.
func baseOptions(log *recordLog) []Option {
	r := fastRetry()
	r.MaxRetriesTime = -1
	return []Option{WithScope(testScope), WithLogger(log.logger), WithRetry(r)}
}

// sshStub is a transport of the ssh kind that runs a command locally with only PATH and
// Cmd.Env in its environment, as a remote target that knows nothing of mega-doub.
type sshStub struct{}

// Kind implements transport.Transport.
func (sshStub) Kind() string {
	return transport.KindSSH
}

// Run implements transport.Transport.
func (sshStub) Run(ctx context.Context, c transport.Cmd) error {
	cmd := exec.CommandContext(ctx, c.Path, c.Args...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, c.Env...)
	cmd.Stdout, cmd.Stderr = c.Stdout, c.Stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w", c.Path, ctx.Err())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return &transport.ExitError{Path: c.Path, Args: c.Args, Code: exit.ExitCode()}
	}
	return err
}

// errStub rejects the calls that the tests do not make.
var errStub = errors.New("not supported by the stub")

// Pipe implements transport.Transport.
func (sshStub) Pipe(context.Context, transport.Cmd) (io.ReadWriteCloser, func() error,
	error) {
	return nil, nil, errStub
}

// Dial implements transport.Transport.
func (sshStub) Dial(context.Context, string, string) (net.Conn, error) {
	return nil, errStub
}

// ReadFile implements transport.Transport.
func (sshStub) ReadFile(context.Context, string, ...transport.ReadOption) ([]byte,
	error) {
	return nil, errStub
}

// Close implements transport.Transport.
func (sshStub) Close() error {
	return nil
}

// numbered returns a text of count numbers with commas, so that no two fragments of it
// of 4 bytes or more are equal.
func numbered(count int) string {
	var b strings.Builder
	for i := range count {
		fmt.Fprintf(&b, "%03d,", i)
	}
	return b.String()
}

// hasFragment reports whether text holds a part of value longer than its half.
func hasFragment(text, value string) bool {
	size := len(value)/2 + 1
	for i := 0; i+size <= len(value); i++ {
		if strings.Contains(text, value[i:i+size]) {
			return true
		}
	}
	return false
}

// captureStub is a transport that keeps the commands it gets and runs nothing. The
// output and the error of the call number n, from 0, are those of output[n] and errs[n].
type captureStub struct {
	sshStub
	kind   string
	output map[int]string
	errs   map[int]error

	mu   sync.Mutex
	cmds []transport.Cmd
}

// Kind implements transport.Transport.
func (s *captureStub) Kind() string {
	return s.kind
}

// Run implements transport.Transport.
func (s *captureStub) Run(_ context.Context, c transport.Cmd) error {
	s.mu.Lock()
	n := len(s.cmds)
	s.cmds = append(s.cmds, c)
	s.mu.Unlock()
	if _, err := io.WriteString(c.Stdout, s.output[n]); err != nil {
		return err
	}
	return s.errs[n]
}

// commands returns the commands of the calls so far.
func (s *captureStub) commands() []transport.Cmd {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.cmds)
}

// envValue returns the value of the variable name in env and whether it is there.
func envValue(env []string, name string) (string, bool) {
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			return value, true
		}
	}
	return "", false
}

// gateHandler holds the record with the message msg until open is closed; after wait it
// lets the record go and sets timedOut, so a test does not hang.
type gateHandler struct {
	slog.Handler
	msg      string
	open     <-chan struct{}
	wait     time.Duration
	timedOut *atomic.Bool
}

// Handle implements slog.Handler.
func (h gateHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.msg {
		select {
		case <-h.open:
		case <-time.After(h.wait):
			h.timedOut.Store(true)
		}
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs implements slog.Handler.
func (h gateHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

// WithGroup implements slog.Handler.
func (h gateHandler) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}
