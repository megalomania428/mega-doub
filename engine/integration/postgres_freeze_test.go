//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore pgdata pgx psql sshd sslmode

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/executable"
	"go.yaml.in/yaml/v4"
)

// TestPostgresFreeze copies the data directory of a cluster under the freezer pg-backup
// through here and loop in a parallel subtest per version, restores the copies with the
// WAL of the archive and ends the sessions of the freezer in a window. The versions
// share the binary, sshd and sudo -n.
func TestPostgresFreeze(t *testing.T) {
	unsetPgEnv(t)
	stand := newPgStand(t)
	shared := newDumpsShared(t, stand)
	rsync := requireProgram(t, "rsync")
	if shared.sudo != nil {
		// Without sudo -n psql of loop logs in with the password of the role; in GitHub
		// Actions run_as must work.
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("no run_as for psql of %s: %v", freezeProvider, shared.sudo)
		}
		t.Logf("psql of %s logs in with a password: %v", freezeProvider, shared.sudo)
	}
	t.Run("validate", func(t *testing.T) { validateFreezeTarget(t, shared.bin) })
	for _, version := range stand.versions {
		t.Run(fmt.Sprintf("pg%d", version), func(t *testing.T) {
			t.Parallel()
			newFreezeScenario(t, stand, version, shared, rsync).run(t)
		})
	}
}

// freezeConfigFreeze is the freeze of a source of the configuration of freezeScenario.
type freezeConfigFreeze struct {
	Provider string `yaml:"provider"`
	Client   string `yaml:"client"`
	BinDir   string `yaml:"bin_dir"`
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	User     string `yaml:"user"`
	Password string `yaml:"password"`
	SSLMode  string `yaml:"sslmode"`
	RunAs    string `yaml:"run_as"`
}

// freezeConfigSource is a source of the configuration of freezeScenario.
type freezeConfigSource struct {
	ID        string         `yaml:"id"`
	Type      string         `yaml:"type"`
	Paths     []string       `yaml:"paths"`
	Args      []string       `yaml:"args"`
	Rsync     string         `yaml:"rsync"`
	ExitCodes map[int]string `yaml:"exit_codes"`
	Hooks     struct {
		Post struct {
			Command []string `yaml:"command"`
		} `yaml:"post"`
		Freeze freezeConfigFreeze `yaml:"freeze"`
	} `yaml:"hooks"`
}

// freezeConfigTarget is a target of the configuration of freezeScenario.
type freezeConfigTarget struct {
	Name      string               `yaml:"name"`
	Transport string               `yaml:"transport"`
	Sources   []freezeConfigSource `yaml:"sources"`
}

func Test_freezeScenario_yaml(t *testing.T) {
	stand := &pgStand{user: "coder", role: "mega_doub"}
	src := &pgCluster{bin: "/opt/pg/bin", data: "/tmp/pg data", socket: "/tmp/pg 1",
		port: 40001}
	sshd := &sshServer{port: 40002, user: "coder", clientKey: "/tmp/ssh/id",
		knownHosts: "/tmp/ssh/known_hosts"}
	source := func(target string, freeze freezeConfigFreeze) freezeConfigSource {
		d := freezeConfigSource{ID: "pgdata", Type: "files",
			Paths: []string{"/tmp/pg data/./"}, Args: freezeArgs,
			Rsync:     "/tmp/work/gate-" + target + "/rsync",
			ExitCodes: map[int]string{24: "ok"}}
		d.Hooks.Post.Command = []string{"touch", "/tmp/work/post-" + target}
		freeze.Provider = "pg-backup"
		d.Hooks.Freeze = freeze
		return d
	}
	password := func(f freezeConfigFreeze, port int) freezeConfigFreeze {
		f.Host, f.Port, f.User = "127.0.0.1", port, "mega_doub"
		f.Password, f.SSLMode = "env:MEGA_DOUB_IT_PG_ROLE_PASSWORD", "disable"
		return f
	}
	here := freezeConfigTarget{Name: "here", Transport: "local",
		Sources: []freezeConfigSource{source("here",
			password(freezeConfigFreeze{Client: "pgx"}, 40001))}}
	loop := func(freeze freezeConfigFreeze) freezeConfigTarget {
		freeze.Client, freeze.BinDir = "psql", "/opt/pg/bin"
		return freezeConfigTarget{Name: "loop", Transport: "ssh",
			Sources: []freezeConfigSource{source("loop", freeze)}}
	}
	type fields struct {
		dumpsShared dumpsShared
	}
	tests := []struct {
		name   string
		fields fields
		want   []freezeConfigTarget
	}{
		{
			name:   "sudo works",
			fields: fields{dumpsShared: dumpsShared{sshd: sshd}},
			want: []freezeConfigTarget{here, loop(freezeConfigFreeze{Host: "/tmp/pg 1",
				Port: 5432, User: "coder", RunAs: "coder"})},
		},
		{
			name: "sudo fails",
			fields: fields{dumpsShared: dumpsShared{sshd: sshd,
				sudo: errors.New("no sudo")}},
			want: []freezeConfigTarget{here, loop(password(freezeConfigFreeze{}, 5432))},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &freezeScenario{
				dumpsScenario: &dumpsScenario{
					dumpsShared: tt.fields.dumpsShared,
					stand:       stand,
					src:         src,
					base: storageConfig{dir: "/tmp/work",
						url: "/tmp/work/storage"},
				},
				gates: map[string]freezeGate{
					"here": {script: "/tmp/work/gate-here/rsync"},
					"loop": {script: "/tmp/work/gate-loop/rsync"},
				},
				posts: map[string]string{"here": "/tmp/work/post-here",
					"loop": "/tmp/work/post-loop"},
			}
			var got struct {
				Targets []freezeConfigTarget `yaml:"targets"`
			}
			if err := yaml.Unmarshal([]byte(s.yaml()), &got); err != nil {
				t.Fatalf("freezeScenario.yaml() is not YAML: %v\n%s", err, s.yaml())
			}
			if !reflect.DeepEqual(got.Targets, tt.want) {
				t.Errorf("freezeScenario.yaml() targets = %+v, want %+v", got.Targets,
					tt.want)
			}
		})
	}
}

func Test_newFreezeGate(t *testing.T) {
	type args struct {
		argv []string
	}
	tests := []struct {
		name        string
		args        args
		wantEntered bool
		cancel      bool
	}{
		{name: "version passes", args: args{argv: []string{"--version"}}},
		{
			name:        "copy waits for the release",
			args:        args{argv: []string{"-a", "it's/", "dst dir/"}},
			wantEntered: true,
		},
		{
			name:        "cancel fails the gate",
			args:        args{argv: []string{"-a", "it's/", "dst dir/"}},
			wantEntered: true,
			cancel:      true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			out := filepath.Join(dir, "out")
			fake := filepath.Join(dir, "fake")
			script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >" + shellQuote(out) + "\n"
			must(t, executable.Write(fake, script))
			g := newFreezeGate(t, filepath.Join(dir, "gate"), fake)
			cmd := exec.Command(g.script, tt.args.argv...)
			must(t, cmd.Start())
			if tt.wantEntered {
				must(t, g.wait(time.Now().Add(10*time.Second)))
				// The gate holds rsync until the release.
				time.Sleep(300 * time.Millisecond)
				checkEntry(t, dir, "out", false, false)
				if tt.cancel {
					must(t, g.stop())
				} else {
					must(t, g.open())
				}
			}
			err := cmd.Wait()
			if tt.cancel {
				if code := exitCode(err); code != 1 {
					t.Errorf("the gate exit code %d, want 1", code)
				}
				checkEntry(t, dir, "out", false, false)
				must(t, g.waitGone(time.Now().Add(10*time.Second)))
				checkEntry(t, filepath.Join(dir, "gate"), "entered", false, true)
				return
			}
			must(t, err)
			data, err := os.ReadFile(out)
			must(t, err)
			if want := strings.Join(tt.args.argv, "\n") + "\n"; string(data) != want {
				t.Errorf("rsync got %q, want %q", data, want)
			}
			checkEntry(t, filepath.Join(dir, "gate"), "entered", false, tt.wantEntered)
		})
	}
}

func Test_restoreCommand(t *testing.T) {
	type args struct {
		archive string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "plain",
			args: args{archive: "/tmp/archive"},
			want: `'cp ''/tmp/archive''/%f %p'`,
		},
		{
			name: "quote, percent and backslash",
			args: args{archive: `/tmp/it's 100%\x`},
			want: `'cp ''/tmp/it''\\''''s 100%%\\x''/%f %p'`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := restoreCommand(tt.args.archive); got != tt.want {
				t.Errorf("restoreCommand() = %v, want %v", got, tt.want)
			}
		})
	}
}
