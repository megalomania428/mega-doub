// cspell:ignore appd appsx appд işlem İşlem mariadb mysqlconn procs

package mysqlconn

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestRoutineAccess_Check(t *testing.T) {
	mysql := Version{Family: FamilyMySQL, Major: 8, Minor: 4}
	old := Version{Family: FamilyMariaDB, Major: 10, Minor: 11}
	mariadb := Version{Family: FamilyMariaDB, Major: 11, Minor: 4}
	const usage = "GRANT PROCESS ON *.* TO `u`@`%` IDENTIFIED BY PASSWORD '*D8'"
	tests := []struct {
		name    string
		version Version
		rows    []string
		// database is app_x when empty.
		database string
		wantErr  string // part of the error, empty for none
	}{
		{name: "mysql no rows", version: mysql, wantErr: "SHOW_ROUTINE ON *.*"},
		{name: "mysql select", version: mysql,
			rows: []string{"GRANT SELECT, PROCESS ON *.* TO `u`@`%` WITH GRANT OPTION"}},
		{name: "mysql show routine", version: mysql,
			rows: []string{"GRANT PROCESS ON *.* TO `u`@`%`",
				"GRANT BACKUP_ADMIN,SHOW_ROUTINE ON *.* TO `u`@`%`"}},
		{name: "mysql all on the database", version: mysql,
			rows:    []string{"GRANT ALL PRIVILEGES ON `app_x`.* TO `u`@`%`"},
			wantErr: "SHOW_ROUTINE ON *.*"},
		{name: "mysql select on mysql", version: mysql,
			rows: []string{"GRANT SELECT ON `mysql`.* TO `u`@`%`"}, wantErr: "SHOW_ROUTINE"},
		{name: "mysql select revoked on the database", version: mysql,
			rows: []string{"GRANT SELECT ON *.* TO `u`@`%`",
				"REVOKE INSERT, SELECT ON `app_x`.* FROM `u`@`%`"}, wantErr: "SHOW_ROUTINE"},
		{name: "mysql select revoked on another database", version: mysql,
			rows: []string{"GRANT SELECT ON *.* TO `u`@`%`",
				"REVOKE SELECT ON `other`.* FROM `u`@`%`"}},
		{name: "mysql select revoked on the escaped name", version: mysql,
			rows: []string{"GRANT SELECT ON *.* TO `u`@`%`",
				"REVOKE SELECT ON `app\\_x`.* FROM `u`@`%`"}},
		{name: "mysql select revoked on a pattern", version: mysql,
			rows: []string{"GRANT SELECT ON *.* TO `u`@`%`",
				"REVOKE SELECT ON `app%`.* FROM `u`@`%`"}},
		{name: "mysql select revoked on a similar name", version: mysql,
			rows: []string{"GRANT SELECT ON *.* TO `u`@`%`",
				"REVOKE SELECT ON `app_x`.* FROM `u`@`%`"}, database: "app-x"},
		{name: "mysql all revoked on the database", version: mysql,
			rows: []string{"GRANT ALL PRIVILEGES ON *.* TO `u`@`%`",
				"REVOKE ALL PRIVILEGES ON `app_x`.* FROM `u`@`%`"}, wantErr: "SHOW_ROUTINE"},
		{name: "mysql insert revoked on the database", version: mysql,
			rows: []string{"GRANT SELECT ON *.* TO `u`@`%`",
				"REVOKE INSERT ON `app_x`.* FROM `u`@`%`"}},
		{name: "mysql select revoked and show routine", version: mysql,
			rows: []string{"GRANT SELECT ON *.* TO `u`@`%`",
				"REVOKE SELECT ON `app_x`.* FROM `u`@`%`", "GRANT SHOW_ROUTINE ON *.* TO `u`@`%`"}},
		{name: "mysql broken revoke", version: mysql,
			rows:    []string{"GRANT SELECT ON *.* TO `u`@`%`", "REVOKE SELECT ON `app"},
			wantErr: "SHOW_ROUTINE"},
		{name: "mysql role without its rights", version: mysql,
			rows:    []string{"GRANT USAGE ON *.* TO `u`@`%`", "GRANT `r`@`%` TO `u`@`%`"},
			wantErr: "SHOW_ROUTINE"},
		{name: "mariadb select", version: old,
			rows: []string{"GRANT SELECT ON *.* TO `u`@`%` IDENTIFIED BY PASSWORD '*D8'"}},
		{name: "mariadb all", version: old,
			rows: []string{"GRANT ALL PRIVILEGES ON *.* TO `u`@`%` WITH GRANT OPTION"}},
		{name: "mariadb mysql.proc", version: old,
			rows: []string{usage, "GRANT SELECT ON `mysql`.`proc` TO `u`@`%`"}},
		{name: "mariadb mysql.proc of a role", version: mariadb,
			rows: []string{"GRANT `r` TO `u`@`%`", usage, "GRANT USAGE ON *.* TO `r`",
				"GRANT SELECT ON `mysql`.`proc` TO `r`"}},
		{name: "mariadb mysql.proc of public", version: mariadb,
			rows: []string{usage, "GRANT SELECT ON `mysql`.`proc` TO PUBLIC"}},
		{name: "mariadb columns of mysql.proc", version: old,
			rows:    []string{"GRANT SELECT (`db`, `name`) ON `mysql`.`proc` TO `u`@`%`"},
			wantErr: "SELECT ON mysql.proc"},
		{name: "mariadb select on mysql", version: old,
			rows: []string{"GRANT SELECT ON `mysql`.* TO `u`@`%`"}},
		{name: "mariadb all on the database of the old series", version: old,
			rows:    []string{"GRANT ALL PRIVILEGES ON `app_x`.* TO `u`@`%`"},
			wantErr: "grant SELECT ON mysql.proc"},
		{name: "mariadb all on the database", version: mariadb,
			rows: []string{"GRANT ALL PRIVILEGES ON `app_x`.* TO `u`@`%`"}},
		{name: "mariadb show create routine", version: mariadb,
			rows: []string{"GRANT SHOW CREATE ROUTINE ON *.* TO `u`@`%`"}},
		{name: "mariadb show create routine on another database", version: mariadb,
			rows:    []string{"GRANT SHOW CREATE ROUTINE ON `other`.* TO `u`@`%`"},
			wantErr: "SHOW CREATE ROUTINE ON `app\\_x`.*"},
		{name: "mariadb show create routine on one routine", version: mariadb,
			rows:    []string{"GRANT SHOW CREATE ROUTINE ON PROCEDURE `app_x`.`p` TO `u`@`%`"},
			wantErr: "SHOW CREATE ROUTINE ON `app\\_x`.*"},
		{name: "mariadb escaped pattern", version: mariadb,
			rows: []string{"GRANT SHOW CREATE ROUTINE ON `app\\_%`.* TO `u`@`%`"}},
		{name: "mariadb escaped pattern of another name", version: mariadb,
			rows:     []string{"GRANT SHOW CREATE ROUTINE ON `app\\_%`.* TO `u`@`%`"},
			database: "appsx", wantErr: "SHOW CREATE ROUTINE ON `appsx`.*"},
		{name: "mariadb pattern behind the name", version: mariadb,
			rows: []string{"GRANT SHOW CREATE ROUTINE ON `app%`.* TO `u`@`%`",
				"GRANT SELECT ON `app_x`.* TO `u`@`%`"},
			wantErr: "or SHOW CREATE ROUTINE ON `app_x`.*"},
		{name: "mariadb two rows of the account", version: mariadb,
			rows: []string{"GRANT SELECT ON `app_x`.* TO `u`@`%`",
				"GRANT EVENT ON `app%`.* TO `u`@`%`"},
			wantErr: "or SHOW CREATE ROUTINE ON `app_x`.* and ON `app%`.*"},
		{name: "mariadb row of a role sets no target", version: mariadb,
			rows:    []string{"GRANT SELECT ON `app_x`.* TO `r`"},
			wantErr: "SHOW CREATE ROUTINE ON `app\\_x`.*"},
		{name: "mariadb role of public hides the right of public", version: mariadb,
			rows: []string{"GRANT SHOW CREATE ROUTINE ON `app%`.* TO PUBLIC",
				"GRANT `r` TO PUBLIC", "GRANT SELECT ON `app\\_x`.* TO `r`"},
			wantErr: "SHOW CREATE ROUTINE ON `app\\_x`.*"},
		{name: "mariadb role of public and the right in every row", version: mariadb,
			rows: []string{"GRANT SHOW CREATE ROUTINE ON `app%`.* TO PUBLIC",
				"GRANT `r` TO PUBLIC",
				"GRANT SHOW CREATE ROUTINE ON `app\\_x`.* TO `r`"}},
		{name: "mariadb database of a role", version: mariadb,
			rows: []string{"GRANT SELECT ON `app_x`.* TO `u`@`%`",
				"GRANT SHOW CREATE ROUTINE ON `app_x`.* TO `r`"}},
		{name: "mariadb nested roles", version: mariadb,
			rows: []string{"GRANT SELECT ON `app\\_x`.* TO `r`",
				"GRANT SHOW CREATE ROUTINE ON `app%`.* TO `in`"},
			wantErr: "SHOW CREATE ROUTINE ON `app\\_x`.*"},
		{name: "mariadb mysql of nested roles", version: old,
			rows: []string{"GRANT EVENT ON `mysql`.* TO `r`",
				"GRANT SELECT ON `my%`.* TO `in`"}, wantErr: "SELECT ON mysql.proc"},
		{name: "mariadb role and public", version: mariadb,
			rows: []string{"GRANT SELECT ON `app\\_x`.* TO `r`",
				"GRANT SHOW CREATE ROUTINE ON `app%`.* TO PUBLIC"}},
		{name: "mariadb role with @ in its name", version: mariadb,
			rows: []string{"GRANT SELECT ON `app\\_x`.* TO `r@h`",
				"GRANT SHOW CREATE ROUTINE ON `app%`.* TO `in`"},
			wantErr: "SHOW CREATE ROUTINE ON `app\\_x`.*"},
		{name: "mariadb name with a backtick and a dot", version: mariadb,
			rows:     []string{"GRANT SHOW CREATE ROUTINE ON `a``.* TO b`.* TO `u`@`%`"},
			database: "a`.* TO b"},
		// д is two bytes, and _ of a pattern is one byte.
		{name: "mariadb underscore and a two byte character", version: mariadb,
			rows:     []string{"GRANT SHOW CREATE ROUTINE ON `app_`.* TO `u`@`%`"},
			database: "appд", wantErr: "SHOW CREATE ROUTINE ON `appд`.*"},
		{name: "mariadb two underscores and a two byte character", version: mariadb,
			rows:     []string{"GRANT SHOW CREATE ROUTINE ON `app__`.* TO `u`@`%`"},
			database: "appд"},
		{name: "mariadb percent and a two byte character", version: mariadb,
			rows:     []string{"GRANT SHOW CREATE ROUTINE ON `app%`.* TO `u`@`%`"},
			database: "appд"},
		{name: "mariadb underscore and a one byte character", version: mariadb,
			rows:     []string{"GRANT SHOW CREATE ROUTINE ON `app_`.* TO `u`@`%`"},
			database: "appd"},
		{name: "mariadb escaped character beyond ascii", version: mariadb,
			rows:     []string{"GRANT SHOW CREATE ROUTINE ON `\\д_%`.* TO `u`@`%`"},
			database: "дaд"},
		{name: "mysql revoke of a pattern with a two byte character", version: mysql,
			rows: []string{"GRANT SELECT ON *.* TO `u`@`%`",
				"REVOKE SELECT ON `app__`.* FROM `u`@`%`"},
			database: "appд"},
		{name: "mysql revoke of one byte for two", version: mysql,
			rows: []string{"GRANT SELECT ON *.* TO `u`@`%`",
				"REVOKE SELECT ON `app_`.* FROM `u`@`%`"},
			database: "appд"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			database := tt.database
			if database == "" {
				database = "app_x"
			}
			err := RoutineAccess{version: tt.version, grants: parseGrants(tt.rows)}.
				Check(database)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("RoutineAccess.Check() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("RoutineAccess.Check() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func Test_fixRoutineGrants_userWidth(t *testing.T) {
	// The user д with its length, the host, the database д and the procedure p.
	row := func(length int) string {
		return "C390C2B4:D0B4:" + strconv.Itoa(length) + ":25:25:1:C390C2B4:D0B4:2:" +
			"70:70:1:PROCEDURE:Execute:0"
	}
	tests := []struct {
		name    string
		family  Family
		length  int
		account bool
		wantErr bool
	}{
		{name: "mysql two short", family: FamilyMySQL, length: 30},
		{name: "mysql two short with account", family: FamilyMySQL, length: 30,
			account: true},
		{name: "mysql one short", family: FamilyMySQL, length: 31, wantErr: true},
		{name: "mysql one short with account", family: FamilyMySQL, length: 31,
			account: true},
		{name: "mysql full", family: FamilyMySQL, length: 32, wantErr: true},
		{name: "mysql full with account", family: FamilyMySQL, length: 32, account: true,
			wantErr: true},
		{name: "mariadb two short", family: FamilyMariaDB, length: 126},
		{name: "mariadb one short", family: FamilyMariaDB, length: 127, wantErr: true},
		{name: "mariadb one short with account", family: FamilyMariaDB, length: 127,
			account: true},
		{name: "mariadb full with account", family: FamilyMariaDB, length: 128,
			account: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			accounts := []Account{{User: "app", Host: "%"}}
			if tt.account {
				accounts = append(accounts, Account{User: "д", Host: "%"})
			}
			err := fixRoutineGrants(tt.family, accounts, []string{row(tt.length)})
			if (err != nil) != tt.wantErr ||
				tt.wantErr && !strings.Contains(err.Error(), "User \"д\" of mysql.procs_priv") {
				t.Fatalf("fixRoutineGrants() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.account && !tt.wantErr && len(accounts[1].Grants) != 1 {
				t.Errorf("grants of д = %q, want one", accounts[1].Grants)
			}
		})
	}
}

func Test_sessionUser(t *testing.T) {
	tests := []struct {
		name    string
		rows    []string
		want    string
		wantErr error
	}{
		// backup@localhost, a@b@h and @localhost in HEX.
		{name: "user", rows: []string{"6261636B7570406C6F63616C686F7374", "GRANT"},
			want: "backup"},
		{name: "user with @", rows: []string{"6140624068"}, want: "a@b"},
		{name: "anonymous", rows: []string{"406C6F63616C686F7374"}, wantErr: errNoUser},
		{name: "no rows", wantErr: errUnexpected},
		{name: "not hex", rows: []string{"GRANT USAGE ON *.* TO `u`@`%`"},
			wantErr: errUnexpected},
		{name: "no @", rows: []string{"61"}, wantErr: errUnexpected},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := sessionUser(tt.rows)
			if got != tt.want || !errors.Is(err, tt.wantErr) {
				t.Errorf("sessionUser() = %q, %v, want %q, %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func Test_fixRoutineGrants(t *testing.T) {
	const (
		usage = "GRANT USAGE ON *.* TO `app`@`%`"
		ascii = "GRANT EXECUTE ON PROCEDURE `db`.`p` TO `app`@`%`"
		table = "GRANT SELECT ON `д`.`т` TO `app`@`%`"
		// Fields of the names in the table: д is stored as the characters Ð´.
		app     = "617070:617070:3:25:25:1:"
		wideDB  = "C390C2B4:D0B4:2:"
		p       = "70:70:1:"
		execute = "PROCEDURE:Execute:0"
		folded  = "PROCEDURE:Execute:1"
		// The databases Д and д and, in the table, the routines ъ and њ.
		upperDB = "C390E2809D:D094:2:"
		yer     = "C391C5A0:D18A:2:"
		nje     = "C391C5A1:D19A:2:"
		upperP  = "GRANT EXECUTE ON PROCEDURE `Д`.`p` TO `app`@`%`"
		lowerP  = "GRANT EXECUTE ON PROCEDURE `д`.`p` TO `app`@`%`"
		upperYe = "GRANT EXECUTE ON PROCEDURE `Д`.`ъ` TO `app`@`%`"
		lowerYe = "GRANT EXECUTE ON PROCEDURE `д`.`ъ` TO `app`@`%`"
		lowerNj = "GRANT EXECUTE ON PROCEDURE `д`.`њ` TO `app`@`%`"
	)
	accounts := func(grants ...string) []Account {
		return []Account{{User: "app", Host: "%", Grants: grants}}
	}
	tests := []struct {
		name     string
		family   Family
		accounts []Account
		rows     []string
		want     []Account
		wantErr  string
	}{
		{name: "nothing beyond ascii", family: FamilyMySQL, accounts: accounts(usage, ascii),
			want: accounts(usage, ascii)},
		{name: "damaged row", family: FamilyMySQL,
			accounts: accounts(usage, "GRANT EXECUTE ON PROCEDURE `Ð´`.`p` TO `app`@`%`", ascii,
				table),
			rows: []string{app + wideDB + p + execute},
			want: accounts(usage, ascii, table,
				"GRANT EXECUTE ON PROCEDURE `д`.`p` TO `app`@`%`")},
		{name: "damaged database in lower case", family: FamilyMySQL,
			accounts: accounts("GRANT EXECUTE ON PROCEDURE `ð´`.`p` TO `app`@`%`"),
			rows:     []string{app + wideDB + p + folded},
			want:     accounts(lowerP)},
		{name: "databases told apart by case", family: FamilyMariaDB,
			accounts: accounts(upperP, lowerP),
			rows:     []string{app + upperDB + p + execute, app + wideDB + p + execute},
			want:     accounts(upperP, lowerP)},
		{name: "damaged databases told apart by case", family: FamilyMariaDB,
			accounts: accounts("GRANT EXECUTE ON PROCEDURE `Ð”`.`p` TO `app`@`%`",
				"GRANT EXECUTE ON PROCEDURE `Ð´`.`p` TO `app`@`%`"),
			rows: []string{app + upperDB + p + execute, app + wideDB + p + execute},
			want: accounts(upperP, lowerP)},
		{name: "names merged in one of the databases", family: FamilyMariaDB,
			accounts: accounts(upperYe, lowerYe, lowerNj),
			rows:     []string{app + upperDB + yer + execute, app + wideDB + nje + execute},
			wantErr:  "`app`@`%`: mysql.procs_priv lacks a grant of SHOW GRANTS"},
		{name: "whole row before the flush", family: FamilyMariaDB,
			accounts: accounts("GRANT EXECUTE ON PACKAGE BODY `д`.`p` TO `app`@`%`"),
			rows:     []string{app + wideDB + p + "PACKAGE BODY:Execute,Alter Routine,Grant:0"},
			want: accounts("GRANT EXECUTE, ALTER ROUTINE ON PACKAGE BODY `д`.`p` TO " +
				"`app`@`%` WITH GRANT OPTION")},
		{name: "grant option only", family: FamilyMySQL, accounts: accounts(),
			rows: []string{app + wideDB + p + "FUNCTION:Grant:0"},
			want: accounts("GRANT USAGE ON FUNCTION `д`.`p` TO `app`@`%` WITH GRANT OPTION")},
		{name: "account beyond ascii without rows", family: FamilyMySQL,
			accounts: []Account{{User: "д", Host: "LocalHost"}},
			rows: []string{wideDB + "6C6F63616C686F7374:6C6F63616C686F7374:9:6462:6462:2:" + p +
				execute},
			want: []Account{{User: "д", Host: "LocalHost", Grants: []string{
				"GRANT EXECUTE ON PROCEDURE `db`.`p` TO `д`@`LocalHost`"}}}},
		{name: "role of mariadb", family: FamilyMariaDB,
			accounts: []Account{{User: "r", Role: true}},
			rows:     []string{"72:72:1:::0:" + wideDB + p + execute},
			want: []Account{{User: "r", Role: true, Grants: []string{
				"GRANT EXECUTE ON PROCEDURE `д`.`p` TO `r`"}}}},
		{name: "dropped account", family: FamilyMySQL, accounts: accounts(usage),
			rows: []string{"78:78:1:25:25:1:" + wideDB + p + execute}, want: accounts(usage)},
		{name: "name stored as it is", family: FamilyMySQL, accounts: accounts(),
			rows: []string{app + "D0B4::1:" + p + execute},
			want: accounts("GRANT EXECUTE ON PROCEDURE `д`.`p` TO `app`@`%`")},
		{name: "latin1 name stored as it is", family: FamilyMySQL, accounts: accounts(),
			rows: []string{app + "C3A9:E9:1:" + p + execute},
			want: accounts("GRANT EXECUTE ON PROCEDURE `é`.`p` TO `app`@`%`")},
		{name: "full column", family: FamilyMySQL, accounts: accounts(),
			rows:    []string{app + "C390C2B4:D0B4:64:" + p + execute},
			wantErr: "Db \"д\" of mysql.procs_priv: the server may have cut the name off"},
		{name: "full column of ascii", family: FamilyMySQL, accounts: accounts(),
			rows: []string{app + wideDB + "70:70:64:" + execute},
			want: accounts("GRANT EXECUTE ON PROCEDURE `д`.`p` TO `app`@`%`")},
		{name: "names merged in the table", family: FamilyMySQL,
			accounts: accounts("GRANT EXECUTE ON PROCEDURE `db`.`ъ` TO `app`@`%`",
				"GRANT EXECUTE ON PROCEDURE `db`.`њ` TO `app`@`%`"),
			rows:    []string{app + "6462:6462:2:C391C5A0:D18A:2:" + execute},
			wantErr: "`app`@`%`: mysql.procs_priv lacks a grant"},
		{name: "names merged in the table with a new grant", family: FamilyMySQL,
			accounts: accounts("GRANT EXECUTE ON PROCEDURE `db`.`ъ` TO `app`@`%`",
				"GRANT EXECUTE ON PROCEDURE `db`.`њ` TO `app`@`%`"),
			rows: []string{app + "6462:6462:2:C391C5A0:D18A:2:" + execute,
				app + wideDB + p + execute},
			wantErr: "`app`@`%`: mysql.procs_priv lacks a grant"},
		{name: "routine shown in lower case", family: FamilyMySQL,
			accounts: accounts("GRANT EXECUTE ON PROCEDURE `db`.`д` TO `app`@`%`"),
			rows:     []string{app + "6462:6462:2:C390E2809D:D094:2:" + execute},
			want:     accounts("GRANT EXECUTE ON PROCEDURE `db`.`Д` TO `app`@`%`")},
		{name: "full column stored as it is", family: FamilyMySQL, accounts: accounts(),
			rows:    []string{app + "D0B4::64:" + p + execute},
			wantErr: "Db \"д\" of mysql.procs_priv: the server may have cut the name off"},
		{name: "names without quotes", family: FamilyMariaDB,
			accounts: accounts("GRANT EXECUTE ON PROCEDURE Ð´.p TO app@`%`", ascii),
			rows:     []string{app + wideDB + p + execute},
			want:     accounts(ascii, lowerP)},
		{name: "database without quotes", family: FamilyMariaDB,
			accounts: accounts("GRANT EXECUTE ON PROCEDURE Ð´.`p` TO `app`@`%`"),
			rows:     []string{app + wideDB + p + execute}, want: accounts(lowerP)},
		{name: "routine without quotes", family: FamilyMariaDB,
			accounts: accounts("GRANT EXECUTE ON PROCEDURE `Ð´`.p TO `app`@`%`"),
			rows:     []string{app + wideDB + p + execute}, want: accounts(lowerP)},
		{name: "package body without quotes", family: FamilyMariaDB,
			accounts: accounts("GRANT EXECUTE ON PACKAGE BODY Ð´.p TO app@`%`"),
			rows:     []string{app + wideDB + p + "PACKAGE BODY:Execute:0"},
			want:     accounts("GRANT EXECUTE ON PACKAGE BODY `д`.`p` TO `app`@`%`")},
		{name: "package body is not a package", family: FamilyMariaDB,
			accounts: accounts("GRANT EXECUTE ON PACKAGE BODY Ð´.p TO app@`%`"),
			rows:     []string{app + wideDB + p + "PACKAGE:Execute:0"},
			wantErr:  "lacks a grant of SHOW GRANTS"},
		{name: "names without quotes merged in the table", family: FamilyMariaDB,
			accounts: accounts("GRANT EXECUTE ON PROCEDURE db.`ъ` TO app@`%`",
				"GRANT EXECUTE ON PROCEDURE db.`њ` TO app@`%`"),
			rows:    []string{app + "6462:6462:2:C391C5A0:D18A:2:" + execute},
			wantErr: "`app`@`%`: mysql.procs_priv lacks a grant"},
		{name: "names beyond ascii that do not parse", family: FamilyMariaDB,
			accounts: accounts("GRANT EXECUTE ON PROCEDURE Ð´ p TO app@`%`"),
			rows:     []string{app + wideDB + p + execute},
			wantErr:  "lacks a grant of SHOW GRANTS"},
		{name: "routine shown with i for dotted I", family: FamilyMariaDB,
			accounts: accounts("GRANT EXECUTE ON PROCEDURE `д`.`işlem` TO `app`@`%`"),
			rows: []string{app + wideDB + "C384C2B0C385C5B86C656D:C4B0C59F6C656D:9:" +
				execute},
			want: accounts("GRANT EXECUTE ON PROCEDURE `д`.`İşlem` TO `app`@`%`")},
		{name: "database shown with i for dotted I", family: FamilyMySQL,
			accounts: accounts("GRANT EXECUTE ON PROCEDURE `iд`.`p` TO `app`@`%`",
				"GRANT EXECUTE ON PROCEDURE `д`.`p` TO `app`@`%`"),
			rows: []string{app + "C384C2B0C390C2B4:C4B0D0B4:4:" + p + folded,
				app + wideDB + p + folded},
			want: accounts("GRANT EXECUTE ON PROCEDURE `İд`.`p` TO `app`@`%`", lowerP)},
		{name: "database two short of the width", family: FamilyMySQL, accounts: accounts(),
			rows: []string{app + "C390C2B4:D0B4:62:" + p + execute}, want: accounts(lowerP)},
		{name: "database one short of the width", family: FamilyMySQL, accounts: accounts(),
			rows:    []string{app + "C390C2B4:D0B4:63:" + p + execute},
			wantErr: "Db \"д\" of mysql.procs_priv: the server may have cut the name off"},
		{name: "routine two short of the width", family: FamilyMySQL, accounts: accounts(),
			rows: []string{app + wideDB + "C390C2B4:D0B4:62:" + execute},
			want: accounts("GRANT EXECUTE ON PROCEDURE `д`.`д` TO `app`@`%`")},
		{name: "routine one short of the width", family: FamilyMySQL, accounts: accounts(),
			rows:    []string{app + wideDB + "C390C2B4:D0B4:63:" + execute},
			wantErr: "Routine_name \"д\" of mysql.procs_priv"},
		{name: "routine of the full width", family: FamilyMySQL, accounts: accounts(),
			rows:    []string{app + wideDB + "C390C2B4:D0B4:64:" + execute},
			wantErr: "Routine_name \"д\" of mysql.procs_priv"},
		{name: "full column of ascii one short", family: FamilyMySQL, accounts: accounts(),
			rows: []string{app + wideDB + "70:70:63:" + execute},
			want: accounts(lowerP)},
		{name: "fields", family: FamilyMySQL, rows: []string{"x"},
			wantErr: "unexpected output"},
		{name: "type", family: FamilyMySQL,
			rows:    []string{app + wideDB + p + "TABLE:Execute:0"},
			wantErr: "unexpected output"},
		{name: "lower_case_table_names", family: FamilyMySQL,
			rows:    []string{app + wideDB + p + "PROCEDURE:Execute:3"},
			wantErr: "unexpected output"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := fixRoutineGrants(tt.family, tt.accounts, tt.rows)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("fixRoutineGrants() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("fixRoutineGrants() error = %v", err)
			}
			if !reflect.DeepEqual(tt.accounts, tt.want) {
				t.Errorf("accounts = %#v, want %#v", tt.accounts, tt.want)
			}
		})
	}
}
