// cspell:ignore mongoconn oplog

// Package mongodb is documented in mongodb.go.
package mongodb

import (
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/dump"
)

// The problems of the fields of the source.
const (
	msgFormat       = "must be one of bson, json"
	msgNotSupported = " is not supported yet"
	msgAtLeastOne   = "must be at least 1"
	msgPositive     = "must be positive"
)

// Validate checks the connection fields and then the fields of the source in the order
// of the schema, one problem per path. archive true and oplog true are problems until
// the source supports them; format json with either of them is a problem, see
// jsonProblems.
func (c Config) Validate() []config.Problem {
	problems := c.Config.Validate()
	for _, p := range []dump.Patterns{
		{Key: keyDatabasesInclude, Values: c.DatabasesInclude},
		{Key: keyDatabasesExclude, Values: c.DatabasesExclude},
		{Key: keyCollectionsInclude, Values: c.CollectionsInclude},
		{Key: keyCollectionsExclude, Values: c.CollectionsExclude},
	} {
		problems = append(problems, dump.CheckPatterns(p)...)
	}
	if c.Format != nil {
		switch *c.Format {
		case formatBSON:
		case formatJSON:
			problems = append(problems, jsonProblems(c.Archive, c.Oplog)...)
		default:
			problems = append(problems, config.Problem{Path: "format", Message: msgFormat})
		}
	}
	if c.Archive != nil && *c.Archive {
		problems = append(problems,
			config.Problem{Path: "archive", Message: "true" + msgNotSupported})
	}
	if c.Oplog != nil && *c.Oplog {
		problems = append(problems,
			config.Problem{Path: "oplog", Message: "true" + msgNotSupported})
	}
	if c.ParallelCollections != nil && *c.ParallelCollections < 1 {
		problems = append(problems,
			config.Problem{Path: "parallel_collections", Message: msgAtLeastOne})
	}
	if c.Timeout != nil && *c.Timeout <= 0 {
		problems = append(problems, config.Problem{Path: "timeout", Message: msgPositive})
	}
	return problems
}
