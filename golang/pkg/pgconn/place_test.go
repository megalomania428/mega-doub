// cspell:ignore pgconn PGHOST PGHOSTADDR PGPASSWORD PGPORT pgx psql

package pgconn_test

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
	"strings"
	"sync"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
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

// writeProgram writes the executable sh program name with body to dir and returns its
// path.
func writeProgram(t *testing.T, dir, name, body string) string {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return file
}

// errDial is the error of Dial of a dialTransport without a server.
var errDial = errors.New("dial refused by the test")

// maxSocketPath is the longest path of a unix socket on every supported system.
const maxSocketPath = 103

// socketPathTail is the longest part that the tests and the tunnel add to the
// directory of shortTempDir: the directory of the tunnel and the socket of the server.
const socketPathTail = len("/mega-doub-tunnel-1234567890/.s.PGSQL.65535")

// shortTempDir creates a new directory in the temporary directory of the process,
// removed after the test, and points TMPDIR to it: the tunnel puts its socket there.
// The test fails when the directory is too long for socket paths.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pgc")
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

// records returns the records with the message msg, numbers as float64.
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

// text returns everything that the logger wrote.
func (r *logRecorder) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.String()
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

// countLines returns the number of lines of the file, 0 when it does not exist.
func countLines(t *testing.T, file string) int {
	t.Helper()
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

// dialTransport is the transport of the target in the tests: it runs programs locally,
// records every Dial and connects it to server, or fails with err when server is empty.
type dialTransport struct {
	transport.Transport
	server string
	err    error
	mu     sync.Mutex
	dials  [][2]string
}

// newDialTransport returns a dialTransport that connects to the unix socket server.
func newDialTransport(server string, err error) *dialTransport {
	return &dialTransport{Transport: transport.NewLocal(), server: server, err: err}
}

// Dial records network and address and connects to the server of the test.
func (d *dialTransport) Dial(ctx context.Context, network,
	address string) (net.Conn, error) {
	d.mu.Lock()
	d.dials = append(d.dials, [2]string{network, address})
	d.mu.Unlock()
	if d.server == "" {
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
// then closes it. It returns the path of the socket; the listener closes after the test.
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
	requirePrograms(t, "sh")
	tests := []struct {
		name      string
		c         pgconn.Config
		target    bool
		local     bool
		wantErr   string
		wantLocal bool
	}{
		{name: "no transport", wantErr: "transport is required"},
		{
			name: "local run without local transport", target: true,
			c:       pgconn.Config{RunOn: ptr("local"), Host: ptr("/run/pg")},
			wantErr: "local transport is required for run_on: local",
		},
		{name: "run on target", target: true},
		{
			name: "run on target ignores local transport", target: true, local: true,
			c: pgconn.Config{RunOn: ptr("target")},
		},
		{
			name: "run on local", target: true, local: true, wantLocal: true,
			c: pgconn.Config{RunOn: ptr("local"), Host: ptr("/run/pg"), Port: ptr(5433)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := shortTempDir(t)
			target := newDialTransport("", errDial)
			local := transport.NewLocal()
			var opts []pgconn.Option
			if tt.target {
				opts = append(opts, pgconn.WithTransport(target))
			}
			if tt.local {
				opts = append(opts, pgconn.WithLocalTransport(local))
			}
			p, err := tt.c.Open(context.Background(), opts...)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Config.Open() error = %v, want %q", err, tt.wantErr)
				}
				if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
					t.Errorf("Config.Open() left %d entries in TMPDIR", len(entries))
				}
				return
			}
			if err != nil {
				t.Fatalf("Config.Open() error = %v", err)
			}
			if tt.wantLocal && p.Transport() != transport.Transport(local) {
				t.Errorf("Transport() = %v, want the local transport", p.Transport())
			}
			if !tt.wantLocal && p.Transport() != transport.Transport(target) {
				t.Errorf("Transport() = %v, want the transport of the target",
					p.Transport())
			}
			if p.Client() == nil || p.Client() != p.Client() {
				t.Errorf("Client() = %v, want the same non-nil client on every call",
					p.Client())
			}
			for i := range 2 {
				if err := p.Close(); err != nil {
					t.Errorf("Close() call %d error = %v", i+1, err)
				}
			}
		})
	}
}

func TestPlace_Command(t *testing.T) {
	requirePrograms(t, "sh")
	secrets := pgconn.WithSecrets(mapResolver{"test:pw": testPassword})
	tests := []struct {
		name     string
		c        pgconn.Config
		opts     []pgconn.Option
		wantHost string
		wantPort string
		wantPass bool
		wantSock bool
	}{
		{
			name: "run on target", wantPass: true, wantHost: "db.internal",
			wantPort: "5433",
			c: pgconn.Config{Host: ptr("db.internal"), Port: ptr(5433),
				Password: "test:pw"},
		},
		{
			name: "run on local", wantSock: true, wantPort: "5433",
			c: pgconn.Config{RunOn: ptr("local"), Host: ptr("/run/pg"), Port: ptr(5433)},
		},
		{
			name: "address of the caller does not replace the tunnel", wantSock: true,
			wantPort: "5433", opts: []pgconn.Option{pgconn.WithAddress("other", 1)},
			c: pgconn.Config{RunOn: ptr("local"), Host: ptr("/run/pg"), Port: ptr(5433)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := shortTempDir(t)
			open := []pgconn.Option{pgconn.WithTransport(newDialTransport("", errDial)),
				pgconn.WithLocalTransport(transport.NewLocal())}
			if tt.wantPass {
				open = append(open, secrets)
			}
			p, err := tt.c.Open(context.Background(), open...)
			if err != nil {
				t.Fatalf("Config.Open() error = %v", err)
			}
			t.Cleanup(func() { _ = p.Close() })
			cmd, err := p.Command(context.Background(), "pg_dump", tt.opts...)
			if err != nil {
				t.Fatalf("Place.Command() error = %v", err)
			}
			host, _ := envValue(cmd.Env, "PGHOST")
			port, _ := envValue(cmd.Env, "PGPORT")
			pass, hasPass := envValue(cmd.Env, "PGPASSWORD")
			if tt.wantSock {
				if !strings.HasPrefix(host, tmp+string(filepath.Separator)) {
					t.Fatalf("PGHOST = %q, want a directory in %q", host, tmp)
				}
				if _, err := os.Stat(filepath.Join(host, ".s.PGSQL.5433")); err != nil {
					t.Errorf("socket of the tunnel: %v", err)
				}
			} else if host != tt.wantHost {
				t.Errorf("PGHOST = %q, want %q", host, tt.wantHost)
			}
			if port != tt.wantPort {
				t.Errorf("PGPORT = %q, want %q", port, tt.wantPort)
			}
			if tt.wantPass && (!hasPass || pass != testPassword) {
				t.Errorf("PGPASSWORD = %q, %v, want the resolved password", pass, hasPass)
			}
			if !tt.wantPass && hasPass {
				t.Errorf("PGPASSWORD = %q, want none", pass)
			}
		})
	}

	t.Run("inherited PGHOSTADDR does not reach the program", func(t *testing.T) {
		t.Setenv("PGHOSTADDR", "192.0.2.1")
		tmp := shortTempDir(t)
		binDir := t.TempDir()
		out := filepath.Join(binDir, "out")
		t.Setenv("PROBE_OUT", out)
		writeProgram(t, binDir, "probe",
			"printf '%s\\n%s\\n' \"${PGHOSTADDR-unset}\" \"$PGHOST\" > \"$PROBE_OUT\"\n")
		c := pgconn.Config{BinDir: &binDir, RunOn: ptr("local"), Host: ptr("/run/pg")}
		p, err := c.Open(context.Background(),
			pgconn.WithTransport(newDialTransport("", errDial)),
			pgconn.WithLocalTransport(transport.NewLocal()))
		if err != nil {
			t.Fatalf("Config.Open() error = %v", err)
		}
		t.Cleanup(func() { _ = p.Close() })
		cmd, err := p.Command(context.Background(), "probe")
		if err != nil {
			t.Fatalf("Place.Command() error = %v", err)
		}
		if err := p.Transport().Run(context.Background(), cmd); err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		if len(lines) != 2 || lines[0] != "" || !strings.HasPrefix(lines[1], tmp+"/") {
			t.Errorf("program saw PGHOSTADDR and PGHOST %q, want an empty value and a "+
				"directory in %q", data, tmp)
		}
	})
}

func TestPlace_Close(t *testing.T) {
	requirePrograms(t, "sh")
	tests := []struct {
		name     string
		host     string
		wantDial [2]string
	}{
		{
			name: "unix socket of the server", host: "/run/pg",
			wantDial: [2]string{"unix", "/run/pg/.s.PGSQL.5433"},
		},
		{
			name: "tcp address of the server", host: "db.internal",
			wantDial: [2]string{"tcp", "db.internal:5433"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := shortTempDir(t)
			server := greetServer(t, tmp, "hello from the server\n")
			target := newDialTransport(server, nil)
			binDir := t.TempDir()
			out := filepath.Join(binDir, "out")
			writeProgram(t, binDir, "probe", fmt.Sprintf(
				"printf '%%s\\n%%s\\n' \"$PGHOST\" \"$PGPORT\" > '%s'\n", out))
			c := pgconn.Config{BinDir: &binDir, RunOn: ptr("local"), Host: &tt.host,
				Port: ptr(5433)}
			p, err := c.Open(context.Background(), pgconn.WithTransport(target),
				pgconn.WithLocalTransport(transport.NewLocal()))
			if err != nil {
				t.Fatalf("Config.Open() error = %v", err)
			}
			t.Cleanup(func() { _ = p.Close() })
			cmd, err := p.Command(context.Background(), "probe")
			if err != nil {
				t.Fatalf("Place.Command() error = %v", err)
			}
			if err := p.Transport().Run(context.Background(), cmd); err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			fields := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			if len(fields) != 2 || fields[0] == "" || fields[1] != "5433" {
				t.Fatalf("program saw PGHOST and PGPORT %q, want a directory and 5433", data)
			}
			conn, err := net.Dial("unix", filepath.Join(fields[0], ".s.PGSQL."+fields[1]))
			if err != nil {
				t.Fatalf("dial the socket of the tunnel: %v", err)
			}
			greeting, err := io.ReadAll(conn)
			_ = conn.Close()
			if err != nil || string(greeting) != "hello from the server\n" {
				t.Errorf("greeting = %q, %v, want the greeting of the server", greeting, err)
			}
			if got := target.recorded(); !slices.Equal(got, [][2]string{tt.wantDial}) {
				t.Errorf("Dial calls = %v, want [%v]", got, tt.wantDial)
			}
			first := p.Close()
			if first != nil {
				t.Errorf("Close() error = %v", first)
			}
			if _, err := os.Stat(fields[0]); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("directory of the socket after Close: %v, want not exist", err)
			}
			if second := p.Close(); !errors.Is(second, first) && second != first {
				t.Errorf("second Close() = %v, want %v", second, first)
			}
		})
	}
}

func TestPlace_Close_zero(t *testing.T) {
	var p pgconn.Place
	if err := p.Close(); err != nil {
		t.Errorf("Close() of the zero place = %v, want nil", err)
	}
}
