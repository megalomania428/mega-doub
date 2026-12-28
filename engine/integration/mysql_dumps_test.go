//go:build integration && linux

package integration

// cspell:ignore duplicacy keygen mariadb mysqldump sshd streamlocal tcpip
// cspell:ignore ёж

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

// TestMysqlDumps backs up the databases of every version with every client, run_on and
// transport in one revision, loads the restored dumps into a new server and runs the
// steps with failures.
func TestMysqlDumps(t *testing.T) {
	s := newMysqlStand(t)
	bin := megaDoubBinary(t)
	sshd := startSSHD(t, sshdProgram(t), requireProgram(t, "ssh-keygen"))
	for _, kind := range s.servers {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			newMysqlDumpsScenario(t, s, kind, sshd, bin).run(t)
		})
	}
}

// run runs the steps of the scenario in order, each a subtest; a failed step ends the
// scenario.
func (s *mysqlDumpsScenario) run(t *testing.T) {
	t.Helper()
	s.sources = s.matrix()
	for _, src := range s.sources {
		if src.target != mysqlDumpsLoop {
			continue
		}
		programs := s.server.bin
		if src.runOn == mysqlconn.RunOnLocal {
			programs = s.server.localBin
		}
		mysqlDumpsSpy(t, src.bin, programs)
	}
	s.use(t, s.sources...)
	steps := []struct {
		name string
		step func(t *testing.T)
	}{
		{name: "init", step: func(t *testing.T) { s.wait(t, s.start(t, "init"), 0) }},
		{name: "r1/backup", step: s.backupFirst},
		{name: "r1/verify", step: s.verifyFirst},
		{name: "r1/restore", step: s.restoreFirst},
		{name: "r2/repeat", step: s.repeat},
		{name: "gone", step: s.dropDuringBackup},
		{name: "limited", step: s.backupLimited},
		{name: "cut", step: s.verifyCut},
	}
	for _, st := range steps {
		if !t.Run(st.name, st.step) {
			return
		}
	}
}

// matrix returns a source for every client, run_on and transport. TCP is for the programs
// mysql of the target here and for local-driver of loop, the socket for the others, so
// each transport has both kinds of the address.
func (s *mysqlDumpsScenario) matrix() []mysqlDumpsSource {
	var sources []mysqlDumpsSource
	for _, target := range []string{mysqlDumpsHere, mysqlDumpsLoop} {
		for _, runOn := range []string{mysqlconn.RunOnTarget, mysqlconn.RunOnLocal} {
			for _, client := range []string{mysqlconn.ClientMysql, mysqlconn.ClientDriver} {
				src := s.source(runOn+"-"+client, strconv.Itoa(mysqlClosedPort),
					mysqlBackupUser, mysqlDumpsPasswordVar)
				src.target, src.runOn, src.client = target, runOn, client
				if runOn == mysqlconn.RunOnLocal {
					src.bin = s.server.localBin
				}
				if target == mysqlDumpsLoop {
					src.bin = filepath.Join(s.spies, src.id)
				}
				tcp := client == mysqlconn.ClientMysql
				if target == mysqlDumpsLoop {
					tcp = client == mysqlconn.ClientDriver && runOn == mysqlconn.RunOnLocal
				}
				if tcp {
					src.host, src.port = loopback, strconv.Itoa(s.server.port)
					if runOn == mysqlconn.RunOnTarget {
						src.port = mysqlPort
					}
				}
				sources = append(sources, src)
			}
		}
	}
	return sources
}

// files returns the sorted names of the files of a source with the dumps of both
// databases, and with _globals.sql when globals.
func (s *mysqlDumpsScenario) files(t *testing.T, globals bool) []string {
	t.Helper()
	names := []string{artifactName(t, mysqlDumpsMain, ".sql"),
		artifactName(t, mysqlDumpsRows, ".sql")}
	if globals {
		names = append(names, "_globals.sql")
	}
	slices.Sort(names)
	return names
}

// wantFailed wants the records source item failed of recs to be one of item of src, or
// none for "".
func wantFailed(t *testing.T, recs records, src mysqlDumpsSource, item string) {
	t.Helper()
	want := 0
	if item != "" {
		want = 1
		if len(recs.find("source item failed", src.match(item))) != 1 {
			t.Errorf("no single record source item failed of %q", item)
		}
	}
	if failed := recs.find("source item failed", nil); len(failed) != want {
		t.Errorf("records source item failed: %v, want %d", failed, want)
	}
	if failed := recs.find("source failed", nil); len(failed) != want {
		t.Errorf("records source failed: %v, want %d", failed, want)
	}
}

// backupFirst makes revision 1 and checks the records, the files and the equal dumps of
// all sources, the channels of ssh and the calls of the programs.
func (s *mysqlDumpsScenario) backupFirst(t *testing.T) {
	recs, rev := s.backup(t, 0)
	if rev != 1 {
		t.Fatalf("backup created the revision %d, want 1", rev)
	}
	s.sums[1] = mongoDumpsSums(t, s.copyDir)
	wantFailed(t, recs, mysqlDumpsSource{}, "")
	names := s.files(t, true)
	first := map[string]string{}
	for i, src := range s.sources {
		for _, item := range []string{dump.GlobalsItem, mysqlDumpsMain, mysqlDumpsRows} {
			wantRecord(t, recs, "source item completed", src.match(item))
		}
		skipped := map[string]string{mysqlDumpsSkip: "matched by databases_exclude"}
		for _, system := range []string{"information_schema", "performance_schema",
			"mysql", "sys"} {
			skipped[system] = dump.ReasonSystem
		}
		for item, reason := range skipped {
			fields := src.match(item)
			fields["reason"] = reason
			wantRecord(t, recs, "source item skipped", fields)
		}
		dir := src.dir(s.copyDir)
		if got := dirNames(t, dir); !slices.Equal(got, names) {
			t.Errorf("files of %s = %q, want %q", dir, got, names)
			continue
		}
		for _, name := range names {
			data, err := os.ReadFile(filepath.Join(dir, name))
			must(t, err)
			text := mysqlDumpsText(string(data))
			if i == 0 {
				first[name] = text
			} else if text != first[name] {
				t.Errorf("%s of %s differs from the one of %s at %s", name, dir,
					s.sources[0].dir(s.copyDir), mysqlGlobalsDiff(text, first[name]))
			}
		}
	}
	s.checkChannels(t)
	s.checkCalls(t)
}

// checkCalls wants the programs of every source of mysqlDumpsLoop on the side of its
// run_on, those of run_on: local with the address of the tunnel.
func (s *mysqlDumpsScenario) checkCalls(t *testing.T) {
	t.Helper()
	for _, src := range s.sources {
		if src.target != mysqlDumpsLoop {
			continue
		}
		data, err := os.ReadFile(src.bin + ".log")
		must(t, err)
		for _, problem := range mysqlDumpsCallProblems(parseCalls(string(data)), src.runOn,
			s.server.family.dump, s.server.socket, s.server.port) {
			t.Errorf("source %s: %s", src.id, problem)
		}
	}
}

// checkChannels wants at least the channels of the sources of mysqlDumpsLoop in the log
// of sshd, to the socket and to the port of the server.
func (s *mysqlDumpsScenario) checkChannels(t *testing.T) {
	t.Helper()
	log, err := os.ReadFile(s.sshd.log)
	must(t, err)
	port := strings.Replace(net.JoinHostPort(loopback, strconv.Itoa(s.server.port)), ":",
		" port ", 1)
	problems := slices.Concat(
		channelProblems(string(log), streamlocalRequest, s.server.socket, 9),
		channelProblems(string(log), tcpipRequest, port, 5))
	for _, problem := range problems {
		t.Error(problem)
	}
}

// verifyFirst verifies the whole revision 1 and wants every dump and every _globals.sql
// checked in the report.
func (s *mysqlDumpsScenario) verifyFirst(t *testing.T) {
	file := filepath.Join(t.TempDir(), "report.json")
	recs := s.wait(t, s.start(t, "verify --revision 1 --bytes=-1 --report "+file), 0)
	wantRecord(t, recs, "verify completed", nil)
	data, err := os.ReadFile(file)
	must(t, err)
	var report struct {
		Artifacts []struct {
			Path   string `json:"path"`
			Kind   string `json:"kind"`
			Result string `json:"result"`
		} `json:"artifacts"`
	}
	must(t, json.Unmarshal(data, &report))
	got, want := map[string]string{}, map[string]string{}
	for _, a := range report.Artifacts {
		got[a.Path] = a.Kind + " " + a.Result
	}
	for _, src := range s.sources {
		for _, name := range s.files(t, true) {
			kind := "mysql-plain"
			if name == "_globals.sql" {
				kind = "mysql-globals"
			}
			want[filepath.Join(src.target, src.id, name)] = kind + " ok"
		}
	}
	diffSums(t, "report of verify", got, want)
}

// restoreFirst restores revision 1 and loads the dumps of a source of every transport
// into a new server.
func (s *mysqlDumpsScenario) restoreFirst(t *testing.T) {
	root := s.restoreRevision(t, 1)
	restored := s.stand.start(t, s.server.mysqlKind)
	for _, src := range []mysqlDumpsSource{s.sources[0], s.sources[len(s.sources)-1]} {
		t.Run(src.target, func(t *testing.T) {
			s.load(t, restored, src.dir(root))
			s.compare(t, restored)
		})
	}
}

// load loads the dumps of dir into m, _globals.sql after the databases, whose objects
// its grants need. The databases and the accounts of a previous load go first.
func (s *mysqlDumpsScenario) load(t *testing.T, m *mysqlServer, dir string) {
	t.Helper()
	const names = "SET NAMES utf8mb4;\n"
	databases := []string{mysqlDumpsMain, mysqlDumpsRows}
	for _, db := range databases {
		m.sql(t, "", names+"DROP DATABASE IF EXISTS "+mysqlIdent(db)+";\n")
	}
	m.sql(t, "", "DROP USER IF EXISTS 'it_def'@'%', "+mysqlString(mysqlDumpsApp)+
		"@'%';\n")
	for _, db := range databases {
		data, err := os.ReadFile(filepath.Join(dir, artifactName(t, db, ".sql")))
		must(t, err)
		m.sql(t, "", names+"CREATE DATABASE "+mysqlIdent(db)+";\nUSE "+mysqlIdent(db)+
			";\n"+string(data))
	}
	globals, err := os.ReadFile(filepath.Join(dir, "_globals.sql"))
	must(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	if _, err := m.query(ctx, "root", m.rootPassword, "", string(globals)); err != nil {
		// The message of the server may quote a row with the hash of a password.
		head := regexp.MustCompile(`ERROR \d+ \(\w+\)( at line \d+)?`)
		t.Fatalf("load of _globals.sql: %q", head.FindString(err.Error()))
	}
	if m.family.mariadb {
		// GRANT of MariaDB replaces the passwords of the accounts of m with those of the
		// source.
		m.rootPassword, m.password = s.server.rootPassword, s.server.password
	}
	m.sql(t, "", "FLUSH PRIVILEGES;\n")
}

// compare compares the restored server m with the source: the rows, the objects and the
// grants, and what mysqlDumpsApp may do.
func (s *mysqlDumpsScenario) compare(t *testing.T, m *mysqlServer) {
	t.Helper()
	want := s.server.rowCounts(t, mysqlDumpsRows)
	if len(want) != 3 {
		t.Fatalf("tables of %s in the source = %v, want 3", mysqlDumpsRows, want)
	}
	if got := m.rowCounts(t, mysqlDumpsRows); !maps.Equal(got, want) {
		t.Errorf("rows of %s = %v, want %v", mysqlDumpsRows, got, want)
	}
	state := mysqlDumpsState()
	if got, want := m.sql(t, "", state), s.server.sql(t, "", state); got != want {
		t.Errorf("the state of the restored server differs at %s of its output",
			mysqlGlobalsDiff(got, want))
	}
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	out, err := m.query(ctx, mysqlDumpsApp, mysqlDumpsAppPassword, "",
		"SET NAMES utf8mb4;\nSELECT COUNT(*) FROM "+mysqlIdent(mysqlDumpsMain)+
			".types;\nSELECT COUNT(*) FROM "+mysqlIdent(mysqlDumpsRows)+".t0;\nCALL "+
			mysqlIdent(mysqlDumpsRows)+".p();\n")
	must(t, err)
	if out != "2\n0\n1500" {
		t.Errorf("rows and the call of %s = %q, want 2, 0 and 1500", mysqlDumpsApp, out)
	}
	if _, err := m.query(ctx, mysqlDumpsApp, mysqlDumpsAppPassword, "",
		"SELECT COUNT(*) FROM "+mysqlIdent(mysqlDumpsRows)+".t1;\n"); err == nil {
		t.Errorf("%s reads %s.t1 without a grant", mysqlDumpsApp, mysqlDumpsRows)
	}
}

// repeat makes revision 2 without changes of the data and wants the same files in the
// copy directory and in the restored revision.
func (s *mysqlDumpsScenario) repeat(t *testing.T) {
	recs, rev := s.backup(t, 0)
	if rev != 2 {
		t.Fatalf("backup created the revision %d, want 2", rev)
	}
	wantFailed(t, recs, mysqlDumpsSource{}, "")
	s.sums[2] = mongoDumpsSums(t, s.copyDir)
	diffSums(t, "copy after r2", s.sums[2], s.sums[1])
	diffSums(t, "restore of r2", mongoDumpsSums(t, s.restoreRevision(t, rev)), s.sums[1])
}

// dropDuringBackup backs up with a program of the dumps that drops mysqlDumpsGone right
// before its dump: the database is in the list of the source, its dump fails with the
// exit code 1 and the others are there.
func (s *mysqlDumpsScenario) dropDuringBackup(t *testing.T) {
	m := s.server
	m.createDatabase(t, mysqlDumpsGone, 1, 3)
	account := mysqlString(mysqlDumpsDrop) + "@" + mysqlString("%")
	m.sql(t, "", "CREATE USER "+account+" IDENTIFIED BY "+
		mysqlString(mysqlDumpsDropPassword)+";\nGRANT DROP ON "+
		mysqlIdent(mysqlDumpsGone)+".* TO "+account+";\n")
	src := s.source("gone", strconv.Itoa(mysqlClosedPort), mysqlBackupUser,
		mysqlDumpsPasswordVar)
	// The driver needs no client program next to the program of the dumps.
	src.client = mysqlconn.ClientDriver
	src.bin = t.TempDir()
	// Descriptor 3 has the option file of the dump.
	fakeProgram(t, src.bin, m.family.dump, `for database; do :; done
if [ "${database}" = `+shellQuote(mysqlDumpsGone)+` ]; then
	MYSQL_PWD=`+shellQuote(mysqlDumpsDropPassword)+` \
		`+shellQuote(filepath.Join(m.bin, m.family.client))+` \
		`+shellQuote("--socket="+m.socket)+` --user=`+mysqlDumpsDrop+` \
		-e `+shellQuote("DROP DATABASE "+mysqlDumpsGone)+` </dev/null 3<&- || exit
fi
exec `+shellQuote(filepath.Join(m.bin, m.family.dump))+` "$@"`)
	s.use(t, src)
	recs, _ := s.backup(t, 1)
	wantFailed(t, recs, src, mysqlDumpsGone)
	failed := src.match("")
	failed["error"] = "1 items failed: " + mysqlDumpsGone
	wantRecord(t, recs, "source failed", failed)
	if !slices.ContainsFunc(recs.find("mysql output", src.match(mysqlDumpsGone)),
		func(fields map[string]any) bool {
			line, _ := fields["line"].(string)
			return strings.Contains(line, "Unknown database")
		}) {
		t.Errorf("no record mysql output of %s with an unknown database", mysqlDumpsGone)
	}
	for _, item := range []string{dump.GlobalsItem, mysqlDumpsMain, mysqlDumpsRows} {
		wantRecord(t, recs, "source item completed", src.match(item))
	}
	names := s.files(t, true)
	if got := dirNames(t, src.dir(s.copyDir)); !slices.Equal(got, names) {
		t.Errorf("files of the source = %q, want %q", got, names)
	}
}

// backupLimited backs up as mysqlDumpsLimited: only _globals fails, and with
// globals: false nothing does and the file that mysqlBackupUser left in between goes
// away. The dumps equal those of the first source in r1.
func (s *mysqlDumpsScenario) backupLimited(t *testing.T) {
	s.server.sql(t, "", mysqlDumpsLimitedGrants(s.server.family.mariadb))
	src := s.source("limited", strconv.Itoa(mysqlClosedPort), mysqlDumpsLimited,
		mysqlDumpsLimitedPasswordVar)
	for _, tt := range []struct {
		user     string
		password string
		globals  bool
		code     int
		failed   string
		file     bool // _globals.sql is there after the backup
	}{
		{user: mysqlDumpsLimited, password: mysqlDumpsLimitedPasswordVar, globals: true,
			code: 1, failed: dump.GlobalsItem},
		{user: mysqlBackupUser, password: mysqlDumpsPasswordVar, globals: true, file: true},
		{user: mysqlDumpsLimited, password: mysqlDumpsLimitedPasswordVar},
	} {
		src.user, src.password, src.globals = tt.user, tt.password, tt.globals
		s.use(t, src)
		recs, _ := s.backup(t, tt.code)
		wantFailed(t, recs, src, tt.failed)
		for _, db := range []string{mysqlDumpsMain, mysqlDumpsRows} {
			wantRecord(t, recs, "source item completed", src.match(db))
		}
		dir := src.dir(s.copyDir)
		names := s.files(t, tt.file)
		if got := dirNames(t, dir); !slices.Equal(got, names) {
			t.Errorf("%s, globals: %t: files of the source = %q, want %q", tt.user,
				tt.globals, got, names)
		}
		for _, db := range []string{mysqlDumpsMain, mysqlDumpsRows} {
			name := artifactName(t, db, ".sql")
			data, err := os.ReadFile(filepath.Join(dir, name))
			must(t, err)
			first, err := os.ReadFile(filepath.Join(s.sources[0].dir(s.copyDir), name))
			must(t, err)
			got, want := mysqlDumpsText(string(data)), mysqlDumpsText(string(first))
			if got != want {
				t.Errorf("%s, globals: %t: the dump of %q differs from the one of r1 at %s",
					tt.user, tt.globals, db, mysqlGlobalsDiff(got, want))
			}
		}
	}
}

// verifyCut cuts a dump in the copy directory, backs the directory up without running
// the sources and wants verify to fail this dump only and to leave no directory.
func (s *mysqlDumpsScenario) verifyCut(t *testing.T) {
	src := s.sources[0]
	name := artifactName(t, mysqlDumpsRows, ".sql")
	file := filepath.Join(src.dir(s.copyDir), name)
	info, err := os.Stat(file)
	must(t, err)
	must(t, os.Truncate(file, info.Size()/2))
	s.use(t)
	s.backup(t, 0)
	s.use(t, s.sources...)
	recs := s.wait(t, s.start(t, "verify --bytes=-1"), 6)
	wantRecord(t, recs, "verify failed", nil)
	wantRecord(t, recs, "artifact failed", map[string]string{"kind": "mysql-plain",
		"path": filepath.Join(src.target, src.id, name)})
	if failed := recs.find("artifact failed", nil); len(failed) != 1 {
		t.Errorf("records artifact failed: %v, want one", failed)
	}
	left, err := filepath.Glob(filepath.Join(s.base.restoreDir, ".verify-*"))
	must(t, err)
	if len(left) > 0 {
		t.Errorf("directories of the test restore are left: %v", left)
	}
}

// TestMysqlDumpsFamily runs both types against a server of the other family: both clients
// fail the source by the version of the server, and the right types are backed up.
func TestMysqlDumpsFamily(t *testing.T) {
	const database = "it_family"
	s := newMysqlStand(t)
	bin := megaDoubBinary(t)
	var servers []*mysqlServer
	var env, secrets []string
	variable := func(m *mysqlServer) string {
		return project.EnvPrefix + "IT_FAMILY_PASSWORD_" + strings.ToUpper(m.family.name)
	}
	for _, family := range mysqlFamilies {
		// Every family has a version: an empty list fails newMysqlStand.
		i := slices.IndexFunc(s.servers, func(k mysqlKind) bool {
			return k.family == family
		})
		m := s.start(t, s.servers[i])
		m.createDatabase(t, database, 1, 3)
		servers = append(servers, m)
		env = append(env, variable(m)+"="+m.password)
		secrets = append(secrets, m.rootPassword, m.password)
	}
	source := func(program, server *mysqlServer, client string) mysqlDumpsSource {
		return mysqlDumpsSource{target: mysqlDumpsHere,
			id:  program.family.name + "-" + server.family.name + "-" + client,
			typ: program.family.dump, bin: program.bin, host: server.socket,
			port: strconv.Itoa(mysqlClosedPort), user: mysqlBackupUser,
			password: variable(server), runOn: mysqlconn.RunOnTarget, client: client,
			globals: true}
	}
	var right, wrong []mysqlDumpsSource
	errors := map[string]string{} // by the ID of the source
	for i, m := range servers {
		other := servers[1-i]
		version, _, _ := strings.Cut(other.sql(t, "", "SELECT VERSION();\n"), "-")
		right = append(right, source(m, m, mysqlconn.ClientMysql))
		for _, client := range []string{mysqlconn.ClientMysql, mysqlconn.ClientDriver} {
			src := source(m, other, client)
			wrong = append(wrong, src)
			errors[src.id] = other.family.name + " server version " + version +
				" is not supported: " + m.family.name + " is required"
		}
	}
	sc := newMegaScenario(t, "family", bin, duplicacyCLI{}, env, secrets)
	sc.configure(t, mysqlDumpsTargets(nil, slices.Concat(right, wrong)))
	sc.wait(t, sc.start(t, "init"), 0)
	recs, _ := sc.finishBackup(t, sc.start(t, "backup"), 1)
	for _, src := range right {
		wantRecord(t, recs, "source completed", src.match(""))
		wantRecord(t, recs, "source item completed", src.match(database))
	}
	for _, src := range wrong {
		failed := recs.find("source failed", src.match(""))
		if len(failed) != 1 {
			t.Errorf("records source failed of %s: %v, want one", src.id, failed)
			continue
		}
		text, _ := failed[0]["error"].(string)
		if text != errors[src.id] {
			t.Errorf("error of %s = %q, want %q", src.id, text, errors[src.id])
		}
		files, err := filepath.Glob(filepath.Join(src.dir(sc.copyDir), "*"))
		must(t, err)
		if len(files) > 0 {
			t.Errorf("files of %s: %q, want none", src.id, files)
		}
	}
}

func Test_mysqlDumpsSource_match(t *testing.T) {
	type args struct {
		item string
	}
	tests := []struct {
		name string
		s    mysqlDumpsSource
		args args
		want map[string]string
	}{
		{name: "source", s: mysqlDumpsSource{target: "here", id: "a"},
			want: map[string]string{"target": "here", "source": "a"}},
		{name: "item", s: mysqlDumpsSource{target: "loop", id: "b"},
			args: args{item: "it_rows"},
			want: map[string]string{"target": "loop", "source": "b", "item": "it_rows"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.s.match(tt.args.item); !maps.Equal(got, tt.want) {
				t.Errorf("mysqlDumpsSource.match() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_mysqlDumpsText(t *testing.T) {
	type args struct {
		dump string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "empty"},
		{name: "address", args: args{dump: "-- MySQL dump\n--\n" +
			"-- Host: localhost    Database: a\n-- ---\nSELECT 1;\n"},
			want: "-- MySQL dump\n--\n-- ---\nSELECT 1;\n"},
		{name: "no line end", args: args{dump: "SELECT 1;\n-- Dump completed"},
			want: "SELECT 1;\n-- Dump completed"},
		{name: "address in a row", args: args{dump: "INSERT '-- Host: a';\n"},
			want: "INSERT '-- Host: a';\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mysqlDumpsText(tt.args.dump); got != tt.want {
				t.Errorf("mysqlDumpsText() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_mysqlDumpsLimitedGrants(t *testing.T) {
	type args struct {
		mariadb bool
	}
	const databases = "SET NAMES utf8mb4;\n" +
		"CREATE USER 'it_limited'@'%' IDENTIFIED BY 'it-limited-pass-2';\n" +
		"GRANT SELECT, SHOW VIEW, TRIGGER, EVENT ON `it dump ёж`.* TO 'it_limited'@'%';\n" +
		"GRANT SELECT, SHOW VIEW, TRIGGER, EVENT ON `it_rows`.* TO 'it_limited'@'%';\n" +
		"GRANT PROCESS ON *.* TO 'it_limited'@'%';\n"
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "mysql",
			want: databases + "GRANT SHOW_ROUTINE ON *.* TO 'it_limited'@'%';\n"},
		{name: "mariadb", args: args{mariadb: true},
			want: databases + "GRANT SELECT ON mysql.proc TO 'it_limited'@'%';\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mysqlDumpsLimitedGrants(tt.args.mariadb); got != tt.want {
				t.Errorf("mysqlDumpsLimitedGrants() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_mysqlDumpsTargets(t *testing.T) {
	type args struct {
		ssh     *sshServer
		sources []mysqlDumpsSource
	}
	here := mysqlDumpsSource{target: mysqlDumpsHere, id: "a", typ: "mysqldump", bin: "/b",
		host: "/s", port: "1", user: "u", password: "P", runOn: "target", client: "driver",
		globals: true}
	loop := here
	loop.target, loop.id, loop.globals = mysqlDumpsLoop, "b", false
	fields := "        type: mysqldump\n        bin_dir: \"/b\"\n        host: \"/s\"\n" +
		"        port: 1\n        user: \"u\"\n        password: \"env:P\"\n" +
		"        run_on: target\n        client: driver\n" +
		"        databases_exclude: [\"it_skip\"]\n        globals: "
	hereYAML := "  - name: here\n    transport: local\n    sources:\n      - id: a\n" +
		fields + "true\n"
	loopYAML := "  - name: loop\n    transport: ssh\n    host: \"127.0.0.1\"\n" +
		"    port: 22\n    user: \"me\"\n    auth: ['key']\n    key: \"file:/k\"\n" +
		"    known_hosts: \"/h\"\n    sources:\n      - id: b\n" + fields + "false\n"
	ssh := &sshServer{port: 22, user: "me", clientKey: "/k", knownHosts: "/h"}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "no sources", args: args{ssh: ssh}},
		{name: "local without ssh", args: args{sources: []mysqlDumpsSource{here}},
			want: "targets:\n" + hereYAML},
		{name: "both in the order of the targets",
			args: args{ssh: ssh, sources: []mysqlDumpsSource{loop, here}},
			want: "targets:\n" + hereYAML + loopYAML},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mysqlDumpsTargets(tt.args.ssh, tt.args.sources); got != tt.want {
				t.Errorf("mysqlDumpsTargets() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_mysqlDumpsScenario_matrix(t *testing.T) {
	server := &mysqlServer{mysqlKind: mysqlKind{family: mysqlFamilies[0]}, bin: "/b",
		localBin: "/l", socket: "/s", port: 33000}
	tests := []struct {
		name string
		s    *mysqlDumpsScenario
		want []string // target, run_on, client, host, port and bin_dir of a source
	}{
		{name: "all", s: &mysqlDumpsScenario{server: server, spies: "/w"}, want: []string{
			"here target mysql 127.0.0.1 3306 /b",
			"here target driver /s 1 /b",
			"here local mysql 127.0.0.1 33000 /l",
			"here local driver /s 1 /l",
			"loop target mysql /s 1 /w/target-mysql",
			"loop target driver /s 1 /w/target-driver",
			"loop local mysql /s 1 /w/local-mysql",
			"loop local driver 127.0.0.1 33000 /w/local-driver",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, src := range tt.s.matrix() {
				got = append(got, strings.Join([]string{src.target, src.runOn, src.client,
					src.host, src.port, src.bin}, " "))
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("mysqlDumpsScenario.matrix() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_mysqlDumpsCallProblems(t *testing.T) {
	type args struct {
		calls  []dumpsCall
		runOn  string
		dumper string
		socket string
		port   int
	}
	local := func(calls ...dumpsCall) args {
		return args{calls: calls, runOn: "local", dumper: "mysqldump", socket: "/s",
			port: 33000}
	}
	target := func(calls ...dumpsCall) args {
		a := local(calls...)
		a.runOn = "target"
		return a
	}
	call := func(ssh, args string) dumpsCall {
		return dumpsCall{program: "mysqldump", ssh: ssh, args: args}
	}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{name: "target over ssh", args: target(call("a", "--socket=/s"))},
		{name: "target on the host", args: target(call("", "--socket=/s")),
			want: []string{"mysqldump without SSH_CONNECTION"}},
		{name: "target without calls", args: target(),
			want: []string{"no call of mysqldump"}},
		{name: "local through the tunnel", args: local(call("", "--version"),
			call("", "--socket=/t/s --port=1"), call("", "--host=127.0.0.1 --port=40000"))},
		{name: "local over ssh", args: local(call("a", "--version")),
			want: []string{`mysqldump over ssh "a"`}},
		{name: "local to the socket", args: local(call("", "--socket=/s --port=1")),
			want: []string{"mysqldump with the address of the server"}},
		{name: "local to the port", args: local(call("", "--host=127.0.0.1 --port=33000")),
			want: []string{"mysqldump with the address of the server"}},
		{name: "local without an address", args: local(call("", "--user=a")),
			want: []string{"mysqldump without an address"}},
		{name: "local without the dumper",
			args: local(dumpsCall{program: "mysql", args: "--version"}),
			want: []string{"no call of mysqldump"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mysqlDumpsCallProblems(tt.args.calls, tt.args.runOn, tt.args.dumper,
				tt.args.socket, tt.args.port)
			if !slices.Equal(got, tt.want) {
				t.Errorf("mysqlDumpsCallProblems() = %q, want %q", got, tt.want)
			}
		})
	}
}
