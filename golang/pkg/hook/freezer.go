// Package hook is documented in hook.go.
package hook

import (
	"context"
	"fmt"

	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Freezer puts a data source into a consistent state and releases it. Thaw must be safe
// to call more than once.
type Freezer interface {
	Name() string
	Freeze(ctx context.Context) error
	Thaw(ctx context.Context) error
}

// FreezerParams holds what a freezer is built with. The parts of the providers add their
// own fields and options, such as the configuration.
type FreezerParams struct {
	Transport transport.Transport
	Resolver  secret.Resolver
}

// FreezerOption sets one field of FreezerParams.
type FreezerOption func(*FreezerParams)

// WithFreezerTransport sets the transport of the target.
func WithFreezerTransport(tr transport.Transport) FreezerOption {
	return func(p *FreezerParams) {
		p.Transport = tr
	}
}

// WithFreezerResolver sets the resolver of the secrets.
func WithFreezerResolver(res secret.Resolver) FreezerOption {
	return func(p *FreezerParams) {
		p.Resolver = res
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
