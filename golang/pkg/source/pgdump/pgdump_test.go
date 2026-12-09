// cspell:ignore pgconn pgdump pgsource

package pgdump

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
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/source/pgsource"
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
		name string
		cfg  config.SourceConfig
		id   string
	}{
		{
			name: "registered once and built",
			cfg:  Config{SourceBase: config.SourceBase{Type: Type, ID: "pg"}},
			id:   "pg",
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
			if s.ID() != tt.id {
				t.Errorf("Source.ID() = %q, want %q", s.ID(), tt.id)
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
		"      - type: pg_dump\n" +
		"        id: main\n" +
		"        format: tar\n" +
		"        databases_include: [app]\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	sources := loaded.Config.Targets[0].Sources
	if len(sources) != 1 {
		t.Fatalf("sources = %d, want 1", len(sources))
	}
	c, ok := sources[0].(Config)
	if !ok {
		t.Fatalf("source is %T, want Config", sources[0])
	}
	if c.ID != "main" || c.Format == nil || *c.Format != "tar" ||
		!reflect.DeepEqual(c.DatabasesInclude, []string{"app"}) {
		t.Errorf("Config = %+v, want id main, format tar, databases_include [app]", c)
	}
}

// base is the SourceBase of the cases of MarshalYAML.
var base = config.SourceBase{Type: Type, ID: "pg"}

// defaultConn are the effective connection fields of a Config without them.
func defaultConn() pgconn.Config {
	return pgconn.Config{Host: ptr(pgconn.DefaultHost), Port: ptr(pgconn.DefaultPort),
		RunOn: ptr(pgconn.RunOnTarget), Client: ptr(pgconn.ClientPsql)}
}

func TestConfig_MarshalYAML(t *testing.T) {
	conn := defaultConn()
	conn.Port = ptr(5433)
	tests := []struct {
		name    string
		c       Config
		want    any
		wantErr bool
	}{
		{
			name: "defaults",
			c:    Config{SourceBase: base},
			want: shown{Base: pgsource.Base{SourceBase: base, Config: defaultConn()},
				Parallel: 1, Format: "custom", Globals: true, Args: []string{}},
		},
		{
			name: "set values",
			c: Config{SourceBase: base, Config: pgconn.Config{Port: ptr(5433)},
				DatabasesInclude: []string{"app.*"}, DatabasesExclude: []string{"app_tmp"},
				Parallel: ptr(3), Format: ptr("tar"), Unpack: ptr(true),
				Globals: ptr(false), Args: []string{"--no-owner"}},
			want: shown{Base: pgsource.Base{SourceBase: base, Config: conn},
				DatabasesInclude: []string{"app.*"},
				DatabasesExclude: []string{"app_tmp"}, Parallel: 3, Format: "tar",
				Unpack: true, Args: []string{"--no-owner"}},
		},
		{
			name: "empty args",
			c:    Config{SourceBase: base, Format: ptr("plain"), Args: []string{}},
			want: shown{Base: pgsource.Base{SourceBase: base, Config: defaultConn()},
				Parallel: 1, Format: "plain", Globals: true, Args: []string{}},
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
	out, err := yaml.Dump(Config{SourceBase: base})
	if err != nil {
		t.Fatalf("yaml.Dump() error = %v", err)
	}
	text := string(out)
	for _, line := range []string{"parallel: 1", "format: custom", "unpack: false",
		"globals: true", "args: []", "run_on: target", "client: psql"} {
		if !slices.Contains(strings.Split(text, "\n"), line) {
			t.Errorf("YAML %q has no line %q", text, line)
		}
	}
	for _, key := range []string{"databases_include", "databases_exclude"} {
		if strings.Contains(text, key) {
			t.Errorf("YAML %q has the key %s", text, key)
		}
	}
	var node yaml.Node
	if err := yaml.Load(out, &node); err != nil {
		t.Fatalf("yaml.Load() error = %v", err)
	}
	cfg, err := pgsource.Decode[Config](&node)
	if err != nil {
		t.Fatalf("decode() error = %v", err)
	}
	c, ok := cfg.(Config)
	if !ok {
		t.Fatalf("decode() = %T, want Config", cfg)
	}
	s := newSource(c)
	if s.parallel != 1 || s.format != "custom" || s.unpack || !s.globals ||
		len(s.args) != 0 || s.include != nil || s.exclude != nil {
		t.Errorf("newSource() = %+v, want the defaults", s)
	}
}
