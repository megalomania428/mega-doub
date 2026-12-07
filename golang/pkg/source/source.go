// Package source holds the contracts of data sources and the registry of their
// builders. The implementations live in source/<type>.
package source

import (
	"context"
	"time"
)

// Kinds of artifacts; a source may report other strings too.
const (
	KindTree    = "tree"
	KindSQL     = "sql"
	KindArchive = "archive"
	KindStream  = "stream"
	KindObject  = "object"
)

// Source produces data in its directory of the copy.
type Source interface {
	// ID identifies the source in logs and in the layout of the copy directory.
	ID() string
	// Run writes the data under dst, the existing directory
	// <copy_dir>/<target>/<source>, and reports what it produced.
	Run(ctx context.Context, rt *Runtime, dst string) (*Report, error)
}

// Artifact is one file or directory produced by a Source.
type Artifact struct {
	Path  string // absolute path inside dst
	Kind  string // KindTree, KindSQL, KindArchive, KindStream, KindObject or another
	Bytes int64
}

// Report is the outcome of one Source run.
type Report struct {
	Artifacts []Artifact
	Bytes     int64
	Files     int64
	// Warnings are texts for the log; they never hold secrets.
	Warnings []string
	// SkippedItems are the items that the source skipped on purpose, for example by a
	// filter. A skipped item is not a skipped source: that is SkipError.
	SkippedItems []SkippedItem
	Duration     time.Duration
}

// SkippedItem is an item that a source skipped on purpose.
type SkippedItem struct {
	Name   string // the item, for example a database
	Reason string // why the item was skipped: a text for the log without secrets
}

// SkipError tells that the source was skipped on purpose; the skip is not a failure.
type SkipError struct {
	Reason string
}

// Error returns "skipped: <reason>", or "skipped" for an empty reason.
func (e *SkipError) Error() string {
	if e.Reason == "" {
		return "skipped"
	}
	return "skipped: " + e.Reason
}
