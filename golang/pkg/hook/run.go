// Package hook is documented in hook.go.
package hook

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strconv"
	"time"

	ci "github.com/megalomania428/go-lib-ci"
	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// call is one hook in one phase. parent is the context of the call of post, which runs
// under a context that parent does not cancel; nil for the other phases. A non-zero
// deadline bounds the retries: the pauses end at it, and an attempt after a failed one
// starts only when its timeout ends before it.
type call struct {
	hook     *Hook
	phase    string
	parent   context.Context
	deadline time.Time
}

// pauseContext returns the context of the pauses between the attempts of c, which ends
// at the deadline of c.
func (c call) pauseContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.deadline.IsZero() {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, c.deadline)
}

// fits reports whether one more attempt of c ends before the deadline of c.
func (c call) fits() bool {
	return c.deadline.IsZero() || time.Until(c.deadline) >= c.hook.timeout()
}

// hookError is the failure of a hook; its text and its causes carry the masks.
type hookError struct {
	phase string
	err   error
}

// Error implements error.
func (e *hookError) Error() string {
	return e.phase + " hook: " + e.err.Error()
}

// Unwrap returns the masked cause.
func (e *hookError) Unwrap() error {
	return e.err
}

// canceledError is the result of runHook for a hook that the cancellation of its call
// ended or found at the end of an attempt. Its text and causes are those of the attempt
// or, for a canceled ctx, the cancellation of the context.
type canceledError struct {
	err error
}

// Error implements error.
func (e *canceledError) Error() string {
	return e.err.Error()
}

// Unwrap returns the cause.
func (e *canceledError) Unwrap() error {
	return e.err
}

// canceledCall reports whether runHook decided that the error is the cancellation of
// the call and not a failure of the hook. Only the type counts: the cancellation may
// come after the decision, and a hook or a transport may return context.Canceled for
// its own reasons.
func canceledCall(err error) bool {
	var canceled *canceledError
	return errors.As(err, &canceled)
}

// runHook runs the hook of c with its retries and keeps what a successful attempt set.
// A failed attempt writes hook failed: warn when another attempt starts, error for the
// last one.
//
// The cancellation of ctx or of c.parent ends the hook without retries and without a
// record of the last attempt, as the caller reports the interruption. Every such end is
// a *canceledError, the one of a canceled ctx matches it by errors.Is; a failure is
// never a *canceledError.
//
// The deadline of c ends the hook with the error of its last attempt, which writes hook
// failed of the error level.
func (g *Guard) runHook(ctx context.Context, c call) error {
	opts := g.opts.retry.CI(c.phase + " hook")
	opts.Stderr = io.Discard
	canceled := func() bool {
		return ctx.Err() != nil || c.parent != nil && c.parent.Err() != nil
	}
	// pause is the context of the pauses: post runs its first attempt after the
	// cancellation of its call, but does not wait a pause after it.
	pause, stop := c.pauseContext(ctx)
	defer stop()
	var (
		number     int
		pending    *attempt
		final      error
		unregister func() bool
	)
	defer func() {
		if unregister != nil {
			unregister()
		}
	}()
	err := ci.Retry(pause, opts, func(context.Context) error {
		if c.parent != nil && unregister == nil {
			unregister = context.AfterFunc(c.parent, stop)
		}
		if pending != nil {
			if canceled() {
				final, pending = &canceledError{err: pending.err}, nil
				return nil
			}
			if !c.fits() {
				pending.logFailure(slog.LevelError)
				final, pending = pending.err, nil
				return nil
			}
			pending.logFailure(slog.LevelWarn)
			pending = nil
		}
		number++
		a := g.newAttempt(c, number)
		if a.run(ctx) == nil {
			a.commit()
			return nil
		}
		if canceled() {
			final = &canceledError{err: a.err}
			return nil
		}
		if number > c.hook.Retries {
			a.logFailure(slog.LevelError)
			final = a.err
			return nil
		}
		// ci.Retry may still give up on its budget, so the record waits for the next try.
		pending = a
		return a.err
	})
	if err == nil {
		return final
	}
	// One check decides both the record and the result: a failure that hook failed
	// reports is never returned as a cancellation.
	if canceled() {
		if ctx.Err() != nil {
			return &canceledError{err: fmt.Errorf("%s hook: %w", c.phase, ctx.Err())}
		}
		if pending != nil {
			return &canceledError{err: pending.err}
		}
		return &canceledError{err: err}
	}
	// The budget of the retries and the deadline of c end the hook with its last attempt.
	if pending != nil {
		pending.logFailure(slog.LevelError)
		return pending.err
	}
	return err
}

// attempt is one run of the program of a hook and what its stdout asked for.
type attempt struct {
	guard  *Guard
	call   call
	number int

	lines      int
	held       []outLine
	heldBytes  int
	vars       map[string]string
	skipped    bool
	skipReason string
	renewEvery time.Duration
	protoErr   error
	err        error
}

// newAttempt returns the attempt with the number from 1 of the hook of c.
func (g *Guard) newAttempt(c call, number int) *attempt {
	return &attempt{guard: g, call: c, number: number, vars: map[string]string{}}
}

// run runs the program once under the timeout of the hook and the deadline of the call.
// The result is nil or a.err: the error of the transport with the masks known when the
// program ends, joined with the first protocol error.
func (a *attempt) run(ctx context.Context) error {
	h := a.call.hook
	tr := a.guard.opts.target
	if h.RunOn == RunOnLocal {
		tr = a.guard.opts.local
	}
	ctx, cancel := context.WithTimeout(ctx, h.timeout())
	defer cancel()
	if !a.call.deadline.IsZero() {
		// A slow start of the attempt must not give it a whole timeout after the
		// deadline of the call; the deadline ends it as a failure, not a cancellation.
		var stop context.CancelFunc
		ctx, stop = context.WithDeadline(ctx, a.call.deadline)
		defer stop()
	}
	stdout := &lineWriter{attempt: a, stream: streamStdout}
	stderr := &lineWriter{attempt: a, stream: streamStderr}
	err := tr.Run(ctx, transport.Cmd{Path: h.Command[0], Args: h.Command[1:],
		Env: a.env(tr), Sudo: h.Sudo, Control: true, Stdout: stdout, Stderr: stderr})
	stdout.finish()
	stderr.finish()
	a.writeHeld()
	cause := errors.Join(maskError(err, a.guard.Masks()), a.protoErr)
	if cause == nil {
		return nil
	}
	a.err = &hookError{phase: a.call.phase, err: cause}
	return a.err
}

// env returns Cmd.Env of the attempt: the variables of the env field of the hook, then
// those that the target and the scope set, then the variables of mega-doub, a later one
// winning over an earlier one of the same name.
//
// The local transport without sudo adds them to the environment of mega-doub, so the
// env field is not needed there.
func (a *attempt) env(tr transport.Transport) []string {
	g := a.guard
	h := a.call.hook
	vars := map[string]string{}
	if tr.Kind() != transport.KindLocal || h.Sudo {
		for _, name := range h.Env {
			if value, ok := os.LookupEnv(name); ok {
				vars[name] = value
			}
		}
	}
	maps.Copy(vars, g.opts.targetVars)
	maps.Copy(vars, g.Vars())
	s := g.opts.scope
	vars[envPrefix+"INSTANCE"] = s.Instance
	vars[envPrefix+"RUN_ID"] = s.RunID
	vars[envPrefix+"TARGET"] = s.Target
	vars[envPrefix+"SOURCE"] = s.Source
	vars[envPrefix+"PHASE"] = a.call.phase
	vars[envPrefix+"ATTEMPT"] = strconv.Itoa(a.number)
	env := make([]string, 0, len(vars))
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		env = append(env, name+"="+vars[name])
	}
	return env
}

// commit keeps what the successful attempt set: the variables, renew-every and skip.
func (a *attempt) commit() {
	g := a.guard
	g.mu.Lock()
	defer g.mu.Unlock()
	maps.Copy(g.vars, a.vars)
	if a.renewEvery > 0 {
		g.renewEvery = a.renewEvery
	}
	if a.skipped {
		g.skipped, g.skipReason = true, maskText(a.skipReason, g.masks)
	}
}

// logFailure writes hook failed of level for the failed attempt.
func (a *attempt) logFailure(level slog.Level) {
	a.guard.logger.Log(context.Background(), level, "hook failed", "phase", a.call.phase,
		logging.KeyAttempt, a.number, "error", a.err.Error())
}
