// cspell:ignore basebackup pgbasebackup pgconn PGHOST PGPORT psql tablespaces tblspc

package pgbasebackup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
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

	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// debian17 is what pg_basebackup 17 of Debian prints for --version.
const debian17 = "pg_basebackup (PostgreSQL) 17.11 (Debian 17.11-0+deb13u1)"

// localFake is the pair of fake programs psql and pg_basebackup of run_on: local in bin,
// the bin_dir of the source. pg_basebackup prints client for --version; otherwise it
// writes its arguments, one per line, to the file args, the values of PGHOST and PGPORT
// and whether the socket of PGHOST and PGPORT exists to the file env, runs the probe
// into the file probe when it is set and exits with 9 when the probe fails, prints
// stderr to its stderr, copies the content of the directory files into the directory
// of -D, its second argument, and exits with code.
type localFake struct {
	bin     string
	args    string // file of the arguments of pg_basebackup
	env     string // file of the environment of pg_basebackup
	files   string // directory whose content pg_basebackup copies into -D
	version string // what psql prints
	client  string // what pg_basebackup --version prints
	probe   string // file of the probe, none when empty
	stderr  string
	code    int
}

// write writes both programs; the test calls it after it sets the fields.
func (f localFake) write(t *testing.T) {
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
	programs := map[string]string{
		"psql": "printf '%s\\n' " + transport.Quote(f.version) + "\n",
		"pg_basebackup": "if [ \"$1\" = --version ]; then\n" +
			"\tprintf '%s\\n' " + transport.Quote(f.client) + "\n\texit 0\nfi\n" +
			"printf '%s\\n' \"$@\" > " + transport.Quote(f.args) + "\n" +
			"socket=none\n" +
			"if [ -S \"$PGHOST/.s.PGSQL.$PGPORT\" ]; then socket=socket; fi\n" +
			"printf '%s\\n' \"$PGHOST\" \"$PGPORT\" \"$socket\" > " +
			transport.Quote(f.env) + "\n" + probeLine +
			"printf '%s' " + transport.Quote(f.stderr) + " >&2\n" +
			"cp -R " + transport.Quote(f.files+"/.") + " \"$2\" || exit 8\n" +
			"exit " + strconv.Itoa(f.code) + "\n",
	}
	for name, body := range programs {
		file := filepath.Join(f.bin, name)
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// localSetup returns the fake with the server 17, the client 17 and an empty directory
// files.
func localSetup(t *testing.T) localFake {
	t.Helper()
	requirePrograms(t, "sh", "cp")
	work := t.TempDir()
	f := localFake{bin: t.TempDir(), args: filepath.Join(work, "args"),
		env: filepath.Join(work, "env"), files: filepath.Join(work, "files"),
		version: "170004", client: debian17}
	if err := os.Mkdir(f.files, 0o700); err != nil {
		t.Fatal(err)
	}
	return f
}

// putFiles writes the files of a copy, name to content, into the directory files of f.
func putFiles(t *testing.T, f localFake, files map[string][]byte) {
	t.Helper()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(f.files, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// localCopy returns the files of a copy of pg_basebackup -F t -X wal without extra
// tablespaces, as pg_basebackup 17 writes them: base.tar holds the empty directories
// of pg_wal, with fetch also a segment; with stream pg_wal.tar holds the segment without
// a directory; backup_manifest is a file of its own.
func localCopy(t *testing.T, wal string) map[string][]byte {
	t.Helper()
	base := []member{
		{name: "backup_label", body: "START WAL LOCATION: 0/2000028\n"},
		{name: "tablespace_map"},
		{name: "base/"},
		{name: "base/1/"},
		{name: "base/1/1259", body: "relation"},
		{name: "global/"},
		{name: "global/pg_control", body: "control"},
		{name: "pg_wal/"},
		{name: "./pg_wal/archive_status/"},
		{name: "./pg_wal/summaries/"},
		{name: "pg_tblspc/"},
	}
	files := map[string][]byte{
		"backup_manifest": []byte("{\"PostgreSQL-Backup-Manifest-Version\": 2}\n"),
	}
	switch wal {
	case walFetch:
		base = append(base, member{name: segment, body: "wal"},
			member{name: "pg_wal/archive_status/000000010000000000000002.done"})
	case walStream:
		files[walTar] = tarStream(t,
			[]member{{name: "000000010000000000000002", body: "wal"}})
	}
	files[fileName] = tarStream(t, base)
	return files
}

// openLocal opens the place of run_on: local of the connection fields conn with the
// fake programs of f: the tunnel goes through the returned target stub to the stub
// server in the short temporary directory tmp. The place closes after the test.
func openLocal(t *testing.T, conn pgconn.Config, f localFake, tmp string,
	log *slog.Logger) (*pgconn.Place, *targetStub) {
	t.Helper()
	f.write(t)
	conn.BinDir = &f.bin
	conn.RunOn = ptr(pgconn.RunOnLocal)
	target := &targetStub{Transport: transport.NewLocal(), server: stubServer(t, tmp)}
	place, err := conn.Open(context.Background(), pgconn.WithTransport(target),
		pgconn.WithLocalTransport(transport.NewLocal()), pgconn.WithLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = place.Close() })
	return place, target
}

// jscpd:ignore-start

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
// writes all that the server sends to the file out. The fake pg_basebackup runs it
// before its copy.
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
	dir, err := os.MkdirTemp("", "pgb")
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

// jscpd:ignore-end

func TestSource_runLocal(t *testing.T) {
	const seg = "pg_wal/000000010000000000000002"
	tablespace := map[string][]byte{"16384.tar": tarStream(t, []member{{name: "PG_17/"}})}
	unpacked := []string{"base/backup_label", "base/backup_manifest", "base/base/1/1259",
		"base/global/pg_control"}
	walDirs := []string{"base/pg_wal/archive_status", "base/pg_wal/summaries"}
	noArchives := []string{"base.tar", "pg_wal.tar", "backup_manifest"}
	tests := []struct {
		name     string
		wal      string
		unpack   bool
		extra    map[string][]byte // files added to the copy
		drop     []string          // files that the copy lacks
		emptyWal bool              // pg_wal.tar without a segment
		server   string            // what psql prints, 170004 when empty
		client   string            // what pg_basebackup --version prints, 17 when empty
		code     int               // exit code of pg_basebackup
		prior    bool              // dst has basebackup with a marker
		stale    bool              // dst has the artifacts of run_on: target
		wantErr  string
		wantExit bool
		only     []string // names in basebackup/, not checked when nil
		files    []string // regular files in basebackup/
		dirs     []string // directories in basebackup/
		absent   []string // paths that basebackup/ lacks
		noRun    bool     // pg_basebackup does not copy
	}{
		{name: "R01 stream archives", wal: walStream,
			only:  []string{"base.tar", "pg_wal.tar", "backup_manifest"},
			files: []string{"base.tar", "pg_wal.tar", "backup_manifest"}},
		{name: "R02 fetch archives", wal: walFetch,
			only:   []string{"base.tar", "backup_manifest"},
			files:  []string{"base.tar", "backup_manifest"},
			absent: []string{"pg_wal.tar"}},
		{name: "R03 none archives", wal: walNone,
			only:   []string{"base.tar", "backup_manifest"},
			files:  []string{"base.tar", "backup_manifest"},
			absent: []string{"pg_wal.tar"}},
		{name: "R04 stream archives with a tablespace", wal: walStream, extra: tablespace,
			files: []string{"base.tar", "pg_wal.tar", "backup_manifest", "16384.tar"}},
		{name: "R05 stream unpack", wal: walStream, unpack: true, only: []string{"base"},
			files:  append([]string{"base/" + seg}, unpacked...),
			dirs:   walDirs,
			absent: noArchives},
		{name: "R06 fetch unpack", wal: walFetch, unpack: true, only: []string{"base"},
			files:  append([]string{"base/" + seg}, unpacked...),
			dirs:   walDirs,
			absent: noArchives},
		{name: "R07 none unpack", wal: walNone, unpack: true, only: []string{"base"},
			files:  unpacked,
			dirs:   walDirs,
			absent: append([]string{"base/" + seg}, noArchives...)},
		{name: "R08 replaces the previous copy", wal: walStream, prior: true,
			files:  []string{"base.tar", "pg_wal.tar", "backup_manifest"},
			absent: []string{"marker"}},
		{name: "R09 unpack with a tablespace", wal: walStream, unpack: true,
			extra: tablespace, prior: true,
			wantErr: "unpack is not supported with tablespaces: 16384"},
		{name: "R10 client older than the server", wal: walStream, server: "180001",
			prior: true, noRun: true,
			wantErr: "pg_basebackup version 17 is older than postgres server version 18"},
		{name: "R11 no pg_wal.tar", wal: walStream, drop: []string{walTar}, prior: true,
			wantErr: "check pg_wal.tar failed"},
		{name: "R12 no backup_manifest", wal: walFetch, drop: []string{"backup_manifest"},
			prior: true, wantErr: "check backup_manifest failed"},
		{name: "R13 pg_wal.tar without a segment", wal: walStream, unpack: true,
			emptyWal: true, prior: true, wantErr: "check pg_wal failed"},
		{name: "R14 exit code", wal: walStream, code: 7, prior: true, wantExit: true},
		{name: "R15 no cleanup after a failure", wal: walStream, code: 7, stale: true,
			prior: true, wantExit: true},
		{name: "R16 cleanup after a success", wal: walStream, stale: true,
			files: []string{"base.tar", "pg_wal.tar", "backup_manifest"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := shortTempDir(t)
			f := localSetup(t)
			f.stderr = "pg_basebackup: base backup completed\n"
			f.probe = filepath.Join(t.TempDir(), "probe")
			f.code = tt.code
			if tt.server != "" {
				f.version = tt.server
			}
			copyFiles := localCopy(t, tt.wal)
			maps.Copy(copyFiles, tt.extra)
			for _, name := range tt.drop {
				delete(copyFiles, name)
			}
			if tt.emptyWal {
				copyFiles[walTar] = tarStream(t, nil)
			}
			putFiles(t, f, copyFiles)
			dst := t.TempDir()
			dir := filepath.Join(dst, localName)
			if tt.prior {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(dir, "marker"), "old")
			}
			stale := []string{"base.tar", "base", "base.part", ".base.old"}
			if tt.stale {
				for _, name := range stale {
					path := filepath.Join(dst, name)
					if name == "base" || name == "base.part" {
						if err := os.Mkdir(path, 0o700); err != nil {
							t.Fatal(err)
						}
						path = filepath.Join(path, "file")
					}
					writeFile(t, path, "old")
				}
			}
			rec := &logRecorder{}
			conn := pgconn.Config{Host: ptr("/run/pg"), Port: ptr(5433)}
			place, target := openLocal(t, conn, f, tmp, rec.logger())
			s := &Source{id: "bb", conn: conn, walMethod: tt.wal, checkpoint: "fast",
				unpack: tt.unpack, args: []string{"-P"}}
			got, err := s.runLocal(context.Background(), rec.logger(), place, dst)
			if _, serr := os.Lstat(dir + ".part"); !errors.Is(serr, fs.ErrNotExist) {
				t.Errorf("basebackup.part after the run: %v, want none", serr)
			}
			if tt.noRun {
				if _, serr := os.Stat(f.args); !errors.Is(serr, fs.ErrNotExist) {
					t.Errorf("pg_basebackup ran: %v, want it not run", serr)
				}
			}
			if tt.wantErr != "" || tt.wantExit {
				checkLocalFailure(t, tt.wantErr, tt.wantExit, tt.code, got, err)
				if got != nil {
					t.Errorf("Source.runLocal() = %+v, want nil", got)
				}
				if tt.prior {
					if _, serr := os.Lstat(filepath.Join(dir, "marker")); serr != nil {
						t.Errorf("marker of the previous copy: %v, want it kept", serr)
					}
				}
				if tt.stale {
					for _, name := range stale {
						if _, serr := os.Lstat(filepath.Join(dst, name)); serr != nil {
							t.Errorf("%s after a failure: %v, want it kept", name, serr)
						}
					}
				}
				if recs := rec.records(t, "source item removed"); len(recs) != 0 {
					t.Errorf("source item removed records = %v, want none", recs)
				}
				return
			}
			if err != nil {
				t.Fatalf("Source.runLocal() error = %v", err)
			}
			wantArgs := []string{"-D", dir + ".part", "-F", "t", "-X", tt.wal, "-c", "fast",
				"-w", "-P"}
			if gotArgs := readLines(t, f.args); !slices.Equal(gotArgs, wantArgs) {
				t.Errorf("arguments = %q, want %q", gotArgs, wantArgs)
			}
			checkLocalEnv(t, f, tmp)
			if len(target.recorded()) == 0 {
				t.Error("the tunnel did not dial the target")
			}
			if probe, rdErr := os.ReadFile(f.probe); rdErr != nil || string(probe) != greeting {
				t.Errorf("probe read %q, %v, want %q", probe, rdErr, greeting)
			}
			files, size := countTree(t, dir)
			if len(got.Artifacts) != 1 || got.Artifacts[0].Path != dir ||
				got.Artifacts[0].Kind != source.KindTree || got.Artifacts[0].Bytes != size ||
				got.Bytes != size || got.Files != files || len(got.Warnings) != 0 {
				t.Errorf("report = %+v, want one tree artifact %s, %d bytes, %d files", got,
					dir, size, files)
			}
			checkLocalLayout(t, dir, tt.only, tt.files, tt.dirs, tt.absent)
			var lines []any
			for _, r := range rec.records(t, "postgres output") {
				if r["stream"] == "stderr" && r["level"] == "INFO" &&
					r["program"] == "pg_basebackup" {
					lines = append(lines, r["line"])
				}
			}
			if want := []any{"pg_basebackup: base backup completed"}; !reflect.DeepEqual(lines,
				want) {
				t.Errorf("stderr records = %v, want %v", lines, want)
			}
			removed := rec.records(t, "source item removed")
			if !tt.stale {
				if len(removed) != 0 {
					t.Errorf("source item removed records = %v, want none", removed)
				}
				return
			}
			var paths []string
			for _, r := range removed {
				if r["item"] != "base" {
					t.Errorf("source item removed record = %v, want item base", r)
				}
				paths = append(paths, fmt.Sprint(r["path"]))
			}
			slices.Sort(paths)
			wantPaths := []string{filepath.Join(dst, "base"), filepath.Join(dst, "base.tar")}
			if !slices.Equal(paths, wantPaths) {
				t.Errorf("removed paths = %q, want %q", paths, wantPaths)
			}
			for _, name := range stale {
				if _, serr := os.Lstat(filepath.Join(dst, name)); !errors.Is(serr,
					fs.ErrNotExist) {
					t.Errorf("%s after a success: %v, want it removed", name, serr)
				}
			}
		})
	}
}

// checkLocalFailure checks the error of a failed run: the text wantErr or the exit
// status code of the program, which comes without a wrapper.
func checkLocalFailure(t *testing.T, wantErr string, wantExit bool, code int,
	got *source.Report, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("Source.runLocal() = %+v, want an error", got)
	}
	if wantErr != "" && !strings.Contains(err.Error(), wantErr) {
		t.Errorf("Source.runLocal() error = %v, want %q in it", err, wantErr)
	}
	if !wantExit {
		return
	}
	var exit *transport.ExitError
	if !errors.As(err, &exit) || exit.Code != code || err != error(exit) {
		t.Errorf("Source.runLocal() error = %v, want *transport.ExitError with code %d "+
			"as it is", err, code)
	}
}

// readLines returns the lines of the file.
func readLines(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// checkLocalEnv checks the file env of the fake: PGHOST is a directory inside tmp, PGPORT
// is the port of the fields, and the socket of both exists.
func checkLocalEnv(t *testing.T, f localFake, tmp string) {
	t.Helper()
	canonical, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatal(err)
	}
	env := readLines(t, f.env)
	if len(env) != 3 || !strings.HasPrefix(env[0], canonical+string(filepath.Separator)) ||
		env[1] != "5433" || env[2] != "socket" {
		t.Errorf("PGHOST, PGPORT and socket = %q, want a directory in %s, 5433, socket",
			env, canonical)
	}
}

// countTree returns the number and the total size of the regular files under dir.
func countTree(t *testing.T, dir string) (files, size int64) {
	t.Helper()
	err := filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		files++
		size += info.Size()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files, size
}

// checkLocalLayout checks the content of dir: the names in it when only is not nil,
// regular files, directories and missing paths.
func checkLocalLayout(t *testing.T, dir string, only, files, dirs, absent []string) {
	t.Helper()
	if only != nil {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		want := slices.Sorted(slices.Values(only))
		if !slices.Equal(names, want) {
			t.Errorf("content of basebackup = %q, want %q", names, want)
		}
	}
	for _, name := range files {
		if fi, err := os.Lstat(filepath.Join(dir, name)); err != nil ||
			!fi.Mode().IsRegular() {
			t.Errorf("basebackup/%s: %v, want a regular file", name, err)
		}
	}
	for _, name := range dirs {
		if fi, err := os.Lstat(filepath.Join(dir, name)); err != nil || !fi.IsDir() {
			t.Errorf("basebackup/%s: %v, want a directory", name, err)
		}
	}
	for _, name := range absent {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("basebackup/%s: %v, want it missing", name, err)
		}
	}
}
