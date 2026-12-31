// cspell:ignore mariadb mysqlconn pipesession SQLSTATE unescaper

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"

	"github.com/megalomania428/mega-doub/pkg/lines"
	"github.com/megalomania428/mega-doub/pkg/pipesession"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// programMarkerLines is the number of the lines of the marker query: its column, whose
// name is the marker, and its value.
const programMarkerLines = 2

// serverErrorRe matches the line of stderr of mysql and mariadb with the error of the
// server: ERROR 1205 (HY000) at line 3: Lock wait timeout exceeded.
var serverErrorRe = regexp.MustCompile(
	`^ERROR ([0-9]+) \(([0-9A-Z]{5})\)(?: at line [0-9]+)?: (.*)$`)

// batchUnescaper undoes the escapes of the values in the batch mode of the programs.
var batchUnescaper = strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\t`, "\t", `\0`, "\x00")

// ProgramSession is one session of the client program, mysql or mariadb by the family,
// in the pipe of the place, for the locks of a session such as FLUSH TABLES WITH READ
// LOCK. The program reads the statements from stdin and ends at the first failed one,
// whose error from stderr then holds a *mysql.MySQLError. Its methods except Abort run
// one at a time; the errors do not hold the password.
type ProgramSession struct {
	s       *pipesession.Session
	version Version
}

// ProgramSession opens the session of the fields in the program of the family:
// WithTransport, WithFamily and with run_on: local WithLocalTransport are required as in
// Open, WithSecrets when password is set, WithLogger takes the records mysql server and
// mysql output of stderr. The first query of the session is VERSION(): a server of
// another family or older than the series of its family is an error, as in
// Client.Version. The place lives on a context of its own; until the session opens, the
// end of ctx cancels it too, and the open session outlives ctx. With run_on: target the
// program holds a service session of an ssh target, not a data one, until Close.
func (c Config) ProgramSession(ctx context.Context, opts ...Option) (*ProgramSession,
	error) {
	life, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, cancel)
	p, err := c.Open(life, opts...)
	if err != nil {
		stop()
		cancel()
		return nil, pipesession.WithContextError(ctx, err)
	}
	program := clientProgram(p.family)
	ps := &ProgramSession{s: pipesession.New(pipesession.Config{Program: program,
		Request: programRequest, MarkerLines: programMarkerLines,
		Stderr: lines.NewWriter(Output(p.Logger(), slog.LevelInfo, program, "stderr")),
		Cancel: cancel, Cleanup: p.Close, CloseInput: true, Control: true})}
	err = ps.launch(ctx, life, p, program)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, ps.s.Discard(pipesession.WithContextError(ctx, err))
	}
	return ps, nil
}

// launch starts the program of p, writes the line of the password of the command first,
// as a pipe takes no Cmd.Stdin, and checks VERSION() of the server.
func (ps *ProgramSession) launch(ctx, life context.Context, p *Place,
	program string) error {
	cmd, err := p.Command(ctx, program, append(p.familyOptions(),
		WithArgs(sessionArgs()...))...)
	if err != nil {
		return err
	}
	password := ""
	if cmd.Stdin != nil {
		data, err := io.ReadAll(cmd.Stdin)
		if err != nil {
			return fmt.Errorf("read the password line: %w", err)
		}
		password, cmd.Stdin = string(data), nil
	}
	if err := ps.s.Launch(ctx, life, p.Transport(), cmd, password); err != nil {
		return withServerError(err)
	}
	rows, err := ps.Query(ctx, versionQuery)
	if err != nil {
		return fmt.Errorf("query server version: %w", err)
	}
	if len(rows) != 1 || len(rows[0]) != 1 {
		return fmt.Errorf("query server version: unexpected rows %q", rows)
	}
	var text string
	for _, value := range rows[0] {
		text = value
	}
	v, err := ParseVersion(text)
	if err != nil {
		return fmt.Errorf("query server version: %w", err)
	}
	return ps.accept(p, v)
}

// accept writes the record mysql server and checks the family and the series of the
// server.
func (ps *ProgramSession) accept(p *Place, v Version) error {
	p.Logger().Info("mysql server", "version", v.String(), "flavor", string(v.Family))
	if err := checkServer(v, p.family); err != nil {
		return err
	}
	ps.version = v
	return nil
}

// sessionArgs returns the arguments of the session: the batch mode of batchArgs with the
// names of the columns, the output of every statement at once, and none of the options
// of the option files that would hide a failed statement or a lost session (force,
// reconnect), leave the line breaks of a value unescaped (raw) or keep the statements
// from running (delimiter).
func sessionArgs() []string {
	return append(batchArgs(), "--column-names", "--unbuffered", "--skip-force",
		"--skip-reconnect", "--skip-raw", "--delimiter=;",
		"--default-character-set=utf8mb4")
}

// programRequest returns the text of the statement sql, which may be empty, and of the
// query of the marker, whose column and value are the marker.
func programRequest(sql, marker string) string {
	text := "SELECT '" + marker + "' AS '" + marker + "';\n"
	if sql != "" {
		text = sql + ";\n" + text
	}
	return text
}

// Version returns the version of the server of the session.
func (ps *ProgramSession) Version() Version {
	return ps.version
}

// Exec runs a statement without rows.
func (ps *ProgramSession) Exec(ctx context.Context, query string) error {
	_, err := ps.s.Query(ctx, query)
	return withServerError(err)
}

// Query runs a query and returns its rows as maps from the names of the columns to the
// values; NULL is "", as a value NULL cannot be told from it in the batch mode.
func (ps *ProgramSession) Query(ctx context.Context,
	query string) ([]map[string]string, error) {
	out, err := ps.s.Query(ctx, query)
	if err != nil {
		return nil, withServerError(err)
	}
	return parseRows(out)
}

// Abort ends the session at once, also during another method, which then fails: the
// context of the session ends, so the transport stops the command, and stdin of the
// program closes once a write in progress ends. When the signal reaches only the sh of
// passwordScript, the program ends at the end of its stdin after the answer of the server
// to its current statement, such as a waiting FTWRL. The server then ends the session
// and drops its locks.
func (ps *ProgramSession) Abort() {
	ps.s.Abort()
}

// Close closes stdin of the program, so the server ends the session and drops its locks,
// and closes the place, within the time of the pipesession.
func (ps *ProgramSession) Close() error {
	return ps.s.Close()
}

// parseRows returns the rows of the lines of an answer in the batch mode with the names
// of the columns: no lines for no rows, otherwise the names and then the rows, with the
// values separated by tabs.
func parseRows(out []string) ([]map[string]string, error) {
	if len(out) == 0 {
		return nil, nil
	}
	// The programs print the names of the columns as they are, without escapes, so a name
	// with a tab or a line feed cannot be parsed.
	columns := strings.Split(out[0], "\t")
	rows := make([]map[string]string, 0, len(out)-1)
	for _, line := range out[1:] {
		values := strings.Split(line, "\t")
		if len(values) != len(columns) {
			return nil, fmt.Errorf("unexpected row of %d values for %d columns",
				len(values), len(columns))
		}
		row := make(map[string]string, len(columns))
		for i, name := range columns {
			if values[i] != "NULL" {
				row[name] = batchUnescaper.Replace(values[i])
			} else {
				row[name] = ""
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// serverError is the error of a program that the error of the server in its stderr
// ended: its text is that of the error of the program, and errors.As finds both.
type serverError struct {
	err    error
	server *mysql.MySQLError
}

// Error returns the text of the error of the program, which holds the line of stderr.
func (e *serverError) Error() string {
	return e.err.Error()
}

// Unwrap returns the error of the program and the error of the server.
func (e *serverError) Unwrap() []error {
	return []error{e.err, e.server}
}

// withServerError returns err with the *mysql.MySQLError of the last line of the error of
// the server in the tail of stderr of its *transport.ExitError, or err as it is without
// such a line.
func withServerError(err error) error {
	var exit *transport.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	tail := strings.Split(strings.ReplaceAll(exit.Stderr, "\r\n", "\n"), "\n")
	for i := len(tail) - 1; i >= 0; i-- {
		m := serverErrorRe.FindStringSubmatch(tail[i])
		if m == nil {
			continue
		}
		number, convErr := strconv.ParseUint(m[1], 10, 16)
		if convErr != nil {
			return err
		}
		server := &mysql.MySQLError{Number: uint16(number), Message: m[3]}
		copy(server.SQLState[:], m[2])
		return &serverError{err: err, server: server}
	}
	return err
}
