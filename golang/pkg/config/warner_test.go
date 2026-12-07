package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
)

// warnerType is the source type and the freezer provider with warnings.
const warnerType = "warner-test"

// warnerSource is a source type with the warning of its field warn.
type warnerSource struct {
	config.SourceBase `yaml:",inline"`

	Warn string `yaml:"warn,omitempty"`
}

func (s warnerSource) Validate() []config.Problem {
	return nil
}

func (s warnerSource) Warnings() []config.Problem {
	return warnings(s.Warn)
}

// warnerFreezer is a freezer provider with the warning of its field warn.
type warnerFreezer struct {
	config.FreezerBase `yaml:",inline"`

	Warn string `yaml:"warn,omitempty"`
}

func (f warnerFreezer) Validate() []config.Problem {
	return nil
}

func (f warnerFreezer) Warnings() []config.Problem {
	return warnings(f.Warn)
}

// warnings returns the warning msg on the path warn, or none for an empty msg.
func warnings(msg string) []config.Problem {
	if msg == "" {
		return nil
	}
	return []config.Problem{{Path: "warn", Message: msg}}
}

func init() {
	config.Register(warnerType, func(node *yaml.Node,
		opts ...yaml.Option) (config.SourceConfig, error) {
		var s warnerSource
		err := node.Load(&s, opts...)
		return s, err
	})
	config.RegisterFreezer(warnerType, func(node *yaml.Node,
		opts ...yaml.Option) (config.FreezerConfig, error) {
		var f warnerFreezer
		err := node.Load(&f, opts...)
		return f, err
	})
}

// warnerConfig returns the configuration with a source and its freezer provider of
// warnerType and their fields warn.
func warnerConfig(source, freezer string) string {
	return "---\nstorage:\n  url: /srv/storage\n  snapshot_id: main\n" +
		"  password: env:PASSWORD\ntargets:\n  - name: db\n    transport: local\n" +
		"    sources:\n      - type: warner-test\n        id: data\n" +
		"        warn: " + source + "\n        hooks:\n          freeze:\n" +
		"            provider: warner-test\n            warn: " + freezer + "\n"
}

func TestValidate_warner(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []config.Problem
	}{
		{
			name: "warnings of the source and of the freezer provider",
			text: warnerConfig("source warning", "freezer warning"),
			want: []config.Problem{
				{Line: 12, Column: 15, Path: "targets[0].sources[0].warn",
					Message: "source warning"},
				{Line: 16, Column: 19, Path: "targets[0].sources[0].hooks.freeze.warn",
					Message: "freezer warning"},
			},
		},
		{name: "no warnings", text: warnerConfig("''", "''")},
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
