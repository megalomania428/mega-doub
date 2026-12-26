// cspell:ignore dbsource

// Package dbsource holds what the source types of the database servers share: the place
// of Run, config show of the connection fields and the registration. The type passes
// its place, its open and the steps after it.
package dbsource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// Opener opens the place of the connection fields for Run of a source with the runtime
// rt, which has a transport, and with log, the logger of rt.
type Opener[P io.Closer] func(ctx context.Context, rt *source.Runtime,
	log *slog.Logger) (P, error)

// Step is a step of Open at the open place, such as the query of the version of the
// server.
type Step[P io.Closer] func(ctx context.Context, place P) error

// Open opens the place with open and returns it with the logger of rt; a runtime
// without a transport gives errNoTransport. A failed step closes the place, and a failed
// close joins its error as close tunnel: <error>.
func Open[P io.Closer](ctx context.Context, rt *source.Runtime, errNoTransport error,
	open Opener[P], steps ...Step[P]) (P, *slog.Logger, error) {
	var none P
	if rt == nil || rt.Transport == nil {
		return none, nil, errNoTransport
	}
	log := rt.Logger()
	place, err := open(ctx, rt, log)
	if err != nil {
		return none, nil, err
	}
	for _, step := range steps {
		if err := step(ctx, place); err != nil {
			Close(place, nil, &err)
			return none, nil, err
		}
	}
	return place, log, nil
}

// Close closes place at the end of Run, which defers it with its named results. A failed
// close joins a set *err as close tunnel: <error> and is otherwise that warning of
// *report; the report may be nil only with *err set.
func Close[P io.Closer](place P, report **source.Report, err *error) {
	closeTunnel(place.Close(), report, err)
}

// closeTunnel puts the error cerr of the close of the tunnel into *err or *report as
// Close describes; a nil cerr changes nothing.
func closeTunnel(cerr error, report **source.Report, err *error) {
	switch {
	case cerr == nil:
	case *err != nil:
		*err = errors.Join(*err, fmt.Errorf("close tunnel: %w", cerr))
	default:
		(*report).Warnings = append((*report).Warnings, "close tunnel: "+cerr.Error())
	}
}

// Conn is the type of the connection fields of a source: Effective returns them with
// their defaults.
type Conn[C any] interface {
	Effective() C
}

// Base is the part of the form of a configuration in config show that the sources
// share; shown embeds it inline before its own fields. Config holds the connection
// fields C inline, so their keys follow those of the base.
type Base[C any] struct {
	config.SourceBase `yaml:",inline"`
	Config            C `yaml:",inline"`
}

// Show returns Base of the base fields b and of the effective values of the connection
// fields conn.
func Show[C Conn[C]](b config.SourceBase, conn C) Base[C] {
	return Base[C]{SourceBase: b, Config: conn.Effective()}
}

// Decode builds the configuration C from its node with the options of the loader.
func Decode[C config.SourceConfig](node *yaml.Node, opts ...yaml.Option) (
	config.SourceConfig, error) {
	var c C
	if err := node.Load(&c, opts...); err != nil {
		return nil, err
	}
	return c, nil
}

// Register registers the source type typ in the configuration and the source registry
// under once: both registries panic on a repeated type. The builder fails on a
// configuration other than C.
func Register[C config.SourceConfig, S source.Source](once *sync.Once, typ string,
	newSource func(C) S) {
	once.Do(func() {
		config.Register(typ, Decode[C])
		source.Register(typ, func(cfg config.SourceConfig) (source.Source, error) {
			c, ok := cfg.(C)
			if !ok {
				return nil, fmt.Errorf("%s: unexpected configuration type %T", typ, cfg)
			}
			return newSource(c), nil
		})
	})
}
