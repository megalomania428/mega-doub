// cspell:ignore dbname dumpall Efhlp fdlhp pgconn pgdumpall tablespaces Vgrt

// Package pgdumpall is documented in pgdumpall.go.
package pgdumpall

import (
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/dump"
)

// argOptions are the tables of the options of pg_dumpall 17 and 18 for the check of
// args. The forbidden ones are those that mega-doub sets, the connection, help and
// version, and those that leave the databases out of the dump: -g, -r and -t.
var argOptions = dump.Options{
	ShortWithArg:   "dEfhlpSU",
	ForbiddenShort: "fdlhpUwW?Vgrt",
	LongWithArg: []string{"database", "dbname", "encoding", "exclude-database",
		"extra-float-digits", "file", "filter", "host", "lock-wait-timeout", "port",
		"restrict-key", "role", "rows-per-insert", "superuser", "username"},
	ForbiddenLong: []string{"file", "dbname", "database", "host", "port", "username",
		"no-password", "password", "help", "version", "globals-only", "roles-only",
		"tablespaces-only"},
}

// Validate checks the connection fields and then args, one problem per path.
func (c Config) Validate() []config.Problem {
	problems := c.Config.Validate()
	return append(problems, dump.CheckArgs("args", c.Args, argOptions)...)
}
