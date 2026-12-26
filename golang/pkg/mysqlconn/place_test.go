// cspell:ignore mariadb mysqlconn mysqld nolint

package mysqlconn_test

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
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// maxSocketPath is the longest path of a unix socket on every supported system.
const maxSocketPath = 103

// socketPathTail is the longest part that the tunnel adds to the directory of
// shortTempDir.
const socketPathTail = len("/mega-doub-tunnel-1234567890/tunnel.sock")

// shortTempDir creates a new directory in the temporary directory of the process,
// removed after the test, and points TMPDIR to it: the tunnel puts its socket there.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "myc")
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

// writeProgram writes the executable sh program name with body to dir.
func writeProgram(t *testing.T, dir, name, body string) {
	t.Helper()
	//nolint:gosec // the fake program must be executable
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body),
		0o700); err != nil {
		t.Fatalf("write the fake program: %v", err)
	}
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

// outputLines returns the lines of the records mysql output of the program, of the
// stream and of the level.
func outputLines(t *testing.T, rec *logRecorder, program, stream, level string) []string {
	t.Helper()
	var lines []string
	for _, r := range rec.records(t, "mysql output") {
		if r["program"] == program && r["stream"] == stream && r["level"] == level {
			lines = append(lines, fmt.Sprint(r["line"]))
		}
	}
	return lines
}

// dialTransport is the transport of the target in the tests: it runs programs locally,
// records every Dial and connects it to the unix socket server, or fails it with err.
type dialTransport struct {
	transport.Transport
	server string
	err    error
	mu     sync.Mutex
	dials  [][2]string
}

// Dial records network and address and connects to the server of the test.
func (d *dialTransport) Dial(ctx context.Context, network,
	address string) (net.Conn, error) {
	d.mu.Lock()
	d.dials = append(d.dials, [2]string{network, address})
	d.mu.Unlock()
	if d.err != nil {
		return nil, d.err
	}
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

func TestConfig_Open(t *testing.T) {
	server := greetServer(t, shortTempDir(t), "hello")
	tests := []struct {
		name        string
		c           mysqlconn.Config
		family      mysqlconn.Family
		noTransport bool
		noLocal     bool
		wantErr     string
		wantLocal   bool        // the programs run on the local transport
		wantNetwork string      // network of the listener of the tunnel
		wantDials   [][2]string // dials of the target through the tunnel
	}{
		{
			name:    "no family",
			wantErr: "family is required",
		},
		{
			name:    "unknown family",
			family:  "percona",
			wantErr: `unknown family "percona"`,
		},
		{
			name:   "driver client",
			c:      mysqlconn.Config{Client: ptr(mysqlconn.ClientDriver)},
			family: mysqlconn.FamilyMySQL,
		},
		{
			name: "driver client with run_on local",
			c: mysqlconn.Config{Client: ptr(mysqlconn.ClientDriver),
				RunOn: ptr(mysqlconn.RunOnLocal)},
			family:      mysqlconn.FamilyMariaDB,
			wantLocal:   true,
			wantNetwork: "unix",
			wantDials:   [][2]string{{"unix", mysqlconn.DefaultHost}},
		},
		{
			name:        "no transport",
			family:      mysqlconn.FamilyMySQL,
			noTransport: true,
			wantErr:     "transport is required",
		},
		{
			name:    "run_on local without the local transport",
			c:       mysqlconn.Config{RunOn: ptr(mysqlconn.RunOnLocal)},
			family:  mysqlconn.FamilyMariaDB,
			noLocal: true,
			wantErr: "local transport is required for run_on: local",
		},
		{
			name:   "run_on target",
			family: mysqlconn.FamilyMariaDB,
		},
		{
			name:        "run_on local to the socket",
			c:           mysqlconn.Config{RunOn: ptr(mysqlconn.RunOnLocal)},
			family:      mysqlconn.FamilyMySQL,
			wantLocal:   true,
			wantNetwork: "unix",
			wantDials:   [][2]string{{"unix", mysqlconn.DefaultHost}},
		},
		{
			name: "run_on local over tcp",
			c: mysqlconn.Config{Host: ptr("db.internal"), Port: ptr(3307),
				RunOn: ptr(mysqlconn.RunOnLocal)},
			family:      mysqlconn.FamilyMySQL,
			wantLocal:   true,
			wantNetwork: "tcp",
			wantDials:   [][2]string{{"tcp", "db.internal:3307"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := &dialTransport{Transport: transport.NewLocal(), server: server}
			local := transport.NewLocal()
			opts := []mysqlconn.Option{mysqlconn.WithFamily(tt.family)}
			if !tt.noTransport {
				opts = append(opts, mysqlconn.WithTransport(target))
			}
			if !tt.noLocal {
				opts = append(opts, mysqlconn.WithLocalTransport(local))
			}
			p, err := tt.c.Open(context.Background(), opts...)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("Config.Open() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Config.Open() error = %v", err)
			}
			var want transport.Transport = target
			if tt.wantLocal {
				want = local
			}
			if p.Transport() != want {
				t.Errorf("Place.Transport() = %v, want %v", p.Transport(), want)
			}
			if p.Family() != tt.family {
				t.Errorf("Place.Family() = %q, want %q", p.Family(), tt.family)
			}
			if c := p.Client(); c == nil || p.Client() != c {
				t.Error("Place.Client() is nil or not the same client")
			}
			if got := p.Tunnel() != nil; got != tt.wantLocal {
				t.Fatalf("Place.Tunnel() != nil = %v, want %v", got, tt.wantLocal)
			}
			if tt.wantLocal {
				if got := p.Tunnel().Network(); got != tt.wantNetwork {
					t.Errorf("Tunnel.Network() = %q, want %q", got, tt.wantNetwork)
				}
				conn, err := net.Dial(p.Tunnel().Network(), p.Tunnel().Addr())
				if err != nil {
					t.Fatal(err)
				}
				greeting, err := io.ReadAll(conn)
				_ = conn.Close()
				if err != nil || string(greeting) != "hello" {
					t.Errorf("greeting through the tunnel = %q, %v, want hello",
						greeting, err)
				}
			}
			if got := target.recorded(); !slices.Equal(got, tt.wantDials) {
				t.Errorf("dials = %q, want %q", got, tt.wantDials)
			}
			first := p.Close()
			if second := p.Close(); !errors.Is(second, first) {
				t.Errorf("second Place.Close() = %v, want %v", second, first)
			}
			if tt.wantLocal {
				if _, err := os.Stat(p.Tunnel().Dir()); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("directory of the tunnel after Close: %v", err)
				}
			}
		})
	}
}

func TestPlace_Command(t *testing.T) {
	server := greetServer(t, shortTempDir(t), "hello")
	tests := []struct {
		name      string
		c         mysqlconn.Config
		opts      []mysqlconn.Option
		wantPath  string
		wantArgs  func(p *mysqlconn.Place) []string
		wantStdin string
	}{
		{
			name:     "run_on target",
			c:        mysqlconn.Config{Host: ptr("/run/my.sock"), Port: ptr(3307)},
			opts:     []mysqlconn.Option{mysqlconn.WithArgs("--version")},
			wantPath: "mysql",
			wantArgs: func(*mysqlconn.Place) []string {
				return []string{"--socket=/run/my.sock", "--host=localhost",
					"--port=3307", "--protocol=SOCKET", "--version"}
			},
		},
		{
			name: "run_on local wins over WithAddress",
			c: mysqlconn.Config{BinDir: ptr("/opt/bin"), Host: ptr("db.internal"),
				Port: ptr(3307), RunOn: ptr(mysqlconn.RunOnLocal)},
			opts: []mysqlconn.Option{mysqlconn.WithAddress("db.other", 1),
				mysqlconn.WithArgs("--version")},
			wantPath: "/opt/bin/mysql",
			wantArgs: func(p *mysqlconn.Place) []string {
				_, port, _ := net.SplitHostPort(p.Tunnel().Addr())
				return []string{"--protocol=TCP", "--host=127.0.0.1", "--port=" + port,
					"--version"}
			},
		},
		{
			name: "run_on local to the socket",
			c: mysqlconn.Config{Host: ptr("/run/my.sock"), Port: ptr(3307),
				RunOn: ptr(mysqlconn.RunOnLocal)},
			opts:     []mysqlconn.Option{mysqlconn.WithArgs("--version")},
			wantPath: "mysql",
			wantArgs: func(p *mysqlconn.Place) []string {
				return []string{"--socket=" + p.Tunnel().Addr(), "--host=localhost",
					"--port=3307", "--protocol=SOCKET", "--version"}
			},
		},
		{
			name: "password with the resolver of the place",
			c: mysqlconn.Config{Host: ptr("db.internal"), User: ptr("backup"),
				Password: "test:plain"},
			wantPath: "sh",
			wantArgs: func(*mysqlconn.Place) []string {
				return []string{"--defaults-file=/dev/fd/3", "--protocol=TCP",
					"--host=db.internal", "--port=3306", "--user=backup"}
			},
			wantStdin: `"` + testPassword + "\"\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := &dialTransport{Transport: transport.NewLocal(), server: server}
			p, err := tt.c.Open(context.Background(), mysqlconn.WithTransport(target),
				mysqlconn.WithLocalTransport(transport.NewLocal()),
				mysqlconn.WithSecrets(mapResolver{"test:plain": testPassword}),
				mysqlconn.WithFamily(mysqlconn.FamilyMySQL))
			if err != nil {
				t.Fatalf("Config.Open() error = %v", err)
			}
			t.Cleanup(func() { _ = p.Close() })
			cmd, err := p.Command(context.Background(), "mysql", tt.opts...)
			if err != nil {
				t.Fatalf("Place.Command() error = %v", err)
			}
			if cmd.Path != tt.wantPath {
				t.Errorf("Path = %q, want %q", cmd.Path, tt.wantPath)
			}
			args := cmd.Args
			if tt.wantPath == "sh" {
				// The wrapper takes -c, its script, sh, defaults_file and the program.
				if len(args) < 5 || args[4] != "mysql" {
					t.Fatalf("Args = %q, want the wrapper of mysql", args)
				}
				args = args[5:]
			}
			if want := tt.wantArgs(p); !slices.Equal(args, want) {
				t.Errorf("Args = %q, want %q", args, want)
			}
			if got := readStdin(t, cmd); got != tt.wantStdin {
				t.Errorf("Stdin = %q, want %q", got, tt.wantStdin)
			}
			checkNoPassword(t, cmd)
			if strings.Contains(strings.Join(cmd.Args, " "), "db.other") {
				t.Errorf("Args = %q hold the address of WithAddress", cmd.Args)
			}
		})
	}
}

func TestPlace_Close_zero(t *testing.T) {
	var p mysqlconn.Place
	if err := p.Close(); err != nil {
		t.Errorf("Place.Close() of the zero place = %v, want nil", err)
	}
}
