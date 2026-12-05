// cspell:ignore pghost

package config_test

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
)

// duration returns a pointer to the duration d.
func duration(d time.Duration) *config.Duration {
	v := config.Duration(d)
	return &v
}

// pointer returns a pointer to a copy of v.
func pointer[T any](v T) *T {
	return &v
}

// effectiveHook returns a hook of command with the given effective values.
func effectiveHook(command string, timeout time.Duration, retries int, runOn string,
	sudo bool, env ...string) *config.Hook {
	if env == nil {
		env = []string{}
	}
	return &config.Hook{Command: []string{command}, Timeout: duration(timeout),
		Retries: pointer(retries), RunOn: pointer(runOn), Sudo: pointer(sudo), Env: env}
}

func TestHooks_Active(t *testing.T) {
	tests := []struct {
		name string
		h    *config.Hooks
		want bool
	}{
		{name: "nil"},
		{name: "empty", h: &config.Hooks{}},
		{name: "max_freeze only", h: &config.Hooks{MaxFreeze: duration(time.Minute)}},
		{name: "post only", h: &config.Hooks{Post: &config.Hook{}}, want: true},
		{name: "renew only", h: &config.Hooks{Renew: &config.RenewHook{}}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.h.Active(); got != tt.want {
				t.Errorf("Hooks.Active() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestHooks_Effective(t *testing.T) {
	type args struct {
		t *config.TargetSettings
	}
	ssh := &config.TargetSettings{Name: "db", Transport: "ssh", Sudo: true}
	local := &config.TargetSettings{Name: "local", Transport: "local", Sudo: true}
	given := &config.Hooks{
		MaxFreeze: duration(-time.Second),
		Pre: &config.Hook{Command: []string{"freeze"}, Timeout: duration(time.Second),
			Retries: pointer(2), RunOn: pointer("local"), Sudo: pointer(true),
			Env: []string{"PGHOST"}},
		Renew: &config.RenewHook{Hook: config.Hook{Command: []string{"renew"}},
			Every: duration(time.Minute)},
		Post: &config.Hook{Command: []string{"thaw"}, Sudo: pointer(false)},
	}
	runLocal := &config.Hooks{Pre: &config.Hook{Command: []string{"x"},
		RunOn: pointer("local")}}
	tests := []struct {
		name string
		h    *config.Hooks
		args args
		want *config.Hooks
	}{
		{name: "nil", args: args{t: ssh}},
		{name: "empty", h: &config.Hooks{}, args: args{t: ssh}, want: &config.Hooks{}},
		{
			name: "given values kept, defaults with the sudo of the target",
			h:    given,
			args: args{t: ssh},
			want: &config.Hooks{
				MaxFreeze: duration(-time.Second),
				Pre:       effectiveHook("freeze", time.Second, 2, "local", true, "PGHOST"),
				Renew: &config.RenewHook{
					Hook:  *effectiveHook("renew", time.Minute, 0, "target", true),
					Every: duration(time.Minute)},
				Post: effectiveHook("thaw", time.Minute, 0, "target", false),
			},
		},
		{
			name: "run_on local of an ssh target without sudo",
			h:    runLocal,
			args: args{t: ssh},
			want: &config.Hooks{Pre: effectiveHook("x", time.Minute, 0, "local", false)},
		},
		{
			name: "run_on local of a local target with its sudo",
			h:    runLocal,
			args: args{t: local},
			want: &config.Hooks{Pre: effectiveHook("x", time.Minute, 0, "local", true)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var before *config.Hooks
			if tt.h != nil {
				copied := *tt.h
				before = &copied
			}
			got := tt.h.Effective(tt.args.t)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Hooks.Effective() = %+v, want %+v", got, tt.want)
			}
			if tt.h != nil && !reflect.DeepEqual(tt.h, before) {
				t.Errorf("Hooks.Effective() changed the hooks to %+v", tt.h)
			}
		})
	}
}

func TestShow_hooks(t *testing.T) {
	const content = "---\nstorage:\n  url: /srv/storage\n  snapshot_id: main\n" +
		"  password: env:PASSWORD\n" +
		"targets:\n" +
		"  - name: db\n" +
		"    transport: ssh\n" +
		"    host: db.example.invalid\n" +
		"    user: root\n" +
		"    known_hosts: /etc/ssh/ssh_known_hosts\n" +
		"    sudo: true\n" +
		"    hooks:\n" +
		"      pre: {command: [freeze]}\n" +
		"      renew: {command: [renew], timeout: 10s, every: 30s}\n" +
		"      post: {command: [thaw], run_on: local}\n" +
		"    sources:\n" +
		"      - type: test\n" +
		"        id: data\n" +
		"        path: /srv/data\n" +
		"        hooks: {post: {command: [sync], run_on: local, sudo: true}}\n" +
		"  - name: plain\n" +
		"    transport: local\n" +
		"    sources: [{type: test, id: data, path: /srv/data}]\n"
	path := filepath.Join(t.TempDir(), "in.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	_, want := show(t, path)
	file := filepath.Join(t.TempDir(), "show.yaml")
	if err := os.WriteFile(file, want, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, got := show(t, file)
	if !bytes.Equal(got, want) {
		t.Errorf("Show() of the output = %s, want %s", got, want)
	}
	target := loaded.Config.Targets[0]
	wantTarget := &config.Hooks{
		Pre: effectiveHook("freeze", time.Minute, 0, "target", true),
		Renew: &config.RenewHook{
			Hook:  *effectiveHook("renew", 10*time.Second, 0, "target", true),
			Every: duration(30 * time.Second)},
		Post: effectiveHook("thaw", time.Minute, 0, "local", false),
	}
	if !reflect.DeepEqual(target.Hooks, wantTarget) {
		t.Errorf("Show() hooks of the target = %+v, want %+v", target.Hooks, wantTarget)
	}
	wantSource := &config.Hooks{Post: effectiveHook("sync", time.Minute, 0, "local", true)}
	if got := target.Sources[0].SourceHooks(); !reflect.DeepEqual(got, wantSource) {
		t.Errorf("Show() hooks of the source = %+v, want %+v", got, wantSource)
	}
	for _, p := range []string{"targets[0].hooks.max_freeze", "targets[1].hooks",
		"targets[1].sources[0].hooks"} {
		if loaded.Has(p) {
			t.Errorf("Show() output has %s", p)
		}
	}
	for _, p := range []string{"targets[0].hooks.pre.timeout", "targets[0].hooks.pre.env",
		"targets[0].sources[0].hooks.post.retries"} {
		if !loaded.Has(p) {
			t.Errorf("Show() output has no %s", p)
		}
	}
}
