// Package run is documented in run.go.
package run

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"reflect"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/retry"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

var (
	errNoConfig          = errors.New("configuration is required")
	errNoFactory         = errors.New("transport factory is required")
	errParallelTargets   = errors.New("parallel targets must be at least 1")
	errParallelSources   = errors.New("parallel sources must be at least 1")
	errNoCopyDir         = errors.New("copy directory is required")
	errCopyDirRelative   = errors.New("copy directory must be an absolute path")
	errLocalIncomparable = errors.New(
		"WithLocalTransport value must be comparable and equal to itself",
	)
)

// TransportFactory creates the transport of a target; the runner closes it after all
// sources of the target, except the transport of WithLocalTransport, which the factory
// may return for a target and the runner never closes. A transport of an incomparable
// type or value, or one that does not equal itself, is never the one of the option and
// is closed.
type TransportFactory func(
	ctx context.Context, t config.TargetSettings,
) (transport.Transport, error)

// Option configures Collect.
type Option func(*options)

type options struct {
	cfg      *config.Config
	factory  TransportFactory
	logger   *slog.Logger
	secrets  secret.Resolver
	retry    retry.Options
	runID    string
	wrap     Wrapper
	build    source.Builder
	mask     func(string) string
	local    transport.Transport
	ownLocal bool // local is the default of the runner, which closes it after Collect
}

// WithConfig sets the configuration; it is required and is expected to pass
// config.Validate. Its copy_dir must be an absolute path.
func WithConfig(cfg *config.Config) Option {
	return func(o *options) { o.cfg = cfg }
}

// WithTransportFactory sets the factory of the target transports; it is required.
func WithTransportFactory(f TransportFactory) Option {
	return func(o *options) { o.factory = f }
}

// WithLogger sets the logger of the records; nil discards them.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) { o.logger = l }
}

// WithSecrets sets the resolver the sources get in source.Runtime.Secrets.
func WithSecrets(r secret.Resolver) Option {
	return func(o *options) { o.secrets = r }
}

// WithRetry sets the retry options the sources get in source.Runtime.Retry.
func WithRetry(r retry.Options) Option {
	return func(o *options) { o.retry = r }
}

// WithRunID sets the run identifier; an empty one is generated from the current time.
func WithRunID(id string) Option {
	return func(o *options) { o.runID = id }
}

// WithWrapper sets the wrapper of the target and source scopes; nil runs the work
// directly.
func WithWrapper(w Wrapper) Option {
	return func(o *options) { o.wrap = w }
}

// WithBuilder sets the builder of the sources; nil means source.Build.
func WithBuilder(b source.Builder) Option {
	return func(o *options) { o.build = b }
}

// WithMask sets the function that hides secrets in the errors, skip reasons and warnings
// of the records and of the summary; nil keeps the texts as they are.
func WithMask(mask func(string) string) Option {
	return func(o *options) { o.mask = mask }
}

// WithLocalTransport sets the transport of the host of mega-doub that the sources get in
// source.Runtime.LocalTransport. It must be a comparable value that equals itself, such
// as a pointer, or Collect fails before the start. The runner never closes it, even when
// the target factory returns it for a target. nil means one transport.NewLocal for the
// whole collection, which the runner closes at the end.
func WithLocalTransport(tr transport.Transport) Option {
	return func(o *options) { o.local = tr }
}

// equalToItself reports whether tr is comparable and equal to itself; a value with a NaN
// field is comparable but not equal to itself, so it never is the one of the factory.
func equalToItself(tr transport.Transport) bool {
	if !reflect.ValueOf(tr).Comparable() {
		return false
	}
	same := tr
	return tr == same
}

// newOptions applies opts, checks the required values and fills in the defaults.
func newOptions(opts []Option) (*options, error) {
	o := &options{}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	switch {
	case o.cfg == nil:
		return nil, errNoConfig
	case o.factory == nil:
		return nil, errNoFactory
	case o.cfg.Global.ParallelTargets < 1:
		return nil, errParallelTargets
	case o.cfg.Global.ParallelSources < 1:
		return nil, errParallelSources
	case o.cfg.Global.CopyDir == "":
		return nil, errNoCopyDir
	case !filepath.IsAbs(o.cfg.Global.CopyDir):
		return nil, errCopyDirRelative
	case o.local != nil && !equalToItself(o.local):
		return nil, errLocalIncomparable
	}
	if o.logger == nil {
		o.logger = slog.New(slog.DiscardHandler)
	}
	if o.runID == "" {
		o.runID = newRunID(time.Now())
	}
	if o.wrap == nil {
		o.wrap = direct
	}
	if o.build == nil {
		o.build = source.Build
	}
	if o.mask == nil {
		o.mask = func(s string) string { return s }
	}
	if o.local == nil {
		o.local, o.ownLocal = transport.NewLocal(), true
	}
	return o, nil
}
