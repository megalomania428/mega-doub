// cspell:ignore ftwrl mariadb mbstream mysqlconn xtrabackup

package xtrabackup

import (
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// ptr returns a pointer to v.
func ptr[T any](v T) *T {
	return &v
}

func TestConfig_Validate(t *testing.T) {
	tests := []struct {
		name string
		c    Config
		want []string // paths of the problems in their order
	}{
		{name: "defaults", c: Config{SourceBase: config.SourceBase{Type: TypeMySQL}}},
		{name: "allowed fields and args",
			c: Config{SourceBase: config.SourceBase{Type: TypeMySQL},
				Config: mysqlconn.Config{Host: ptr("127.0.0.1")}, Mode: ptr(ModeStream),
				Unpack: ptr(true), Parallel: ptr(4),
				Args: []string{"--lock-ddl", "--innodb", "--tables", "app.*",
					"--ftwrl-wait-timeout=10", "--no-lock"}}},
		{name: "run_on local", c: Config{SourceBase: config.SourceBase{Type: TypeMariaDB},
			Config: mysqlconn.Config{RunOn: ptr(mysqlconn.RunOnLocal)}},
			want: []string{"run_on"}},
		{name: "localhost of xtrabackup", c: Config{SourceBase: config.SourceBase{
			Type: TypeMySQL}, Config: mysqlconn.Config{Host: ptr("LocalHost")}},
			want: []string{"host"}},
		{name: "localhost of mariadb-backup", c: Config{SourceBase: config.SourceBase{
			Type: TypeMariaDB}, Config: mysqlconn.Config{Host: ptr("localhost")}}},
		{name: "unknown mode", c: Config{SourceBase: config.SourceBase{Type: TypeMySQL},
			Mode: ptr("tar")}, want: []string{"mode"}},
		{name: "target_dir with unpack", c: Config{SourceBase: config.SourceBase{
			Type: TypeMySQL}, Mode: ptr(ModeTargetDir), Unpack: ptr(true)},
			want: []string{"mode", "unpack"}},
		{name: "parallel 0", c: Config{SourceBase: config.SourceBase{Type: TypeMariaDB},
			Parallel: ptr(0)}, want: []string{"parallel"}},
		{name: "forbidden forms of xtrabackup",
			c: Config{SourceBase: config.SourceBase{Type: TypeMySQL},
				Args: []string{"--Target_Dir=/x", "--loose-stream=xbstream", "-u", "root",
					"--history", "--skip-loose-no-server-version-check",
					"--register-redo-log-consumer", "--compress", "--page-tracking",
					"--redo-log-arch-dir=x:/d"}},
			want: []string{"args[0]", "args[1]", "args[2]", "args[4]", "args[5]",
				"args[6]", "args[7]", "args[8]", "args[9]"}},
		{name: "forbidden options of mariadb-backup",
			c: Config{SourceBase: config.SourceBase{Type: TypeMariaDB},
				Args: []string{"--ssl", "--protocol=TCP", "--PARALLEL=2", "-?",
					"--incremental-lsn=1", "--debug-sync=before_lock",
					"--debug-sleep-before-unlock=60"}},
			want: []string{"args[1]", "args[2]", "args[3]", "args[4]", "args[5]",
				"args[6]"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, p := range tt.c.Validate() {
				got = append(got, p.Path)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Validate() paths = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestConfig_MarshalYAML(t *testing.T) {
	tests := []struct {
		name string
		c    Config
		want []string // lines of the output
	}{
		{name: "defaults", c: Config{SourceBase: config.SourceBase{Type: TypeMySQL,
			ID: "phys"}},
			want: []string{"type: xtrabackup", "id: phys", "mode: stream", "unpack: false",
				"parallel: 1", "args: []"}},
		{name: "set values", c: Config{SourceBase: config.SourceBase{Type: TypeMariaDB,
			ID: "maria"}, Unpack: ptr(true), Parallel: ptr(3), Args: []string{"--no-lock"}},
			want: []string{"type: mariadb-backup", "unpack: true", "parallel: 3",
				"- --no-lock"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := yaml.Marshal(tt.c)
			if err != nil {
				t.Fatalf("yaml.Marshal() error = %v", err)
			}
			got := strings.Split(string(out), "\n")
			for _, want := range tt.want {
				found := false
				for _, line := range got {
					found = found || strings.TrimSpace(line) == want
				}
				if !found {
					t.Errorf("yaml.Marshal() = %q, want the line %q", out, want)
				}
			}
		})
	}
}

func TestRegister(t *testing.T) {
	Register()
	Register()
	tests := []struct {
		name        string
		typ         string
		wantProgram string
		wantStream  string
	}{
		{name: "xtrabackup", typ: TypeMySQL, wantProgram: "xtrabackup",
			wantStream: "xbstream"},
		{name: "mariadb-backup", typ: TypeMariaDB, wantProgram: "mariadb-backup",
			wantStream: "mbstream"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src, err := source.Build(Config{SourceBase: config.SourceBase{Type: tt.typ,
				ID: "x"}})
			if err != nil {
				t.Fatalf("source.Build() error = %v", err)
			}
			s, ok := src.(*Source)
			if !ok {
				t.Fatalf("source.Build() = %T, want *Source", src)
			}
			if s.ID() != "x" || s.program != tt.wantProgram || s.stream != tt.wantStream {
				t.Errorf("source.Build() = id %q, program %q, stream %q, want x, %q, %q",
					s.ID(), s.program, s.stream, tt.wantProgram, tt.wantStream)
			}
		})
	}
}
