// cspell:ignore duplicacy

// Package dup is documented in log.go.
package dup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	duplicacy "duplicacy.invalid/v3/src"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/mask"
)

// opRestore is the operation of the restore.
const opRestore = "restore"

// logIDDownloadDone is the log ID of the entry that duplicacy writes at the level INFO
// for every regular file that a restore writes, and at the level TRACE for a symbolic
// link.
const logIDDownloadDone = "DOWNLOAD_DONE"

// The text of the entry DOWNLOAD_DONE of a written file: "Downloaded <path> (<size>)",
// where the path may hold any characters.
const (
	downloadDonePrefix = "Downloaded "
	downloadDoneInfix  = " ("
	downloadDoneSuffix = ")"
)

// ErrFilesNotRestored is the error of a restore that has not restored some files; the
// result of the restore comes with it.
var ErrFilesNotRestored = errors.New("files are not restored")

// filesNotRestoredError is ErrFilesNotRestored with the number of the files.
type filesNotRestoredError struct {
	failed int
}

func (e *filesNotRestoredError) Error() string {
	if e.failed == 1 {
		return opRestore + ": 1 file is not restored"
	}
	return fmt.Sprintf("%s: %d files are not restored", opRestore, e.failed)
}

func (e *filesNotRestoredError) Is(target error) bool {
	return target == ErrFilesNotRestored
}

// ErrForbiddenDir is the error of a restore to the copy directory, the state directory
// or the local storage of the session, into one of them or to a directory that holds
// one of them.
var ErrForbiddenDir = errors.New("restore directory is forbidden")

// ErrDirNotEmpty is the error of a restore without WithOverwrite to a directory that
// has an entry.
var ErrDirNotEmpty = errors.New("restore directory is not empty")

// errRestoreInterrupted finishes the progress bar of a restore that has not reached its
// event of the end, as after a cancellation, an error or a panic of duplicacy.
var errRestoreInterrupted = errors.New("restore is interrupted")

// RestoreOption is an option of Session.Restore.
type RestoreOption func(*restoreOptions)

// restoreOptions are the settings of Session.Restore.
type restoreOptions struct {
	patterns    []string
	overwrite   bool
	deleteMode  bool
	ignoreOwner bool
	hash        bool
	persist     bool
	threads     int
}

// WithPatterns sets the patterns that select the entries of the revision to restore,
// in the syntax of the filters of duplicacy: +, -, i: and e:, a bare path includes it,
// and @<file> reads the patterns of the file.
//
// Leading -- and ++ are cut to one sign, as the duplicacy CLI does. No patterns
// restore the whole revision.
func WithPatterns(patterns ...string) RestoreOption {
	patterns = slices.Clone(patterns)
	return func(o *restoreOptions) { o.patterns = patterns }
}

// WithOverwrite allows the restore to a directory that has entries and the overwrite of
// the files that differ from the revision.
func WithOverwrite(overwrite bool) RestoreOption {
	return func(o *restoreOptions) { o.overwrite = overwrite }
}

// WithDelete deletes the entries of the directory that the revision lacks; with
// patterns it is an error, because duplicacy then deletes nothing. As in duplicacy, an
// entry that cannot be deleted stays without an error.
//
// With WithPersist it is an error as well: duplicacy may take a list of the files that
// it fails to download for an empty one and would then delete every entry.
func WithDelete(deleteMode bool) RestoreOption {
	return func(o *restoreOptions) { o.deleteMode = deleteMode }
}

// WithIgnoreOwner keeps the owner of the restored entries; without it the restore sets
// the user and the group of the revision.
func WithIgnoreOwner(ignoreOwner bool) RestoreOption {
	return func(o *restoreOptions) { o.ignoreOwner = ignoreOwner }
}

// WithHash compares the existing files with the revision by their hashes; without it a
// file of the same size and modification time is taken as unchanged.
func WithHash(hash bool) RestoreOption {
	return func(o *restoreOptions) { o.hash = hash }
}

// WithPersist goes on after a file with a broken or missing chunk or a wrong hash, and
// counts it in Failed; without it the first such failure stops the restore.
//
// Such a file stays in dir as far as it is written. A failure to create, open or write
// a file stops the restore also with WithPersist.
func WithPersist(persist bool) RestoreOption {
	return func(o *restoreOptions) { o.persist = persist }
}

// WithRestoreThreads sets the number of the threads of the download, by default the
// number of the threads of the storage of the session. A greater one is an error: the
// storage has a client for every thread.
func WithRestoreThreads(threads int) RestoreOption {
	return func(o *restoreOptions) { o.threads = threads }
}

// RestoreResult is the result of a restore.
type RestoreResult struct {
	Revision int           // revision restored
	Files    int64         // number of the regular files written by the restore
	Bytes    int64         // total size of the regular files written by the restore
	Failed   int64         // number of the files that the restore has not restored
	Duration time.Duration // duration of the restore
}

// restoreCounter counts the regular files that a restore writes and their sizes by the
// entries DOWNLOAD_DONE of duplicacy at the level INFO.
type restoreCounter struct {
	mu    sync.Mutex
	files int64
	bytes int64
}

// observe counts the file of an entry DOWNLOAD_DONE at the level INFO with its size;
// the caller passes the entries of that level only.
func (c *restoreCounter) observe(logID, message string) {
	if logID != logIDDownloadDone {
		return
	}
	text, ok := strings.CutPrefix(message, downloadDonePrefix)
	if !ok {
		return
	}
	text, ok = strings.CutSuffix(text, downloadDoneSuffix)
	if !ok {
		return
	}
	i := strings.LastIndex(text, downloadDoneInfix)
	if i < 0 {
		return
	}
	size, err := strconv.ParseInt(text[i+len(downloadDoneInfix):], 10, 64)
	if err != nil || size < 0 {
		return
	}
	c.mu.Lock()
	c.files++
	c.bytes += size
	c.mu.Unlock()
}

// restoreGuard is a directory that a restore must not write to, into or over: its
// name in the error and its path.
type restoreGuard struct {
	name string
	path string
}

// checkGuards fails with ErrForbiddenDir when dir is a guarded directory of the
// session, is inside one or holds one; the paths are compared as config.Validate
// compares them.
//
// A relative guarded directory is taken from the working directory of the process.
func (s *Session) checkGuards(dir string) error {
	guards := []restoreGuard{
		{name: "copy directory", path: s.copyDir},
		{name: "state directory", path: s.stateDir},
	}
	if root, ok := localRoot(s.preference.StorageURL); ok {
		guards = append(guards, restoreGuard{name: "storage", path: root})
	}
	for _, g := range guards {
		path, err := filepath.Abs(g.path)
		if err != nil {
			return fmt.Errorf("%s: %w", opRestore, err)
		}
		inside, holds := config.Within(path, dir), config.Within(dir, path)
		var relation string
		switch {
		case inside && holds:
			relation = "must differ from"
		case inside:
			relation = "must not be inside"
		case holds:
			relation = "must not hold"
		default:
			continue
		}
		return fmt.Errorf("%s: directory %s %s the %s %s: %w", opRestore, dir, relation,
			g.name, path, ErrForbiddenDir)
	}
	return nil
}

// prepareDir checks the restore directory dir and tells whether it exists: a path that
// is not a directory is an error, and so is a directory with an entry without
// overwrite.
func prepareDir(dir string, overwrite bool) (bool, error) {
	info, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%s: %w", opRestore, err)
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%s: %s is not a directory", opRestore, dir)
	}
	if overwrite {
		return true, nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return false, fmt.Errorf("%s: %w", opRestore, err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.ReadDir(1); !errors.Is(err, io.EOF) {
		if err != nil {
			return false, fmt.Errorf("%s: %w", opRestore, err)
		}
		return false, fmt.Errorf("%s: directory %s: %w", opRestore, dir, ErrDirNotEmpty)
	}
	return true, nil
}

// cutPatterns cuts leading -- and ++ of every pattern to one sign after the spaces
// around it are trimmed, as the duplicacy CLI does, so that an exclusion is not taken
// for a flag.
func cutPatterns(patterns []string) []string {
	var cut []string
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		for strings.HasPrefix(pattern, "--") {
			pattern = pattern[1:]
		}
		for strings.HasPrefix(pattern, "++") {
			pattern = pattern[1:]
		}
		cut = append(cut, pattern)
	}
	return cut
}

// restoreError returns err, or the error of a missing revision when err is the *Error
// SNAPSHOT_NOT_EXIST of duplicacy and ctx is not done.
func restoreError(ctx context.Context, err error, revision int) error {
	if e, ok := errors.AsType[*Error](err); ok && e.LogID == logIDSnapshotNotExist &&
		ctx.Err() == nil {
		return &revisionNotFoundError{err: e, revision: revision}
	}
	return err
}

// metadataChunks returns the IDs of the chunks of the lists of snapshot: of its files,
// of its chunks and of their lengths.
func metadataChunks(config *duplicacy.Config, snapshot *duplicacy.Snapshot) []string {
	var ids []string
	for _, sequence := range [][]string{
		snapshot.FileSequence, snapshot.ChunkSequence, snapshot.LengthSequence,
	} {
		for _, hash := range sequence {
			ids = append(ids, config.GetChunkIDFromHash(hash))
		}
	}
	return ids
}

// chunkFailures are the IDs of the logs of duplicacy about a chunk that it fails to
// download. Its other warnings about a chunk, as of a retry or of a fossil, come before
// a download that may still succeed.
var chunkFailures = []string{"DOWNLOAD_CHUNK", "DOWNLOAD_DECRYPT", "DOWNLOAD_CORRUPTED"}

// metadataWatch keeps the first failure of duplicacy to download a chunk with an ID of
// ids, as the threads of the download report it.
//
// With persist duplicacy only warns about such a chunk of the lists of the revision and
// goes on with what it has, such as an empty list of the files.
type metadataWatch struct {
	ids     []string
	mu      sync.Mutex
	logID   string
	message string
}

// observe keeps the record of the log with logID and message when it is the first
// failure of chunkFailures that names a chunk of ids.
func (w *metadataWatch) observe(logID, message string) {
	if !slices.Contains(chunkFailures, logID) {
		return
	}
	named := slices.ContainsFunc(w.ids, func(id string) bool {
		return strings.Contains(message, id)
	})
	if !named {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.logID == "" {
		w.logID, w.message = logID, message
	}
}

// err returns the *Error of the kept warning with masks replaced with *** in its message,
// or nil without one.
func (w *metadataWatch) err(masks []string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.logID == "" {
		return nil
	}
	return &Error{Op: opRestore, LogID: w.logID, Message: mask.Apply(w.message, masks)}
}

// Restore restores the revision of the snapshot ID of the session to the absolute
// directory dir in place, as the duplicacy CLI does, or only the entries that
// WithPatterns selects. The restore itself is never repeated.
//
// The checks come before any change of the files. A revision below 1, a relative dir,
// WithDelete with patterns or with WithPersist, threads out of range, a session without
// WithCopyDir and a closed session are errors.
//
// Then the revision is read with the retries of the session, and one that the storage
// lacks gives ErrRevisionNotFound, also when a prune of another process deletes it
// before duplicacy reads it again for the restore.
//
// A prune between the check of the file of the revision and its download may give
// another *Error of the read instead.
//
// With WithPersist the read also lists the files of the revision, so that a list that
// duplicacy cannot download fails before dir is changed.
//
// A chunk of the lists of the revision that duplicacy then fails to download during the
// restore gives its *Error without a result as well, as without WithPersist; a retried
// download or a chunk found as a fossil does not.
//
// A dir that is, is inside or holds the copy directory, the state directory or the
// local storage gives ErrForbiddenDir, compared as config.Validate does. A dir with an
// entry gives ErrDirNotEmpty without WithOverwrite.
//
// The paths are compared as written, without resolving symbolic links, also of dir
// itself and of its parents; duplicacy follows the symbolic links that dir holds.
//
// A relative directory of the session is taken from the working directory of the
// process.
//
// dir is cleaned before the checks, as duplicacy cleans it, so a .. in it goes up
// without the links.
//
// A bad regular expression of the patterns is an *Error, and patterns without filters,
// only empty lines and comments, are an error.
//
// Patterns that select a symbolic link inside a directory that dir lacks have to select
// the directory too: duplicacy does not create the parent of a link, and the restore
// fails.
//
// A missing dir is created with its parents and the permissions 0700. The directory
// .duplicacy that duplicacy creates in dir is removed after the restore when it is
// still empty; a failed removal is not an error.
//
// A .duplicacy that dir has before stays, and one that cannot be checked is an error
// before the restore.
//
// The result counts the regular files that the restore writes and their sizes, without
// the directories, the symbolic links and the files left as equal to the revision.
//
// Files that duplicacy reports as not restored with WithPersist give the result and an
// error that is ErrFilesNotRestored. Without WithPersist the first broken chunk stops
// the restore with an *Error and without a result.
//
// A panic of duplicacy that is no error of its own, as for files selected from a
// revision whose files are all empty, gives an error without a result, and the
// .duplicacy is removed as after any other error.
//
// A done ctx stops the restore before the next file, not within one, with an *Error
// that wraps ctx.Err() and without a result; before duplicacy starts, the error only
// wraps ctx.Err().
//
// The entries restored by then stay in dir, as after any other error.
//
// With WithProgress the restore draws the progress bar of the session. Restore,
// Revisions, Files, Backup, Prune and Close of a session must not run at the same
// time.
func (s *Session) Restore(
	ctx context.Context, revision int, dir string, opts ...RestoreOption,
) (*RestoreResult, error) {
	o := restoreOptions{threads: s.threads}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	patterns := cutPatterns(o.patterns)
	switch {
	case revision < 1:
		return nil, fmt.Errorf("%s: revision must be at least 1, got %d", opRestore,
			revision)
	case !filepath.IsAbs(dir):
		return nil, fmt.Errorf("%s: directory %s must be an absolute path", opRestore, dir)
	case o.deleteMode && len(patterns) > 0:
		return nil, fmt.Errorf("%s: delete does not work with patterns", opRestore)
	case o.deleteMode && o.persist:
		return nil, fmt.Errorf("%s: delete does not work with persist", opRestore)
	case o.threads < 1:
		return nil, fmt.Errorf("%s: threads must be at least 1", opRestore)
	case o.threads > s.threads:
		return nil, fmt.Errorf("%s: threads must be at most the storage threads %d",
			opRestore, s.threads)
	case s.copyDir == "":
		return nil, fmt.Errorf("%s requires a copy directory", opRestore)
	case s.storage == nil:
		return nil, fmt.Errorf("%s: %w", opRestore, errSessionClosed)
	}
	// duplicacy writes to the cleaned path, so the checks take it as well.
	dir = filepath.Clean(dir)
	start := time.Now()
	id := s.preference.SnapshotID
	watch := &metadataWatch{}
	err := s.readAttempts(ctx, opRestore, func(manager *duplicacy.BackupManager) error {
		snapshot := manager.SnapshotManager.DownloadSnapshot(id, revision)
		if !o.persist {
			return nil
		}
		watch.ids = metadataChunks(s.config, snapshot)
		// With persist duplicacy takes a list of the files that it cannot download for
		// an empty one, so the list has to be readable before dir is changed.
		return s.listFiles(ctx, snapshot, func(File) {})
	})
	if err = restoreError(ctx, err, revision); err != nil {
		return nil, err
	}
	if err := s.checkGuards(dir); err != nil {
		return nil, err
	}
	exists, err := prepareDir(dir, o.overwrite)
	if err != nil {
		return nil, err
	}
	if len(patterns) > 0 {
		err := s.call(opRestore, func() {
			patterns = duplicacy.ProcessFilterLines(patterns, make([]string, 0))
		})
		if err != nil {
			return nil, err
		}
		// Empty lines and comments alone would restore the whole revision.
		if len(patterns) == 0 {
			return nil, fmt.Errorf("%s: patterns have no filters", opRestore)
		}
	}
	marker := filepath.Join(dir, duplicacy.DUPLICACY_DIRECTORY)
	hadMarker := false
	if exists {
		// A marker that cannot be checked may be one of dir, so it must not be removed.
		_, err := os.Lstat(marker)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s: %w", opRestore, err)
		}
		hadMarker = err == nil
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("%s: %w", opRestore, err)
	}
	c := newCollector()
	if p := s.newBackupProgress(ctx); p != nil {
		c.next = p.event
		defer p.finish(errRestoreInterrupted)
	}
	var counter restoreCounter
	failed := 0
	err = s.operate(ctx, &work{op: opRestore, c: c,
		f: func(manager *duplicacy.BackupManager) (fail error) {
			defer func() {
				r := recover()
				if r == nil {
					return
				}
				if _, ok := r.(duplicacy.Exception); ok {
					panic(r)
				}
				// Such a panic, as the one of a revision with only empty files, is no
				// error that duplicacy reports, so the restore turns it into one.
				fail = fmt.Errorf("duplicacy failed: %v", r)
			}()
			logFunction := duplicacy.LogFunction
			duplicacy.LogFunction = func(level int, logID, message string) {
				if level == duplicacy.INFO {
					counter.observe(logID, message)
				}
				if level == duplicacy.WARN {
					watch.observe(logID, message)
				}
				logFunction(level, logID, message)
			}
			defer func() { duplicacy.LogFunction = logFunction }()
			failed = manager.Restore(dir, revision, true, !o.hash, o.threads, o.overwrite,
				o.deleteMode, !o.ignoreOwner, false, patterns, o.persist)
			return watch.err(s.masks)
		}})
	if !hadMarker {
		// os.Remove leaves a directory with entries; the marker is no result of the
		// restore, so its removal does not change the outcome.
		_ = os.Remove(marker)
	}
	// A prune of another process may delete the revision after the check.
	if err = restoreError(ctx, err, revision); err != nil {
		return nil, err
	}
	result := &RestoreResult{
		Revision: revision,
		Files:    counter.files,
		Bytes:    counter.bytes,
		Failed:   int64(failed),
		Duration: time.Since(start),
	}
	if failed > 0 {
		return result, &filesNotRestoredError{failed: failed}
	}
	return result, nil
}
