// cspell:ignore pgconn pgdg

// Package pgconn is documented in pgconn.go.
package pgconn

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// versionRe finds the major version in the output of --version of a PostgreSQL
// program, such as 17 of "pg_dump (PostgreSQL) 17.11 (Debian 17.11-1.pgdg13+1)".
var versionRe = regexp.MustCompile(`\(PostgreSQL\) ([0-9]+)`)

// CheckClientVersion checks that the major version of the program at the place is not
// older than that of the server. It takes the version of the server from Client.Version
// and returns its error as it is, then runs program --version as Command makes it, with
// bin_dir and run_as, and returns a failed run as it is. Every line of the stdout of the
// program goes to the record postgres output at the level debug and every line of its
// stderr at the level info, with the field program. The source chooses when to call it.
func (p *Place) CheckClientVersion(ctx context.Context, program string) error {
	num, err := p.client.Version(ctx)
	if err != nil {
		return err
	}
	cmd, err := p.Command(ctx, program, WithArgs("--version"))
	if err != nil {
		return err
	}
	var lines []string
	stdout := &lineWriter{fn: func(line string) {
		lines = append(lines, line)
		p.log.Debug("postgres output", "program", program, "stream", "stdout",
			"line", line)
	}}
	stderr := &lineWriter{fn: func(line string) {
		p.log.Info("postgres output", "program", program, "stream", "stderr",
			"line", line)
	}}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = p.run.Run(ctx, cmd)
	stdout.flush()
	stderr.flush()
	if err != nil {
		return err
	}
	client, ok := majorVersion(strings.Join(lines, "\n"))
	if !ok {
		return fmt.Errorf("no version of PostgreSQL in output of %s --version", program)
	}
	if server := num / 10000; client < server {
		return fmt.Errorf("%s version %d is older than postgres server version %d",
			program, client, server)
	}
	return nil
}

// majorVersion returns the major version from the output of --version: the digits
// right after "(PostgreSQL) ", such as 17 of "17.11" or 19 of "19devel".
func majorVersion(out string) (int, bool) {
	m := versionRe.FindStringSubmatch(out)
	if m == nil {
		return 0, false
	}
	version, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return version, true
}
