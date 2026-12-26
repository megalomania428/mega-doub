// cspell:ignore datallowconn datistemplate datname dbconn pgconn pgx psql

// Package pgconn is documented in pgconn.go.
package pgconn

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/megalomania428/mega-doub/pkg/dbconn"
)

// MinVersion is the lowest server_version_num of a supported server: PostgreSQL 15.
const MinVersion = 150000

// databasesQuery lists the databases of Client.Databases for both clients.
const databasesQuery = "SELECT datname FROM pg_database " +
	"WHERE datallowconn AND NOT datistemplate ORDER BY datname"

// versionQuery asks for the version of Client.Version for both clients.
const versionQuery = "SHOW server_version_num"

// Client queries the server of a source with psql or pgx, as client of the fields says.
// Its errors hold neither the password nor the whole connection string.
type Client interface {
	// Databases returns the names of the databases that accept connections and are not
	// templates, sorted by the server. It checks the version with Version first and
	// returns its error.
	Databases(ctx context.Context) ([]string, error)
	// Version returns server_version_num. The first number it gets goes to the record
	// postgres server; a number below MinVersion is returned with an error that holds
	// it. Later calls return the same result without a query or a record. A failed query
	// is not kept: the next call queries again. It is safe for concurrent use.
	Version(ctx context.Context) (int, error)
}

// querier runs the queries of a client without the check of the version.
type querier interface {
	databases(ctx context.Context) ([]string, error)
	version(ctx context.Context) (int, error)
}

// versionClient is the Client of a querier: it keeps the version and checks it.
type versionClient struct {
	q       querier
	version *dbconn.Version[int]
}

// newVersionClient returns the Client of q that writes its record with log.
func newVersionClient(q querier, log *slog.Logger) *versionClient {
	return &versionClient{q: q, version: dbconn.NewVersion(dbconn.Server[int]{
		Query:  q.version,
		Record: func(num int) { log.Info("postgres server", "version", num) },
		Check:  checkVersion,
	})}
}

// Databases returns the names of the databases from the querier for a supported
// server.
func (c *versionClient) Databases(ctx context.Context) ([]string, error) {
	if _, err := c.Version(ctx); err != nil {
		return nil, err
	}
	return c.q.databases(ctx)
}

// Version returns the kept version or queries it once, as Client says.
func (c *versionClient) Version(ctx context.Context) (int, error) {
	return c.version.Get(ctx)
}

// checkVersion returns the error of a version below MinVersion.
func checkVersion(num int) error {
	if num < MinVersion {
		return fmt.Errorf(
			"postgres server version %d is not supported: 15 or newer is required", num)
	}
	return nil
}
