package rclone

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
)

// base is the common part of the sources of the tests.
var base = config.SourceBase{Type: Type, ID: "artifacts"}

func ptr[T any](v T) *T {
	return &v
}

// head is the beginning of the YAML of a source of the tests.
const head = "type: rclone\nid: artifacts\nremote:\n  type: s3\n"

func TestDecode(t *testing.T) {
	tests := []struct {
		name string
		text string
		want Config
	}{
		{
			name: "absent keys",
			text: head,
			want: Config{SourceBase: base, Remote: Remote{Type: "s3"}},
		},
		{
			name: "null values",
			text: head + "  options: null\n  secrets: null\npath: null\n" +
				"filter_syntax: null\nfilters: null\ndelete_removed: null\nflags: null\n",
			want: Config{SourceBase: base, Remote: Remote{Type: "s3"}},
		},
		{
			name: "all fields",
			text: head + "  options:\n    provider: AWS\n  secrets:\n" +
				"    secret_access_key: vault:depot/s3-secret\n" +
				"path: bucket/prefix\nfilter_syntax: regexp\nfilters: ['- \\.tmp$']\n" +
				"delete_removed: false\nflags:\n  transfers: '8'\n",
			want: Config{SourceBase: base,
				Remote: Remote{Type: "s3", Options: map[string]string{"provider": "AWS"},
					Secrets: map[string]secret.Ref{
						"secret_access_key": "vault:depot/s3-secret"}},
				Path: "bucket/prefix", FilterSyntax: ptr("regexp"),
				Filters: []string{`- \.tmp$`}, DeleteRemoved: ptr(false),
				Flags: map[string]string{"transfers": "8"}},
		},
		{
			name: "empty collections",
			text: head + "filters: []\nflags: {}\n",
			want: Config{SourceBase: base, Remote: Remote{Type: "s3"},
				Filters: []string{}, Flags: map[string]string{}},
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
	remote := Remote{Type: "s3", Secrets: map[string]secret.Ref{
		"secret_access_key": "vault:depot/s3-secret"}}
	remoteTree := map[string]any{"type": "s3",
		"secrets": map[string]any{"secret_access_key": "vault:depot/s3-secret"}}
	tests := []struct {
		name string
		c    Config
		want map[string]any
	}{
		{
			name: "defaults",
			c:    Config{SourceBase: base, Remote: remote},
			want: map[string]any{"type": "rclone", "id": "artifacts", "remote": remoteTree,
				"path": "", "filter_syntax": "rclone", "filters": []any{},
				"delete_removed": true, "flags": map[string]any{}},
		},
		{
			name: "set values",
			c: Config{SourceBase: base, Remote: remote, Path: "/bucket",
				FilterSyntax: ptr("regexp"), Filters: []string{"- x"},
				DeleteRemoved: ptr(false), Flags: map[string]string{"fast_list": "true"}},
			want: map[string]any{"type": "rclone", "id": "artifacts", "remote": remoteTree,
				"path": "/bucket", "filter_syntax": "regexp", "filters": []any{"- x"},
				"delete_removed": false, "flags": map[string]any{"fast_list": "true"}},
		},
		{
			name: "empty values",
			c: Config{SourceBase: base, Remote: remote, FilterSyntax: ptr(""),
				Filters: []string{}, Flags: map[string]string{}},
			want: map[string]any{"type": "rclone", "id": "artifacts", "remote": remoteTree,
				"path": "", "filter_syntax": "", "filters": []any{},
				"delete_removed": true, "flags": map[string]any{}},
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
	tests := []struct {
		name string
		c    Config
	}{
		{
			name: "defaults",
			c: Config{SourceBase: base, Remote: Remote{Type: "s3",
				Secrets: map[string]secret.Ref{"secret_access_key": "vault:depot/s3"}}},
		},
		{
			name: "set values",
			c: Config{SourceBase: base, Remote: Remote{Type: "sftp",
				Options: map[string]string{"port": "2222"}}, Path: "data",
				FilterSyntax: ptr("regexp"), Filters: []string{"+ ^a/", "- ."},
				DeleteRemoved: ptr(false), Flags: map[string]string{"transfers": "8"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := yaml.Dump(tt.c)
			if err != nil {
				t.Fatalf("yaml.Dump() error = %v", err)
			}
			lines := strings.Split(string(out), "\n")
			for _, key := range []string{"path:", "filter_syntax:", "filters:",
				"delete_removed:", "flags:"} {
				if !slices.ContainsFunc(lines, func(l string) bool {
					return strings.HasPrefix(l, key)
				}) {
					t.Errorf("YAML %q has no key %s", out, key)
				}
			}
			var node yaml.Node
			if err := yaml.Load(out, &node); err != nil {
				t.Fatalf("yaml.Load() error = %v", err)
			}
			cfg, err := decode(&node)
			if err != nil {
				t.Fatalf("decode() error = %v", err)
			}
			c, ok := cfg.(Config)
			if !ok {
				t.Fatalf("decode() = %T, want Config", cfg)
			}
			if got, want := effective(c), effective(tt.c); !reflect.DeepEqual(got, want) {
				t.Errorf("effective values after the reload = %#v, want %#v", got, want)
			}
		})
	}
}
