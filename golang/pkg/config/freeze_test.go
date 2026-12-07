// cspell:ignore testfreezer

package config_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/internal/testfreezer"
	"github.com/megalomania428/mega-doub/pkg/config"
)

// effectiveProvider is the name of a freezer provider whose MarshalYAML prints a mode
// the configuration does not set.
const effectiveProvider = "effective"

// effectiveFreezer is the configuration of the provider effectiveProvider.
type effectiveFreezer struct {
	config.FreezerBase `yaml:",inline"`
	Mode               string `yaml:"mode,omitempty"`
}

// Validate has nothing to report.
func (effectiveFreezer) Validate() []config.Problem {
	return nil
}

// MarshalYAML prints the effective mode: full when the mode is not set.
func (c effectiveFreezer) MarshalYAML() (any, error) {
	if c.Mode == "" {
		c.Mode = "full"
	}
	return struct {
		Provider string `yaml:"provider"`
		Mode     string `yaml:"mode"`
	}{c.Provider, c.Mode}, nil
}

func init() {
	config.RegisterFreezer(effectiveProvider,
		func(node *yaml.Node, opts ...yaml.Option) (config.FreezerConfig, error) {
			var c effectiveFreezer
			err := node.Load(&c, opts...)
			return c, err
		})
}

// freezeProblem is an expected problem: its position, its path and a fragment of its
// message.
type freezeProblem struct {
	line, column int
	path, msg    string
}

// matches reports whether p is the expected problem.
func (w freezeProblem) matches(p config.Problem) bool {
	return p.Line == w.line && p.Column == w.column && p.Path == w.path &&
		strings.Contains(p.Message, w.msg)
}

// freezeConfig returns a configuration with a local target and a source of the type
// test whose hooks are the lines: the first line is line 14, column 11.
func freezeConfig(hooks ...string) string {
	text := "---\nstorage:\n  url: /srv/storage\n  snapshot_id: main\n" +
		"  password: env:PASSWORD\ntargets:\n  - name: db\n    transport: local\n" +
		"    sources:\n      - type: test\n        id: data\n        path: /srv/data\n" +
		"        hooks:\n"
	for _, line := range hooks {
		text += "          " + line + "\n"
	}
	return text
}

// writeFreeze writes the text to a temporary file and returns its path.
func writeFreeze(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "main.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoad_freeze(t *testing.T) {
	tests := []struct {
		name  string
		hooks []string
		// want is the configuration of the provider, nil for no freeze.
		want    config.FreezerConfig
		wantErr *freezeProblem
	}{
		{
			name: "decoded with the fields of the provider",
			hooks: []string{"freeze:", "  provider: test", "  file: result",
				"  pause_freeze: 1s", "  token: env:FREEZE_TOKEN"},
			want: testfreezer.Config{
				FreezerBase: config.FreezerBase{Provider: testfreezer.Provider},
				File:        "result", PauseFreeze: config.Duration(time.Second),
				Token: "env:FREEZE_TOKEN"},
		},
		{name: "null", hooks: []string{"freeze: null"}},
		{
			name:  "unknown key",
			hooks: []string{"freeze:", "  provider: test", "  bogus: 1"},
			wantErr: &freezeProblem{16, 13, "targets[0].sources[0].hooks.freeze.bogus",
				"field bogus not found"},
		},
		{
			name:  "unknown provider",
			hooks: []string{"freeze:", "  provider: nope"},
			wantErr: &freezeProblem{15, 23, "targets[0].sources[0].hooks.freeze.provider",
				"unknown freezer provider"},
		},
		{
			name:  "empty provider",
			hooks: []string{"freeze:", "  provider: ''"},
			wantErr: &freezeProblem{15, 23, "targets[0].sources[0].hooks.freeze.provider",
				"unknown freezer provider"},
		},
		{
			name:  "missing provider",
			hooks: []string{"freeze:", "  file: result"},
			wantErr: &freezeProblem{15, 13, "targets[0].sources[0].hooks.freeze",
				"freezer provider is required"},
		},
		{
			name:  "null provider",
			hooks: []string{"freeze:", "  provider: null", "  file: result"},
			wantErr: &freezeProblem{15, 13, "targets[0].sources[0].hooks.freeze",
				"freezer provider is required"},
		},
		{
			name:  "provider not a string",
			hooks: []string{"freeze:", "  provider: [test]"},
			wantErr: &freezeProblem{15, 23, "targets[0].sources[0].hooks.freeze.provider",
				"cannot construct !!seq into string"},
		},
		{
			name:  "not a mapping",
			hooks: []string{"freeze: test"},
			wantErr: &freezeProblem{14, 19, "targets[0].sources[0].hooks.freeze",
				"cannot construct !!str into config.freezeHead"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			loaded, err := config.Load(writeFreeze(t, freezeConfig(tt.hooks...)))
			if tt.wantErr != nil {
				var cfgErr *config.Error
				if !errors.As(err, &cfgErr) || len(cfgErr.Problems) != 1 ||
					!tt.wantErr.matches(cfgErr.Problems[0]) {
					t.Fatalf("config.Load() error = %v, want %+v", err, *tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("config.Load() error = %v", err)
			}
			h := loaded.Config.Targets[0].Sources[0].SourceHooks()
			if tt.want == nil {
				if h != nil && h.Freeze != nil {
					t.Errorf("config.Load() freeze = %+v, want none", h.Freeze)
				}
				return
			}
			if h == nil || h.Freeze == nil {
				t.Fatalf("config.Load() hooks = %+v, want a freeze", h)
			}
			if !reflect.DeepEqual(h.Freeze.Config, tt.want) {
				t.Errorf("config.Load() freeze = %+v, want %+v", h.Freeze.Config, tt.want)
			}
			if !h.Active() {
				t.Error("Hooks.Active() = false with a freeze only, want true")
			}
		})
	}
}

func TestLoad_freezeNode(t *testing.T) {
	loaded, err := config.Load(writeFreeze(t, freezeConfig("freeze:",
		"  provider: test", "  token: plain:fake-freeze-token")))
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	h := loaded.Config.Targets[0].Sources[0].SourceHooks()
	if h == nil || h.Freeze == nil {
		t.Fatalf("config.Load() hooks = %+v, want a freeze", h)
	}
	if h.Freeze.HasNode() {
		t.Error("config.Load() freeze holds the YAML node, want none after decoding")
	}
	if h.Freeze.Config == nil {
		t.Error("config.Load() freeze has no configuration of the provider")
	}
}

func TestValidate_freeze(t *testing.T) {
	target := "---\nstorage:\n  url: /srv/storage\n  snapshot_id: main\n" +
		"  password: env:PASSWORD\ntargets:\n  - name: db\n    transport: local\n" +
		"    hooks:\n      freeze: {provider: nope, bogus: 1}\n" +
		"    sources: [{type: test, id: data, path: /srv/data}]\n"
	tests := []struct {
		name         string
		text         string
		wantProblems []freezeProblem
		wantWarnings []freezeProblem
		// noWarnings are the paths that must have no warning.
		noWarnings []string
	}{
		{
			name: "freeze of a target",
			text: target,
			wantProblems: []freezeProblem{{10, 7, "targets[0].hooks.freeze",
				"freeze is only allowed in source hooks"}},
		},
		{
			name: "problems of the provider under the path of the freeze",
			text: freezeConfig("freeze:", "  provider: test", "  file: a/b",
				"  pause_thaw: -1s"),
			wantProblems: []freezeProblem{
				{16, 19, "targets[0].sources[0].hooks.freeze.file",
					"file must be a name in the directory of the result"},
				{17, 25, "targets[0].sources[0].hooks.freeze.pause_thaw",
					"pause_thaw must not be negative"},
			},
		},
		{
			name: "renew with a freeze and without pre",
			text: freezeConfig("freeze:", "  provider: test", "renew:",
				"  every: 2m", "  command: [true]"),
			wantProblems: []freezeProblem{{16, 11,
				"targets[0].sources[0].hooks.renew", "requires hooks.pre"}},
		},
		{
			name:       "max_freeze with a freeze and without pre",
			text:       freezeConfig("max_freeze: 1m", "freeze:", "  provider: test"),
			noWarnings: []string{"targets[0].sources[0].hooks.max_freeze"},
		},
		{
			name: "secret of the provider without a prefix",
			text: freezeConfig("freeze:", "  provider: test",
				"  token: fake-freeze-token"),
			wantWarnings: []freezeProblem{{16, 20,
				"targets[0].sources[0].hooks.freeze.token",
				"value without prefix is treated as plain"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			loaded, err := config.Load(writeFreeze(t, tt.text))
			if err != nil {
				t.Fatalf("config.Load() error = %v", err)
			}
			result := config.Validate(loaded)
			if len(result.Problems) != len(tt.wantProblems) {
				t.Fatalf("config.Validate() problems = %v, want %+v", result.Problems,
					tt.wantProblems)
			}
			for i, w := range tt.wantProblems {
				if !w.matches(result.Problems[i]) {
					t.Errorf("config.Validate() problem %d = %v, want %+v", i,
						result.Problems[i], w)
				}
			}
			for _, w := range tt.wantWarnings {
				if !slices.ContainsFunc(result.Warnings, w.matches) {
					t.Errorf("config.Validate() warnings = %v, want %+v",
						result.Warnings, w)
				}
			}
			for _, path := range tt.noWarnings {
				for _, p := range result.Warnings {
					if p.Path == path {
						t.Errorf("config.Validate() warning %v, want none at %s", p, path)
					}
				}
			}
		})
	}
}

func TestHooks_freeze(t *testing.T) {
	freeze := &config.Freeze{Config: testfreezer.Config{
		FreezerBase: config.FreezerBase{Provider: testfreezer.Provider}}}
	ssh := &config.TargetSettings{Name: "db", Transport: "ssh", Sudo: true}
	tests := []struct {
		name string
		h    *config.Hooks
		want *config.Hooks
	}{
		{
			name: "freeze only",
			h:    &config.Hooks{Freeze: freeze},
			want: &config.Hooks{Freeze: freeze},
		},
		{
			name: "freeze with max_freeze",
			h:    &config.Hooks{MaxFreeze: duration(time.Minute), Freeze: freeze},
			want: &config.Hooks{MaxFreeze: duration(time.Minute), Freeze: freeze},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !tt.h.Active() {
				t.Error("Hooks.Active() = false, want true")
			}
			got := tt.h.Effective(ssh)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Hooks.Effective() = %+v, want %+v", got, tt.want)
			}
			if got.Freeze != freeze {
				t.Errorf("Hooks.Effective() freeze = %p, want the same %p",
					got.Freeze, freeze)
			}
		})
	}
}

func TestShow_freeze(t *testing.T) {
	text := freezeConfig("freeze:", "  provider: test", "  file: result",
		"  token: plain:fake-freeze-token")
	_, want := show(t, writeFreeze(t, text))
	if bytes.Contains(want, []byte("fake-freeze-token")) {
		t.Errorf("Show() = %s, want the token masked", want)
	}
	if !bytes.Contains(want, []byte("token: plain:***")) {
		t.Errorf("Show() = %s, want token: plain:***", want)
	}
	loaded, got := show(t, writeFreeze(t, string(want)))
	if !bytes.Equal(got, want) {
		t.Errorf("Show() of the output = %s, want %s", got, want)
	}
	h := loaded.Config.Targets[0].Sources[0].SourceHooks()
	if h == nil || h.Freeze == nil {
		t.Fatalf("Show() output hooks = %+v, want a freeze", h)
	}
	wantConfig := testfreezer.Config{
		FreezerBase: config.FreezerBase{Provider: testfreezer.Provider},
		File:        "result", Token: "plain:***"}
	if !reflect.DeepEqual(h.Freeze.Config, wantConfig) {
		t.Errorf("Show() output freeze = %+v, want %+v", h.Freeze.Config, wantConfig)
	}
}

func TestShow_freezeMarshal(t *testing.T) {
	text := freezeConfig("freeze:", "  provider: "+effectiveProvider)
	loaded, got := show(t, writeFreeze(t, text))
	if !bytes.Contains(got, []byte("mode: full")) {
		t.Errorf("Show() = %s, want the mode of MarshalYAML of the provider", got)
	}
	h := loaded.Config.Targets[0].Sources[0].SourceHooks()
	if h == nil || h.Freeze == nil {
		t.Fatalf("config.Load() hooks = %+v, want a freeze", h)
	}
	want := effectiveFreezer{FreezerBase: config.FreezerBase{Provider: effectiveProvider}}
	if !reflect.DeepEqual(h.Freeze.Config, want) {
		t.Errorf("config.Load() freeze = %+v, want %+v", h.Freeze.Config, want)
	}
}
