// cspell:ignore mongoconn mongodump oplog

// Package mongodb is documented in mongodb.go.
package mongodb

import (
	"strings"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// reasonNoCollections is the reason of a skipped database without a selected collection.
const reasonNoCollections = "no collections selected"

// Types of the entries of listCollections that the checks of the dump know; any other
// type is checked as a collection.
const (
	typeView       = "view"
	typeTimeseries = "timeseries"
)

// plan is what the source dumps of one database.
type plan struct {
	// excluded are the collections of the list that the filter skips: they go to
	// excludeCollection of mongodump.
	excluded []string
	// expected are the selected collections by name with their types: the checks of the
	// dump want their files.
	expected map[string]string
	// selected tells whether a collection that is not in the list, since it appeared
	// later, belongs to the selection: mongodump does not skip it and the filter selects
	// it.
	selected func(string) bool
	// err is the failure of the list of the collections: the database fails with it.
	err error
}

// toolSkips reports whether mongodump skips the collection by itself when it dumps the
// whole database: the rule of shouldSkipSystemNamespace (mongo-tools 100.20.1). The
// source neither filters nor expects such a collection.
func toolSkips(database, collection string) bool {
	// system.js stays; system.views and system.buckets.* go with their views and time
	// series.
	switch database {
	case "admin":
		if collection == "system.keys" {
			return true
		}
	case "config":
		return false
	default:
		if collection == "system.js" {
			return false
		}
		if strings.HasPrefix(collection, "system.") {
			return true
		}
	}
	return strings.Contains(collection, "$") && !strings.Contains(collection, ".oplog.$")
}

// selectCollections makes the plan of the database from its list: the collections that
// mongodump skips by itself are left out, the others go through the filter. The
// skipped ones are the items <database>.<collection>.
func selectCollections(f *dump.Filter, database string, list []mongoconn.Collection) (
	plan, []source.SkippedItem) {
	types := make(map[string]string, len(list))
	names := make([]string, 0, len(list))
	for _, c := range list {
		if toolSkips(database, c.Name) {
			continue
		}
		if _, ok := types[c.Name]; ok {
			continue
		}
		types[c.Name] = c.Type
		names = append(names, c.Name)
	}
	selected, skipped := f.Select(names)
	p := plan{expected: make(map[string]string, len(selected)),
		selected: func(name string) bool {
			if toolSkips(database, name) {
				return false
			}
			chosen, _ := f.Select([]string{name})
			return len(chosen) == 1
		}}
	for _, name := range selected {
		p.expected[name] = types[name]
	}
	items := make([]source.SkippedItem, 0, len(skipped))
	for _, sk := range skipped {
		p.excluded = append(p.excluded, sk.Name)
		items = append(items,
			source.SkippedItem{Name: database + "." + sk.Name, Reason: sk.Reason})
	}
	return p, items
}
