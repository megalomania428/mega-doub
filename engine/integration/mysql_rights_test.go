//go:build integration && linux

package integration

// cspell:ignore appд mariadb mysqlconn mysqldump

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/source/mysqldump"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Databases of TestMysqlRights: the first two have a procedure and a function each.
const (
	mysqlRightsA     = "it_rights_a"
	mysqlRightsB     = "it_rights_b"
	mysqlRightsWide  = "база_прав"
	mysqlRightsPlain = "it_rights_plain"
)

// mysqlRightsPassword is the password of the accounts that TestMysqlRights creates.
const mysqlRightsPassword = "it-rights-pass-5"

// mysqlRightsRef is the reference of the password of the source of TestMysqlRights.
const mysqlRightsRef = secret.Ref("it:rights")

// mysqlRightsBodies are in the bodies of the routines of the first two databases.
var mysqlRightsBodies = []string{"body-of-procedure", "body-of-function"}

// mysqlRightsWideObjects creates the routines with names beyond ASCII and one without.
const mysqlRightsWideObjects = "SET NAMES utf8mb4;\n" +
	"CREATE DATABASE `" + mysqlRightsWide + "`;\n" +
	"CREATE PROCEDURE `" + mysqlRightsWide + "`.`Проц`() SELECT 'called';\n" +
	"CREATE FUNCTION `" + mysqlRightsWide + "`.`фун`() RETURNS INT DETERMINISTIC " +
	"RETURN 1;\n" +
	"CREATE DATABASE " + mysqlRightsPlain + ";\n" +
	"CREATE PROCEDURE " + mysqlRightsPlain + ".p() SELECT 1;\n"

// TestMysqlRights checks on every version of the stand with both clients that a database
// whose routines the account may not see fails, and that _globals.sql restores the grants
// on routines with names beyond ASCII.
func TestMysqlRights(t *testing.T) {
	s := newMysqlStand(t)
	mysqldump.Register()
	for _, kind := range s.servers {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			m := s.start(t, kind)
			m.sql(t, "", mysqlRightsScript(m))
			for _, client := range []string{mysqlconn.ClientMysql, mysqlconn.ClientDriver} {
				testMysqlRights(t, m, client)
			}
			testMysqlRightsUsers(t, m)
			testMysqlRightsCase(t, m)
			if m.family.mariadb {
				if mysqlRightsPartial(m) {
					testMysqlRightsBytes(t, m)
				}
				testMysqlRightsUnquoted(t, m)
			}
			testMysqlRightsCut(t, m)
			testMysqlRightsNames(t, s, m)
		})
	}
}

// mysqlRightsRun is a run of the source of a logical dump.
type mysqlRightsRun struct {
	client, user, password string
	include                []string
	args                   []string
	globals                bool
}

// run runs the source over the socket of m in a new directory and returns the directory,
// the log and the error without the passwords of m.
func (r mysqlRightsRun) run(t *testing.T, m *mysqlServer) (dst, log string, err error) {
	t.Helper()
	typ, port := mysqldump.TypeMySQL, mysqlClosedPort
	if m.family.mariadb {
		typ = mysqldump.TypeMariaDB
	}
	src, err := source.Build(mysqldump.Config{
		SourceBase: config.SourceBase{Type: typ, ID: "rights"},
		Config: mysqlconn.Config{BinDir: &m.bin, Host: &m.socket, Port: &port,
			User: &r.user, Password: mysqlRightsRef, Client: &r.client},
		DatabasesInclude: r.include, Globals: &r.globals, Args: r.args})
	must(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	var records bytes.Buffer
	dst = t.TempDir()
	_, err = src.Run(ctx, &source.Runtime{Log: slog.New(slog.NewTextHandler(&records, nil)),
		Transport: transport.NewLocal(),
		Secrets:   connSecrets{mysqlRightsRef: r.password}}, dst)
	return dst, m.redact(records.String()), err
}

// mysqlRightsPartial tells whether m can show the routines of one database only: MySQL
// with partial_revokes, MariaDB with SHOW CREATE ROUTINE, which 10.11 lacks.
func mysqlRightsPartial(m *mysqlServer) bool {
	return m.version != "10.11"
}

// mysqlRightsScript returns the script of the first two databases and of the accounts:
// it_blind sees no routine, it_role sees all by its default role, it_part sees those of
// the second database.
func mysqlRightsScript(m *mysqlServer) string {
	var script strings.Builder
	for _, database := range []string{mysqlRightsA, mysqlRightsB} {
		script.WriteString("CREATE DATABASE " + database + ";\n" +
			"CREATE TABLE " + database + ".t (a INT);\n" +
			"CREATE PROCEDURE " + database + ".p() SELECT '" + mysqlRightsBodies[0] + "';\n" +
			"CREATE FUNCTION " + database + ".f() RETURNS VARCHAR(30) DETERMINISTIC RETURN '" +
			mysqlRightsBodies[1] + "';\n")
	}
	role, defaultRole, right := "'it_rights_role'@'%'", "TO", "SHOW_ROUTINE ON *.*"
	if m.family.mariadb {
		role, defaultRole, right = "it_rights_role", "FOR", "SELECT ON mysql.proc"
	}
	script.WriteString("CREATE ROLE " + role + ";\nGRANT " + right + " TO " + role + ";\n")
	for _, user := range []string{"it_blind", "it_role", "it_part"} {
		account := mysqlString(user) + "@'%'"
		script.WriteString("CREATE USER " + account + " IDENTIFIED BY " +
			mysqlString(mysqlRightsPassword) + ";\nGRANT PROCESS ON *.* TO " + account + ";\n")
		for _, database := range []string{mysqlRightsA, mysqlRightsB} {
			rights := "SELECT, SHOW VIEW, TRIGGER, EVENT"
			if user == "it_part" && !m.family.mariadb {
				// A privilege of the database would hide the partial revoke below.
				rights = "SHOW VIEW, TRIGGER, EVENT"
			}
			script.WriteString("GRANT " + rights + " ON " + database + ".* TO " + account +
				";\n")
		}
	}
	script.WriteString("GRANT " + role + " TO 'it_role'@'%';\n" +
		"SET DEFAULT ROLE " + role + " " + defaultRole + " 'it_role'@'%';\n")
	switch {
	case !m.family.mariadb:
		script.WriteString("SET GLOBAL partial_revokes = ON;\n" +
			"GRANT SELECT ON *.* TO 'it_part'@'%';\n" +
			"REVOKE SELECT ON " + mysqlRightsA + ".* FROM 'it_part'@'%';\n")
	case mysqlRightsPartial(m):
		script.WriteString("GRANT SHOW CREATE ROUTINE ON " + mysqlRightsB +
			".* TO 'it_part'@'%';\n")
	}
	return script.String()
}

// testMysqlRights checks the dumps of the accounts of mysqlRightsScript with the client.
func testMysqlRights(t *testing.T, m *mysqlServer, client string) {
	t.Helper()
	const (
		failed = iota
		without
		whole
	)
	tests := []struct {
		name, user string
		args       []string
		a, b       int // states of the dumps of the first two databases
	}{
		{name: "no right", user: "it_blind", a: failed, b: failed},
		{name: "routines off", user: "it_blind", args: []string{"--skip-routines"},
			a: without, b: without},
		{name: "default role", user: "it_role", a: whole, b: whole},
		{name: "right on one database", user: "it_part", a: failed, b: whole},
	}
	right := "SHOW_ROUTINE"
	if m.family.mariadb {
		right = "mysql.proc"
	}
	for _, tt := range tests {
		if tt.user == "it_part" && !mysqlRightsPartial(m) {
			continue
		}
		dst, log, err := mysqlRightsRun{client: client, user: tt.user,
			password: mysqlRightsPassword, include: []string{mysqlRightsA, mysqlRightsB},
			args: tt.args}.run(t, m)
		if (err != nil) != (tt.a == failed) {
			t.Errorf("client %s, %s: Run() error = %v, log %s", client, tt.name, err, log)
		}
		if strings.Contains(log, "IDENTIFIED BY") {
			t.Errorf("client %s, %s: the log holds the grants", client, tt.name)
		}
		for database, state := range map[string]int{mysqlRightsA: tt.a, mysqlRightsB: tt.b} {
			dump, err := os.ReadFile(filepath.Join(dst, database+".sql"))
			if (err != nil) != (state == failed) {
				t.Errorf("client %s, %s: dump of %s: %v", client, tt.name, database, err)
			}
			for _, body := range mysqlRightsBodies {
				if bytes.Contains(dump, []byte(body)) != (state == whole) {
					t.Errorf("client %s, %s: dump of %s has %s: %v", client, tt.name, database,
						body, state != whole)
				}
			}
			record := regexp.MustCompile(`source item failed.*item=` + database + ` .*` +
				regexp.QuoteMeta(right))
			if record.MatchString(log) != (state == failed) {
				t.Errorf("client %s, %s: log of %s = %s, want failed %v with %s", client,
					tt.name, database, log, state == failed, right)
			}
		}
	}
}

// testMysqlRightsCase checks with both clients databases whose names differ in case only:
// _globals fails on a merged grant of one of them and else holds the grants of both,
// before and after FLUSH PRIVILEGES. It drops its databases and accounts.
func testMysqlRightsCase(t *testing.T, m *mysqlServer) {
	t.Helper()
	const (
		upper, lower = "Д", "д"
		lacks        = "mysql.procs_priv lacks a grant of SHOW GRANTS"
	)
	grant := func(database, routine string) string {
		return "GRANT EXECUTE ON PROCEDURE `" + database + "`.`" + routine + "` TO " +
			"`it_case`@`%`"
	}
	script := "SET NAMES utf8mb4;\nCREATE USER 'it_case'@'%';\n"
	for _, database := range []string{upper, lower} {
		script += "CREATE DATABASE `" + database + "`;\n"
		for _, routine := range []string{"p", "ъ", "њ"} {
			script += "CREATE PROCEDURE `" + database + "`.`" + routine + "`() SELECT 1;\n"
		}
	}
	// The merged row keeps the first name, so д.ъ has its namesake in Д only.
	m.sql(t, "", script+grant(upper, "ъ")+";\n"+grant(lower, "њ")+";\n"+
		grant(lower, "ъ")+";\n")
	run := func(client string) (text, log string, err error) {
		t.Helper()
		dst, log, err := mysqlRightsRun{client: client, user: mysqlBackupUser,
			password: m.password, include: []string{mysqlRightsA}, globals: true}.run(t, m)
		data, readErr := os.ReadFile(filepath.Join(dst, "_globals.sql"))
		if err == nil {
			must(t, readErr)
		}
		return string(data), log, err
	}
	clients := []string{mysqlconn.ClientMysql, mysqlconn.ClientDriver}
	for _, client := range clients {
		if _, log, err := run(client); err == nil || !strings.Contains(log, lacks) {
			t.Errorf("client %s, merged names: Run() error = %v, log %s, grants %s", client,
				err, log, m.sql(t, "", "SET NAMES utf8mb4;\nSHOW GRANTS FOR 'it_case'@'%';\n"))
		}
	}
	m.sql(t, "", "SET NAMES utf8mb4;\nDROP USER 'it_case'@'%';\n"+
		"CREATE USER 'it_case'@'%';\n"+grant(upper, "p")+";\n"+grant(lower, "p")+";\n")
	for _, state := range []string{"before", "after"} {
		if state == "after" {
			m.sql(t, "", "FLUSH PRIVILEGES;\n")
		}
		for _, client := range clients {
			text, log, err := run(client)
			if err != nil {
				t.Errorf("client %s, %s the flush: Run() error = %v, log %s", client, state, err,
					log)
				continue
			}
			for _, database := range []string{upper, lower} {
				row := grant(database, "p") + ";\n"
				if strings.Count(text, row) != 1 {
					t.Errorf("client %s, %s the flush: _globals.sql holds %q %d times, want once",
						client, state, row, strings.Count(text, row))
				}
			}
		}
	}
	m.sql(t, "", "SET NAMES utf8mb4;\nDROP USER 'it_case'@'%';\nDROP DATABASE `"+upper+
		"`;\nDROP DATABASE `"+lower+"`;\n")
}

// testMysqlRightsBytes checks with both clients that _ of the pattern of a grant matches
// one byte: app_ does not show the routines of appд, app__ does. It drops its objects.
func testMysqlRightsBytes(t *testing.T, m *mysqlServer) {
	t.Helper()
	const database = "appд"
	m.sql(t, "", "SET NAMES utf8mb4;\nCREATE DATABASE `"+database+"`;\n"+
		"CREATE TABLE `"+database+"`.t (a INT);\n"+
		"CREATE PROCEDURE `"+database+"`.p() SELECT '"+mysqlRightsBodies[0]+"';\n"+
		"CREATE USER 'it_bytes'@'%' IDENTIFIED BY "+mysqlString(mysqlRightsPassword)+";\n"+
		"GRANT PROCESS, EVENT, TRIGGER ON *.* TO 'it_bytes'@'%';\n"+
		"GRANT SELECT, SHOW VIEW ON `"+database+"`.t TO 'it_bytes'@'%';\n"+
		"GRANT SHOW CREATE ROUTINE ON `app_`.* TO 'it_bytes'@'%';\n")
	for _, pattern := range []string{"app_", "app__"} {
		whole := pattern == "app__"
		if whole {
			m.sql(t, "", "REVOKE SHOW CREATE ROUTINE ON `app_`.* FROM 'it_bytes'@'%';\n"+
				"GRANT SHOW CREATE ROUTINE ON `app__`.* TO 'it_bytes'@'%';\n")
		}
		for _, client := range []string{mysqlconn.ClientMysql, mysqlconn.ClientDriver} {
			dst, log, err := mysqlRightsRun{client: client, user: "it_bytes",
				password: mysqlRightsPassword, include: []string{database}}.run(t, m)
			// The name of the file of the database has its bytes beyond ASCII encoded.
			files, globErr := filepath.Glob(filepath.Join(dst, "*.sql"))
			must(t, globErr)
			var dump []byte
			for _, file := range files {
				data, readErr := os.ReadFile(file)
				must(t, readErr)
				dump = append(dump, data...)
			}
			if (err == nil) != whole || (len(files) == 1) != whole ||
				bytes.Contains(dump, []byte(mysqlRightsBodies[0])) != whole {
				t.Errorf("client %s, %s: Run() error = %v, dumps %q, log %s", client, pattern, err,
					files, log)
			}
		}
	}
	m.sql(t, "", "SET NAMES utf8mb4;\nDROP USER 'it_bytes'@'%';\nDROP DATABASE `"+database+
		"`;\n")
}

// testMysqlRightsUnquoted checks with sql_quote_show_create off and both clients that
// _globals fails on a merged grant and after FLUSH PRIVILEGES holds the right grant. It
// drops its objects and turns the setting on again.
func testMysqlRightsUnquoted(t *testing.T, m *mysqlServer) {
	t.Helper()
	const database = "appд"
	grant := func(routine string) string {
		return "GRANT EXECUTE ON PROCEDURE `" + database + "`.`" + routine + "` TO " +
			"`it_quote`@`%`"
	}
	m.sql(t, "", "SET NAMES utf8mb4;\nCREATE DATABASE `"+database+"`;\n"+
		"CREATE PROCEDURE `"+database+"`.p() SELECT 1;\n"+
		"CREATE PROCEDURE `"+database+"`.`ъ`() SELECT 1;\n"+
		"CREATE PROCEDURE `"+database+"`.`њ`() SELECT 1;\n"+
		"CREATE USER 'it_quote'@'%';\n"+grant("њ")+";\n"+grant("ъ")+";\n"+
		"SET GLOBAL sql_quote_show_create = OFF;\n")
	defer m.sql(t, "", "SET GLOBAL sql_quote_show_create = ON;\n")
	for _, state := range []string{"merged", "flushed"} {
		if state == "flushed" {
			m.sql(t, "", "SET NAMES utf8mb4;\nDROP USER 'it_quote'@'%';\n"+
				"CREATE USER 'it_quote'@'%';\n"+grant("p")+";\nFLUSH PRIVILEGES;\n")
			shown := m.sql(t, "", "SET NAMES utf8mb4;\nSHOW GRANTS FOR 'it_quote'@'%';\n")
			if strings.Contains(shown, "`.`p`") {
				t.Errorf("SHOW GRANTS quotes the names: %s", shown)
			}
		}
		for _, client := range []string{mysqlconn.ClientMysql, mysqlconn.ClientDriver} {
			dst, log, err := mysqlRightsRun{client: client, user: mysqlBackupUser,
				password: m.password, include: []string{mysqlRightsA}, globals: true}.run(t, m)
			if state == "merged" {
				if err == nil || !strings.Contains(log, "lacks a grant of SHOW GRANTS") {
					t.Errorf("client %s, merged names: Run() error = %v, log %s", client, err, log)
				}
				continue
			}
			if err != nil {
				t.Errorf("client %s, after the flush: Run() error = %v, log %s", client, err, log)
				continue
			}
			data, err := os.ReadFile(filepath.Join(dst, "_globals.sql"))
			must(t, err)
			if strings.Count(string(data), grant("p")+";\n") != 1 ||
				strings.Contains(string(data), "Ð´") {
				t.Errorf("client %s: _globals.sql lacks %s or holds a damaged name", client,
					grant("p"))
			}
		}
	}
	m.sql(t, "", "SET NAMES utf8mb4;\nDROP USER 'it_quote'@'%';\nDROP DATABASE `"+database+
		"`;\n")
}

// testMysqlRightsCut checks with both clients that _globals fails on a database name
// that the server has cut at a space after FLUSH PRIVILEGES. It drops its objects.
func testMysqlRightsCut(t *testing.T, m *mysqlServer) {
	t.Helper()
	// 64 characters, of which the table holds 63: д takes two, and the space goes.
	database := strings.Repeat("x", 61) + "д y"
	m.sql(t, "", "SET NAMES utf8mb4;\nCREATE DATABASE `"+database+"`;\n"+
		"CREATE PROCEDURE `"+database+"`.p() SELECT 1;\n"+
		"CREATE USER 'it_cut'@'%';\n"+
		"GRANT EXECUTE ON PROCEDURE `"+database+"`.p TO 'it_cut'@'%';\n"+
		"FLUSH PRIVILEGES;\n")
	for _, client := range []string{mysqlconn.ClientMysql, mysqlconn.ClientDriver} {
		_, log, err := mysqlRightsRun{client: client, user: mysqlBackupUser,
			password: m.password, include: []string{mysqlRightsA}, globals: true}.run(t, m)
		if err == nil || !strings.Contains(log, "may have cut the name off") {
			t.Errorf("client %s, cut name: Run() error = %v, log %s", client, err, log)
		}
	}
	m.sql(t, "", "SET NAMES utf8mb4;\nDROP USER 'it_cut'@'%';\nDROP DATABASE `"+database+
		"`;\n")
}

// testMysqlRightsUsers checks runs without user: with different users in the groups of
// the client and of the dump program in defaults_file the dump is whole or fails, and an
// anonymous session of the driver fails.
func testMysqlRightsUsers(t *testing.T, m *mysqlServer) {
	t.Helper()
	typ, port := mysqldump.TypeMySQL, mysqlClosedPort
	if m.family.mariadb {
		typ = mysqldump.TypeMariaDB
	}
	run := func(conn mysqlconn.Config) (dst, log string, err error) {
		t.Helper()
		conn.BinDir, conn.Host, conn.Port = &m.bin, &m.socket, &port
		src, err := source.Build(mysqldump.Config{
			SourceBase: config.SourceBase{Type: typ, ID: "rights"}, Config: conn,
			DatabasesInclude: []string{mysqlRightsA}, Globals: new(bool)})
		must(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
		defer cancel()
		var records bytes.Buffer
		dst = t.TempDir()
		_, err = src.Run(ctx, &source.Runtime{
			Log:       slog.New(slog.NewTextHandler(&records, nil)),
			Transport: transport.NewLocal(),
			Secrets:   connSecrets{mysqlRightsRef: mysqlRightsPassword}}, dst)
		return dst, m.redact(records.String()), err
	}
	for _, users := range [][2]string{{"it_role", "it_blind"}, {"it_blind", "it_role"}} {
		file := filepath.Join(t.TempDir(), "my.cnf")
		must(t, os.WriteFile(file, []byte("[client]\npassword="+mysqlRightsPassword+
			"\n[mysql]\nuser="+users[0]+"\n["+m.family.dump+"]\nuser="+users[1]+"\n"),
			0o600))
		client, whole := mysqlconn.ClientMysql, users[0] == "it_role"
		dst, log, err := run(mysqlconn.Config{DefaultsFile: &file, Client: &client})
		dump, readErr := os.ReadFile(filepath.Join(dst, mysqlRightsA+".sql"))
		if (err == nil) != whole || (readErr == nil) != whole ||
			bytes.Contains(dump, []byte(mysqlRightsBodies[0])) != whole {
			t.Errorf("mysql as %s, dump as %s: Run() error = %v, dump %v, log %s", users[0],
				users[1], err, readErr, log)
		}
	}
	// Without a right on the database the anonymous account would see none.
	m.sql(t, "", "CREATE USER ''@'%' IDENTIFIED BY "+mysqlString(mysqlRightsPassword)+";\n"+
		"GRANT SELECT ON "+mysqlRightsA+".* TO ''@'%';\n")
	defer m.sql(t, "", "DROP USER ''@'%';\n")
	client := mysqlconn.ClientDriver
	for _, user := range []*string{nil, new(string)} {
		dst, log, err := run(mysqlconn.Config{User: user, Password: mysqlRightsRef,
			Client: &client})
		if _, readErr := os.ReadFile(filepath.Join(dst, mysqlRightsA+".sql")); err == nil ||
			readErr == nil || !strings.Contains(log, "set user") {
			t.Errorf("anonymous session, user set %t: Run() error = %v, dump %v, log %s",
				user != nil, err, readErr, log)
		}
	}
}

// testMysqlRightsNames checks that after FLUSH PRIVILEGES, which damages the names in
// SHOW GRANTS, _globals.sql of both clients is the same, loads into a new server of the
// kind of m and gives the grants on the routines back.
func testMysqlRightsNames(t *testing.T, s *mysqlStand, m *mysqlServer) {
	t.Helper()
	// The partial revoke of it_part does not load into a server without partial_revokes.
	m.sql(t, "", "DROP USER 'it_part'@'%';\n"+mysqlRightsWideObjects+
		"CREATE USER 'it_call'@'%' IDENTIFIED BY "+mysqlString(mysqlRightsPassword)+";\n"+
		"CREATE USER 'юзер'@'%' IDENTIFIED BY "+mysqlString(mysqlRightsPassword)+";\n"+
		"GRANT EXECUTE, ALTER ROUTINE ON PROCEDURE `"+mysqlRightsWide+"`.`Проц` TO "+
		"'it_call'@'%' WITH GRANT OPTION;\n"+
		"GRANT EXECUTE ON FUNCTION `"+mysqlRightsWide+"`.`фун` TO 'it_call'@'%';\n"+
		"GRANT EXECUTE ON PROCEDURE "+mysqlRightsPlain+".p TO 'юзер'@'%';\n"+
		"FLUSH PRIVILEGES;\n")
	files := map[string]string{}
	for _, client := range []string{mysqlconn.ClientMysql, mysqlconn.ClientDriver} {
		dst, log, err := mysqlRightsRun{client: client, user: mysqlBackupUser,
			password: m.password, include: []string{mysqlRightsPlain}, globals: true}.run(t, m)
		if err != nil {
			t.Fatalf("client %s: Run() error = %s, log %s", client, m.redact(err.Error()), log)
		}
		data, err := os.ReadFile(filepath.Join(dst, "_globals.sql"))
		must(t, err)
		files[client] = string(data)
	}
	text := files[mysqlconn.ClientMysql]
	if text != files[mysqlconn.ClientDriver] {
		t.Errorf("_globals.sql of the clients differs at %s",
			mysqlGlobalsDiff(text, files[mysqlconn.ClientDriver]))
	}
	for _, row := range []string{
		"GRANT EXECUTE, ALTER ROUTINE ON PROCEDURE `" + mysqlRightsWide + "`.`Проц` TO " +
			"`it_call`@`%` WITH GRANT OPTION;\n",
		"GRANT EXECUTE ON FUNCTION `" + mysqlRightsWide + "`.`фун` TO `it_call`@`%`;\n",
		"GRANT EXECUTE ON PROCEDURE `" + mysqlRightsPlain + "`.`p` TO `юзер`@`%`;\n"} {
		if strings.Count(text, row) != 1 {
			t.Errorf("_globals.sql holds %q %d times, want once", row, strings.Count(text, row))
		}
	}
	m2 := s.start(t, m.mysqlKind)
	m2.sql(t, "", mysqlRightsWideObjects)
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	if _, err := m2.query(ctx, "root", m2.rootPassword, "", text); err != nil {
		// The message of the server may quote a row of text with a hash.
		t.Fatalf("load of _globals.sql: %q",
			regexp.MustCompile(`ERROR \d+[^:]*`).FindString(err.Error()))
	}
	if m.family.mariadb {
		// The rows GRANT of MariaDB replace the passwords of the accounts with those of m.
		m2.rootPassword, m2.password = m.rootPassword, m.password
	}
	out, err := m2.query(ctx, "it_call", mysqlRightsPassword, "", "SET NAMES utf8mb4;\n"+
		"CALL `"+mysqlRightsWide+"`.`Проц`();\nSELECT `"+mysqlRightsWide+"`.`фун`();\n")
	if err != nil || !strings.Contains(out, "called") {
		t.Errorf("routines called by it_call on the new server = %q, %v", out, err)
	}
	grants := m2.sql(t, "", "SET NAMES utf8mb4;\nSHOW GRANTS FOR 'юзер'@'%';\n")
	if !strings.Contains(grants, "EXECUTE ON PROCEDURE `"+mysqlRightsPlain+"`.`p`") {
		t.Errorf("the new server lacks the grant of юзер on %s.p", mysqlRightsPlain)
	}
}
