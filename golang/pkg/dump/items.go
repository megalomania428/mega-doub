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
	"strings"
	"sync"
	"time"

	"github.com/megalomania428/mega-doub/pkg/source"
)

// maxNames is the number of the names of the failed items in the error of RunItems.
const maxNames = 3

// ErrNoItems is the error of RunItems when no item is selected.
var ErrNoItems = errors.New("no items selected")

// Work produces the artifacts of one item and reports all of them with the paths of
// Path: the cleanup removes the other artifacts of an item that succeeded. The context
// of RunItems is passed on: its cancellation reaches the items that have started.
type Work func(ctx context.Context, item string) ([]source.Artifact, error)

// ItemsOption is an option of RunItems.
type ItemsOption func(*itemsOptions)

// itemsOptions are the settings of RunItems.
type itemsOptions struct {
	filter   *Filter
	forms    []Form
	parallel int
	log      *slog.Logger
}

// WithFilter selects the items by f; without it every item is selected.
func WithFilter(f *Filter) ItemsOption {
	return func(o *itemsOptions) { o.filter = f }
}

// WithForms sets the forms of the artifacts that the cleanup recognizes in the directory;
// without them RunItems removes nothing.
func WithForms(forms ...Form) ItemsOption {
	return func(o *itemsOptions) { o.forms = append(o.forms, forms...) }
}

// WithParallel sets the number of the items that work runs for at once, 1 by default.
func WithParallel(n int) ItemsOption {
	return func(o *itemsOptions) { o.parallel = n }
}

// WithLogger sets the logger of the records of the items, such as the one of
// source.Runtime with the fields target and source; nil discards the records.
func WithLogger(l *slog.Logger) ItemsOption {
	return func(o *itemsOptions) { o.log = l }
}

// itemResult is the outcome of work for one selected item.
type itemResult struct {
	started   bool
	artifacts []source.Artifact
	err       error
	// interrupted is the decision of runItem that err comes from the cancellation of the
	// loop; such an item has no failed record and is not counted as failed.
	interrupted bool
}

// RunItems selects the items and calls work for each selected one in at most parallel
// goroutines, which take the items in the order of items. dir is absolute.
//
// An item does not start when the cancellation of ctx is noticed before work is called;
// a call that begins at the moment of the cancellation gets the canceled ctx. An error of
// an item does not stop the others.
//
// The report holds the artifacts and the bytes of the items that succeeded and the
// skipped items; it comes also with an error.
//
// If no item is selected, because items is empty or the filter skips all, the error is
// ErrNoItems and work is not called.
//
// If two selected items get one file name from the forms of WithForms, the error names
// both and the file, and work is not called.
//
// An item whose name cannot be encoded by FileName fails without a call of work.
//
// Failed items give an error with their number and the first names. A cancellation, also
// one that comes at the end of the cleanup, gives an error that wraps the error of ctx.
//
// Only a run without the cancellation is followed by the cleanup of dir: see clean.
func RunItems(ctx context.Context, dir string, items []string, work Work,
	opts ...ItemsOption) (*source.Report, error) {
	o := itemsOptions{parallel: 1}
	for _, opt := range opts {
		opt(&o)
	}
	if o.parallel < 1 {
		return nil, fmt.Errorf("parallel is %d, it must be at least 1", o.parallel)
	}
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("directory %q is not absolute", dir)
	}
	dir = filepath.Clean(dir)
	if item, ok := repeated(items); ok {
		return nil, fmt.Errorf("item %q is repeated", item)
	}
	if o.log == nil {
		o.log = slog.New(slog.DiscardHandler)
	}
	selected := items
	report := &source.Report{}
	if o.filter != nil {
		selected, report.SkippedItems = o.filter.Select(items)
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	if len(selected) == 0 {
		return report, ErrNoItems
	}
	if err := sharedName(selected, o.forms); err != nil {
		return report, err
	}
	results := runAll(ctx, selected, work, &o)
	var failed []string
	done := make(map[string][]source.Artifact)
	for i, r := range results {
		switch {
		case !r.started:
		case r.err != nil:
			if !r.interrupted {
				failed = append(failed, selected[i])
			}
		default:
			done[selected[i]] = r.artifacts
			report.Artifacts = append(report.Artifacts, r.artifacts...)
		}
	}
	for _, a := range report.Artifacts {
		report.Bytes += a.Bytes
		if info, err := os.Lstat(a.Path); err == nil && info.Mode().IsRegular() {
			report.Files++
		}
	}
	var errs []error
	if len(failed) > 0 {
		names := failed[:min(len(failed), maxNames)]
		errs = append(errs, fmt.Errorf("%d items failed: %s", len(failed),
			strings.Join(names, ", ")))
	}
	if err := ctx.Err(); err != nil {
		return report, errors.Join(append(errs, err)...)
	}
	err := clean(ctx, dir, selected, done, report, &o)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		errs = append(errs, err)
	}
	return report, errors.Join(errs...)
}

// sharedName returns an error when two items get the same file name from the forms.
// An item whose name cannot be encoded is left to fail in work.
func sharedName(items []string, forms []Form) error {
	owners := make(map[string]string)
	for _, item := range items {
		name, err := FileName(item)
		if err != nil {
			continue
		}
		for _, f := range forms {
			file := name + f.Suffix
			if owner, ok := owners[file]; ok && owner != item {
				return fmt.Errorf("items %q and %q share the name %q", owner, item, file)
			}
			owners[file] = item
		}
	}
	return nil
}

// repeated returns an item that items hold more than once.
func repeated(items []string) (string, bool) {
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if seen[item] {
			return item, true
		}
		seen[item] = true
	}
	return "", false
}

// runAll calls work for the items in at most o.parallel goroutines and waits for them.
// An item that has not started by the cancellation of ctx does not start.
func runAll(
	ctx context.Context, items []string, work Work, o *itemsOptions,
) []itemResult {
	results := make([]itemResult, len(items))
	slots := make(chan struct{}, o.parallel)
	var wg sync.WaitGroup
	for i, item := range items {
		if !acquire(ctx, slots) {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			results[i] = runItem(ctx, item, work, o.log)
		})
	}
	wg.Wait()
	return results
}

// acquire takes a slot of slots and tells whether it did; it takes none after the
// cancellation of ctx, even when a slot is free.
func acquire(ctx context.Context, slots chan struct{}) bool {
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	if ctx.Err() != nil {
		<-slots
		return false
	}
	return true
}

// runItem calls work for the item and writes its record. A failure from the cancellation
// of ctx writes none, as the runner reports the interruption; this decision is made
// once and kept in the result.
func runItem(ctx context.Context, item string, work Work, log *slog.Logger) itemResult {
	if ctx.Err() != nil {
		// The cancellation came before the goroutine ran: the item does not start.
		return itemResult{}
	}
	if _, err := FileName(item); err != nil {
		log.Error("source item failed", "item", item, "error", err.Error())
		return itemResult{started: true, err: err}
	}
	start := time.Now()
	artifacts, err := work(ctx, item)
	if err != nil {
		stopped := interrupted(ctx, err)
		if !stopped {
			log.Error("source item failed", "item", item, "error", err.Error())
		}
		return itemResult{started: true, err: err, interrupted: stopped}
	}
	var bytes int64
	for _, a := range artifacts {
		bytes += a.Bytes
	}
	log.Info("source item completed", "item", item, "bytes", bytes,
		"duration_ms", time.Since(start).Milliseconds())
	return itemResult{started: true, artifacts: artifacts}
}

// interrupted tells whether err comes from the cancellation of ctx.
func interrupted(ctx context.Context, err error) bool {
	return ctx.Err() != nil &&
		(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
}

// clean removes from dir the artifacts of the items out of selected, removed or skipped,
// and the artifacts of the items that succeeded in done other than theirs. The artifacts
// of the failed items stay. A failure to remove is a warning of the report; the
// cancellation of ctx stops the cleanup and is its error.
func clean(ctx context.Context, dir string, selected []string,
	done map[string][]source.Artifact, report *source.Report, o *itemsOptions) error {
	if len(o.forms) == 0 {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		report.Warnings = append(report.Warnings, "cleanup: "+err.Error())
		return nil
	}
	current := make(map[string]bool, len(selected))
	for _, item := range selected {
		current[item] = true
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		path := filepath.Join(dir, e.Name())
		item, ok := stale(path, e, o.forms, current, done)
		if !ok {
			continue
		}
		if err := removeEntry(path, e); err != nil {
			report.Warnings = append(report.Warnings, "cleanup: "+err.Error())
			continue
		}
		o.log.Info("source item removed", "item", item, "path", path)
	}
	return nil
}

// stale returns the item of the entry at path when the entry is an artifact to remove.
// The entry must decode to an item in a form of its type, and no such item may keep it.
// Names with a leading underscore or dot and the names of parts are never artifacts.
func stale(path string, e fs.DirEntry, forms []Form, current map[string]bool,
	done map[string][]source.Artifact) (string, bool) {
	name := e.Name()
	if strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") ||
		hasSuffixFold(name, partSuffix) {
		return "", false
	}
	file, dir := entryForms(path, e)
	found := ""
	for _, f := range forms {
		if (f.Dir && !dir) || (!f.Dir && !file) || !strings.HasSuffix(name, f.Suffix) {
			continue
		}
		item, ok := ItemName(strings.TrimSuffix(name, f.Suffix))
		if !ok {
			continue
		}
		if kept(item, path, current, done) {
			return "", false
		}
		found = item
	}
	return found, found != ""
}

// kept tells whether the item keeps its artifact at path: a selected item that failed
// keeps all its artifacts, one that succeeded keeps only those it reported.
func kept(item, path string, current map[string]bool,
	done map[string][]source.Artifact) bool {
	if !current[item] {
		return false
	}
	artifacts, ok := done[item]
	if !ok {
		return true
	}
	return slices.ContainsFunc(artifacts, func(a source.Artifact) bool {
		return filepath.Clean(a.Path) == path
	})
}

// entryForms tells whether the entry at path may be an artifact of a file form and of a
// directory form. A symbolic link counts by its target: a regular file is a file form
// and a directory is a directory form, other targets such as a FIFO are not artifacts.
// A broken link counts as both; a link whose target cannot be checked for another reason
// is not an artifact.
func entryForms(path string, e fs.DirEntry) (file, dir bool) {
	switch t := e.Type(); {
	case t.IsDir():
		return false, true
	case t.IsRegular():
		return true, false
	case t&fs.ModeSymlink != 0:
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return true, true
		}
		if err != nil {
			return false, false
		}
		return info.Mode().IsRegular(), info.IsDir()
	}
	return false, false
}

// removeEntry removes the entry at path: a directory with its tree, a symbolic link
// itself and not its target.
func removeEntry(path string, e fs.DirEntry) error {
	if e.IsDir() {
		return removeAll(path)
	}
	return os.Remove(path)
}
