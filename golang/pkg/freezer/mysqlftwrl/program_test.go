// cspell:ignore binlog esac ftwrl gtid mariadb mysqld mysqlconn mysqlftwrl

package mysqlftwrl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// programPasswordVar is the variable of the password of the tests of the program.
const programPasswordVar = "FTWRL_TEST_PROGRAM_PASSWORD"

// versionQueryLine is the line of the query of the version of the session.
const versionQueryLine = "SELECT VERSION() LIMIT 18446744073709551615;"

// The answers of the fake program in the tests.
const (
	mysqlVersionAnswer = `printf 'VERSION()\n8.4.13\n'`
	mysqlStatusAnswer  = `printf 'File\tPosition\tBinlog_Do_DB\tBinlog_Ignore_DB\t` +
		`Executed_Gtid_Set\nbinlog.000003\t157\t\t\t` +
		`3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5,\\n` +
		`5a2b7c10-71ca-11e1-9e33-c80aa9429562:1-3\n'`
	lockWaitAnswer = `printf 'ERROR 1205 (HY000) at line 5: Lock wait timeout ` +
		`exceeded; try restarting transaction\n' >&2; exit 1`
)

// requireProgramSh skips the test without the programs of the fake program in PATH; in
// GitHub Actions the test fails instead.
func requireProgramSh(t *testing.T) {
	t.Helper()
	for _, name := range []string{"sh", "cat"} {
		if _, err := exec.LookPath(name); err != nil {
			if os.Getenv("GITHUB_ACTIONS") == "true" {
				t.Fatalf("%s is not in PATH: %v", name, err)
			}
			t.Skipf("%s is not in PATH: %v", name, err)
		}
	}
}

// pipeRecorder is the transport of the tests of the program: it records the commands of
// Pipe and runs them on the local transport.
type pipeRecorder struct {
	transport.Transport
	mu   sync.Mutex
	cmds []transport.Cmd
}

// Pipe records cmd and starts it.
func (r *pipeRecorder) Pipe(ctx context.Context,
	cmd transport.Cmd) (io.ReadWriteCloser, func() error, error) {
	r.mu.Lock()
	r.cmds = append(r.cmds, cmd)
	r.mu.Unlock()
	return r.Transport.Pipe(ctx, cmd)
}

// recorded returns the recorded commands.
func (r *pipeRecorder) recorded() []transport.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.cmds)
}

// fakeProgram writes the program name into a new directory and returns the directory.
// The program writes its arguments to the file args and, with --defaults-file first,
// the option file to the file defaults. It writes every line of stdin to the file stdin,
// gathers the lines of a statement in $q, and at the query of the marker runs answer,
// prints the marker twice and starts the next statement. It ends at the end of stdin.
func fakeProgram(t *testing.T, name, answer string) string {
	t.Helper()
	dir := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
dir='%s'
case "$1" in
--defaults-file=*) cat "${1#--defaults-file=}" > "$dir/defaults" ;;
esac
printf '%%s\n' "$@" > "$dir/args"
q=''
while IFS= read -r line; do
	printf '%%s\n' "$line" >> "$dir/stdin"
	case "$line" in
	"SELECT '"*"' AS '"*"';")
		m=${line#"SELECT '"}
		m=${m%%%%"' AS '"*}
		%s
		printf '%%s\n%%s\n' "$m" "$m"
		q=''
		;;
	*)
		q="$q$line
"
		;;
	esac
done
`, dir, answer)
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// programAnswers are the sh commands of fakeProgram that answer the statements.
type programAnswers struct {
	version string
	lock    string
	status  string
	gtid    string
	unlock  string
}

// code returns the answer of fakeProgram.
func (a programAnswers) code() string {
	return fmt.Sprintf(`case "$q" in
		*'SELECT VERSION()'*) %s ;;
		*'FLUSH TABLES WITH READ LOCK;'*) %s ;;
		*'SHOW BIN'*) %s ;;
		*'gtid_binlog_pos'*) %s ;;
		*'UNLOCK TABLES;'*) %s ;;
		esac`, a.version, a.lock, a.status, a.gtid, a.unlock)
}

// programLines returns the lines of stdin of the program of binDir with the queries of
// the marker replaced by <marker>; every marker must be the same.
func programLines(t *testing.T, binDir string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(binDir, "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	marker := ""
	for i, line := range lines {
		rest, ok := strings.CutPrefix(line, "SELECT '")
		if !ok {
			continue
		}
		m, _, _ := strings.Cut(rest, "'")
		if marker == "" {
			marker = m
		}
		if m != marker || line != "SELECT '"+m+"' AS '"+m+"';" {
			t.Errorf("query of the marker %q, want the one of the marker %q", line, marker)
		}
		lines[i] = "<marker>"
	}
	return lines
}

// programFreezer builds the freezer of the client mysql with flavor and binDir, the
// transport tr and the resolver of the password variable.
func programFreezer(t *testing.T, flavor mysqlconn.Family, binDir, password string,
	tr transport.Transport) *freezer {
	t.Helper()
	cfg := Config{FreezerBase: config.FreezerBase{Provider: Provider},
		Config: mysqlconn.Config{BinDir: &binDir, Password: secret.Ref(password)},
		Flavor: &flavor}
	f, err := build(hook.WithFreezerConfig(cfg), hook.WithFreezerDir(t.TempDir()),
		hook.WithFreezerTransport(tr),
		hook.WithFreezerResolver(secret.New(secret.VaultOptions{})),
		hook.WithFreezerLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatalf("build() error = %v", err)
	}
	return f.(*freezer)
}

// readStatusFile returns the result file of dir as status and whether it exists.
func readStatusFile(t *testing.T, dir string) (status, bool) {
	t.Helper()
	text, ok := statusText(t, dir)
	if !ok {
		return status{}, false
	}
	var st status
	if err := yaml.Load([]byte(text), &st); err != nil {
		t.Fatalf("load %s %q: %v", statusName, text, err)
	}
	return st, true
}

// waitProgramEnd waits until the fake program of binDir, which wrote its pid to the file
// pid, has ended: its process is a zombie or gone. Without /proc it skips the test.
func waitProgramEnd(t *testing.T, binDir string) {
	t.Helper()
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skipf("no /proc: %v", err)
	}
	pid, err := os.ReadFile(filepath.Join(binDir, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	stat := filepath.Join("/proc", strings.TrimSpace(string(pid)), "stat")
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		data, err := os.ReadFile(stat)
		if err != nil {
			return
		}
		// The state follows the name of the program in parentheses.
		text := string(data)
		rest := text[strings.LastIndexByte(text, ')')+1:]
		if strings.HasPrefix(rest, " Z") || strings.HasPrefix(rest, " X") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the fake program %s did not end in 5s", strings.TrimSpace(string(pid)))
}

func Test_freezer_program(t *testing.T) {
	requireProgramSh(t)
	mysqlOK := programAnswers{version: mysqlVersionAnswer, status: mysqlStatusAnswer}
	mysqlStatus := status{Binlog: "on", File: "binlog.000003", Position: 157,
		GTID: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5," +
			"5a2b7c10-71ca-11e1-9e33-c80aa9429562:1-3"}
	start := []string{"<marker>", versionQueryLine, "<marker>", setQuery + ";", "<marker>",
		lockQuery + ";", "<marker>"}
	mysqlThaw := []string{mysqlStatusQuery + ";", "<marker>", unlockQuery + ";", "<marker>"}
	withAnswer := func(a programAnswers, change func(*programAnswers)) programAnswers {
		change(&a)
		return a
	}
	tests := []struct {
		name       string
		flavor     mysqlconn.Family
		answers    programAnswers
		wantFreeze string // the prefix of the error of Freeze, "" for none
		wantNumber uint16 // the number of the server error of Freeze, 0 for none
		wantThaw   string // the part of the error of Thaw, "" for none
		want       status
		wantLines  []string
		ends       bool // Thaw starts after the end of the program
	}{
		{name: "mysql", flavor: mysqlconn.FamilyMySQL, answers: mysqlOK, want: mysqlStatus,
			wantLines: slices.Concat(start, mysqlThaw)},
		{name: "mariadb", flavor: mysqlconn.FamilyMariaDB,
			answers: programAnswers{version: `printf 'VERSION()\n11.8.10-MariaDB\n'`,
				status: `printf 'File\tPosition\tBinlog_Do_DB\tBinlog_Ignore_DB\n` +
					`mysql-bin.000002\t1042\t\t\n'`,
				gtid: `printf 'gtid\n0-1-8\n'`},
			want: status{Binlog: "on", File: "mysql-bin.000002", Position: 1042,
				GTID: "0-1-8"},
			wantLines: slices.Concat(start, []string{mariadbStatusQuery + ";", "<marker>",
				mariadbGTIDQuery + ";", "<marker>", unlockQuery + ";", "<marker>"})},
		{name: "binlog off", flavor: mysqlconn.FamilyMySQL,
			answers: withAnswer(mysqlOK, func(a *programAnswers) { a.status = "" }),
			want:    status{Binlog: "off"}, wantLines: slices.Concat(start, mysqlThaw)},
		{name: "lock wait timeout", flavor: mysqlconn.FamilyMySQL,
			answers: withAnswer(mysqlOK, func(a *programAnswers) {
				a.lock = lockWaitAnswer
			}),
			wantFreeze: "take global read lock: lock_wait_timeout of 1m0s exceeded: ",
			wantNumber: lockWaitTimeoutError, wantLines: start},
		{name: "other server error", flavor: mysqlconn.FamilyMySQL,
			answers: withAnswer(mysqlOK, func(a *programAnswers) {
				a.lock = `printf 'ERROR 1227 (42000) at line 5: Access denied\n' >&2; exit 1`
			}),
			wantFreeze: "take global read lock: ", wantNumber: 1227, wantLines: start},
		{name: "program dies in the window", flavor: mysqlconn.FamilyMySQL,
			answers: withAnswer(mysqlOK, func(a *programAnswers) {
				a.status = `printf 'ERROR 2013 (HY000) at line 7: Lost connection\n' >&2; exit 1`
			}),
			wantThaw:  "global read lock was lost before thaw",
			wantLines: slices.Concat(start, mysqlThaw[:2])},
		{name: "program ends before thaw", flavor: mysqlconn.FamilyMySQL,
			answers: withAnswer(mysqlOK, func(a *programAnswers) {
				a.lock = `printf '%s\n' $$ > "$dir/pid"; printf '%s\n%s\n' "$m" "$m"; ` +
					`kill -KILL $$`
			}),
			ends: true, wantThaw: "global read lock was lost before thaw",
			wantLines: start},
		{name: "server of another family", flavor: mysqlconn.FamilyMySQL,
			answers: withAnswer(mysqlOK, func(a *programAnswers) {
				a.version = `printf 'VERSION()\n11.8.10-MariaDB\n'`
			}),
			wantFreeze: "mariadb server version 11.8.10 is not supported: mysql is required",
			wantLines:  start[:3]},
		{name: "old server", flavor: mysqlconn.FamilyMySQL,
			answers: withAnswer(mysqlOK, func(a *programAnswers) {
				a.version = `printf 'VERSION()\n8.0.36\n'`
			}),
			wantFreeze: "mysql server version 8.0.36 is not supported: 8.4 or newer is " +
				"required", wantLines: start[:3]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := "mysql"
			if tt.flavor == mysqlconn.FamilyMariaDB {
				program = "mariadb"
			}
			binDir := fakeProgram(t, program, tt.answers.code())
			f := programFreezer(t, tt.flavor, binDir, "", transport.NewLocal())
			err := f.Freeze(context.Background())
			var me *mysql.MySQLError
			switch {
			case tt.wantFreeze == "" && err != nil:
				t.Fatalf("freezer.Freeze() error = %v", err)
			case tt.wantFreeze != "" && (err == nil ||
				!strings.HasPrefix(err.Error(), tt.wantFreeze)):
				t.Fatalf("freezer.Freeze() error = %v, want prefix %q", err, tt.wantFreeze)
			case tt.wantNumber != 0 && (!errors.As(err, &me) || me.Number != tt.wantNumber):
				t.Errorf("freezer.Freeze() error = %v, want the server error %d in it", err,
					tt.wantNumber)
			}
			if tt.wantFreeze == "" {
				if tt.ends {
					waitProgramEnd(t, binDir)
				}
				err = f.Thaw(context.Background())
				switch {
				case tt.wantThaw == "" && err != nil:
					t.Fatalf("freezer.Thaw() error = %v", err)
				case tt.wantThaw != "" && (err == nil ||
					!strings.Contains(err.Error(), tt.wantThaw)):
					t.Fatalf("freezer.Thaw() error = %v, want %q in it", err, tt.wantThaw)
				}
				if again := f.Thaw(context.Background()); !errors.Is(again, err) {
					t.Errorf("repeated freezer.Thaw() = %v, want the first result %v", again,
						err)
				}
			}
			got, ok := readStatusFile(t, f.dir)
			switch {
			case tt.wantFreeze != "" || tt.wantThaw != "":
				if ok {
					t.Errorf("%s exists after the failure", statusName)
				}
			case !ok:
				t.Errorf("%s does not exist after freezer.Thaw()", statusName)
			case got != tt.want:
				t.Errorf("%s = %+v, want %+v", statusName, got, tt.want)
			}
			if lines := programLines(t, binDir); !slices.Equal(lines, tt.wantLines) {
				t.Errorf("stdin of %s = %q, want %q", program, lines, tt.wantLines)
			}
		})
	}
}

func Test_freezer_programPassword(t *testing.T) {
	requireProgramSh(t)
	t.Setenv(programPasswordVar, `p"w\x`)
	tests := []struct {
		name     string
		flavor   mysqlconn.Family
		program  string
		wantArgs []string // the first arguments of the program
	}{
		{name: "mysql", flavor: mysqlconn.FamilyMySQL, program: "mysql",
			wantArgs: []string{"--defaults-file=/dev/fd/3", "--no-login-paths"}},
		{name: "mariadb", flavor: mysqlconn.FamilyMariaDB, program: "mariadb",
			wantArgs: []string{"--defaults-file=/dev/fd/3", "--socket=/var/run/mysqld/" +
				"mysqld.sock"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			version := mysqlVersionAnswer
			if tt.flavor == mysqlconn.FamilyMariaDB {
				version = `printf 'VERSION()\n11.8.10-MariaDB\n'`
			}
			binDir := fakeProgram(t, tt.program, programAnswers{version: version}.code())
			tr := &pipeRecorder{Transport: transport.NewLocal()}
			f := programFreezer(t, tt.flavor, binDir, "env:"+programPasswordVar, tr)
			if err := f.Freeze(context.Background()); err != nil {
				t.Fatalf("freezer.Freeze() error = %v", err)
			}
			if err := f.Thaw(context.Background()); err != nil {
				t.Fatalf("freezer.Thaw() error = %v", err)
			}
			cmds := tr.recorded()
			if len(cmds) != 1 || cmds[0].Path != "sh" || cmds[0].Stdin != nil {
				t.Fatalf("commands of Pipe = %+v, want one sh without Stdin", cmds)
			}
			defaults, err := os.ReadFile(filepath.Join(binDir, "defaults"))
			if err != nil {
				t.Fatal(err)
			}
			if want := "[client]\npassword=\"p\\\"w\\\\x\"\n"; string(defaults) != want {
				t.Errorf("option file of %s = %q, want %q", tt.program, defaults, want)
			}
			args, err := os.ReadFile(filepath.Join(binDir, "args"))
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(string(args), "\n")
			if len(got) < len(tt.wantArgs) || !slices.Equal(got[:len(tt.wantArgs)],
				tt.wantArgs) {
				t.Errorf("arguments of %s = %q, want them to start with %q", tt.program,
					got, tt.wantArgs)
			}
			// The options of the option files must not change the output or the end of a
			// statement.
			for _, arg := range []string{"--column-names", "--skip-raw", "--delimiter=;"} {
				if !slices.Contains(got, arg) {
					t.Errorf("arguments of %s = %q, want %s in them", tt.program, got, arg)
				}
			}
			if lines := programLines(t, binDir); len(lines) == 0 || lines[0] != "<marker>" {
				t.Errorf("stdin of %s = %q, want the password line not in it", tt.program,
					lines)
			}
		})
	}
}
