//go:build integration && linux

package integration

// cspell:ignore datadir mariadb mysqld mysqldump mysqlx subtests xtrabackup
// cspell:ignore apparmor sbin

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/executable"
)

const (
	// mysqlStandDatabase is the database of TestMysqlStand.
	mysqlStandDatabase = "it_stand"
	// mysqlStandTables and mysqlStandRows are the tables of mysqlStandDatabase and the
	// rows of each: more than one INSERT of createDatabase.
	mysqlStandTables = 3
	mysqlStandRows   = 2500
)

// TestMysqlStand runs a server of every version of MySQL and MariaDB of the stand in
// parallel: the wrappers of the programs, the rights of the user of the copies, a
// database with rows, a dump with the program of the container restored into a clean
// database, a physical copy prepared and started as a second server, and the removal.
// The times of the slowest podman run of a new server of every version, with the pull
// of its image, go into the summary of integration.sh.
func TestMysqlStand(t *testing.T) {
	s := newMysqlStand(t)
	s.timings = &serverTimings[string]{slowest: map[string]serverTiming{}}
	summary := os.Getenv("MEGA_DOUB_IT_SUMMARY")
	keys := make([]string, 0, len(s.servers))
	for _, kind := range s.servers {
		keys = append(keys, kind.key())
	}
	// A cleanup of the test runs after its parallel subtests have ended.
	t.Cleanup(func() {
		writeSummary(t, summary, summaryLine("mysql servers", "", keys, s.timings.times()))
	})
	for _, kind := range s.servers {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			testMysqlStand(t, s, kind)
		})
	}
}

// testMysqlStand checks a server of kind, see TestMysqlStand.
func testMysqlStand(t *testing.T, s *mysqlStand, kind mysqlKind) {
	m := s.start(t, kind)
	m.createDatabase(t, mysqlStandDatabase, mysqlStandTables, mysqlStandRows)
	want := map[string]int64{}
	for i := 1; i <= mysqlStandTables; i++ {
		want[fmt.Sprintf("t%d", i)] = mysqlStandRows
	}
	if got := m.rowCounts(t, mysqlStandDatabase); !maps.Equal(got, want) {
		t.Fatalf("rows of %s = %v, want %v", mysqlStandDatabase, got, want)
	}
	testMysqlBackupUser(t, m)
	testMysqlDump(t, m, want)
	// Its Skip leaves the check of the removal below.
	t.Run("copy", func(t *testing.T) { testMysqlCopy(t, m, want) })
	m.remove(t)
	if exists, err := containerExists(s.podman, m.name); err != nil || exists {
		t.Errorf("container %s after the removal: exists %v, error %v", m.name, exists, err)
	}
}

// testMysqlBackupUser checks mysqlBackupUser of m: the login with the file of options on
// a descriptor of the wrapper and over TCP, the accounts and rights of other users,
// FLUSH TABLES WITH READ LOCK and no right to write.
func testMysqlBackupUser(t *testing.T, m *mysqlServer) {
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	cmd := m.clientCmd(ctx, m.family.client, "--defaults-extra-file=/proc/self/fd/3",
		"--socket="+m.socket, "--batch", "--skip-column-names", "--execute",
		"SELECT CURRENT_USER();")
	cmd.ExtraFiles = []*os.File{optionsFile(t, mysqlBackupUser, m.password)}
	user, err := commandOutput("login on a descriptor", cmd)
	if err != nil {
		t.Fatal(m.redact(err.Error()))
	}
	if want := mysqlBackupUser + "@localhost"; user != want {
		t.Errorf("user with the file of options = %q, want %q", user, want)
	}
	user, err = m.query(ctx, mysqlBackupUser, m.password, "", "SELECT CURRENT_USER();\n",
		"--protocol=TCP", "--host="+loopback, "--port="+mysqlPort)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(user, mysqlBackupUser+"@") {
		t.Errorf("user over TCP = %q, want %s@<host>", user, mysqlBackupUser)
	}
	if _, err := m.query(ctx, mysqlBackupUser, m.password, "",
		"SHOW CREATE USER 'root'@'localhost';\nSHOW GRANTS FOR 'root'@'localhost';\n"+
			"FLUSH TABLES WITH READ LOCK;\nUNLOCK TABLES;\n"); err != nil {
		t.Errorf("rights of %s: %v", mysqlBackupUser, err)
	}
	if _, err := m.query(ctx, mysqlBackupUser, m.password, mysqlStandDatabase,
		"INSERT INTO t1 VALUES (0, 'x');\n"); err == nil {
		t.Errorf("%s has written into %s", mysqlBackupUser, mysqlStandDatabase)
	}
}

// testMysqlDump dumps mysqlStandDatabase of m as mysqlBackupUser with the dump program
// of the container into a file of the test, restores the file into a clean database and
// compares its rows with want.
func testMysqlDump(t *testing.T, m *mysqlServer, want map[string]int64) {
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	path := filepath.Join(t.TempDir(), "dump.sql")
	file, err := os.Create(path)
	must(t, err)
	args := slices.Concat([]string{"--socket=" + m.socket, "--user=" + mysqlBackupUser,
		"--single-transaction", "--routines", "--events", "--triggers", "--skip-dump-date"},
		m.family.dumpArgs, []string{mysqlStandDatabase})
	cmd := m.clientCmd(ctx, m.family.dump, args...)
	cmd.Env = append(cmd.Env, "MYSQL_PWD="+m.password)
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = file, &stderr
	err = cmd.Run()
	must(t, file.Close())
	if err != nil {
		t.Fatalf("%s: %v: %s", m.family.dump, err, m.redact(stderr.String()))
	}
	if stderr.Len() > 0 {
		t.Logf("stderr of %s: %s", m.family.dump, m.redact(stderr.String()))
	}
	dump, err := os.ReadFile(path)
	must(t, err)
	if !bytes.Contains(dump, []byte("-- Dump completed")) {
		t.Errorf("dump of %s has no line -- Dump completed", m.family.dump)
	}
	restored := mysqlStandDatabase + "_restored"
	m.sql(t, "", "CREATE DATABASE "+mysqlIdent(restored)+";\n")
	m.sql(t, restored, string(dump))
	if got := m.rowCounts(t, restored); !maps.Equal(got, want) {
		t.Errorf("rows of the restored dump = %v, want %v", got, want)
	}
}

// testMysqlCopy makes a physical copy of m, mariadb-backup in the container of MariaDB
// or xtrabackup with the file of options on a descriptor, prepares it, stops m, starts
// a server on the copy and compares the rows of mysqlStandDatabase with want. A version
// of MySQL without an image of xtrabackup skips it.
func testMysqlCopy(t *testing.T, m *mysqlServer, want map[string]int64) {
	if !m.family.mariadb && m.xtrabackup == "" {
		t.Skipf("no image of xtrabackup for MySQL %s: no physical copy", m.version)
	}
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	target := filepath.Join(t.TempDir(), "copy")
	var program string
	var backup *exec.Cmd
	if m.family.mariadb {
		program = m.family.backup
		backup = m.clientCmd(ctx, program, "--backup", "--target-dir="+target,
			"--socket="+m.socket, "--user="+mysqlBackupUser)
		backup.Env = append(backup.Env, "MYSQL_PWD="+m.password)
	} else {
		program = "xtrabackup"
		backup = m.clientCmd(ctx, program, "--defaults-extra-file=/proc/self/fd/3",
			"--backup", "--datadir="+mysqlDataMount, "--target-dir="+target,
			"--socket="+m.socket)
		backup.ExtraFiles = []*os.File{optionsFile(t, mysqlBackupUser, m.password)}
	}
	stderr := runMysqlProgram(t, m, program+" --backup", backup)
	// xtrabackup reports a missing right of the user with [ERROR] and still exits 0.
	if !m.family.mariadb && strings.Contains(stderr, "[ERROR]") {
		t.Errorf("%s --backup of %s reports an error:\n%s", program, m.name,
			m.redact(lastLines(stderr, logLines)))
	}
	runMysqlProgram(t, m, program+" --prepare", m.clientCmd(ctx, program, "--prepare",
		"--target-dir="+target))
	m.stop(t)
	c := m.startCopy(t, target)
	if got := c.rowCounts(t, mysqlStandDatabase); !maps.Equal(got, want) {
		t.Errorf("rows of the physical copy = %v, want %v", got, want)
	}
}

// runMysqlProgram runs cmd of a program of m with its stdout dropped, stops the test at
// its failure, with what and the end of stderr without the passwords of m, and returns
// stderr.
func runMysqlProgram(t *testing.T, m *mysqlServer, what string, cmd *exec.Cmd) string {
	t.Helper()
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = io.Discard, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s of %s: %v:\n%s", what, m.name, err,
			m.redact(lastLines(stderr.String(), logLines)))
	}
	return stderr.String()
}

func Test_parseMysqlPrograms(t *testing.T) {
	type args struct {
		out string
	}
	tests := []struct {
		name    string
		args    args
		want    map[string]string
		wantErr bool
	}{
		{
			name: "two programs",
			args: args{out: "mysql=/usr/bin/mysql\nmysqldump=/usr/bin/mysqldump"},
			want: map[string]string{"mysql": "/usr/bin/mysql",
				"mysqldump": "/usr/bin/mysqldump"},
		},
		{
			name: "no programs",
			want: map[string]string{},
		},
		{
			name: "path with =",
			args: args{out: "mariadb=/opt/a=b/mariadb"},
			want: map[string]string{"mariadb": "/opt/a=b/mariadb"},
		},
		{
			name:    "relative path",
			args:    args{out: "mysql=bin/mysql"},
			wantErr: true,
		},
		{
			name:    "no path",
			args:    args{out: "mysql"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseMysqlPrograms(tt.args.out)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseMysqlPrograms() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseMysqlPrograms() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_parseMysqlCounts(t *testing.T) {
	type args struct {
		out string
	}
	tests := []struct {
		name    string
		args    args
		want    map[string]int64
		wantErr bool
	}{
		{
			name: "two tables",
			args: args{out: "t1\t2500\nt2\t0"},
			want: map[string]int64{"t1": 2500, "t2": 0},
		},
		{
			name: "table with a space",
			args: args{out: "a b\t7"},
			want: map[string]int64{"a b": 7},
		},
		{
			name: "no tables",
			want: map[string]int64{},
		},
		{
			name:    "no count",
			args:    args{out: "t1"},
			wantErr: true,
		},
		{
			name:    "count not a number",
			args:    args{out: "t1\tmany"},
			wantErr: true,
		},
		{
			name:    "repeated table",
			args:    args{out: "t1\t1\nt1\t2"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseMysqlCounts(tt.args.out)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseMysqlCounts() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseMysqlCounts() = %v, want %v", got, tt.want)
			}
		})
	}
}

// mysqlPacket returns the packet of the protocol of MySQL with the payload and the
// sequence number 0.
func mysqlPacket(payload []byte) []byte {
	n := len(payload)
	return append([]byte{byte(n), byte(n >> 8), byte(n >> 16), 0}, payload...)
}

func Test_readMysqlGreeting(t *testing.T) {
	type args struct {
		r io.Reader
	}
	tests := []struct {
		name    string
		args    args
		want    string
		wantErr bool
	}{
		{
			name: "MySQL",
			args: args{r: bytes.NewReader(mysqlPacket(
				[]byte("\x0a8.4.13\x00\x08\x00\x00\x00rest")))},
			want: "8.4.13",
		},
		{
			name: "MariaDB",
			args: args{r: bytes.NewReader(mysqlPacket(
				[]byte("\x0a5.5.5-10.11.20-MariaDB-ubu2204\x00rest")))},
			want: "5.5.5-10.11.20-MariaDB-ubu2204",
		},
		{
			name:    "error packet",
			args:    args{r: bytes.NewReader(mysqlPacket([]byte("\xff\x6a\x04Host")))},
			wantErr: true,
		},
		{
			name:    "no end of the version",
			args:    args{r: bytes.NewReader(mysqlPacket([]byte("\x0a8.4.13")))},
			wantErr: true,
		},
		{
			name:    "short packet",
			args:    args{r: bytes.NewReader([]byte{10, 0, 0, 0, 10})},
			wantErr: true,
		},
		{
			name:    "empty packet",
			args:    args{r: bytes.NewReader(mysqlPacket(nil))},
			wantErr: true,
		},
		{
			name:    "no greeting",
			args:    args{r: bytes.NewReader(nil)},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readMysqlGreeting(tt.args.r)
			if (err != nil) != tt.wantErr {
				t.Errorf("readMysqlGreeting() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("readMysqlGreeting() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_mysqlIdent(t *testing.T) {
	type args struct {
		name string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "plain",
			args: args{name: "it_stand"},
			want: "`it_stand`",
		},
		{
			name: "backtick",
			args: args{name: "a`b"},
			want: "`a``b`",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mysqlIdent(tt.args.name); got != tt.want {
				t.Errorf("mysqlIdent() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_mysqlServer_wrapPrograms(t *testing.T) {
	type fields struct {
		rootPassword string
		password     string
	}
	type args struct {
		// inspect is the body of the fake podman for podman inspect
		inspect string
	}
	tests := []struct {
		name   string
		fields fields
		args   args
	}{
		{
			name:   "environment not JSON",
			fields: fields{rootPassword: "rootSecret1", password: "userSecret2"},
			args: args{inspect: `printf '%s\n' 'WARN[0000] note' ` +
				`'["MYSQL_ROOT_PASSWORD=rootSecret1","MYSQL_PWD=userSecret2"]'`},
		},
		{
			name:   "inspect fails",
			fields: fields{rootPassword: "rootSecret1", password: "userSecret2"},
			args: args{inspect: `printf '%s\n' ` +
				`'["MYSQL_ROOT_PASSWORD=rootSecret1","MYSQL_PWD=userSecret2"]'; exit 125`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Other commands than inspect fail: the error must come from inspect.
			podman := fakeProgram(t, t.TempDir(), "podman",
				"[ \"$1\" = inspect ] || exit 1\n"+tt.args.inspect)
			m := &mysqlServer{stand: &mysqlStand{podman: podman},
				rootPassword: tt.fields.rootPassword, password: tt.fields.password}
			err := m.wrapPrograms(t.TempDir(), "c", "", nil, nil)
			if err == nil {
				t.Fatal("wrapPrograms() error = nil, want an error")
			}
			for _, secret := range []string{tt.fields.rootPassword, tt.fields.password} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("wrapPrograms() error = %q, has a password", err)
				}
			}
		})
	}
}

func Test_mysqlEnvPrefix(t *testing.T) {
	type args struct {
		// env is the environment of the caller of the wrapper besides its own
		env []string
	}
	tests := []struct {
		name string
		args args
		want []string // names that go into the container, sorted
	}{
		{
			name: "client variables",
			args: args{env: []string{"MYSQL_PWD=p", "MYSQL_HOST=h"}},
			want: []string{"MYSQL_HOST", "MYSQL_PWD"},
		},
		{
			name: "other variables that start with MYSQL",
			args: args{env: []string{"MYSQL_PWD=p", "MYSQLD_EXPORTER_PASSWORD=e",
				"MYSQLX=x"}},
			want: []string{"MYSQL_PWD"},
		},
	}
	// The fake podman prints its arguments, one per line.
	podman := fakeProgram(t, t.TempDir(), "podman", `printf '%s\n' "$@"`)
	awk := requireProgram(t, "awk")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := envWrapper{podman: podman, awk: awk, prefix: mysqlEnvPrefix}
			path := filepath.Join(t.TempDir(), "mysql")
			must(t, executable.Write(path, w.script("c", "mysql", nil)))
			cmd := exec.Command(path)
			cmd.Env = append(envWithout("MYSQL", os.Environ()), tt.args.env...)
			args := strings.Split(strings.TrimSpace(string(output(t, cmd))), "\n")
			var got []string
			for i, arg := range args {
				if arg == "--env" && i+1 < len(args) {
					got = append(got, args[i+1])
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tt.want) {
				t.Errorf("the wrapper passes %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_mysqlServer_shutdown(t *testing.T) {
	type args struct {
		// podman is the body of the fake podman
		podman string
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "clean shutdown",
			args: args{podman: `[ "$1" = stop ] || echo 0`},
		},
		{
			name:    "killed server",
			args:    args{podman: `[ "$1" = stop ] || echo 137`},
			wantErr: true,
		},
		{
			name:    "stop fails",
			args:    args{podman: `[ "$1" = inspect ] || exit 125` + "\necho 0"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podman := fakeProgram(t, t.TempDir(), "podman", tt.args.podman)
			m := &mysqlServer{stand: &mysqlStand{podman: podman}, name: "c"}
			if err := m.shutdown(); (err != nil) != tt.wantErr {
				t.Errorf("shutdown() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func Test_mysqlServer_checkSocket(t *testing.T) {
	type args struct {
		// family is the family of the server
		family *mysqlFamily
		// client is the body of the fake client program, which prints @@socket
		client string
		// podman is the body of the fake podman, which prints the label of process 1
		podman string
	}
	tests := []struct {
		name    string
		args    args
		wantErr []string // parts of the error, none for no error
	}{
		{
			name: "socket of the image of MySQL",
			args: args{family: mysqlFamilies[0], client: "echo /var/run/mysqld/mysqld.sock",
				podman: "exit 125"},
		},
		{
			name: "socket of the image of MariaDB",
			args: args{family: mysqlFamilies[1], client: "echo /run/mysqld/mysqld.sock",
				podman: "exit 125"},
		},
		{
			name: "socket of an AppArmor profile",
			args: args{family: mysqlFamilies[0], client: "echo /var/lib/mysql/mysql.sock",
				podman: `echo '/usr/sbin/mysqld (enforce)'`},
			wantErr: []string{`"/var/lib/mysql/mysql.sock"`, `"/var/run/mysqld/mysqld.sock"`,
				"AppArmor", `"/usr/sbin/mysqld (enforce)"`, "aa-status"},
		},
		{
			name: "label unknown",
			args: args{family: mysqlFamilies[1], client: "echo /var/lib/mysql/mysql.sock",
				podman: "exit 125"},
			wantErr: []string{`"/run/mysqld/mysqld.sock"`, "AppArmor", `"unknown"`,
				"aa-status"},
		},
		{
			name:    "client fails",
			args:    args{family: mysqlFamilies[0], client: "exit 1", podman: "exit 125"},
			wantErr: []string{"exit status 1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin := t.TempDir()
			// The client answers only over TCP of the loopback of the container: a
			// confined server does not listen on the socket of the image.
			fakeProgram(t, bin, tt.args.family.client, `[ "$1 $2 $3" = "--protocol=TCP `+
				`--host=`+loopback+` --port=`+mysqlPort+`" ] || exit 2`+"\n"+tt.args.client)
			podman := fakeProgram(t, t.TempDir(), "podman", tt.args.podman)
			m := &mysqlServer{stand: &mysqlStand{podman: podman},
				mysqlKind: mysqlKind{family: tt.args.family}, name: "c", bin: bin}
			err := m.checkSocket()
			if len(tt.wantErr) == 0 {
				if err != nil {
					t.Errorf("checkSocket() error = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("checkSocket() error = nil, want %q", tt.wantErr)
			}
			for _, part := range tt.wantErr {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("checkSocket() error = %q, want %q in it", err, part)
				}
			}
		})
	}
}

func Test_mysqlString(t *testing.T) {
	type args struct {
		s string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "plain",
			args: args{s: "backup"},
			want: "'backup'",
		},
		{
			name: "quote and backslash",
			args: args{s: `it's a\b`},
			want: `'it\'s a\\b'`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mysqlString(tt.args.s); got != tt.want {
				t.Errorf("mysqlString() = %v, want %v", got, tt.want)
			}
		})
	}
}
