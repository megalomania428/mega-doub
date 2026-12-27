// Package dump is documented in dump.go.
package dump

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/megalomania428/mega-doub/pkg/source"
)

// Names of the item of the accounts of a server and of its file in the directory of the
// source: the leading underscore is never the start of a file name of an item, and the
// cleanup of RunItems leaves such names alone.
const (
	GlobalsItem = "_globals"
	globalsFile = GlobalsItem + ".sql"
)

// Globals is the item _globals of a source that dumps databases: what the server keeps
// outside of them, such as the accounts, in one file next to the databases.
type Globals struct {
	// On dumps the item; off removes what a previous run left of its file.
	On bool
	// Dump writes the file of the item and returns its artifact.
	Dump func(ctx context.Context, file string) (source.Artifact, error)
	// Remove removes one path of the file with On off; nil is os.Remove.
	Remove func(path string) error
}

// GlobalsResult is the outcome of Globals.Run for the report of the source.
type GlobalsResult struct {
	art      *source.Artifact // the artifact of a successful dump
	err      error            // the failure of the dump, not one from the cancellation
	warnings []string         // failed removals with On off
}

// Run dumps the item into dst/_globals.sql and logs the result as RunItems does, or with
// On off removes the old file. A failure from the cancellation of ctx is neither logged
// nor kept: RunItems returns it.
func (g Globals) Run(ctx context.Context, log *slog.Logger, dst string) GlobalsResult {
	file := filepath.Join(dst, globalsFile)
	if !g.On {
		return GlobalsResult{warnings: RemoveGlobals(ctx, log, file, g.Remove)}
	}
	start := time.Now()
	art, err := g.Dump(ctx, file)
	switch {
	case err == nil:
		log.Info("source item completed", "item", GlobalsItem, "bytes", art.Bytes,
			"duration_ms", time.Since(start).Milliseconds())
		return GlobalsResult{art: &art}
	case interrupted(ctx, err):
		return GlobalsResult{}
	}
	log.Error("source item failed", "item", GlobalsItem, "error", err.Error())
	return GlobalsResult{err: err}
}

// Add puts the outcome first into the report and the error of RunItems, as _globals
// runs before the databases; a nil report becomes an empty one.
func (r GlobalsResult) Add(report *source.Report, err error) (*source.Report, error) {
	if report == nil {
		report = &source.Report{}
	}
	if r.art != nil {
		report.Artifacts = slices.Concat([]source.Artifact{*r.art}, report.Artifacts)
		report.Bytes += r.art.Bytes
		report.Files++
	}
	report.Warnings = slices.Concat(r.warnings, report.Warnings)
	if r.err != nil {
		err = errors.Join(fmt.Errorf("%s: %w", GlobalsItem, r.err), err)
	}
	return report, err
}

// RemoveGlobals removes file and its part with remove, nil for os.Remove. ctx is checked
// before each removal, as a slow storage may take long for one. A missing file is no
// error, another failure is a warning.
func RemoveGlobals(ctx context.Context, log *slog.Logger, file string,
	remove func(path string) error) []string {
	if remove == nil {
		remove = os.Remove
	}
	var warnings []string
	for _, path := range []string{file + partSuffix, file} {
		if ctx.Err() != nil {
			break
		}
		err := remove(path)
		switch {
		case err == nil:
			if path == file {
				log.Info("source item removed", "item", GlobalsItem, "path", path)
			}
		case !errors.Is(err, fs.ErrNotExist):
			warnings = append(warnings, fmt.Sprintf("remove %s: %v", path, err))
		}
	}
	return warnings
}
