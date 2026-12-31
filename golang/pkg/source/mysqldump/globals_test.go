// cspell:ignore infoschema mariadb mysqlconn mysqldump

package mysqldump

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

// fakeHash is the hash of the password in the rows of the tests: it must reach
// _globals.sql and no record or error.
const fakeHash = "0xFA4E5EC4E7"

// globalsText returns the text of _globals.sql with the statements of the sections.
func globalsText(creates, grants, defaults []string) string {
	var b strings.Builder
	b.WriteString("-- Accounts, grants and default roles of the server.\n" +
		"-- Load this file after the dumps of the databases: a grant on a table, a column\n" +
		"-- or a routine needs the object. The rows below load with utf8mb4 and an empty\n" +
		"-- sql_mode.\n" +
		"SET NAMES utf8mb4;\n" +
		"SET SESSION sql_mode = '';\n")
	for _, s := range []struct {
		title      string
		statements []string
	}{{"Accounts", creates}, {"Grants", grants}, {"Default roles", defaults}} {
		b.WriteString("\n-- " + s.title + "\n")
		for _, st := range s.statements {
			b.WriteString(st + ";\n")
		}
	}
	b.WriteString("\n-- Dump completed\n")
	return b.String()
}

func Test_globalsSQL(t *testing.T) {
	mysqlApp := mysqlconn.Account{User: "app", Host: "%",
		Create: "CREATE USER `app`@`%` IDENTIFIED WITH 'caching_sha2_password' AS " +
			fakeHash + " DEFAULT ROLE `reader`@`%`,`zz top`@`%` REQUIRE NONE PASSWORD " +
			"EXPIRE DEFAULT ACCOUNT UNLOCK",
		Grants: []string{"GRANT USAGE ON *.* TO `app`@`%`",
			"GRANT `reader`@`%`,`zz top`@`%` TO `app`@`%`"}}
	mysqlReader := mysqlconn.Account{User: "reader", Host: "%",
		Create: "CREATE USER `reader`@`%` IDENTIFIED WITH 'caching_sha2_password' " +
			"REQUIRE NONE PASSWORD EXPIRE ACCOUNT LOCK",
		Grants: []string{"GRANT SELECT ON `db`.* TO `reader`@`%`",
			"REVOKE SELECT ON `db`.`secret` FROM `reader`@`%`"}}
	internal := func(user string) mysqlconn.Account {
		return mysqlconn.Account{User: user, Host: "localhost",
			Create: "CREATE USER `" + user + "`@`localhost` ACCOUNT LOCK",
			Grants: []string{"GRANT USAGE ON *.* TO `" + user + "`@`localhost`"}}
	}
	sysAny := mysqlconn.Account{User: "mysql.sys", Host: "%",
		Create: "CREATE USER `mysql.sys`@`%`",
		Grants: []string{"GRANT USAGE ON *.* TO `mysql.sys`@`%`"}}
	mariaReader := mysqlconn.Account{User: "reader", Role: true,
		Grants: []string{"GRANT USAGE ON *.* TO `reader`",
			"GRANT SELECT ON `db`.* TO `reader`"}}
	mariaPublic := mysqlconn.Account{User: "PUBLIC", Role: true,
		Grants: []string{"GRANT SELECT ON `db`.`t` TO PUBLIC"}}
	mariaApp := mysqlconn.Account{User: "app", Host: "%",
		Create: "CREATE USER `app`@`%` IDENTIFIED BY PASSWORD '*" + fakeHash + "'",
		Grants: []string{"GRANT `reader` TO `app`@`%`",
			"GRANT USAGE ON *.* TO `app`@`%` IDENTIFIED BY PASSWORD '*" + fakeHash + "'",
			"SET DEFAULT ROLE `reader` FOR `app`@`%`"}}
	tests := []struct {
		name     string
		family   mysqlconn.Family
		accounts []mysqlconn.Account
		want     string
		wantErr  error
	}{
		{name: "no accounts", family: mysqlconn.FamilyMySQL,
			want: globalsText(nil, nil, nil)},
		{
			name:   "mysql",
			family: mysqlconn.FamilyMySQL,
			accounts: []mysqlconn.Account{mysqlApp, internal("mysql.infoschema"),
				internal("mysql.session"), internal("mysql.sys"), sysAny, mysqlReader},
			want: globalsText([]string{
				"CREATE USER IF NOT EXISTS `app`@`%` IDENTIFIED WITH " +
					"'caching_sha2_password' AS " + fakeHash + " REQUIRE NONE PASSWORD " +
					"EXPIRE DEFAULT ACCOUNT UNLOCK",
				"CREATE USER IF NOT EXISTS `mysql.sys`@`%`",
				"CREATE USER IF NOT EXISTS `reader`@`%` IDENTIFIED WITH " +
					"'caching_sha2_password' REQUIRE NONE PASSWORD EXPIRE ACCOUNT LOCK",
			}, []string{
				"GRANT USAGE ON *.* TO `app`@`%`",
				"GRANT `reader`@`%`,`zz top`@`%` TO `app`@`%`",
				"GRANT USAGE ON *.* TO `mysql.sys`@`%`",
				"GRANT SELECT ON `db`.* TO `reader`@`%`",
				"REVOKE SELECT ON `db`.`secret` FROM `reader`@`%`",
			}, []string{"SET DEFAULT ROLE `reader`@`%`,`zz top`@`%` TO `app`@`%`"}),
		},
		{
			name:   "mariadb",
			family: mysqlconn.FamilyMariaDB,
			accounts: []mysqlconn.Account{mariaPublic, mariaApp, internal("mariadb.sys"),
				internal("mysql.sys"), mariaReader},
			want: globalsText([]string{
				"CREATE ROLE IF NOT EXISTS `reader`",
				"CREATE USER IF NOT EXISTS `app`@`%` IDENTIFIED BY PASSWORD '*" +
					fakeHash + "'",
				"CREATE USER IF NOT EXISTS `mysql.sys`@`localhost` ACCOUNT LOCK",
			}, []string{
				"GRANT SELECT ON `db`.`t` TO PUBLIC",
				"GRANT USAGE ON *.* TO `reader`",
				"GRANT SELECT ON `db`.* TO `reader`",
				"GRANT `reader` TO `app`@`%`",
				"GRANT USAGE ON *.* TO `app`@`%` IDENTIFIED BY PASSWORD '*" + fakeHash + "'",
				"GRANT USAGE ON *.* TO `mysql.sys`@`localhost`",
			}, []string{"SET DEFAULT ROLE `reader` FOR `app`@`%`"}),
		},
		{
			name:   "row without CREATE USER",
			family: mysqlconn.FamilyMySQL,
			accounts: []mysqlconn.Account{{User: "app", Host: "%",
				Create: "ALTER USER `app`@`%` AS " + fakeHash}},
			wantErr: errCreateRow,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := globalsSQL(tt.family, tt.accounts)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("globalsSQL() error = %v, want %v", err, tt.wantErr)
			}
			if err != nil {
				if strings.Contains(err.Error(), fakeHash) {
					t.Errorf("globalsSQL() error = %v, want no hash in it", err)
				}
				return
			}
			if string(got) != tt.want {
				t.Errorf("globalsSQL() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_cutDefaultRole(t *testing.T) {
	tests := []struct {
		name      string
		create    string
		wantRest  string
		wantRoles string
	}{
		{name: "none", create: "`u`@`%` REQUIRE NONE ACCOUNT LOCK",
			wantRest: "`u`@`%` REQUIRE NONE ACCOUNT LOCK"},
		{name: "one role", create: "`u`@`%` AS 0x41 DEFAULT ROLE `r`@`%` REQUIRE NONE",
			wantRest: "`u`@`%` AS 0x41 REQUIRE NONE", wantRoles: "`r`@`%`"},
		{name: "roles with spaces and backticks",
			create:   "`u`@`%` DEFAULT ROLE `r 1`@`%`,`r``2`@`h x` REQUIRE NONE",
			wantRest: "`u`@`%` REQUIRE NONE", wantRoles: "`r 1`@`%`,`r``2`@`h x`"},
		{name: "clause in the names and the hash",
			create: "` DEFAULT ROLE `@`%` IDENTIFIED WITH 'p' AS ' DEFAULT ROLE \\' x' " +
				"REQUIRE NONE",
			wantRest: "` DEFAULT ROLE `@`%` IDENTIFIED WITH 'p' AS ' DEFAULT ROLE \\' x' " +
				"REQUIRE NONE"},
		{name: "clause at the end", create: "`u`@`%` DEFAULT ROLE `r`@`%`",
			wantRest: "`u`@`%`", wantRoles: "`r`@`%`"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotRest, gotRoles := cutDefaultRole(tt.create)
			if gotRest != tt.wantRest {
				t.Errorf("cutDefaultRole() rest = %q, want %q", gotRest, tt.wantRest)
			}
			if gotRoles != tt.wantRoles {
				t.Errorf("cutDefaultRole() roles = %q, want %q", gotRoles, tt.wantRoles)
			}
		})
	}
}

// globalsBatch returns the output of the second run of the client for the account
// app@% of MySQL with the row of SHOW CREATE USER.
func globalsBatch(create string) []byte {
	return []byte("--- separator ---\n617070:25:N:::\n--- separator ---\n" + create +
		"\n--- separator ---\nGRANT USAGE ON *.* TO `app`@`%`\n--- separator ---\n")
}

func TestSource_Run_globals(t *testing.T) {
	create := "CREATE USER `app`@`%` IDENTIFIED WITH 'caching_sha2_password' AS " +
		fakeHash + " REQUIRE NONE"
	wantFile := globalsText([]string{"CREATE USER IF NOT EXISTS `app`@`%` IDENTIFIED " +
		"WITH 'caching_sha2_password' AS " + fakeHash + " REQUIRE NONE"},
		[]string{"GRANT USAGE ON *.* TO `app`@`%`"}, nil)
	denied := "ERROR 1044 (42000) at line 3: Access denied for user 'backup'@'%' to " +
		"database 'mysql'\n"
	tests := []struct {
		name        string
		globals     *bool
		batch       *outcome
		wantFile    string // content of _globals.sql after the run
		wantErr     []string
		wantRecords map[string]int // records of the item _globals by message
	}{
		{name: "dumped", globals: ptr(true),
			batch: &outcome{stdout: globalsBatch(create)}, wantFile: wantFile,
			wantRecords: map[string]int{"source item completed": 1}},
		{name: "missing privilege", globals: ptr(true),
			batch:    &outcome{stderr: denied, code: 1},
			wantFile: "old", wantErr: []string{"_globals: ", "1044"},
			wantRecords: map[string]int{"source item failed": 1}},
		{name: "unexpected row", globals: ptr(true),
			batch:    &outcome{stdout: globalsBatch("ALTER USER x AS " + fakeHash)},
			wantFile: "old", wantErr: []string{"_globals: ", errCreateRow.Error()},
			wantRecords: map[string]int{"source item failed": 1}},
		{name: "off", globals: ptr(false), wantFile: "<absent>",
			wantRecords: map[string]int{"source item removed": 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t, TypeMySQL)
			f.databases = []string{"alpha"}
			f.outcomes = map[string]outcome{"alpha": {stdout: sqlDump("alpha")}}
			f.accounts = []string{"617070:25:N:::"}
			f.batch = tt.batch
			dst := t.TempDir()
			file := filepath.Join(dst, "_globals.sql")
			writeFile(t, file, "old")
			writeFile(t, file+".part", "part")
			report, rec, err := runWith(context.Background(), t, Config{Globals: tt.globals},
				f, dst)
			if tt.wantErr == nil && err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			for _, want := range tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("Source.Run() error = %v, want it to hold %q", err, want)
				}
			}
			if err != nil && strings.Contains(err.Error(), fakeHash) {
				t.Errorf("Source.Run() error = %v, want no hash in it", err)
			}
			if got := readFile(t, file); got != tt.wantFile {
				t.Errorf("_globals.sql = %q, want %q", got, tt.wantFile)
			}
			if got := readFile(t, filepath.Join(dst, "alpha.sql")); got !=
				string(sqlDump("alpha")) {
				t.Errorf("alpha.sql = %q, want the dump", got)
			}
			if strings.Contains(rec.buf.String(), fakeHash) {
				t.Errorf("records hold the hash: %s", rec.buf.String())
			}
			for _, msg := range []string{"source item completed", "source item failed",
				"source item removed"} {
				n := 0
				for _, r := range rec.records(t, msg) {
					if r["item"] == "_globals" {
						n++
					}
				}
				if n != tt.wantRecords[msg] {
					t.Errorf("records %s of _globals = %d, want %d", msg, n,
						tt.wantRecords[msg])
				}
			}
			if tt.wantFile != wantFile {
				return
			}
			info, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("mode of _globals.sql = %v, want 0600", info.Mode().Perm())
			}
			if len(report.Artifacts) != 2 ||
				report.Artifacts[0] != artifact(dst, "_globals.sql", []byte(wantFile)) {
				t.Errorf("Source.Run() artifacts = %#v, want _globals.sql first",
					report.Artifacts)
			}
			if got := entries(t, dst); !slices.Equal(got, []string{"_globals.sql",
				"alpha.sql"}) {
				t.Errorf("dst holds %v, want _globals.sql and alpha.sql", got)
			}
			if _, _, err := runWith(context.Background(), t, Config{Globals: tt.globals}, f,
				dst); err != nil {
				t.Fatalf("second Source.Run() error = %v", err)
			}
			if got := readFile(t, file); got != wantFile {
				t.Errorf("_globals.sql of the second run = %q, want %q", got, wantFile)
			}
		})
	}
}
