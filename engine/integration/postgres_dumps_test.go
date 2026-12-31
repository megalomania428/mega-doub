//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore doub duplicacy dumpall keygen PGHOST psql sshd sslmode streamlocal

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/executable"
	"go.yaml.in/yaml/v4"
)

// TestPostgresDumps backs up the dumps of here and loop in a parallel subtest per
// version, restores them with the patched CLI and loads them back. The versions share
// the binary, sshd and the probe of sudo -n.
func TestPostgresDumps(t *testing.T) {
	stand := newPgStand(t)
	shared := newDumpsShared(t, stand)
	for _, version := range stand.versions {
		t.Run(fmt.Sprintf("pg%d", version), func(t *testing.T) {
			t.Parallel()
			newDumpsScenario(t, stand, version, shared).run(t)
		})
	}
}

func Test_dumpsScenario_sources(t *testing.T) {
	type fields struct {
		dumpsShared dumpsShared
	}
	tests := []struct {
		name   string
		fields fields
		want   []string
	}{
		{
			name:   "sudo works",
			fields: fields{dumpsShared: dumpsShared{}},
			want:   []string{"here/dump", "loop/plain", "loop/tar", "loop/tunnel"},
		},
		{
			name:   "sudo fails",
			fields: fields{dumpsShared: dumpsShared{sudo: errors.New("no sudo")}},
			want:   []string{"loop/plain", "loop/tar", "loop/tunnel"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &dumpsScenario{
				dumpsShared: tt.fields.dumpsShared,
			}
			var got []string
			for _, src := range s.sources() {
				got = append(got, src.target+"/"+src.id)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("dumpsScenario.sources() = %v, want %v", got, tt.want)
			}
		})
	}
}

// dumpsConfigSource holds the fields of a source of the configuration that yaml writes.
type dumpsConfigSource struct {
	ID        string   `yaml:"id"`
	Type      string   `yaml:"type"`
	BinDir    string   `yaml:"bin_dir"`
	Host      string   `yaml:"host"`
	Port      int      `yaml:"port"`
	User      string   `yaml:"user"`
	Password  string   `yaml:"password"`
	SSLMode   string   `yaml:"sslmode"`
	RunAs     string   `yaml:"run_as"`
	RunOn     string   `yaml:"run_on"`
	Client    string   `yaml:"client"`
	Format    string   `yaml:"format"`
	Unpack    bool     `yaml:"unpack"`
	Globals   *bool    `yaml:"globals"`
	Exclude   []string `yaml:"databases_exclude"`
	WalMethod string   `yaml:"wal_method"`
}

// dumpsConfigTarget holds the fields of a target of the configuration that yaml writes.
type dumpsConfigTarget struct {
	Name       string              `yaml:"name"`
	Transport  string              `yaml:"transport"`
	Host       string              `yaml:"host"`
	Port       int                 `yaml:"port"`
	User       string              `yaml:"user"`
	Auth       []string            `yaml:"auth"`
	Key        string              `yaml:"key"`
	KnownHosts string              `yaml:"known_hosts"`
	Sources    []dumpsConfigSource `yaml:"sources"`
}

func Test_dumpsScenario_yaml(t *testing.T) {
	stand := &pgStand{user: "coder", role: "mega_doub"}
	src := &pgCluster{bin: "/opt/pg/bin", socket: "/tmp/pg 1", port: 40001}
	sshd := &sshServer{port: 40002, user: "coder", clientKey: "/tmp/ssh/id",
		knownHosts: "/tmp/ssh/known_hosts"}
	exclude := []string{"postgres", "it_skip"}
	noGlobals := false
	socket := func(id, typ string) dumpsConfigSource {
		return dumpsConfigSource{ID: id, Type: typ, BinDir: "/opt/pg/bin",
			Host: "/tmp/pg 1", Port: 5432, User: "coder"}
	}
	here := socket("dump", "pg_dump")
	here.RunAs, here.Format, here.Exclude = "coder", "custom", exclude
	plain := dumpsConfigSource{ID: "plain", Type: "pg_dump", BinDir: "/opt/pg/bin",
		Host: "127.0.0.1", Port: 5432, User: "mega_doub",
		Password: "env:MEGA_DOUB_IT_PG_ROLE_PASSWORD", SSLMode: "disable",
		Format: "plain", Globals: &noGlobals, Exclude: exclude}
	tar := socket("tar", "pg_dump")
	tar.Format, tar.Unpack, tar.Exclude = "tar", true, exclude
	tunnel := socket("tunnel", "pg_dump")
	tunnel.RunOn, tunnel.Client, tunnel.Format, tunnel.Exclude = "local", "pgx",
		"custom", exclude
	loop := dumpsConfigTarget{Name: "loop", Transport: "ssh", Host: "127.0.0.1",
		Port: 40002, User: "coder", Auth: []string{"key"}, Key: "file:/tmp/ssh/id",
		KnownHosts: "/tmp/ssh/known_hosts", Sources: []dumpsConfigSource{plain, tar,
			socket("all", "pg_dumpall"), tunnel}}
	type fields struct {
		dumpsShared dumpsShared
	}
	tests := []struct {
		name   string
		fields fields
		want   []dumpsConfigTarget
	}{
		{
			name:   "sudo works",
			fields: fields{dumpsShared: dumpsShared{sshd: sshd}},
			want: []dumpsConfigTarget{{Name: "here", Transport: "local",
				Sources: []dumpsConfigSource{here}}, loop},
		},
		{
			name: "sudo fails",
			fields: fields{dumpsShared: dumpsShared{sshd: sshd,
				sudo: errors.New("no sudo")}},
			want: []dumpsConfigTarget{loop},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &dumpsScenario{
				dumpsShared: tt.fields.dumpsShared,
				stand:       stand,
				src:         src,
				base:        storageConfig{dir: "/tmp/work", url: "/tmp/work/storage"},
			}
			var got struct {
				Targets []dumpsConfigTarget `yaml:"targets"`
			}
			if err := yaml.Unmarshal([]byte(s.yaml()), &got); err != nil {
				t.Fatalf("dumpsScenario.yaml() is not YAML: %v\n%s", err, s.yaml())
			}
			if !reflect.DeepEqual(got.Targets, tt.want) {
				t.Errorf("dumpsScenario.yaml() targets = %+v, want %+v", got.Targets,
					tt.want)
			}
		})
	}
}

func Test_unexpectedErrors(t *testing.T) {
	type args struct {
		stderr   string
		path     string
		existing []string
	}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{
			name: "existing roles",
			args: args{
				path: "/r/g.sql",
				stderr: "psql:/r/g.sql:14: ERROR:  role \"coder\" already exists\n" +
					"psql:/r/g.sql:16: ERROR:  role \"mega_doub\" already exists\n",
				existing: []string{"coder", "mega_doub"},
			},
			want: nil,
		},
		{
			name: "role that did not exist",
			args: args{
				path:     "/r/c.sql",
				stderr:   "psql:/r/c.sql:20: ERROR:  role \"it_x\" already exists\n",
				existing: []string{"coder"},
			},
			want: []string{"psql:/r/c.sql:20: ERROR:  role \"it_x\" already exists"},
		},
		{
			name: "other error",
			args: args{
				path:     "/r/c.sql",
				stderr:   "psql:/r/c.sql:40: ERROR:  relation \"t1\" already exists\n",
				existing: []string{"coder"},
			},
			want: []string{"psql:/r/c.sql:40: ERROR:  relation \"t1\" already exists"},
		},
		{
			name: "fatal error",
			args: args{
				path:     "/r/c.sql",
				stderr:   "psql:/r/c.sql:9: FATAL:  role \"coder\" already exists",
				existing: []string{"coder"},
			},
			want: []string{"psql:/r/c.sql:9: FATAL:  role \"coder\" already exists"},
		},
		{
			name: "invalid command",
			args: args{
				path:     "/r/c.sql",
				stderr:   "psql:/r/c.sql:3: error: invalid command \\foo\n",
				existing: []string{"coder"},
			},
			want: []string{"psql:/r/c.sql:3: error: invalid command \\foo"},
		},
		{
			name: "path with a colon and a space",
			args: args{
				path: "/t/a: b.sql",
				stderr: "psql:/t/a: b.sql:5: ERROR:  role \"coder\" already exists\n" +
					"psql:/t/a: b.sql:6: ERROR:  role \"x\" already exists\n",
				existing: []string{"coder"},
			},
			want: []string{
				"psql:/t/a: b.sql:6: ERROR:  role \"x\" already exists"},
		},
		{
			name: "connection error",
			args: args{
				path: "/r/c.sql",
				stderr: "psql: error: connection to server on socket " +
					"\"/s/.s.PGSQL.5432\" failed: No such file or directory\n",
				existing: []string{"coder"},
			},
			want: []string{"psql: error: connection to server on socket " +
				"\"/s/.s.PGSQL.5432\" failed: No such file or directory"},
		},
		{
			name: "syntax error with its position",
			args: args{
				path: "/r/c.sql",
				stderr: "psql:/r/c.sql:7: ERROR:  syntax error at or near \"x\"\n" +
					"LINE 1: x;\n        ^\n",
				existing: nil,
			},
			want: []string{"psql:/r/c.sql:7: ERROR:  syntax error at or near \"x\"",
				"LINE 1: x;", "        ^"},
		},
		{
			name: "notices and warnings with details",
			args: args{
				path: "/r/c.sql",
				stderr: "psql:/r/c.sql:3: WARNING:  no privileges were granted\n\n" +
					"DETAIL:  the role has no grant option\n" +
					"psql:/r/c.sql:4: NOTICE:  database \"x\" does not exist\n" +
					"HINT:  create it first\r\n",
				existing: []string{"coder"},
			},
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := unexpectedErrors(tt.args.stderr, tt.args.path, tt.args.existing)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("unexpectedErrors() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_spyScript(t *testing.T) {
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	const sudoShell = `shift 3; "$@"; :`
	tests := []struct {
		name    string
		dir     string // directory of the target, may hold a quote
		program string
		above   string // process above the wrapper: "", sudo or sh below sudo
		want    string // sudo field of the log
	}{
		{name: "no process above", dir: "bin", program: "pg_dump"},
		{
			name: "quote in a path", dir: "it's", program: "psql",
		},
		{
			name: "sudo above", dir: "bin", program: "pg_dumpall", above: "sudo",
			want: "sudo -c " + sudoShell + " -n -u pg --",
		},
		{name: "sh between", dir: "bin", program: "pg_dump", above: "sh below sudo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			work := t.TempDir()
			dir := filepath.Join(work, tt.dir)
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(dir, tt.program)
			if err := executable.Write(target, "#!/bin/sh\necho \"target $*\"\n"); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(work, "spy.log")
			spy := filepath.Join(work, "spy")
			script := spyScript(target, log, tt.program)
			if err := executable.Write(spy, script); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(spy, "a b")
			if tt.above != "" {
				args := []string{"sudo", "-c", sudoShell, "-n", "-u", "pg", "--"}
				if tt.above == "sudo" {
					args = append(args, spy, "a b")
				} else {
					args = append(args, "/bin/sh", "-c", `"$@"; :`, "--", spy, "a b")
				}
				cmd = &exec.Cmd{Path: "/bin/sh", Args: args}
			}
			cmd.Env = append(os.Environ(), "PGHOST=/s",
				"SSH_CONNECTION=1.2.3.4 5 6.7.8.9 22")
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if want := "target a b\n"; string(out) != want {
				t.Errorf("output = %q, want %q", out, want)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			want := []dumpsCall{{tt.program, tt.want, current.Username, "/s",
				"1.2.3.4 5 6.7.8.9 22", "a b"}}
			if got := parseCalls(string(data)); !reflect.DeepEqual(got, want) {
				t.Errorf("logged calls = %v, want %v", got, want)
			}
		})
	}
}

func Test_shellQuote(t *testing.T) {
	type args struct {
		s string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "plain", args: args{s: "/a b/c"}, want: "'/a b/c'"},
		{name: "quote", args: args{s: "it's"}, want: `'it'\''s'`},
		{name: "empty", args: args{s: ""}, want: "''"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shellQuote(tt.args.s); got != tt.want {
				t.Errorf("shellQuote() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_parseCalls(t *testing.T) {
	type args struct {
		log string
	}
	tests := []struct {
		name string
		args args
		want []dumpsCall
	}{
		{name: "empty", args: args{log: ""}, want: nil},
		{
			name: "calls and a broken line",
			args: args{
				log: "pg_dump\tsudo -n -u pg --\tpg\t/tmp/t\t1.2.3.4 5 6.7.8.9 22\t-w\n" +
					"psql\t\tcoder\t/s\t\t--version\nbroken\n" +
					"pg_dump\t\tpg\t/s\t\t\textra\n",
			},
			want: []dumpsCall{
				{"pg_dump", "sudo -n -u pg --", "pg", "/tmp/t", "1.2.3.4 5 6.7.8.9 22",
					"-w"},
				{"psql", "", "coder", "/s", "", "--version"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseCalls(tt.args.log)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseCalls() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_parseSudo(t *testing.T) {
	type args struct {
		line string
	}
	tests := []struct {
		name string
		args args
		want sudoFlags
	}{
		{name: "empty"},
		{name: "plain sudo", args: args{line: "sudo --"}},
		{
			name: "n and u", args: args{line: "sudo -n -u pg --"},
			want: sudoFlags{true, "pg"},
		},
		{
			name: "u without n", args: args{line: "sudo -u pg --"},
			want: sudoFlags{false, "pg"},
		},
		{
			name: "n without u", args: args{line: "sudo -n --"},
			want: sudoFlags{true, ""},
		},
		{
			name: "u without a value", args: args{line: "sudo -n -u"},
			want: sudoFlags{true, ""},
		},
		{
			name: "flags after --", args: args{line: "sudo -n -- -u pg"},
			want: sudoFlags{true, ""},
		},
		{
			name: "path of sudo", args: args{line: "/bin/sudo -u pg -n"},
			want: sudoFlags{true, "pg"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseSudo(tt.args.line); got != tt.want {
				t.Errorf("parseSudo() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_runAsProblems(t *testing.T) {
	const sudo = "sudo -n -u pg --"
	type args struct {
		calls []dumpsCall
		user  string
	}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{
			name: "no calls", args: args{user: "pg"},
			want: []string{"no call of pg_dump"},
		},
		{
			name: "all programs through sudo",
			args: args{
				calls: []dumpsCall{
					{"pg_dump", sudo, "pg", "/s", "", ""},
					{"pg_dumpall", sudo, "pg", "/s", "", ""},
					{"psql", sudo, "pg", "/s", "", ""},
				},
				user: "pg",
			},
			want: nil,
		},
		{
			name: "pg_dump without sudo",
			args: args{
				calls: []dumpsCall{{"pg_dump", "", "pg", "/s", "", ""}},
				user:  "pg",
			},
			want: []string{"pg_dump without sudo"},
		},
		{
			name: "psql and pg_dumpall without sudo",
			args: args{
				calls: []dumpsCall{
					{"pg_dump", sudo, "pg", "/s", "", ""},
					{"psql", "", "pg", "/s", "", ""},
					{"pg_dumpall", "", "pg", "/s", "", ""},
				},
				user: "pg",
			},
			want: []string{"psql without sudo", "pg_dumpall without sudo"},
		},
		{
			name: "sudo without -n",
			args: args{
				calls: []dumpsCall{{"pg_dump", "sudo -u pg --", "pg", "/s", "", ""}},
				user:  "pg",
			},
			want: []string{"pg_dump with sudo without -n"},
		},
		{
			name: "sudo for another user",
			args: args{
				calls: []dumpsCall{
					{"pg_dump", sudo, "pg", "/s", "", ""},
					{"pg_dumpall", "sudo -n -u root --", "pg", "/s", "", ""},
				},
				user: "pg",
			},
			want: []string{`pg_dumpall with sudo -u "root", want "pg"`},
		},
		{
			name: "sudo without -u",
			args: args{
				calls: []dumpsCall{{"pg_dump", "sudo -n --", "pg", "/s", "", ""}},
				user:  "pg",
			},
			want: []string{`pg_dump with sudo -u "", want "pg"`},
		},
		{
			name: "process of another user",
			args: args{
				calls: []dumpsCall{{"pg_dump", sudo, "root", "/s", "", ""}},
				user:  "pg",
			},
			want: []string{`pg_dump of user "root", want "pg"`},
		},
		{
			name: "no sudo and another user",
			args: args{
				calls: []dumpsCall{{"pg_dump", "", "coder", "/s", "", ""}},
				user:  "pg",
			},
			want: []string{
				"pg_dump without sudo", `pg_dump of user "coder", want "pg"`,
			},
		},
		{
			name: "no pg_dump among the calls",
			args: args{
				calls: []dumpsCall{{"psql", sudo, "pg", "/s", "", ""}},
				user:  "pg",
			},
			want: []string{"no call of pg_dump"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runAsProblems(tt.args.calls, tt.args.user, "pg_dump")
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("runAsProblems() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_tunnelProblems(t *testing.T) {
	type args struct {
		calls  []dumpsCall
		socket string
	}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{
			name: "no calls", args: args{socket: "/s"},
			want: []string{"no call of pg_dump"},
		},
		{
			name: "through the tunnel",
			args: args{
				calls: []dumpsCall{
					{"pg_dump", "", "pg", "/tmp/t1", "", ""},
					{"pg_dumpall", "", "pg", "/tmp/t1", "", ""},
				},
				socket: "/s",
			},
			want: nil,
		},
		{
			name: "on the socket of the server",
			args: args{
				calls:  []dumpsCall{{"pg_dump", "", "pg", "/s", "", ""}},
				socket: "/s",
			},
			want: []string{`pg_dump with PGHOST "/s"`},
		},
		{
			name: "without a host",
			args: args{
				calls:  []dumpsCall{{"pg_dump", "", "pg", "", "", ""}},
				socket: "/s",
			},
			want: []string{`pg_dump with PGHOST ""`},
		},
		{
			name: "tunnel socket but started over ssh",
			args: args{
				calls: []dumpsCall{
					{"pg_dump", "", "pg", "/tmp/t1", "127.0.0.1 5 127.0.0.1 22", ""},
				},
				socket: "/s",
			},
			want: []string{`pg_dump over ssh "127.0.0.1 5 127.0.0.1 22"`},
		},
		{
			name: "pg_dumpall over ssh",
			args: args{
				calls: []dumpsCall{
					{"pg_dump", "", "pg", "/tmp/t1", "", ""},
					{"pg_dumpall", "", "pg", "/tmp/t1", "127.0.0.1 5 127.0.0.1 22", ""},
				},
				socket: "/s",
			},
			want: []string{`pg_dumpall over ssh "127.0.0.1 5 127.0.0.1 22"`},
		},
		{
			name: "pg_dumpall without the tunnel",
			args: args{
				calls: []dumpsCall{
					{"pg_dump", "", "pg", "/tmp/t1", "", ""},
					{"pg_dumpall", "", "pg", "/s", "", ""},
				},
				socket: "/s",
			},
			want: []string{`pg_dumpall with PGHOST "/s"`},
		},
		{
			name: "psql started",
			args: args{
				calls: []dumpsCall{
					{"psql", "", "pg", "/s", "", ""},
					{"pg_dump", "", "pg", "/tmp/t1", "", ""},
				},
				socket: "/s",
			},
			want: []string{"call of psql"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tunnelProblems(tt.args.calls, tt.args.socket, "pg_dump", false)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("tunnelProblems() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_tunnelConnections(t *testing.T) {
	type args struct {
		calls []dumpsCall
	}
	tests := []struct {
		name string
		args args
		want int
	}{
		{name: "no calls", want: 0},
		{
			name: "one connection per call",
			args: args{calls: []dumpsCall{
				{"pg_dumpall", "", "pg", "/t", "", "--globals-only -w"},
				{"pg_dump", "", "pg", "/t", "", "--format=custom --compress=0 -w"},
				{"pg_dump", "", "pg", "/t", "", "--format=custom --compress=0 -w"},
			}},
			want: 3,
		},
		{
			name: "version check does not connect",
			args: args{calls: []dumpsCall{
				{"pg_dump", "", "pg", "/t", "", "--version"},
				{"pg_dump", "", "pg", "/t", "", "--format=custom -w"},
			}},
			want: 1,
		},
		{
			name: "call without arguments connects",
			args: args{calls: []dumpsCall{{"psql", "", "pg", "/t", "", ""}}},
			want: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tunnelConnections(tt.args.calls); got != tt.want {
				t.Errorf("tunnelConnections() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_channelProblems(t *testing.T) {
	const (
		path = "/tmp/pg1/.s.PGSQL.5432"
		open = "debug1: server_request_direct_streamlocal: originator  port 0, target "
		port = "127.0.0.1 port 38471"
		dial = "debug1: server_request_direct_tcpip: originator 0.0.0.0 port 0, target "
	)
	few := func(opened, want int) []string {
		return []string{fmt.Sprintf("%d direct-streamlocal channels to %s in the log of "+
			"sshd, want at least %d", opened, path, want)}
	}
	fewPort := func(opened, want int) []string {
		return []string{fmt.Sprintf("%d direct-tcpip channels to %s in the log of "+
			"sshd, want at least %d", opened, port, want)}
	}
	type args struct {
		log     string
		request string
		target  string
		want    int
	}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{
			name: "empty log",
			args: args{request: streamlocalRequest, target: path, want: 1},
			want: few(0, 1),
		},
		{
			name: "channel to the socket",
			args: args{
				log: "Server listening on 127.0.0.1 port 22.\r\n" + open + path +
					"\r\ndebug1: channel 0: connected to " + path + " port -2\r\n",
				request: streamlocalRequest, target: path, want: 1,
			},
			want: nil,
		},
		{
			name: "as many channels as wanted",
			args: args{
				log:     open + path + "\n" + open + path + "\n" + open + path + "\n",
				request: streamlocalRequest, target: path, want: 3,
			},
			want: nil,
		},
		{
			name: "more channels than wanted",
			args: args{
				log:     open + path + "\n" + open + path + "\n" + open + path + "\n",
				request: streamlocalRequest, target: path, want: 2,
			},
			want: nil,
		},
		{
			name: "fewer channels than wanted",
			args: args{
				log:     open + path + "\n" + open + path + "\n",
				request: streamlocalRequest, target: path, want: 3,
			},
			want: few(2, 3),
		},
		{
			name: "one channel fewer than wanted",
			args: args{
				log: open + path + "\n" + open + path + "\n" + open + path + "\n" +
					open + path + "\n",
				request: streamlocalRequest, target: path, want: 5,
			},
			want: few(4, 5),
		},
		{
			name: "channel of another server",
			args: args{log: open + "/tmp/pg2/.s.PGSQL.5432\n", request: streamlocalRequest,
				target: path, want: 1},
			want: few(0, 1),
		},
		{
			name: "path is only a suffix of the target",
			args: args{log: open + "/x" + path + "\n", request: streamlocalRequest,
				target: path, want: 1},
			want: few(0, 1),
		},
		{
			name: "no request line",
			args: args{
				log:     "debug1: channel 0: connected to " + path + " port -2\n",
				request: streamlocalRequest, target: path, want: 1,
			},
			want: few(0, 1),
		},
		{
			name: "tcp channels to the port",
			args: args{
				log:     dial + port + "\n" + dial + port + "\n",
				request: tcpipRequest, target: port, want: 2,
			},
			want: nil,
		},
		{
			name: "fewer tcp channels than wanted",
			args: args{log: dial + port + "\n", request: tcpipRequest, target: port,
				want: 2},
			want: fewPort(1, 2),
		},
		{
			name: "tcp channel to another port",
			args: args{log: dial + "127.0.0.1 port 38472\n", request: tcpipRequest,
				target: port, want: 1},
			want: fewPort(0, 1),
		},
		{
			name: "port is only a suffix of the target",
			args: args{log: dial + "127.0.0.1 port 138471\n", request: tcpipRequest,
				target: port, want: 1},
			want: fewPort(0, 1),
		},
		{
			name: "streamlocal channels are not tcp channels",
			args: args{log: open + path + "\n", request: tcpipRequest, target: port,
				want: 1},
			want: fewPort(0, 1),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := channelProblems(tt.args.log, tt.args.request, tt.args.target,
				tt.args.want)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("channelProblems() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_sshProblems(t *testing.T) {
	type args struct {
		calls []dumpsCall
	}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{name: "no calls", want: []string{"no call of pg_dump"}},
		{
			name: "over ssh",
			args: args{calls: []dumpsCall{
				{"pg_dump", "", "pg", "127.0.0.1", "127.0.0.1 5 127.0.0.1 22", ""},
			}},
			want: nil,
		},
		{
			name: "without ssh",
			args: args{calls: []dumpsCall{{"pg_dump", "", "pg", "127.0.0.1", "", ""}}},
			want: []string{"pg_dump without SSH_CONNECTION"},
		},
		{
			name: "other programs are ignored",
			args: args{calls: []dumpsCall{{"psql", "", "pg", "/s", "", ""}}},
			want: []string{"no call of pg_dump"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sshProblems(tt.args.calls, "pg_dump", false)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("sshProblems() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_createsDatabase(t *testing.T) {
	type args struct {
		script string
		name   string
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "created",
			args: args{script: "CREATE DATABASE coder WITH TEMPLATE = template0;\n",
				name: "coder"},
			want: true,
		},
		{
			name: "created with quotes",
			args: args{script: "CREATE DATABASE \"a b\" WITH TEMPLATE = template0;\n",
				name: "a b"},
			want: true,
		},
		{
			name: "postgres is not created",
			args: args{script: "\\connect postgres\nCREATE DATABASE coder WITH X;\n",
				name: "postgres"},
			want: false,
		},
		{
			name: "other database with the prefix of the name",
			args: args{script: "CREATE DATABASE coder2 WITH X;\n", name: "coder"},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := createsDatabase(tt.args.script, tt.args.name); got != tt.want {
				t.Errorf("createsDatabase() = %v, want %v", got, tt.want)
			}
		})
	}
}
