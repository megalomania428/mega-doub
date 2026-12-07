// cspell:ignore pgconn dbname libpq passfile sslmode PGPASSWORD

// Package pgconn is documented in pgconn.go.
package pgconn

import (
	"strconv"
	"strings"
)

// connEscaper escapes a backslash and a single quote of a value in single quotes.
var connEscaper = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

// ConnString returns the connection string of libpq for a program in a pipe: host and
// port always, user and sslmode when the keys are set, dbname with the name of
// WithDatabase, passfile of WithPassfile and application_name. Host and port are those
// of WithAddress or the effective fields. Every value is in single quotes with a
// backslash and a single quote escaped by a backslash. The program in the pipe inherits
// the environment of the side that runs it, and mega-doub adds nothing to it. The
// password is never in the string: the caller creates the passfile, but a password from
// the inherited environment, for example PGPASSWORD, is used by libpq instead of it.
func (c Config) ConnString(opts ...Option) (string, error) {
	o := newOptions(opts)
	if o.passfile == "" {
		return "", errNoPassfile
	}
	host, port := c.address(o)
	pairs := []string{param("host", host), param("port", strconv.Itoa(port))}
	if c.User != nil {
		pairs = append(pairs, param("user", *c.User))
	}
	if c.SSLMode != nil {
		pairs = append(pairs, param("sslmode", *c.SSLMode))
	}
	if o.database != "" {
		pairs = append(pairs, param("dbname", o.database))
	}
	pairs = append(pairs, param("passfile", o.passfile),
		param("application_name", AppName))
	return strings.Join(pairs, " "), nil
}

// param returns the pair key='value' with the value escaped.
func param(key, value string) string {
	return key + "='" + connEscaper.Replace(value) + "'"
}
