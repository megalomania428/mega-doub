// Package guards connects the hooks of the configuration to the runner: Wrapper runs
// the scopes of the targets and the sources between their hooks with the guards of
// package hook, RecoveryFactory gives hook.Recover the transports of the targets.
package guards

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/run"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// ErrNotRecovered fails a target with a marker that the recovery has left.
var ErrNotRecovered = errors.New("post of a previous run is not recovered")

// ErrUnknownTarget is the error of RecoveryFactory for a target that the configuration
// does not have.
var ErrUnknownTarget = errors.New("unknown target")

// MarkerDir returns the directory of the markers of the hooks: hooks in
// global.state_dir.
func MarkerDir(c *config.Config) string {
	return filepath.Join(c.Global.StateDir, "hooks")
}

// Option sets one parameter of Wrapper.
type Option func(*options)

// options holds the parameters of Wrapper.
type options struct {
	guard   []hook.Option
	blocked []string
}

// WithOptions adds the options of the guards, which Wrapper passes to every guard before
// its own: the logger of the command without the fields target and source, the schedule
// of the pauses between the attempts of a hook.
func WithOptions(opts ...hook.Option) Option {
	return func(o *options) {
		o.guard = append(o.guard, opts...)
	}
}

// WithBlocked adds the targets whose markers the recovery has left: Wrapper fails them
// with ErrNotRecovered before their hooks and sources.
func WithBlocked(targets ...string) Option {
	return func(o *options) {
		o.blocked = append(o.blocked, targets...)
	}
}

// targetKey is the key of the context value with the guard of the target scope, which
// the guards of its sources take the variables and the masks of.
type targetKey struct{}

// wrapper builds the guards of the scopes of the configuration cfg.
type wrapper struct {
	cfg     *config.Config
	opts    options
	blocked map[string]bool
}

// Wrapper returns the wrapper of the runner for the configuration c. A blocked target
// fails with ErrNotRecovered. A scope with hooks runs its work inside a guard with the
// markers in MarkerDir; the guard of a source starts with the variables and the masks
// that the hooks of its target have set by then. A scope without pre, renew and post
// runs its work directly, without a release function.
func Wrapper(c *config.Config, opts ...Option) run.Wrapper {
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	w := &wrapper{cfg: c, opts: o, blocked: map[string]bool{}}
	for _, name := range o.blocked {
		w.blocked[name] = true
	}
	return w.wrap
}

// wrap runs the work of the scope of a target or of a source.
func (w *wrapper) wrap(ctx context.Context, scope run.Scope, work run.Work) error {
	if scope.Source == "" {
		return w.target(ctx, scope, work)
	}
	return w.source(ctx, scope, work)
}

// target runs the work of the target of scope inside its guard, which the context of
// the work carries to the guards of the sources.
func (w *wrapper) target(ctx context.Context, scope run.Scope, work run.Work) error {
	if w.blocked[scope.Target] {
		return ErrNotRecovered
	}
	t := w.find(scope.Target)
	if t == nil || !t.Hooks.Active() {
		return work(ctx, nil)
	}
	g, err := hook.NewGuard(w.guardOptions(scope, t, t.Hooks)...)
	if err != nil {
		return err
	}
	return g.Do(ctx, func(ctx context.Context, release func(context.Context) error) error {
		return work(context.WithValue(ctx, targetKey{}, g), release)
	})
}

// source runs the work of the source of scope inside its guard.
func (w *wrapper) source(ctx context.Context, scope run.Scope, work run.Work) error {
	t := w.find(scope.Target)
	var hooks *config.Hooks
	if t != nil {
		for _, s := range t.Sources {
			if s.SourceID() == scope.Source {
				hooks = s.SourceHooks()
				break
			}
		}
	}
	if !hooks.Active() {
		return work(ctx, nil)
	}
	opts := w.guardOptions(scope, t, hooks)
	if tg, ok := ctx.Value(targetKey{}).(*hook.Guard); ok {
		opts = append(opts, hook.WithTargetVars(tg.Vars()),
			hook.WithTargetMasks(tg.Masks()...))
	}
	g, err := hook.NewGuard(opts...)
	if err != nil {
		return err
	}
	return g.Do(ctx, hook.Work(work))
}

// find returns the target named name, nil when the configuration does not have it.
func (w *wrapper) find(name string) *config.Target {
	for i := range w.cfg.Targets {
		if w.cfg.Targets[i].Name == name {
			return &w.cfg.Targets[i]
		}
	}
	return nil
}

// guardOptions returns the options of the guard of scope with the hooks h of a scope
// of the target t.
func (w *wrapper) guardOptions(scope run.Scope, t *config.Target,
	h *config.Hooks) []hook.Option {
	h = h.Effective(&t.TargetSettings)
	opts := append([]hook.Option(nil), w.opts.guard...)
	opts = append(opts,
		hook.WithScope(hook.Scope{Instance: w.cfg.Global.Instance, RunID: scope.RunID,
			Target: scope.Target, Source: scope.Source}),
		hook.WithTargetTransport(scope.Transport),
		hook.WithMarkerDir(MarkerDir(w.cfg)))
	if h.MaxFreeze != nil {
		opts = append(opts, hook.WithMaxFreeze(time.Duration(*h.MaxFreeze)))
	}
	if h.Pre != nil {
		opts = append(opts, hook.WithPre(runtimeHook(h.Pre, nil)))
	}
	if h.Renew != nil {
		opts = append(opts, hook.WithRenew(runtimeHook(&h.Renew.Hook, h.Renew.Every)))
	}
	if h.Post != nil {
		opts = append(opts, hook.WithPost(runtimeHook(h.Post, nil)))
	}
	return opts
}

// runtimeHook returns the hook of package hook for the hook h with its defaults filled
// in by config.Hooks.Effective and the interval every, nil for none.
func runtimeHook(h *config.Hook, every *config.Duration) hook.Hook {
	out := hook.Hook{Command: h.Command, Timeout: time.Duration(*h.Timeout),
		Retries: *h.Retries, RunOn: *h.RunOn, Sudo: *h.Sudo, Env: h.Env}
	if every != nil {
		out.Every = time.Duration(*every)
	}
	return out
}

// RecoveryFactory returns the transport factory of hook.Recover: the target of a marker
// is looked up by its name in the configuration c and gets its transport from build, a
// target that c does not have gets ErrUnknownTarget.
func RecoveryFactory(c *config.Config, build run.TransportFactory) hook.TransportFactory {
	return func(ctx context.Context, target string) (transport.Transport, error) {
		for i := range c.Targets {
			if c.Targets[i].Name == target {
				return build(ctx, c.Targets[i].TargetSettings)
			}
		}
		return nil, ErrUnknownTarget
	}
}
