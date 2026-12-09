// cspell:ignore dumpall pgconn pgdumpall pgsource

package pgdumpall

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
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

// base is the SourceBase of the cases of MarshalYAML.
var base = config.SourceBase{Type: Type, ID: "pg"}

// defaultConn are the effective connection fields of a Config without them.
func defaultConn() pgconn.Config {
	return pgconn.Config{Host: ptr(pgconn.DefaultHost), Port: ptr(pgconn.DefaultPort),
		RunOn: ptr(pgconn.RunOnTarget), Client: ptr(pgconn.ClientPsql)}
}

func TestConfig_MarshalYAML(t *testing.T) {
	conn := defaultConn()
	conn.Port, conn.RunOn = ptr(5433), ptr(pgconn.RunOnLocal)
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
				Args: []string{}},
		},
		{
			name: "set values",
			c: Config{SourceBase: base,
				Config: pgconn.Config{Port: ptr(5433), RunOn: ptr(pgconn.RunOnLocal)},
				Args:   []string{"--clean"}},
			want: shown{Base: pgsource.Base{SourceBase: base, Config: conn},
				Args: []string{"--clean"}},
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
	for _, line := range []string{"type: pg_dumpall", "run_on: target", "client: psql",
		"args: []"} {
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
	if !reflect.DeepEqual(c.Effective(), defaultConn()) || len(newSource(c).args) != 0 {
		t.Errorf("decode() = %+v, want the defaults", c)
	}
}
