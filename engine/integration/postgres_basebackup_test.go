//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore basebackup dbname localdir sshd sslmode

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"
)

// TestPostgresBasebackup backs up pg_basebackup of loop in both places of the run in a
// parallel subtest per version, restores the copies and starts a cluster from each. The
// versions share the binary, sshd and sudo -n.
func TestPostgresBasebackup(t *testing.T) {
	unsetPgEnv(t)
	stand := newPgStand(t)
	shared := newDumpsShared(t, stand)
	tar := requireProgram(t, "tar")
	if shared.sudo != nil {
		// Without sudo -n the sources of run_on: target log in with the password of the
		// role; in GitHub Actions run_as must work.
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("no run_as for pg_basebackup: %v", shared.sudo)
		}
		t.Logf("pg_basebackup of run_on: target logs in with a password: %v", shared.sudo)
	}
	t.Run("validate", func(t *testing.T) { validateStreamTarget(t, shared.bin) })
	for _, version := range stand.versions {
		t.Run(fmt.Sprintf("pg%d", version), func(t *testing.T) {
			t.Parallel()
			newBasebackupScenario(t, stand, version, shared, tar).run(t)
		})
	}
}

func Test_basebackupScenario_yaml(t *testing.T) {
	stand := &pgStand{user: "coder", role: "mega_doub"}
	src := &pgCluster{bin: "/opt/pg/bin", socket: "/tmp/pg 1", port: 40001}
	sshd := &sshServer{port: 40002, user: "coder", clientKey: "/tmp/ssh/id",
		knownHosts: "/tmp/ssh/known_hosts"}
	source := func(id string, unpack bool) dumpsConfigSource {
		return dumpsConfigSource{ID: id, Type: "pg_basebackup", BinDir: "/opt/pg/bin",
			Unpack: unpack}
	}
	withPassword := func(d dumpsConfigSource, port int) dumpsConfigSource {
		d.Host, d.Port, d.User = "127.0.0.1", port, "mega_doub"
		d.Password, d.SSLMode = "env:MEGA_DOUB_IT_PG_ROLE_PASSWORD", "disable"
		return d
	}
	local := func(id string, unpack bool) dumpsConfigSource {
		d := withPassword(source(id, unpack), 40001)
		d.RunOn, d.WalMethod = "local", "stream"
		return d
	}
	runAs := func(id string, unpack bool) dumpsConfigSource {
		d := source(id, unpack)
		d.Host, d.Port, d.User, d.RunAs = "/tmp/pg 1", 5432, "coder", "coder"
		d.WalMethod = "fetch"
		return d
	}
	password := func(id string, unpack bool) dumpsConfigSource {
		d := withPassword(source(id, unpack), 5432)
		d.WalMethod = "fetch"
		return d
	}
	loop := func(sources ...dumpsConfigSource) []dumpsConfigTarget {
		return []dumpsConfigTarget{{Name: "loop", Transport: "ssh", Host: "127.0.0.1",
			Port: 40002, User: "coder", Auth: []string{"key"}, Key: "file:/tmp/ssh/id",
			KnownHosts: "/tmp/ssh/known_hosts", Sources: sources}}
	}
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
			want: loop(runAs("tar", false), runAs("dir", true), local("local", false),
				local("localdir", true)),
		},
		{
			name: "sudo fails",
			fields: fields{dumpsShared: dumpsShared{sshd: sshd,
				sudo: errors.New("no sudo")}},
			want: loop(password("tar", false), password("dir", true),
				local("local", false), local("localdir", true)),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &basebackupScenario{dumpsScenario: &dumpsScenario{
				dumpsShared: tt.fields.dumpsShared,
				stand:       stand,
				src:         src,
				base:        storageConfig{dir: "/tmp/work", url: "/tmp/work/storage"},
			}}
			var got struct {
				Targets []dumpsConfigTarget `yaml:"targets"`
			}
			if err := yaml.Unmarshal([]byte(s.yaml()), &got); err != nil {
				t.Fatalf("basebackupScenario.yaml() is not YAML: %v\n%s", err, s.yaml())
			}
			if !reflect.DeepEqual(got.Targets, tt.want) {
				t.Errorf("basebackupScenario.yaml() targets = %+v, want %+v", got.Targets,
					tt.want)
			}
		})
	}
}

func Test_hasSegment(t *testing.T) {
	type args struct {
		files []string
		dirs  []string
	}
	tests := []struct {
		name    string
		args    args
		want    bool
		wantErr bool
	}{
		{name: "segment", args: args{files: []string{"000000010000000000000002"}},
			want: true},
		{
			name: "only the history and a status directory",
			args: args{files: []string{"00000002.history"},
				dirs: []string{"archive_status"}},
			want: false,
		},
		{
			name: "directory named as a segment",
			args: args{dirs: []string{"000000010000000000000002"}},
			want: false,
		},
		{
			name: "lowercase name",
			args: args{files: []string{"00000001000000000000000a"}},
			want: false,
		},
		{name: "empty"},
		{name: "no directory", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "pg_wal")
			if !tt.wantErr {
				must(t, os.Mkdir(dir, 0o700))
			}
			for _, name := range tt.args.files {
				must(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
			}
			for _, name := range tt.args.dirs {
				must(t, os.Mkdir(filepath.Join(dir, name), 0o700))
			}
			got, err := hasSegment(dir)
			if (err != nil) != tt.wantErr {
				t.Fatalf("hasSegment() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("hasSegment() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_writesInside(t *testing.T) {
	start := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	end := start.Add(10 * time.Second)
	at := func(seconds float64) time.Time {
		return start.Add(time.Duration(seconds * float64(time.Second)))
	}
	type args struct {
		writes []basebackupWrite
	}
	tests := []struct {
		name string
		args args
		want int
	}{
		{name: "no writes", want: 0},
		{
			name: "inside",
			args: args{writes: []basebackupWrite{{at(1), at(2)}, {at(3), at(4)}}},
			want: 2,
		},
		{
			name: "began before the start",
			args: args{writes: []basebackupWrite{{at(-1), at(1)}}},
			want: 0,
		},
		{
			name: "confirmed after the end",
			args: args{writes: []basebackupWrite{{at(9), at(11)}}},
			want: 0,
		},
		{
			name: "at the bounds",
			args: args{writes: []basebackupWrite{{at(0), at(1)}, {at(9), at(10)}}},
			want: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := writesInside(tt.args.writes, start, end); got != tt.want {
				t.Errorf("writesInside() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_basebackupConnString(t *testing.T) {
	type args struct {
		socket string
		user   string
		db     string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "plain",
			args: args{socket: "/tmp/pg1", user: "coder", db: "it_basebackup"},
			want: "host='/tmp/pg1' port=5432 user='coder' dbname='it_basebackup' " +
				"sslmode=disable",
		},
		{
			name: "space, quote and backslash",
			args: args{socket: `/tmp/a b`, user: `o'k`, db: `d\b`},
			want: `host='/tmp/a b' port=5432 user='o\'k' dbname='d\\b' sslmode=disable`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := basebackupConnString(tt.args.socket, tt.args.user, tt.args.db)
			if got != tt.want {
				t.Errorf("basebackupConnString() = %v, want %v", got, tt.want)
			}
		})
	}
}
