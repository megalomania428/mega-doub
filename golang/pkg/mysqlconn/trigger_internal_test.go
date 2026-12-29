// cspell:ignore appsx mariadb mysqlconn

package mysqlconn

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestRoutineAccess_CheckTriggers(t *testing.T) {
	mysql := Version{Family: FamilyMySQL, Major: 8, Minor: 4}
	mariadb := Version{Family: FamilyMariaDB, Major: 10, Minor: 11}
	const all = "GRANT SELECT, TRIGGER ON *.* TO `u`@`%`"
	tests := []struct {
		name    string
		version Version
		// literal is the mode of partial_revokes.
		literal bool
		rows    []string
		// database is app_x when empty.
		database string
		wantErr  string // end of the error, empty for none
	}{
		{name: "mysql no rows", version: mysql, wantErr: "grant TRIGGER ON `app\\_x`.*"},
		{name: "mysql select and show routine", version: mysql,
			rows: []string{"GRANT SELECT ON *.* TO `u`@`%`",
				"GRANT SHOW_ROUTINE ON *.* TO `u`@`%`"}, wantErr: "TRIGGER ON `app\\_x`.*"},
		{name: "mysql server", version: mysql, rows: []string{all}},
		{name: "mysql all on the server", version: mysql,
			rows: []string{"GRANT ALL PRIVILEGES ON *.* TO `u`@`%`"}},
		{name: "mysql database", version: mysql,
			rows: []string{"GRANT SELECT ON *.* TO `u`@`%`",
				"GRANT TRIGGER ON `app_x`.* TO `u`@`%`"}},
		{name: "mysql all on the database", version: mysql,
			rows: []string{"GRANT ALL PRIVILEGES ON `app_x`.* TO `u`@`%`"}},
		{name: "mysql another database", version: mysql,
			rows:    []string{"GRANT TRIGGER ON `other`.* TO `u`@`%`"},
			wantErr: "TRIGGER ON `app\\_x`.*"},
		{name: "mysql tables", version: mysql,
			rows: []string{"GRANT SELECT ON *.* TO `u`@`%`",
				"GRANT TRIGGER ON `app_x`.`t1` TO `u`@`%`",
				"GRANT ALL PRIVILEGES ON `app_x`.`t2` TO `u`@`%`"},
			wantErr: "TRIGGER ON `app\\_x`.*"},
		{name: "mysql pattern", version: mysql,
			rows: []string{"GRANT TRIGGER ON `app\\_%`.* TO `u`@`%`"}},
		{name: "mysql one of two matching rows", version: mysql,
			rows: []string{"GRANT SELECT ON `app_x`.* TO `u`@`%`",
				"GRANT TRIGGER ON `app%`.* TO `u`@`%`"}, wantErr: "grant TRIGGER ON `app_x`.*"},
		{name: "hint of two rows of the account", version: mysql,
			rows: []string{"GRANT SELECT ON `app_x`.* TO `u`@`%`",
				"GRANT EVENT ON `app%`.* TO `u`@`%`"},
			wantErr: "grant TRIGGER ON `app_x`.* and ON `app%`.*"},
		{name: "hint without a matching row of the account", version: mysql,
			rows:    []string{"GRANT SELECT ON `other`.* TO `u`@`%`"},
			wantErr: "grant TRIGGER ON `app\\_x`.*"},
		{name: "hint beside rows of a role and public", version: mariadb,
			rows: []string{"GRANT SELECT ON `app_x`.* TO `r`",
				"GRANT EVENT ON `app%`.* TO PUBLIC"},
			wantErr: "grant TRIGGER ON `app\\_x`.*"},
		{name: "hint with literal names", version: mysql, literal: true,
			rows:    []string{"GRANT SELECT ON `app_x`.* TO `u`@`%`"},
			wantErr: "grant TRIGGER ON `app_x`.*"},
		{name: "literal pattern", version: mysql, literal: true,
			rows:    []string{"GRANT TRIGGER ON `app_%`.* TO `u`@`%`"},
			wantErr: "TRIGGER ON `app_x`.*"},
		{name: "literal escaped name", version: mysql, literal: true,
			rows:    []string{"GRANT TRIGGER ON `app\\_x`.* TO `u`@`%`"},
			wantErr: "TRIGGER ON `app_x`.*"},
		{name: "literal name beside a pattern", version: mysql, literal: true,
			rows: []string{"GRANT SELECT ON `app%`.* TO `u`@`%`",
				"GRANT TRIGGER ON `app_x`.* TO `u`@`%`"}},
		{name: "literal name with a backtick", version: mysql, literal: true,
			rows: []string{"GRANT TRIGGER ON `a``b`.* TO `u`@`%`"}, database: "a`b"},
		{name: "revoked", version: mysql, literal: true,
			rows:    []string{all, "REVOKE TRIGGER ON `app_x`.* FROM `u`@`%`"},
			wantErr: "TRIGGER ON `app_x`.*"},
		{name: "revoked in spite of a role on the database", version: mysql, literal: true,
			rows: []string{all, "GRANT TRIGGER ON `app_x`.* TO `u`@`%`",
				"REVOKE SELECT, TRIGGER ON `app_x`.* FROM `u`@`%`"},
			wantErr: "TRIGGER ON `app_x`.*"},
		{name: "select revoked", version: mysql, literal: true,
			rows: []string{all, "REVOKE SELECT ON `app_x`.* FROM `u`@`%`"}},
		{name: "revoked on a similar name", version: mysql, literal: true,
			rows:     []string{all, "REVOKE TRIGGER ON `app_x`.* FROM `u`@`%`"},
			database: "appsx"},
		{name: "broken revoke", version: mysql, literal: true,
			rows: []string{all, "REVOKE TRIGGER ON `app"}, wantErr: "TRIGGER ON `app_x`.*"},
		{name: "mariadb server", version: mariadb,
			rows: []string{"GRANT TRIGGER ON *.* TO `u`@`%` IDENTIFIED BY PASSWORD '*D8'"}},
		{name: "mariadb public", version: mariadb,
			rows: []string{"GRANT SELECT ON `app_x`.* TO `u`@`%`",
				"GRANT TRIGGER ON `app\\_x`.* TO PUBLIC"}},
		{name: "mariadb role", version: mariadb,
			rows: []string{"GRANT SELECT ON `app_x`.* TO `u`@`%`",
				"GRANT TRIGGER ON `app%`.* TO `r`"}},
		{name: "mariadb nested roles", version: mariadb,
			rows: []string{"GRANT `r` TO `u`@`%`", "GRANT `in` TO `r`",
				"GRANT SELECT ON `app\\_x`.* TO `r`", "GRANT TRIGGER ON `app%`.* TO `in`"},
			wantErr: "TRIGGER ON `app\\_x`.*"},
		{name: "mariadb nested roles beside the account", version: mariadb,
			rows: []string{"GRANT TRIGGER ON `app_x`.* TO `u`@`%`",
				"GRANT SELECT ON `app\\_x`.* TO `r`", "GRANT EVENT ON `app%`.* TO `in`"}},
		{name: "role of public hides the right of public", version: mariadb,
			rows: []string{"GRANT TRIGGER ON `app%`.* TO PUBLIC", "GRANT `r` TO PUBLIC",
				"GRANT SELECT ON `app\\_x`.* TO `r`"}, wantErr: "TRIGGER ON `app\\_x`.*"},
		{name: "role of public with an odd name", version: mariadb,
			rows: []string{"GRANT TRIGGER ON `app%`.* TO PUBLIC",
				"GRANT `a TO b@h ``c` TO PUBLIC WITH ADMIN OPTION",
				"GRANT SELECT ON `app\\_x`.* TO `a TO b@h ``c`"},
			wantErr: "TRIGGER ON `app\\_x`.*"},
		{name: "role of public hides the right of a role", version: mariadb,
			rows: []string{"GRANT TRIGGER ON `app%`.* TO `s`", "GRANT `r` TO PUBLIC",
				"GRANT SELECT ON `app\\_x`.* TO PUBLIC"}, wantErr: "TRIGGER ON `app\\_x`.*"},
		{name: "role of public and the right in every row", version: mariadb,
			rows: []string{"GRANT TRIGGER ON `app%`.* TO PUBLIC", "GRANT `r` TO PUBLIC",
				"GRANT TRIGGER ON `app\\_x`.* TO `r`"}},
		{name: "role named like a grant to public", version: mariadb,
			rows: []string{"GRANT `x TO PUBLIC` TO `u`@`%`",
				"GRANT TRIGGER ON `app%`.* TO PUBLIC",
				"GRANT SELECT ON `app\\_x`.* TO `x TO PUBLIC`"}},
		{name: "account beside a role of public", version: mariadb,
			rows: []string{"GRANT TRIGGER ON `app_x`.* TO `u`@`%`", "GRANT `r` TO PUBLIC",
				"GRANT SELECT ON `app\\_x`.* TO `r`"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			database := tt.database
			if database == "" {
				database = "app_x"
			}
			err := RoutineAccess{version: tt.version, literal: tt.literal,
				grants: parseGrants(tt.rows)}.CheckTriggers(database)
			if tt.wantErr == "" && err != nil || tt.wantErr != "" &&
				(err == nil || !strings.HasSuffix(err.Error(), tt.wantErr)) {
				t.Errorf("RoutineAccess.CheckTriggers() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func Test_quotedRows(t *testing.T) {
	const usage = "GRANT USAGE ON *.* TO `u`@`%`"
	grant := func(database string) string {
		return "GRANT SELECT ON `" + database + "`.* TO `u`@`%`"
	}
	revoke := func(database string) string {
		return "REVOKE SELECT ON `" + database + "`.* FROM `u`@`%`"
	}
	tests := []struct {
		name, out string
		want      []string
		wantErr   error
	}{
		{name: "nothing"},
		{name: "rows", out: "0\n" + usage + "\n\n", want: []string{"0", usage}},
		{name: "no line end", out: usage, want: []string{usage}},
		{name: "line feed in a grant", out: grant("a\nb") + "\n" + usage + "\n",
			want: []string{grant("a\nb"), usage}},
		{name: "crlf in a grant", out: grant("a\r\nb") + "\n" + usage + "\n",
			want: []string{grant("a\r\nb"), usage}},
		{name: "empty line in a name", out: grant("a\n\nb") + "\n",
			want: []string{grant("a\n\nb")}},
		{name: "line feed in a revoke", out: revoke("a\nb") + "\n",
			want: []string{revoke("a\nb")}},
		{name: "crlf in a revoke", out: revoke("a\r\nb") + "\n",
			want: []string{revoke("a\r\nb")}},
		{name: "doubled backtick", out: grant("a``\nb") + "\n",
			want: []string{grant("a``\nb")}},
		{name: "backtick in a string", out: usage + " IDENTIFIED BY '\\'`'\n" + usage + "\n",
			want: []string{usage + " IDENTIFIED BY '\\'`'", usage}},
		{name: "open string ends with its row", out: "x '\n" + usage + "\n",
			want: []string{"x '", usage}},
		{name: "name is not closed", out: "GRANT SELECT ON `a\nb\n", wantErr: errUnexpected},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := quotedRows(tt.out)
			if !slices.Equal(got, tt.want) || !errors.Is(err, tt.wantErr) {
				t.Errorf("quotedRows() = %q, %v, want %q, %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func Test_partialRevokes(t *testing.T) {
	tests := []struct {
		name    string
		rows    []string
		want    bool
		wantErr error
	}{
		{name: "off", rows: []string{"0", "GRANT"}},
		{name: "on", rows: []string{"1", "GRANT"}, want: true},
		{name: "no rows", wantErr: errUnexpected},
		{name: "a grant", rows: []string{"GRANT USAGE ON *.* TO `u`@`%`"},
			wantErr: errUnexpected},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := partialRevokes(tt.rows)
			if got != tt.want || !errors.Is(err, tt.wantErr) {
				t.Errorf("partialRevokes() = %v, %v, want %v, %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}
