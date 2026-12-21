// cspell:ignore dbname jackc libpq pgconn pgpass pgx pgxconn sslmode

// Package pgconn is documented in pgconn.go.
package pgconn

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	pgxconn "github.com/jackc/pgx/v5/pgconn"

	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// PgxConfig returns the configuration of pgx for the fields: host, port, and user and
// sslmode when their keys are set, the database of WithDatabase, the password resolved
// by the resolver of WithSecrets and application_name. pgx runs in the process of
// mega-doub, so the fields it does not get come from the PG environment and the pgpass
// file of that process, as with libpq. Every connection goes through Dial of the
// transport of WithTransport, for any run_on: a host that starts with / is the directory
// of the unix socket <host>/.s.PGSQL.<port>, another host is dialed by its name over tcp
// and resolved on the side of the target. pgx stops a read on the cancellation of ctx
// with a deadline of the connection, but the connection of a channel of ssh refuses
// deadlines, so the connection from Dial is wrapped in transport.DeadlineConn, which
// keeps the deadline itself. The errors of PgxConfig hold neither the password nor the
// connection string, but the errors of pgx.ConnectConfig with this configuration hold
// the password in Config of *pgconn.ConnectError: a caller must not return their values
// as they are, as connectError of the client pgx does.
func (c Config) PgxConfig(ctx context.Context, opts ...Option) (*pgx.ConnConfig, error) {
	o := newOptions(opts)
	if o.target == nil {
		return nil, errNoTransport
	}
	e := c.Effective()
	pairs := []string{param("host", *e.Host), param("port", strconv.Itoa(*e.Port))}
	for _, field := range []struct {
		key   string
		value *string
	}{{"user", c.User}, {"sslmode", c.SSLMode}} {
		if field.value != nil {
			pairs = append(pairs, param(field.key, *field.value))
		}
	}
	if o.database != "" {
		pairs = append(pairs, param("dbname", o.database))
	}
	cfg, err := pgx.ParseConfig(strings.Join(pairs, " "))
	if err != nil {
		return nil, parseError(err)
	}
	if c.Password != "" {
		if o.secrets == nil {
			return nil, errNoSecrets
		}
		v, err := o.secrets.Resolve(ctx, c.Password)
		if err != nil {
			return nil, fmt.Errorf("resolve password: %w", err)
		}
		cfg.Password = v.Reveal()
	}
	cfg.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := o.target.Dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &transport.DeadlineConn{Conn: conn}, nil
	}
	cfg.LookupFunc = func(_ context.Context, host string) ([]string, error) {
		return []string{host}, nil
	}
	cfg.RuntimeParams["application_name"] = AppName
	return cfg, nil
}

// parseError returns the error of pgx.ParseConfig without the connection string: the
// text of pgx quotes it before the reason.
func parseError(err error) error {
	var pe *pgxconn.ParseConfigError
	if !errors.As(err, &pe) {
		return fmt.Errorf("parse pgx configuration: %w", err)
	}
	reason := "invalid connection fields"
	text := pe.Error()
	if i := strings.LastIndex(text, "`: "); i >= 0 {
		reason = text[i+len("`: "):]
	}
	return fmt.Errorf("parse pgx configuration: %s", reason)
}

// pgxClient runs the queries with pgx in the database postgres, one connection for each
// query. pgx runs the query of the version with the simple protocol, which needs
// client_encoding UTF8, and pgx sends no client_encoding itself, so with a database
// postgres in SQL_ASCII or LATIN1 the client fails with "simple protocol queries must be
// run with client_encoding=UTF8". That is a limit of pgx: such a server needs
// client: psql.
type pgxClient struct {
	cfg     Config
	target  transport.Transport
	secrets secret.Resolver
}

// connect opens a connection to the database postgres. Its error drops the
// *pgconn.ConnectError of pgx, whose Config holds the password, and keeps its text
// and cause.
func (c *pgxClient) connect(ctx context.Context) (*pgx.Conn, error) {
	cfg, err := c.cfg.PgxConfig(ctx, WithTransport(c.target), WithSecrets(c.secrets),
		WithDatabase("postgres"))
	if err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		var ce *pgxconn.ConnectError
		if errors.As(err, &ce) {
			return nil, &connectError{text: ce.Error(), cause: ce.Unwrap()}
		}
		return nil, fmt.Errorf("connect: %w", err)
	}
	return conn, nil
}

// connectError is the error of a failed connection without the configuration.
type connectError struct {
	text  string
	cause error
}

// Error returns the text of the error of pgx.
func (e *connectError) Error() string {
	return "connect: " + e.text
}

// Unwrap returns the cause, such as the error of Dial or of ctx.
func (e *connectError) Unwrap() error {
	return e.cause
}

// databases lists the databases.
func (c *pgxClient) databases(ctx context.Context) ([]string, error) {
	conn, err := c.connect(ctx)
	if err != nil {
		return nil, fmt.Errorf("list databases: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, databasesQuery)
	if err != nil {
		return nil, fmt.Errorf("list databases: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list databases: %w", err)
	}
	return names, nil
}

// version returns server_version_num. The simple protocol sends SHOW without a prepared
// statement.
func (c *pgxClient) version(ctx context.Context) (int, error) {
	conn, err := c.connect(ctx)
	if err != nil {
		return 0, fmt.Errorf("query server version: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var text string
	err = conn.QueryRow(ctx, versionQuery, pgx.QueryExecModeSimpleProtocol).Scan(&text)
	if err != nil {
		return 0, fmt.Errorf("query server version: %w", err)
	}
	num, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil {
		return 0, fmt.Errorf("query server version: unexpected output %q", text)
	}
	return num, nil
}
