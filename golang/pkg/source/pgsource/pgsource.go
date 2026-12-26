// cspell:ignore dbsource pgconn pgsource

// Package pgsource holds what the source types of PostgreSQL share: the steps after the
// open of the place are its own, the rest is that of dbsource for pgconn.
package pgsource

import (
	"context"
	"log/slog"
	"sync"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/source/dbsource"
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
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	return dbsource.Open(ctx, rt, errNoTransport, opener(conn), o.steps(conn)...)
}

// opener returns the open of the place of conn with the transports, the secrets and the
// logger of the runtime.
func opener(conn pgconn.Config) dbsource.Opener[*pgconn.Place] {
	return func(ctx context.Context, rt *source.Runtime,
		log *slog.Logger) (*pgconn.Place, error) {
		return conn.Open(ctx, pgconn.WithTransport(rt.Transport),
			pgconn.WithLocalTransport(rt.LocalTransport), pgconn.WithSecrets(rt.Secrets),
			pgconn.WithLogger(log))
	}
}

// steps returns the steps of the options at the place of conn: the version of the
// server first, then, with run_on: local, the check of the program.
func (o options) steps(conn pgconn.Config) []dbsource.Step[*pgconn.Place] {
	var steps []dbsource.Step[*pgconn.Place]
	if o.version {
		steps = append(steps, func(ctx context.Context, place *pgconn.Place) error {
			_, err := place.Client().Version(ctx)
			return err
		})
	}
	if program := o.program; program != "" &&
		*conn.Effective().RunOn == pgconn.RunOnLocal {
		steps = append(steps, func(ctx context.Context, place *pgconn.Place) error {
			return place.CheckClientVersion(ctx, program)
		})
	}
	return steps
}

// Close closes place at the end of Run as dbsource.Close does.
func Close(place *pgconn.Place, report **source.Report, err *error) {
	dbsource.Close(place, report, err)
}

// Base is the part of the form of a configuration in config show that the sources
// share; shown embeds it inline before its own fields.
type Base = dbsource.Base[pgconn.Config]

// Show returns Base of the base fields b and of the effective values of the connection
// fields conn.
func Show(b config.SourceBase, conn pgconn.Config) Base {
	return dbsource.Show(b, conn)
}

// Decode builds the configuration C from its node with the options of the loader.
func Decode[C config.SourceConfig](node *yaml.Node, opts ...yaml.Option) (
	config.SourceConfig, error) {
	return dbsource.Decode[C](node, opts...)
}

// Register registers the source type typ once, as dbsource.Register does: in the
// configuration with Decode of C and in the source registry with the builder of
// newSource.
func Register[C config.SourceConfig, S source.Source](once *sync.Once, typ string,
	newSource func(C) S) {
	dbsource.Register(once, typ, newSource)
}
