// cspell:ignore dbconn mariadb mysqlconn SCHEMATA

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"

	"github.com/megalomania428/mega-doub/pkg/dbconn"
)

// allRows is the LIMIT of the queries: sql_select_limit of the session, which the server
// or init-command of an option file may set, does not apply to a query with LIMIT.
const allRows = " LIMIT 18446744073709551615"

// databasesQuery lists the schemas in the order of their bytes, which is the same in
// both families; HEX keeps a name with a tab or a line feed on one line of the output.
const databasesQuery = "SELECT HEX(SCHEMA_NAME) FROM information_schema.SCHEMATA " +
	"ORDER BY HEX(SCHEMA_NAME)" + allRows

// versionQuery asks for the version of Client.Version.
const versionQuery = "SELECT VERSION()" + allRows

// outputMsg is the message of the records of the output of the programs.
const outputMsg = "mysql output"

// Client queries the server of a source. Its errors do not hold the password.
type Client interface {
	// Databases returns the names of the schemas, sorted by their bytes, of a server that
	// Version accepts; it returns the error of Version.
	Databases(ctx context.Context) ([]string, error)
	// Version returns the version of the server and writes the first one to the record
	// mysql server. Another family or an older series is an error with the version. Later
	// calls reuse a version and repeat a failed query.
	Version(ctx context.Context) (Version, error)
}

// Output returns the function that writes a line of the stream of program to the record
// mysql output of log at level: extra first, then the fields program, stream and line.
func Output(log *slog.Logger, level slog.Level, program, stream string,
	extra ...any) func(line string) {
	return dbconn.Output(log, level, outputMsg, program, stream, extra...)
}

// queryFunc runs a query and returns the values of the only column of its rows.
type queryFunc func(ctx context.Context, query string) ([]string, error)

// queryClient is the Client of a place over the query of the program or of the driver;
// explain adds to the error of the query of the version what the client knows about it,
// nil keeps the error.
type queryClient struct {
	query   queryFunc
	explain func(ctx context.Context, err error) error
	server  *dbconn.Version[Version]
}

// newQueryClient returns the client of the place over query and explain.
func newQueryClient(p *Place, query queryFunc,
	explain func(ctx context.Context, err error) error) *queryClient {
	c := &queryClient{query: query, explain: explain}
	c.server = dbconn.NewVersion(dbconn.Server[Version]{
		Query: c.version,
		Record: func(v Version) {
			p.Logger().Info("mysql server", "version", v.String(),
				"flavor", string(v.Family))
		},
		Check: func(v Version) error { return checkServer(v, p.family) },
	})
	return c
}

// newProgramClient returns the client of the place that runs mysql or mariadb by the
// family.
func newProgramClient(p *Place) *queryClient {
	program := clientProgram(p.family)
	query := func(ctx context.Context, query string) ([]string, error) {
		cmd, err := p.Command(ctx, program, append(p.familyOptions(),
			WithArgs(queryArgs(query)...))...)
		if err != nil {
			return nil, err
		}
		out, err := p.Lines(ctx, cmd, dbconn.Record{Msg: outputMsg, Program: program})
		if err != nil {
			return nil, err
		}
		return out, nil
	}
	return newQueryClient(p, query, func(ctx context.Context, err error) error {
		return p.programError(ctx, program, err)
	})
}

// clientProgram returns the client program of the family: the images of MariaDB 11
// have no mysql.
func clientProgram(f Family) string {
	if f == FamilyMariaDB {
		return "mariadb"
	}
	return "mysql"
}

// Version returns the kept version or queries it once, as Client says.
func (c *queryClient) Version(ctx context.Context) (Version, error) {
	return c.server.Get(ctx)
}

// Databases lists the schemas of a supported server, see Client.
func (c *queryClient) Databases(ctx context.Context) ([]string, error) {
	if _, err := c.server.Get(ctx); err != nil {
		return nil, err
	}
	out, err := c.query(ctx, databasesQuery)
	if err != nil {
		return nil, fmt.Errorf("list databases: %w", err)
	}
	names := make([]string, 0, len(out))
	for _, line := range out {
		name, err := hex.DecodeString(line)
		if err != nil {
			return nil, fmt.Errorf("list databases: unexpected output %q", line)
		}
		names = append(names, string(name))
	}
	return names, nil
}

// version queries VERSION().
func (c *queryClient) version(ctx context.Context) (Version, error) {
	out, err := c.query(ctx, versionQuery)
	if err != nil {
		if c.explain != nil {
			err = c.explain(ctx, err)
		}
		return Version{}, fmt.Errorf("query server version: %w", err)
	}
	if len(out) != 1 {
		return Version{}, fmt.Errorf("query server version: unexpected output %q", out)
	}
	v, err := ParseVersion(out[0])
	if err != nil {
		return Version{}, fmt.Errorf("query server version: %w", err)
	}
	return v, nil
}

// queryArgs returns the arguments of the query in batch mode without the names of the
// columns. The --skip options turn off the options of the option files that limit the
// rows or change their format.
func queryArgs(query string) []string {
	return append(batchArgs(), "--execute="+query)
}

// batchArgs returns the arguments of queryArgs without the query.
func batchArgs() []string {
	return []string{"--batch", "--skip-column-names", "--skip-safe-updates",
		"--skip-vertical", "--skip-auto-vertical-output", "--skip-html", "--skip-xml",
		"--skip-table", "--skip-show-warnings"}
}
