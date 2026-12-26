// cspell:ignore dbsource mariadb mysqlconn mysqldump

package mysqldump

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/source/dbsource"
)

// skipOrFail skips the test; in GitHub Actions the test fails instead.
func skipOrFail(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}

// requirePrograms skips the test when a program is not in PATH; in GitHub Actions the
// test fails instead.
func requirePrograms(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			skipOrFail(t, fmt.Sprintf("%s is not in PATH: %v", name, err))
		}
	}
}

// logRecorder keeps the JSON records of its logger.
type logRecorder struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write stores the output of the handler.
func (r *logRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}

// logger returns a logger of every level that writes into the recorder.
func (r *logRecorder) logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(r, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// records returns the records with the message msg, numbers as float64.
func (r *logRecorder) records(t *testing.T, msg string) []map[string]any {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []map[string]any
	scanner := bufio.NewScanner(bytes.NewReader(r.buf.Bytes()))
	for scanner.Scan() {
		var rec map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
			t.Fatalf("decode record %q: %v", scanner.Text(), err)
		}
		if rec["msg"] == msg {
			out = append(out, rec)
		}
	}
	return out
}

func ptr[T any](v T) *T {
	return &v
}

func TestRegister(t *testing.T) {
	tests := []struct {
		name        string
		cfg         config.SourceConfig
		id          string
		wantProgram string
		wantFamily  mysqlconn.Family
	}{
		{
			name:        "mysqldump",
			cfg:         Config{SourceBase: config.SourceBase{Type: TypeMySQL, ID: "my"}},
			id:          "my",
			wantProgram: "mysqldump",
			wantFamily:  mysqlconn.FamilyMySQL,
		},
		{
			name:        "mariadb-dump",
			cfg:         Config{SourceBase: config.SourceBase{Type: TypeMariaDB, ID: "ma"}},
			id:          "ma",
			wantProgram: "mariadb-dump",
			wantFamily:  mysqlconn.FamilyMariaDB,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			Register()
			Register()
			got, err := source.Build(tt.cfg)
			if err != nil {
				t.Fatalf("source.Build() error = %v", err)
			}
			s, ok := got.(*Source)
			if !ok {
				t.Fatalf("source.Build() = %T, want *Source", got)
			}
			if s.ID() != tt.id || s.program != tt.wantProgram || s.family != tt.wantFamily {
				t.Errorf("Source = %q, %q, %q, want %q, %q, %q", s.ID(), s.program,
					s.family, tt.id, tt.wantProgram, tt.wantFamily)
			}
		})
	}
}

func TestRegister_loadsConfig(t *testing.T) {
	Register()
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := "targets:\n" +
		"  - name: db\n" +
		"    transport: local\n" +
		"    sources:\n" +
		"      - type: mysqldump\n" +
		"        id: my\n" +
		"        databases_include: [app]\n" +
		"      - type: mariadb-dump\n" +
		"        id: ma\n" +
		"        parallel: 2\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	sources := loaded.Config.Targets[0].Sources
	if len(sources) != 2 {
		t.Fatalf("sources = %d, want 2", len(sources))
	}
	my, ok := sources[0].(Config)
	if !ok || my.Type != TypeMySQL || my.ID != "my" ||
		!reflect.DeepEqual(my.DatabasesInclude, []string{"app"}) {
		t.Errorf("source 0 = %#v, want mysqldump my with databases_include [app]", sources[0])
	}
	ma, ok := sources[1].(Config)
	if !ok || ma.Type != TypeMariaDB || ma.ID != "ma" || ma.Parallel == nil ||
		*ma.Parallel != 2 {
		t.Errorf("source 1 = %#v, want mariadb-dump ma with parallel 2", sources[1])
	}
}

// base is the SourceBase of the cases of MarshalYAML.
var base = config.SourceBase{Type: TypeMySQL, ID: "my"}

// defaultConn are the effective connection fields of a Config without them.
func defaultConn() mysqlconn.Config {
	return mysqlconn.Config{Host: ptr(mysqlconn.DefaultHost),
		Port: ptr(mysqlconn.DefaultPort), RunOn: ptr(mysqlconn.RunOnTarget),
		Client: ptr(mysqlconn.ClientMysql)}
}

func TestConfig_MarshalYAML(t *testing.T) {
	conn := defaultConn()
	conn.Port = ptr(3307)
	tests := []struct {
		name    string
		c       Config
		want    any
		wantErr bool
	}{
		{
			name: "defaults",
			c:    Config{SourceBase: base},
			want: shown{Base: dbsource.Base[mysqlconn.Config]{SourceBase: base,
				Config: defaultConn()}, Parallel: 1, Args: []string{}},
		},
		{
			name: "set values",
			c: Config{SourceBase: base, Config: mysqlconn.Config{Port: ptr(3307)},
				DatabasesInclude: []string{"app.*"}, DatabasesExclude: []string{"app_tmp"},
				Parallel: ptr(3), Globals: ptr(false), Args: []string{"--no-data"}},
			want: shown{Base: dbsource.Base[mysqlconn.Config]{SourceBase: base,
				Config: conn}, DatabasesInclude: []string{"app.*"},
				DatabasesExclude: []string{"app_tmp"}, Parallel: 3, Globals: ptr(false),
				Args: []string{"--no-data"}},
		},
		{
			name: "empty args",
			c:    Config{SourceBase: base, Args: []string{}},
			want: shown{Base: dbsource.Base[mysqlconn.Config]{SourceBase: base,
				Config: defaultConn()}, Parallel: 1, Args: []string{}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.c.MarshalYAML()
			if (err != nil) != tt.wantErr {
				t.Errorf("Config.MarshalYAML() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.MarshalYAML() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestConfig_MarshalYAML_roundTrip(t *testing.T) {
	tests := []struct {
		name        string
		c           Config
		wantLines   []string
		wantGlobals *bool
	}{
		{name: "defaults", c: Config{SourceBase: base},
			wantLines: []string{"type: mysqldump", "parallel: 1", "args: []",
				"run_on: target", "client: mysql"}},
		{name: "globals false", c: Config{SourceBase: base, Globals: ptr(false)},
			wantLines: []string{"globals: false", "args: []"}, wantGlobals: ptr(false)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := yaml.Dump(tt.c)
			if err != nil {
				t.Fatalf("yaml.Dump() error = %v", err)
			}
			text := string(out)
			for _, line := range tt.wantLines {
				if !slices.Contains(strings.Split(text, "\n"), line) {
					t.Errorf("YAML %q has no line %q", text, line)
				}
			}
			keys := []string{"databases_include", "databases_exclude"}
			if tt.wantGlobals == nil {
				keys = append(keys, "globals")
			}
			for _, key := range keys {
				if strings.Contains(text, key) {
					t.Errorf("YAML %q has the key %s", text, key)
				}
			}
			var node yaml.Node
			if err := yaml.Load(out, &node); err != nil {
				t.Fatalf("yaml.Load() error = %v", err)
			}
			cfg, err := dbsource.Decode[Config](&node)
			if err != nil {
				t.Fatalf("Decode() error = %v", err)
			}
			c, ok := cfg.(Config)
			if !ok {
				t.Fatalf("Decode() = %T, want Config", cfg)
			}
			if problems := c.Validate(); problems != nil {
				t.Errorf("Config.Validate() of the output = %v, want none", problems)
			}
			s := newSource(c)
			if s.parallel != 1 || len(s.args) != 0 || s.include != nil || s.exclude != nil ||
				!reflect.DeepEqual(c.Globals, tt.wantGlobals) {
				t.Errorf("newSource() = %+v, globals %v, want the defaults and %v", s,
					c.Globals, tt.wantGlobals)
			}
		})
	}
}
