// cspell:ignore dbconn mysqlconn

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/megalomania428/mega-doub/pkg/dbconn"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// sessionCloseTimeout bounds the goodbye of Session.Close to the server: a hung network
// gets its socket closed after it.
const sessionCloseTimeout = 10 * time.Second

// Session is one connection of the driver that lives until Close, for the locks of a
// session such as FLUSH TABLES WITH READ LOCK. Its methods except Abort run one at a
// time; the errors do not hold the password.
type Session struct {
	db      *sql.DB
	conn    *sql.Conn
	version Version
	mu      sync.Mutex
	raw     net.Conn // the network connection of conn, nil before the dial
}

// Session opens the session of the fields with the driver: WithTransport is required,
// WithSecrets when password is set, WithLogger takes the records mysql server and mysql
// output of the driver. The connection goes through Dial of the target for any run_on,
// so no tunnel and no local transport are used. The family is that of VERSION(); with
// WithFamily another family is an error. A server older than the series of its family
// is an error, as in Client.Version.
func (c Config) Session(ctx context.Context, opts ...Option) (*Session, error) {
	o := newOptions(opts)
	base, err := dbconn.Open(ctx, dbconn.WithLogger(o.logger),
		dbconn.WithTransport(o.target))
	if err != nil {
		return nil, err
	}
	p := &Place{Place: base, cfg: c, secrets: o.secrets}
	s := &Session{}
	connector, err := p.driverConnector(ctx, rawTransport{Transport: o.target, s: s})
	if err != nil {
		return nil, err
	}
	s.db = sql.OpenDB(connector)
	// No other connection may take the place of the session, and a released connection
	// closes at once instead of keeping its locks in the pool.
	s.db.SetMaxOpenConns(1)
	s.db.SetMaxIdleConns(0)
	s.conn, err = s.db.Conn(ctx)
	if err != nil {
		_ = s.db.Close()
		return nil, fmt.Errorf("connect: %w", err)
	}
	if err := s.check(ctx, p, o.family); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// check queries VERSION(), writes the record mysql server and checks the family and the
// series of the server.
func (s *Session) check(ctx context.Context, p *Place, want Family) error {
	var text string
	if err := s.conn.QueryRowContext(ctx, versionQuery).Scan(&text); err != nil {
		return fmt.Errorf("query server version: %w", err)
	}
	v, err := ParseVersion(text)
	if err != nil {
		return fmt.Errorf("query server version: %w", err)
	}
	p.Logger().Info("mysql server", "version", v.String(), "flavor", string(v.Family))
	if want == "" {
		want = v.Family
	}
	if err := checkServer(v, want); err != nil {
		return err
	}
	s.version = v
	return nil
}

// Version returns the version of the server of the session.
func (s *Session) Version() Version {
	return s.version
}

// Exec runs a statement without rows.
func (s *Session) Exec(ctx context.Context, query string) error {
	_, err := s.conn.ExecContext(ctx, query)
	return err
}

// Query runs a query and returns its rows as maps from the names of the columns to the
// values; NULL is "".
func (s *Session) Query(ctx context.Context, query string) ([]map[string]string, error) {
	rows, err := s.conn.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []map[string]string
	for rows.Next() {
		values := make([]sql.NullString, len(columns))
		dest := make([]any, len(columns))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row := make(map[string]string, len(columns))
		for i, name := range columns {
			row[name] = values[i].String
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// Abort closes the network connection at once, also during another method, which then
// fails: the server ends the session and drops its locks.
func (s *Session) Abort() {
	s.mu.Lock()
	raw := s.raw
	s.mu.Unlock()
	if raw != nil {
		_ = raw.Close()
	}
}

// Close closes the connection, so the server ends the session and drops its locks; the
// pool keeps nothing. A network that does not take the goodbye in sessionCloseTimeout
// gets its socket closed by Abort.
func (s *Session) Close() error {
	done := make(chan error, 1)
	go func() { done <- errors.Join(s.conn.Close(), s.db.Close()) }()
	timer := time.NewTimer(sessionCloseTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		s.Abort()
		return <-done
	}
}

// rawTransport keeps for Abort of s the network connection that Dial of the target
// returns.
type rawTransport struct {
	transport.Transport
	s *Session
}

// Dial dials through the target and keeps the connection.
func (t rawTransport) Dial(ctx context.Context, network,
	address string) (net.Conn, error) {
	conn, err := t.Transport.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	t.s.mu.Lock()
	t.s.raw = conn
	t.s.mu.Unlock()
	return conn, nil
}
