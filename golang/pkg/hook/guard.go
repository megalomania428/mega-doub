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

// maxFreezeRenew is the limit of the freeze window for a zero max_freeze with a renew
// hook.
const maxFreezeRenew = time.Hour

// options holds the parameters of a guard.
type options struct {
	pre         *Hook
	renew       *Hook
	post        *Hook
	markerDir   string
	maxFreeze   time.Duration
	target      transport.Transport
	local       transport.Transport
	logger      *slog.Logger
	retry       retry.Options
	scope       Scope
	targetVars  map[string]string
	targetMasks []string
	freezer     Freezer
}

// WithPre sets the pre hook.
func WithPre(h Hook) Option {
	return func(o *options) {
		o.pre = cloneHook(h)
	}
}

// WithRenew sets the renew hook, which needs the pre hook. Its Every is the interval of
// renewal when pre gives no renew-every.
func WithRenew(h Hook) Option {
	return func(o *options) {
		o.renew = cloneHook(h)
	}
}

// WithPost sets the post hook.
func WithPost(h Hook) Option {
	return func(o *options) {
		o.post = cloneHook(h)
	}
}

// WithMarkerDir sets the directory of the markers. A guard with the pre and the post hook
// keeps the marker of its scope there from before pre until a successful post; without
// the option or one of the two hooks there is no such marker. A Recoverer freezer keeps
// its freeze marker there too. The directory must be on a file
// system with hard links: the first publication of a marker is os.Link, so without them
// every Do with a marker fails on the first write. A marker stores the set and mask
// values of the hooks as plain text in a file with the mode 0600, so the directory
// holds secrets.
func WithMarkerDir(dir string) Option {
	return func(o *options) {
		o.markerDir = dir
	}
}

// WithMaxFreeze sets max_freeze: a positive value limits the freeze window, a negative
// one means no limit, zero means the default: one hour with a renew hook, no limit
// without it.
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

// WithFreezer sets the freezer of the scope of a source: Freeze runs after pre and Thaw
// before post. A nil freezer means none; NewGuard fails a freezer in the scope of a
// target.
func WithFreezer(f Freezer) Option {
	return func(o *options) {
		o.freezer = f
	}
}

// cloneHook returns a copy of h that shares no slice with it.
func cloneHook(h Hook) *Hook {
	h.Command = slices.Clone(h.Command)
	h.Env = slices.Clone(h.Env)
	return &h
}

// Guard runs the pre and post hooks and the freezer of one scope around its work and
// limits the freeze window between them. A guard serves one call of Do; its getters are
// safe for concurrent use.
//
// The renew hook runs in the window on the grid of the interval from its start. With the
// directory of the markers the marker of the scope lets Recover run post after a kill.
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

	// marker is nil without a marker.
	marker *marker

	// freezeMarker is the path of the freeze marker, empty without it.
	freezeMarker string
	// freezeWritten is when Do wrote the freeze marker.
	freezeWritten time.Time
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
	if o.renew != nil && o.pre == nil {
		return nil, errors.New("renew hook: pre hook is required")
	}
	if o.renew != nil && o.renew.Every < 0 {
		return nil, fmt.Errorf("renew hook: every %s is negative", o.renew.Every)
	}
	if o.freezer != nil && o.scope.Source == "" {
		return nil, errors.New("freezer: source of the scope is required")
	}
	hooks := []call{{hook: o.pre, phase: PhasePre}, {hook: o.renew, phase: PhaseRenew},
		{hook: o.post, phase: PhasePost}}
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
	var mark *marker
	if o.markerDir != "" && o.pre != nil && o.post != nil {
		if err := checkMarkerName("target", o.scope.Target); err != nil {
			return nil, err
		}
		if o.scope.Source != "" {
			if err := checkMarkerName("source", o.scope.Source); err != nil {
				return nil, err
			}
		}
		mark = &marker{path: markerPath(o.markerDir, o.scope.Target, o.scope.Source)}
	}
	freezeMark, err := freezeMarkerOf(o)
	if err != nil {
		return nil, err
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
		vars: map[string]string{}, masks: masks, marker: mark,
		freezeMarker: freezeMark}, nil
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
// freeze window at once: release runs Thaw and post and returns their joined errors.
//
// A repeated call of release returns the same. Without a window release does nothing.
//
// With a window work may still run after post, when release is called or max_freeze is
// exceeded. Without a window post always runs after work.
type Work func(ctx context.Context, release func(context.Context) error) error

// Do runs pre, Freeze, work, Thaw and post. A failed pre, a skip from pre or a failed
// Freeze runs post and returns without work; Thaw follows only a successful Freeze.
//
// With a marker Do first writes it; an existing marker or a failed write ends Do without
// pre and post. A successful post removes the marker, a failed one leaves it.
//
// With the directory of the markers and a freezer that is a Recoverer, Do starts with
// Recover for a freeze marker that an earlier run left: a success removes the marker and
// writes freezer recovered, a failure writes freezer recovery failed, keeps the marker
// and ends Do before the marker of the hooks, pre and post. Right before Freeze Do
// writes the freeze marker, and a failed write fails as Freeze does. A successful Thaw
// removes the freeze marker, a failed Thaw leaves it, and a failed Freeze runs Recover
// at once: a success removes the marker, a failure leaves it.
//
// After pre the interval of renew is renew-every of pre, otherwise Every of the renew
// hook. Freeze runs after the update of the marker and the checks of pre.
//
// A skip from pre comes first; otherwise pre fails on a renew hook without an interval,
// on renew-every without a renew hook and on a timeout of renew not less than the
// interval.
//
// Post runs once, under a context that is not canceled with ctx; Freeze and Thaw run
// under ctx. Without pre and a freezer there is no freeze window: post runs after work,
// whatever ends it.
//
// With a window Thaw and post run at the first of four moments: work calls release; work
// ends, also by its error, panic or the cancellation of ctx; the window outlasts
// max_freeze; renewal fails.
//
// A renew call that runs then is canceled, and Thaw waits for its end.
//
// The window opens at the end of pre or, with a freezer, of Freeze. Its length and the
// max_freeze overrun are set after a renew call ends, before the freeze window record;
// freeze_ms of freezer thawed runs to Thaw.
//
// Without a freezer the update of the marker after pre is not limited, and when it ends
// after max_freeze, work does not run.
//
// When the window outlasts max_freeze or renewal fails, work is canceled, Thaw and post
// run while work may still run and the result holds the overrun or the renewal error.
//
// The errors of work, renewal, Thaw and post are joined. When Thaw fails, when post
// fails, when the window outlasts max_freeze or when renewal fails, the result never
// matches *source.SkipError.
//
// An error of the freezer is masked and reads "freezer <name> <phase>: <cause>". It
// writes freezer failed, unless ctx is canceled and the error is context.Canceled: the
// caller reports the interruption.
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
	// A freeze that an earlier run left goes before the marker and pre of this one.
	if err := g.recoverLeftFreeze(ctx); err != nil {
		return err
	}
	if err := g.publishMarker(); err != nil {
		return err
	}
	var every time.Duration
	start := time.Now()
	if g.opts.pre != nil {
		if err := g.runHook(ctx, call{hook: g.opts.pre, phase: PhasePre}); err != nil {
			return g.result(err, g.post(ctx))
		}
		// The window, its limit and the renewal count from the end of pre, not from the
		// end of the slower update of the marker.
		start = time.Now()
		if err := g.updateMarker(); err != nil {
			return g.result(err, g.post(ctx))
		}
		g.mu.Lock()
		skipped, reason := g.skipped, g.skipReason
		g.mu.Unlock()
		if skipped {
			return g.result(&source.SkipError{Reason: reason}, g.post(ctx))
		}
		var err error
		if every, err = g.interval(); err != nil {
			return g.result(err, g.post(ctx))
		}
	}
	if f := g.opts.freezer; f != nil {
		if err := g.writeFreezeMarker(); err != nil {
			return g.result(g.freezerFailed(ctx, freezePhase, err), g.post(ctx))
		}
		if err := f.Freeze(ctx); err != nil {
			err = g.freezerFailed(ctx, freezePhase, err)
			// A failed Freeze may leave a freeze that outlives its connection.
			if g.freezeMarker != "" {
				err = errors.Join(err, g.recoverFailedFreeze(ctx))
			}
			return g.result(err, g.post(ctx))
		}
		// The window opens at the end of Freeze, before its record.
		start = time.Now()
		g.logger.Info("freezer frozen", "provider", f.Name())
	}
	w := &window{guard: g, ctx: ctx, frozen: g.opts.pre != nil || g.opts.freezer != nil,
		start: start, every: every}
	return w.run(work)
}

// interval returns the interval of renewal after pre, zero without a renew hook.
func (g *Guard) interval() (time.Duration, error) {
	every := g.RenewEvery()
	renew := g.opts.renew
	if renew == nil {
		if every > 0 {
			return 0, fmt.Errorf("pre hook: renew-every %s without a renew hook", every)
		}
		return 0, nil
	}
	if every == 0 {
		every = renew.Every
	}
	if every == 0 {
		return 0, errors.New("pre hook: renew hook without an interval")
	}
	if timeout := renew.timeout(); timeout >= every {
		return 0, fmt.Errorf("pre hook: renew timeout %s is not less than the interval %s",
			timeout, every)
	}
	return every, nil
}

// post runs the post hook, if there is one, under a context that ctx does not cancel.
// Before post it rewrites the marker with the variables and the masks known by then,
// after a successful post it removes the marker.
func (g *Guard) post(ctx context.Context) error {
	if g.opts.post == nil {
		return nil
	}
	// A failed or canceled pre or renew call may leave a mask or a variable that the
	// marker misses; recovery repeats post with the marker.
	markErr := g.updateMarker()
	err := g.runHook(context.WithoutCancel(ctx), call{hook: g.opts.post, phase: PhasePost,
		parent: ctx})
	if err != nil {
		if markErr != nil {
			return errors.Join(err, markErr)
		}
		return err
	}
	return g.removeMarker()
}

// Phases of the freezer in its records and errors.
const (
	freezePhase = "freeze"
	thawPhase   = "thaw"
)

// thaw runs Thaw of the freezer, if there is one, under ctx and writes its record; the
// window opened at start. A successful Thaw removes the freeze marker.
func (g *Guard) thaw(ctx context.Context, start time.Time) error {
	f := g.opts.freezer
	if f == nil {
		return nil
	}
	frozenFor := time.Since(start)
	if err := f.Thaw(ctx); err != nil {
		return g.freezerFailed(ctx, thawPhase, err)
	}
	g.logger.Info("freezer thawed", "provider", f.Name(), "freeze_ms",
		frozenFor.Milliseconds())
	return g.removeFreezeMarker()
}

// freezerFailed returns the error of the freezer in phase with the masks in force
// applied and writes freezer failed for it. The cancellation of ctx that ended the call
// writes no record, as the caller reports the interruption.
func (g *Guard) freezerFailed(ctx context.Context, phase string, err error) error {
	masked := maskError(err, g.Masks())
	name := g.opts.freezer.Name()
	if ctx.Err() == nil || !errors.Is(err, context.Canceled) {
		g.logger.Error("freezer failed", "provider", name, "phase", phase, "error",
			masked.Error())
	}
	return &freezerError{name: name, phase: phase, err: masked}
}

// freezerError is the failure of the freezer; its text and its cause carry the masks.
type freezerError struct {
	name  string
	phase string
	err   error
}

// Error implements error.
func (e *freezerError) Error() string {
	return "freezer " + e.name + " " + e.phase + ": " + e.err.Error()
}

// Unwrap returns the masked cause.
func (e *freezerError) Unwrap() error {
	return e.err
}

// result joins the error of the work and closeErr, the error of Thaw and post. A failed
// Thaw or post hides a skip in err from errors.As, so the failure is not taken for a
// skip.
//
// Without err the result is closeErr itself, the value that release returned. A closeErr
// that err already holds, as work returned the result of release, is not repeated.
func (g *Guard) result(err, closeErr error) error {
	if closeErr == nil {
		return err
	}
	if err == nil {
		return closeErr
	}
	err = hideSkip(err)
	if errors.Is(err, closeErr) {
		return err
	}
	return errors.Join(err, closeErr)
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
	if g.opts.maxFreeze == 0 && g.opts.renew != nil {
		return maxFreezeRenew
	}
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

// window is the freeze window of one Do: from the end of pre or, with a freezer, of
// Freeze to the start of Thaw or post.
type window struct {
	guard  *Guard
	ctx    context.Context
	cancel context.CancelFunc
	frozen bool
	start  time.Time
	limit  time.Duration
	// every is the interval of renewal, zero without it.
	every time.Duration

	// mu guards postBegun, which tells that the close of the window took its decision
	// and begins post, and exceeded, which expire or that decision sets once.
	mu        sync.Mutex
	postBegun bool
	exceeded  bool

	once      sync.Once
	frozenFor time.Duration
	closeErr  error

	// renewStop cancels the renewal and renewDone closes after its end; renewErr is its
	// failure, set before renewDone closes.
	renewStop context.CancelFunc
	renewDone chan struct{}
	renewErr  error

	workErr    error
	panicked   bool
	panicValue any
}

// run runs work in the window and closes the window. Without pre and a freezer there is
// no window and no limit, and post runs after work.
func (w *window) run(work Work) error {
	ctx, cancel := context.WithCancel(w.ctx)
	defer cancel()
	w.cancel = cancel
	if limit := w.guard.limit(); w.frozen && limit > 0 {
		w.limit = limit
	}
	var timer *time.Timer
	// A slow update of the marker after pre may use up the limit: then post runs at
	// once, without work and renewal.
	if w.limit == 0 || time.Since(w.start) < w.limit {
		w.startRenew()
		if w.limit > 0 {
			timer = time.AfterFunc(time.Until(w.start.Add(w.limit)), w.expire)
		}
		w.call(ctx, work)
	}
	postErr := w.close()
	if timer != nil {
		// The timer stays armed up to the decision of close: a limit that passes
		// while close waits for a renew call must cancel the work at once, as in release.
		timer.Stop()
	}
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
	if w.renewErr != nil {
		// The failed renewal is not a skip, even when the work reports one after it.
		err = errors.Join(hideSkip(err), w.renewErr)
	}
	return w.guard.result(err, postErr)
}

// startRenew starts the renewal of a window with an interval.
func (w *window) startRenew() {
	if !w.frozen || w.every == 0 {
		return
	}
	// Only the close of the window stops the renewal, not the cancellation of the work.
	ctx, stop := context.WithCancel(context.WithoutCancel(w.ctx))
	w.renewStop, w.renewDone = stop, make(chan struct{})
	go func() {
		err := w.renew(ctx)
		if err != nil {
			// A close that waits for renewDone starts post only after the cancellation
			// of the work and the record.
			w.cancel()
			w.guard.logger.Error("lease renewal failed", "error",
				w.guard.hide(err.Error(), false))
		}
		w.renewErr = err
		close(w.renewDone)
		if err != nil {
			_ = w.close()
		}
	}()
}

// renew calls the renew hook at the start of the window plus a whole number of
// intervals. A moment that passed before the loop started comes at once, a moment that
// passes during a call is skipped. A call gets the deadline of one interval from its
// start. The result is the failure of a call or of the update of the marker; a call
// that the cancellation of ctx ended or found at its end gives nil.
func (w *window) renew(ctx context.Context) error {
	g := w.guard
	next := w.start.Add(w.every)
	for {
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		err := g.runHook(ctx, call{hook: g.opts.renew, phase: PhaseRenew,
			deadline: time.Now().Add(w.every)})
		if canceledCall(err) {
			return nil
		}
		if err == nil {
			// Also a call that the close of the window found at its end rewrites the
			// marker: post does not report a failed rewrite when it succeeds itself.
			err = g.updateMarker()
		}
		if err != nil {
			return err
		}
		for !next.After(time.Now()) {
			next = next.Add(w.every)
		}
	}
}

// stopRenew cancels the renewal and waits for its end.
func (w *window) stopRenew() {
	if w.renewStop == nil {
		return
	}
	w.renewStop()
	<-w.renewDone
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

// release ends the window early; without a window it does nothing.
func (w *window) release(context.Context) error {
	if !w.frozen {
		return nil
	}
	return w.close()
}

// expire is the end of the limit. Unless post has begun, it marks the window exceeded
// and cancels the work at once: a close that waits for a slow renew call holds once, so
// the cancellation must not wait for it. After the start of post it changes nothing, so
// post that ended before the limit leaves the work and the result as they are.
func (w *window) expire() {
	w.mu.Lock()
	if !w.postBegun {
		w.exceeded = true
		w.cancel()
	}
	w.mu.Unlock()
	_ = w.close()
}

// close runs Thaw and post once and returns closeErr to every call: the error of Thaw
// joined with the error of post, or the error of post alone.
//
// They wait for the end of a renew call, not for the work. Under mu, after that wait,
// close makes the only decision on the overrun: the mark of expire or a limit that has
// passed.
//
// The record, Thaw and post follow the decision, so a slow handler of the log cannot
// change it.
func (w *window) close() error {
	w.once.Do(func() {
		w.stopRenew()
		w.mu.Lock()
		w.postBegun = true
		if w.frozen {
			// The length counts up to the start of Thaw or post.
			w.frozenFor = time.Since(w.start)
			if w.limit > 0 && w.frozenFor >= w.limit {
				w.exceeded = true
			}
			if w.exceeded {
				w.cancel()
			}
		}
		exceeded := w.exceeded
		w.mu.Unlock()
		if w.frozen {
			w.record(exceeded)
		}
		thawErr := w.guard.thaw(w.ctx, w.start)
		w.closeErr = w.guard.post(w.ctx)
		if thawErr != nil {
			w.closeErr = errors.Join(thawErr, w.closeErr)
		}
	})
	return w.closeErr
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
