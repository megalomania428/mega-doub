// cspell:ignore actx fdst fsrc iofs rclonefilter rclonesync rclonex rcloneremote

// Package rclone is documented in rclone.go.
package rclone

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	ci "github.com/megalomania428/go-lib-ci"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/filter"
	rclonesync "github.com/rclone/rclone/fs/sync"

	"github.com/megalomania428/mega-doub/engine/pkg/rclonefilter"
	"github.com/megalomania428/mega-doub/engine/pkg/rcloneremote"
	"github.com/megalomania428/mega-doub/engine/pkg/rclonex"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/mask"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// The records of a run of the source.
const (
	msgAttemptFailed   = "rclone attempt failed"
	msgCompleted       = "rclone completed"
	msgTokenSaved      = "rclone token saved"
	msgTokenSaveFailed = "rclone token save failed"
	msgWarning         = "rclone warning"
)

// The fields of the records; the counters are named as in the record rclone stats.
const (
	keyTransferredFiles = "transferred_files"
	keyTransferredBytes = "transferred_bytes"
	keyChecks           = "checks"
	keyDeletes          = "deletes"
	keyErrors           = "errors"
	keyDuration         = "duration_ms"
	keyError            = "error"
	keyWarning          = "warning"
)

// partSuffix ends the names of the temporary files of rclone in the copy: rclonex sets
// partial_suffix to it.
const partSuffix = ".part"

var (
	errNoRuntime    = errors.New("rclone: the runtime is missing")
	errNoResolver   = errors.New("resolve secrets: the runtime has no secret resolver")
	errPathNotFound = errors.New("path not found")
	errPathEmpty    = errors.New("path is empty, the copy is kept")
	errOverlap      = errors.New("path overlaps the copy")
)

// build makes the source of a configuration that decode returned.
func build(cfg config.SourceConfig) (source.Source, error) {
	c, ok := cfg.(Config)
	if !ok {
		return nil, fmt.Errorf("rclone: unexpected configuration type %T", cfg)
	}
	return newSource(c), nil
}

// Source copies the path of a remote storage of rclone into the directory of the source.
type Source struct {
	id            string
	remote        Remote
	path          string
	syntax        rclonefilter.Syntax
	filters       []string
	deleteRemoved bool
	flags         map[string]string
}

// newSource applies the defaults to the configuration c.
func newSource(c Config) *Source {
	e := effective(c)
	return &Source{id: c.ID, remote: e.Remote, path: e.Path,
		syntax: rclonefilter.Syntax(e.FilterSyntax), filters: e.Filters,
		deleteRemoved: e.DeleteRemoved, flags: e.Flags}
}

// ID returns the identifier of the source.
func (s *Source) ID() string {
	return s.id
}

// Run copies the path of the remote storage into dst: a sync with delete_removed, a copy
// without it. The attempts go by global.retry; an empty root with files in dst fails the
// attempt and keeps the copy.
func (s *Source) Run(ctx context.Context, rt *source.Runtime, dst string) (
	report *source.Report, err error) {
	start := time.Now()
	if rt == nil {
		return nil, errNoRuntime
	}
	if err := s.checkOverlap(dst); err != nil {
		return nil, err
	}
	secrets, err := s.resolve(ctx, rt.Secrets)
	if err != nil {
		return nil, err
	}
	mainFlags, filterFlags, err := rclonefilter.SplitFlags(s.flags)
	if err != nil {
		return nil, err
	}
	f, err := rclonefilter.New(s.syntax, s.filters,
		rclonefilter.WithDeleteExcluded(s.deleteRemoved),
		rclonefilter.WithFlags(filterFlags))
	if err != nil {
		return nil, err
	}
	r := &runState{src: s, rt: rt, dst: filepath.Clean(dst), logger: rt.Logger(),
		secrets: secrets}
	// The outermost defer: a failed run logs the warnings that no report carries.
	defer func() {
		if err != nil {
			r.logWarnings()
		}
	}()
	first, err := r.newRemote()
	if err != nil {
		return nil, err
	}
	for _, w := range first.Warnings() {
		r.warn(w)
	}
	// A panic of rclone in this goroutine outside an attempt fails the run after the
	// session is closed.
	defer func() {
		if v := recover(); v != nil {
			report, err = nil, first.MaskError(panicError(v))
		}
	}()
	session, err := rclonex.Open(ctx, rclonex.WithSessionLogger(r.logger),
		rclonex.WithMasks(first.Masks()...), rclonex.WithFlags(mainFlags),
		rclonex.WithFilter(f))
	if err != nil {
		return nil, first.MaskError(err)
	}
	defer func() { _ = session.Close() }()
	r.session = session
	if r.fdst, err = fs.NewFs(session.Context(), r.dst); err != nil {
		return nil, fmt.Errorf("open the copy: %w", err)
	}
	if err = r.retry(ctx, first); err != nil {
		return nil, err
	}
	return r.report(ctx, start)
}

// checkOverlap fails a local path that holds dst or lies in it: rclone does not see
// two local Fs of different names as overlapping, and its sync would delete the
// original. A missing path is reported as path not found.
func (s *Source) checkOverlap(dst string) error {
	if s.remote.Type != "local" {
		return nil
	}
	if _, err := os.Stat(s.path); err != nil {
		return nil
	}
	for _, pair := range [][2]string{{s.path, dst}, {dst, s.path}} {
		found, err := lies(pair[0], pair[1])
		if err != nil {
			return fmt.Errorf("check the path overlap: %w", err)
		}
		if found {
			return errOverlap
		}
	}
	return nil
}

// nearest returns the real path of the deepest existing ancestor of path, the path itself
// included, and whether that is the path.
func nearest(path string) (string, bool, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false, err
	}
	for p := abs; ; p = filepath.Dir(p) {
		if _, err := os.Stat(p); err == nil {
			resolved, err := filepath.EvalSymlinks(p)
			return resolved, p == abs, err
		}
		if filepath.Dir(p) == p {
			return "", false, fmt.Errorf("no existing ancestor of %s", abs)
		}
	}
}

// lies reports whether path is dir or lies in it. The file system decides: the existing
// part of path or its ancestor must be the same file as dir, which covers links and the
// case of names. A missing dir holds nothing.
func lies(path, dir string) (bool, error) {
	realPath, _, err := nearest(path)
	if err != nil {
		return false, err
	}
	realDir, exact, err := nearest(dir)
	if err != nil || !exact {
		return false, err
	}
	dirInfo, err := os.Stat(realDir)
	if err != nil {
		return false, err
	}
	for p := realPath; ; p = filepath.Dir(p) {
		if info, err := os.Stat(p); err == nil && os.SameFile(info, dirInfo) {
			return true, nil
		}
		if filepath.Dir(p) == p {
			return false, nil
		}
	}
}

// resolve returns the values of the secrets of the remote storage by name; an error
// names the secret and never holds a value.
func (s *Source) resolve(ctx context.Context, resolver secret.Resolver) (
	map[string]string, error) {
	if len(s.remote.Secrets) > 0 && resolver == nil {
		return nil, errNoResolver
	}
	values := make(map[string]string, len(s.remote.Secrets))
	for _, name := range slices.Sorted(maps.Keys(s.remote.Secrets)) {
		v, err := resolver.Resolve(ctx, s.remote.Secrets[name])
		if err != nil {
			return nil, fmt.Errorf("resolve secret %s: %w", name, err)
		}
		values[name] = v.Reveal()
	}
	return values, nil
}

// runState is one Run of a source: its session and what its attempts left.
type runState struct {
	src      *Source
	rt       *source.Runtime
	dst      string
	logger   *slog.Logger
	secrets  map[string]string
	session  *rclonex.Session
	fdst     fs.Fs
	warnings []string
	logged   []string // the warnings that a record already carries
}

// attemptFailure is a failed attempt whose record waits for the decision of ci.Retry.
type attemptFailure struct {
	number int
	err    error
}

// newRemote returns the remote storage for one attempt. The token file is
// <state_dir>/rclone/<target>/<source>.token.json; an error has the values of the
// secrets masked.
func (r *runState) newRemote() (*rcloneremote.Remote, error) {
	opts := []rcloneremote.Option{rcloneremote.WithOptions(r.src.remote.Options),
		rcloneremote.WithSecrets(r.secrets)}
	if r.rt.StateDir != "" {
		path := filepath.Join(r.rt.StateDir, "rclone", r.rt.Target.Name,
			r.src.id+".token.json")
		opts = append(opts, rcloneremote.WithTokenFile(path))
	}
	storage, err := rcloneremote.New(r.src.remote.Type, opts...)
	if err != nil {
		values := slices.Collect(maps.Values(r.secrets))
		return nil, errors.New(mask.Apply(err.Error(), values))
	}
	return storage, nil
}

// name returns the name of the run in its errors: rclone <target>/<source>.
func (r *runState) name() string {
	return "rclone " + r.rt.Target.Name + "/" + r.src.id
}

// retry runs the attempts by global.retry, each later one with a new remote storage after
// the reset of the session errors. A failed attempt is logged as warn before the next
// one, as error after the last.
func (r *runState) retry(ctx context.Context, first *rcloneremote.Remote) error {
	name := r.name()
	opts := r.rt.Retry.CI(name)
	opts.Stderr = io.Discard
	var (
		number  int
		pending *attemptFailure
	)
	err := ci.Retry(ctx, opts, func(context.Context) error {
		if pending != nil {
			r.logFailure(slog.LevelWarn, pending)
			pending = nil
		}
		number++
		storage := first
		if number > 1 {
			r.session.ResetErrors()
			var err error
			if storage, err = r.newRemote(); err != nil {
				pending = &attemptFailure{number: number, err: err}
				return err
			}
		}
		err := r.attempt(ctx, storage)
		if err != nil && ctx.Err() == nil {
			// ci.Retry may still give up on its budget: the record waits.
			pending = &attemptFailure{number: number, err: err}
		}
		return err
	})
	if ctxErr := ctx.Err(); ctxErr != nil {
		if pending != nil {
			// The cancel, not the budget, ended the run after this failed attempt.
			r.logFailure(slog.LevelWarn, pending)
		}
		return fmt.Errorf("%s: %w", name, ctxErr)
	}
	if err != nil && pending != nil {
		r.logFailure(slog.LevelError, pending)
		return pending.err
	}
	return err
}

// logFailure writes rclone attempt failed of level for the failed attempt.
func (r *runState) logFailure(level slog.Level, f *attemptFailure) {
	r.logger.Log(context.Background(), level, msgAttemptFailed,
		logging.KeyAttempt, f.number, keyError, f.err.Error())
}

// attempt opens the remote storage in the session and copies its path into the copy.
// The remote storage is closed and its token saved on any outcome. A panic of rclone in
// this goroutine or in a call of the backend of the source fails the attempt.
func (r *runState) attempt(ctx context.Context, storage *rcloneremote.Remote) (
	err error) {
	// The first defer runs last: a panic in finish fails after finish.
	defer func() {
		if v := recover(); v != nil {
			err = storage.MaskError(panicError(v))
		}
	}()
	actx, stop := context.WithCancel(r.session.Context())
	// The backend may use the context of NewFs in Shutdown: stop runs after finish,
	// except after a panic in this goroutine: its deferred recover calls stop first.
	defer stop()
	defer func() {
		if closeErr := r.finish(ctx, storage); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	// A panic in this goroutine, also one of rclone during the copy, stops the workers
	// of rclone before finish closes the remote storage; rclone does not wait for them
	// then.
	defer func() {
		if v := recover(); v != nil {
			stop()
			err = storage.MaskError(panicError(v))
		}
	}()
	r.session.AddMasks(storage.Masks()...)
	opened, err := storage.Open(actx, r.session.Name(), r.src.path)
	if errors.Is(err, fs.ErrorDirNotFound) {
		// Some backends check the path in NewFs: the root is then missing.
		return errPathNotFound
	}
	if err != nil {
		return err
	}
	fsrc := newShield(opened, stop)
	err = r.transfer(ctx, actx, storage, fsrc)
	if p := fsrc.panicked(); p != nil && ctx.Err() == nil {
		return storage.MaskError(p)
	}
	return err
}

// transfer copies fsrc into the copy in the context actx of the attempt and returns the
// outcome.
func (r *runState) transfer(ctx, actx context.Context, storage *rcloneremote.Remote,
	fsrc fs.Fs) error {
	if !r.src.deleteRemoved {
		err := rclonesync.CopyDir(actx, r.fdst, fsrc, false)
		return r.outcome(ctx, storage, fsrc, nil, nil, err)
	}
	found, err := hasFiles(r.dst)
	if err != nil {
		return fmt.Errorf("check the copy: %w", err)
	}
	if !found {
		err = rclonesync.Sync(actx, r.fdst, fsrc, false)
		return r.outcome(ctx, storage, fsrc, nil, nil, err)
	}
	g := newGuard(fsrc, func() bool { return r.session.Stats().Errors > 0 })
	w := newWatch(r.fdst)
	err = rclonesync.Sync(actx, w, g, false)
	return r.outcome(ctx, storage, fsrc, g, w, err)
}

// outcome returns the error of an attempt. The empty root needs no other error: rclone
// counts the error of the guard once and drops the error of the copy, so a kept or second
// counted error wins.
func (r *runState) outcome(ctx context.Context, storage *rcloneremote.Remote, fsrc fs.Fs,
	g *guard, w *watch, err error) error {
	// rclone may return nil for a context canceled before or during the copy.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	n := r.session.Stats().Errors
	if g != nil && g.empty.Load() && (err == nil || errors.Is(err, fs.ErrorDirNotFound)) {
		copyErr := w.firstErr()
		if copyErr == nil && n <= 1 {
			return errPathEmpty
		}
		if copyErr != nil {
			err = copyErr
		}
	}
	if err == nil && n == 0 {
		return nil
	}
	if errors.Is(err, fs.ErrorDirNotFound) && rootMissing(r.session.Context(), fsrc) {
		return errPathNotFound
	}
	if err == nil {
		return fmt.Errorf("rclone finished with %d errors", n)
	}
	masked := storage.MaskError(err)
	if n == 0 {
		return masked
	}
	return fmt.Errorf("rclone finished with %d errors: %w", n, masked)
}

// finish saves the token of the section, closes the remote storage of an attempt and
// saves the token again, now with its refresh by Shutdown: a saved token writes rclone
// token saved, each error of the saving rclone token save failed. The errors of both and
// the warnings of the remote storage go to the warnings of the report. A panic in Close
// is also a warning and is returned without the second saving: the remote storage keeps
// no token then, and the file keeps the token of the first saving.
func (r *runState) finish(ctx context.Context, storage *rcloneremote.Remote) error {
	ctx = context.WithoutCancel(ctx)
	r.saveToken(storage)
	closed, err := closeRemote(ctx, storage)
	if err != nil {
		r.warn("close remote: " + storage.MaskError(err).Error())
	}
	if closed {
		r.saveToken(storage)
	}
	for _, w := range storage.Warnings() {
		r.warn(w)
	}
	if !closed {
		return storage.MaskError(err)
	}
	return nil
}

// closeRemote closes storage; a panic in Close is returned as its error with closed
// false.
func closeRemote(ctx context.Context, storage *rcloneremote.Remote) (closed bool,
	err error) {
	defer func() {
		if v := recover(); v != nil {
			closed, err = false, panicError(v)
		}
	}()
	return true, storage.Close(ctx)
}

// saveToken saves the token of the remote storage: rclone token saved after
// a write, rclone token save failed with the masked error and a warning after an error.
func (r *runState) saveToken(storage *rcloneremote.Remote) {
	saved, err := storage.SaveToken()
	if err != nil {
		text := storage.MaskError(err).Error()
		warning := "save token: " + text
		r.warn(warning)
		if !slices.Contains(r.logged, warning) {
			r.logged = append(r.logged, warning)
		}
		r.logger.Warn(msgTokenSaveFailed, keyError, text)
	}
	if saved {
		r.logger.Info(msgTokenSaved)
	}
}

// warn adds the warning once.
func (r *runState) warn(text string) {
	if !slices.Contains(r.warnings, text) {
		r.warnings = append(r.warnings, text)
	}
}

// logWarnings writes rclone warning for each warning that no record carries yet.
func (r *runState) logWarnings() {
	for _, w := range r.warnings {
		if !slices.Contains(r.logged, w) {
			r.logger.Warn(msgWarning, keyWarning, w)
			r.logged = append(r.logged, w)
		}
	}
}

// report counts the copy and writes rclone completed with the counters of the session.
// A cancel that ends the count is the error of the context; the copy is done before it.
func (r *runState) report(ctx context.Context, start time.Time) (*source.Report, error) {
	files, size, err := countTree(ctx, r.dst)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("%s: %w", r.name(), ctxErr)
	}
	if err != nil {
		return nil, fmt.Errorf("count the copy: %w", err)
	}
	st := r.session.Stats()
	duration := time.Since(start)
	r.logger.Info(msgCompleted, keyTransferredFiles, st.TransferredFiles,
		keyTransferredBytes, st.TransferredBytes, keyChecks, st.Checks,
		keyDeletes, st.Deletes, keyErrors, st.Errors,
		keyDuration, duration.Milliseconds())
	tree := source.Artifact{Path: r.dst, Kind: source.KindTree, Bytes: size}
	return &source.Report{Files: files, Bytes: size, Warnings: r.warnings,
		Duration: duration, Artifacts: []source.Artifact{tree}}, nil
}

// rootMissing reports whether the root of f is missing: its listing without the filter
// returns fs.ErrorDirNotFound.
func rootMissing(ctx context.Context, f fs.Fs) bool {
	_, err := f.List(filter.SetUseFilter(ctx, false), "")
	return errors.Is(err, fs.ErrorDirNotFound)
}

// hasFiles reports whether dir has a file other than a temporary file of rclone; a link
// counts as a file and is not followed.
func hasFiles(dir string) (bool, error) {
	found := false
	err := filepath.WalkDir(dir, func(path string, d iofs.DirEntry, err error) error {
		if err != nil && path == dir && errors.Is(err, iofs.ErrNotExist) {
			// A missing copy has no files; the runner creates it before Run.
			return iofs.SkipAll
		}
		if err != nil {
			return err
		}
		if d.IsDir() || strings.HasSuffix(d.Name(), partSuffix) {
			return nil
		}
		found = true
		return iofs.SkipAll
	})
	return found, err
}

// countWalked is called when the walk of countTree ends; the tests cancel in it.
var countWalked = func() {}

// countTree returns the number and the size of the regular files of dir without the
// temporary files of rclone.
func countTree(ctx context.Context, dir string) (int64, int64, error) {
	var files, size int64
	err := filepath.WalkDir(dir, func(path string, d iofs.DirEntry, err error) error {
		if err != nil && path == dir && errors.Is(err, iofs.ErrNotExist) {
			// A missing copy has no files: nothing was copied into it.
			return iofs.SkipAll
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !d.Type().IsRegular() || strings.HasSuffix(d.Name(), partSuffix) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files++
		size += info.Size()
		return nil
	})
	countWalked()
	return files, size, err
}

// guard fails the listing of an empty root with fs.ErrorDirNotFound, so rclone deletes
// nothing in the copy. The root is listed with the filter first; only an empty result is
// confirmed by a listing without it.
type guard struct {
	fs.Fs
	features *fs.Features
	// errored tells whether the session has counted errors: an empty listing then proves
	// nothing, and the root is not marked empty.
	errored func() bool
	// empty is set when the root was empty and the session had no errors.
	empty atomic.Bool
}

// newGuard returns the guard of f.
func newGuard(f fs.Fs, errored func() bool) *guard {
	g := &guard{Fs: f, errored: errored}
	features := *f.Features()
	if listP := features.ListP; listP != nil {
		features.ListP = func(ctx context.Context, dir string,
			callback fs.ListRCallback) error {
			if dir != "" {
				return listP(ctx, dir, callback)
			}
			return g.listRoot(ctx, listP, callback)
		}
	}
	if listR := features.ListR; listR != nil {
		features.ListR = func(ctx context.Context, dir string,
			callback fs.ListRCallback) error {
			if dir != "" {
				return listR(ctx, dir, callback)
			}
			return g.listRoot(ctx, listR, callback)
		}
	}
	g.features = &features
	return g
}

// Features returns the features of the wrapped Fs with the listings of the guard.
func (g *guard) Features() *fs.Features {
	return g.features
}

// List lists dir of the wrapped Fs; a root without entries, also unfiltered, is an error.
// Entries only in the unfiltered listing mean a late file or full exclusion: list again.
func (g *guard) List(ctx context.Context, dir string) (fs.DirEntries, error) {
	entries, err := g.Fs.List(ctx, dir)
	if dir != "" || err != nil || len(entries) > 0 {
		return entries, err
	}
	found, err := g.rootHasEntries(filter.SetUseFilter(ctx, false))
	if err != nil {
		return nil, err
	}
	if found {
		return g.Fs.List(ctx, dir)
	}
	return nil, g.emptyRoot()
}

// listRoot lists the root with the filter, in tranches. An empty result is checked by
// a listing without the filter. Entries there mean a late file or full exclusion: the
// root is listed again, and an empty result passes.
func (g *guard) listRoot(ctx context.Context, list fs.ListRFn,
	callback fs.ListRCallback) error {
	var seen atomic.Bool
	err := list(ctx, "", func(entries fs.DirEntries) error {
		// rclone filters the entries in place in callback, so they count before it.
		if len(entries) > 0 {
			seen.Store(true)
		}
		return callback(entries)
	})
	if err != nil || seen.Load() {
		return err
	}
	found, err := g.rootHasEntries(filter.SetUseFilter(ctx, false))
	if err != nil {
		return err
	}
	if found {
		return list(ctx, "", callback)
	}
	return g.emptyRoot()
}

// rootHasEntries reports whether the root of the wrapped Fs has an entry, by ListP when
// the backend has it and by List otherwise.
func (g *guard) rootHasEntries(ctx context.Context) (bool, error) {
	if listP := g.Fs.Features().ListP; listP != nil {
		var found atomic.Bool
		err := listP(ctx, "", func(entries fs.DirEntries) error {
			if len(entries) > 0 {
				found.Store(true)
			}
			return nil
		})
		return found.Load(), err
	}
	entries, err := g.Fs.List(ctx, "")
	return len(entries) > 0, err
}

// emptyRoot marks the root empty when the session has no errors and returns the error
// of the listing.
func (g *guard) emptyRoot() error {
	if !g.errored() {
		g.empty.Store(true)
	}
	return fs.ErrorDirNotFound
}

// watch is the copy in a sync with a guard: it keeps the first error of the root listings
// and of NewObject, which the sorter of a large directory calls, as rclone hides them
// behind the empty root.
type watch struct {
	fs.Fs
	features *fs.Features
	mu       sync.Mutex
	err      error
}

// newWatch returns the watch of f.
func newWatch(f fs.Fs) *watch {
	w := &watch{Fs: f}
	features := *f.Features()
	if listP := features.ListP; listP != nil {
		features.ListP = func(ctx context.Context, dir string,
			callback fs.ListRCallback) error {
			return w.keepRoot(dir, listP(ctx, dir, callback))
		}
	}
	if listR := features.ListR; listR != nil {
		features.ListR = func(ctx context.Context, dir string,
			callback fs.ListRCallback) error {
			return w.keepRoot(dir, listR(ctx, dir, callback))
		}
	}
	w.features = &features
	return w
}

// Features returns the features of the wrapped Fs with the listings of the watch.
func (w *watch) Features() *fs.Features {
	return w.features
}

// List lists dir of the wrapped Fs and keeps an error of the root.
func (w *watch) List(ctx context.Context, dir string) (fs.DirEntries, error) {
	entries, err := w.Fs.List(ctx, dir)
	return entries, w.keepRoot(dir, err)
}

// NewObject returns the object of the wrapped Fs and keeps its error.
func (w *watch) NewObject(ctx context.Context, remote string) (fs.Object, error) {
	o, err := w.Fs.NewObject(ctx, remote)
	return o, w.keep(err)
}

// keepRoot keeps the error of a listing of the root and returns err.
func (w *watch) keepRoot(dir string, err error) error {
	if dir != "" {
		return err
	}
	return w.keep(err)
}

// keep keeps the first error and returns err.
func (w *watch) keep(err error) error {
	if err == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err == nil {
		w.err = err
	}
	return err
}

// firstErr returns the first kept error.
func (w *watch) firstErr() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}
