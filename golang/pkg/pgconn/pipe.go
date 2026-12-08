// cspell:ignore dbname hostaddr libpq passfile pgconn pgpass PGHOSTADDR PGPASSFILE
// cspell:ignore PGPASSWORD sslmode

// Package pgconn is documented in pgconn.go.
package pgconn

import (
	"context"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/transport"
)

// PipeCommand returns the command of the PostgreSQL program for Transport.Pipe of the
// place: User run_as, <bin_dir>/<program> or the program from PATH without bin_dir, and
// no environment, since Pipe refuses Env under the environment wrapper. The arguments
// are those of WithArgs and, the last one, the connection string of libpq: host and port
// of the tunnel with run_on: local, otherwise those of WithAddress or the effective
// fields, an empty hostaddr always (libpq takes it as unset, so a PGHOSTADDR that psql
// inherits cannot replace the address), user and sslmode when the keys are set, dbname
// with the name of WithDatabase, passfile with the file of WithPassfile when it is set
// and application_name. Every value is in single quotes with a backslash and a single
// quote escaped by a backslash. The password is never in the command: without passfile
// libpq takes it from PGPASSFILE or ~/.pgpass of the user of the program, or the server
// asks for none, as with peer; a PGPASSWORD of the inherited environment wins over both.
// ctx is not used: the command needs no secret.
func (p *Place) PipeCommand(_ context.Context, program string,
	opts ...Option) (transport.Cmd, error) {
	if program == "" {
		return transport.Cmd{}, errNoProgram
	}
	if p.tunnel != nil {
		opts = append(slices.Clone(opts), WithAddress(p.tunnel.Dir(), p.port))
	}
	o := newOptions(opts)
	c := p.cfg
	host, port := c.address(o)
	pairs := make([]string, 0, 8)
	add := func(key, value string, set bool) {
		if set {
			pairs = append(pairs, param(key, value))
		}
	}
	add("host", host, true)
	add("hostaddr", "", true)
	add("port", strconv.Itoa(port), true)
	add("user", *valueOr(c.User, ""), c.User != nil)
	add("sslmode", *valueOr(c.SSLMode, ""), c.SSLMode != nil)
	add("dbname", o.database, o.database != "")
	add("passfile", o.passfile, o.passfile != "")
	add("application_name", AppName, true)
	cmd := transport.Cmd{Path: program,
		Args: append(slices.Clone(o.args), strings.Join(pairs, " "))}
	if c.RunAs != nil {
		cmd.User = *c.RunAs
	}
	if c.BinDir != nil {
		cmd.Path = path.Join(*c.BinDir, program)
	}
	return cmd, nil
}
