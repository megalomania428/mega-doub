// Package config is documented in config.go.
package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/internal/project"
)

// Places to run a hook, the values of run_on.
const (
	HookRunOnTarget = "target"
	HookRunOnLocal  = "local"
)

// defaultHookTimeout limits one attempt of a hook without timeout, as in package hook.
const defaultHookTimeout = 60 * time.Second

// hookEnvPrefix starts the names of the variables that mega-doub sets itself.
var hookEnvPrefix = project.EnvPrefix

// hookEnvName is the pattern of a name of env: package hook gives only such names to
// the environment wrapper of the transports.
var hookEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// hookPlaces are the values of run_on.
var hookPlaces = []string{HookRunOnTarget, HookRunOnLocal}

// Hooks are the hooks of a target or of a source. A missing key and an explicit null
// leave a field nil, Effective fills in the defaults.
type Hooks struct {
	// MaxFreeze limits the freeze window between the end of pre and the start of post:
	// a positive value is the limit, a negative one means none, zero means one hour with
	// renew and none without it.
	MaxFreeze *Duration  `yaml:"max_freeze,omitempty"`
	Pre       *Hook      `yaml:"pre,omitempty"`
	Renew     *RenewHook `yaml:"renew,omitempty"`
	Post      *Hook      `yaml:"post,omitempty"`
	Freeze    *Freeze    `yaml:"freeze,omitempty"`
}

// Hook is one program that runs around the collection of its target or source.
type Hook struct {
	// Command is the program and its arguments, run without a shell.
	Command HookStrings `yaml:"command"`
	Timeout *Duration   `yaml:"timeout,omitempty"`
	Retries *int        `yaml:"retries,omitempty"`
	RunOn   *string     `yaml:"run_on,omitempty"`
	Sudo    *bool       `yaml:"sudo,omitempty"`
	// Env names the variables of the environment of mega-doub that the hook gets.
	Env HookStrings `yaml:"env"`
}

// HookStrings is a list of strings of a hook, command or env. A null element is kept in
// its place as an empty string that Validate rejects with the path and the position of
// the element, while the decoder of a plain []string would drop it and shift the rest.
type HookStrings []string

// UnmarshalYAML accepts a list of strings only, an element null stays an empty string;
// a null list stays nil, so a command written as null is still required.
func (l *HookStrings) UnmarshalYAML(node *yaml.Node) error {
	var items []*string
	if err := node.Load(&items); err != nil {
		return err
	}
	if items == nil {
		*l = nil
		return nil
	}
	*l = make(HookStrings, len(items))
	for i, item := range items {
		if item != nil {
			(*l)[i] = *item
		}
	}
	return nil
}

// RenewHook is the renew hook, the only one with an interval.
type RenewHook struct {
	Hook  `yaml:",inline"`
	Every *Duration `yaml:"every,omitempty"`
}

// Active reports whether h has pre, renew, post or freeze: a scope without them runs
// without a guard and without a marker.
func (h *Hooks) Active() bool {
	return h != nil &&
		(h.Pre != nil || h.Renew != nil || h.Post != nil || h.Freeze != nil)
}

// Effective returns a copy of h with the defaults of its hooks filled in for a scope of
// the target t: timeout 60s, retries 0, run_on target, env [] and sudo of the target,
// but false for run_on local on a target that is not local, where the sudo of the target
// is a right on another host. max_freeze and every stay as written, freeze is the same
// value. A nil h gives nil.
func (h *Hooks) Effective(t *TargetSettings) *Hooks {
	if h == nil {
		return nil
	}
	out := &Hooks{MaxFreeze: cloneDuration(h.MaxFreeze), Freeze: h.Freeze}
	if h.Pre != nil {
		out.Pre = h.Pre.effective(t)
	}
	if h.Renew != nil {
		out.Renew = &RenewHook{Hook: *h.Renew.effective(t),
			Every: cloneDuration(h.Renew.Every)}
	}
	if h.Post != nil {
		out.Post = h.Post.effective(t)
	}
	return out
}

// effective returns a copy of h with the defaults of its fields filled in for a hook of
// a scope of the target t.
func (h *Hook) effective(t *TargetSettings) *Hook {
	timeout := Duration(defaultHookTimeout)
	if h.Timeout != nil {
		timeout = *h.Timeout
	}
	retries := 0
	if h.Retries != nil {
		retries = *h.Retries
	}
	runOn := HookRunOnTarget
	if h.RunOn != nil {
		runOn = *h.RunOn
	}
	sudo := t.Sudo && (runOn != HookRunOnLocal || t.Transport == "local")
	if h.Sudo != nil {
		sudo = *h.Sudo
	}
	env := slices.Clone(h.Env)
	if env == nil {
		env = HookStrings{}
	}
	return &Hook{Command: slices.Clone(h.Command), Timeout: &timeout, Retries: &retries,
		RunOn: &runOn, Sudo: &sudo, Env: env}
}

// showHooks fills in the defaults of the hooks of the target t and of its sources in
// place, for the output of Show.
func showHooks(t *Target) {
	t.Hooks = t.Hooks.Effective(&t.TargetSettings)
	for _, s := range t.Sources {
		if h := s.SourceHooks(); h != nil {
			*h = *h.Effective(&t.TargetSettings)
		}
	}
}

// cloneDuration returns a copy of the duration d, nil for nil.
func cloneDuration(d *Duration) *Duration {
	if d == nil {
		return nil
	}
	v := *d
	return &v
}

// hooks checks the hooks h at path, targets[i].hooks or targets[i].sources[j].hooks.
func (v *validator) hooks(path string, h *Hooks) {
	if h == nil {
		return
	}
	// A freezer opens the freeze window without pre too.
	if h.MaxFreeze != nil && h.Pre == nil && h.Freeze == nil {
		v.warning(path+".max_freeze", "max_freeze without hooks.pre")
	}
	if h.Pre != nil {
		v.hook(path+".pre", h.Pre)
	}
	if r := h.Renew; r != nil {
		if h.Pre == nil {
			v.keyProblem(path+".renew", "requires hooks.pre")
		}
		if h.Post == nil {
			v.warning(path+".renew", "renew without hooks.post")
		}
		v.hook(path+".renew", &r.Hook)
		v.every(path+".renew", r)
	}
	if h.Post != nil {
		v.hook(path+".post", h.Post)
	}
}

// hook checks the fields of the hook h at path. An env name may get two problems: a bad
// one and a repeated one.
func (v *validator) hook(path string, h *Hook) {
	switch {
	case h.Command == nil:
		v.problem(path+".command", "required")
	case len(h.Command) == 0:
		v.problem(path+".command", "must not be empty")
	case h.Command[0] == "":
		v.problem(path+".command[0]", "must not be empty")
	}
	if h.Timeout != nil && *h.Timeout <= 0 {
		v.problem(path+".timeout", "must be greater than zero")
	}
	if h.Retries != nil && *h.Retries < 0 {
		v.problem(path+".retries", "must not be negative")
	}
	if h.RunOn != nil && !slices.Contains(hookPlaces, *h.RunOn) {
		v.problem(path+".run_on",
			quoted(*h.RunOn)+"must be one of "+strings.Join(hookPlaces, ", "))
	}
	seen := map[string]bool{}
	for k, name := range h.Env {
		item := fmt.Sprintf("%s.env[%d]", path, k)
		switch {
		case !hookEnvName.MatchString(name):
			v.problem(item, quoted(name)+"must match "+hookEnvName.String())
		case strings.HasPrefix(name, hookEnvPrefix):
			v.problem(item, quoted(name)+"must not start with "+hookEnvPrefix)
		}
		if seen[name] {
			v.problem(item, quoted(name)+"is not unique")
		}
		seen[name] = true
	}
}

// every checks the interval of the renew hook r at path against its timeout, the default
// one without timeout; a timeout that is not above zero has its own problem.
func (v *validator) every(path string, r *RenewHook) {
	if r.Every == nil {
		return
	}
	every := time.Duration(*r.Every)
	timeout := defaultHookTimeout
	if r.Timeout != nil {
		timeout = time.Duration(*r.Timeout)
	}
	switch {
	case every <= 0:
		v.problem(path+".every", "must be greater than zero")
	case timeout > 0 && every <= timeout:
		v.problem(path+".every", fmt.Sprintf(
			"must be greater than the timeout of renew: %q <= %q", every.String(),
			timeout.String()))
	}
}
