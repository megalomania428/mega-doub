// cspell:ignore rsync usermap groupmap chown chmod rwx aHAX

package files

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// stubOwner makes processOwner return uid and gid until the end of the test.
func stubOwner(t *testing.T, uid, gid int) {
	t.Helper()
	saved := processOwner
	t.Cleanup(func() { processOwner = saved })
	processOwner = func() (int, int) { return uid, gid }
}

func Test_ownership(t *testing.T) {
	type args struct {
		args []string
		uid  int
		gid  int
	}
	const chmod = "--chmod=Du+rwx,Fu+r"
	tests := []struct {
		name string
		args args
		want []string
	}{
		{name: "root", args: args{args: []string{"-aHAX"}}},
		{name: "root with another group", args: args{gid: 5}},
		{name: "user", args: args{args: []string{"-aHAX", "--delete"}, uid: 1000, gid: 1001},
			want: []string{chmod, "--chown=1000:1001"}},
		{name: "user without args", args: args{uid: 1000, gid: 1000},
			want: []string{chmod, "--chown=1000:1000"}},
		{name: "--chmod in the args", args: args{args: []string{"--chmod=go-rwx"},
			uid: 1000, gid: 1000}, want: []string{chmod, "--chown=1000:1000"}},
		{name: "--chown with =", args: args{args: []string{"-a", "--chown=backup:backup"},
			uid: 1000, gid: 1000}, want: []string{chmod}},
		{name: "--chown with the next element", args: args{args: []string{"--chown",
			"backup"}, uid: 1000, gid: 1000}, want: []string{chmod}},
		{name: "--usermap", args: args{args: []string{"--usermap=0:1000"}, uid: 1000,
			gid: 1000}, want: []string{chmod}},
		{name: "--groupmap with the next element", args: args{args: []string{"-a",
			"--groupmap", "*:backup"}, uid: 1000, gid: 1000}, want: []string{chmod}},
		{name: "--chown as the value of a long option", args: args{args: []string{
			"--exclude", "--chown=x"}, uid: 1000, gid: 1000},
			want: []string{chmod, "--chown=1000:1000"}},
		{name: "--usermap as the value of a short option", args: args{args: []string{
			"-f", "--usermap=x"}, uid: 1000, gid: 1000},
			want: []string{chmod, "--chown=1000:1000"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ownership(tt.args.args, tt.args.uid, tt.args.gid)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ownership() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_job_commandOwner(t *testing.T) {
	type fields struct {
		target config.TargetSettings
		ssh    bool
		// sudo is the sudo of the source, nil – the sudo of the target.
		sudo *bool
	}
	type args struct {
		uid int
		gid int
	}
	local := config.TargetSettings{Name: "t", Transport: "local", Sudo: true}
	remote := config.TargetSettings{Name: "t", Transport: "ssh", Host: "db.example.invalid",
		Port: 22, User: "bob", Auth: []string{"agent"}, Sudo: true,
		KnownHosts:     "/etc/mega-doub/known_hosts",
		ConnectTimeout: config.Duration(10 * time.Second)}
	tests := []struct {
		name   string
		fields fields
		args   args
		// want are the args of the command up to -R.
		want []string
	}{
		{name: "local under sudo", fields: fields{target: local},
			args: args{uid: 1000, gid: 1001},
			want: []string{"-aHAX", "--delete", "--chmod=Du+rwx,Fu+r", "--chown=1000:1001"}},
		{name: "local under sudo as root", fields: fields{target: local},
			want: []string{"-aHAX", "--delete"}},
		{name: "local without sudo of the source", fields: fields{target: local,
			sudo: ptr(false)}, args: args{uid: 1000}, want: []string{"-aHAX", "--delete"}},
		{name: "ssh under sudo", fields: fields{target: remote, ssh: true},
			args: args{uid: 1000}, want: []string{"-aHAX", "--delete"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubOwner(t, tt.args.uid, tt.args.gid)
			src := newSource(Config{SourceBase: config.SourceBase{Type: Type, ID: "s"},
				Paths: []string{"/etc"}, Sudo: tt.fields.sudo})
			j := &job{src: src, rt: &source.Runtime{Target: tt.fields.target},
				dst: "/copy/t/s", ssh: tt.fields.ssh, partial: "/state/rsync-partial/t/s"}
			args := j.command().Args
			got := args[:slices.Index(args, "-R")]
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("job.command().Args = %q, want %q before -R", args, tt.want)
			}
		})
	}
}
