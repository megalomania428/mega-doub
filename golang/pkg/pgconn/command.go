// cspell:ignore dbname pgconn PGAPPNAME PGDATABASE PGHOST PGHOSTADDR PGPASSWORD PGPORT
// cspell:ignore PGSSLMODE passfile PGUSER

// Package pgconn is documented in pgconn.go.
package pgconn

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strconv"

	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Errors of Command and ConnString.
var (
	errNoProgram  = errors.New("program is required")
	errNoSecrets  = errors.New("secret resolver is required for password")
	errNoPassfile = errors.New("passfile is required")
)

// Option sets a parameter of Command, ConnString, Open or PgxConfig; a call ignores the
// options that it does not use.
type Option func(*options)

// options are the parameters of Command, ConnString, Open and PgxConfig.
type options struct {
	args     []string
	database string
	address  bool
	host     string
	port     int
	secrets  secret.Resolver
	passfile string
	target   transport.Transport
	local    transport.Transport
	logger   *slog.Logger
}

// WithArgs sets the arguments of the program.
func WithArgs(args ...string) Option {
	return func(o *options) { o.args = args }
}

// WithDatabase sets the name of the database: PGDATABASE of Command and dbname of
// ConnString. An empty name sets none.
func WithDatabase(name string) Option {
	return func(o *options) { o.database = name }
}

// WithAddress replaces host and port of the fields, for the tunnel of run_on: local:
// host is the directory of its socket or its address.
func WithAddress(host string, port int) Option {
	return func(o *options) { o.address, o.host, o.port = true, host, port }
}

// WithSecrets sets the resolver of password. Command needs it when password is set.
func WithSecrets(r secret.Resolver) Option {
	return func(o *options) { o.secrets = r }
}

// WithPassfile sets the password file of ConnString, which the caller creates.
func WithPassfile(file string) Option {
	return func(o *options) { o.passfile = file }
}

// newOptions applies opts, skipping nil ones.
func newOptions(opts []Option) options {
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// address returns the host and the port of the connection: those of WithAddress or the
// effective fields.
func (c Config) address(o options) (string, int) {
	if o.address {
		return o.host, o.port
	}
	e := c.Effective()
	return *e.Host, *e.Port
}

// Command returns the command of the PostgreSQL program: <bin_dir>/<program>, or the
// program from PATH without bin_dir, with the arguments of WithArgs and User run_as. The
// connection goes in the environment: PGHOST and PGPORT always, an empty PGHOSTADDR
// always (libpq takes an empty hostaddr as unset, so a PGHOSTADDR that the process of
// mega-doub inherits cannot replace the address), PGUSER and PGSSLMODE when their keys
// are set, PGPASSWORD with the resolved password, PGDATABASE with the name of
// WithDatabase and PGAPPNAME. The name of the database goes only there: --dbname would
// take a name with = for a connection string. The errors never hold the password.
func (c Config) Command(ctx context.Context, program string,
	opts ...Option) (transport.Cmd, error) {
	if program == "" {
		return transport.Cmd{}, errNoProgram
	}
	o := newOptions(opts)
	host, port := c.address(o)
	env := []string{"PGHOST=" + host, "PGPORT=" + strconv.Itoa(port), "PGHOSTADDR="}
	if c.User != nil {
		env = append(env, "PGUSER="+*c.User)
	}
	if c.SSLMode != nil {
		env = append(env, "PGSSLMODE="+*c.SSLMode)
	}
	if c.Password != "" {
		if o.secrets == nil {
			return transport.Cmd{}, errNoSecrets
		}
		v, err := o.secrets.Resolve(ctx, c.Password)
		if err != nil {
			return transport.Cmd{}, fmt.Errorf("resolve password: %w", err)
		}
		env = append(env, "PGPASSWORD="+v.Reveal())
	}
	if o.database != "" {
		env = append(env, "PGDATABASE="+o.database)
	}
	env = append(env, "PGAPPNAME="+AppName)
	cmd := transport.Cmd{Path: program, Args: slices.Clone(o.args), Env: env}
	if c.BinDir != nil {
		cmd.Path = path.Join(*c.BinDir, program)
	}
	if c.RunAs != nil {
		cmd.User = *c.RunAs
	}
	return cmd, nil
}
