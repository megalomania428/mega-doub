// cspell:ignore pgconn psql

// Package pgconn is documented in pgconn.go.
package pgconn

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
)

// psqlProgram is the program of the client psql and the field program of its records.
const psqlProgram = "psql"

// psqlClient runs the queries with psql at the place, in the database postgres.
type psqlClient struct {
	place *Place
}

// databases lists the databases: psql separates the records by a zero byte, because a
// name of a database can hold a line feed.
func (c *psqlClient) databases(ctx context.Context) ([]string, error) {
	out, err := c.query(ctx, databasesQuery, true)
	if err != nil {
		return nil, fmt.Errorf("list databases: %w", err)
	}
	names := strings.Split(string(out), "\x00")
	if names[len(names)-1] == "" {
		names = names[:len(names)-1]
	}
	for _, name := range names {
		c.stdout(name)
	}
	return names, nil
}

// version returns server_version_num.
func (c *psqlClient) version(ctx context.Context) (int, error) {
	out, err := c.query(ctx, versionQuery, false)
	if err != nil {
		return 0, fmt.Errorf("query server version: %w", err)
	}
	line := strings.TrimSpace(string(out))
	c.stdout(line)
	num, err := strconv.Atoi(line)
	if err != nil {
		return 0, fmt.Errorf("query server version: unexpected output %q", line)
	}
	return num, nil
}

// query runs psql with the query and returns its stdout; zero separates the records by
// a zero byte. Every line of stderr goes to the record postgres output. The option -w
// stops psql from asking for a password on the terminal.
func (c *psqlClient) query(ctx context.Context, query string, zero bool) ([]byte, error) {
	args := []string{"-X", "-w", "-A", "-t", "-v", "ON_ERROR_STOP=1"}
	if zero {
		args = append(args, "--record-separator-zero")
	}
	args = append(args, "-c", query)
	cmd, err := c.place.Command(ctx, psqlProgram, WithDatabase("postgres"),
		WithArgs(args...))
	if err != nil {
		return nil, err
	}
	var stdout bytes.Buffer
	stderr := &lineWriter{fn: func(line string) {
		c.place.log.Info("postgres output", "program", psqlProgram, "stream", "stderr",
			"line", line)
	}}
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	err = c.place.run.Run(ctx, cmd)
	stderr.flush()
	if err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}

// stdout writes a record of stdout of psql to postgres output.
func (c *psqlClient) stdout(line string) {
	c.place.log.Debug("postgres output", "program", psqlProgram, "stream", "stdout",
		"line", line)
}

// jscpd:ignore-start

// lineWriter passes every non-empty line written to it to fn without its end; a line
// feed and a carriage return both end a line. It is the lineWriter of pkg/rsync.
type lineWriter struct {
	fn  func(line string)
	buf []byte
}

// Write passes the complete lines of p, the rest waits for the next write or flush.
func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexAny(w.buf, "\r\n")
		if i < 0 {
			break
		}
		if i > 0 {
			w.fn(string(w.buf[:i]))
		}
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

// flush passes the rest without a line end as the last line.
func (w *lineWriter) flush() {
	if len(w.buf) > 0 {
		w.fn(string(w.buf))
		w.buf = nil
	}
}

// jscpd:ignore-end
