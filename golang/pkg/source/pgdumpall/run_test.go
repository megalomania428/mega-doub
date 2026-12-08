// cspell:ignore dumpall pgconn PGDATABASE pgdg pgdumpall PGHOST PGPORT psql unrestrict

package pgdumpall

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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// truncatedDump is a dump of pg_dumpall 15.14, 16.10, 17.6 and newer without its end:
// \unrestrict comes before the marker.
const truncatedDump = "--\n-- PostgreSQL database cluster dump\n--\n\n" +
	"\\restrict abc\n\nCREATE ROLE app;\n\n\\unrestrict abc\n\n"

// completeDump is truncatedDump with the end of the dump.
const completeDump = truncatedDump +
	"--\n-- PostgreSQL database cluster dump complete\n--\n\n"

// inherited is the PGDATABASE of the process in the tests: the source sets no
// PGDATABASE, so pg_dumpall gets this value.
const inherited = "inherited_db"

// debian17 is what pg_dumpall 17 of Debian prints for --version.
const debian17 = "pg_dumpall (PostgreSQL) 17.11 (Debian 17.11-1.pgdg13+1)"

// probeEnv makes the test binary the probe: the file where it writes what it reads.
const probeEnv = "MEGA_DOUB_TEST_PROBE"

// TestMain runs the tests or, with probeEnv, the probe.
func TestMain(m *testing.M) {
	if out := os.Getenv(probeEnv); out != "" {
		os.Exit(probe(out))
	}
	os.Exit(m.Run())
}

// probe connects to the socket of PGHOST and PGPORT as a client of PostgreSQL does and
// writes all that the server sends to the file out. The fake pg_dumpall runs it before
// its dump.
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

// fake is the pair of fake programs psql and pg_dumpall in bin, the bin_dir of the
// source. pg_dumpall prints client for --version; otherwise it writes its arguments, one
// per line, to the file args, the values of PGDATABASE, PGHOST and PGPORT and whether
// the socket of PGHOST and PGPORT exists to the file env, runs the probe into the file
// probe when it is set and exits with 9 when the probe fails, prints stderr to its
// stderr and the file stream to its stdout, and exits with code.
type fake struct {
	bin     string
	args    string // file of the arguments of pg_dumpall
	env     string // file of the environment of pg_dumpall
	stream  string // file that pg_dumpall prints
	version string // what psql prints
	client  string // what pg_dumpall --version prints
	probe   string // file of the probe, none when empty
	lock    string // directory that pg_dumpall makes read-only after the stream
	stderr  string
	code    int
}

// write writes both programs; the test calls it after it sets the fields.
func (f fake) write(t *testing.T) {
	t.Helper()
	probeLine := ""
	if f.probe != "" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		probeLine = probeEnv + "=" + transport.Quote(f.probe) + " " +
			transport.Quote(exe) + " || exit 9\n"
	}
	lockLine := ""
	if f.lock != "" {
		lockLine = "chmod 500 " + transport.Quote(f.lock) + "\n"
	}
	programs := map[string]string{
		"psql": "printf '%s\\n' " + transport.Quote(f.version) + "\n",
		"pg_dumpall": "if [ \"$1\" = --version ]; then\n" +
			"\tprintf '%s\\n' " + transport.Quote(f.client) + "\n\texit 0\nfi\n" +
			"printf '%s\\n' \"$@\" > " + transport.Quote(f.args) + "\n" +
			"socket=none\n" +
			"if [ -S \"$PGHOST/.s.PGSQL.$PGPORT\" ]; then socket=socket; fi\n" +
			"printf '%s\\n' \"${PGDATABASE-unset}\" \"$PGHOST\" \"$PGPORT\" \"$socket\" > " +
			transport.Quote(f.env) + "\n" + probeLine +
			"printf '%s' " + transport.Quote(f.stderr) + " >&2\n" +
			"cat " + transport.Quote(f.stream) + "\n" + lockLine +
			"exit " + strconv.Itoa(f.code) + "\n",
	}
	for name, body := range programs {
		file := filepath.Join(f.bin, name)
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// setup returns the fake that prints stream, with the server 17 and the client 17, and
// sets PGDATABASE of the process to inherited.
func setup(t *testing.T, stream string) fake {
	t.Helper()
	requirePrograms(t, "sh", "cat")
	t.Setenv("PGDATABASE", inherited)
	work := t.TempDir()
	f := fake{bin: t.TempDir(), args: filepath.Join(work, "args"),
		env: filepath.Join(work, "env"), stream: filepath.Join(work, "stream"),
		version: "170004", client: debian17}
	if err := os.WriteFile(f.stream, []byte(stream), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// runWith runs the source of c with the fake programs and the runtime rt and returns its
// result and the records of its logger.
func runWith(t *testing.T, c Config, f fake, rt *source.Runtime, dst string) (
	*source.Report, *logRecorder, error) {
	t.Helper()
	f.write(t)
	c.BinDir = &f.bin
	rec := &logRecorder{}
	rt.Log = rec.logger()
	got, err := newSource(c).Run(context.Background(), rt, dst)
	return got, rec, err
}

// readLines returns the lines of the file that pg_dumpall wrote, nil when it did not
// run.
func readLines(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// entries returns the names in dir.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

// stderrLines returns the lines of the records postgres output of pg_dumpall; a record
// with the field item fails the test.
func stderrLines(t *testing.T, rec *logRecorder) []string {
	t.Helper()
	var lines []string
	for _, r := range rec.records(t, "postgres output") {
		if r["program"] != program {
			continue
		}
		if _, ok := r["item"]; ok {
			t.Errorf("record %v has the field item", r)
		}
		if r["stream"] != "stderr" || r["level"] != "INFO" {
			t.Errorf("record %v, want stream stderr at the level INFO", r)
		}
		lines = append(lines, r["line"].(string))
	}
	return lines
}

// checkArtifact checks that dst holds only cluster.sql with completeDump and the mode
// 0600, and that the report tells about it.
func checkArtifact(t *testing.T, dst string, got *source.Report) {
	t.Helper()
	path := filepath.Join(dst, fileName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != completeDump {
		t.Errorf("%s = %q, want %q", fileName, data, completeDump)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode of %s = %v, %v, want 0600", fileName, fi, err)
	}
	if names := entries(t, dst); !slices.Equal(names, []string{fileName}) {
		t.Errorf("entries of dst = %q, want only %s", names, fileName)
	}
	size := int64(len(completeDump))
	want := &source.Report{Artifacts: []source.Artifact{{Path: path,
		Kind: source.KindSQL, Bytes: size}}, Bytes: size, Files: 1}
	if got == nil {
		t.Fatal("Source.Run() report = nil")
	}
	if got.Duration <= 0 {
		t.Errorf("Source.Run() Duration = %v, want > 0", got.Duration)
	}
	got.Duration = 0
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Source.Run() = %+v, want %+v", got, want)
	}
}

func TestSource_Run(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		stream     string
		stderr     string
		code       int
		version    string
		wantCheck  string // name of the failed check of pkg/dump
		wantExit   int    // code of the *transport.ExitError
		wantErr    string // text in the error
		wantArgs   []string
		wantStderr []string
	}{
		{
			name: "complete dump", args: []string{"--clean"}, stream: completeDump,
			stderr: "pg_dumpall: note\n", wantArgs: []string{"-w", "--clean"},
			wantStderr: []string{"pg_dumpall: note"},
		},
		{
			name: "dump without the marker", stream: truncatedDump,
			wantCheck: dump.CheckTail, wantArgs: []string{"-w"},
		},
		{
			name: "empty dump", wantCheck: dump.CheckEmpty, wantArgs: []string{"-w"},
		},
		{
			name: "non-zero exit code", stream: truncatedDump,
			stderr: "pg_dumpall: error: connection failed\n", code: 1, wantExit: 1,
			wantArgs:   []string{"-w"},
			wantStderr: []string{"pg_dumpall: error: connection failed"},
		},
		{
			name: "server below the minimum", stream: completeDump, version: "140013",
			wantErr: "postgres server version 140013 is not supported",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := setup(t, tt.stream)
			f.stderr, f.code = tt.stderr, tt.code
			if tt.version != "" {
				f.version = tt.version
			}
			dst := t.TempDir()
			success := tt.wantCheck == "" && tt.wantExit == 0 && tt.wantErr == ""
			if !success {
				if err := os.WriteFile(filepath.Join(dst, fileName), []byte("old"),
					0o600); err != nil {
					t.Fatal(err)
				}
			}
			rt := &source.Runtime{Transport: transport.NewLocal()}
			got, rec, err := runWith(t, Config{Args: tt.args}, f, rt, dst)
			if success {
				if err != nil {
					t.Fatalf("Source.Run() error = %v", err)
				}
				checkArtifact(t, dst, got)
			} else {
				checkFailure(t, dst, got, err, tt.wantCheck, tt.wantExit, tt.wantErr)
			}
			if args := readLines(t, f.args); !slices.Equal(args, tt.wantArgs) {
				t.Errorf("arguments of pg_dumpall = %q, want %q", args, tt.wantArgs)
			}
			if env := readLines(t, f.env); env != nil && env[0] != inherited {
				t.Errorf("PGDATABASE = %q, want the inherited %q", env[0], inherited)
			}
			if lines := stderrLines(t, rec); !slices.Equal(lines, tt.wantStderr) {
				t.Errorf("stderr records = %q, want %q", lines, tt.wantStderr)
			}
		})
	}
}

// checkFailure checks the error of Run, that it has no report and that dst holds only
// the previous cluster.sql.
func checkFailure(t *testing.T, dst string, got *source.Report, err error,
	wantCheck string, wantExit int, wantErr string) {
	t.Helper()
	if err == nil {
		t.Fatal("Source.Run() error = nil")
	}
	if got != nil {
		t.Errorf("Source.Run() report = %+v, want nil", got)
	}
	var checkErr *dump.CheckError
	if wantCheck != "" && (!errors.As(err, &checkErr) || checkErr.Check != wantCheck) {
		t.Errorf("Source.Run() error = %v, want the failed check %s", err, wantCheck)
	}
	if exitErr, ok := err.(*transport.ExitError); wantExit != 0 &&
		(!ok || exitErr.Code != wantExit) {
		t.Errorf("Source.Run() error = %#v, want unwrapped *transport.ExitError with "+
			"code %d", err, wantExit)
	}
	if wantErr != "" && !strings.Contains(err.Error(), wantErr) {
		t.Errorf("Source.Run() error = %v, want %q in it", err, wantErr)
	}
	if names := entries(t, dst); !slices.Equal(names, []string{fileName}) {
		t.Errorf("entries of dst = %q, want only the previous %s", names, fileName)
	}
	if data, err := os.ReadFile(filepath.Join(dst, fileName)); err != nil ||
		string(data) != "old" {
		t.Errorf("previous %s = %q, %v, want it kept", fileName, data, err)
	}
}

func TestSource_Run_abortFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes files in a read-only directory")
	}
	f := setup(t, truncatedDump)
	f.code = 3
	dst := t.TempDir()
	f.lock = dst
	t.Cleanup(func() { _ = os.Chmod(dst, 0o700) })
	rt := &source.Runtime{Transport: transport.NewLocal()}
	got, rec, err := runWith(t, Config{}, f, rt, dst)
	if exitErr, ok := err.(*transport.ExitError); !ok || exitErr.Code != 3 {
		t.Errorf("Source.Run() error = %#v, want unwrapped *transport.ExitError "+
			"with code 3", err)
	}
	if got != nil {
		t.Errorf("Source.Run() report = %+v, want nil", got)
	}
	warns := rec.records(t, "remove partial artifact")
	if len(warns) != 1 || warns[0]["level"] != "WARN" ||
		!strings.Contains(fmt.Sprint(warns[0]["error"]), "remove part") ||
		!strings.HasPrefix(fmt.Sprint(warns[0]["artifact"]), dst) {
		t.Errorf("records of the failed removal = %v, want one WARN with the error "+
			"of Abort and the path of the part in %s", warns, dst)
	}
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
	path := filepath.Join(dir, "server")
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

// shortTempDir creates a new directory in the temporary directory of the process,
// removed after the test, and points TMPDIR to it: the tunnel puts its socket there.
// The test fails when the directory is too long for socket paths.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pgd")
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

func TestSource_Run_local(t *testing.T) {
	tests := []struct {
		name    string
		version string
		client  string
		noLocal bool
		wantErr string
	}{
		{name: "client of the same major version", version: "170004", client: debian17},
		{
			name: "older client", version: "180001", client: debian17,
			wantErr: "pg_dumpall version 17 is older than postgres server version 18",
		},
		{
			name: "output without the version", version: "170004",
			client:  "pg_dumpall 17.11",
			wantErr: "no version of PostgreSQL in output of pg_dumpall --version",
		},
		{
			name: "no local transport", version: "170004", client: debian17,
			noLocal: true, wantErr: "local transport is required for run_on: local",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := shortTempDir(t)
			realTmp, err := filepath.EvalSymlinks(tmp)
			if err != nil {
				t.Fatal(err)
			}
			f := setup(t, completeDump)
			f.version, f.client = tt.version, tt.client
			f.probe = filepath.Join(t.TempDir(), "probe")
			dst := t.TempDir()
			target := &targetStub{Transport: transport.NewLocal(),
				server: stubServer(t, tmp)}
			rt := &source.Runtime{Transport: target}
			if !tt.noLocal {
				rt.LocalTransport = transport.NewLocal()
			}
			c := Config{Config: pgconn.Config{RunOn: ptr(pgconn.RunOnLocal),
				Host: ptr("/run/pg"), Port: ptr(5433)}}
			got, _, err := runWith(t, c, f, rt, dst)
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
				if args := readLines(t, f.args); args != nil {
					t.Errorf("pg_dumpall dumped with %q, want no dump", args)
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
			checkArtifact(t, dst, got)
			env := readLines(t, f.env)
			if len(env) != 4 || env[0] != inherited ||
				!strings.HasPrefix(env[1], realTmp+string(filepath.Separator)) ||
				env[2] != "5433" || env[3] != "socket" {
				t.Fatalf("PGDATABASE, PGHOST, PGPORT and the socket = %q, want %q, "+
					"a directory in %q, 5433 and socket", env, inherited, realTmp)
			}
			wantDials := [][2]string{{"unix", "/run/pg/.s.PGSQL.5433"}}
			if dials := target.recorded(); !reflect.DeepEqual(dials, wantDials) {
				t.Errorf("dials of the tunnel = %q, want %q", dials, wantDials)
			}
			if data, err := os.ReadFile(f.probe); err != nil || string(data) != greeting {
				t.Errorf("read through the tunnel = %q, %v, want %q", data, err, greeting)
			}
			if _, err := os.Stat(env[1]); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("directory of the tunnel %s after Run: %v, want it removed",
					env[1], err)
			}
		})
	}
}
