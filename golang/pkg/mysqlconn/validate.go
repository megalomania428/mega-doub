// cspell:ignore mysqlconn

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import (
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Allowed values of run_on and client in the order of the messages.
var (
	runOns  = []string{RunOnTarget, RunOnLocal}
	clients = []string{ClientMysql, ClientDriver}
)

// Messages of Validate and Warnings.
const (
	msgAbsolute  = "must be an absolute path"
	msgHost      = "must be an absolute path or a host name without spaces"
	msgPort      = "must be from 1 to 65535"
	msgLineBreak = "must not hold a line break or NUL"
	msgLocal     = "is not allowed with run_on: local"
	msgDriver    = "driver client does not read defaults_file"
	msgRunAs     = "driver client cannot use run_as without password"
)

// lineBreaks are the characters that cannot go into a line of an option file.
const lineBreaks = "\n\r\x00"

// Validate checks the fields in the order of the schema and reports the first broken
// rule of each field. The messages leave out the values, which may be secret.
func (c Config) Validate() []config.Problem {
	var problems []config.Problem
	// config.Validate checks the syntax of password with every secret reference.
	for _, field := range []struct{ path, msg string }{
		{"bin_dir", absolute(c.BinDir)},
		{"host", checkHost(c.Host)},
		{"port", checkPort(c.Port)},
		{"defaults_file", checkDefaultsFile(c.DefaultsFile)},
		{"run_on", member(c.RunOn, runOns)},
		{"run_as", c.checkRunAs()},
		{"client", member(c.Client, clients)},
	} {
		if field.msg != "" {
			problems = append(problems,
				config.Problem{Path: field.path, Message: field.msg})
		}
	}
	return problems
}

// Warnings reports what the client driver cannot use, while the programs can: it does
// not read defaults_file, and without password it cannot log in as run_as does, by
// auth_socket or ~/.my.cnf of the user. An outer type with its own Warnings appends
// these: its method hides them.
func (c Config) Warnings() []config.Problem {
	if *c.Effective().Client != ClientDriver {
		return nil
	}
	var problems []config.Problem
	if c.DefaultsFile != nil && *c.DefaultsFile != "" {
		problems = append(problems,
			config.Problem{Path: "defaults_file", Message: msgDriver})
	}
	if c.RunAs != nil && c.Password == "" {
		problems = append(problems, config.Problem{Path: "client", Message: msgRunAs})
	}
	return problems
}

// absolute returns the message for a set path that is not absolute, or "".
func absolute(p *string) string {
	if p != nil && !filepath.IsAbs(*p) {
		return msgAbsolute
	}
	return ""
}

// checkHost returns the message for a set host that is empty or holds a space, or "".
// A space is any character for which unicode.IsSpace is true, in a path as well.
func checkHost(p *string) string {
	if p != nil && (*p == "" || strings.ContainsFunc(*p, unicode.IsSpace)) {
		return msgHost
	}
	return ""
}

// checkPort returns the message for a set port out of 1–65535, or "".
func checkPort(p *int) string {
	if p != nil && (*p < 1 || *p > 65535) {
		return msgPort
	}
	return ""
}

// checkDefaultsFile returns the message for a set defaults_file that is not absolute or
// holds a line break or NUL, or "": the wrapper of the password puts the path into a line
// of an option file.
func checkDefaultsFile(p *string) string {
	if msg := absolute(p); msg != "" {
		return msg
	}
	if p != nil && strings.ContainsAny(*p, lineBreaks) {
		return msgLineBreak
	}
	return ""
}

// checkRunAs returns the message of transport.CheckUser for a set run_as, or the message
// for run_as with run_on: local, or "".
func (c Config) checkRunAs() string {
	if c.RunAs == nil {
		return ""
	}
	if err := transport.CheckUser(*c.RunAs); err != nil {
		return err.Error()
	}
	if c.RunOn != nil && *c.RunOn == RunOnLocal {
		return msgLocal
	}
	return ""
}

// member returns the message for a set value out of values, or "".
func member(p *string, values []string) string {
	if p == nil || slices.Contains(values, *p) {
		return ""
	}
	return "must be one of " + strings.Join(values, ", ")
}
