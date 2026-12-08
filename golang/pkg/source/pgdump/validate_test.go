// cspell:ignore fixedkey mydb pgconn pgdump

package pgdump

import (
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
)

// withArgs returns a configuration with the args.
func withArgs(args ...string) Config {
	return Config{Args: args}
}

// problem returns the problem of the field path.
func problem(path, msg string) []config.Problem {
	return []config.Problem{{Path: path, Message: msg}}
}

// forbidden are the forbidden options of args: the short and the long form, and whether
// they take an argument.
var forbidden = []struct {
	short   string
	long    string
	withArg bool
}{
	{short: "f", long: "file", withArg: true},
	{short: "F", long: "format", withArg: true},
	{short: "j", long: "jobs", withArg: true},
	{short: "Z", long: "compress", withArg: true},
	{short: "d", long: "dbname", withArg: true},
	{short: "h", long: "host", withArg: true},
	{short: "p", long: "port", withArg: true},
	{short: "U", long: "username", withArg: true},
	{short: "w", long: "no-password"},
	{short: "W", long: "password"},
	{short: "?", long: "help"},
	{short: "V", long: "version"},
}

func TestConfig_Validate(t *testing.T) {
	tests := []struct {
		name string
		c    Config
		want []config.Problem
	}{
		{name: "empty", c: Config{}, want: nil},
		{name: "run_on local", c: Config{Config: pgconn.Config{RunOn: ptr("local")}},
			want: nil},
		{name: "run_on target", c: Config{Config: pgconn.Config{RunOn: ptr("target")}},
			want: nil},
		{name: "databases_include bad", c: Config{DatabasesInclude: []string{"ok", "("}},
			want: problem("databases_include[1]",
				"must be a regular expression of Go: missing closing )")},
		{name: "databases_exclude bad", c: Config{DatabasesExclude: []string{"("}},
			want: problem("databases_exclude[0]",
				"must be a regular expression of Go: missing closing )")},
		{name: "parallel 0", c: Config{Parallel: ptr(0)},
			want: problem("parallel", "must be at least 1")},
		{name: "parallel -1", c: Config{Parallel: ptr(-1)},
			want: problem("parallel", "must be at least 1")},
		{name: "parallel 4", c: Config{Parallel: ptr(4)}, want: nil},
		{name: "format empty", c: Config{Format: ptr("")},
			want: problem("format", "must be one of plain, custom, tar")},
		{name: "format directory", c: Config{Format: ptr("directory")},
			want: problem("format", "must be one of plain, custom, tar")},
		{name: "format plain", c: Config{Format: ptr("plain")}, want: nil},
		{name: "format custom", c: Config{Format: ptr("custom")}, want: nil},
		{name: "format tar", c: Config{Format: ptr("tar")}, want: nil},
		{name: "unpack with custom by default", c: Config{Unpack: ptr(true)},
			want: problem("unpack", "is allowed only with format tar")},
		{name: "unpack with plain", c: Config{Format: ptr("plain"), Unpack: ptr(true)},
			want: problem("unpack", "is allowed only with format tar")},
		{name: "unpack with tar", c: Config{Format: ptr("tar"), Unpack: ptr(true)},
			want: nil},
		{name: "unpack false with plain",
			c: Config{Format: ptr("plain"), Unpack: ptr(false)}, want: nil},
		{name: "globals false", c: Config{Globals: ptr(false)}, want: nil},
		{name: "args allowed", c: withArgs("--no-owner", "-n", "public", "-x",
			"--exclude-table=audit", "--restrict-key", "fixedkey1"), want: nil},
		{name: "args value after option with argument", c: withArgs("-t", "-f",
			"--table", "--file", "--exclude-table=--format", "-n-Fc"), want: nil},
		{name: "args exact long name", c: withArgs("--table=x", "--schema=x"), want: nil},
		{name: "args group", c: withArgs("-vFc"),
			want: problem("args[0]", "option -F is not allowed")},
		{name: "args abbreviation", c: withArgs("--comp=0"),
			want: problem("args[0]", "option --comp is an abbreviation of a long option")},
		{name: "args operand", c: withArgs("mydb"),
			want: problem("args[0]", "must be an option or the value of an option")},
		{
			name: "order",
			c: Config{Config: pgconn.Config{Client: ptr("bogus"), RunOn: ptr("local")},
				DatabasesInclude: []string{"("}, DatabasesExclude: []string{"("},
				Parallel: ptr(0), Format: ptr("x"), Unpack: ptr(true),
				Args: []string{"-f", "out"}},
			want: []config.Problem{
				{Path: "client", Message: "must be one of psql, pgx"},
				{Path: "databases_include[0]",
					Message: "must be a regular expression of Go: missing closing )"},
				{Path: "databases_exclude[0]",
					Message: "must be a regular expression of Go: missing closing )"},
				{Path: "parallel", Message: "must be at least 1"},
				{Path: "format", Message: "must be one of plain, custom, tar"},
				{Path: "unpack", Message: "is allowed only with format tar"},
				{Path: "args[0]", Message: "option -f is not allowed"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.Validate(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Validate() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

// argCase is the args of a case and the message of its only problem.
type argCase struct {
	args []string
	want string
}

func TestConfig_Validate_forbidden(t *testing.T) {
	for _, o := range forbidden {
		short := "option -" + o.short + " is not allowed"
		long := "option --" + o.long + " is not allowed"
		cases := []argCase{
			{args: []string{"-" + o.short}, want: short},
			{args: []string{"-v" + o.short}, want: short},
			{args: []string{"--" + o.long}, want: long},
			{args: []string{"--" + o.long + "=x"}, want: long},
		}
		if o.withArg {
			cases = append(cases, argCase{args: []string{"-" + o.short + "x"}, want: short},
				argCase{args: []string{"-" + o.short, "x"}, want: short},
				argCase{args: []string{"--" + o.long, "x"}, want: long})
		}
		for _, tc := range cases {
			t.Run(o.long+" "+tc.args[0], func(t *testing.T) {
				got := withArgs(tc.args...).Validate()
				if want := problem("args[0]", tc.want); !reflect.DeepEqual(got, want) {
					t.Errorf("Config.Validate() = %#v, want %#v", got, want)
				}
			})
		}
	}
}

func TestConfig_Warnings(t *testing.T) {
	tests := []struct {
		name string
		c    Config
		want []config.Problem
	}{
		{name: "none", c: Config{}, want: nil},
		{
			name: "pgx with run_as without password",
			c:    Config{Config: pgconn.Config{Client: ptr("pgx"), RunAs: ptr("postgres")}},
			want: problem("client", "pgx cannot use peer authentication of run_as "+
				"without password"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.Warnings(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Warnings() = %#v, want %#v", got, tt.want)
			}
		})
	}
}
