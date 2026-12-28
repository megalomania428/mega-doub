//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore doub duplicacy mariadb mysqldump sshd utf
// cspell:ignore ёж

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/executable"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

// The databases of the source server of TestMysqlDumps.
const (
	// mysqlDumpsMain has a space and letters outside ASCII, which the file names encode,
	// and an object of every kind that a dump holds.
	mysqlDumpsMain = "it dump ёж"
	// mysqlDumpsRows has the grant on a procedure, which needs a name in ASCII: after
	// FLUSH PRIVILEGES the servers return other names in such grants, which do not load.
	mysqlDumpsRows = "it_rows"
	// mysqlDumpsSkip is left out by databases_exclude of every source.
	mysqlDumpsSkip = "it_skip"
	// mysqlDumpsGone goes away between the list of the databases and its dump. It sorts
	// before mysqlDumpsRows, so a database follows the failed one.
	mysqlDumpsGone = "it_gone"
)

const (
	// mysqlDumpsHere and mysqlDumpsLoop are the targets of the sources: local and ssh on
	// the sshd of the test.
	mysqlDumpsHere = "here"
	mysqlDumpsLoop = "loop"
	// mysqlDumpsApp is the user of the restored grants.
	mysqlDumpsApp         = "it_app"
	mysqlDumpsAppPassword = "it-app-pass-1"
	// mysqlDumpsLimited reads the databases without a global SELECT.
	mysqlDumpsLimited         = "it_limited"
	mysqlDumpsLimitedPassword = "it-limited-pass-2"
	// mysqlDumpsDrop drops mysqlDumpsGone from the program of the dumps.
	mysqlDumpsDrop         = "it_drop"
	mysqlDumpsDropPassword = "it-drop-pass-3"
)

// The variables with the passwords of mysqlBackupUser and mysqlDumpsLimited for the env:
// references of the sources.
var (
	mysqlDumpsPasswordVar        = project.EnvPrefix + "IT_MYSQL_BACKUP_PASSWORD"
	mysqlDumpsLimitedPasswordVar = project.EnvPrefix + "IT_MYSQL_LIMITED_PASSWORD"
)

// mysqlDumpsSource is a source of logical dumps in the configuration of mega-doub.
type mysqlDumpsSource struct {
	target   string // mysqlDumpsHere or mysqlDumpsLoop
	id       string // ID and directory of the source in the copy of the target
	typ      string // type of the source, the name of its program
	bin      string // bin_dir
	host     string
	port     string
	user     string
	password string // variable with the password
	runOn    string
	client   string
	globals  bool
}

// yaml returns the item of the key sources.
func (s mysqlDumpsSource) yaml() string {
	fields := [][2]string{{"type", s.typ}, {"bin_dir", strconv.Quote(s.bin)},
		{"host", strconv.Quote(s.host)}, {"port", s.port},
		{"user", strconv.Quote(s.user)}, {"password", strconv.Quote("env:" + s.password)},
		{"run_on", s.runOn}, {"client", s.client},
		{"databases_exclude", quoteList([]string{mysqlDumpsSkip})},
		{"globals", strconv.FormatBool(s.globals)}}
	var b strings.Builder
	fmt.Fprintf(&b, "      - id: %s\n", s.id)
	for _, f := range fields {
		fmt.Fprintf(&b, "        %s: %s\n", f[0], f[1])
	}
	return b.String()
}

// dir returns the directory of the source under root, a copy directory or a restored
// tree.
func (s mysqlDumpsSource) dir(root string) string {
	return filepath.Join(root, s.target, s.id)
}

// match returns the fields target and source of the records of the source, and item
// unless it is "".
func (s mysqlDumpsSource) match(item string) map[string]string {
	fields := map[string]string{"target": s.target, "source": s.id}
	if item != "" {
		fields["item"] = item
	}
	return fields
}

// mysqlDumpsTargets returns the YAML of the key targets with the targets that have
// sources: mysqlDumpsHere, and mysqlDumpsLoop on ssh. Without sources it is "".
func mysqlDumpsTargets(ssh *sshServer, sources []mysqlDumpsSource) string {
	var here, loop strings.Builder
	for _, s := range sources {
		if s.target == mysqlDumpsLoop {
			loop.WriteString(s.yaml())
		} else {
			here.WriteString(s.yaml())
		}
	}
	return mysqlTargets(ssh, here.String(), loop.String())
}

// mysqlTargets returns the YAML of the key targets with the items here of the sources of
// mysqlDumpsHere and the items loop of those of mysqlDumpsLoop on ssh. A target without
// items is left out; without both it is "".
func mysqlTargets(ssh *sshServer, here, loop string) string {
	var b strings.Builder
	if here != "" || loop != "" {
		b.WriteString("targets:\n")
	}
	if here != "" {
		fmt.Fprintf(&b, "  - name: %s\n    transport: local\n    sources:\n",
			mysqlDumpsHere)
		b.WriteString(here)
	}
	if loop != "" {
		mongoSSHTarget(&b, ssh)
		b.WriteString(loop)
	}
	return b.String()
}

// mysqlDumpsText returns a dump without its line with the address of the server, which
// differs between a socket and TCP.
func mysqlDumpsText(dump string) string {
	var b strings.Builder
	for line := range strings.Lines(dump) {
		if !strings.HasPrefix(line, "-- Host: ") {
			b.WriteString(line)
		}
	}
	return b.String()
}

// mysqlDumpsSeed returns the script that fills the source server and creates its
// accounts. The flush gives the grants the order that they keep from then on.
func mysqlDumpsSeed() string {
	main, rows := mysqlIdent(mysqlDumpsMain), mysqlIdent(mysqlDumpsRows)
	owner := mysqlString("it_def") + "@" + mysqlString("%")
	app := mysqlString(mysqlDumpsApp) + "@" + mysqlString("%")
	return strings.Join([]string{
		"SET NAMES utf8mb4",
		"CREATE TABLE " + rows + ".t0 (id INT PRIMARY KEY)",
		"CREATE PROCEDURE " + rows + ".p() SELECT COUNT(*) FROM " + rows + ".t1",
		"CREATE DATABASE " + main,
		"CREATE USER " + owner + " IDENTIFIED BY 'it-def-pass-4'",
		"GRANT ALL ON " + main + ".* TO " + owner,
		"USE " + main,
		"CREATE TABLE types (id INT AUTO_INCREMENT PRIMARY KEY, b BLOB, j JSON, d DATE, " +
			"dt DATETIME(6), ts TIMESTAMP NULL, s VARCHAR(100))",
		"INSERT INTO types (b, j, d, dt, ts, s) VALUES (x'00FF0A0D275C1A', " +
			`'{"k": [1, "ёж"], "n": null}', '1000-01-01', '2024-05-06 07:08:09.123456', ` +
			`'2024-05-06 07:08:09', 'ёж 日本 🦔 \' \\ \n'), ` +
			"(NULL, NULL, NULL, NULL, NULL, '')",
		"CREATE DEFINER=" + owner + " VIEW v AS SELECT id, s FROM types",
		"CREATE DEFINER=" + owner + " PROCEDURE p() SELECT COUNT(*) FROM types",
		"CREATE DEFINER=" + owner + " FUNCTION f(x INT) RETURNS INT DETERMINISTIC " +
			"RETURN x + 1",
		"CREATE DEFINER=" + owner + " TRIGGER tr BEFORE INSERT ON types FOR EACH ROW " +
			"SET NEW.s = COALESCE(NEW.s, 'tr')",
		"CREATE DEFINER=" + owner + " EVENT ev ON SCHEDULE EVERY 1 YEAR " +
			"STARTS '2035-01-01' DO DELETE FROM types",
		"CREATE USER " + app + " IDENTIFIED BY " + mysqlString(mysqlDumpsAppPassword),
		"GRANT SELECT ON " + main + ".types TO " + app,
		"GRANT SELECT ON " + rows + ".t0 TO " + app,
		"GRANT EXECUTE ON PROCEDURE " + rows + ".p TO " + app,
		"FLUSH PRIVILEGES",
	}, ";\n") + ";\n"
}

// mysqlDumpsState returns the script that prints the rows, the objects and the grants of
// mysqlDumpsSeed: the restored server must print the same as the source.
func mysqlDumpsState() string {
	main, name := mysqlIdent(mysqlDumpsMain), mysqlString(mysqlDumpsMain)
	return strings.Join([]string{
		"SET NAMES utf8mb4",
		"SELECT id, HEX(b), j, d, dt, ts, HEX(s) FROM " + main + ".types ORDER BY id",
		"SELECT id, HEX(s) FROM " + main + ".v ORDER BY id",
		"CALL " + main + ".p()",
		"SELECT " + main + ".f(1)",
		"SELECT ROUTINE_NAME, ROUTINE_TYPE, DEFINER FROM information_schema.ROUTINES " +
			"WHERE ROUTINE_SCHEMA = " + name + " ORDER BY ROUTINE_NAME",
		"SELECT TRIGGER_NAME, EVENT_MANIPULATION, ACTION_STATEMENT, DEFINER " +
			"FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA = " + name,
		"SELECT EVENT_NAME, STATUS, STARTS, EVENT_DEFINITION, DEFINER " +
			"FROM information_schema.EVENTS WHERE EVENT_SCHEMA = " + name,
		"SHOW GRANTS FOR 'it_def'@'%'",
		"SHOW GRANTS FOR " + mysqlString(mysqlDumpsApp) + "@'%'",
	}, ";\n") + ";\n"
}

// mysqlDumpsLimitedGrants returns the script of mysqlDumpsLimited: the rights of a whole
// dump on the two databases only. Without the last one the routines are left out of the
// dumps without an error.
func mysqlDumpsLimitedGrants(mariadb bool) string {
	account := mysqlString(mysqlDumpsLimited) + "@" + mysqlString("%")
	routines := "SHOW_ROUTINE ON *.*"
	if mariadb {
		routines = "SELECT ON mysql.proc"
	}
	script := "SET NAMES utf8mb4;\nCREATE USER " + account + " IDENTIFIED BY " +
		mysqlString(mysqlDumpsLimitedPassword) + ";\n"
	for _, right := range []string{
		"SELECT, SHOW VIEW, TRIGGER, EVENT ON " + mysqlIdent(mysqlDumpsMain) + ".*",
		"SELECT, SHOW VIEW, TRIGGER, EVENT ON " + mysqlIdent(mysqlDumpsRows) + ".*",
		"PROCESS ON *.*", routines} {
		script += "GRANT " + right + " TO " + account + ";\n"
	}
	return script
}

// mysqlScenario is a configuration of mega-doub whose revisions the command restore of
// mega-doub restores.
type mysqlScenario struct {
	*megaScenario
	global string // more keys of the section global, lines with their indent
	// end of the last backup
	ended time.Time
}

// newMysqlScenario returns the scenario name with a directory for restore_dir, see
// newMegaScenario.
func newMysqlScenario(t *testing.T, name, bin string, env,
	secrets []string) *mysqlScenario {
	t.Helper()
	base := newMegaScenario(t, name, bin, duplicacyCLI{}, env, secrets)
	base.base.restoreDir = filepath.Join(base.base.dir, "restore")
	must(t, os.Mkdir(base.base.restoreDir, 0o700))
	return &mysqlScenario{megaScenario: base}
}

// configure writes the configuration file: the storage of the scenario with the keys
// global, then targets, the YAML of the key targets.
func (s *mysqlScenario) configure(t *testing.T, targets string) {
	t.Helper()
	base := strings.Replace(s.base.yaml(), "global:\n", "global:\n"+s.global, 1)
	must(t, os.WriteFile(s.config, []byte(base+targets), 0o600))
}

// mysqlDumpsScenario backs up the databases of a server with the sources of logical
// dumps, restores the revisions with the command restore of mega-doub and loads the
// restored dumps into a new server.
type mysqlDumpsScenario struct {
	*mysqlScenario
	stand   *mysqlStand
	server  *mysqlServer
	sshd    *sshServer
	sources []mysqlDumpsSource // the sources of the first two revisions
	spies   string             // directory of the wrappers of the sources of loop
	// contents of the copy directory after the first two backups by revision
	sums map[int]map[string]string
}

// newMysqlDumpsScenario starts a server of kind and its container of run_on: local,
// fills the databases and returns the scenario without a configuration.
func newMysqlDumpsScenario(t *testing.T, s *mysqlStand, kind mysqlKind, sshd *sshServer,
	bin string) *mysqlDumpsScenario {
	t.Helper()
	m := s.start(t, kind)
	must(t, m.startLocal(t))
	m.createDatabase(t, mysqlDumpsRows, 2, 1500)
	m.createDatabase(t, mysqlDumpsSkip, 1, 3)
	m.sql(t, "", mysqlDumpsSeed())
	// An empty SSH_CONNECTION lets the wrappers tell a start over ssh from the others.
	base := newMysqlScenario(t, "dumps-"+kind.key(), bin,
		[]string{"SSH_CONNECTION=", mysqlDumpsPasswordVar + "=" + m.password,
			mysqlDumpsLimitedPasswordVar + "=" + mysqlDumpsLimitedPassword},
		[]string{m.rootPassword, m.password, mysqlDumpsLimitedPassword})
	return &mysqlDumpsScenario{mysqlScenario: base, stand: s, server: m, sshd: sshd,
		spies: t.TempDir(), sums: map[int]map[string]string{}}
}

// mysqlDumpsSpy creates dir with a wrapper for every program of the directory programs,
// which logs each call to dir with the suffix .log.
func mysqlDumpsSpy(t *testing.T, dir, programs string) {
	t.Helper()
	must(t, os.Mkdir(dir, 0o700))
	entries, err := os.ReadDir(programs)
	must(t, err)
	for _, e := range entries {
		script := spyScript(filepath.Join(programs, e.Name()), dir+".log", e.Name())
		must(t, executable.Write(filepath.Join(dir, e.Name()), script))
	}
}

// mysqlDumpsCallProblems returns what shows that the calls of a source left ssh with
// run_on: target, or with run_on: local the host of mega-doub or the tunnel to the
// server. No call of dumper is a problem too.
func mysqlDumpsCallProblems(calls []dumpsCall, runOn, dumper, socket string,
	port int) []string {
	if runOn == mysqlconn.RunOnTarget {
		return sshProblems(calls, dumper, true)
	}
	server := []string{"--socket=" + socket, "--port=" + strconv.Itoa(port)}
	var problems []string
	found := false
	for _, call := range calls {
		found = found || call.program == dumper
		if call.ssh != "" {
			problems = append(problems, fmt.Sprintf("%s over ssh %q", call.program, call.ssh))
		}
		args := strings.Fields(call.args)
		if slices.Contains(args, "--version") {
			continue
		}
		if !slices.ContainsFunc(args, func(arg string) bool {
			return strings.HasPrefix(arg, "--socket=") || strings.HasPrefix(arg, "--port=")
		}) {
			problems = append(problems, call.program+" without an address")
		}
		if slices.ContainsFunc(args, func(arg string) bool {
			return slices.Contains(server, arg)
		}) {
			problems = append(problems, call.program+" with the address of the server")
		}
	}
	if !found {
		problems = append(problems, "no call of "+dumper)
	}
	return problems
}

// use writes the configuration with the sources.
func (s *mysqlDumpsScenario) use(t *testing.T, sources ...mysqlDumpsSource) {
	t.Helper()
	s.configure(t, mysqlDumpsTargets(s.sshd, sources))
}

// source returns the source id of mysqlDumpsHere over the socket of the server, as user
// with the password of the variable.
func (s *mysqlDumpsScenario) source(id, port, user, password string) mysqlDumpsSource {
	return mysqlDumpsSource{target: mysqlDumpsHere, id: id, typ: s.server.family.dump,
		bin: s.server.bin, host: s.server.socket, port: port, user: user,
		password: password, runOn: mysqlconn.RunOnTarget, client: mysqlconn.ClientMysql,
		globals: true}
}

// backup runs backup after mongoDumpsGap since the end of the previous one, wants the
// exit code and returns the records and the revision.
func (s *mysqlScenario) backup(t *testing.T, code int) (records, int) {
	t.Helper()
	return s.endBackup(t, s.startBackup(t), code)
}

// startBackup starts backup after mongoDumpsGap since the end of the previous one.
func (s *mysqlScenario) startBackup(t *testing.T) *megaRun {
	t.Helper()
	time.Sleep(time.Until(s.ended.Add(mongoDumpsGap)))
	return s.start(t, "backup")
}

// endBackup waits for the backup of startBackup, see backup.
func (s *mysqlScenario) endBackup(t *testing.T, run *megaRun, code int) (records, int) {
	t.Helper()
	recs, rev := s.finishBackup(t, run, code)
	s.ended = time.Now()
	return recs, rev
}

// restoreRevision restores the revision with the command restore of mega-doub into a new
// directory of the test, compares the tree with the copy directory after the backup of
// the revision and returns the directory.
func (s *mysqlScenario) restoreRevision(t *testing.T, rev int) string {
	t.Helper()
	return s.restoreIn(t, t.TempDir(), rev)
}

// restoreIn is restoreRevision into a new directory in root.
func (s *mysqlScenario) restoreIn(t *testing.T, root string, rev int) string {
	t.Helper()
	dir := filepath.Join(root, "restored")
	recs := s.wait(t, s.start(t, fmt.Sprintf("restore --revision %d --dir %s", rev, dir)),
		0)
	wantRecord(t, recs, "restore completed", nil)
	wantTree(t, dir, s.expected[rev])
	s.checkTree(t, dir)
	return dir
}

// verifyWhole verifies the whole revision and wants the kinds and the results of its
// artifacts in the report, such as "mysql-plain ok", to be want by the path.
func (s *mysqlScenario) verifyWhole(t *testing.T, rev int, want map[string]string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "report.json")
	recs := s.wait(t, s.start(t, fmt.Sprintf("verify --revision %d --bytes=-1 --report %s",
		rev, file)), 0)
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
	got := map[string]string{}
	for _, a := range report.Artifacts {
		got[a.Path] = a.Kind + " " + a.Result
	}
	diffSums(t, "report of verify", got, want)
}

// verifyDamaged backs up the copy directory with the damaged artifact path of the kind
// without running the sources and wants verify with targets to fail this artifact only
// and to leave no directory.
func (s *mysqlScenario) verifyDamaged(t *testing.T, targets, path, kind string) {
	t.Helper()
	s.configure(t, "")
	s.backup(t, 0)
	s.configure(t, targets)
	recs := s.wait(t, s.start(t, "verify --bytes=-1"), 6)
	wantRecord(t, recs, "verify failed", nil)
	wantRecord(t, recs, "artifact failed", map[string]string{"kind": kind, "path": path})
	if failed := recs.find("artifact failed", nil); len(failed) != 1 {
		t.Errorf("records artifact failed: %v, want one", failed)
	}
	left, err := filepath.Glob(filepath.Join(s.base.restoreDir, ".verify-*"))
	must(t, err)
	if len(left) > 0 {
		t.Errorf("directories of the test restore are left: %v", left)
	}
}
