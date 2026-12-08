// cspell:ignore dumpall pgconn pgdump PGHOST PGPORT

package pgdump

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// probeEnv makes the test binary the probe: the file where it writes what it reads.
const probeEnv = "MEGA_DOUB_TEST_PROBE"

// TestMain runs the tests or, with probeEnv, the probe.
func TestMain(m *testing.M) {
	if out := os.Getenv(probeEnv); out != "" {
		os.Exit(probe(out))
	}
	os.Exit(m.Run())
}

// jscpd:ignore-start

// probe connects to the socket of PGHOST and PGPORT as a client of PostgreSQL does and
// writes all that the server sends to the file out. The fake programs run it before
// their dump. It is probe of the tests of pgdumpall.
func probe(out string) int {
	sock := filepath.Join(os.Getenv("PGHOST"), ".s.PGSQL."+os.Getenv("PGPORT"))
	conn, err := net.DialTimeout("unix", sock, 10*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	data, err := io.ReadAll(conn)
	if err == nil {
		err = os.WriteFile(out, data, 0o600)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// Errors of targetStub.
var (
	errTarget = errors.New("the program ran on the target")
	errDial   = errors.New("dial refused by the test")
)

// greeting is what the server of the target sends to every connection.
const greeting = "stub server of the target\n"

// stubServer starts the server of the target behind the tunnel on the unix socket
// server in dir: it sends greeting to every connection and closes it. The server stops
// after the test.
func stubServer(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, fmt.Sprintf("server%d", os.Getpid()))
	ln, err := net.Listen("unix", path)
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
			_, _ = io.WriteString(conn, greeting)
			_ = conn.Close()
		}
	}()
	return path
}

// targetStub is the transport of the target with run_on: local: it runs no program,
// records every dial of the tunnel and connects it to the unix socket server.
type targetStub struct {
	transport.Transport
	server string
	mu     sync.Mutex
	runs   int
	dials  [][2]string
}

// Run counts the run and fails it.
func (s *targetStub) Run(context.Context, transport.Cmd) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs++
	return errTarget
}

// Dial records network and address and connects to the server; it fails without one.
func (s *targetStub) Dial(ctx context.Context, network, address string) (net.Conn,
	error) {
	s.mu.Lock()
	s.dials = append(s.dials, [2]string{network, address})
	s.mu.Unlock()
	if s.server == "" {
		return nil, errDial
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", s.server)
}

// recorded returns the dialed pairs of network and address.
func (s *targetStub) recorded() [][2]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.dials)
}

// maxSocketPath is the longest path of a unix socket on every supported system.
const maxSocketPath = 103

// socketPathTail is the longest part that the tunnel adds to the directory of
// shortTempDir: its directory and its socket.
const socketPathTail = len("/mega-doub-tunnel-1234567890/.s.PGSQL.65535")

// shortTempDir returns the temporary directory of the process for the sockets of the
// test and points TMPDIR to it: the tunnel puts its socket there. The directory is
// measured the way the tunnel resolves it: without symbolic links and a trailing
// separator. It is a new directory in it, removed after the test, unless that is too
// long for socket paths and the temporary directory itself still fits. The test fails
// when even that is too long. It differs from the copy in the tests of pgdumpall, which
// always makes the new directory.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(os.TempDir())
	if err == nil {
		dir, err = filepath.Abs(dir)
	}
	if err != nil {
		t.Fatal(err)
	}
	const nested = len("/pgd4294967295")
	if len(dir)+nested+socketPathTail <= maxSocketPath {
		if dir, err = os.MkdirTemp(dir, "pgd"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
	}
	if len(dir)+socketPathTail > maxSocketPath {
		t.Fatalf("temporary directory %q is too long for socket paths of %d bytes, "+
			"set a shorter TMPDIR", dir, maxSocketPath)
	}
	t.Setenv("TMPDIR", dir)
	return dir
}

// jscpd:ignore-end

// readEnv returns the lines of the file env of the fake split at the byte 0x1f: the
// program, PGHOST, PGPORT and the socket; nil when no program wrote it.
func readEnv(t *testing.T, f *fake) [][]string {
	t.Helper()
	data, err := os.ReadFile(f.env)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var lines [][]string
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		lines = append(lines, strings.Split(strings.TrimSuffix(line, "\x1f"), "\x1f"))
	}
	return lines
}

func TestSource_Run_local(t *testing.T) {
	tests := []struct {
		name    string
		server  string
		client  string
		noLocal bool
		wantErr string
	}{
		{name: "client of the same major version", server: "170004", client: debian17},
		{
			name: "older client", server: "180001", client: debian17,
			wantErr: "pg_dump version 17 is older than postgres server version 18",
		},
		{
			name: "output without the version", server: "170004", client: "pg_dump 17.11",
			wantErr: "no version of PostgreSQL in output of pg_dump --version",
		},
		{
			name: "no local transport", server: "170004", client: debian17, noLocal: true,
			wantErr: "local transport is required for run_on: local",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := shortTempDir(t)
			realTmp, err := filepath.EvalSymlinks(tmp)
			if err != nil {
				t.Fatal(err)
			}
			alpha := customDump("alpha")
			f := newFake(t)
			f.databases = []string{"alpha"}
			f.outcomes = map[string]outcome{"alpha": {stdout: alpha}}
			f.server, f.client = tt.server, tt.client
			f.probe = filepath.Join(t.TempDir(), "probe")
			f.write(t)
			dst := t.TempDir()
			target := &targetStub{Transport: transport.NewLocal(),
				server: stubServer(t, tmp)}
			rec := &logRecorder{}
			rt := &source.Runtime{Log: rec.logger(), Transport: target,
				Secrets: mapResolver{passRef: testPassword}}
			if !tt.noLocal {
				rt.LocalTransport = transport.NewLocal()
			}
			c := Config{Config: pgconn.Config{RunOn: ptr(pgconn.RunOnLocal),
				Host: ptr("/run/pg"), Port: ptr(5433), BinDir: &f.bin}}
			got, err := newSource(c).Run(context.Background(), rt, dst)
			if target.runs != 0 {
				t.Errorf("programs run on the target = %d, want 0", target.runs)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Source.Run() error = %v, want %q in it", err, tt.wantErr)
				}
				if got != nil {
					t.Errorf("Source.Run() report = %+v, want nil", got)
				}
				if calls := readCalls(t, f); calls != nil {
					t.Errorf("pg_dump runs = %#v, want none", calls)
				}
				if calls := readGlobalsCalls(t, f); calls != nil {
					t.Errorf("pg_dumpall runs = %#v, want none", calls)
				}
				if names := entries(t, dst); len(names) != 0 {
					t.Errorf("entries of dst = %q, want none", names)
				}
				if dials := target.recorded(); len(dials) != 0 {
					t.Errorf("dials of the tunnel = %q, want none", dials)
				}
				return
			}
			if err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			want := []source.Artifact{
				artifact(dst, "_globals.sql", source.KindSQL, []byte(globalsDump)),
				artifact(dst, "alpha.dump", source.KindArchive, alpha)}
			if !reflect.DeepEqual(got.Artifacts, want) {
				t.Errorf("Report.Artifacts = %#v, want %#v", got.Artifacts, want)
			}
			if len(got.Warnings) != 0 {
				t.Errorf("Report.Warnings = %q, want none", got.Warnings)
			}
			env := readEnv(t, f)
			if len(env) != 2 || env[0][0] != "pg_dumpall" || env[1][0] != "pg_dump" {
				t.Fatalf("lines of env = %q, want pg_dumpall, then pg_dump", env)
			}
			for _, line := range env {
				if len(line) != 4 ||
					!strings.HasPrefix(line[1], realTmp+string(filepath.Separator)) ||
					line[2] != "5433" || line[3] != "socket" {
					t.Errorf("PGHOST, PGPORT and the socket of %s = %q, want a "+
						"directory in %q, 5433 and socket", line[0], line[1:], realTmp)
				}
				data, err := os.ReadFile(f.probe + "-" + line[0])
				if err != nil || string(data) != greeting {
					t.Errorf("read through the tunnel by %s = %q, %v, want %q", line[0],
						data, err, greeting)
				}
				if _, err := os.Stat(line[1]); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("directory of the tunnel %s after Run: %v, want it removed",
						line[1], err)
				}
			}
			wantDials := [][2]string{{"unix", "/run/pg/.s.PGSQL.5433"},
				{"unix", "/run/pg/.s.PGSQL.5433"}}
			if dials := target.recorded(); !reflect.DeepEqual(dials, wantDials) {
				t.Errorf("dials of the tunnel = %q, want %q", dials, wantDials)
			}
		})
	}
}
