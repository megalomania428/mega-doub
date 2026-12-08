// cspell:ignore Fhjn pgconn pgdump Zdhp

// Package pgdump is documented in pgdump.go.
package pgdump

import (
	"slices"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
)

// formats are the values of format.
var formats = []string{formatPlain, formatCustom, formatTar}

// argOptions are the tables of the options of pg_dump 17 and 18 for the check of args.
// The forbidden ones are those that mega-doub sets: the file, the format, the jobs, the
// compression, the connection and the password prompt, and also help and version.
var argOptions = dump.Options{
	ShortWithArg:   "deEfFhjnNpStTUZ",
	ForbiddenShort: "fFjZdhpUwW?V",
	LongWithArg: []string{"dbname", "extension", "encoding", "file", "format", "host",
		"jobs", "schema", "exclude-schema", "port", "superuser", "table", "exclude-table",
		"username", "compress", "exclude-table-data", "extra-float-digits",
		"lock-wait-timeout", "role", "section", "snapshot", "rows-per-insert",
		"include-foreign-data", "table-and-children", "exclude-table-and-children",
		"exclude-table-data-and-children", "sync-method", "filter", "exclude-extension",
		"restrict-key"},
	ForbiddenLong: []string{"file", "format", "jobs", "compress", "dbname", "host", "port",
		"username", "no-password", "password", "help", "version"},
}

// Validate checks the connection fields and then the fields of the source in the order
// of the schema, one problem per path.
func (c Config) Validate() []config.Problem {
	problems := c.Config.Validate()
	if c.RunOn != nil && *c.RunOn == pgconn.RunOnLocal {
		problems = append(problems,
			config.Problem{Path: "run_on", Message: "local is not supported yet"})
	}
	problems = append(problems,
		dump.CheckPatterns(dump.Patterns{Key: keyInclude, Values: c.DatabasesInclude})...)
	problems = append(problems,
		dump.CheckPatterns(dump.Patterns{Key: keyExclude, Values: c.DatabasesExclude})...)
	if c.Parallel != nil && *c.Parallel < 1 {
		problems = append(problems,
			config.Problem{Path: "parallel", Message: "must be at least 1"})
	}
	if c.Format != nil && !slices.Contains(formats, *c.Format) {
		problems = append(problems,
			config.Problem{Path: "format", Message: "must be one of plain, custom, tar"})
	}
	return append(problems, dump.CheckArgs("args", c.Args, argOptions)...)
}
