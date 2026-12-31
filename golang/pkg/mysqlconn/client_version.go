// cspell:ignore dbconn mariadb mysqlconn

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import (
	"context"
	"fmt"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/dbconn"
)

// CheckClientVersion checks that the program at the place is of the family of the
// server and that its series major.minor is not older. Errors of Client.Version and of
// the run of --version come as they are.
func (p *Place) CheckClientVersion(ctx context.Context, program string) error {
	server, err := p.client.Version(ctx)
	if err != nil {
		return err
	}
	client, ok, err := p.runVersion(ctx, program)
	switch {
	case err != nil:
		return err
	case !ok:
		return fmt.Errorf("no version of MySQL or MariaDB in output of %s --version",
			program)
	case client.Family != server.Family:
		return fmt.Errorf("%s is a program of %s version %s: %s is required for %s "+
			"server version %s", program, client.Family, client, server.Family,
			server.Family, server)
	case client.before(server):
		return fmt.Errorf("%s version %s is older than %s server version %s", program,
			client, server.Family, server)
	}
	return nil
}

// programError adds the family and the version of program to err when its --version
// names another family than that of the place, as mysql of MariaDB that fails on
// --no-login-paths. Otherwise it returns err.
func (p *Place) programError(ctx context.Context, program string, err error) error {
	client, ok, runErr := p.runVersion(ctx, program)
	if runErr != nil || !ok || client.Family == p.family {
		return err
	}
	return fmt.Errorf("%s is a program of %s version %s, a program of %s is required: %w",
		program, client.Family, client, p.family, err)
}

// runVersion runs program --version with the options of the family and returns the
// version in its output, false without one.
func (p *Place) runVersion(ctx context.Context, program string) (Version, bool, error) {
	cmd, err := p.Command(ctx, program,
		append(p.familyOptions(), WithArgs("--version"))...)
	if err != nil {
		return Version{}, false, err
	}
	out, err := p.Lines(ctx, cmd, dbconn.Record{Msg: outputMsg, Program: program})
	if err != nil {
		return Version{}, false, err
	}
	v, ok := programVersion(strings.Join(out, "\n"))
	return v, ok, nil
}
