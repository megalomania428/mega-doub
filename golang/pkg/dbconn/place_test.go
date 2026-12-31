// cspell:ignore dbconn

package dbconn_test

import (
	"bufio"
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
	"sync"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/dbconn"
	"github.com/megalomania428/mega-doub/pkg/transport"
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

// maxSocketPath is the longest path of a unix socket on every supported system.
const maxSocketPath = 103

// socketPathTail is the longest part that the tunnel adds to the directory of
// shortTempDir.
const socketPathTail = len("/mega-doub-tunnel-1234567890/tunnel.sock")

// shortTempDir creates a new directory in the temporary directory of the process,
// removed after the test, and points TMPDIR to it: the tunnel puts its socket there.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dbc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if len(dir)+socketPathTail > maxSocketPath {
		t.Fatalf("temporary directory %q is too long for socket paths of %d bytes, "+
			"set a shorter TMPDIR", dir, maxSocketPath)
	}
	t.Setenv("TMPDIR", dir)
	return dir
}

// logRecorder keeps the JSON records of its logger.
type logRecorder struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write stores the output of the handler.
func (r *logRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}

// logger returns a logger of every level that writes into the recorder.
func (r *logRecorder) logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(r, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// records returns the records with the message msg.
func (r *logRecorder) records(t *testing.T, msg string) []map[string]any {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []map[string]any
	scanner := bufio.NewScanner(bytes.NewReader(r.buf.Bytes()))
	for scanner.Scan() {
		var rec map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
			t.Fatalf("decode record %q: %v", scanner.Text(), err)
		}
		if rec["msg"] == msg {
			out = append(out, rec)
		}
	}
	return out
}

// dialTransport is the transport of the target in the tests: it runs programs locally,
// records every Dial and connects it to the unix socket server.
type dialTransport struct {
	transport.Transport
	server string
	mu     sync.Mutex
	dials  [][2]string
}

// Dial records network and address and connects to the server of the test.
func (d *dialTransport) Dial(ctx context.Context, network,
	address string) (net.Conn, error) {
	d.mu.Lock()
	d.dials = append(d.dials, [2]string{network, address})
	d.mu.Unlock()
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", d.server)
}

// recorded returns the dialed pairs of network and address.
func (d *dialTransport) recorded() [][2]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([][2]string(nil), d.dials...)
}

// greetServer listens on a unix socket in dir and writes greeting to every connection,
// then closes it. It returns the path of the socket.
func greetServer(t *testing.T, dir, greeting string) string {
	t.Helper()
	sock := filepath.Join(dir, "server.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Write([]byte(greeting))
			_ = conn.Close()
		}
	}()
	return sock
}

func TestOpen(t *testing.T) {
	dir := shortTempDir(t)
	target := &dialTransport{Transport: transport.NewLocal(),
		server: greetServer(t, dir, "hello")}
	local := transport.NewLocal()
	tests := []struct {
		name       string
		opts       []dbconn.Option
		wantErr    string
		wantRun    transport.Transport
		wantTunnel bool
	}{
		{
			name:    "no transport",
			opts:    []dbconn.Option{dbconn.WithLocalTransport(local)},
			wantErr: "transport is required",
		},
		{
			name: "tunnel without the local transport",
			opts: []dbconn.Option{dbconn.WithTransport(target),
				dbconn.WithTunnel("unix", "/run/db.sock")},
			wantErr: "local transport is required for run_on: local",
		},
		{
			name: "target with nil options",
			opts: []dbconn.Option{nil, dbconn.WithTransport(target),
				dbconn.WithLocalTransport(local), nil},
			wantRun: target,
		},
		{
			name: "tunnel",
			opts: []dbconn.Option{dbconn.WithTransport(target),
				dbconn.WithLocalTransport(local),
				dbconn.WithTunnel("tcp", "db.internal:3307",
					transport.WithSocketName("db.sock"))},
			wantRun:    local,
			wantTunnel: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := dbconn.Open(context.Background(), tt.opts...)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("Open() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Open() error = %v", err)
			}
			if p.Transport() != tt.wantRun {
				t.Errorf("Place.Transport() = %v, want %v", p.Transport(), tt.wantRun)
			}
			if p.Logger() == nil {
				t.Error("Place.Logger() = nil")
			}
			if got := p.Tunnel() != nil; got != tt.wantTunnel {
				t.Fatalf("Place.Tunnel() != nil = %v, want %v", got, tt.wantTunnel)
			}
			if tt.wantTunnel {
				if got := filepath.Base(p.Tunnel().Addr()); got != "db.sock" {
					t.Errorf("socket of the tunnel = %q, want db.sock", got)
				}
				conn, err := net.Dial("unix", p.Tunnel().Addr())
				if err != nil {
					t.Fatal(err)
				}
				greeting, err := io.ReadAll(conn)
				_ = conn.Close()
				if err != nil || string(greeting) != "hello" {
					t.Errorf("greeting through the tunnel = %q, %v, want hello",
						greeting, err)
				}
				want := [][2]string{{"tcp", "db.internal:3307"}}
				if got := target.recorded(); !slices.Equal(got, want) {
					t.Errorf("dials = %q, want %q", got, want)
				}
			}
			first := p.Close()
			if second := p.Close(); !errors.Is(second, first) {
				t.Errorf("second Place.Close() = %v, want %v", second, first)
			}
			if tt.wantTunnel {
				if _, err := os.Stat(p.Tunnel().Dir()); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("directory of the tunnel after Close: %v", err)
				}
			}
		})
	}
}

func TestPlace_Lines(t *testing.T) {
	requirePrograms(t, "sh")
	tests := []struct {
		name       string
		script     string
		want       []string
		wantExit   int // code of the unwrapped *transport.ExitError, 0 for none
		wantStdout []string
		wantStderr []string
	}{
		{
			name:       "lines of both streams",
			script:     `printf 'one\ntwo'; printf 'warn\n' >&2`,
			want:       []string{"one", "two"},
			wantStdout: []string{"one", "two"},
			wantStderr: []string{"warn"},
		},
		{
			name:       "failed run",
			script:     `printf 'part\n'; printf 'boom\n' >&2; exit 3`,
			want:       []string{"part"},
			wantExit:   3,
			wantStdout: []string{"part"},
			wantStderr: []string{"boom"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &logRecorder{}
			p, err := dbconn.Open(context.Background(),
				dbconn.WithTransport(transport.NewLocal()),
				dbconn.WithLogger(rec.logger()))
			if err != nil {
				t.Fatal(err)
			}
			got, err := p.Lines(context.Background(),
				transport.Cmd{Path: "sh", Args: []string{"-c", tt.script}},
				dbconn.Record{Msg: "test output", Program: "tool"})
			if !slices.Equal(got, tt.want) {
				t.Errorf("Place.Lines() = %q, want %q", got, tt.want)
			}
			exitErr, ok := err.(*transport.ExitError)
			switch {
			case tt.wantExit == 0 && err != nil:
				t.Errorf("Place.Lines() error = %v", err)
			case tt.wantExit != 0 && (!ok || exitErr.Code != tt.wantExit):
				t.Errorf("Place.Lines() error = %#v, want *transport.ExitError %d",
					err, tt.wantExit)
			}
			var stdout, stderr []string
			for _, r := range rec.records(t, "test output") {
				if r["program"] != "tool" {
					t.Errorf("record %v, want program tool", r)
				}
				switch {
				case r["stream"] == "stdout" && r["level"] == "DEBUG":
					stdout = append(stdout, fmt.Sprint(r["line"]))
				case r["stream"] == "stderr" && r["level"] == "INFO":
					stderr = append(stderr, fmt.Sprint(r["line"]))
				default:
					t.Errorf("unexpected record %v", r)
				}
			}
			if !slices.Equal(stdout, tt.wantStdout) ||
				!slices.Equal(stderr, tt.wantStderr) {
				t.Errorf("records stdout %q, stderr %q, want %q, %q", stdout, stderr,
					tt.wantStdout, tt.wantStderr)
			}
		})
	}
}

func TestPlace_Close_nil(t *testing.T) {
	var p *dbconn.Place
	if err := p.Close(); err != nil {
		t.Errorf("Place.Close() of nil = %v, want nil", err)
	}
}
