//go:build integration && linux

package integration

// cspell:ignore ecdhe infoschema mariadb mysqlconn mysqldump noacl zrole

import (
	"context"
	"fmt"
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

// References of the passwords of the sources of TestMysqlGlobals.
const (
	mysqlGlobalsBackupRef = secret.Ref("it:globals-backup")
	mysqlGlobalsNoACLRef  = secret.Ref("it:globals-noacl")
)

// Passwords of the accounts that TestMysqlGlobals creates.
const (
	mysqlGlobalsAppPassword   = "it-app-pass-1"
	mysqlGlobalsOddPassword   = "it-odd-pass-2"
	mysqlGlobalsNoACLPassword = "it-noacl-pass-3"
)

// mysqlGlobalsObjects creates the objects of the grants on a server: the restore loads
// _globals.sql after them.
const mysqlGlobalsObjects = "CREATE DATABASE it_globals;\n" +
	"CREATE TABLE it_globals.t (a INT, b INT);\n" +
	"INSERT INTO it_globals.t VALUES (7, 0);\n" +
	"CREATE PROCEDURE it_globals.p() SELECT 1;\n"

// mysqlGlobalsOdd is the user and the host of the account with quotes, a backtick, a
// backslash and spaces in its name.
var mysqlGlobalsOdd = [2]string{"it o'dd`\\x", "h o%"}

// mysqlGlobalsTLS is the account with the values of REQUIRE that MySQL prints in SHOW
// CREATE USER as they are: quotes, a backslash, UTF-8 and bytes beyond ASCII as OpenSSL
// writes them.
var mysqlGlobalsTLS = mysqlString("it_tls") + "@" + mysqlString("%")

// mysqlGlobalsAccounts returns the script of the accounts of the test on the source of
// the family: the user it_app sorts before its default role it_zrole.
func mysqlGlobalsAccounts(mariadb bool) string {
	app := mysqlString("it_app") + "@" + mysqlString("%")
	odd := mysqlString(mysqlGlobalsOdd[0]) + "@" + mysqlString(mysqlGlobalsOdd[1])
	noacl := mysqlString("it_noacl") + "@" + mysqlString("%")
	role, defaultRole := mysqlString("it_zrole")+"@"+mysqlString("%"), "TO"
	if mariadb {
		role, defaultRole = "it_zrole", "FOR"
	}
	script := "CREATE ROLE " + role + ";\n" +
		"GRANT SELECT ON it_globals.* TO " + role + ";\n" +
		"CREATE USER " + app + " IDENTIFIED BY " + mysqlString(mysqlGlobalsAppPassword) +
		";\n" +
		"GRANT " + role + " TO " + app + ";\n" +
		"SET DEFAULT ROLE " + role + " " + defaultRole + " " + app + ";\n" +
		"GRANT UPDATE (b) ON it_globals.t TO " + app + ";\n" +
		"GRANT EXECUTE ON PROCEDURE it_globals.p TO " + app + ";\n" +
		"CREATE USER " + odd + " IDENTIFIED BY " + mysqlString(mysqlGlobalsOddPassword) +
		";\n" +
		"GRANT SELECT ON it_globals.t TO " + odd + ";\n" +
		"CREATE USER " + noacl + " IDENTIFIED BY " +
		mysqlString(mysqlGlobalsNoACLPassword) + ";\n" +
		"GRANT SELECT ON it_globals.* TO " + noacl + ";\n" +
		"CREATE USER " + mysqlGlobalsTLS + " REQUIRE SUBJECT " +
		mysqlString(`/CN=it ü \xC3\xBC/O=Let's`) + " AND ISSUER " +
		mysqlString("/O=Let's Encrypt") + " AND CIPHER " +
		mysqlString("ECDHE-RSA-AES256-GCM-SHA384") + ";\n"
	if mariadb {
		script += "GRANT SELECT ON it_globals.t TO PUBLIC;\n"
	}
	return script
}

// mysqlGlobalsShown returns the accounts whose SHOW GRANTS the restore must keep.
func mysqlGlobalsShown(mariadb bool) []string {
	shown := []string{mysqlString("it_app") + "@" + mysqlString("%"),
		mysqlString(mysqlGlobalsOdd[0]) + "@" + mysqlString(mysqlGlobalsOdd[1])}
	if mariadb {
		return append(shown, "it_zrole", "PUBLIC")
	}
	return append(shown, mysqlString("it_zrole")+"@"+mysqlString("%"))
}

// TestMysqlGlobals checks _globals.sql on every version of the stand with both clients:
// the same file from both and from a rerun, its restore with the default role, the
// refusal without the privileges and globals: false.
func TestMysqlGlobals(t *testing.T) {
	s := newMysqlStand(t)
	mysqldump.Register()
	for _, kind := range s.servers {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			testMysqlGlobals(t, s, kind)
		})
	}
}

// mysqlGlobalsSource returns the source of the family of m over its socket with the
// client, the user and globals.
func mysqlGlobalsSource(t *testing.T, m *mysqlServer, client, user string,
	ref secret.Ref, globals *bool) source.Source {
	t.Helper()
	typ := mysqldump.TypeMySQL
	if m.family.mariadb {
		typ = mysqldump.TypeMariaDB
	}
	port := mysqlClosedPort
	src, err := source.Build(mysqldump.Config{
		SourceBase: config.SourceBase{Type: typ, ID: "globals"},
		Config: mysqlconn.Config{BinDir: &m.bin, Host: &m.socket, Port: &port,
			User: &user, Password: ref, Client: &client},
		DatabasesInclude: []string{"it_globals"}, Globals: globals})
	must(t, err)
	return src
}

// mysqlGlobalsRun runs src in dst with the passwords of m and returns its error.
func mysqlGlobalsRun(t *testing.T, m *mysqlServer, src source.Source, dst string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	rt := &source.Runtime{Log: slog.New(slog.DiscardHandler),
		Transport: transport.NewLocal(), Secrets: connSecrets{
			mysqlGlobalsBackupRef: m.password,
			mysqlGlobalsNoACLRef:  mysqlGlobalsNoACLPassword}}
	_, err := src.Run(ctx, rt, dst)
	return err
}

// testMysqlGlobals is TestMysqlGlobals on a server of kind.
func testMysqlGlobals(t *testing.T, s *mysqlStand, kind mysqlKind) {
	m := s.start(t, kind)
	m.sql(t, "", mysqlGlobalsObjects+mysqlGlobalsAccounts(m.family.mariadb))
	files := map[string]string{}
	for _, client := range []string{mysqlconn.ClientMysql, mysqlconn.ClientDriver} {
		dst := t.TempDir()
		src := mysqlGlobalsSource(t, m, client, mysqlBackupUser, mysqlGlobalsBackupRef, nil)
		if err := mysqlGlobalsRun(t, m, src, dst); err != nil {
			t.Fatalf("client %s: Run() error = %s", client, m.redact(err.Error()))
		}
		file := filepath.Join(dst, "_globals.sql")
		data, err := os.ReadFile(file)
		must(t, err)
		info, err := os.Stat(file)
		must(t, err)
		if info.Mode().Perm() != 0o600 {
			t.Errorf("client %s: mode of _globals.sql = %v, want 0600", client,
				info.Mode().Perm())
		}
		text := string(data)
		if !strings.Contains(text, "CREATE USER IF NOT EXISTS `it_app`@`%`") ||
			!strings.HasSuffix(text, "\n-- Dump completed\n") {
			t.Errorf("client %s: _globals.sql lacks it_app or the marker", client)
		}
		for _, internal := range []string{"`mysql.sys`@`localhost`",
			"`mysql.session`@`localhost`", "`mysql.infoschema`@`localhost`",
			"`mariadb.sys`@`localhost`"} {
			if strings.Contains(text, internal) {
				t.Errorf("client %s: _globals.sql holds %s", client, internal)
			}
		}
		if err := mysqlGlobalsRun(t, m, src, dst); err != nil {
			t.Fatalf("client %s: second Run() error = %s", client, m.redact(err.Error()))
		}
		again, err := os.ReadFile(file)
		must(t, err)
		if string(again) != text {
			t.Errorf("client %s: _globals.sql of the second run differs at %s", client,
				mysqlGlobalsDiff(string(again), text))
		}
		files[client] = text
	}
	if files[mysqlconn.ClientMysql] != files[mysqlconn.ClientDriver] {
		t.Errorf("_globals.sql of the clients mysql and driver differs at %s",
			mysqlGlobalsDiff(files[mysqlconn.ClientMysql], files[mysqlconn.ClientDriver]))
	}
	testMysqlGlobalsRestore(t, s, m, files[mysqlconn.ClientMysql])
	testMysqlGlobalsRefusal(t, m)
}

// mysqlGlobalsDiff returns "line N", where N is the number of the first line in which a
// and b differ. The messages of the test show the number and not the lines: the rows
// of the accounts hold the hashes of the passwords.
func mysqlGlobalsDiff(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := range min(len(al), len(bl)) {
		if al[i] != bl[i] {
			return fmt.Sprintf("line %d", i+1)
		}
	}
	return fmt.Sprintf("line %d", min(len(al), len(bl))+1)
}

// testMysqlGlobalsRestore loads text into a new server of the kind of m after the
// objects of the grants and checks the login of it_app with its default role and the
// grants of the accounts of the test.
func testMysqlGlobalsRestore(t *testing.T, s *mysqlStand, m *mysqlServer, text string) {
	t.Helper()
	m2 := s.start(t, m.mysqlKind)
	m2.sql(t, "", mysqlGlobalsObjects+"FLUSH PRIVILEGES;\n")
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	if _, err := m2.query(ctx, "root", m2.rootPassword, "", text); err != nil {
		// The message of the server may quote a row of text with a hash.
		head := regexp.MustCompile(`ERROR \d+ \(\w+\)( at line \d+)?`)
		t.Fatalf("restore of _globals.sql: %q", head.FindString(err.Error()))
	}
	if m.family.mariadb {
		// The rows GRANT of MariaDB hold the hashes, which replace the passwords of the
		// accounts of the new server with those of m.
		m2.rootPassword, m2.password = m.rootPassword, m.password
	}
	out, err := m2.query(ctx, "it_app", mysqlGlobalsAppPassword, "",
		"SELECT CURRENT_ROLE();\nSELECT a FROM it_globals.t;\n")
	if err != nil {
		t.Fatalf("login of it_app into the restored server: %v", err)
	}
	if !strings.Contains(out, "it_zrole") || !strings.Contains(out, "7") {
		t.Errorf("CURRENT_ROLE() and the row of it_app = %q, want it_zrole and 7", out)
	}
	for _, account := range mysqlGlobalsShown(m.family.mariadb) {
		show := "SHOW GRANTS FOR " + account + ";\n"
		if got, want := m2.sql(t, "", show), m.sql(t, "", show); got != want {
			t.Errorf("%s of the restored server differs at %s", show,
				mysqlGlobalsDiff(got, want))
		}
	}
	show := "SHOW CREATE USER " + mysqlGlobalsTLS + ";\n"
	if got, want := m2.sql(t, "", show), m.sql(t, "", show); got != want {
		t.Errorf("%s of the restored server = %q, want %q", show, got, want)
	}
}

// testMysqlGlobalsRefusal checks on m that a user without SELECT on mysql gets the
// error of _globals and no file and that globals: false removes the previous file.
func testMysqlGlobalsRefusal(t *testing.T, m *mysqlServer) {
	t.Helper()
	for _, client := range []string{mysqlconn.ClientMysql, mysqlconn.ClientDriver} {
		dst := t.TempDir()
		src := mysqlGlobalsSource(t, m, client, "it_noacl", mysqlGlobalsNoACLRef, nil)
		err := mysqlGlobalsRun(t, m, src, dst)
		if err == nil || !strings.Contains(err.Error(), "_globals: ") {
			t.Errorf("client %s: Run() of it_noacl error = %v, want one of _globals",
				client, err)
		}
		if _, err := os.Stat(filepath.Join(dst, "_globals.sql")); err == nil {
			t.Errorf("client %s: _globals.sql of it_noacl exists", client)
		}
	}
	dst := t.TempDir()
	file := filepath.Join(dst, "_globals.sql")
	must(t, os.WriteFile(file, []byte("old"), 0o600))
	off := false
	src := mysqlGlobalsSource(t, m, mysqlconn.ClientMysql, mysqlBackupUser,
		mysqlGlobalsBackupRef, &off)
	if err := mysqlGlobalsRun(t, m, src, dst); err != nil {
		t.Fatalf("Run() with globals: false error = %s", m.redact(err.Error()))
	}
	if _, err := os.Stat(file); err == nil {
		t.Errorf("_globals.sql is left with globals: false")
	}
}
