package config_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
)

// wholeWarnerType is the source type with a warner of the whole configuration.
const wholeWarnerType = "whole-warner-test"

// wholeWarnerSource is a source type without problems and warnings of its own.
type wholeWarnerSource struct {
	config.SourceBase `yaml:",inline"`
}

func (s wholeWarnerSource) Validate() []config.Problem {
	return nil
}

func init() {
	config.Register(wholeWarnerType, func(node *yaml.Node,
		opts ...yaml.Option) (config.SourceConfig, error) {
		var s wholeWarnerSource
		err := node.Load(&s, opts...)
		return s, err
	})
	config.RegisterWholeWarner(wholeWarnerType, idWarner("whole"))
	// The repeated type keeps the first warner.
	config.RegisterWholeWarner(wholeWarnerType, idWarner("repeated"))
}

// idWarner returns the warner that warns with msg at the id of every source of
// wholeWarnerType in all the targets.
func idWarner(msg string) config.WholeWarner {
	return func(c *config.Config) []config.Problem {
		var warnings []config.Problem
		for i, t := range c.Targets {
			for j, s := range t.Sources {
				if s.SourceType() == wholeWarnerType {
					warnings = append(warnings, config.Problem{
						Path: fmt.Sprintf("targets[%d].sources[%d].id", i, j), Message: msg})
				}
			}
		}
		return warnings
	}
}

// wholeWarnerConfig returns the configuration with two targets and the sources of the
// types in order, one source per target.
func wholeWarnerConfig(first, second string) string {
	return "---\nstorage:\n  url: /srv/storage\n  snapshot_id: main\n" +
		"  password: env:PASSWORD\ntargets:\n" +
		"  - name: db\n    transport: local\n    sources:\n" +
		"      - type: " + first + "\n        id: one\n" +
		"  - name: web\n    transport: local\n    sources:\n" +
		"      - type: " + second + "\n        id: two\n"
}

func TestValidate_wholeWarner(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []config.Problem
	}{
		{
			name: "sources of two targets",
			text: wholeWarnerConfig(wholeWarnerType, wholeWarnerType),
			want: []config.Problem{
				{Line: 11, Column: 13, Path: "targets[0].sources[0].id", Message: "whole"},
				{Line: 16, Column: 13, Path: "targets[1].sources[0].id", Message: "whole"},
			},
		},
		{
			name: "a source of another type",
			text: wholeWarnerConfig(warnerType, wholeWarnerType),
			want: []config.Problem{
				{Line: 16, Column: 13, Path: "targets[1].sources[0].id", Message: "whole"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "main.yaml")
			if err := os.WriteFile(path, []byte(tt.text), 0o600); err != nil {
				t.Fatal(err)
			}
			loaded, err := config.Load(path)
			if err != nil {
				t.Fatalf("config.Load() error = %v", err)
			}
			result := config.Validate(loaded)
			if len(result.Problems) != 0 {
				t.Errorf("config.Validate() problems = %v, want none", result.Problems)
			}
			for i := range tt.want {
				tt.want[i].File = loaded.Path
			}
			if len(result.Warnings) != len(tt.want) {
				t.Fatalf("config.Validate() warnings = %v, want %v", result.Warnings,
					tt.want)
			}
			for i, w := range tt.want {
				if result.Warnings[i] != w {
					t.Errorf("warning %d = %v, want %v", i, result.Warnings[i], w)
				}
			}
		})
	}
}
