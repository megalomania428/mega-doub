// cspell:ignore jackc keepalives labelfile pgbackup pgconn pgx pgxconn spcmap
// cspell:ignore spcmapfile sshd

// Package pgbackup is documented in pgbackup.go.
package pgbackup

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	pgxconn "github.com/jackc/pgx/v5/pgconn"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// session is a session of the server that holds the backup. Its methods except abort
// run one at a time.
type session interface {
	// version returns server_version_num.
	version(ctx context.Context) (int, error)
	// noTransactionTimeout sets transaction_timeout to 0, on PostgreSQL 17 and newer.
	noTransactionTimeout(ctx context.Context) error
	// start runs pg_backup_start with the label and the flag fast.
	start(ctx context.Context, label string, fast bool) error
	// stop runs pg_backup_stop with wait_for_archive and returns labelfile and
	// spcmapfile, empty when the server returns NULL.
	stop(ctx context.Context, wait bool) (labelFile, mapFile string, err error)
	// abort closes the connection at once; it is safe during another method.
	abort()
	// close ends the session within closeTimeout; a closed session ignores it.
	close() error
}

// closeTimeout bounds close of a session.
const closeTimeout = 10 * time.Second

// opener opens a session.
type opener func(ctx context.Context) (session, error)

// sessionParams are the parameters of the server for the session: no timeouts of
// statements and idle sessions in the window, and the keepalive of the server for the
// tcp leg to the client or to sshd. transaction_timeout is set later by
// noTransactionTimeout: servers before 17 have no such parameter and would refuse it in
// the startup packet.
var sessionParams = map[string]string{
	"statement_timeout":       "0",
	"idle_session_timeout":    "0",
	"tcp_keepalives_idle":     "60",
	"tcp_keepalives_interval": "10",
	"tcp_keepalives_count":    "6",
}

// The queries of the session.
const (
	versionQuery            = "SHOW server_version_num"
	transactionTimeoutQuery = "SET transaction_timeout = 0"
	startQuery              = "SELECT pg_backup_start($1, $2)"
	stopQuery               = "SELECT labelfile, spcmapfile FROM pg_backup_stop($1)"
)

// pgxOpener returns the opener of sessions over pgx in the database postgres. The
// connection goes through Dial of target.
func pgxOpener(cfg pgconn.Config, target transport.Transport,
	secrets secret.Resolver) opener {
	return func(ctx context.Context) (session, error) {
		pc, err := connConfig(ctx, cfg, target, secrets)
		if err != nil {
			return nil, err
		}
		conn, err := pgx.ConnectConfig(ctx, pc)
		if err != nil {
			return nil, cleanConnectError(err)
		}
		return &pgxSession{conn: conn, raw: conn.PgConn().Conn()}, nil
	}
}

// connConfig returns the configuration of pgx with sessionParams.
func connConfig(ctx context.Context, cfg pgconn.Config, target transport.Transport,
	secrets secret.Resolver) (*pgx.ConnConfig, error) {
	pc, err := cfg.PgxConfig(ctx, pgconn.WithTransport(target),
		pgconn.WithSecrets(secrets), pgconn.WithDatabase("postgres"))
	if err != nil {
		return nil, err
	}
	for key, value := range sessionParams {
		pc.RuntimeParams[key] = value
	}
	return pc, nil
}

// cleanConnectError drops the *pgconn.ConnectError of pgx, whose Config holds the
// password, and keeps its text and cause.
func cleanConnectError(err error) error {
	var ce *pgxconn.ConnectError
	if errors.As(err, &ce) {
		return &connectError{text: ce.Error(), cause: ce.Unwrap()}
	}
	return fmt.Errorf("connect: %w", err)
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

// pgxSession is a session over a connection of pgx; raw is its network connection.
type pgxSession struct {
	conn *pgx.Conn
	raw  net.Conn
}

// version implements session. The default mode is used on purpose: the simple protocol
// of pgx needs client_encoding UTF8, which a LATIN1 database does not give.
func (s *pgxSession) version(ctx context.Context) (int, error) {
	var text string
	err := s.conn.QueryRow(ctx, versionQuery).Scan(&text)
	if err != nil {
		return 0, err
	}
	num, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil {
		return 0, fmt.Errorf("unexpected server_version_num %q", text)
	}
	return num, nil
}

// noTransactionTimeout implements session.
func (s *pgxSession) noTransactionTimeout(ctx context.Context) error {
	_, err := s.conn.Exec(ctx, transactionTimeoutQuery)
	return err
}

// start implements session.
func (s *pgxSession) start(ctx context.Context, label string, fast bool) error {
	_, err := s.conn.Exec(ctx, startQuery, label, fast)
	return err
}

// stop implements session.
func (s *pgxSession) stop(ctx context.Context, wait bool) (string, string, error) {
	var labelFile, mapFile *string
	if err := s.conn.QueryRow(ctx, stopQuery, wait).Scan(&labelFile, &mapFile); err != nil {
		return "", "", err
	}
	var label, spcmap string
	if labelFile != nil {
		label = *labelFile
	}
	if mapFile != nil {
		spcmap = *mapFile
	}
	return label, spcmap, nil
}

// abort implements session: closing the network connection is safe during a query,
// which then fails.
func (s *pgxSession) abort() {
	_ = s.raw.Close()
}

// close implements session. Its own context bounds the goodbye message to the server,
// so a cancelled context of Thaw or a hung network does not keep the connection open.
func (s *pgxSession) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	return s.conn.Close(ctx)
}
