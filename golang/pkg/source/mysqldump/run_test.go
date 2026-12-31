// cspell:ignore cret esac gtid mariadb mysqlconn mysqldump nolint

package mysqldump

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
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

// Versions that the fake clients print for SELECT VERSION().
const (
	mysqlVersion   = "9.7.4"
	mariadbVersion = "11.8.10-MariaDB-ubu2404"
)

// socketArgs are the arguments of the address of the default host, a socket.
var socketArgs = []string{"--socket=" + mysqlconn.DefaultHost, "--host=localhost",
	"--port=3306", "--protocol=SOCKET"}

// outcome is what the fake dump program does for one database: it prints stderr to its
// stderr and stdout to its stdout, runs the shell commands of tail and exits with code.
type outcome struct {
	stdout []byte
	stderr string
	tail   string
	code   int
}

// fake is the set of the fake programs in bin, the bin_dir of the source. The client
// prints server for SELECT VERSION(), else the databases in HEX, acts on its stdin by
// batchScript and exits with 9 on other arguments.
//
// The dump program writes its arguments ended with NUL to calls/<database>, so runs at
// the same time do not mix, copies descriptor 3 to work/fd3-<database> and acts by the
// outcome of the database; another one exits with 99.
//
// With barrier the dump program waits up to ten seconds for the start of a second one
// and else exits with 98, so only runs at the same time pass.
type fake struct {
	typ       string
	bin       string
	work      string
	calls     string
	server    string
	databases []string
	outcomes  map[string]outcome
	barrier   bool
	grants    []string // rows of SHOW GRANTS of the account of the source
	routines  []string // rows of mysql.procs_priv for the fixed grants
	session   string   // row of USER() of the session of the source
	partial   string   // row of partial_revokes of a MySQL server
	grantCode int      // exit code of SHOW GRANTS of the account of the source
	accounts  []string // rows of the list of the accounts, see batchScript
	batch     *outcome // answer of the client to SHOW on stdin, nil for exit 9
}

// newFake returns a fake of the type typ with new directories, the server of the family
// of typ and an account that sees every routine and trigger; the test sets its fields and
// calls write.
func newFake(t *testing.T, typ string) *fake {
	t.Helper()
	requirePrograms(t, "sh", "cat", "sleep")
	work := t.TempDir()
	server := mysqlVersion
	if typ == TypeMariaDB {
		server = mariadbVersion
	}
	calls := filepath.Join(work, "calls")
	if err := os.Mkdir(calls, 0o700); err != nil {
		t.Fatal(err)
	}
	return &fake{typ: typ, bin: t.TempDir(), work: work, calls: calls, server: server,
		grants:   []string{"GRANT SELECT, TRIGGER ON *.* TO `backup`@`%`"},
		partial:  "0",
		session:  hex.EncodeToString([]byte("backup@localhost")), // DevSkim: ignore DS162092
		outcomes: map[string]outcome{}}
}

// write writes the programs and the outputs of the dump program.
func (f *fake) write(t *testing.T) {
	t.Helper()
	list := ":"
	if len(f.databases) > 0 {
		list = "printf '%s\\n'"
		for _, name := range f.databases {
			list += " " + strings.ToUpper(hex.EncodeToString([]byte(name)))
		}
	}
	client := "for a in \"$@\"; do\n\tcase $a in\n" +
		"\t'--execute=SELECT VERSION() LIMIT 18446744073709551615') printf '%s\\n' " +
		transport.Quote(f.server) + "; exit 0 ;;\n" +
		"\t--execute=*) " + list + "; exit 0 ;;\n\tesac\ndone\n" + f.batchScript(t)
	var cases strings.Builder
	names := make([]string, 0, len(f.outcomes))
	for name := range f.outcomes {
		names = append(names, name)
	}
	slices.Sort(names)
	for i, name := range names {
		o := f.outcomes[name]
		out := filepath.Join(f.work, "out-"+strconv.Itoa(i))
		if err := os.WriteFile(out, o.stdout, 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&cases, "%s)\n\tprintf '%%s' %s >&2\n\tcat %s\n\t%s\n\texit %d\n\t;;\n",
			transport.Quote(name), transport.Quote(o.stderr), transport.Quote(out), o.tail,
			o.code)
	}
	work := transport.Quote(f.work)
	dumper := "for db in \"$@\"; do :; done\n" +
		"printf '%s\\0' \"$@\" > " + transport.Quote(f.calls) + "/\"$db\"\n" +
		"if [ -e /dev/fd/3 ]; then cat /dev/fd/3 > " + work + "/fd3-\"$db\"; fi\n" +
		f.barrierScript() + "case \"$db\" in\n" + cases.String() +
		"*)\n\texit 99\n\t;;\nesac\n"
	clientName, dumpName := "mysql", TypeMySQL
	if f.typ == TypeMariaDB {
		clientName, dumpName = "mariadb", TypeMariaDB
	}
	for name, body := range map[string]string{clientName: client, dumpName: dumper} {
		file := filepath.Join(f.bin, name)
		//nolint:gosec // the fake program must be executable
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// barrierScript returns the commands of the dump program that wait for another start,
// or nothing without barrier.
func (f *fake) barrierScript() string {
	if !f.barrier {
		return ""
	}
	dir := transport.Quote(f.work)
	return ": > " + dir + "/start-\"$db\"\n" +
		"i=0\nwhile [ \"$i\" -lt 100 ]; do\n" +
		"\tn=0\n\tfor s in " + dir + "/start-*; do\n" +
		"\t\tif [ -e \"$s\" ]; then n=$((n + 1)); fi\n\tdone\n" +
		"\tif [ \"$n\" -ge 2 ]; then break; fi\n" +
		"\tsleep 0.1\n\ti=$((i + 1))\ndone\n" +
		"if [ \"$n\" -lt 2 ]; then exit 98; fi\n"
}

// printRows returns the command of sh that prints the rows.
func printRows(rows []string) string {
	if len(rows) == 0 {
		return ":"
	}
	command := "printf '%s\\n'"
	for _, row := range rows {
		command += " " + transport.Quote(row)
	}
	return command
}

// batchScript returns the commands of the client for the statements on its stdin: it
// prints grants for SHOW GRANTS of its own account, after session and partial when asked,
// and routines for the query of mysql.procs_priv. With another SHOW it acts by batch,
// else it prints accounts. The stdout of batch goes into work/batch-out.
func (f *fake) batchScript(t *testing.T) string {
	t.Helper()
	own := "in=$(cat)\ncase $in in\n*'SHOW GRANTS;'*)\n\tcase $in in *'USER()'*) " +
		printRows([]string{f.session}) + " ;; esac\n\tcase $in in *partial_revokes*) " +
		printRows([]string{f.partial}) + " ;; esac\n\t" + printRows(f.grants) +
		"; exit " + strconv.Itoa(f.grantCode) + " ;;\n*Proc_priv*) " +
		printRows(f.routines) + "; exit 0 ;;\nesac\n"
	if f.batch == nil {
		return own + "exit 9\n"
	}
	out := filepath.Join(f.work, "batch-out")
	if err := os.WriteFile(out, f.batch.stdout, 0o600); err != nil {
		t.Fatal(err)
	}
	return own + "case $in in\n*'SHOW '*)\n\tprintf '%s' " +
		transport.Quote(f.batch.stderr) + " >&2\n\tcat " + transport.Quote(out) +
		"\n\texit " + strconv.Itoa(f.batch.code) + "\n\t;;\nesac\n" +
		printRows(f.accounts) + "\nexit 0\n"
}

// readCalls returns the arguments of the runs of the dump program sorted by the last
// one, the database; nil when it did not run.
func readCalls(t *testing.T, f *fake) [][]string {
	t.Helper()
	var calls [][]string
	for _, name := range entries(t, f.calls) {
		data, err := os.ReadFile(filepath.Join(f.calls, name))
		if err != nil {
			t.Fatal(err)
		}
		calls = append(calls, strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00"))
	}
	slices.SortFunc(calls, func(a, b []string) int {
		return strings.Compare(a[len(a)-1], b[len(b)-1])
	})
	return calls
}

// runWith runs the source of c with the fake programs in dst with ctx and returns its
// result and the records of its logger. Without globals in c the source runs with
// globals off: only the tests of _globals set it.
func runWith(ctx context.Context, t *testing.T, c Config, f *fake, dst string) (
	*source.Report, *logRecorder, error) {
	t.Helper()
	f.write(t)
	c.Type = f.typ
	c.BinDir = &f.bin
	if c.Globals == nil {
		c.Globals = ptr(false)
	}
	rec := &logRecorder{}
	rt := &source.Runtime{Log: rec.logger(), Transport: transport.NewLocal(),
		Secrets: mapResolver{passRef: testPassword}}
	got, err := newSource(c).Run(ctx, rt, dst)
	return got, rec, err
}

// sqlDump returns a complete dump of the database name with --skip-dump-date.
func sqlDump(name string) []byte {
	return []byte("-- MySQL dump 10.13\n--\n-- Host: localhost    Database: " + name +
		"\n\nCREATE TABLE t (x int);\nINSERT INTO t VALUES (1);\n\n-- Dump completed\n")
}

// emptyDump is a complete dump of a database without tables.
var emptyDump = []byte("-- MySQL dump 10.13\n--\n-- Host: localhost    Database: e\n\n" +
	"-- Dump completed\n")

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

// writeFile writes the file of a test with the content.
func writeFile(t *testing.T, file, content string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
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

// artifact returns the artifact of the file name in dst with the content.
func artifact(dst, name string, content []byte) source.Artifact {
	return source.Artifact{Path: filepath.Join(dst, name), Kind: source.KindSQL,
		Bytes: int64(len(content))}
}

// mysqlArgs and mariadbArgs are the options of mega-doub of the programs.
var (
	mysqlArgs = []string{"--single-transaction", "--routines", "--events", "--triggers",
		"--skip-dump-date", "--set-gtid-purged=OFF"}
	mariadbArgs = []string{"--single-transaction", "--routines", "--events", "--triggers",
		"--skip-dump-date"}
)

// argsOf returns the arguments that the dump program gets: the first ones, then the
// options of mega-doub of the type with --user of the session of newFake, args, -- and
// the database.
func argsOf(typ string, first, args []string, database string) []string {
	own := mysqlArgs
	if typ == TypeMariaDB {
		own = mariadbArgs
	}
	return slices.Concat(first, own, []string{"--user=backup"}, args,
		[]string{"--", database})
}

func TestSource_Run(t *testing.T) {
	alpha := sqlDump("alpha")
	system := []source.SkippedItem{
		{Name: "information_schema", Reason: dump.ReasonSystem},
		{Name: "mysql", Reason: dump.ReasonSystem},
		{Name: "performance_schema", Reason: dump.ReasonSystem},
		{Name: "sys", Reason: dump.ReasonSystem},
	}
	withPassword := append([]string{"--defaults-file=/dev/fd/3"}, socketArgs...)
	tests := []struct {
		name      string
		typ       string
		c         Config
		databases []string
		outcomes  map[string]outcome
		wantFiles map[string][]byte
		wantCalls [][]string
		wantSkip  []source.SkippedItem
		wantFd3   bool
		barrier   bool
	}{
		{
			name: "mysqldump by default",
			typ:  TypeMySQL,
			databases: []string{"alpha", "information_schema", "mysql",
				"performance_schema", "sys"},
			outcomes:  map[string]outcome{"alpha": {stdout: alpha}},
			wantFiles: map[string][]byte{"alpha.sql": alpha},
			wantCalls: [][]string{argsOf(TypeMySQL, socketArgs, nil, "alpha")},
			wantSkip:  system,
		},
		{
			name: "mariadb-dump by default",
			typ:  TypeMariaDB,
			databases: []string{"alpha", "information_schema", "mysql",
				"performance_schema", "sys"},
			outcomes:  map[string]outcome{"alpha": {stdout: alpha}},
			wantFiles: map[string][]byte{"alpha.sql": alpha},
			wantCalls: [][]string{argsOf(TypeMariaDB, socketArgs, nil, "alpha")},
			wantSkip:  system,
		},
		{
			name: "mysqldump with password and args",
			typ:  TypeMySQL,
			c: Config{Config: mysqlconn.Config{Password: passRef},
				Args: []string{"--skip-triggers", "--where", "x>1"}},
			databases: []string{"alpha"},
			outcomes:  map[string]outcome{"alpha": {stdout: alpha}},
			wantFiles: map[string][]byte{"alpha.sql": alpha},
			wantCalls: [][]string{argsOf(TypeMySQL, slices.Concat(withPassword[:1],
				[]string{"--no-login-paths"}, socketArgs),
				[]string{"--skip-triggers", "--where", "x>1"}, "alpha")},
			wantFd3: true,
		},
		{
			name:      "mariadb-dump with password",
			typ:       TypeMariaDB,
			c:         Config{Config: mysqlconn.Config{Password: passRef}},
			databases: []string{"alpha"},
			outcomes:  map[string]outcome{"alpha": {stdout: alpha}},
			wantFiles: map[string][]byte{"alpha.sql": alpha},
			wantCalls: [][]string{argsOf(TypeMariaDB, withPassword, nil, "alpha")},
			wantFd3:   true,
		},
		{
			name:      "names like an option and with space",
			typ:       TypeMySQL,
			databases: []string{"-x", "my db=1"},
			outcomes: map[string]outcome{"-x": {stdout: sqlDump("-x")},
				"my db=1": {stdout: sqlDump("my db=1")}},
			wantFiles: map[string][]byte{"-x.sql": sqlDump("-x"),
				"my%20db%3D1.sql": sqlDump("my db=1")},
			wantCalls: [][]string{argsOf(TypeMySQL, socketArgs, nil, "-x"),
				argsOf(TypeMySQL, socketArgs, nil, "my db=1")},
		},
		{
			name:      "empty database",
			typ:       TypeMariaDB,
			databases: []string{"e"},
			outcomes:  map[string]outcome{"e": {stdout: emptyDump}},
			wantFiles: map[string][]byte{"e.sql": emptyDump},
			wantCalls: [][]string{argsOf(TypeMariaDB, socketArgs, nil, "e")},
		},
		{
			name: "filter and parallel",
			typ:  TypeMySQL,
			c: Config{DatabasesInclude: []string{"app.*"},
				DatabasesExclude: []string{"app_tmp"}, Parallel: ptr(2)},
			barrier: true,
			databases: []string{"app1", "app2", "app_tmp", "information_schema", "mysql",
				"other", "performance_schema", "sys"},
			outcomes: map[string]outcome{"app1": {stdout: alpha},
				"app2": {stdout: alpha}},
			wantFiles: map[string][]byte{"app1.sql": alpha, "app2.sql": alpha},
			wantCalls: [][]string{argsOf(TypeMySQL, socketArgs, nil, "app1"),
				argsOf(TypeMySQL, socketArgs, nil, "app2")},
			wantSkip: []source.SkippedItem{
				{Name: "app_tmp", Reason: "matched by databases_exclude"},
				{Name: "information_schema", Reason: dump.ReasonSystem},
				{Name: "mysql", Reason: dump.ReasonSystem},
				{Name: "other", Reason: "not matched by databases_include"},
				{Name: "performance_schema", Reason: dump.ReasonSystem},
				{Name: "sys", Reason: dump.ReasonSystem},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t, tt.typ)
			f.databases, f.outcomes, f.barrier = tt.databases, tt.outcomes, tt.barrier
			dst := t.TempDir()
			got, _, err := runWith(context.Background(), t, tt.c, f, dst)
			if err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			var want []source.Artifact
			var size int64
			for _, name := range slices.Sorted(maps.Keys(tt.wantFiles)) {
				want = append(want, artifact(dst, name, tt.wantFiles[name]))
				size += int64(len(tt.wantFiles[name]))
				content := readFile(t, filepath.Join(dst, name))
				if content != string(tt.wantFiles[name]) {
					t.Errorf("file %s = %q, want %q", name, content, tt.wantFiles[name])
				}
			}
			gotArts := slices.Clone(got.Artifacts)
			slices.SortFunc(gotArts, func(a, b source.Artifact) int {
				return strings.Compare(a.Path, b.Path)
			})
			if !reflect.DeepEqual(gotArts, want) {
				t.Errorf("Report.Artifacts = %#v, want %#v", gotArts, want)
			}
			if !reflect.DeepEqual(got.SkippedItems, tt.wantSkip) {
				t.Errorf("Report.SkippedItems = %#v, want %#v", got.SkippedItems, tt.wantSkip)
			}
			if got.Bytes != size || got.Files != int64(len(tt.wantFiles)) {
				t.Errorf("Report.Bytes, Files = %d, %d, want %d, %d", got.Bytes, got.Files,
					size, len(tt.wantFiles))
			}
			if n := len(entries(t, dst)); n != len(tt.wantFiles) {
				t.Errorf("dst holds %v, want only %d artifacts", entries(t, dst),
					len(tt.wantFiles))
			}
			calls := readCalls(t, f)
			if !reflect.DeepEqual(calls, tt.wantCalls) {
				t.Errorf("dump runs = %q, want %q", calls, tt.wantCalls)
			}
			for _, c := range calls {
				for _, arg := range c {
					if strings.Contains(arg, testPassword) {
						t.Errorf("argument %q holds the password", arg)
					}
				}
			}
			for _, database := range tt.databases {
				fd3 := readFile(t, filepath.Join(f.work, "fd3-"+database))
				if _, dumped := tt.outcomes[database]; !dumped {
					continue
				}
				if tt.wantFd3 != strings.Contains(fd3, testPassword) {
					t.Errorf("descriptor 3 of %s = %q, want the password %v", database, fd3,
						tt.wantFd3)
				}
			}
		})
	}
}

func TestSource_Run_failedDatabase(t *testing.T) {
	alpha := sqlDump("alpha")
	tests := []struct {
		name    string
		beta    outcome
		wantErr string
		wantOut []string
	}{
		{name: "program fails", beta: outcome{stdout: []byte("-- MySQL dump\nCREATE"),
			stderr: "mysqldump: Got error: 1044\n", code: 2}, wantErr: "exit code 2",
			wantOut: []string{"mysqldump: Got error: 1044"}},
		{name: "no marker", beta: outcome{stdout: []byte("CREATE TABLE t (x int);\n"),
			stderr: "Error: Server has GTIDs disabled.\n"}, wantErr: "check tail failed",
			wantOut: []string{"Error: Server has GTIDs disabled."}},
		{name: "marker not on its own line",
			beta:    outcome{stdout: []byte("CREATE TABLE t (x int);-- Dump completed\n")},
			wantErr: "check tail failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t, TypeMySQL)
			f.databases = []string{"alpha", "beta", "gamma", "sys"}
			f.outcomes = map[string]outcome{"alpha": {stdout: alpha}, "beta": tt.beta,
				"gamma": {stdout: alpha}}
			dst := t.TempDir()
			writeFile(t, filepath.Join(dst, "beta.sql"), "old")
			got, rec, err := runWith(context.Background(), t, Config{}, f, dst)
			if err == nil || err.Error() != "1 items failed: beta" {
				t.Fatalf("Source.Run() error = %v, want 1 items failed: beta", err)
			}
			if got == nil || len(got.Artifacts) != 2 {
				t.Fatalf("Source.Run() report = %#v, want the artifacts of alpha and gamma",
					got)
			}
			wantSkip := []source.SkippedItem{{Name: "sys", Reason: dump.ReasonSystem}}
			if !reflect.DeepEqual(got.SkippedItems, wantSkip) {
				t.Errorf("Report.SkippedItems = %#v, want %#v", got.SkippedItems, wantSkip)
			}
			for name, want := range map[string]string{"alpha.sql": string(alpha),
				"beta.sql": "old", "gamma.sql": string(alpha)} {
				if got := readFile(t, filepath.Join(dst, name)); got != want {
					t.Errorf("file %s = %q, want %q", name, got, want)
				}
			}
			if names := entries(t, dst); !reflect.DeepEqual(names,
				[]string{"alpha.sql", "beta.sql", "gamma.sql"}) {
				t.Errorf("dst holds %v, want no part", names)
			}
			failed := rec.records(t, "source item failed")
			if len(failed) != 1 || failed[0]["item"] != "beta" ||
				!strings.Contains(fmt.Sprint(failed[0]["error"]), tt.wantErr) {
				t.Errorf("records source item failed = %v, want beta with %q", failed,
					tt.wantErr)
			}
			var lines []string
			for _, r := range rec.records(t, "mysql output") {
				if r["program"] != TypeMySQL {
					continue
				}
				if r["item"] != "beta" || r["stream"] != "stderr" || r["level"] != "INFO" {
					t.Errorf("record mysql output = %v, want the stderr of beta at INFO", r)
				}
				lines = append(lines, fmt.Sprint(r["line"]))
			}
			if !reflect.DeepEqual(lines, tt.wantOut) {
				t.Errorf("lines of mysql output = %q, want %q", lines, tt.wantOut)
			}
		})
	}
}

func TestSource_Run_errors(t *testing.T) {
	tests := []struct {
		name     string
		typ      string
		server   string
		noTr     bool
		c        Config
		wantErrs []string
	}{
		{name: "no transport", typ: TypeMySQL, noTr: true,
			wantErrs: []string{"mysqldump: the runtime has no transport"}},
		{name: "server of the other family", typ: TypeMySQL, server: mariadbVersion,
			wantErrs: []string{"11.8.10"}},
		{name: "server too old", typ: TypeMariaDB, server: "10.6.21-MariaDB",
			wantErrs: []string{"10.6.21"}},
		{name: "bad pattern", typ: TypeMariaDB,
			c:        Config{DatabasesInclude: []string{"("}},
			wantErrs: []string{"missing closing )"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t, tt.typ)
			f.databases = []string{"alpha"}
			f.outcomes = map[string]outcome{"alpha": {stdout: sqlDump("alpha")}}
			if tt.server != "" {
				f.server = tt.server
			}
			dst := t.TempDir()
			var err error
			if tt.noTr {
				f.write(t)
				c := tt.c
				c.Type, c.BinDir = tt.typ, &f.bin
				_, err = newSource(c).Run(context.Background(), &source.Runtime{}, dst)
			} else {
				_, _, err = runWith(context.Background(), t, tt.c, f, dst)
			}
			if err == nil {
				t.Fatal("Source.Run() error = nil, want an error")
			}
			for _, want := range tt.wantErrs {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Source.Run() error = %v, want it to hold %q", err, want)
				}
			}
			if calls := readCalls(t, f); calls != nil {
				t.Errorf("dump runs = %q, want none", calls)
			}
			if names := entries(t, dst); len(names) != 0 {
				t.Errorf("dst holds %v, want nothing", names)
			}
		})
	}
}

func TestSource_Run_canceled(t *testing.T) {
	f := newFake(t, TypeMariaDB)
	f.databases = []string{"alpha"}
	f.outcomes = map[string]outcome{"alpha": {stdout: []byte("-- MariaDB dump\n"),
		tail: "exec sleep 30"}}
	dst := t.TempDir()
	writeFile(t, filepath.Join(dst, "alpha.sql"), "old")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(f.calls, "alpha")); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	start := time.Now()
	_, rec, err := runWith(ctx, t, Config{}, f, dst)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Source.Run() error = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Errorf("Source.Run() took %v, want it to stop at the cancellation", elapsed)
	}
	if failed := rec.records(t, "source item failed"); len(failed) != 0 {
		t.Errorf("records source item failed = %v, want none", failed)
	}
	if got := readFile(t, filepath.Join(dst, "alpha.sql")); got != "old" {
		t.Errorf("file alpha.sql = %q, want the previous one", got)
	}
}

func TestSource_argv(t *testing.T) {
	tests := []struct {
		name     string
		c        Config
		database string
		want     []string
	}{
		{name: "mysqldump", c: Config{Args: []string{"--no-data"}}, database: "app",
			want: []string{"--single-transaction", "--routines", "--events", "--triggers",
				"--skip-dump-date", "--set-gtid-purged=OFF", "--no-data", "--", "app"}},
		{name: "mariadb-dump", c: Config{SourceBase: config.SourceBase{Type: TypeMariaDB}},
			database: "-x", want: []string{"--single-transaction", "--routines", "--events",
				"--triggers", "--skip-dump-date", "--", "-x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := newSource(tt.c).argv(tt.database); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Source.argv() = %q, want %q", got, tt.want)
			}
		})
	}
}
