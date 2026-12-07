// Package run collects the data of the targets into the copy directory: it walks the
// targets and their sources in parallel, lays out <copy_dir>/<target>/<source> and
// reports the outcome of every target and source.
package run

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

// runIDLayout is the time part of a run identifier.
const runIDLayout = "20060102T150405Z"

// Collect walks the targets of the configuration and runs their sources. The error is
// only about the call: the failures of the targets and sources are in the summary and in
// the records.
func Collect(ctx context.Context, opts ...Option) (*Summary, error) {
	o, err := newOptions(opts)
	if err != nil {
		return nil, err
	}
	c := &collector{options: *o, ctx: ctx}
	sum := c.run()
	if o.ownLocal {
		_ = o.local.Close()
	}
	return sum, nil
}

// collector holds one collection.
type collector struct {
	options
	// ctx is the context of the collection; only its cancellation interrupts.
	ctx context.Context
	sum *Summary
}

// run walks the targets, checks the copy directory and writes the records of the
// collection.
func (c *collector) run() *Summary {
	start := time.Now()
	c.logger.Info("collection started", "run_id", c.runID, "targets", len(c.cfg.Targets))
	sum := &Summary{RunID: c.runID, Targets: make([]TargetResult, len(c.cfg.Targets))}
	c.sum = sum
	slots := make(chan struct{}, c.cfg.Global.ParallelTargets)
	var wg sync.WaitGroup
	for i := range c.cfg.Targets {
		t := newTargetRun(c, i)
		if !acquire(c.ctx, slots) {
			t.finish(StateInterrupted, StateInterrupted)
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			t.run()
		})
	}
	wg.Wait()
	sum.interrupted = c.ctx.Err() != nil
	if !sum.interrupted {
		c.scan()
		// A cancellation during the scan interrupts the collection too.
		sum.interrupted = c.ctx.Err() != nil
	}
	c.logger.Info("collection completed", "run_id", c.runID,
		"sources", sum.sources(), "failed", sum.count(StateFailed),
		"skipped", sum.count(StateSkipped), "interrupted", sum.count(StateInterrupted),
		"duration_ms", time.Since(start).Milliseconds())
	return sum
}

// canceled reports whether err comes from the end of the collection context. Any context
// error counts: a context derived in a wrapper or a source may report Canceled while
// the collection ended with DeadlineExceeded.
func (c *collector) canceled(err error) bool {
	return endedBy(c.ctx, err)
}

// endedBy reports whether ctx is done and err wraps a context error.
func endedBy(ctx context.Context, err error) bool {
	return ctx.Err() != nil &&
		(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
}

// acquire takes a slot unless ctx is done; a slot taken together with the end of ctx is
// given back.
func acquire(ctx context.Context, slots chan struct{}) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	if ctx.Err() != nil {
		<-slots
		return false
	}
	return true
}

// newRunID returns the UTC time of now as 20060102T150405Z, a hyphen and 8 random
// hexadecimal digits.
func newRunID(now time.Time) string {
	var b [4]byte
	// crypto/rand.Read never returns an error.
	_, _ = rand.Read(b[:])
	return now.UTC().Format(runIDLayout) + "-" + hex.EncodeToString(b[:])
}
