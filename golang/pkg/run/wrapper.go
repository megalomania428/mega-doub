// Package run is documented in run.go.
package run

import (
	"context"

	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Scope tells a wrapper what it wraps: a target or one source of a target.
type Scope struct {
	RunID  string
	Target string
	// Source is the id of the source, empty in the scope of a target.
	Source string
	// Dir is the absolute directory of the source, <copy_dir>/<target>/<source>, which
	// the runner creates before it calls the wrapper; empty in the scope of a target.
	Dir string
	// Transport is the transport of the target.
	Transport transport.Transport
}

// Work is the job a wrapper wraps. release ends the freeze window of the scope early and
// may be nil.
type Work func(ctx context.Context, release func(ctx context.Context) error) error

// Wrapper runs work in its scope, such as between hooks: at most once, returning only
// after work ends, with the error of work unless it skips the scope with a
// *source.SkipError. The work context reaches source wrappers.
type Wrapper func(ctx context.Context, scope Scope, work Work) error

// direct is the default wrapper: it runs work without a freeze window.
func direct(ctx context.Context, _ Scope, work Work) error {
	return work(ctx, nil)
}
