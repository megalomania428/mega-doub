package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
)

const (
	// targetWarnerType is the source type and the freezer provider with the warnings
	// of the target only.
	targetWarnerType = "target-warner-test"
	// bothWarnerType is the source type and the freezer provider with the warnings of
	// Warner and of TargetWarner.
	bothWarnerType = "both-warner-test"
)

var (
	_ config.TargetWarner = targetWarnerSource{}
	_ config.TargetWarner = targetWarnerFreezer{}
	_ config.Warner       = bothWarnerSource{}
	_ config.TargetWarner = bothWarnerSource{}
	_ config.Warner       = bothWarnerFreezer{}
	_ config.TargetWarner = bothWarnerFreezer{}
)

// targetWarnerSource is a source type with the warning of its field warn and of the
// settings of the target.
type targetWarnerSource struct {
	config.SourceBase `yaml:",inline"`

	Warn string `yaml:"warn,omitempty"`
}

func (s targetWarnerSource) Validate() []config.Problem {
	return nil
}

func (s targetWarnerSource) TargetWarnings(
	target *config.TargetSettings,
) []config.Problem {
	return targetWarnings(s.Warn, target)
}

// targetWarnerFreezer is a freezer provider with the warning of its field warn and of
// the settings of the target.
type targetWarnerFreezer struct {
	config.FreezerBase `yaml:",inline"`

	Warn string `yaml:"warn,omitempty"`
}

func (f targetWarnerFreezer) Validate() []config.Problem {
	return nil
}

func (f targetWarnerFreezer) TargetWarnings(
	target *config.TargetSettings,
) []config.Problem {
	return targetWarnings(f.Warn, target)
}

// bothWarnerSource is a source type with a warning of Warner and a warning of
// TargetWarner on its field warn.
type bothWarnerSource struct {
	config.SourceBase `yaml:",inline"`

	Warn string `yaml:"warn,omitempty"`
}

func (s bothWarnerSource) Validate() []config.Problem {
	return nil
}

func (s bothWarnerSource) Warnings() []config.Problem {
	return warnings("warner " + s.Warn)
}

func (s bothWarnerSource) TargetWarnings(
	target *config.TargetSettings,
) []config.Problem {
	return targetWarnings("target "+s.Warn, target)
}

// bothWarnerFreezer is a freezer provider with a warning of Warner and a warning of
// TargetWarner on its field warn.
type bothWarnerFreezer struct {
	config.FreezerBase `yaml:",inline"`

	Warn string `yaml:"warn,omitempty"`
}

func (f bothWarnerFreezer) Validate() []config.Problem {
	return nil
}

func (f bothWarnerFreezer) Warnings() []config.Problem {
	return warnings("warner " + f.Warn)
}

func (f bothWarnerFreezer) TargetWarnings(
	target *config.TargetSettings,
) []config.Problem {
	return targetWarnings("target "+f.Warn, target)
}

// targetWarnings returns the warning msg with the transport and the sudo of the target
// on the path warn, or none for an empty msg.
func targetWarnings(msg string, target *config.TargetSettings) []config.Problem {
	if msg == "" {
		return nil
	}
	return warnings(msg + " " + target.Transport + " sudo " +
		strconv.FormatBool(target.Sudo))
}

func init() {
	config.Register(targetWarnerType, func(node *yaml.Node,
		opts ...yaml.Option) (config.SourceConfig, error) {
		var s targetWarnerSource
		err := node.Load(&s, opts...)
		return s, err
	})
	config.RegisterFreezer(targetWarnerType, func(node *yaml.Node,
		opts ...yaml.Option) (config.FreezerConfig, error) {
		var f targetWarnerFreezer
		err := node.Load(&f, opts...)
		return f, err
	})
	config.Register(bothWarnerType, func(node *yaml.Node,
		opts ...yaml.Option) (config.SourceConfig, error) {
		var s bothWarnerSource
		err := node.Load(&s, opts...)
		return s, err
	})
	config.RegisterFreezer(bothWarnerType, func(node *yaml.Node,
		opts ...yaml.Option) (config.FreezerConfig, error) {
		var f bothWarnerFreezer
		err := node.Load(&f, opts...)
		return f, err
	})
}

// targetWarnerConfig returns the configuration with one target of transport and sudo,
// a source and a freezer provider of the type kind. Their warn fields are on lines 13
// and 17 of a local target, on 17 and 21 of an ssh one.
func targetWarnerConfig(kind, transport string, sudo bool) string {
	return targetWarnerHead + targetWarnerTarget("db", kind, transport, sudo)
}

// targetWarnerHead is the configuration up to the first target.
const targetWarnerHead = "---\nstorage:\n  url: /srv/storage\n  snapshot_id: main\n" +
	"  password: env:PASSWORD\ntargets:\n"

// targetWarnerTarget returns the YAML of a targets list item named name with transport
// and sudo, a source and a freezer provider of the type kind.
func targetWarnerTarget(name, kind, transport string, sudo bool) string {
	return targetWarnerNoHooks(name, kind, transport, sudo) +
		"        hooks:\n          freeze:\n            provider: " + kind +
		"\n            warn: freezer\n"
}

// targetWarnerNoHooks returns the YAML of a targets list item like targetWarnerTarget,
// but its source of the type kind has no hooks.
func targetWarnerNoHooks(name, kind, transport string, sudo bool) string {
	ssh := ""
	if transport == "ssh" {
		ssh = "    host: db.example.invalid\n    user: backup\n" +
			"    known_hosts: /etc/mega-doub/known_hosts\n    auth: [agent]\n"
	}
	return "  - name: " + name + "\n    transport: " + transport + "\n    sudo: " +
		strconv.FormatBool(sudo) + "\n" + ssh + "    sources:\n      - type: " + kind +
		"\n        id: data\n        warn: source\n"
}

// writeConfig writes text to a configuration file in a temporary directory and loads
// it. Only the variables of global.retry affect the loading, they are set empty.
func writeConfig(t *testing.T, text string) *config.Loaded {
	t.Helper()
	setRetryEnv(t, nil)
	path := filepath.Join(t.TempDir(), "main.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	return loaded
}

func TestValidate_targetWarner(t *testing.T) {
	const (
		source = "targets[0].sources[0].warn"
		freeze = "targets[0].sources[0].hooks.freeze.warn"
	)
	tests := []struct {
		name string
		text string
		want []config.Problem
	}{
		{
			name: "local target without sudo",
			text: targetWarnerConfig(targetWarnerType, "local", false),
			want: []config.Problem{
				{Line: 13, Column: 15, Path: source, Message: "source local sudo false"},
				{Line: 17, Column: 19, Path: freeze, Message: "freezer local sudo false"},
			},
		},
		{
			name: "local target with sudo",
			text: targetWarnerConfig(targetWarnerType, "local", true),
			want: []config.Problem{
				{Line: 13, Column: 15, Path: source, Message: "source local sudo true"},
				{Line: 17, Column: 19, Path: freeze, Message: "freezer local sudo true"},
			},
		},
		{
			name: "ssh target without sudo",
			text: targetWarnerConfig(targetWarnerType, "ssh", false),
			want: []config.Problem{
				{Line: 17, Column: 15, Path: source, Message: "source ssh sudo false"},
				{Line: 21, Column: 19, Path: freeze, Message: "freezer ssh sudo false"},
			},
		},
		{
			name: "ssh target with sudo",
			text: targetWarnerConfig(targetWarnerType, "ssh", true),
			want: []config.Problem{
				{Line: 17, Column: 15, Path: source, Message: "source ssh sudo true"},
				{Line: 21, Column: 19, Path: freeze, Message: "freezer ssh sudo true"},
			},
		},
		{
			name: "warnings of Warner, then of TargetWarner",
			text: targetWarnerConfig(bothWarnerType, "local", false),
			want: []config.Problem{
				{Line: 13, Column: 15, Path: source, Message: "warner source"},
				{Line: 13, Column: 15, Path: source,
					Message: "target source local sudo false"},
				{Line: 17, Column: 19, Path: freeze, Message: "warner freezer"},
				{Line: 17, Column: 19, Path: freeze,
					Message: "target freezer local sudo false"},
			},
		},
		{
			name: "warnings of Warner, then of TargetWarner over ssh with sudo",
			text: targetWarnerConfig(bothWarnerType, "ssh", true),
			want: []config.Problem{
				{Line: 17, Column: 15, Path: source, Message: "warner source"},
				{Line: 17, Column: 15, Path: source,
					Message: "target source ssh sudo true"},
				{Line: 21, Column: 19, Path: freeze, Message: "warner freezer"},
				{Line: 21, Column: 19, Path: freeze,
					Message: "target freezer ssh sudo true"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			loaded := writeConfig(t, tt.text)
			result := config.Validate(loaded)
			if len(result.Problems) != 0 {
				t.Errorf("config.Validate() problems = %v, want none", result.Problems)
			}
			for i := range tt.want {
				tt.want[i].File = loaded.Path
			}
			if !reflect.DeepEqual(result.Warnings, tt.want) {
				t.Errorf("config.Validate() warnings = %v, want %v", result.Warnings,
					tt.want)
			}
		})
	}
}

func TestValidate_targetWarnerNoHooks(t *testing.T) {
	const source = "targets[0].sources[0].warn"
	tests := []struct {
		name string
		text string
		want []config.Problem
	}{
		{
			name: "local target",
			text: targetWarnerHead + targetWarnerNoHooks("db", targetWarnerType, "local",
				false),
			want: []config.Problem{
				{Line: 13, Column: 15, Path: source, Message: "source local sudo false"},
			},
		},
		{
			name: "ssh target with sudo",
			text: targetWarnerHead + targetWarnerNoHooks("db", targetWarnerType, "ssh",
				true),
			want: []config.Problem{
				{Line: 17, Column: 15, Path: source, Message: "source ssh sudo true"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			loaded := writeConfig(t, tt.text)
			result := config.Validate(loaded)
			if len(result.Problems) != 0 {
				t.Errorf("config.Validate() problems = %v, want none", result.Problems)
			}
			for i := range tt.want {
				tt.want[i].File = loaded.Path
			}
			if !reflect.DeepEqual(result.Warnings, tt.want) {
				t.Errorf("config.Validate() warnings = %v, want %v", result.Warnings,
					tt.want)
			}
		})
	}
}

func TestValidate_targetWarnerTargets(t *testing.T) {
	const (
		first  = "targets[0].sources[0]"
		second = "targets[1].sources[0]"
	)
	text := targetWarnerHead +
		targetWarnerTarget("db", targetWarnerType, "local", false) +
		targetWarnerTarget("web", targetWarnerType, "ssh", true)
	loaded := writeConfig(t, text)
	result := config.Validate(loaded)
	if len(result.Problems) != 0 {
		t.Errorf("config.Validate() problems = %v, want none", result.Problems)
	}
	want := []config.Problem{
		{Line: 13, Column: 15, Path: first + ".warn", Message: "source local sudo false"},
		{Line: 17, Column: 19, Path: first + ".hooks.freeze.warn",
			Message: "freezer local sudo false"},
		{Line: 28, Column: 15, Path: second + ".warn", Message: "source ssh sudo true"},
		{Line: 32, Column: 19, Path: second + ".hooks.freeze.warn",
			Message: "freezer ssh sudo true"},
	}
	for i := range want {
		want[i].File = loaded.Path
	}
	if !reflect.DeepEqual(result.Warnings, want) {
		t.Errorf("config.Validate() warnings = %v, want %v", result.Warnings, want)
	}
}

// withoutConfig returns the configuration with a target of transport with sudo and
// password authentication over ssh, a source of the type test with the freezer provider
// test and a source files.
func withoutConfig(transport string) string {
	ssh := ""
	if transport == "ssh" {
		ssh = "    host: web.example.invalid\n    user: backup\n" +
			"    known_hosts: /etc/mega-doub/known_hosts\n    auth: [password]\n"
	}
	return "---\nstorage:\n  url: /srv/storage\n  snapshot_id: main\n" +
		"  password: env:PASSWORD\ntargets:\n  - name: web\n    transport: " +
		transport + "\n    sudo: true\n" + ssh +
		"    sources:\n      - type: test\n        id: data\n        path: /srv/data\n" +
		"        hooks:\n          freeze:\n            provider: test\n" +
		"      - type: files\n        id: etc\n        paths: [/etc]\n"
}

func TestValidate_targetWarnerWithout(t *testing.T) {
	tests := []struct {
		name         string
		text         string
		wantProblems []config.Problem
	}{
		{
			name: "ssh target",
			text: withoutConfig("ssh"),
			wantProblems: []config.Problem{{Line: 21, Column: 9,
				Path:    "targets[0].sources[1]",
				Message: "files over ssh needs auth agent or key"}},
		},
		{name: "local target", text: withoutConfig("local")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			loaded := writeConfig(t, tt.text)
			result := config.Validate(loaded)
			for i := range tt.wantProblems {
				tt.wantProblems[i].File = loaded.Path
			}
			if got := sourceProblems(result.Problems); !reflect.DeepEqual(got,
				tt.wantProblems) {
				t.Errorf("source problems = %v, want %v", got, tt.wantProblems)
			}
			if got := sourceProblems(result.Warnings); got != nil {
				t.Errorf("source warnings = %v, want none", got)
			}
		})
	}
}

// sourceProblems returns the problems of the sources of the first target, or nil when
// there are none.
func sourceProblems(problems []config.Problem) []config.Problem {
	var got []config.Problem
	for _, p := range problems {
		if strings.HasPrefix(p.Path, "targets[0].sources[") {
			got = append(got, p)
		}
	}
	return got
}
