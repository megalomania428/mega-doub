// cspell:ignore mysqlconn mysqld

package mysqlconn_test

import (
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

func TestConfig_Validate(t *testing.T) {
	const (
		absolute  = "must be an absolute path"
		host      = "must be an absolute path or a host name without spaces"
		port      = "must be from 1 to 65535"
		lineBreak = "must not hold a line break or NUL"
		runOn     = "must be one of target, local"
		client    = "must be one of mysql, driver"
		local     = "is not allowed with run_on: local"
	)
	tests := []struct {
		name string
		c    mysqlconn.Config
		want []config.Problem
	}{
		{name: "defaults"},
		{name: "all fields valid", c: mysqlconn.Config{BinDir: ptr("/usr/bin"),
			Host: ptr("db.example.com"), Port: ptr(1), User: ptr(""), Password: "env:X",
			DefaultsFile: ptr("/root/.my.cnf"), RunOn: ptr("target"), RunAs: ptr("mysql"),
			Client: ptr("driver")}},
		{name: "socket and the highest port", c: mysqlconn.Config{
			Host: ptr("/run/mysqld/mysqld.sock"), Port: ptr(65535), RunOn: ptr("local"),
			Client: ptr("mysql")}},
		{name: "defaults_file with a space", c: mysqlconn.Config{
			DefaultsFile: ptr("/etc/mysql/back up.cnf")}},
		{
			name: "relative bin_dir",
			c:    mysqlconn.Config{BinDir: ptr("bin")},
			want: []config.Problem{{Path: "bin_dir", Message: absolute}},
		},
		{
			name: "empty bin_dir",
			c:    mysqlconn.Config{BinDir: ptr("")},
			want: []config.Problem{{Path: "bin_dir", Message: absolute}},
		},
		{
			name: "empty host",
			c:    mysqlconn.Config{Host: ptr("")},
			want: []config.Problem{{Path: "host", Message: host}},
		},
		{
			name: "host with a space",
			c:    mysqlconn.Config{Host: ptr("db host")},
			want: []config.Problem{{Path: "host", Message: host}},
		},
		{
			name: "host with a tab",
			c:    mysqlconn.Config{Host: ptr("db\thost")},
			want: []config.Problem{{Path: "host", Message: host}},
		},
		{
			name: "host with a no-break space",
			c:    mysqlconn.Config{Host: ptr("db\u00a0host")},
			want: []config.Problem{{Path: "host", Message: host}},
		},
		{
			name: "socket path with a space",
			c:    mysqlconn.Config{Host: ptr("/run/my sql/mysqld.sock")},
			want: []config.Problem{{Path: "host", Message: host}},
		},
		{
			name: "zero port",
			c:    mysqlconn.Config{Port: ptr(0)},
			want: []config.Problem{{Path: "port", Message: port}},
		},
		{
			name: "negative port",
			c:    mysqlconn.Config{Port: ptr(-1)},
			want: []config.Problem{{Path: "port", Message: port}},
		},
		{
			name: "too big port",
			c:    mysqlconn.Config{Port: ptr(65536)},
			want: []config.Problem{{Path: "port", Message: port}},
		},
		{
			name: "relative defaults_file",
			c:    mysqlconn.Config{DefaultsFile: ptr("my.cnf")},
			want: []config.Problem{{Path: "defaults_file", Message: absolute}},
		},
		{
			name: "empty defaults_file",
			c:    mysqlconn.Config{DefaultsFile: ptr("")},
			want: []config.Problem{{Path: "defaults_file", Message: absolute}},
		},
		{
			name: "defaults_file with a line feed",
			c:    mysqlconn.Config{DefaultsFile: ptr("/etc/my.cnf\n[client]")},
			want: []config.Problem{{Path: "defaults_file", Message: lineBreak}},
		},
		{
			name: "defaults_file with a carriage return",
			c:    mysqlconn.Config{DefaultsFile: ptr("/etc/my.cnf\r")},
			want: []config.Problem{{Path: "defaults_file", Message: lineBreak}},
		},
		{
			name: "defaults_file with a NUL byte",
			c:    mysqlconn.Config{DefaultsFile: ptr("/etc/my\x00.cnf")},
			want: []config.Problem{{Path: "defaults_file", Message: lineBreak}},
		},
		{
			name: "relative defaults_file with a line feed",
			c:    mysqlconn.Config{DefaultsFile: ptr("my.cnf\n")},
			want: []config.Problem{{Path: "defaults_file", Message: absolute}},
		},
		{
			name: "unknown run_on",
			c:    mysqlconn.Config{RunOn: ptr("remote")},
			want: []config.Problem{{Path: "run_on", Message: runOn}},
		},
		{
			name: "empty run_on",
			c:    mysqlconn.Config{RunOn: ptr("")},
			want: []config.Problem{{Path: "run_on", Message: runOn}},
		},
		{
			name: "empty run_as",
			c:    mysqlconn.Config{RunAs: ptr("")},
			want: []config.Problem{{Path: "run_as", Message: "user name is empty"}},
		},
		{
			name: "run_as with a dash",
			c:    mysqlconn.Config{RunAs: ptr("-u")},
			want: []config.Problem{{Path: "run_as", Message: "user name starts with a dash"}},
		},
		{
			name: "run_as with a space",
			c:    mysqlconn.Config{RunAs: ptr("back up")},
			want: []config.Problem{{Path: "run_as", Message: "user name has a space"}},
		},
		{
			name: "run_as with a colon",
			c:    mysqlconn.Config{RunAs: ptr("back:up")},
			want: []config.Problem{{Path: "run_as", Message: "user name has a colon"}},
		},
		{
			name: "run_as with a NUL byte",
			c:    mysqlconn.Config{RunAs: ptr("back\x00up")},
			want: []config.Problem{{Path: "run_as", Message: "user name has a NUL byte"}},
		},
		{
			name: "run_as with run_on local",
			c:    mysqlconn.Config{RunOn: ptr("local"), RunAs: ptr("mysql")},
			want: []config.Problem{{Path: "run_as", Message: local}},
		},
		{
			name: "wrong run_as with run_on local",
			c:    mysqlconn.Config{RunOn: ptr("local"), RunAs: ptr("")},
			want: []config.Problem{{Path: "run_as", Message: "user name is empty"}},
		},
		{
			name: "unknown client",
			c:    mysqlconn.Config{Client: ptr("mariadb")},
			want: []config.Problem{{Path: "client", Message: client}},
		},
		{
			name: "every field wrong in the order of the schema",
			c: mysqlconn.Config{BinDir: ptr("bin"), Host: ptr("a b"), Port: ptr(0),
				User: ptr(""), DefaultsFile: ptr("my.cnf"), RunOn: ptr("remote"),
				RunAs: ptr("-x"), Client: ptr("libmysql")},
			want: []config.Problem{
				{Path: "bin_dir", Message: absolute},
				{Path: "host", Message: host},
				{Path: "port", Message: port},
				{Path: "defaults_file", Message: absolute},
				{Path: "run_on", Message: runOn},
				{Path: "run_as", Message: "user name starts with a dash"},
				{Path: "client", Message: client},
			},
		},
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
	warning := []config.Problem{{Path: "defaults_file",
		Message: "driver client does not read defaults_file"}}
	runAs := []config.Problem{{Path: "client",
		Message: "driver client cannot use run_as without password"}}
	tests := []struct {
		name string
		c    mysqlconn.Config
		want []config.Problem
	}{
		{name: "defaults"},
		{
			name: "driver with defaults_file",
			c:    mysqlconn.Config{Client: ptr("driver"), DefaultsFile: ptr("/root/.my.cnf")},
			want: warning,
		},
		{name: "driver without defaults_file", c: mysqlconn.Config{Client: ptr("driver")}},
		{
			name: "driver with empty defaults_file",
			c:    mysqlconn.Config{Client: ptr("driver"), DefaultsFile: ptr("")},
		},
		{
			name: "default client with defaults_file",
			c:    mysqlconn.Config{DefaultsFile: ptr("/root/.my.cnf")},
		},
		{
			name: "mysql with defaults_file",
			c:    mysqlconn.Config{Client: ptr("mysql"), DefaultsFile: ptr("/root/.my.cnf")},
		},
		{
			name: "driver with run_as without password",
			c:    mysqlconn.Config{Client: ptr("driver"), RunAs: ptr("mysql")},
			want: runAs,
		},
		{
			name: "driver with run_as and password",
			c: mysqlconn.Config{Client: ptr("driver"), RunAs: ptr("mysql"),
				Password: "test:pw"},
		},
		{
			name: "driver with defaults_file and run_as",
			c: mysqlconn.Config{Client: ptr("driver"), DefaultsFile: ptr("/root/.my.cnf"),
				RunAs: ptr("mysql")},
			want: append(append([]config.Problem(nil), warning...), runAs...),
		},
		{
			name: "mysql with run_as without password",
			c:    mysqlconn.Config{Client: ptr("mysql"), RunAs: ptr("mysql")},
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
