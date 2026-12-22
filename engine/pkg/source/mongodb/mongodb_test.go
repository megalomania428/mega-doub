// cspell:ignore mongoconn noplog oplog

package mongodb

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/config"
)

// base is the common part of the sources of the tests.
var base = config.SourceBase{Type: Type, ID: "mongo-main"}

func ptr[T any](v T) *T {
	return &v
}

// head is the beginning of the YAML of a source of the tests.
const head = "type: mongodb\nid: mongo-main\n"

func TestDecode(t *testing.T) {
	timeout := config.Duration(30 * time.Minute)
	tests := []struct {
		name string
		text string
		want Config
	}{
		{
			name: "absent keys",
			text: head,
			want: Config{SourceBase: base},
		},
		{
			name: "all fields",
			text: head + "hosts: ['db1:27017']\nthrough: direct\n" +
				"databases_include: ['app_.*']\ndatabases_exclude: []\n" +
				"collections_include: ['.*']\ncollections_exclude: ['tmp_.*']\n" +
				"format: bson\narchive: false\noplog: false\n" +
				"parallel_collections: 2\ntimeout: 30m\n",
			want: Config{SourceBase: base,
				Config: mongoconn.Config{Hosts: []string{"db1:27017"},
					Through: ptr("direct")},
				DatabasesInclude: []string{"app_.*"}, DatabasesExclude: []string{},
				CollectionsInclude: []string{".*"}, CollectionsExclude: []string{"tmp_.*"},
				Format: ptr("bson"), Archive: ptr(false), Oplog: ptr(false),
				ParallelCollections: ptr(2), Timeout: &timeout},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var node yaml.Node
			if err := yaml.Load([]byte(tt.text), &node); err != nil {
				t.Fatalf("yaml.Load() error = %v", err)
			}
			got, err := decode(&node)
			if err != nil {
				t.Fatalf("decode() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("decode() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestConfig_MarshalYAML(t *testing.T) {
	tests := []struct {
		name string
		c    Config
		want map[string]any
	}{
		{
			name: "defaults",
			c:    Config{SourceBase: base},
			want: map[string]any{"type": "mongodb", "id": "mongo-main",
				"hosts": []any{mongoconn.DefaultHost}, "auth_db": "admin", "tls": false,
				"read_preference": "secondary", "databases_include": []any{},
				"databases_exclude":   []any{"local", "config", "admin"},
				"collections_include": []any{}, "collections_exclude": []any{},
				"format": "bson", "archive": false, "oplog": false,
				"parallel_collections": 4, "timeout": "4h0m0s"},
		},
		{
			name: "set values",
			c: Config{SourceBase: base,
				Config:           mongoconn.Config{URI: "env:MONGO_URI"},
				DatabasesExclude: []string{}, CollectionsExclude: []string{"tmp_.*"},
				ParallelCollections: ptr(1),
				Format:              ptr(formatJSON),
				Timeout:             ptr(config.Duration(90 * time.Second))},
			want: map[string]any{"type": "mongodb", "id": "mongo-main",
				"uri": "env:MONGO_URI", "databases_include": []any{},
				"databases_exclude": []any{}, "collections_include": []any{},
				"collections_exclude": []any{"tmp_.*"}, "format": "json",
				"archive": false, "oplog": false, "parallel_collections": 1,
				"timeout": "1m30s"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := yaml.Dump(tt.c)
			if err != nil {
				t.Fatalf("yaml.Dump() error = %v", err)
			}
			var got map[string]any
			if err := yaml.Load(out, &got); err != nil {
				t.Fatalf("yaml.Load() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("yaml.Dump() = %q loads as %#v, want %#v", out, got, tt.want)
			}
		})
	}
}

func TestConfig_MarshalYAML_roundTrip(t *testing.T) {
	c := Config{SourceBase: base, Config: mongoconn.Config{Through: ptr("tunnel")},
		DatabasesInclude: []string{"app"}, CollectionsExclude: []string{"x"},
		ParallelCollections: ptr(8), Timeout: ptr(config.Duration(time.Hour))}
	out, err := yaml.Dump(c)
	if err != nil {
		t.Fatalf("yaml.Dump() error = %v", err)
	}
	var node yaml.Node
	if err := yaml.Load(out, &node); err != nil {
		t.Fatalf("yaml.Load() error = %v", err)
	}
	cfg, err := decode(&node)
	if err != nil {
		t.Fatalf("decode() error = %v", err)
	}
	back, ok := cfg.(Config)
	if !ok {
		t.Fatalf("decode() = %T, want Config", cfg)
	}
	if got, want := effective(back), effective(c); !reflect.DeepEqual(got, want) {
		t.Errorf("effective values after the reload = %#v, want %#v", got, want)
	}
}

func TestNewSource(t *testing.T) {
	s := newSource(Config{SourceBase: base})
	want := &Source{id: "mongo-main", databasesInclude: []string{},
		databasesExclude:   []string{"local", "config", "admin"},
		collectionsInclude: []string{}, collectionsExclude: []string{},
		format: formatBSON, parallelCollections: 4, timeout: 4 * time.Hour}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("newSource() = %#v, want %#v", s, want)
	}
	if s.ID() != "mongo-main" {
		t.Errorf("ID() = %q, want mongo-main", s.ID())
	}
}

func TestRegister(t *testing.T) {
	Register()
	Register()
	text := "targets:\n  - name: db\n    transport: local\n    sources:\n" +
		"      - type: mongodb\n        id: one\n        format: json\n" +
		"        archive: true\n        oplog: true\n        parallel_collections: 0\n" +
		"        databases_include: ['(']\n        through: tunnel\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	result := config.Validate(loaded)
	var problems []string
	for _, p := range result.Problems {
		if strings.Contains(p.Path, ".sources[") {
			problems = append(problems, p.Path)
		}
	}
	for _, want := range []string{"databases_include[0]", "format", "archive", "oplog",
		"parallel_collections"} {
		path := "targets[0].sources[0]." + want
		if !strings.Contains(strings.Join(problems, "\n"), path) {
			t.Errorf("problems %q have no %s", problems, path)
		}
	}
	warned := false
	for _, w := range result.Warnings {
		warned = warned || strings.HasPrefix(w.Path, "targets[0].sources[0]")
	}
	if !warned {
		t.Errorf("warnings %v have none of the source: through tunnel with local",
			result.Warnings)
	}
	if _, ok := loaded.Config.Targets[0].Sources[0].(Config); !ok {
		t.Errorf("source is %T, want Config", loaded.Config.Targets[0].Sources[0])
	}
}
