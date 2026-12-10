package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
)

// secretPathType is the source type with secrets, whose key a has a problem of its own.
const secretPathType = "secret-path-test"

const secretPathMessage = "source problem"

type secretPathSource struct {
	config.SourceBase `yaml:",inline"`

	Secrets map[string]secret.Ref `yaml:"secrets"`
}

func (s secretPathSource) Validate() []config.Problem {
	if _, ok := s.Secrets["a"]; ok {
		return []config.Problem{{Path: "secrets.a", Message: secretPathMessage}}
	}
	return nil
}

func init() {
	config.Register(secretPathType, func(node *yaml.Node,
		opts ...yaml.Option) (config.SourceConfig, error) {
		var s secretPathSource
		err := node.Load(&s, opts...)
		return s, err
	})
}

func TestValidate_secretPathWithProblem(t *testing.T) {
	const prefix = "targets[0].sources[0].secrets."
	tests := []struct {
		name    string
		secrets string
		// messages are the messages of the problems by path, the reference error is "ref".
		want map[string]string
	}{
		{
			name:    "problem of the source and a wrong reference",
			secrets: "          a: 'env:'\n          b: 'env:'\n",
			want:    map[string]string{prefix + "a": secretPathMessage, prefix + "b": "ref"},
		},
		{
			name:    "wrong reference alone",
			secrets: "          b: 'env:'\n",
			want:    map[string]string{prefix + "b": "ref"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text := "---\nstorage:\n  url: /srv/storage\n  snapshot_id: main\n" +
				"  password: env:PASSWORD\ntargets:\n  - name: db\n    transport: local\n" +
				"    sources:\n      - type: " + secretPathType + "\n        id: one\n" +
				"        secrets:\n" + tt.secrets
			path := filepath.Join(t.TempDir(), "main.yaml")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			loaded, err := config.Load(path)
			if err != nil {
				t.Fatalf("config.Load() error = %v", err)
			}
			problems := config.Validate(loaded).Problems
			if len(problems) != len(tt.want) {
				t.Fatalf("config.Validate() problems = %v, want paths %v", problems,
					tt.want)
			}
			for _, p := range problems {
				msg, ok := tt.want[p.Path]
				if !ok || msg == "ref" && p.Message == secretPathMessage ||
					msg != "ref" && p.Message != msg {
					t.Errorf("problem %v, want %q at %s", p, msg, p.Path)
				}
			}
		})
	}
}
