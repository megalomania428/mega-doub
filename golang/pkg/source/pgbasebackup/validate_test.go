// cspell:ignore basebackup pgbasebackup pgconn pgdata Xstream

package pgbasebackup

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

func TestConfig_Validate(t *testing.T) {
	local := pgconn.Config{RunOn: ptr(pgconn.RunOnLocal)}
	tests := []struct {
		name string
		c    Config
		want []config.Problem
	}{
		{name: "empty", c: Config{}, want: nil},
		{name: "run_on local", c: Config{Config: local}, want: nil},
		{name: "local wal_method stream", c: Config{Config: local, WalMethod: ptr("stream")},
			want: nil},
		{name: "local wal_method bogus", c: Config{Config: local, WalMethod: ptr("bogus")},
			want: problem("wal_method", "must be one of stream, fetch, none")},
		{name: "wal_method stream", c: Config{WalMethod: ptr("stream")},
			want: problem("wal_method", "stream is not supported with run_on: target")},
		{name: "wal_method empty", c: Config{WalMethod: ptr("")},
			want: problem("wal_method", "must be one of fetch, none")},
		{name: "wal_method bogus", c: Config{WalMethod: ptr("bogus")},
			want: problem("wal_method", "must be one of fetch, none")},
		{name: "wal_method fetch", c: Config{WalMethod: ptr("fetch")}, want: nil},
		{name: "wal_method none", c: Config{WalMethod: ptr("none")}, want: nil},
		{name: "checkpoint empty", c: Config{Checkpoint: ptr("")},
			want: problem("checkpoint", "must be one of fast, spread")},
		{name: "checkpoint slow", c: Config{Checkpoint: ptr("slow")},
			want: problem("checkpoint", "must be one of fast, spread")},
		{name: "checkpoint fast", c: Config{Checkpoint: ptr("fast")}, want: nil},
		{name: "checkpoint spread", c: Config{Checkpoint: ptr("spread")}, want: nil},
		{
			name: "order",
			c: Config{Config: pgconn.Config{Client: ptr("bogus")},
				WalMethod: ptr("stream"), Checkpoint: ptr("slow"), Args: []string{"-D"}},
			want: []config.Problem{
				{Path: "client", Message: "must be one of psql, pgx"},
				{Path: "wal_method", Message: "stream is not supported with run_on: target"},
				{Path: "checkpoint", Message: "must be one of fast, spread"},
				{Path: "args[0]", Message: "option -D is not allowed"},
			},
		},
		{name: "args -D", c: withArgs("-D"),
			want: problem("args[0]", "option -D is not allowed")},
		{name: "args -Xstream", c: withArgs("-Xstream"),
			want: problem("args[0]", "option -X is not allowed")},
		{name: "args -c", c: withArgs("-c"),
			want: problem("args[0]", "option -c is not allowed")},
		{name: "args -T", c: withArgs("-T"),
			want: problem("args[0]", "option -T is not allowed")},
		{name: "args -z", c: withArgs("-z"),
			want: problem("args[0]", "option -z is not allowed")},
		{name: "args -Z0", c: withArgs("-Z0"),
			want: problem("args[0]", "option -Z is not allowed")},
		{name: "args -d", c: withArgs("-d"),
			want: problem("args[0]", "option -d is not allowed")},
		{name: "args -h", c: withArgs("-h"),
			want: problem("args[0]", "option -h is not allowed")},
		{name: "args -p", c: withArgs("-p"),
			want: problem("args[0]", "option -p is not allowed")},
		{name: "args -U", c: withArgs("-U"),
			want: problem("args[0]", "option -U is not allowed")},
		{name: "args -w", c: withArgs("-w"),
			want: problem("args[0]", "option -w is not allowed")},
		{name: "args -W", c: withArgs("-W"),
			want: problem("args[0]", "option -W is not allowed")},
		{name: "args -?", c: withArgs("-?"),
			want: problem("args[0]", "option -? is not allowed")},
		{name: "args -V", c: withArgs("-V"),
			want: problem("args[0]", "option -V is not allowed")},
		{name: "args -R", c: withArgs("-R"),
			want: problem("args[0]", "option -R is not allowed")},
		{name: "args -PR", c: withArgs("-PR"),
			want: problem("args[0]", "option -R is not allowed")},
		{name: "args --wal-method=fetch", c: withArgs("--wal-method=fetch"),
			want: problem("args[0]", "option --wal-method is not allowed")},
		{name: "args --checkpoint", c: withArgs("--checkpoint"),
			want: problem("args[0]", "option --checkpoint is not allowed")},
		{name: "args --tablespace-mapping=a=b", c: withArgs("--tablespace-mapping=a=b"),
			want: problem("args[0]", "option --tablespace-mapping is not allowed")},
		{name: "args --compress=0", c: withArgs("--compress=0"),
			want: problem("args[0]", "option --compress is not allowed")},
		{name: "args --gzip", c: withArgs("--gzip"),
			want: problem("args[0]", "option --gzip is not allowed")},
		{name: "args --dbname=x", c: withArgs("--dbname=x"),
			want: problem("args[0]", "option --dbname is not allowed")},
		{name: "args --host", c: withArgs("--host"),
			want: problem("args[0]", "option --host is not allowed")},
		{name: "args --port", c: withArgs("--port"),
			want: problem("args[0]", "option --port is not allowed")},
		{name: "args --username", c: withArgs("--username"),
			want: problem("args[0]", "option --username is not allowed")},
		{name: "args --no-password", c: withArgs("--no-password"),
			want: problem("args[0]", "option --no-password is not allowed")},
		{name: "args --password", c: withArgs("--password"),
			want: problem("args[0]", "option --password is not allowed")},
		{name: "args --help", c: withArgs("--help"),
			want: problem("args[0]", "option --help is not allowed")},
		{name: "args --version", c: withArgs("--version"),
			want: problem("args[0]", "option --version is not allowed")},
		{name: "args --no-manifest", c: withArgs("--no-manifest"),
			want: problem("args[0]", "option --no-manifest is not allowed")},
		{name: "args --write-recovery-conf", c: withArgs("--write-recovery-conf"),
			want: problem("args[0]", "option --write-recovery-conf is not allowed")},
		{name: "args --pgdata", c: withArgs("--pgdata"),
			want: problem("args[0]", "option --pgdata is not allowed")},
		{name: "args --format", c: withArgs("--format"),
			want: problem("args[0]", "option --format is not allowed")},
		{name: "args --no-man", c: withArgs("--no-man"),
			want: problem("args[0]", "option --no-man is an abbreviation of a long option")},
		{name: "args --wal", c: withArgs("--wal"),
			want: problem("args[0]", "option --wal is an abbreviation of a long option")},
		{name: "args backup", c: withArgs("backup"),
			want: problem("args[0]", "must be an option or the value of an option")},
		{name: "args allowed -P -v", c: withArgs("-P", "-v"), want: nil},
		{name: "args allowed --label my label", c: withArgs("--label", "my label"), want: nil},
		{name: "args allowed -l x", c: withArgs("-l", "x"), want: nil},
		{name: "args allowed --max-rate=1M", c: withArgs("--max-rate=1M"), want: nil},
		{name: "args allowed -r 1M", c: withArgs("-r", "1M"), want: nil},
		{name: "args allowed --no-verify-checksums",
			c: withArgs("--no-verify-checksums"), want: nil},
		{name: "args allowed -S slot", c: withArgs("-S", "slot"), want: nil},
		{name: "args allowed --target server:/x",
			c: withArgs("--target", "server:/x"), want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.Validate(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Validate() = %v, want %v", got, tt.want)
			}
		})
	}
}
