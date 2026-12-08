// cspell:ignore dbname dumpall fdlhp pgconn pgdumpall pgx Sadmin tablespaces Vgrt

package pgdumpall

import (
	"reflect"
	"strconv"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
)

// forbiddenShort and forbiddenLong are the forbidden options of the part document with
// -g, -r and -t and their long forms; the cases of TestConfig_Validate check each.
var (
	forbiddenShort = "fdlhpUwW?Vgrt"
	forbiddenLong  = []string{"file", "dbname", "database", "host", "port", "username",
		"no-password", "password", "help", "version", "globals-only", "roles-only",
		"tablespaces-only"}
)

// problem returns the problem of args at index k with msg.
func problem(k int, msg string) config.Problem {
	return config.Problem{Path: "args[" + strconv.Itoa(k) + "]", Message: msg}
}

func TestConfig_Validate(t *testing.T) {
	type validateCase struct {
		name string
		c    Config
		want []config.Problem
	}
	tests := []validateCase{
		{name: "defaults", c: Config{}},
		{
			name: "allowed args",
			c: Config{Args: []string{"--clean", "--if-exists", "-E", "UTF8",
				"--restrict-key=abc", "--restrict-key", "abc", "--exclude-database",
				"template_db", "-s", "-a", "--no-role-passwords", "-Sadmin"}},
		},
		{
			name: "run on local",
			c:    Config{Config: pgconn.Config{RunOn: ptr(pgconn.RunOnLocal)}},
		},
		{
			name: "connection problem comes first",
			c:    Config{Config: pgconn.Config{Port: ptr(0)}, Args: []string{"-f", "x"}},
			want: []config.Problem{
				{Path: "port", Message: "must be from 1 to 65535"},
				problem(0, "option -f is not allowed"),
			},
		},
		{
			name: "abbreviation of a forbidden option",
			c:    Config{Args: []string{"--glob"}},
			want: []config.Problem{
				problem(0, "option --glob is an abbreviation of a long option")},
		},
		{
			name: "forbidden letter in a group",
			c:    Config{Args: []string{"-cg"}},
			want: []config.Problem{problem(0, "option -g is not allowed")},
		},
		{
			name: "missing value",
			c:    Config{Args: []string{"-E"}},
			want: []config.Problem{
				problem(0, "must be followed by the value of the option")},
		},
	}
	for _, r := range forbiddenShort {
		opt := "-" + string(r)
		tests = append(tests, validateCase{
			name: "short " + opt,
			c:    Config{Args: []string{opt}},
			want: []config.Problem{problem(0, "option "+opt+" is not allowed")},
		})
	}
	for _, name := range forbiddenLong {
		for _, arg := range []string{"--" + name, "--" + name + "=x"} {
			tests = append(tests, validateCase{
				name: "long " + arg,
				c:    Config{Args: []string{arg}},
				want: []config.Problem{problem(0, "option --"+name+" is not allowed")},
			})
		}
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.Validate(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Validate() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfig_Warnings(t *testing.T) {
	tests := []struct {
		name string
		c    Config
		want []config.Problem
	}{
		{name: "psql", c: Config{Config: pgconn.Config{RunAs: ptr("postgres")}}},
		{
			name: "pgx with run_as and without password",
			c: Config{Config: pgconn.Config{Client: ptr(pgconn.ClientPgx),
				RunAs: ptr("postgres")}},
			want: []config.Problem{{Path: "client",
				Message: "pgx cannot use peer authentication of run_as without password"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.Warnings(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Warnings() = %v, want %v", got, tt.want)
			}
		})
	}
}
