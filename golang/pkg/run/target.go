// Package run is documented in run.go.
package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"sync"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// errTargetNoWork is the failure of a target wrapper that returned without the work.
var errTargetNoWork = errors.New("the target wrapper did not run the sources")

// targetRun collects one target.
type targetRun struct {
	c      *collector
	target *config.Target
	result *TargetResult
	log    *slog.Logger
	tr     transport.Transport
	// ran is set when the wrapper of the target calls the work.
	ran bool
	// mu guards fixed and pending: a source is fixed when it calls Runtime.Release or
	// ends in any state.
	mu      sync.Mutex
	fixed   []bool
	pending int
	// release, releaseCtx, releaseErr: the early end of the target window, called once
	// when all sources are fixed.
	release     func(ctx context.Context) error
	releaseCtx  context.Context
	releaseOnce sync.Once
	releaseErr  error
}

// newTargetRun prepares the target i of the configuration and its result.
func newTargetRun(c *collector, i int) *targetRun {
	target := &c.cfg.Targets[i]
	result := &c.sum.Targets[i]
	result.Name = target.Name
	result.Sources = make([]SourceResult, len(target.Sources))
	for j, sc := range target.Sources {
		result.Sources[j].ID = sc.SourceID()
	}
	return &targetRun{
		c:       c,
		target:  target,
		result:  result,
		log:     c.logger.With(logging.KeyTarget, target.Name),
		fixed:   make([]bool, len(target.Sources)),
		pending: len(target.Sources),
	}
}

// run creates the transport, runs the sources inside the wrapper of the target and
// closes the transport, unless it is the transport of WithLocalTransport.
func (t *targetRun) run() {
	if t.c.ctx.Err() != nil {
		t.finish(StateInterrupted, StateInterrupted)
		return
	}
	tr, err := t.c.factory(t.c.ctx, t.target.TargetSettings)
	if err != nil {
		t.stop(fmt.Errorf("create the transport: %w", err))
		return
	}
	if tr != nil && !sameTransport(tr, t.c.local) {
		defer func() { _ = tr.Close() }()
	}
	t.tr = tr
	scope := Scope{RunID: t.c.runID, Target: t.target.Name, Transport: tr}
	err = t.c.wrap(t.c.ctx, scope, t.work)
	if err == nil && !t.ran {
		err = errTargetNoWork
	}
	if t.releaseErr != nil {
		// The error of the early end of the target window fails the target even when
		// the wrapper drops it or skips the target after the work, so it is not lost.
		if err == nil || !errors.Is(err, t.releaseErr) {
			err = errors.Join(err, t.releaseErr)
		}
		t.stop(err)
		return
	}
	t.end(err)
}

// sameTransport reports whether a and b are the same transport. A transport of the
// factory may be incomparable or unequal to itself, and then it is not the one of the
// option; the comparison does not panic.
func sameTransport(a, b transport.Transport) bool {
	if a == nil || b == nil {
		return a == b
	}
	if !reflect.ValueOf(a).Comparable() || !reflect.ValueOf(b).Comparable() {
		return false
	}
	return a == b
}

// work runs the sources with at most global.parallel_sources at once and returns the
// error of the early end of the target window.
func (t *targetRun) work(
	ctx context.Context, release func(ctx context.Context) error,
) error {
	t.ran = true
	t.release, t.releaseCtx = release, ctx
	if len(t.target.Sources) == 0 {
		t.releaseTarget()
	}
	slots := make(chan struct{}, t.c.cfg.Global.ParallelSources)
	var wg sync.WaitGroup
	for i := range t.target.Sources {
		s := newSourceRun(t, i)
		if !acquire(ctx, slots) {
			s.notStarted()
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			s.run(ctx)
		})
	}
	wg.Wait()
	return t.releaseErr
}

// fix marks the source i fixed; the last fixed source ends the target window.
func (t *targetRun) fix(i int) {
	t.mu.Lock()
	if t.fixed[i] {
		t.mu.Unlock()
		return
	}
	t.fixed[i] = true
	t.pending--
	last := t.pending == 0
	t.mu.Unlock()
	if last {
		t.releaseTarget()
	}
}

// releaseTarget ends the target window early, once.
func (t *targetRun) releaseTarget() {
	t.releaseOnce.Do(func() {
		if t.release != nil {
			t.releaseErr = t.release(t.releaseCtx)
		}
	})
}

// end writes the outcome record of the target and sets the state of every source that has
// none. Such sources did not start; they are failed if the wrapper returned nil, because
// the work never ran them.
func (t *targetRun) end(err error) {
	var skip *source.SkipError
	switch {
	case err == nil && t.hasSource(StateInterrupted):
		t.finish(StateInterrupted, StateFailed)
	case err == nil:
		t.finish(StateOK, StateFailed)
	case errors.As(err, &skip) && !t.c.canceled(err):
		t.log.Warn("target skipped", "reason", t.c.mask(skip.Reason))
		t.finish(StateSkipped, StateSkipped)
	default:
		t.stop(err)
	}
}

// stop ends the target with an error that is not a skip: only the wrappers and Run may
// skip, so a skip error from the factory fails the target.
func (t *targetRun) stop(err error) {
	if t.c.canceled(err) {
		t.finish(StateInterrupted, StateInterrupted)
		return
	}
	t.log.Error("target failed", "error", t.c.mask(err.Error()))
	t.finish(StateFailed, StateFailed)
}

// finish sets the target state and gives rest to the sources without a state. After the
// end of the collection they are interrupted: the wrapper may have replaced the error.
func (t *targetRun) finish(state, rest State) {
	t.result.State = state
	if t.c.ctx.Err() != nil {
		rest = StateInterrupted
	}
	for i := range t.result.Sources {
		if t.result.Sources[i].State == "" {
			t.result.Sources[i].State = rest
		}
	}
}

// hasSource reports whether a source of the target is in state.
func (t *targetRun) hasSource(state State) bool {
	for _, s := range t.result.Sources {
		if s.State == state {
			return true
		}
	}
	return false
}
