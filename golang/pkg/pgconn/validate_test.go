// cspell:ignore libpq pgconn pgx psql sslmode

package pgconn_test

import (
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
)

func TestConfig_Validate(t *testing.T) {
	const (
		absolute = "must be an absolute path"
		host     = "must be an absolute path or a host name without spaces"
		port     = "must be from 1 to 65535"
		sslmode  = "must be one of disable, allow, prefer, require, verify-ca, verify-full"
		runOn    = "must be one of target, local"
		client   = "must be one of psql, pgx"
		local    = "is not allowed with run_on: local"
	)
	tests := []struct {
		name string
		c    pgconn.Config
		want []config.Problem
	}{
		{name: "defaults"},
		{name: "all fields valid", c: pgconn.Config{BinDir: ptr("/usr/lib/postgresql/18/bin"),
			Host: ptr("db.example.com"), Port: ptr(1), User: ptr(""), Password: "env:X",
			SSLMode: ptr("disable"), RunOn: ptr("target"), RunAs: ptr("postgres"),
			Client: ptr("pgx")}},
		{name: "socket directory and the highest port", c: pgconn.Config{
			Host: ptr("/run/postgresql"), Port: ptr(65535), SSLMode: ptr("verify-full"),
			RunOn: ptr("local"), Client: ptr("psql")}},
		{name: "host list", c: pgconn.Config{Host: ptr("db1,db2")}},
		{name: "abstract socket", c: pgconn.Config{Host: ptr("@pg")}},
		{name: "socket directory with a space", c: pgconn.Config{Host: ptr("/run/PG Cluster")}},
		{name: "allow", c: pgconn.Config{SSLMode: ptr("allow")}},
		{name: "prefer", c: pgconn.Config{SSLMode: ptr("prefer")}},
		{name: "require", c: pgconn.Config{SSLMode: ptr("require")}},
		{name: "verify-ca", c: pgconn.Config{SSLMode: ptr("verify-ca")}},
		{
			name: "relative bin_dir",
			c:    pgconn.Config{BinDir: ptr("bin")},
			want: []config.Problem{{Path: "bin_dir", Message: absolute}},
		},
		{
			name: "empty bin_dir",
			c:    pgconn.Config{BinDir: ptr("")},
			want: []config.Problem{{Path: "bin_dir", Message: absolute}},
		},
		{
			name: "empty host",
			c:    pgconn.Config{Host: ptr("")},
			want: []config.Problem{{Path: "host", Message: host}},
		},
		{
			name: "host with a space",
			c:    pgconn.Config{Host: ptr("db host")},
			want: []config.Problem{{Path: "host", Message: host}},
		},
		{
			name: "host with a tab",
			c:    pgconn.Config{Host: ptr("db\thost")},
			want: []config.Problem{{Path: "host", Message: host}},
		},
		{
			name: "host with a no-break space",
			c:    pgconn.Config{Host: ptr("db\u00a0host")},
			want: []config.Problem{{Path: "host", Message: host}},
		},
		{
			name: "zero port",
			c:    pgconn.Config{Port: ptr(0)},
			want: []config.Problem{{Path: "port", Message: port}},
		},
		{
			name: "negative port",
			c:    pgconn.Config{Port: ptr(-1)},
			want: []config.Problem{{Path: "port", Message: port}},
		},
		{
			name: "too big port",
			c:    pgconn.Config{Port: ptr(65536)},
			want: []config.Problem{{Path: "port", Message: port}},
		},
		{
			name: "unknown sslmode",
			c:    pgconn.Config{SSLMode: ptr("verify_full")},
			want: []config.Problem{{Path: "sslmode", Message: sslmode}},
		},
		{
			name: "empty sslmode",
			c:    pgconn.Config{SSLMode: ptr("")},
			want: []config.Problem{{Path: "sslmode", Message: sslmode}},
		},
		{
			name: "unknown run_on",
			c:    pgconn.Config{RunOn: ptr("remote")},
			want: []config.Problem{{Path: "run_on", Message: runOn}},
		},
		{
			name: "empty run_as",
			c:    pgconn.Config{RunAs: ptr("")},
			want: []config.Problem{{Path: "run_as", Message: "user name is empty"}},
		},
		{
			name: "run_as with a dash",
			c:    pgconn.Config{RunAs: ptr("-u")},
			want: []config.Problem{{Path: "run_as", Message: "user name starts with a dash"}},
		},
		{
			name: "run_as with a space",
			c:    pgconn.Config{RunAs: ptr("back up")},
			want: []config.Problem{{Path: "run_as", Message: "user name has a space"}},
		},
		{
			name: "run_as with a colon",
			c:    pgconn.Config{RunAs: ptr("back:up")},
			want: []config.Problem{{Path: "run_as", Message: "user name has a colon"}},
		},
		{
			name: "run_as with a NUL byte",
			c:    pgconn.Config{RunAs: ptr("back\x00up")},
			want: []config.Problem{{Path: "run_as", Message: "user name has a NUL byte"}},
		},
		{
			name: "run_as with run_on local",
			c:    pgconn.Config{RunOn: ptr("local"), RunAs: ptr("postgres")},
			want: []config.Problem{{Path: "run_as", Message: local}},
		},
		{
			name: "wrong run_as with run_on local",
			c:    pgconn.Config{RunOn: ptr("local"), RunAs: ptr("")},
			want: []config.Problem{{Path: "run_as", Message: "user name is empty"}},
		},
		{
			name: "unknown client",
			c:    pgconn.Config{Client: ptr("libpq")},
			want: []config.Problem{{Path: "client", Message: client}},
		},
		{
			name: "every field wrong in the order of the schema",
			c: pgconn.Config{BinDir: ptr("bin"), Host: ptr("a b"), Port: ptr(0),
				User: ptr(""), SSLMode: ptr("on"), RunOn: ptr("remote"),
				RunAs: ptr("-x"), Client: ptr("libpq")},
			want: []config.Problem{
				{Path: "bin_dir", Message: absolute},
				{Path: "host", Message: host},
				{Path: "port", Message: port},
				{Path: "sslmode", Message: sslmode},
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
	warning := []config.Problem{{Path: "client",
		Message: "pgx cannot use peer authentication of run_as without password"}}
	tests := []struct {
		name string
		c    pgconn.Config
		want []config.Problem
	}{
		{name: "defaults"},
		{
			name: "pgx with run_as without password",
			c:    pgconn.Config{Client: ptr("pgx"), RunAs: ptr("postgres")},
			want: warning,
		},
		{
			name: "pgx with run_as with password",
			c: pgconn.Config{Client: ptr("pgx"), RunAs: ptr("postgres"),
				Password: "env:PGCONN_TEST_PASSWORD"},
		},
		{name: "pgx without run_as", c: pgconn.Config{Client: ptr("pgx")}},
		{name: "default client with run_as", c: pgconn.Config{RunAs: ptr("postgres")}},
		{
			name: "psql with run_as",
			c:    pgconn.Config{Client: ptr("psql"), RunAs: ptr("postgres")},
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
