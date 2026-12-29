//go:build integration && linux

package integration

// cspell:ignore mariadb mysqlconn mysqldump triggersxa

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/source/mysqldump"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Databases of TestMysqlTriggers, each with two tables, a trigger on both and a
// procedure. The name of the last one matches that of the first one as a pattern only.
const (
	mysqlTriggersA       = "it_triggers_a"
	mysqlTriggersB       = "it_triggers_b"
	mysqlTriggersSimilar = "it_triggersxa"
)

// Bodies of the objects of the databases of TestMysqlTriggers.
const (
	mysqlTriggersRoutine = "body_of_routine"
	mysqlTriggersFirst   = "body_of_first"
	mysqlTriggersSecond  = "body_of_second"
)

// mysqlTriggersMissing is in the error of a database whose triggers may be hidden.
const mysqlTriggersMissing = "grant TRIGGER ON "

// TestMysqlTriggers checks on every version of the stand with both clients that a
// database whose triggers the account may not see fails, and that the names in the grants
// are compared as the server does it.
func TestMysqlTriggers(t *testing.T) {
	s := newMysqlStand(t)
	mysqldump.Register()
	for _, kind := range s.servers {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			m := s.start(t, kind)
			m.sql(t, "", mysqlTriggersScript(m))
			testMysqlTriggers(t, m, mysqlTriggersCases(m))
			testMysqlTriggersHint(t, m)
			testMysqlTriggersInit(t, m)
			testMysqlTriggersLines(t, m)
			if m.family.mariadb {
				m.sql(t, "", mysqlTriggersNested(m))
				testMysqlTriggers(t, m, mysqlTriggersNestedCases(m))
				// The grants to PUBLIC reach every account, so they come last.
				m.sql(t, "", mysqlTriggersPublic(m))
				testMysqlTriggers(t, m, mysqlTriggersPublicCases(m))
				return
			}
			m.sql(t, "", mysqlTriggersPartial())
			testMysqlTriggers(t, m, mysqlTriggersPartialCases())
		})
	}
}

// mysqlTriggersCase is a run of the source as user.
type mysqlTriggersCase struct {
	name, user string
	args       []string
	// failed maps the databases without a dump to the parts of their error in order.
	failed map[string][]string
	// whole are the databases whose dump has all the objects.
	whole []string
	// without are the databases whose dump lacks the triggers only.
	without []string
}

// mysqlTriggersUser returns the statements that create the user with the rights of a dump
// on the databases but those on routines and triggers, and give it the grants.
func mysqlTriggersUser(user string, databases []string, grants ...string) string {
	account := mysqlString(user) + "@'%'"
	script := "CREATE USER " + account + " IDENTIFIED BY " +
		mysqlString(mysqlRightsPassword) + ";\nGRANT PROCESS ON *.* TO " + account + ";\n"
	for _, database := range databases {
		script += "GRANT SELECT, SHOW VIEW, EVENT ON " + database + ".* TO " + account + ";\n"
	}
	for _, grant := range grants {
		script += "GRANT " + grant + " TO " + account + ";\n"
	}
	return script
}

// mysqlTriggersRight returns the right to see every routine and its part of an error.
func mysqlTriggersRight(m *mysqlServer) (grant, part string) {
	if m.family.mariadb {
		return "SELECT ON mysql.proc", "mysql.proc"
	}
	return "SHOW_ROUTINE ON *.*", "SHOW_ROUTINE"
}

// mysqlTriggersScript returns the script of the databases and of the accounts of
// mysqlTriggersCases.
func mysqlTriggersScript(m *mysqlServer) string {
	var script strings.Builder
	script.WriteString("CREATE USER 'it_definer'@'%';\n")
	for _, database := range []string{mysqlTriggersA, mysqlTriggersB,
		mysqlTriggersSimilar} {
		script.WriteString("CREATE DATABASE " + database + ";\n" +
			"CREATE TABLE " + database + ".t1 (a INT);\n" +
			"CREATE TABLE " + database + ".t2 (a INT);\n" +
			"CREATE PROCEDURE " + database + ".p() SELECT '" + mysqlTriggersRoutine + "';\n" +
			"CREATE TRIGGER " + database + ".tr1 BEFORE INSERT ON " + database +
			".t1 FOR EACH ROW SET @" + mysqlTriggersFirst + " = 1;\n" +
			"CREATE DEFINER = 'it_definer'@'%' TRIGGER " + database +
			".tr2 BEFORE INSERT ON " + database + ".t2 FOR EACH ROW SET @" +
			mysqlTriggersSecond + " = 1;\n")
	}
	routines, _ := mysqlTriggersRight(m)
	both := []string{mysqlTriggersA, mysqlTriggersB}
	role, defaultRole := "'it_triggers_role'@'%'", "TO"
	if m.family.mariadb {
		role, defaultRole = "it_triggers_role", "FOR"
	}
	script.WriteString(mysqlTriggersUser("it_bare", both) +
		mysqlTriggersUser("it_none", both, routines) +
		mysqlTriggersUser("it_table", both, routines, "TRIGGER ON "+mysqlTriggersA+".t1",
			"TRIGGER ON "+mysqlTriggersB+".t1", "TRIGGER ON "+mysqlTriggersB+".t2") +
		mysqlTriggersUser("it_one", both, routines, "TRIGGER ON "+mysqlTriggersB+".*") +
		// The pattern is the only grant on the databases, as the server applies one of them.
		mysqlTriggersUser("it_pattern", nil, routines,
			"SELECT, SHOW VIEW, EVENT, TRIGGER ON `it\\_triggers\\_%`.*") +
		"CREATE ROLE " + role + ";\n" +
		"GRANT TRIGGER ON *.* TO " + role + ";\n" +
		mysqlTriggersUser("it_triggers", both, routines, role) +
		"SET DEFAULT ROLE " + role + " " + defaultRole + " 'it_triggers'@'%';\n")
	return script.String()
}

// mysqlTriggersCases returns the cases of the accounts of mysqlTriggersScript.
func mysqlTriggersCases(m *mysqlServer) []mysqlTriggersCase {
	_, routine := mysqlTriggersRight(m)
	both := []string{mysqlTriggersA, mysqlTriggersB}
	neither := []string{routine, "--skip-routines in args; ", mysqlTriggersMissing,
		"--skip-triggers"}
	return []mysqlTriggersCase{
		{name: "neither right", user: "it_bare",
			failed: map[string][]string{mysqlTriggersA: neither, mysqlTriggersB: neither}},
		{name: "no right", user: "it_none", failed: map[string][]string{
			mysqlTriggersA: {mysqlTriggersMissing, "--skip-triggers"},
			mysqlTriggersB: {mysqlTriggersMissing, "--skip-triggers"}}},
		{name: "triggers off", user: "it_none", args: []string{"--skip-triggers"},
			without: both},
		{name: "rights on tables", user: "it_table", failed: map[string][]string{
			mysqlTriggersA: {mysqlTriggersMissing}, mysqlTriggersB: {mysqlTriggersMissing}}},
		{name: "right on one database", user: "it_one",
			failed: map[string][]string{mysqlTriggersA: {mysqlTriggersMissing}},
			whole:  []string{mysqlTriggersB}},
		{name: "right on a pattern", user: "it_pattern", whole: both},
		{name: "default role", user: "it_triggers", whole: both},
	}
}

// mysqlTriggersPartial returns the script that turns partial_revokes on, which makes the
// names of databases in the grants literal, and creates it_literal with a pattern for its
// right and it_revoked, whose rights are revoked on the first database.
func mysqlTriggersPartial() string {
	return "SET GLOBAL partial_revokes = ON;\nFLUSH PRIVILEGES;\n" +
		mysqlTriggersUser("it_literal", nil, "SHOW_ROUTINE ON *.*",
			"SELECT, SHOW VIEW, EVENT ON *.*", "TRIGGER ON `it\\_triggers\\_%`.*") +
		mysqlTriggersUser("it_revoked", nil, "SELECT, SHOW VIEW, EVENT, TRIGGER ON *.*") +
		"REVOKE SELECT, TRIGGER ON " + mysqlTriggersA + ".* FROM 'it_revoked'@'%';\n"
}

// mysqlTriggersPartialCases returns the cases with partial_revokes on.
func mysqlTriggersPartialCases() []mysqlTriggersCase {
	return []mysqlTriggersCase{
		{name: "literal pattern", user: "it_literal", failed: map[string][]string{
			mysqlTriggersA: {mysqlTriggersMissing}, mysqlTriggersB: {mysqlTriggersMissing}}},
		{name: "literal name", user: "it_one",
			failed: map[string][]string{mysqlTriggersA: {mysqlTriggersMissing}},
			whole:  []string{mysqlTriggersB}},
		{name: "partial revoke", user: "it_revoked",
			failed: map[string][]string{mysqlTriggersA: {"SHOW_ROUTINE", mysqlTriggersMissing}},
			whole:  []string{mysqlTriggersSimilar}},
	}
}

// mysqlTriggersNested returns the script of it_nested, whose default role holds another
// one. The server applies one grant of the two roles on a database: that of the outer
// role on the first database, which hides the rights of the inner one.
func mysqlTriggersNested(m *mysqlServer) string {
	rights := "SELECT, SHOW VIEW, EVENT, TRIGGER"
	var routines []string
	if mysqlRightsPartial(m) {
		rights += ", SHOW CREATE ROUTINE"
	} else {
		routines = append(routines, "SELECT ON mysql.proc")
	}
	return "CREATE ROLE it_inner;\nCREATE ROLE it_outer;\n" +
		"GRANT " + rights + " ON `it%`.* TO it_inner;\n" +
		"GRANT SELECT, SHOW VIEW, EVENT ON `it\\_triggers\\_a`.* TO it_outer;\n" +
		"GRANT it_inner TO it_outer;\n" +
		mysqlTriggersUser("it_nested", nil, append(routines, "it_outer")...) +
		"SET DEFAULT ROLE it_outer FOR 'it_nested'@'%';\n"
}

// mysqlTriggersNestedCases returns the case of it_nested.
func mysqlTriggersNestedCases(m *mysqlServer) []mysqlTriggersCase {
	parts := []string{mysqlTriggersMissing}
	if mysqlRightsPartial(m) {
		parts = []string{"SHOW CREATE ROUTINE ON ", mysqlTriggersMissing}
	}
	return []mysqlTriggersCase{{name: "nested roles", user: "it_nested",
		failed: map[string][]string{mysqlTriggersA: parts}, whole: []string{mysqlTriggersB}}}
}

// mysqlTriggersPublic returns the script of a role that PUBLIC has. The server merges it
// into PUBLIC and applies the grant of the role on the first database, which hides the
// rights of the pattern of PUBLIC.
func mysqlTriggersPublic(m *mysqlServer) string {
	rights := "SELECT, SHOW VIEW, EVENT, TRIGGER"
	var routines []string
	if mysqlRightsPartial(m) {
		rights += ", SHOW CREATE ROUTINE"
	} else {
		routines = append(routines, "SELECT ON mysql.proc")
	}
	return "GRANT " + rights + " ON `it\\_triggers\\_%`.* TO PUBLIC;\n" +
		"CREATE ROLE it_public_role;\n" +
		"GRANT SELECT, SHOW VIEW, EVENT ON `it\\_triggers\\_a`.* TO it_public_role;\n" +
		"GRANT it_public_role TO PUBLIC;\n" +
		mysqlTriggersUser("it_public", nil, routines...)
}

// mysqlTriggersPublicCases returns the case of it_public.
func mysqlTriggersPublicCases(m *mysqlServer) []mysqlTriggersCase {
	cases := mysqlTriggersNestedCases(m)
	cases[0].name, cases[0].user = "role of public", "it_public"
	return cases
}

// testMysqlTriggersHint checks with both clients that granting what the error names makes
// the dump whole, for an account with an unescaped name and a pattern in its rows.
func testMysqlTriggersHint(t *testing.T, m *mysqlServer) {
	t.Helper()
	var routines []string
	if !m.family.mariadb || !mysqlRightsPartial(m) {
		right, _ := mysqlTriggersRight(m)
		routines = append(routines, right)
	}
	record := regexp.MustCompile(`source item failed.*item=` + mysqlTriggersA +
		` .*error=("(?:[^"\\]|\\.)*")`)
	hint := regexp.MustCompile(`(SHOW CREATE ROUTINE|TRIGGER) ON (.*?), or leave`)
	for _, client := range []string{mysqlconn.ClientMysql, mysqlconn.ClientDriver} {
		user := "it_hint_" + client
		m.sql(t, "", mysqlTriggersUser(user, []string{mysqlTriggersA},
			append(routines, "SELECT, SHOW VIEW, EVENT ON `it%`.*")...))
		run := mysqlRightsRun{client: client, user: user, password: mysqlRightsPassword,
			include: []string{mysqlTriggersA}}
		_, log, err := run.run(t, m)
		match := record.FindStringSubmatch(log)
		if err == nil || match == nil {
			t.Errorf("client %s, hint: Run() error = %v, log %s", client, err, log)
			continue
		}
		text, err := strconv.Unquote(match[1])
		must(t, err)
		var grants strings.Builder
		for _, named := range hint.FindAllStringSubmatch(text, -1) {
			for _, target := range strings.Split(named[2], " and ON ") {
				grants.WriteString("GRANT " + named[1] + " ON " + target + " TO '" + user +
					"'@'%';\n")
			}
		}
		m.sql(t, "", grants.String())
		dst, log, err := run.run(t, m)
		dump, readErr := os.ReadFile(filepath.Join(dst, mysqlTriggersA+".sql"))
		if err != nil || readErr != nil {
			t.Errorf("client %s, hint granted: %s: Run() error = %v, %v, log %s", client,
				grants.String(), err, readErr, log)
			continue
		}
		for _, body := range []string{mysqlTriggersRoutine, mysqlTriggersFirst,
			mysqlTriggersSecond} {
			if !bytes.Contains(dump, []byte(body)) {
				t.Errorf("client %s, hint granted: %s: dump lacks %s", client, grants.String(),
					body)
			}
		}
	}
}

// testMysqlTriggersInit checks that a role with TRIGGER, which the init-command of the
// defaults_file turns on in the client and not in the dump program, adds no right.
func testMysqlTriggersInit(t *testing.T, m *mysqlServer) {
	t.Helper()
	typ, port := mysqldump.TypeMySQL, mysqlClosedPort
	role, command := "'it_init_role'@'%'", "[mysql]\ninit-command=\"SET ROLE ALL\"\n"
	files := []string{command, "[mysql]\ninit-command-add=\"SET ROLE ALL\"\n"}
	if m.family.mariadb {
		typ, role = mysqldump.TypeMariaDB, "it_init_role"
		command = "init-command=\"SET ROLE it_init_role\"\n"
		files = []string{"[mysql]\n" + command, "[mariadb-client]\n" + command}
	}
	routines, _ := mysqlTriggersRight(m)
	m.sql(t, "", "CREATE ROLE "+role+";\nGRANT TRIGGER ON *.* TO "+role+";\n"+
		mysqlTriggersUser("it_init", []string{mysqlTriggersA}, routines, role))
	user, client := "it_init", mysqlconn.ClientMysql
	for _, content := range files {
		file := filepath.Join(t.TempDir(), "my.cnf")
		must(t, os.WriteFile(file, []byte(content), 0o600))
		src, err := source.Build(mysqldump.Config{
			SourceBase: config.SourceBase{Type: typ, ID: "rights"},
			Config: mysqlconn.Config{BinDir: &m.bin, Host: &m.socket, Port: &port,
				User: &user, Password: mysqlRightsRef, Client: &client, DefaultsFile: &file},
			DatabasesInclude: []string{mysqlTriggersA}, Globals: new(bool)})
		must(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
		var records bytes.Buffer
		dst := t.TempDir()
		_, err = src.Run(ctx, &source.Runtime{
			Log:       slog.New(slog.NewTextHandler(&records, nil)),
			Transport: transport.NewLocal(),
			Secrets:   connSecrets{mysqlRightsRef: mysqlRightsPassword}}, dst)
		cancel()
		log := m.redact(records.String())
		_, readErr := os.Stat(filepath.Join(dst, mysqlTriggersA+".sql"))
		// A client without init-command-add fails on the option itself.
		want := mysqlTriggersMissing
		if strings.Contains(log, "unknown variable 'init-command-add") {
			want = "init-command-add"
		}
		if err == nil || !os.IsNotExist(readErr) || !strings.Contains(log, want) {
			t.Errorf("%q: Run() error = %v, dump %v, log %s", content, err, readErr, log)
		}
	}
}

// testMysqlTriggersLines checks with both clients databases with a line break in the
// name: an account without TRIGGER on its row of the name fails, and one with the right
// on a pattern only fails or gets it.
func testMysqlTriggersLines(t *testing.T, m *mysqlServer) {
	t.Helper()
	routines, _ := mysqlTriggersRight(m)
	for suffix, br := range map[string]string{"lf": "\n", "crlf": "\r\n"} {
		database := "it_lines" + br + suffix
		quoted := mysqlIdent(database)
		ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
		// Without --binary-mode the client drops the carriage return of a line of stdin.
		_, err := m.query(ctx, "root", m.rootPassword, "", "CREATE DATABASE "+quoted+";\n",
			"--socket="+m.socket, "--binary-mode")
		if err != nil {
			cancel()
			t.Logf("the server rejects the database %q: %v", database, err)
			continue
		}
		pattern := "`it\\_lines%`.*"
		exact := "`it\\_lines" + br + suffix + "`.*"
		_, err = m.query(ctx, "root", m.rootPassword, "", "CREATE TABLE "+quoted+
			".t1 (a INT);\nCREATE TRIGGER "+quoted+".tr1 BEFORE INSERT ON "+quoted+
			".t1 FOR EACH ROW SET @"+mysqlTriggersFirst+" = 1;\n"+
			mysqlTriggersUser("it_row_"+suffix, nil, routines,
				"SELECT, SHOW VIEW, EVENT ON "+exact, "TRIGGER ON "+pattern)+
			mysqlTriggersUser("it_wide_"+suffix, nil, routines,
				"SELECT, SHOW VIEW, EVENT, TRIGGER ON "+pattern),
			"--socket="+m.socket, "--binary-mode")
		cancel()
		must(t, err)
		for _, client := range []string{mysqlconn.ClientMysql, mysqlconn.ClientDriver} {
			for _, user := range []string{"it_row_" + suffix, "it_wide_" + suffix} {
				dst, log, err := mysqlRightsRun{client: client, user: user,
					password: mysqlRightsPassword, include: []string{database}}.run(t, m)
				dumps, globErr := filepath.Glob(filepath.Join(dst, "*.sql"))
				must(t, globErr)
				for _, file := range dumps {
					dump, readErr := os.ReadFile(file)
					must(t, readErr)
					if !bytes.Contains(dump, []byte(mysqlTriggersFirst)) {
						t.Errorf("client %s, %s: dump of %q lacks the trigger", client, user,
							database)
					}
				}
				failed := err != nil && len(dumps) == 0
				if strings.HasPrefix(user, "it_row_") {
					if !failed || !strings.Contains(log, mysqlTriggersMissing) {
						t.Errorf("client %s, %s: Run() error = %v, log %s", client, user, err, log)
					}
				} else if !failed && (err != nil || len(dumps) != 1) {
					t.Errorf("client %s, %s: Run() error = %v, dumps %q, log %s", client, user,
						err, dumps, log)
				}
				t.Logf("client %s, %s: error %v, dumps %d", client, user, err, len(dumps))
			}
		}
	}
}

// testMysqlTriggers runs the cases with both clients.
func testMysqlTriggers(t *testing.T, m *mysqlServer, tests []mysqlTriggersCase) {
	t.Helper()
	for _, client := range []string{mysqlconn.ClientMysql, mysqlconn.ClientDriver} {
		for _, tt := range tests {
			var include []string
			for database := range tt.failed {
				include = append(include, database)
			}
			include = slices.Concat(include, tt.whole, tt.without)
			dst, log, err := mysqlRightsRun{client: client, user: tt.user,
				password: mysqlRightsPassword, include: include, args: tt.args}.run(t, m)
			if (err != nil) != (len(tt.failed) > 0) {
				t.Errorf("client %s, %s: Run() error = %v, log %s", client, tt.name, err, log)
			}
			for database, parts := range tt.failed {
				if _, err := os.Stat(filepath.Join(dst, database+".sql")); !os.IsNotExist(err) {
					t.Errorf("client %s, %s: dump of %s: %v, want none", client, tt.name, database,
						err)
				}
				pattern := `source item failed.*item=` + database + ` `
				for _, part := range parts {
					pattern += ".*" + regexp.QuoteMeta(part)
				}
				if !regexp.MustCompile(pattern).MatchString(log) {
					t.Errorf("client %s, %s: log %s, want %s", client, tt.name, log, pattern)
				}
			}
			for i, database := range slices.Concat(tt.whole, tt.without) {
				dump, err := os.ReadFile(filepath.Join(dst, database+".sql"))
				if err != nil {
					t.Errorf("client %s, %s: %v, log %s", client, tt.name, err, log)
					continue
				}
				for body, want := range map[string]bool{mysqlTriggersRoutine: true,
					mysqlTriggersFirst:  i < len(tt.whole),
					mysqlTriggersSecond: i < len(tt.whole)} {
					if bytes.Contains(dump, []byte(body)) != want {
						t.Errorf("client %s, %s: dump of %s has %s: %v", client, tt.name, database,
							body, !want)
					}
				}
			}
		}
	}
}
