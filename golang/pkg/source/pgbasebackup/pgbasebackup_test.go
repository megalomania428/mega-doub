// cspell:ignore basebackup pgbasebackup pgconn pgsource

package pgbasebackup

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
	Register()
	Register()
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := "targets:\n" +
		"  - name: db\n" +
		"    transport: local\n" +
		"    sources:\n" +
		"      - type: pg_basebackup\n" +
		"        id: pg\n" +
		"        wal_method: none\n" +
		"        checkpoint: spread\n" +
		"        unpack: true\n" +
		"        args: [-P]\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	for _, p := range config.Validate(loaded).Problems {
		if strings.HasPrefix(p.Path, "targets[0].sources[") {
			t.Errorf("source problem %s: %s", p.Path, p.Message)
		}
	}
	sources := loaded.Config.Targets[0].Sources
	if len(sources) != 1 {
		t.Fatalf("sources = %v, want one", sources)
	}
	c, ok := sources[0].(Config)
	if !ok {
		t.Fatalf("source is %T, want Config", sources[0])
	}
	want := Config{SourceBase: config.SourceBase{Type: Type, ID: "pg"},
		WalMethod: ptr("none"), Checkpoint: ptr("spread"), Unpack: ptr(true),
		Args: []string{"-P"}}
	if !reflect.DeepEqual(c, want) {
		t.Errorf("loaded source = %+v, want %+v", c, want)
	}
	built, err := source.Build(sources[0])
	if err != nil {
		t.Fatalf("source.Build() error = %v", err)
	}
	if s, ok := built.(*Source); !ok || s.ID() != "pg" {
		t.Errorf("source.Build() = %v, want *Source with ID pg", built)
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
	local := defaultConn()
	local.RunOn = ptr(pgconn.RunOnLocal)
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
				WalMethod: "fetch", Checkpoint: "fast", Unpack: false, Args: []string{}},
		},
		{
			name: "set values",
			c: Config{SourceBase: base, Config: pgconn.Config{Port: ptr(5433)},
				WalMethod: ptr("none"), Checkpoint: ptr("spread"), Unpack: ptr(true),
				Args: []string{"-P"}},
			want: shown{Base: pgsource.Base{SourceBase: base, Config: conn},
				WalMethod: "none", Checkpoint: "spread", Unpack: true, Args: []string{"-P"}},
		},
		{
			name: "local defaults",
			c:    Config{SourceBase: base, Config: pgconn.Config{RunOn: ptr(pgconn.RunOnLocal)}},
			want: shown{Base: pgsource.Base{SourceBase: base, Config: local},
				WalMethod: "stream", Checkpoint: "fast", Unpack: false, Args: []string{}},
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
	for _, line := range []string{"wal_method: fetch", "checkpoint: fast",
		"unpack: false", "args: []"} {
		if !slices.Contains(strings.Split(text, "\n"), line) {
			t.Errorf("YAML %q has no line %q", text, line)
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
	if s.walMethod != "fetch" || s.checkpoint != "fast" || s.unpack || len(s.args) != 0 {
		t.Errorf("newSource() = %+v, want the defaults", s)
	}
}
