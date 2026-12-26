// cspell:ignore autoset gtid mariadb mysqlconn mysqldump zstd

package mysqldump

import (
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

// withArgs returns a configuration of the type typ with the args.
func withArgs(typ string, args ...string) Config {
	return Config{SourceBase: config.SourceBase{Type: typ}, Args: args}
}

// problem returns the problem of the field path.
func problem(path, msg string) []config.Problem {
	return []config.Problem{{Path: path, Message: msg}}
}

// forbiddenOption is a forbidden option of args: the short form, empty without one, the
// long form and whether it takes a required argument.
type forbiddenOption struct {
	short   string
	long    string
	withArg bool
}

// forbidden are the forbidden options of args of the types.
var forbidden = map[string][]forbiddenOption{
	TypeMySQL: {
		{short: "h", long: "host", withArg: true},
		{short: "P", long: "port", withArg: true},
		{short: "S", long: "socket", withArg: true},
		{short: "u", long: "user", withArg: true},
		{short: "p", long: "password"},
		{short: "r", long: "result-file", withArg: true},
		{short: "T", long: "tab", withArg: true},
		{short: "B", long: "databases"},
		{short: "A", long: "all-databases"},
		{short: "F", long: "flush-logs"},
		{short: "x", long: "lock-all-tables"},
		{short: "#", long: "debug"},
		{short: "?", long: "help"},
		{short: "V", long: "version"},
		{long: "protocol", withArg: true},
		{long: "bind-address", withArg: true},
		{long: "init-command", withArg: true},
		{long: "init-command-add", withArg: true},
		{long: "log-error", withArg: true},
		{long: "password1"},
		{long: "password2"},
		{long: "password3"},
		{long: "login-path", withArg: true},
		{long: "no-login-paths"},
		{long: "defaults-file", withArg: true},
		{long: "defaults-extra-file", withArg: true},
		{long: "defaults-group-suffix", withArg: true},
		{long: "no-defaults"},
		{long: "print-defaults"},
		{long: "dump-date"},
		{long: "set-gtid-purged"},
		{long: "master-data"},
		{long: "source-data"},
		{long: "dump-slave"},
		{long: "dump-replica"},
		{long: "delete-master-logs"},
		{long: "delete-source-logs"},
		{long: "users"},
		{long: "include-user", withArg: true},
		{long: "exclude-user", withArg: true},
	},
	TypeMariaDB: {
		{short: "h", long: "host", withArg: true},
		{short: "P", long: "port", withArg: true},
		{short: "S", long: "socket", withArg: true},
		{short: "u", long: "user", withArg: true},
		{short: "p", long: "password"},
		{short: "r", long: "result-file", withArg: true},
		{short: "T", long: "tab", withArg: true},
		{short: "D", long: "dir", withArg: true},
		{short: "B", long: "databases"},
		{short: "A", long: "all-databases"},
		{short: "F", long: "flush-logs"},
		{short: "x", long: "lock-all-tables"},
		{short: "#", long: "debug"},
		{short: "?", long: "help"},
		{short: "V", long: "version"},
		{long: "protocol", withArg: true},
		{long: "defaults-file", withArg: true},
		{long: "defaults-extra-file", withArg: true},
		{long: "defaults-group-suffix", withArg: true},
		{long: "no-defaults"},
		{long: "print-defaults"},
		{long: "ignore-database", withArg: true},
		{long: "log-error", withArg: true},
		{long: "dump-date"},
		{long: "master-data"},
		{long: "dump-slave"},
		{long: "delete-master-logs"},
		{long: "system", withArg: true},
	},
}

func TestConfig_Validate(t *testing.T) {
	tests := []struct {
		name string
		c    Config
		want []config.Problem
	}{
		{name: "empty", c: Config{}, want: nil},
		{name: "run_on local", c: Config{Config: mysqlconn.Config{RunOn: ptr("local")}},
			want: nil},
		{name: "databases_include bad", c: Config{DatabasesInclude: []string{"ok", "("}},
			want: problem("databases_include[1]",
				"must be a regular expression of Go: missing closing )")},
		{name: "databases_exclude bad", c: Config{DatabasesExclude: []string{"("}},
			want: problem("databases_exclude[0]",
				"must be a regular expression of Go: missing closing )")},
		{name: "parallel 0", c: Config{Parallel: ptr(0)},
			want: problem("parallel", "must be at least 1")},
		{name: "parallel 4", c: Config{Parallel: ptr(4)}, want: nil},
		{name: "globals true", c: Config{Globals: ptr(true)},
			want: problem("globals", "true is not supported yet")},
		{name: "globals false", c: Config{Globals: ptr(false)}, want: nil},
		{name: "mysqldump args allowed", c: withArgs(TypeMySQL, "--no-data", "--where",
			"id>1", "--ignore-table=app.audit", "--compress", "--skip-triggers", "-v",
			"--compression-algorithms", "zstd", "--hex-blob"), want: nil},
		{name: "mariadb-dump args allowed", c: withArgs(TypeMariaDB, "--ssl", "-j", "2",
			"--ignore-table-data=app.log", "--skip-triggers", "-q"), want: nil},
		{name: "args operand", c: withArgs(TypeMySQL, "app"),
			want: problem("args[0]", "must be an option or the value of an option")},
		{name: "args end of the options", c: withArgs(TypeMariaDB, "--"),
			want: problem("args[0]", `"--" is not allowed`)},
		{name: "args option of the other program", c: withArgs(TypeMySQL, "--system=users"),
			want: nil},
		{
			name: "order",
			c: Config{Config: mysqlconn.Config{Port: ptr(0)},
				DatabasesInclude: []string{"("}, DatabasesExclude: []string{"("},
				Parallel: ptr(0), Globals: ptr(true), Args: []string{"-h", "x"}},
			want: []config.Problem{
				{Path: "port", Message: "must be from 1 to 65535"},
				{Path: "databases_include[0]",
					Message: "must be a regular expression of Go: missing closing )"},
				{Path: "databases_exclude[0]",
					Message: "must be a regular expression of Go: missing closing )"},
				{Path: "parallel", Message: "must be at least 1"},
				{Path: "globals", Message: "true is not supported yet"},
				{Path: "args[0]", Message: "option -h is not allowed"},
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
	for typ, options := range forbidden {
		for _, o := range options {
			long := "option --" + o.long + " is not allowed"
			cases := []argCase{
				{args: []string{"--" + o.long}, want: long},
				{args: []string{"--" + o.long + "=x"}, want: long},
			}
			if o.short != "" {
				short := "option -" + o.short + " is not allowed"
				cases = append(cases, argCase{args: []string{"-" + o.short}, want: short},
					argCase{args: []string{"-v" + o.short}, want: short})
				if o.withArg {
					cases = append(cases,
						argCase{args: []string{"-" + o.short + "x"}, want: short},
						argCase{args: []string{"-" + o.short, "x"}, want: short})
				}
			}
			if o.withArg {
				cases = append(cases, argCase{args: []string{"--" + o.long, "x"}, want: long})
			}
			for _, tc := range cases {
				t.Run(typ+" "+o.long+" "+tc.args[0], func(t *testing.T) {
					got := withArgs(typ, tc.args...).Validate()
					if want := problem("args[0]", tc.want); !reflect.DeepEqual(got, want) {
						t.Errorf("Config.Validate() = %#v, want %#v", got, want)
					}
				})
			}
		}
	}
}

func TestConfig_Validate_forms(t *testing.T) {
	tests := []struct {
		name string
		c    Config
		want []config.Problem
	}{
		{name: "loose prefix", c: withArgs(TypeMySQL, "--loose-host=127.0.0.2"),
			want: problem("args[0]", "option --host is not allowed")},
		{name: "case", c: withArgs(TypeMariaDB, "--HOST=127.0.0.2"),
			want: problem("args[0]", "option --host is not allowed")},
		{name: "underscore", c: withArgs(TypeMySQL, "--result_file=/x.sql"),
			want: problem("args[0]", "option --result-file is not allowed")},
		{name: "skip prefix", c: withArgs(TypeMariaDB, "--skip-tab"),
			want: problem("args[0]", "option --tab is not allowed")},
		{name: "enable prefix", c: withArgs(TypeMySQL, "--enable-dump-date"),
			want: problem("args[0]", "option --dump-date is not allowed")},
		{name: "maximum prefix", c: withArgs(TypeMySQL, "--maximum-port=1"),
			want: problem("args[0]", "option --port is not allowed")},
		{name: "gtid in another form", c: withArgs(TypeMySQL, "--Set_Gtid_Purged=ON"),
			want: problem("args[0]", "option --set-gtid-purged is not allowed")},
		{name: "repeated prefixes", c: withArgs(TypeMySQL, "--loose-loose-host=x",
			"--skip-loose-flush-logs"), want: []config.Problem{
			{Path: "args[0]", Message: "option --host is not allowed"},
			{Path: "args[1]", Message: "option --flush-logs is not allowed"}}},
		{name: "autoset prefix", c: withArgs(TypeMariaDB, "--autoset-all-databases",
			"--loose-autoset-flush-logs"), want: []config.Problem{
			{Path: "args[0]", Message: "option --all-databases is not allowed"},
			{Path: "args[1]", Message: "option --flush-logs is not allowed"}}},
		{name: "autoset takes no value", c: withArgs(TypeMariaDB, "--autoset-loose-where",
			"--host=x"), want: problem("args[1]", "option --host is not allowed")},
		{name: "unknown loose option before a forbidden one", c: withArgs(TypeMariaDB,
			"--loose-parallel", "--log-error=x"),
			want: problem("args[1]", "option --log-error is not allowed")},
		{name: "loose option in another case", c: withArgs(TypeMySQL, "--loose-WHERE",
			"--init-command=SET x=1"),
			want: problem("args[1]", "option --init-command is not allowed")},
		{name: "group before a dot", c: withArgs(TypeMariaDB, "--client.host=db2"),
			want: problem("args[0]", "option --host is not allowed")},
		{name: "last prefix takes no value", c: withArgs(TypeMariaDB, "--loose-skip-where",
			"x"), want: problem("args[1]", "must be an option or the value of an option")},
		{name: "last prefix takes the value", c: withArgs(TypeMySQL, "--skip-loose-where",
			"x"), want: nil},
		{name: "skip takes no value", c: withArgs(TypeMySQL, "--skip-where", "x"),
			want: problem("args[1]", "must be an option or the value of an option")},
		{name: "loose takes the value", c: withArgs(TypeMySQL, "--loose-where", "x"),
			want: nil},
		{name: "optional argument takes no value", c: withArgs(TypeMariaDB,
			"--master-data", "--version"), want: []config.Problem{
			{Path: "args[0]", Message: "option --master-data is not allowed"},
			{Path: "args[1]", Message: "option --version is not allowed"}}},
		{name: "abbreviation", c: withArgs(TypeMariaDB, "--res=/x.sql"),
			want: problem("args[0]", "option --res is an abbreviation of a long option")},
		{name: "exact names without an argument", c: withArgs(TypeMySQL, "--compress",
			"--disable-keys", "--skip-comments"), want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.Validate(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Validate() = %#v, want %#v", got, tt.want)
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
		{name: "none", c: Config{}, want: nil},
		{
			name: "driver with defaults_file",
			c: Config{Config: mysqlconn.Config{Client: ptr("driver"),
				DefaultsFile: ptr("/etc/mysql/backup.cnf")}},
			want: problem("defaults_file", "driver client does not read defaults_file"),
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
