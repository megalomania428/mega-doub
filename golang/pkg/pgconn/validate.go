// cspell:ignore pgconn pgx psql sslmode

// Package pgconn is documented in pgconn.go.
package pgconn

import (
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Allowed values of sslmode, run_on and client in the order of the messages.
var (
	sslModes = []string{"disable", "allow", "prefer", "require", "verify-ca", "verify-full"}
	runOns   = []string{RunOnTarget, RunOnLocal}
	clients  = []string{ClientPsql, ClientPgx}
)

// Validate checks the fields in the order of the schema, one problem per path. The paths
// are the keys of the fields and the messages leave out the values. config.Validate
// checks the syntax of password with every secret reference.
func (c Config) Validate() []config.Problem {
	var problems []config.Problem
	add := func(path, msg string) {
		problems = append(problems, config.Problem{Path: path, Message: msg})
	}
	if c.BinDir != nil && !filepath.IsAbs(*c.BinDir) {
		add("bin_dir", "must be an absolute path")
	}
	if c.Host != nil && !validHost(*c.Host) {
		add("host", "must be an absolute path or a host name without spaces")
	}
	if c.Port != nil && (*c.Port < 1 || *c.Port > 65535) {
		add("port", "must be from 1 to 65535")
	}
	if c.SSLMode != nil && !slices.Contains(sslModes, *c.SSLMode) {
		add("sslmode", oneOf(sslModes))
	}
	if c.RunOn != nil && !slices.Contains(runOns, *c.RunOn) {
		add("run_on", oneOf(runOns))
	}
	if c.RunAs != nil {
		if err := transport.CheckUser(*c.RunAs); err != nil {
			add("run_as", err.Error())
		} else if c.RunOn != nil && *c.RunOn == RunOnLocal {
			add("run_as", "is not allowed with run_on: local")
		}
	}
	if c.Client != nil && !slices.Contains(clients, *c.Client) {
		add("client", oneOf(clients))
	}
	return problems
}

// Warnings reports that the client pgx with run_as and without password cannot log in
// by peer, while the programs can. config.Validate shows it as a configuration warning.
func (c Config) Warnings() []config.Problem {
	if *c.Effective().Client == ClientPgx && c.RunAs != nil && c.Password == "" {
		return []config.Problem{{Path: "client",
			Message: "pgx cannot use peer authentication of run_as without password"}}
	}
	return nil
}

// validHost tells whether host is an absolute path, the directory of the socket, or a
// host name: not empty and without spaces.
func validHost(host string) bool {
	if filepath.IsAbs(host) {
		return true
	}
	return host != "" && !strings.ContainsFunc(host, unicode.IsSpace)
}

// oneOf returns the message for a value out of values.
func oneOf(values []string) string {
	return "must be one of " + strings.Join(values, ", ")
}
