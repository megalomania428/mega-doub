// cspell:ignore cret esac mariadb mbstream mysqlconn nolint tmpfs xbstream xtrabackup

package xtrabackup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
	"github.com/megalomania428/mega-doub/pkg/xbstream"
)

// testPassword is the password that the resolver of the tests gives to passRef.
const (
	testPassword = "s3cret pass=word"
	passRef      = secret.Ref("test:pw")
)

// mapResolver resolves the test references from the map.
type mapResolver map[secret.Ref]string

func (m mapResolver) Resolve(_ context.Context, ref secret.Ref) (secret.Value, error) {
	value, ok := m[ref]
	if !ok {
		return secret.Value{}, errors.New("unknown reference")
	}
	return secret.NewValue(value), nil
}

// Versions of the fake servers for SELECT VERSION() and of the fake programs for
// --version, and the last lines of stderr of a complete copy.
const (
	mysqlServer    = "9.7.4"
	mariadbServer  = "11.8.10-MariaDB-ubu2404"
	mysqlProgram   = "xtrabackup version 9.7.1-rc1 based on MySQL server 9.7.1 Linux"
	mariadbProgram = "mariadb-backup based on MariaDB server 11.8.10-MariaDB debian"
	mysqlDone      = "2026-12-26T10:00:00 0 [Note] [MY-011825] [Xtrabackup] completed OK!\n"
	mariadbDone    = "[00] 2026-12-26 10:00:00 " + lockMark + "\n" +
		"[00] 2026-12-26 10:00:00 completed OK!\n"
)

// Streams of the fake programs: the samples of the package xbstream.
const (
	perconaSample = "../../xbstream/testdata/percona-8.4.stream"
	mariadbSample = "../../xbstream/testdata/mariadb-11.8.stream"
)

// socketArgs are the arguments of the address of the default host, a socket, without
// --protocol.
var socketArgs = []string{"--socket=" + mysqlconn.DefaultHost, "--host=localhost",
	"--port=3306"}

// skipOrFail skips the test for the reason, or fails it in GitHub Actions, where every
// test runs.
func skipOrFail(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}

// requirePrograms skips or fails the test without one of the programs in PATH.
func requirePrograms(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			skipOrFail(t, fmt.Sprintf("%s is not in PATH: %v", name, err))
		}
	}
}

// requireShm skips or fails the test when /dev/shm is not a writable tmpfs, which the
// option file of the password needs.
func requireShm(t *testing.T) {
	t.Helper()
	out, err := exec.Command("stat", "-f", "-c", "%T", "/dev/shm").Output()
	if err != nil || strings.TrimSpace(string(out)) != "tmpfs" {
		skipOrFail(t, fmt.Sprintf("/dev/shm is not a tmpfs: %q, %v", out, err))
	}
}

// fake is the set of the fake programs in bin, the bin_dir of the source. The client
// prints server for SELECT VERSION() and exits with 9 on other arguments. The program
// prints version to stderr for --version; otherwise it writes its arguments ended with
// NUL to work/args, its descriptor 3 to work/fd3 and its target to work/fd3link, the
// directory of --target-dir without /target to work/scratch and touches work/made when
// that directory exists. Then it prints stderr to its stderr and stream to its stdout,
// runs the shell commands of tail and exits with code.
type fake struct {
	typ     string
	bin     string
	work    string
	server  string
	version string
	stream  []byte
	stderr  string
	tail    string
	code    int
}

// newFake returns a fake of the type typ with new directories, the versions of the
// family of typ and a complete copy of its sample stream.
func newFake(t *testing.T, typ string) *fake {
	t.Helper()
	requirePrograms(t, "sh", "cat", "readlink", "sleep", "stat", "mktemp")
	f := &fake{typ: typ, bin: t.TempDir(), work: t.TempDir(), server: mysqlServer,
		version: mysqlProgram, stderr: mysqlDone}
	sample := perconaSample
	if typ == TypeMariaDB {
		f.server, f.version, f.stderr, sample = mariadbServer, mariadbProgram, mariadbDone,
			mariadbSample
	}
	var err error
	if f.stream, err = os.ReadFile(sample); err != nil {
		t.Fatal(err)
	}
	return f
}

// write writes the programs and the stream of the fake.
func (f *fake) write(t *testing.T) {
	t.Helper()
	out := filepath.Join(f.work, "stream")
	if err := os.WriteFile(out, f.stream, 0o600); err != nil {
		t.Fatal(err)
	}
	w := transport.Quote(f.work)
	client := "for a in \"$@\"; do\n\tcase $a in\n" +
		"\t'--execute=SELECT VERSION() LIMIT 18446744073709551615') printf '%s\\n' " +
		transport.Quote(f.server) + "; exit 0 ;;\n\tesac\ndone\nexit 9\n"
	program := "for a in \"$@\"; do\n\tcase $a in\n\t--version) printf '%s\\n' " +
		transport.Quote(f.version) + " >&2; exit 0 ;;\n\tesac\ndone\n" +
		"printf '%s\\0' \"$@\" > " + w + "/args\n" +
		"if [ -e /dev/fd/3 ]; then cat /dev/fd/3 > " + w + "/fd3; readlink /proc/self/fd/3 > " +
		w + "/fd3link; fi\n" +
		"for a in \"$@\"; do\n\tcase $a in\n\t--target-dir=*) d=${a#--target-dir=}; " +
		"d=${d%/target}; printf '%s' \"$d\" > " + w + "/scratch; " +
		"if [ -d \"$d\" ]; then : > " + w + "/made; fi ;;\n\tesac\ndone\n" +
		"printf '%s' " + transport.Quote(f.stderr) + " >&2\n" +
		"cat " + transport.Quote(out) + "\n" + f.tail + "\nexit " + strconv.Itoa(f.code) + "\n"
	clientName := "mysql"
	if f.typ == TypeMariaDB {
		clientName = "mariadb"
	}
	for name, body := range map[string]string{clientName: client, f.typ: program} {
		//nolint:gosec // the fake program must be executable
		if err := os.WriteFile(filepath.Join(f.bin, name), []byte("#!/bin/sh\n"+body),
			0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// runWith runs the source of c with the fake programs in dst with ctx.
func runWith(ctx context.Context, t *testing.T, c Config, f *fake, dst string) (
	*source.Report, error) {
	t.Helper()
	f.write(t)
	c.Type = f.typ
	c.BinDir = &f.bin
	rt := &source.Runtime{Transport: transport.NewLocal(),
		Secrets: mapResolver{passRef: testPassword}}
	return newSource(c).Run(ctx, rt, dst)
}

// scratchDir points TMPDIR to a new directory for the scratch directories of the wrapper
// and returns it.
func scratchDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	return dir
}

// readFile returns the content of the file, "<absent>" when it does not exist.
func readFile(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return "<absent>"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// entries returns the sorted names in dir.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(list))
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

// readArgs returns the arguments of the copy run of the fake program, nil without it.
func readArgs(t *testing.T, f *fake) []string {
	t.Helper()
	data := readFile(t, filepath.Join(f.work, "args"))
	if data == "<absent>" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(data, "\x00"), "\x00")
}

// formatOf returns the dialect of the stream of the type typ.
func formatOf(typ string) xbstream.Format {
	if typ == TypeMariaDB {
		return xbstream.MariaDB
	}
	return xbstream.Percona
}

func TestSource_Run(t *testing.T) {
	errLines := []string{"2026-12-26T10:00:00 0 [ERROR] [MY-011825] [Xtrabackup] failed " +
		"to execute query 'SELECT * FROM performance_schema.replication_group_members'",
		"2026-12-26T10:00:01 0 [ERROR] [MY-011825] [Xtrabackup] second error"}
	defaults := filepath.Join(t.TempDir(), "my.cnf")
	if err := os.WriteFile(defaults, []byte("[client]\nuser=backup\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name         string
		typ          string
		c            Config
		stderr       string   // stderr of the fake, the default with ""
		wantArgs     []string // arguments of the program before --target-dir
		wantScratch  bool     // the last argument is --target-dir of a scratch directory
		wantFD3      string   // descriptor 3 of the program, "" without it
		wantWarnings []string
	}{
		{name: "xtrabackup file with password", typ: TypeMySQL,
			c: Config{Config: mysqlconn.Config{User: ptr("backup"), Password: passRef}},
			wantArgs: append(append([]string{"--defaults-file=/dev/fd/3",
				"--no-login-paths"}, socketArgs...), "--user=backup", "--backup",
				"--stream=xbstream", "--parallel=1"),
			wantScratch: true,
			wantFD3:     "[client]\npassword=\"" + testPassword + "\"\n"},
		{name: "mariadb-backup unpack with args", typ: TypeMariaDB,
			c: Config{Unpack: ptr(true), Parallel: ptr(3), Args: []string{"--throttle=9"}},
			wantArgs: append(append([]string{}, socketArgs...), "--protocol=SOCKET",
				"--backup", "--stream=mbstream", "--parallel=3", "--throttle=9")},
		{name: "mariadb-backup password with defaults_file", typ: TypeMariaDB,
			c: Config{Config: mysqlconn.Config{Password: passRef, DefaultsFile: &defaults}},
			wantArgs: append(append([]string{"--defaults-file=/dev/fd/3"}, socketArgs...),
				"--protocol=SOCKET", "--backup", "--stream=mbstream", "--parallel=1"),
			wantFD3: "!include " + defaults + "\n[client]\npassword=\"" + testPassword + "\"\n"},
		{name: "xtrabackup tcp with errors of a complete copy", typ: TypeMySQL,
			c: Config{Config: mysqlconn.Config{Host: ptr("db.example.com"),
				Port: ptr(3307)}},
			stderr: errLines[0] + "\n" + errLines[1] + "\n" + mysqlDone,
			wantArgs: []string{"--host=db.example.com", "--port=3307", "--backup",
				"--stream=xbstream", "--parallel=1"},
			wantScratch:  true,
			wantWarnings: []string{"xtrabackup: " + errLines[0], "xtrabackup: " + errLines[1]}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.wantFD3 != "" {
				requireShm(t)
			}
			scratch := scratchDir(t)
			f := newFake(t, tt.typ)
			if tt.stderr != "" {
				f.stderr = tt.stderr
			}
			dst := t.TempDir()
			got, err := runWith(context.Background(), t, tt.c, f, dst)
			if err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			args := readArgs(t, f)
			if tt.wantScratch {
				last := ""
				if len(args) > 0 {
					last, args = args[len(args)-1], args[:len(args)-1]
				}
				if !strings.HasPrefix(last, "--target-dir=") {
					t.Errorf("last argument = %q, want --target-dir=", last)
				}
				if readFile(t, filepath.Join(f.work, "made")) == "<absent>" {
					t.Error("the scratch directory did not exist during the run")
				}
				dir := readFile(t, filepath.Join(f.work, "scratch"))
				if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("scratch directory %q after the run: %v", dir, err)
				}
			}
			if !reflect.DeepEqual(args, tt.wantArgs) {
				t.Errorf("arguments = %q, want %q", args, tt.wantArgs)
			}
			fd3 := readFile(t, filepath.Join(f.work, "fd3"))
			if tt.wantFD3 == "" {
				tt.wantFD3 = "<absent>"
			}
			if fd3 != tt.wantFD3 {
				t.Errorf("descriptor 3 = %q, want %q", fd3, tt.wantFD3)
			}
			if tt.wantFD3 != "<absent>" {
				link := strings.TrimSpace(readFile(t, filepath.Join(f.work, "fd3link")))
				prefix := "/dev/shm/" + project.Name + "-defaults."
				if !strings.HasPrefix(link, prefix) || !strings.HasSuffix(link, " (deleted)") {
					t.Errorf("target of descriptor 3 = %q, want %s… (deleted)", link, prefix)
				}
			}
			if names := entries(t, scratch); len(names) != 0 {
				t.Errorf("TMPDIR holds %q, want nothing", names)
			}
			checkArtifact(t, tt.typ, tt.c.Unpack != nil && *tt.c.Unpack, f, dst, got)
			if len(got.Warnings) != len(tt.wantWarnings) ||
				len(got.Warnings) > 0 && !reflect.DeepEqual(got.Warnings, tt.wantWarnings) {
				t.Errorf("Report.Warnings = %q, want %q", got.Warnings, tt.wantWarnings)
			}
		})
	}
}

// checkArtifact checks the report and the only artifact in dst: the stream of f in the
// file of the type typ or, with unpack, its files in the directory backup.
func checkArtifact(t *testing.T, typ string, unpack bool, f *fake, dst string,
	got *source.Report) {
	t.Helper()
	want, err := xbstream.Verify(context.Background(), bytes.NewReader(f.stream),
		xbstream.WithFormat(formatOf(typ)))
	if err != nil {
		t.Fatal(err)
	}
	name, kind, files := "backup.xbstream", source.KindStream, int64(1)
	if typ == TypeMariaDB {
		name = "backup.mbstream"
	}
	if unpack {
		name, kind, files = "backup", source.KindTree, want.Files
	}
	if names := entries(t, dst); !reflect.DeepEqual(names, []string{name}) {
		t.Errorf("dst holds %q, want %q", names, name)
	}
	if len(got.Artifacts) != 1 || got.Artifacts[0].Path != filepath.Join(dst, name) ||
		got.Artifacts[0].Kind != kind || got.Files != files ||
		got.Bytes != got.Artifacts[0].Bytes {
		t.Errorf("Report = %+v, want one %s artifact %s with %d files", got, kind, name,
			files)
	}
	if !unpack && readFile(t, filepath.Join(dst, name)) != string(f.stream) {
		t.Errorf("%s is not the stream of the program", name)
	}
}

func TestSource_Run_errors(t *testing.T) {
	tests := []struct {
		name     string
		typ      string
		c        Config
		noTr     bool
		change   func(f *fake)
		wantRun  bool // the program ran the copy
		wantExit bool // the error is *transport.ExitError
		wantErrs []string
	}{
		{name: "no transport", typ: TypeMySQL, noTr: true,
			wantErrs: []string{"xtrabackup: the runtime has no transport"}},
		{name: "target_dir without state directory", typ: TypeMySQL,
			c:        Config{Mode: ptr(ModeTargetDir)},
			wantErrs: []string{"xtrabackup: the runtime has no state directory"}},
		{name: "server of the other family", typ: TypeMySQL,
			change:   func(f *fake) { f.server = mariadbServer },
			wantErrs: []string{"11.8.10"}},
		{name: "older series of xtrabackup", typ: TypeMySQL,
			change: func(f *fake) {
				f.version = "xtrabackup version 8.4.0-8 based on MySQL server 8.4.0 Linux"
			},
			wantErrs: []string{"xtrabackup version 8.4.0 does not match mysql server " +
				"version 9.7.4: the same series 9.7 is required"}},
		{name: "other series of mariadb-backup", typ: TypeMariaDB,
			change: func(f *fake) {
				f.version = "mariadb-backup based on MariaDB server 11.4.14-MariaDB debian"
			},
			wantErrs: []string{"mariadb-backup version 11.4.14 does not match"}},
		{name: "no version", typ: TypeMySQL,
			change:   func(f *fake) { f.version = "something else" },
			wantErrs: []string{"no version of xtrabackup in output of xtrabackup --version"}},
		{name: "no completed OK", typ: TypeMariaDB,
			change:   func(f *fake) { f.stderr = "[00] streaming\n" },
			wantRun:  true,
			wantErrs: []string{"mariadb-backup did not report completed OK!"}},
		{name: "exit code", typ: TypeMySQL,
			change:   func(f *fake) { f.code, f.stderr = 1, "failed\n" },
			wantRun:  true,
			wantExit: true},
		{name: "broken stream", typ: TypeMySQL,
			change:   func(f *fake) { f.stream = f.stream[:len(f.stream)/2] },
			wantRun:  true,
			wantErrs: []string{"backup.xbstream"}},
		{name: "broken stream to unpack", typ: TypeMariaDB, c: Config{Unpack: ptr(true)},
			change:   func(f *fake) { f.stream = f.stream[:len(f.stream)/2] },
			wantRun:  true,
			wantErrs: []string{"backup: xbstream"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scratch := scratchDir(t)
			f := newFake(t, tt.typ)
			if tt.change != nil {
				tt.change(f)
			}
			dst := t.TempDir()
			previous := "backup.xbstream"
			if tt.typ == TypeMariaDB {
				previous = "backup.mbstream"
			}
			if err := os.WriteFile(filepath.Join(dst, previous), []byte("previous\n"),
				0o600); err != nil {
				t.Fatal(err)
			}
			var err error
			if tt.noTr {
				f.write(t)
				c := tt.c
				c.Type, c.BinDir = tt.typ, &f.bin
				_, err = newSource(c).Run(context.Background(), &source.Runtime{}, dst)
			} else {
				_, err = runWith(context.Background(), t, tt.c, f, dst)
			}
			if err == nil {
				t.Fatal("Source.Run() error = nil, want an error")
			}
			for _, want := range tt.wantErrs {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Source.Run() error = %v, want it to hold %q", err, want)
				}
			}
			var exit *transport.ExitError
			if errors.As(err, &exit) != tt.wantExit {
				t.Errorf("Source.Run() error = %v, want *transport.ExitError %v", err,
					tt.wantExit)
			}
			if ran := readArgs(t, f) != nil; ran != tt.wantRun {
				t.Errorf("copy run = %v, want %v", ran, tt.wantRun)
			}
			if names := entries(t, dst); !reflect.DeepEqual(names, []string{previous}) {
				t.Errorf("dst holds %q, want %q", names, previous)
			}
			if got := readFile(t, filepath.Join(dst, previous)); got != "previous\n" {
				t.Errorf("%s = %q, want the previous artifact", previous, got)
			}
			if names := entries(t, scratch); len(names) != 0 {
				t.Errorf("TMPDIR holds %q, want nothing", names)
			}
		})
	}
}

func TestSource_Run_swap(t *testing.T) {
	scratchDir(t)
	dst := t.TempDir()
	steps := []struct {
		name   string
		typ    string
		unpack bool
		before []string // names created in dst before the step: files, a directory for .old
		want   string
	}{
		{name: "xtrabackup file", typ: TypeMySQL, want: "backup.xbstream"},
		{name: "xtrabackup unpack", typ: TypeMySQL, unpack: true,
			before: []string{"backup.mbstream.part", ".backup.mbstream.old"},
			want:   "backup"},
		{name: "mariadb-backup file", typ: TypeMariaDB, want: "backup.mbstream"},
	}
	for _, step := range steps {
		for _, name := range step.before {
			path := filepath.Join(dst, name)
			var err error
			if strings.HasSuffix(name, ".old") {
				err = os.Mkdir(path, 0o700)
			} else {
				err = os.WriteFile(path, []byte("left\n"), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		f := newFake(t, step.typ)
		got, err := runWith(context.Background(), t, Config{Unpack: ptr(step.unpack)}, f,
			dst)
		if err != nil {
			t.Fatalf("%s: Source.Run() error = %v", step.name, err)
		}
		if names := entries(t, dst); !reflect.DeepEqual(names, []string{step.want}) {
			t.Errorf("%s: dst holds %q, want %q", step.name, names, step.want)
		}
		if len(got.Warnings) != 0 {
			t.Errorf("%s: Report.Warnings = %q, want none", step.name, got.Warnings)
		}
	}
}

func TestSource_Run_cancel(t *testing.T) {
	tests := []struct {
		name string
		typ  string
	}{
		{name: "xtrabackup with password", typ: TypeMySQL},
		{name: "mariadb-backup with password", typ: TypeMariaDB},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireShm(t)
			scratch := scratchDir(t)
			f := newFake(t, tt.typ)
			started := filepath.Join(f.work, "started")
			f.stream = f.stream[:len(f.stream)/2]
			f.tail = ": > " + transport.Quote(started) + "\nwhile :; do sleep 0.1; done"
			dst := t.TempDir()
			previous := filepath.Join(dst, "backup.xbstream")
			if tt.typ == TypeMariaDB {
				previous = filepath.Join(dst, "backup.mbstream")
			}
			if err := os.WriteFile(previous, []byte("previous\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) {
					if _, err := os.Stat(started); err == nil {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				cancel()
			}()
			_, err := runWith(ctx, t, Config{Config: mysqlconn.Config{Password: passRef}},
				f, dst)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Source.Run() error = %v, want context.Canceled", err)
			}
			if readFile(t, started) == "<absent>" {
				t.Fatal("the program did not start the copy before the cancellation")
			}
			if names := entries(t, dst); !reflect.DeepEqual(names,
				[]string{filepath.Base(previous)}) {
				t.Errorf("dst holds %q, want %q", names, filepath.Base(previous))
			}
			if got := readFile(t, previous); got != "previous\n" {
				t.Errorf("%s = %q, want the previous artifact", previous, got)
			}
			if names := entries(t, scratch); len(names) != 0 {
				t.Errorf("TMPDIR holds %q, want nothing", names)
			}
		})
	}
}
