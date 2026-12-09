// cspell:ignore pgconn pgsource

// Package pgsource holds what the source types of PostgreSQL share: the start of Run with
// the place of the connection fields and its close, the part of config show of the base
// and the connection fields and the registration of the type.
package pgsource

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// Option is an option of Open.
type Option func(*options)

// options are the steps of Open after the place is open.
type options struct {
	version bool
	program string
}

// WithVersion makes Open take the version of the server first.
func WithVersion() Option {
	return func(o *options) { o.version = true }
}

// WithClientCheck makes Open check with run_on: local that program of the host of
// mega-doub is not older than the server, after the version of WithVersion.
func WithClientCheck(program string) Option {
	return func(o *options) { o.program = program }
}

// Open opens the place of conn for Run of a source and returns it with the logger of rt.
// A runtime without a transport gives errNoTransport. The place gets the transports, the
// secrets and the logger of rt, and an error of the open comes as it is. Then come the
// steps of opts; a failed step closes the place, and a failed close joins its error as
// close tunnel: <error>.
func Open(ctx context.Context, conn pgconn.Config, rt *source.Runtime,
	errNoTransport error, opts ...Option) (*pgconn.Place, *slog.Logger, error) {
	if rt == nil || rt.Transport == nil {
		return nil, nil, errNoTransport
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	log := rt.Logger()
	place, err := conn.Open(ctx, pgconn.WithTransport(rt.Transport),
		pgconn.WithLocalTransport(rt.LocalTransport), pgconn.WithSecrets(rt.Secrets),
		pgconn.WithLogger(log))
	if err != nil {
		return nil, nil, err
	}
	if err := o.start(ctx, conn, place); err != nil {
		Close(place, nil, &err)
		return nil, nil, err
	}
	return place, log, nil
}

// start takes the steps of the options at the open place of conn.
func (o options) start(ctx context.Context, conn pgconn.Config,
	place *pgconn.Place) error {
	if o.version {
		if _, err := place.Client().Version(ctx); err != nil {
			return err
		}
	}
	if o.program != "" && *conn.Effective().RunOn == pgconn.RunOnLocal {
		return place.CheckClientVersion(ctx, o.program)
	}
	return nil
}

// Close closes place at the end of Run, which defers it with its named results: a failed
// close joins *err as close tunnel: <error> when *err is set and is otherwise the warning
// close tunnel: <error> of *report. The report may be nil only when *err is already set
// (as Open closes the place after a failed step).
func Close(place *pgconn.Place, report **source.Report, err *error) {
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

// Base is the part of the form of a configuration in config show that the sources
// share; shown embeds it inline before its own fields.
type Base struct {
	config.SourceBase `yaml:",inline"`
	pgconn.Config     `yaml:",inline"`
}

// Show returns Base of the base fields b and of the effective values of the connection
// fields conn.
func Show(b config.SourceBase, conn pgconn.Config) Base {
	return Base{SourceBase: b, Config: conn.Effective()}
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

// Register registers the source type typ once: in the configuration with Decode of C and
// in the source registry with the builder of newSource; the calls with the same once
// after the first one do nothing, both registries panic on a repeated type. The builder
// fails with <typ>: unexpected configuration type <type> on a configuration other than C.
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
