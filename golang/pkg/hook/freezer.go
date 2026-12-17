// Package hook is documented in hook.go.
package hook

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Freezer puts a data source into a consistent state and releases it. A provider keeps
// this contract:
//   - Freeze first removes the result files of the provider from FreezerParams.Dir, so
//     a copy after a failed or canceled Freeze never gets an old result such as
//     backup_label; a copy made without a call of Freeze is not covered;
//   - a failed Freeze releases what it took itself, so a Thaw after a failed Freeze, or
//     without a Freeze, does nothing and returns nil;
//   - Thaw releases what Freeze took whatever ctx is: the end of ctx cuts only the
//     waiting and the writing of the result files, and Thaw then returns its error;
//   - Thaw writes the result files atomically; a repeated Thaw does nothing and returns
//     the result of the first one;
//   - the errors hold no secrets.
type Freezer interface {
	Name() string
	Freeze(ctx context.Context) error
	Thaw(ctx context.Context) error
}

// Recoverer is implemented by a Freezer whose freeze outlives the connection that took
// it, such as a lock that a server keeps until it is released. Recover releases a
// freeze that Freeze of the provider may have left, in another process or after a
// failed Freeze in this one, without a Freeze before it. It releases only what Freeze of
// the provider takes, does nothing and returns nil without such a freeze, and its errors
// hold no secrets. It finds the freeze by the resource of the source, not by the label:
// the freeze of an earlier run has its label, the freezer of a guard has the label of the
// current run.
//
// With the directory of the markers a guard keeps the freeze marker of such a freezer
// from before Freeze until a successful Thaw; RecoverFreezes and the next Do of the
// source call Recover for a marker that stays.
type Recoverer interface {
	Recover(ctx context.Context) error
}

// FreezerParams holds what a freezer is built with. The parts of the providers add their
// own fields and options. No field has a default: a provider checks the fields that it
// requires.
type FreezerParams struct {
	// Transport is the transport of the target.
	Transport transport.Transport
	// LocalTransport is the transport of the host of mega-doub, for run_on: local.
	LocalTransport transport.Transport
	// Resolver resolves the secret references of the configuration.
	Resolver secret.Resolver
	// Config is the configuration of the provider.
	Config config.FreezerConfig
	// Dir is the directory of the result files, the directory of the source.
	Dir string
	// Logger already holds the fields target and source; a provider replaces nil with a
	// logger that discards the records.
	Logger *slog.Logger
	// Label names the freeze, such as mega-doub-<instance>-<run_id>.
	Label string
}

// FreezerOption sets one field of FreezerParams.
type FreezerOption func(*FreezerParams)

// WithFreezerTransport sets the transport of the target.
func WithFreezerTransport(tr transport.Transport) FreezerOption {
	return func(p *FreezerParams) {
		p.Transport = tr
	}
}

// WithFreezerLocalTransport sets the transport of the host of mega-doub.
func WithFreezerLocalTransport(tr transport.Transport) FreezerOption {
	return func(p *FreezerParams) {
		p.LocalTransport = tr
	}
}

// WithFreezerResolver sets the resolver of the secrets.
func WithFreezerResolver(res secret.Resolver) FreezerOption {
	return func(p *FreezerParams) {
		p.Resolver = res
	}
}

// WithFreezerConfig sets the configuration of the provider.
func WithFreezerConfig(cfg config.FreezerConfig) FreezerOption {
	return func(p *FreezerParams) {
		p.Config = cfg
	}
}

// WithFreezerDir sets the directory of the result files.
func WithFreezerDir(dir string) FreezerOption {
	return func(p *FreezerParams) {
		p.Dir = dir
	}
}

// WithFreezerLogger sets the logger that already holds the fields target and source.
func WithFreezerLogger(logger *slog.Logger) FreezerOption {
	return func(p *FreezerParams) {
		p.Logger = logger
	}
}

// WithFreezerLabel sets the label of the freeze.
func WithFreezerLabel(label string) FreezerOption {
	return func(p *FreezerParams) {
		p.Label = label
	}
}

// NewFreezerParams applies opts to empty parameters. A provider checks the fields that
// it requires.
func NewFreezerParams(opts ...FreezerOption) FreezerParams {
	var p FreezerParams
	for _, opt := range opts {
		if opt != nil {
			opt(&p)
		}
	}
	return p
}

// FreezerBuilder makes a Freezer of one provider.
type FreezerBuilder func(opts ...FreezerOption) (Freezer, error)

// ErrUnknownFreezer is the error of BuildFreezer for a name without a registered builder.
var ErrUnknownFreezer = errors.New("unknown freezer provider")

// freezers maps the name of a provider to its builder. Providers are registered at init
// time, so the map has no lock, as the registry of sources.
var freezers = map[string]FreezerBuilder{}

// Register adds the builder of one provider. It panics on an empty name, on a nil
// builder and on a duplicate name, which can only happen at init time.
func Register(name string, b FreezerBuilder) {
	if name == "" {
		panic("hook: empty freezer name")
	}
	if b == nil {
		panic(fmt.Sprintf("hook: nil builder for freezer %q", name))
	}
	if _, ok := freezers[name]; ok {
		panic(fmt.Sprintf("hook: freezer %q is already registered", name))
	}
	freezers[name] = b
}

// BuildFreezer makes the Freezer of the provider name with opts. A name without a
// builder gives an error that wraps ErrUnknownFreezer: unknown freezer provider
// "<name>"; the error of the builder is returned as it is.
func BuildFreezer(name string, opts ...FreezerOption) (Freezer, error) {
	b, ok := freezers[name]
	if !ok {
		return nil, fmt.Errorf("%w %q", ErrUnknownFreezer, name)
	}
	return b(opts...)
}
