// Package source is documented in source.go.
package source

import (
	"context"
	"log/slog"
	"sync"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/retry"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Runtime carries everything a Source needs at run time.
type Runtime struct {
	// Log has the target and source fields; nil discards the records, read it through
	// Logger.
	Log       *slog.Logger
	Transport transport.Transport
	Target    config.TargetSettings
	Secrets   secret.Resolver
	Retry     retry.Options
	StateDir  string // global.state_dir
	RunID     string
	Instance  string // global.instance
	// LocalTransport runs programs on the host of mega-doub, for a source with
	// run_on: local. The runner sets it and closes it when it owns it; a source never
	// closes it.
	LocalTransport transport.Transport
	// release is shared by the copies of the runtime; nil means no release function.
	release *release
}

// release calls the function set by the runner at most once.
type release struct {
	once sync.Once
	fn   func(ctx context.Context) error
	err  error
}

// Logger returns Log, or a logger that discards the records when Log or rt is nil.
func (rt *Runtime) Logger() *slog.Logger {
	if rt == nil || rt.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return rt.Log
}

// SetRelease sets the function that Runtime.Release calls; the runner calls it before
// Source.Run. A later call replaces the function and forgets an earlier result.
func SetRelease(rt *Runtime, fn func(ctx context.Context) error) {
	rt.release = &release{fn: fn}
}

// Release ends the freeze window early: the source calls it when its data is fixed, for
// example when a snapshot is taken. Without a function from SetRelease it does nothing.
// Only the first call runs the function; the later ones return its result.
func (rt *Runtime) Release(ctx context.Context) error {
	if rt == nil || rt.release == nil || rt.release.fn == nil {
		return nil
	}
	r := rt.release
	r.once.Do(func() {
		r.err = r.fn(ctx)
	})
	return r.err
}
