// cspell:ignore mysqlconn Passwd

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"log/slog"
	"net"

	"github.com/go-sql-driver/mysql"

	"github.com/megalomania428/mega-doub/pkg/lines"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// driverProgram is the field program of the records mysql output of the driver.
const driverProgram = "driver"

// newDriverClient returns the client of the place that queries the server with
// go-sql-driver/mysql in the process of mega-doub, one connection for each query.
func newDriverClient(p *Place, target transport.Transport) *queryClient {
	return newQueryClient(p, func(ctx context.Context, query string) ([]string, error) {
		return p.driverQuery(ctx, target, query)
	}, nil)
}

// driverQuery runs query on a new connection of the driver and closes it. The driver
// closes the connection on the cancellation of ctx, and the server ends the query when
// it sees that.
func (p *Place) driverQuery(ctx context.Context, target transport.Transport,
	query string) ([]string, error) {
	connector, err := p.driverConnector(ctx, target)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(connector)
	defer func() { _ = db.Close() }()
	return queryColumn(ctx, db, query)
}

// querier runs a query: a pool of the driver or one of its connections.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// queryColumn runs query with q and returns the values of the only column of its rows,
// nil without rows.
func queryColumn(ctx context.Context, q querier, query string) ([]string, error) {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return values, nil
}

// driverConnector returns the connector of the fields: user when its key is set and the
// password of the resolver of the place. The connection goes through Dial of target for
// any run_on: a host that starts with / is the path of the unix socket, another host is
// dialed by its name over tcp and resolved on the side of the target. The network stays
// tcp or unix, as the driver sends the password of caching_sha2_password in clear text
// only over unix or TLS, and nothing is registered in the driver for the process. No DSN
// is built: it would hold the password.
func (p *Place) driverConnector(ctx context.Context,
	target transport.Transport) (driver.Connector, error) {
	e := p.cfg.Effective()
	cfg := mysql.NewConfig()
	cfg.Net, cfg.Addr = serverAddress(*e.Host, *e.Port)
	if p.cfg.User != nil {
		cfg.User = *p.cfg.User
	}
	if p.cfg.Password != "" {
		password, err := p.cfg.password(ctx, p.secrets)
		if err != nil {
			return nil, err
		}
		cfg.Passwd = password
	}
	cfg.DialFunc = targetDialer(target)
	cfg.Logger = driverLogger(Output(p.Logger(), slog.LevelInfo, driverProgram, "stderr"))
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, fmt.Errorf("configure the driver: %w", err)
	}
	return connector, nil
}

// targetDialer returns the dialer of the driver through Dial of target. The driver sets
// deadlines of the connection, such as by ReadTimeout or in the check of a stale
// connection, but the connection of a channel of ssh refuses deadlines, so the
// connection is wrapped in transport.DeadlineConn, which keeps the deadline itself.
func targetDialer(
	target transport.Transport) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := target.Dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &transport.DeadlineConn{Conn: conn}, nil
	}
}

// driverLogger writes the log of the driver, which goes to stderr of the process by
// default, to a function of Output.
type driverLogger func(line string)

// Print writes the text of v as log.Print does, a call of l per line: lines.Writer
// splits it as it splits stderr of the programs.
func (l driverLogger) Print(v ...any) {
	w := lines.NewWriter(l)
	_, _ = fmt.Fprint(w, v...)
	w.Flush()
}
