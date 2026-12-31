// cspell:ignore mariadb mysqlconn procs

package mysqlconn

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// errDenied is the error of the server in the tests of collectAccounts.
var errDenied = errors.New("error 1044 (42000): access denied for user 'backup'@'%'")

func Test_collectAccounts(t *testing.T) {
	mysqlList := accountsQuery(FamilyMySQL)
	mariadbList := accountsQuery(FamilyMariaDB)
	objects := objectsQuery()
	create := "CREATE USER `app`@`%` IDENTIFIED WITH 'caching_sha2_password' AS 0xFA4E"
	requireCreate := "CREATE USER `app`@`%` REQUIRE SUBJECT '/O=Let's' CIPHER 'a\\b' " +
		"PASSWORD EXPIRE DEFAULT"
	tests := []struct {
		name        string
		family      Family
		rows        map[string][]string
		errs        map[string]error
		want        []Account
		wantQueries []string
		wantErr     string
	}{
		{
			name:   "mysql",
			family: FamilyMySQL,
			rows: map[string][]string{mysqlList: {"617070:25:N:::"},
				"SHOW CREATE USER `app`@`%`": {create},
				"SHOW GRANTS FOR `app`@`%`":  {"GRANT USAGE ON *.* TO `app`@`%`"}},
			want: []Account{{User: "app", Host: "%", Create: create,
				Grants: []string{"GRANT USAGE ON *.* TO `app`@`%`"}}},
			wantQueries: []string{plainMode, hexHashes, objects, mysqlList,
				"SHOW CREATE USER `app`@`%`", "SHOW GRANTS FOR `app`@`%`"},
		},
		{
			name:        "mariadb role without grants",
			family:      FamilyMariaDB,
			rows:        map[string][]string{mariadbList: {"72::Y:::"}},
			want:        []Account{{User: "r", Role: true}},
			wantQueries: []string{plainMode, objects, mariadbList, "SHOW GRANTS FOR `r`"},
		},
		{
			name:   "require",
			family: FamilyMySQL,
			rows: map[string][]string{mysqlList: {"617070:25:N:2F4F3D4C65742773::615C62"},
				"SHOW CREATE USER `app`@`%`": {requireCreate}},
			want: []Account{{User: "app", Host: "%", Create: "CREATE USER `app`@`%` " +
				"REQUIRE SUBJECT '/O=Let''s' CIPHER 'a\\\\b' PASSWORD EXPIRE DEFAULT"}},
			wantQueries: []string{plainMode, hexHashes, objects, mysqlList,
				"SHOW CREATE USER `app`@`%`", "SHOW GRANTS FOR `app`@`%`"},
		},
		{
			name:   "require not in the row",
			family: FamilyMySQL,
			rows: map[string][]string{mysqlList: {"617070:25:N:2F4F3D4C65742773::"},
				"SHOW CREATE USER `app`@`%`": {create}},
			wantErr: "show create user `app`@`%`: unexpected output",
		},
		{
			name:    "line break in an object",
			family:  FamilyMariaDB,
			rows:    map[string][]string{objects: {"640A62"}},
			wantErr: `object "d\nb": a line break in the name is not supported`,
		},
		{
			name:    "failed show",
			family:  FamilyMySQL,
			rows:    map[string][]string{mysqlList: {"617070:25:N:::"}},
			errs:    map[string]error{"SHOW CREATE USER `app`@`%`": errDenied},
			wantErr: "show create user `app`@`%`: " + errDenied.Error(),
		},
		{
			name:   "two rows of show create user",
			family: FamilyMySQL,
			rows: map[string][]string{mysqlList: {"617070:25:N:::"},
				"SHOW CREATE USER `app`@`%`": {create, create}},
			wantErr: "show create user `app`@`%`: unexpected output",
		},
		{
			name:    "failed list",
			family:  FamilyMariaDB,
			errs:    map[string]error{mariadbList: errDenied},
			wantErr: errDenied.Error(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var queries []string
			query := func(_ context.Context, q string) ([]string, error) {
				queries = append(queries, q)
				return tt.rows[q], tt.errs[q]
			}
			got, err := collectAccounts(context.Background(), tt.family, query)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("collectAccounts() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("collectAccounts() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("collectAccounts() = %#v, want %#v", got, tt.want)
			}
			if !slices.Equal(queries, tt.wantQueries) {
				t.Errorf("queries = %q, want %q", queries, tt.wantQueries)
			}
		})
	}
}

func Test_batchError(t *testing.T) {
	errExit := errors.New("exit status 1")
	script := "SET SESSION sql_mode = '';\nSHOW GRANTS FOR `app`@`%`;\n"
	tests := []struct {
		name   string
		failed string
		want   string
	}{
		{name: "statement", failed: "ERROR 1141 (42000) at line 2: no such grant",
			want: "SHOW GRANTS FOR `app`@`%`: ERROR 1141 (42000) at line 2: no such grant: " +
				"exit status 1"},
		{name: "line beyond the script", failed: "ERROR 1141 (42000) at line 9: no grant",
			want: "ERROR 1141 (42000) at line 9: no grant: exit status 1"},
		{name: "no row", want: "exit status 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := batchError(script, tt.failed, errExit)
			if err.Error() != tt.want || !errors.Is(err, errExit) {
				t.Errorf("batchError() = %v, want %q wrapping the error", err, tt.want)
			}
		})
	}
}

func TestAccount_Name(t *testing.T) {
	tests := []struct {
		name string
		a    Account
		want string
	}{
		{name: "account", a: Account{User: "a`b", Host: "h'o st"}, want: "`a``b`@`h'o st`"},
		{name: "empty user and host", a: Account{}, want: "``@``"},
		{name: "role", a: Account{User: "r 1", Role: true}, want: "`r 1`"},
		{name: "public", a: Account{User: "PUBLIC", Role: true}, want: "PUBLIC"},
		{name: "user named PUBLIC", a: Account{User: "PUBLIC", Host: "%"},
			want: "`PUBLIC`@`%`"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.a.Name(); got != tt.want {
				t.Errorf("Account.Name() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_parseAccounts(t *testing.T) {
	tests := []struct {
		name        string
		rows        []string
		want        []Account
		wantRequire []requireValues
		wantErr     string
	}{
		{name: "none", want: []Account{}, wantRequire: []requireValues{}},
		{name: "not hex", rows: []string{"6170 70:25:N:::", "617070:25:N:::"},
			wantErr: "unexpected output"},
		{name: "require not hex", rows: []string{"617070:25:N:7:58:58"},
			wantErr: "unexpected output"},
		{name: "decoded", rows: []string{"D18E:2532:N:2F4F3D61:2F434E3D62:58", "72::Y:::"},
			want: []Account{{User: "ю", Host: "%2"}, {User: "r", Role: true}},
			wantRequire: []requireValues{{subject: "/O=a", issuer: "/CN=b", cipher: "X"},
				{}}},
		{name: "three fields", rows: []string{"617070:25:N"}, wantErr: "unexpected output"},
		{name: "carriage return", rows: []string{"610D:25:N:::"},
			wantErr: `account "a\r"@"%": a line break in the name is not supported`},
		{name: "line feed in require", rows: []string{"617070:25:N::610A62:"},
			wantErr: `account "app"@"%": a line break in REQUIRE is not supported`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotRequire, err := parseAccounts(tt.rows)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("parseAccounts() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseAccounts() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) || !reflect.DeepEqual(gotRequire,
				tt.wantRequire) {
				t.Errorf("parseAccounts() = %#v, %#v, want %#v, %#v", got, gotRequire,
					tt.want, tt.wantRequire)
			}
		})
	}
}
