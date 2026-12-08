// cspell:ignore basebackup Firt pgbasebackup pgconn pgdata Sdhps tablespace waldir Zdhp

// Package pgbasebackup is documented in pgbasebackup.go.
package pgbasebackup

import (
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
)

// argOptions are the tables of the options of pg_basebackup 17 and 18 for the check of
// args. The forbidden ones are those that mega-doub sets, compression, connection, help
// and version, and those that silently change the copy: --no-manifest drops
// backup_manifest, -R makes the restored server a standby.
var argOptions = dump.Options{
	ShortWithArg:   "DFirtTXZclSdhpsU",
	ForbiddenShort: "DFXcTzZdhpUwW?VR",
	LongWithArg: []string{"pgdata", "format", "incremental", "max-rate", "target",
		"tablespace-mapping", "waldir", "wal-method", "compress", "checkpoint", "label",
		"slot", "manifest-checksums", "sync-method", "dbname", "host", "port",
		"status-interval", "username"},
	ForbiddenLong: []string{"pgdata", "format", "wal-method", "checkpoint",
		"tablespace-mapping", "gzip", "compress", "dbname", "host", "port", "username",
		"no-password", "password", "help", "version", "no-manifest",
		"write-recovery-conf"},
}

// Validate checks the connection fields and then the fields of the source in the order
// of the schema, one problem per path. wal_method takes stream only with run_on: local:
// with run_on: target the copy goes to stdout, where -X stream is impossible.
func (c Config) Validate() []config.Problem {
	problems := c.Config.Validate()
	local := c.RunOn != nil && *c.RunOn == pgconn.RunOnLocal
	if c.WalMethod != nil {
		switch m := *c.WalMethod; {
		case m == walFetch || m == walNone || (local && m == walStream):
		case local:
			problems = append(problems, config.Problem{Path: "wal_method",
				Message: "must be one of stream, fetch, none"})
		case m == walStream:
			problems = append(problems, config.Problem{Path: "wal_method",
				Message: "stream is not supported with run_on: target"})
		default:
			problems = append(problems, config.Problem{Path: "wal_method",
				Message: "must be one of fetch, none"})
		}
	}
	if c.Checkpoint != nil && *c.Checkpoint != checkpointFast &&
		*c.Checkpoint != checkpointSpread {
		problems = append(problems, config.Problem{Path: "checkpoint",
			Message: "must be one of fast, spread"})
	}
	return append(problems, dump.CheckArgs("args", c.Args, argOptions)...)
}
