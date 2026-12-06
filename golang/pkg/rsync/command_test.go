// cspell:ignore rsync aHAX askpass Kbd

package rsync

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// quoteWords quotes every word, none of which has a quote, as the -e command does.
func quoteWords(words ...string) string {
	for i, w := range words {
		words[i] = "'" + w + "'"
	}
	return strings.Join(words, " ")
}

func Test_job_command(t *testing.T) {
	// The cases keep the command of root, Test_job_commandOwner covers other users.
	stubOwner(t, 0, 0)
	type fields struct {
		opts       options
		ssh        bool
		exclude    []string
		keyFile    string
		askpass    string
		passphrase string
	}
	local := config.TargetSettings{Name: "t", Transport: "local"}
	sshTarget := func(change func(*config.TargetSettings)) config.TargetSettings {
		ts := config.TargetSettings{Name: "t", Transport: "ssh", Host: "db.example.invalid",
			Port: 22, User: "bob", Auth: []string{"agent"},
			KnownHosts:     "/etc/mega-doub/known_hosts",
			ConnectTimeout: config.Duration(10 * time.Second)}
		if change != nil {
			change(&ts)
		}
		return ts
	}
	// opts returns the options of a run on the target with the effective sudo of the
	// target and the values that the files source passes by default.
	opts := func(target config.TargetSettings, change func(*options)) options {
		o := options{paths: []string{"/etc", "/srv/my dir", "/var/www/"},
			args: []string{"-aHAX", "--delete"}, program: "rsync", remoteProgram: "rsync",
			sudo: target.Sudo, target: target,
			passphraseVar: "MEGA_DOUB_FILES_KEY_PASSPHRASE"}
		if change != nil {
			change(&o)
		}
		return o
	}
	head := []string{"-aHAX", "--delete", "-R", "--partial-dir=/state/rsync-partial/t/s",
		"--stats", "--no-human-readable"}
	with := func(parts ...[]string) []string {
		var out []string
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	agentShell := quoteWords("ssh", "-F", "/dev/null", "-o", "BatchMode=yes", "-o",
		"StrictHostKeyChecking=yes", "-o",
		`UserKnownHostsFile="/etc/mega-doub/known_hosts"`, "-o",
		"GlobalKnownHostsFile=/dev/null", "-o", "ConnectTimeout=10", "-o",
		"ServerAliveInterval=30", "-o", "IdentityFile=none", "-p", "22", "-l", "bob")
	remote := []string{"db.example.invalid:/etc", "db.example.invalid:/srv/my dir",
		"db.example.invalid:/var/www/"}
	tests := []struct {
		name   string
		fields fields
		want   transport.Cmd
	}{
		{
			name:   "local",
			fields: fields{opts: opts(local, nil)},
			want: transport.Cmd{Path: "rsync", Args: with(head,
				[]string{"/etc", "/srv/my dir", "/var/www/", "/copy/t/s/"})},
		},
		{
			name: "local with excludes before and after the args of the source",
			fields: fields{opts: opts(local, func(o *options) {
				o.paths = []string{"/etc"}
			}), exclude: []string{"--exclude=/etc/state/", "--exclude=/etc/c/"}},
			want: transport.Cmd{Path: "rsync", Args: with(
				[]string{"--exclude=/etc/state/", "--exclude=/etc/c/"}, head[:2],
				[]string{"--exclude=/etc/state/", "--exclude=/etc/c/"}, head[2:],
				[]string{"/etc", "/copy/t/s/"})},
		},
		{
			name: "local with excludes around args that clear the filters",
			fields: fields{opts: opts(local, func(o *options) {
				o.paths = []string{"/etc"}
				o.args = []string{"-aHAX", "--include=state/", "--filter=!", "-f!"}
			}), exclude: []string{"--exclude=/etc/state/"}},
			want: transport.Cmd{Path: "rsync", Args: with(
				[]string{"--exclude=/etc/state/", "-aHAX", "--include=state/",
					"--filter=!", "-f!", "--exclude=/etc/state/"}, head[2:],
				[]string{"/etc", "/copy/t/s/"})},
		},
		{
			name: "local with sudo of the target",
			fields: fields{opts: opts(
				config.TargetSettings{Name: "t", Transport: "local", Sudo: true}, nil)},
			want: transport.Cmd{Path: "rsync", Sudo: true, Args: with(head,
				[]string{"/etc", "/srv/my dir", "/var/www/", "/copy/t/s/"})},
		},
		{
			name: "local sudo of the source over the target, no args",
			fields: fields{opts: opts(
				config.TargetSettings{Name: "t", Transport: "local", Sudo: true},
				func(o *options) {
					o.args, o.sudo, o.program = []string{}, false, "/opt/rsync"
					o.paths = []string{"/etc"}
				})},
			want: transport.Cmd{Path: "/opt/rsync", Args: with(head[2:],
				[]string{"/etc", "/copy/t/s/"})},
		},
		{
			name:   "ssh agent",
			fields: fields{opts: opts(sshTarget(nil), nil), ssh: true},
			want: transport.Cmd{Path: "rsync", Args: with(head,
				[]string{"-e", agentShell, "--rsync-path='rsync'"}, remote,
				[]string{"/copy/t/s/"})},
		},
		{
			name: "ssh sudo and rsync_path with a space",
			fields: fields{opts: opts(
				sshTarget(func(ts *config.TargetSettings) { ts.Sudo = true }),
				func(o *options) {
					o.remoteProgram, o.paths = "/opt/my rsync", []string{"/etc"}
				}), ssh: true},
			want: transport.Cmd{Path: "rsync", Args: with(head,
				[]string{"-e", agentShell, "--rsync-path=sudo -n '/opt/my rsync'",
					"db.example.invalid:/etc", "/copy/t/s/"})},
		},
		{
			name: "ssh IPv6",
			fields: fields{opts: opts(sshTarget(func(ts *config.TargetSettings) {
				ts.Host = "2001:db8::1"
			}), func(o *options) { o.paths = []string{"/etc"} }), ssh: true},
			want: transport.Cmd{Path: "rsync", Args: with(head,
				[]string{"-e", agentShell, "--rsync-path='rsync'", "[2001:db8::1]:/etc",
					"/copy/t/s/"})},
		},
		{
			name: "ssh key with quotes, spaces and percent signs",
			fields: fields{opts: opts(sshTarget(func(ts *config.TargetSettings) {
				ts.Auth = []string{"key"}
				ts.KnownHosts = `/etc/k h/it's "q" 100%/known_hosts`
				ts.ConnectTimeout = config.Duration(1500 * time.Millisecond)
			}), func(o *options) { o.paths = []string{"/etc"} }), ssh: true,
				keyFile: "/state/files-1 %/key"},
			want: transport.Cmd{Path: "rsync", Args: with(head, []string{"-e",
				`'ssh' '-F' '/dev/null' '-o' 'BatchMode=yes' '-o' ` +
					`'StrictHostKeyChecking=yes' '-o' ` +
					`'UserKnownHostsFile="/etc/k h/it''s \"q\" 100%%/known_hosts"' ` +
					`'-o' 'GlobalKnownHostsFile=/dev/null' '-o' 'ConnectTimeout=2' ` +
					`'-o' 'ServerAliveInterval=30' '-o' 'IdentityAgent=none' '-o' ` +
					`'IdentityFile="/state/files-1 %%/key"' '-o' 'IdentitiesOnly=yes' ` +
					`'-p' '22' '-l' 'bob'`,
				"--rsync-path='rsync'", "db.example.invalid:/etc", "/copy/t/s/"})},
		},
		{
			name: "ssh agent and key with a passphrase",
			fields: fields{opts: opts(sshTarget(func(ts *config.TargetSettings) {
				ts.Auth = []string{"agent", "key"}
			}), func(o *options) { o.paths = []string{"/etc"} }), ssh: true,
				keyFile: "/state/files-1/key", askpass: "/state/files-1/askpass",
				passphrase: "secret value"},
			want: transport.Cmd{Path: "rsync", Args: with(head, []string{"-e",
				quoteWords("ssh", "-F", "/dev/null", "-o",
					"PreferredAuthentications=publickey", "-o",
					"PasswordAuthentication=no", "-o", "KbdInteractiveAuthentication=no",
					"-o", "StrictHostKeyChecking=yes", "-o",
					`UserKnownHostsFile="/etc/mega-doub/known_hosts"`, "-o",
					"GlobalKnownHostsFile=/dev/null", "-o", "ConnectTimeout=10", "-o",
					"ServerAliveInterval=30", "-o", `IdentityFile="/state/files-1/key"`,
					"-p", "22", "-l", "bob"),
				"--rsync-path='rsync'", "db.example.invalid:/etc", "/copy/t/s/"}),
				Env: []string{"SSH_ASKPASS=/state/files-1/askpass",
					"SSH_ASKPASS_REQUIRE=force",
					"MEGA_DOUB_FILES_KEY_PASSPHRASE=secret value"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			j := &job{
				o:          tt.fields.opts,
				dst:        "/copy/t/s",
				ssh:        tt.fields.ssh,
				exclude:    tt.fields.exclude,
				partial:    "/state/rsync-partial/t/s",
				keyFile:    tt.fields.keyFile,
				askpass:    tt.fields.askpass,
				passphrase: tt.fields.passphrase,
			}
			if got := j.command(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("job.command() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func Test_job_excludes(t *testing.T) {
	type fields struct {
		paths    []string
		ssh      bool
		stateDir string
		dst      string
		// dirs are created and links are made (link and its target) below the
		// temporary directory of the test; $R in the paths and in the want is this
		// directory, $RR is the same without the leading slash.
		dirs  []string
		files []string
		links [][2]string
		// denied are the directories that the process may not read or search, once
		// everything else is created.
		denied []string
	}
	tests := []struct {
		name    string
		fields  fields
		want    []string
		wantErr string
	}{
		{
			name: "outside of the paths",
			fields: fields{paths: []string{"/etc", "/srv/data/"}, stateDir: "/var/lib/s",
				dst: "/var/c/t/s"},
		},
		{
			name: "ssh target keeps the remote paths",
			fields: fields{paths: []string{"/"}, ssh: true, stateDir: "/var/lib/s",
				dst: "/var/c/t/s"},
		},
		{
			name: "root contains both",
			fields: fields{paths: []string{"/"}, stateDir: "/var/lib/s/main",
				dst: "/var/c/t/s"},
			want: []string{"--exclude=/var/lib/s/main/", "--exclude=/var/c/t/s/"},
		},
		{
			name: "component boundary",
			fields: fields{paths: []string{"/var/lib"}, stateDir: "/var/library/s",
				dst: "/var/lib2"},
		},
		{
			name: "inside the path with a trailing slash and dots",
			fields: fields{paths: []string{"/var/lib/", "/var/./lib/"},
				stateDir: "/var/lib/x/../s", dst: "/c"},
			want: []string{"--exclude=/var/lib/s/", "--exclude=/lib/s/"},
		},
		{
			name: "relative to the first cut",
			fields: fields{paths: []string{"/var/./lib", "/var/lib/./", "/./var/lib"},
				stateDir: "/var/lib/s", dst: "/c"},
			want: []string{"--exclude=/lib/s/", "--exclude=/s/", "--exclude=/var/lib/s/"},
		},
		{
			name: "wildcards are escaped",
			fields: fields{paths: []string{"/data"}, stateDir: `/data/a[1]*?\b`,
				dst: `/data/plain\x`},
			want: []string{`--exclude=/data/a\[1]\*\?\\b/`, `--exclude=/data/plain\x/`},
		},
		{
			name:   "duplicates once",
			fields: fields{paths: []string{"/a", "/a/"}, stateDir: "/a/s", dst: "/c"},
			want:   []string{"--exclude=/a/s/"},
		},
		{
			name: "link to the state directory is a lexical pattern, its target a real one",
			fields: fields{paths: []string{"$R/var/lib"}, stateDir: "$R/var/lib/state",
				dst: "$R/c", dirs: []string{"var/lib/backup-state"},
				links: [][2]string{{"var/lib/state", "backup-state"}}},
			want: []string{"--exclude=$R/var/lib/state/",
				"--exclude=$R/var/lib/backup-state/"},
		},
		{
			name: "link to the copy with a cut after the source",
			fields: fields{paths: []string{"$R/var/lib/./"}, stateDir: "$R/s",
				dst: "$R/var/lib/copy", dirs: []string{"var/lib/real-copy"},
				links: [][2]string{{"var/lib/copy", "real-copy"}}},
			want: []string{"--exclude=/copy/", "--exclude=/real-copy/"},
		},
		{
			name: "link in a parent component of the state directory",
			fields: fields{paths: []string{"$R/data"}, stateDir: "$R/var/lib/state",
				dst: "$R/c", dirs: []string{"data/lib/state"},
				links: [][2]string{{"var/lib", "../data/lib"}}},
			want: []string{"--exclude=$R/data/lib/state/"},
		},
		{
			name: "link in a parent component of the state directory with a cut",
			fields: fields{paths: []string{"$R/data/./lib"}, stateDir: "$R/var/lib/state",
				dst: "$R/c", dirs: []string{"data/lib/state"},
				links: [][2]string{{"var/lib", "../data/lib"}}},
			want: []string{"--exclude=/lib/state/"},
		},
		{
			name: "link in a parent component of the path",
			fields: fields{paths: []string{"$R/link/sub"}, stateDir: "$R/real/sub/state",
				dst: "$R/c", dirs: []string{"real/sub/state"},
				links: [][2]string{{"link", "real"}}},
			want: []string{"--exclude=$R/link/sub/state/"},
		},
		{
			name: "link in a parent component of the path with a cut before it",
			fields: fields{paths: []string{"$R/./link/sub"}, stateDir: "$R/real/sub/s",
				dst: "$R/c", dirs: []string{"real/sub/s"},
				links: [][2]string{{"link", "real"}}},
			want: []string{"--exclude=/link/sub/s/"},
		},
		{
			name: "link in a parent component of the copy",
			fields: fields{paths: []string{"$R/data"}, stateDir: "$R/s",
				dst: "$R/copy/t/s", dirs: []string{"data/t/s"},
				links: [][2]string{{"copy", "data"}}},
			want: []string{"--exclude=$R/data/t/s/"},
		},
		{
			name: "missing state directory below a link to the path",
			fields: fields{paths: []string{"$R/alias"}, stateDir: "$R/data/state",
				dst: "$R/c", dirs: []string{"data"}, links: [][2]string{{"alias", "data"}}},
			want: []string{"--exclude=$R/alias/state/"},
		},
		{
			name: "missing state directory with missing parents below a link",
			fields: fields{paths: []string{"$R/alias"}, stateDir: "$R/data/a/b/state",
				dst: "$R/c", dirs: []string{"data"}, links: [][2]string{{"alias", "data"}}},
			want: []string{"--exclude=$R/alias/a/b/state/"},
		},
		{
			name: "link outside of the path adds nothing",
			fields: fields{paths: []string{"$R/data"}, stateDir: "$R/var/state",
				dst: "$R/c", dirs: []string{"elsewhere/state"},
				links: [][2]string{{"var", "elsewhere"}}},
		},
		{
			name: "path inside the state directory through a link",
			fields: fields{paths: []string{"$R/alias/x"}, stateDir: "$R/state",
				dst: "$R/c", dirs: []string{"state/x"}, links: [][2]string{{"alias", "state"}}},
			wantErr: `source path "$R/alias/x" is the state directory "$R/state" or ` +
				"inside it",
		},
		{
			name: "missing path inside the state directory through a link",
			fields: fields{paths: []string{"$R/alias/state/rsync-partial/t"},
				stateDir: "$R/state", dst: "$R/c", dirs: []string{"state"},
				links: [][2]string{{"alias", "."}}},
			wantErr: `source path "$R/alias/state/rsync-partial/t" is the state ` +
				`directory "$R/state" or inside it`,
		},
		{
			name: "path through a link is the copy",
			fields: fields{paths: []string{"$R/var/copy"}, stateDir: "$R/s",
				dst: "$R/copy", dirs: []string{"copy"}, links: [][2]string{{"var", "."}}},
			wantErr: `source path "$R/var/copy" is the copy of the source "$R/copy" or ` +
				"inside it",
		},
		{
			name: "a missing directory is compared lexically",
			fields: fields{paths: []string{"$R/data"}, stateDir: "$R/data/state",
				dst: "$R/c", dirs: []string{"data"}},
			want: []string{"--exclude=$R/data/state/"},
		},
		{
			name: "same name under a cut of another path is a data loss",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/srv/a/state", dst: "$R/c",
				dirs: []string{"srv/a/state", "srv/b/state"}},
			wantErr: `source path "$R/srv/a/./": the exclusion of the state directory ` +
				`"$R/srv/a/state" would hide "$R/srv/b/state" of the source path ` +
				`"$R/srv/b/./"`,
		},
		{
			name: "same name under a cut of another path is a data loss for the copy",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/s", dst: "$R/srv/b/copy",
				dirs: []string{"srv/a/copy", "srv/b/copy"}},
			wantErr: `source path "$R/srv/b/./": the exclusion of the copy of the ` +
				`source "$R/srv/b/copy" would hide "$R/srv/a/copy" of the source path ` +
				`"$R/srv/a/./"`,
		},
		{
			name: "a link to a directory with data under the name of the state directory",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/srv/a/state", dst: "$R/c",
				dirs:  []string{"srv/a/state", "ext"},
				links: [][2]string{{"srv/b/state", "../../ext"}}},
			wantErr: `source path "$R/srv/a/./": the exclusion of the state directory ` +
				`"$R/srv/a/state" would hide "$R/srv/b/state" of the source path ` +
				`"$R/srv/b/./"`,
		},
		{
			name: "a link with a missing target under the name of the state directory",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/srv/a/state", dst: "$R/c",
				dirs:  []string{"srv/a/state"},
				links: [][2]string{{"srv/b/state", "nowhere"}}},
			wantErr: `source path "$R/srv/a/./": the exclusion of the state directory ` +
				`"$R/srv/a/state" would hide "$R/srv/b/state" of the source path ` +
				`"$R/srv/b/./"`,
		},
		{
			name: "a file under the name of the state directory",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/srv/a/state", dst: "$R/c",
				dirs: []string{"srv/a/state", "srv/b"}, files: []string{"srv/b/state"}},
			wantErr: `source path "$R/srv/a/./": the exclusion of the state directory ` +
				`"$R/srv/a/state" would hide "$R/srv/b/state" of the source path ` +
				`"$R/srv/b/./"`,
		},
		{
			name: "a link to a directory with data under the name of the copy",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/s", dst: "$R/srv/b/copy",
				dirs:  []string{"srv/b/copy", "ext"},
				links: [][2]string{{"srv/a/copy", "../../ext"}}},
			wantErr: `source path "$R/srv/b/./": the exclusion of the copy of the ` +
				`source "$R/srv/b/copy" would hide "$R/srv/a/copy" of the source path ` +
				`"$R/srv/a/./"`,
		},
		{
			name: "a link with a missing target under the name of the copy",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/s", dst: "$R/srv/b/copy",
				dirs:  []string{"srv/b/copy", "srv/a"},
				links: [][2]string{{"srv/a/copy", "nowhere"}}},
			wantErr: `source path "$R/srv/b/./": the exclusion of the copy of the ` +
				`source "$R/srv/b/copy" would hide "$R/srv/a/copy" of the source path ` +
				`"$R/srv/a/./"`,
		},
		{
			name: "a file under the name of the copy",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/s", dst: "$R/srv/b/copy",
				dirs: []string{"srv/a", "srv/b/copy"}, files: []string{"srv/a/copy"}},
			wantErr: `source path "$R/srv/b/./": the exclusion of the copy of the ` +
				`source "$R/srv/b/copy" would hide "$R/srv/a/copy" of the source path ` +
				`"$R/srv/a/./"`,
		},
		{
			name: "a link to the state directory itself under the same name",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/srv/a/state", dst: "$R/c", dirs: []string{"srv/a/state"},
				links: [][2]string{{"srv/b/state", "../a/state"}}},
			want: []string{"--exclude=/state/"},
		},
		{
			name: "a link to the copy itself under the same name",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/s", dst: "$R/srv/b/copy", dirs: []string{"srv/b/copy"},
				links: [][2]string{{"srv/a/copy", "../b/copy"}}},
			want: []string{"--exclude=/copy/"},
		},
		{
			name: "same name under a cut of another path that does not have it",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/srv/a/state", dst: "$R/c",
				dirs: []string{"srv/a/state", "srv/b/data"}},
			want: []string{"--exclude=/state/"},
		},
		{
			name: "path without a cut and a path with a cut share a name",
			fields: fields{paths: []string{"$R/var/lib", "$R/b/./$RR/var/lib"},
				stateDir: "$R/var/lib/state", dst: "$R/c",
				dirs: []string{"var/lib/state", "b/$RR/var/lib/state"}},
			wantErr: `source path "$R/var/lib": the exclusion of the state directory ` +
				`"$R/var/lib/state" would hide "$R/b$R/var/lib/state" of the source ` +
				`path "$R/b/./$RR/var/lib"`,
		},
		{
			name: "path with a cut and a path without a cut share a name",
			fields: fields{paths: []string{"$R/var/lib", "$R/b/./$RR/var/lib"},
				stateDir: "$R/b/$RR/var/lib/state", dst: "$R/c",
				dirs: []string{"var/lib/state", "b/$RR/var/lib/state"}},
			wantErr: `source path "$R/b/./$RR/var/lib": the exclusion of the state ` +
				`directory "$R/b/$RR/var/lib/state" would hide "$R/var/lib/state" of the ` +
				`source path "$R/var/lib"`,
		},
		{
			name: "same name under a cut of a path that the process cannot search",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/srv/a/state", dst: "$R/c",
				dirs: []string{"srv/a/state", "srv/b"}, denied: []string{"srv/b"}},
			wantErr: `source path "$R/srv/a/./": cannot check whether the exclusion of ` +
				`the state directory "$R/srv/a/state" hides "$R/srv/b/state" of the ` +
				`source path "$R/srv/b/./": lstat $R/srv/b/state: permission denied`,
		},
		{
			name: "same name under a cut of a path that the process cannot read",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/s", dst: "$R/srv/b/copy",
				dirs: []string{"srv/a", "srv/b/copy"}, denied: []string{"srv/a"}},
			wantErr: `source path "$R/srv/b/./": cannot check whether the exclusion of ` +
				`the copy of the source "$R/srv/b/copy" hides "$R/srv/a/copy" of the ` +
				`source path "$R/srv/a/./": lstat $R/srv/a/copy: permission denied`,
		},
		{
			name: "a directory that the process cannot search is deeper than the name",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/srv/a/sub/state", dst: "$R/c",
				dirs: []string{"srv/a/sub/state", "srv/b/sub"}, denied: []string{"srv/b/sub"}},
			wantErr: `source path "$R/srv/a/./": cannot check whether the exclusion of ` +
				`the state directory "$R/srv/a/sub/state" hides "$R/srv/b/sub/state" of ` +
				`the source path "$R/srv/b/./": lstat $R/srv/b/sub/state: permission ` +
				`denied`,
		},
		{
			name: "a directory that the process cannot search is not under the name",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/srv/a/state", dst: "$R/c",
				dirs:   []string{"srv/a/state", "srv/b/data", "srv/b/data/x"},
				denied: []string{"srv/b/data"}},
			want: []string{"--exclude=/state/"},
		},
		{
			name: "a file in the place of a directory of the other path is not a clash",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/x/./"},
				stateDir: "$R/srv/a/state", dst: "$R/c",
				dirs: []string{"srv/a/state", "srv/b"}, files: []string{"srv/b/x"}},
			want: []string{"--exclude=/state/"},
		},
		{
			name: "no clash when the other path does not have the name",
			fields: fields{paths: []string{"$R/var/lib", "$R/b/./$RR/var/lib"},
				stateDir: "$R/var/lib/state", dst: "$R/c",
				dirs: []string{"var/lib/state", "b/$RR/var/lib/data"}},
			want: []string{"--exclude=$R/var/lib/state/"},
		},
		{
			name: "two paths lead to the same state directory",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/c/./"},
				stateDir: "$R/srv/a/state", dst: "$R/c", dirs: []string{"srv/a/state"},
				links: [][2]string{{"srv/c", "a"}}},
			want: []string{"--exclude=/state/"},
		},
		{
			name: "the other path has the copy under the same name",
			fields: fields{paths: []string{"$R/srv/a/./", "$R/srv/b/./"},
				stateDir: "$R/srv/a/state", dst: "$R/srv/b/state",
				dirs: []string{"srv/a/state", "srv/b/state"}},
			want: []string{"--exclude=/state/"},
		},
		{
			name: "path is the state directory",
			fields: fields{paths: []string{"/etc", "/var/lib/s/"}, stateDir: "/var/lib/s",
				dst: "/c"},
			wantErr: `source path "/var/lib/s/" is the state directory "/var/lib/s" ` +
				"or inside it",
		},
		{
			name: "path is inside the state directory",
			fields: fields{paths: []string{"/var/lib/./s/x"}, stateDir: "/var/lib/s",
				dst: "/c"},
			wantErr: `source path "/var/lib/./s/x" is the state directory ` +
				`"/var/lib/s" or inside it`,
		},
		{
			name: "path is inside the copy",
			fields: fields{paths: []string{"/c/t/s/sub"}, stateDir: "/var/lib/s",
				dst: "/c/t/s/"},
			wantErr: `source path "/c/t/s/sub" is the copy of the source "/c/t/s" ` +
				"or inside it",
		},
		{
			name:    "root state directory",
			fields:  fields{paths: []string{"/etc"}, stateDir: "/", dst: "/c"},
			wantErr: `source path "/etc" is the state directory "/" or inside it`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			subst := strings.NewReplacer("$RR", strings.TrimPrefix(root, "/"), "$R", root)
			for _, d := range tt.fields.dirs {
				if err := os.MkdirAll(filepath.Join(root, subst.Replace(d)), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range tt.fields.files {
				if err := os.WriteFile(filepath.Join(root, f), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, l := range tt.fields.links {
				link := filepath.Join(root, l[0])
				if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(l[1], link); err != nil {
					t.Fatal(err)
				}
			}
			if len(tt.fields.denied) > 0 && os.Geteuid() == 0 {
				t.Skip("the permissions do not apply to root")
			}
			for _, d := range tt.fields.denied {
				dir := filepath.Join(root, d)
				if err := os.Chmod(dir, 0); err != nil {
					t.Fatal(err)
				}
				// Runs before the removal of the temporary directory.
				t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
			}
			var paths, want []string
			for _, p := range tt.fields.paths {
				paths = append(paths, subst.Replace(p))
			}
			for _, w := range tt.want {
				want = append(want, subst.Replace(w))
			}
			j := &job{
				o:   options{paths: paths, stateDir: subst.Replace(tt.fields.stateDir)},
				dst: filepath.Clean(subst.Replace(tt.fields.dst)),
				ssh: tt.fields.ssh,
			}
			got, err := j.excludes()
			if tt.wantErr != "" {
				if wantErr := subst.Replace(tt.wantErr); err == nil ||
					err.Error() != wantErr {
					t.Fatalf("job.excludes() error = %v, want %q", err, wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("job.excludes() error = %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("job.excludes() = %q, want %q", got, want)
			}
		})
	}
}
