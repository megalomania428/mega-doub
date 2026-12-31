// cspell:ignore esac pipesession

package pipesession

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/transport"
)

// requireSh skips the test without sh in PATH; in GitHub Actions the test fails instead.
func requireSh(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("sh is not in PATH: %v", err)
		}
		t.Skipf("sh is not in PATH: %v", err)
	}
}

// markRequest is the request of the fake program: the statement and the line MARK with
// the marker.
func markRequest(sql, marker string) string {
	text := "MARK " + marker + "\n"
	if sql != "" {
		text = sql + "\n" + text
	}
	return text
}

// fakeScript is the fake program: it ignores TERM, prints the lines of a statement
// that start with "out " without the prefix and ends at a statement "die". At the line
// MARK it prints the marker as many times as its first argument or the last statement
// "marks <n>" says, and then the text of the last statement "after <text>"; after a
// statement "hold" it prints nothing at MARK. It ends at the end of stdin.
const fakeScript = `trap '' TERM
n=$1
after=''
hold=''
while IFS= read -r line; do
	case "$line" in
	'out '*) printf '%s\n' "${line#out }" ;;
	'marks '*) n=${line#marks } ;;
	'after '*) after=${line#after } ;;
	die) exit 3 ;;
	hold) hold=1 ;;
	'MARK '*)
		if [ -z "$hold" ]; then
			i=0
			while [ "$i" -lt "$n" ]; do
				printf '%s\n' "${line#MARK }"
				i=$((i + 1))
			done
			if [ -n "$after" ]; then
				printf '%s\n' "$after"
			fi
		fi
		;;
	esac
done
`

// startFake starts the fake program in a session with markers lines and closeInput.
func startFake(t *testing.T, markers int, closeInput bool) *Session {
	t.Helper()
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := New(Config{Program: "fake", Request: markRequest, MarkerLines: markers,
		Cancel: cancel, CloseInput: closeInput})
	err := s.Launch(context.Background(), life, transport.NewLocal(),
		transport.Cmd{Path: "sh", Args: []string{"-c", fakeScript, "sh",
			strconv.Itoa(markers)}}, "")
	if err != nil {
		t.Fatalf("Session.Launch() error = %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// errNoPipe is the error of Pipe of pipeCommand.
var errNoPipe = errors.New("no pipe")

// pipeCommand is a transport that keeps the command of Pipe and does not start it.
type pipeCommand struct {
	transport.Transport
	cmd transport.Cmd
}

func (p *pipeCommand) Pipe(_ context.Context, cmd transport.Cmd) (io.ReadWriteCloser,
	func() error, error) {
	p.cmd = cmd
	return nil, nil, errNoPipe
}

func TestSession_Launch(t *testing.T) {
	tests := []struct {
		name    string
		control bool
		cmd     transport.Cmd
		want    bool
	}{
		{name: "data command"},
		{name: "service command", control: true, want: true},
		{name: "service command of the caller", cmd: transport.Cmd{Control: true},
			want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := &pipeCommand{}
			s := New(Config{Program: "fake", Request: markRequest, Control: tt.control})
			err := s.Launch(context.Background(), context.Background(), tr, tt.cmd, "")
			if !errors.Is(err, errNoPipe) {
				t.Fatalf("Session.Launch() error = %v, want %v", err, errNoPipe)
			}
			if tr.cmd.Control != tt.want {
				t.Errorf("Control of the command = %v, want %v", tr.cmd.Control, tt.want)
			}
		})
	}
}

func TestSession_Query(t *testing.T) {
	requireSh(t)
	tests := []struct {
		name    string
		markers int
		sql     string
		want    []string
		wantErr string // a part of the error, "" for none
	}{
		{name: "one marker", markers: 1, sql: "out a\nout b", want: []string{"a", "b"}},
		{name: "two markers", markers: 2, sql: "out a", want: []string{"a"}},
		{name: "empty answer", markers: 2, sql: "after"},
		{name: "line between the markers", markers: 2, sql: "marks 1\nafter x",
			wantErr: "unexpected line of fake after the marker"},
		{name: "end of the program", markers: 1, sql: "die",
			wantErr: ErrEnded.Error() + ": sh -c"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := startFake(t, tt.markers, false)
			got, err := s.Query(context.Background(), tt.sql)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("Session.Query() error = %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(),
				tt.wantErr)):
				t.Fatalf("Session.Query() error = %v, want %q in it", err, tt.wantErr)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("Session.Query() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSession_AbortCloseInput(t *testing.T) {
	requireSh(t)
	s := startFake(t, 1, true)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := s.Query(ctx, "hold")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Session.Query() error = %v, want %v", err, context.DeadlineExceeded)
	}
	// The program ignores TERM, so only the end of its stdin ends it before the kill of
	// the transport, which comes 10s after the abort.
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("Session.Query() returned after %v, want the end of stdin to end the "+
			"program at once", elapsed)
	}
}

// blockedStream is stdin and stdout of a program: stdout is empty, a write blocks until
// release closes, and Close tells whether a write was in progress.
type blockedStream struct {
	*strings.Reader
	writing, closedInWrite atomic.Bool
	entered, release       chan struct{}
	closed                 chan struct{}
}

func (b *blockedStream) Write(p []byte) (int, error) {
	b.writing.Store(true)
	close(b.entered)
	<-b.release
	b.writing.Store(false)
	return len(p), nil
}

func (b *blockedStream) Close() error {
	b.closedInWrite.Store(b.writing.Load())
	select {
	case <-b.closed:
	default:
		close(b.closed)
	}
	return nil
}

func TestSession_AbortDuringWrite(t *testing.T) {
	stream := &blockedStream{Reader: strings.NewReader(""), entered: make(chan struct{}),
		release: make(chan struct{}), closed: make(chan struct{})}
	s := New(Config{Program: "fake", Request: markRequest, Cancel: func() {},
		CloseInput: true})
	s.stream, s.wait = stream, func() error { return nil }
	s.lines = bufio.NewScanner(stream)
	queried := make(chan struct{})
	go func() {
		defer close(queried)
		_, _ = s.Query(context.Background(), "hold")
	}()
	<-stream.entered
	aborted := make(chan struct{})
	go func() {
		defer close(aborted)
		s.Abort()
	}()
	select {
	case <-aborted:
	case <-time.After(5 * time.Second):
		t.Fatal("Session.Abort() waits for the write")
	}
	select {
	case <-stream.closed:
		t.Error("Session.Abort() closed stdin during the write")
	case <-time.After(100 * time.Millisecond):
	}
	close(stream.release)
	select {
	case <-stream.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Session.Abort() did not close stdin after the write")
	}
	if stream.closedInWrite.Load() {
		t.Error("Session.Abort() closed stdin during the write")
	}
	<-queried
}
