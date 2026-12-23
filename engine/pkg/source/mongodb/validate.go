// cspell:ignore mongoconn oplog

// Package mongodb is documented in mongodb.go.
package mongodb

import (
	"strings"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/dump"
)

// The problems of the fields of the source.
const (
	msgFormat     = "must be one of bson, json"
	msgAtLeastOne = "must be at least 1"
	msgPositive   = "must be positive"
	// msgOplogSelection starts the problem of oplog true with a selection: mongodump
	// dumps the oplog only with the whole server.
	msgOplogSelection = "true dumps the whole server and allows no "
)

// Validate checks the connection fields and then those of the source in the order of
// the schema, one problem per path. format json with archive or oplog is a problem, see
// jsonProblems; so is oplog true with a list of the selection, which it names.
func (c Config) Validate() []config.Problem {
	problems := c.Config.Validate()
	lists := []dump.Patterns{
		{Key: keyDatabasesInclude, Values: c.DatabasesInclude},
		{Key: keyDatabasesExclude, Values: c.DatabasesExclude},
		{Key: keyCollectionsInclude, Values: c.CollectionsInclude},
		{Key: keyCollectionsExclude, Values: c.CollectionsExclude},
	}
	for _, p := range lists {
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
	if c.Oplog != nil && *c.Oplog {
		var keys []string
		for _, p := range lists {
			if len(p.Values) > 0 {
				keys = append(keys, p.Key)
			}
		}
		if len(keys) > 0 {
			problems = append(problems, config.Problem{Path: "oplog",
				Message: msgOplogSelection + strings.Join(keys, ", ")})
		}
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
