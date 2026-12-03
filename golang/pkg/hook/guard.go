// Package hook is documented in hook.go.
package hook

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/retry"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Scope names the run and the target or the source that a guard serves.
type Scope struct {
	Instance string
	RunID    string
	Target   string
	// Source is the id of the source, empty for the scope of a target.
	Source string
}

// Option sets one parameter of NewGuard.
type Option func(*options)

// options holds the parameters of a guard.
type options struct {
	pre         *Hook
	post        *Hook
	maxFreeze   time.Duration
	target      transport.Transport
	local       transport.Transport
	logger      *slog.Logger
	retry       retry.Options
	scope       Scope
	targetVars  map[string]string
	targetMasks []string
}

// WithPre sets the pre hook.
func WithPre(h Hook) Option {
	return func(o *options) {
		o.pre = cloneHook(h)
	}
}

// WithPost sets the post hook.
func WithPost(h Hook) Option {
	return func(o *options) {
		o.post = cloneHook(h)
	}
}

// WithMaxFreeze sets max_freeze: a positive value limits the freeze window, a negative
// one means no limit, zero means the default, which is no limit without a renew hook.
func WithMaxFreeze(d time.Duration) Option {
	return func(o *options) {
		o.maxFreeze = d
	}
}

// WithTargetTransport sets the transport of the target, required by a hook that runs
// on the target.
func WithTargetTransport(tr transport.Transport) Option {
	return func(o *options) {
		o.target = tr
	}
}

// WithLocalTransport sets the transport of a hook that runs locally; the default is
// transport.NewLocal().
func WithLocalTransport(tr transport.Transport) Option {
	return func(o *options) {
		o.local = tr
	}
}

// WithLogger sets the logger. It must not hold the target and source fields: the guard
// adds them itself. A nil logger discards the records.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) {
		o.logger = l
	}
}

// WithRetry sets the schedule of the pauses between the attempts of a hook.
func WithRetry(r retry.Options) Option {
	return func(o *options) {
		o.retry = r
	}
}

// WithScope sets the scope; its Target and RunID are required.
func WithScope(s Scope) Option {
	return func(o *options) {
		o.scope = s
	}
}

// WithTargetVars sets the variables that the hooks of the target set, for the guard of
// one of its sources. The map is copied.
func WithTargetVars(vars map[string]string) Option {
	return func(o *options) {
		o.targetVars = maps.Clone(vars)
	}
}

// WithTargetMasks adds the masks of the target, for the guard of one of its sources.
func WithTargetMasks(masks ...string) Option {
	return func(o *options) {
		o.targetMasks = append(slices.Clone(o.targetMasks), masks...)
	}
}

// cloneHook returns a copy of h that shares no slice with it.
func cloneHook(h Hook) *Hook {
	h.Command = slices.Clone(h.Command)
	h.Env = slices.Clone(h.Env)
	return &h
}

// Guard runs the pre and post hooks of one scope around its work and limits the freeze
// window between them. A guard serves one call of Do; its getters are safe for
// concurrent use.
//
// Lines of stdout become hook output as they come. Lines of stderr wait for the end of
// the program, so a mask that stdout declares later still hides them.
//
// An attempt holds at most 1 MiB of stderr. Beyond it the oldest lines are written at
// once with the masks known at that moment, so they may show a value that a later mask
// would hide.
type Guard struct {
	opts   options
	logger *slog.Logger
	// holdLimit bounds the bytes of stderr lines that an attempt holds.
	holdLimit int

	mu         sync.Mutex
	used       bool
	vars       map[string]string
	masks      []string
	warnings   []string
	renewEvery time.Duration
	skipped    bool
	skipReason string
}

// NewGuard returns a guard with opts. A problem of a hook is an error.
func NewGuard(opts ...Option) (*Guard, error) {
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if o.scope.Target == "" {
		return nil, errors.New("target of the scope is required")
	}
	if o.scope.RunID == "" {
		return nil, errors.New("run id of the scope is required")
	}
	hooks := []call{{hook: o.pre, phase: PhasePre}, {hook: o.post, phase: PhasePost}}
	for _, c := range hooks {
		if c.hook == nil {
			continue
		}
		if err := c.hook.validate(); err != nil {
			return nil, fmt.Errorf("%s hook: %w", c.phase, err)
		}
		if c.hook.RunOn != RunOnLocal && o.target == nil {
			return nil, fmt.Errorf("%s hook: target transport is required", c.phase)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(o.targetVars)) {
		if err := checkName(name); err != nil {
			return nil, fmt.Errorf("target variable: %w", err)
		}
	}
	if o.local == nil {
		o.local = transport.NewLocal()
	}
	logger := o.logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	logger = logger.With(logging.KeyTarget, o.scope.Target)
	if o.scope.Source != "" {
		logger = logger.With(logging.KeySource, o.scope.Source)
	}
	masks := slices.DeleteFunc(slices.Clone(o.targetMasks), func(m string) bool {
		return m == ""
	})
	return &Guard{opts: o, logger: logger, holdLimit: defaultHoldLimit,
		vars: map[string]string{}, masks: masks}, nil
}

// Vars returns a copy of the variables that the hooks of the scope set.
func (g *Guard) Vars() map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.vars)
}

// Masks returns a copy of the masks in force: those of the target and those that the
// hooks of the scope added.
func (g *Guard) Masks() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.masks)
}

// Warnings returns a copy of the warnings of the hooks, masked when they came.
func (g *Guard) Warnings() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.warnings)
}

// RenewEvery returns the interval that pre gave by renew-every, zero for none.
func (g *Guard) RenewEvery() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.renewEvery
}

// Work is the job inside the guard. It gets the job context and release, which ends the
// freeze window at once: release runs post and returns its error, a repeated call
// returns the same. Without pre release does nothing.
//
// With pre, work may still run after post, when release is called or max_freeze is
// exceeded. Without pre post always runs after work.
type Work func(ctx context.Context, release func(context.Context) error) error

// Do runs pre, work and post. A failed pre or a skip from pre runs post and returns
// without work.
//
// Post runs once, under a context that is not canceled with ctx. Without pre there is
// no freeze window: post always runs after work, also after its error, panic or the
// cancellation of ctx.
//
// With pre, post runs at the first of three moments: work calls release; work ends,
// also by its error, panic or the cancellation of ctx; the window outlasts max_freeze.
//
// When the window outlasts max_freeze, work is canceled, post runs while work may still
// run and the result holds the overrun error.
//
// The errors of work and post are joined; when post fails or the window outlasts
// max_freeze, the result never matches *source.SkipError.
func (g *Guard) Do(ctx context.Context, work Work) error {
	if work == nil {
		return errors.New("work is required")
	}
	g.mu.Lock()
	used := g.used
	g.used = true
	g.mu.Unlock()
	if used {
		return errors.New("guard is already used")
	}
	if g.opts.pre != nil {
		if err := g.runHook(ctx, call{hook: g.opts.pre, phase: PhasePre}); err != nil {
			return g.result(err, g.post(ctx))
		}
		g.mu.Lock()
		skipped, reason := g.skipped, g.skipReason
		g.mu.Unlock()
		if skipped {
			return g.result(&source.SkipError{Reason: reason}, g.post(ctx))
		}
	}
	w := &window{guard: g, ctx: ctx, frozen: g.opts.pre != nil, start: time.Now()}
	return w.run(work)
}

// post runs the post hook, if there is one, under a context that ctx does not cancel.
func (g *Guard) post(ctx context.Context) error {
	if g.opts.post == nil {
		return nil
	}
	return g.runHook(context.WithoutCancel(ctx), call{hook: g.opts.post, phase: PhasePost,
		parent: ctx})
}

// result joins the error of the work and the error of post. A failed post hides a skip
// in err from errors.As, so the failure of post is not taken for a skip.
//
// An error of post that err already holds, as work returned the result of release, is
// not repeated.
func (g *Guard) result(err, postErr error) error {
	if postErr == nil {
		return err
	}
	err = hideSkip(err)
	if errors.Is(err, postErr) {
		return err
	}
	return errors.Join(err, postErr)
}

// hideSkip returns err so that errors.As does not find a *source.SkipError in it.
func hideSkip(err error) error {
	var skip *source.SkipError
	if errors.As(err, &skip) {
		return &skipHidden{err: err}
	}
	return err
}

// skipHidden is an error whose *source.SkipError errors.As does not find. The text and
// the other causes stay: errors.Is and errors.As of other targets see them.
type skipHidden struct {
	err error
}

// Error implements error.
func (e *skipHidden) Error() string {
	return e.err.Error()
}

// Is reports whether a cause matches target.
func (e *skipHidden) Is(target error) bool {
	return errors.Is(e.err, target)
}

// As finds a cause for target, except a skip.
func (e *skipHidden) As(target any) bool {
	if _, ok := target.(**source.SkipError); ok {
		return false
	}
	return errors.As(e.err, target)
}

// limit returns the limit of the freeze window, zero for none.
func (g *Guard) limit() time.Duration {
	return max(g.opts.maxFreeze, 0)
}

// hide returns s with the masks in force applied; cut tells that s lost its end at the
// read limit.
func (g *Guard) hide(s string, cut bool) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if cut {
		return maskEnd(s, g.masks)
	}
	return maskText(s, g.masks)
}

// addMask adds a value to hide.
func (g *Guard) addMask(value string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.masks = append(g.masks, value)
}

// warn keeps the masked warning text of a hook in phase and writes hook warning.
func (g *Guard) warn(phase, text string) {
	g.mu.Lock()
	text = maskText(text, g.masks)
	g.warnings = append(g.warnings, text)
	g.mu.Unlock()
	g.logger.Warn("hook warning", "phase", phase, "text", text)
}

// readLimit returns the number of bytes of a line kept for the masks and the cut: a
// value to hide must fit whole before the line is cut to lineLimit.
func (g *Guard) readLimit() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	longest := 0
	for _, m := range g.masks {
		longest = max(longest, len(m))
	}
	return lineLimit + longest
}

// window is the freeze window of one Do: from the end of pre to the start of post.
type window struct {
	guard  *Guard
	ctx    context.Context
	cancel context.CancelFunc
	frozen bool
	start  time.Time
	limit  time.Duration

	once      sync.Once
	exceeded  bool
	frozenFor time.Duration
	postErr   error

	workErr    error
	panicked   bool
	panicValue any
}

// run runs work in the window and closes the window. Without pre there is no window and
// no limit, and post runs after work.
func (w *window) run(work Work) error {
	ctx, cancel := context.WithCancel(w.ctx)
	defer cancel()
	w.cancel = cancel
	var timer *time.Timer
	if limit := w.guard.limit(); w.frozen && limit > 0 {
		w.limit = limit
		timer = time.AfterFunc(limit, func() {
			_ = w.close(true)
		})
	}
	w.call(ctx, work)
	if timer != nil {
		timer.Stop()
	}
	postErr := w.close(false)
	if w.panicked {
		panic(w.panicValue)
	}
	err := w.workErr
	if w.exceeded {
		// The overrun is not a skip, even when the work reports one after it.
		err = errors.Join(hideSkip(err), fmt.Errorf(
			"freeze window of %s exceeded max_freeze %s",
			w.frozenFor.Round(time.Millisecond), w.limit))
	}
	return w.guard.result(err, postErr)
}

// call runs work and keeps its error or its panic.
func (w *window) call(ctx context.Context, work Work) {
	defer func() {
		if r := recover(); r != nil {
			w.panicked, w.panicValue = true, r
		}
	}()
	w.workErr = work(ctx, w.release)
}

// release ends the window early; without pre it does nothing.
func (w *window) release(context.Context) error {
	if !w.frozen {
		return nil
	}
	return w.close(false)
}

// close runs post once and returns its error to every call. With exceeded it is the
// end of max_freeze: the context of the work is canceled before post, while the work
// may still run.
func (w *window) close(exceeded bool) error {
	w.once.Do(func() {
		if w.frozen {
			w.frozenFor = time.Since(w.start)
			// Work may end after the limit but before the timer gets here.
			exceeded = exceeded || w.limit > 0 && w.frozenFor >= w.limit
		}
		// A slow handler of the log must not delay the cancellation of the work.
		if exceeded {
			w.exceeded = true
			w.cancel()
		}
		if w.frozen {
			w.record(exceeded)
		}
		w.postErr = w.guard.post(w.ctx)
	})
	return w.postErr
}

// record writes the record of the end of the window.
func (w *window) record(exceeded bool) {
	ms := w.frozenFor.Milliseconds()
	if exceeded {
		w.guard.logger.Error("freeze window exceeded", "freeze_ms", ms,
			"max_freeze", w.limit.String())
		return
	}
	w.guard.logger.Info("freeze window", "freeze_ms", ms)
}
