// cspell:ignore duplicacy

// Package dup is documented in log.go.
package dup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	duplicacy "duplicacy.invalid/v3/src"
)

// The operations of the check and the repair of the storage.
const (
	opCheck  = "check"
	opRepair = "repair"
)

// The log IDs of the entries of CheckSnapshots that the counters of a check come from.
const (
	logIDSnapshotCheck     = "SNAPSHOT_CHECK"
	logIDSnapshotValidate  = "SNAPSHOT_VALIDATE"
	logIDSnapshotVerify    = "SNAPSHOT_VERIFY"
	logIDDownloadChunk     = "DOWNLOAD_CHUNK"
	logIDDownloadDecrypt   = "DOWNLOAD_DECRYPT"
	logIDDownloadCorrupted = "DOWNLOAD_CORRUPTED"
	logIDFossilResurrect   = "FOSSIL_RESURRECT"
	logIDChunkRewrite      = "CHUNK_REWRITE"
	logIDDownloadRewrite   = "DOWNLOAD_REWRITE"
	logIDSnapshotChunk     = "SNAPSHOT_CHUNK"
)

// verifiedChunksFile is the file of the snapshot cache where a check of chunks keeps the
// IDs of the chunks that it has verified.
const verifiedChunksFile = "verified_chunks"

// ErrCheckFailed is the error of Session.Check and Session.Repair that have found damage:
// missing, corrupted or empty chunks or corrupted files.
var ErrCheckFailed = errors.New("damage found")

// ErrSnapshotNotFound is the error of Session.Check and Session.Repair for a snapshot ID
// that the storage lacks.
var ErrSnapshotNotFound = errors.New("snapshot ID is not found")

// CheckOption is an option of Session.Check and Session.Repair.
type CheckOption func(*checkOptions)

// checkOptions are the settings of Session.Check and Session.Repair.
type checkOptions struct {
	revisions []int
	all       bool
	id        string
	files     bool
	chunks    bool
	fossils   bool
	stats     bool
	tabular   bool
	persist   bool
	resurrect bool
	rewrite   bool
	threads   int
}

// WithCheckRevisions adds the revisions to check, the option -r of the duplicacy CLI;
// all the revisions are checked without the option. Every revision must be at least 1.
// With WithAllIDs the revisions are checked in every snapshot ID.
func WithCheckRevisions(revisions ...int) CheckOption {
	revisions = slices.Clone(revisions)
	return func(o *checkOptions) { o.revisions = append(o.revisions, revisions...) }
}

// WithAllIDs checks the revisions of all the snapshot IDs of the storage, the option -a
// of the duplicacy CLI; it excludes WithCheckID.
func WithAllIDs(all bool) CheckOption {
	return func(o *checkOptions) { o.all = all }
}

// WithCheckID sets the snapshot ID to check, the option -id of the duplicacy CLI; it is
// the snapshot ID of the session without the option or with an empty id.
func WithCheckID(id string) CheckOption {
	return func(o *checkOptions) { o.id = id }
}

// WithFiles verifies every file of the checked revisions by its hash, the option -files
// of the duplicacy CLI: every file is downloaded, and WithChunks does nothing then.
func WithFiles(files bool) CheckOption {
	return func(o *checkOptions) { o.files = files }
}

// WithChunks downloads and verifies every chunk of the checked revisions once, the
// option -chunks of the duplicacy CLI; the chunks verified by an earlier check of chunks
// of the session are skipped, see Session.HasVerifiedChunks.
func WithChunks(chunks bool) CheckOption {
	return func(o *checkOptions) { o.chunks = chunks }
}

// WithFossils looks for a missing chunk among the fossils, the option -fossils of the
// duplicacy CLI: a chunk found as a fossil is not missing.
func WithFossils(fossils bool) CheckOption {
	return func(o *checkOptions) { o.fossils = fossils }
}

// WithStats writes the statistics of the revisions to the log, the option -stats of the
// duplicacy CLI; duplicacy then checks all the revisions of all the snapshot IDs, so
// WithCheckRevisions and WithCheckID are an error with it.
func WithStats(stats bool) CheckOption {
	return func(o *checkOptions) { o.stats = stats }
}

// WithTabular writes the statistics of the revisions to the log as a table, the option
// -tabular of the duplicacy CLI; duplicacy then checks all the revisions of all the
// snapshot IDs, so WithCheckRevisions and WithCheckID are an error with it.
func WithTabular(tabular bool) CheckOption {
	return func(o *checkOptions) { o.tabular = tabular }
}

// WithCheckPersist goes on after a chunk that fails to download, the option -persist of
// the duplicacy CLI, so that all the damage is counted; without it the first such chunk
// ends the check.
func WithCheckPersist(persist bool) CheckOption {
	return func(o *checkOptions) { o.persist = persist }
}

// WithResurrect turns the fossils that the checked revisions reference back into chunks,
// the option -resurrect of the duplicacy CLI; only Session.Repair takes it.
func WithResurrect(resurrect bool) CheckOption {
	return func(o *checkOptions) { o.resurrect = resurrect }
}

// WithRewrite rewrites the downloaded chunks with recoverable corruption, the option
// -rewrite of the duplicacy CLI; only Session.Repair takes it.
func WithRewrite(rewrite bool) CheckOption {
	return func(o *checkOptions) { o.rewrite = rewrite }
}

// WithCheckThreads sets the number of the threads of the check; it is the number of the
// threads of the storage of the session without the option, and a greater one is an
// error, because a storage with a client for every thread has no more of them.
func WithCheckThreads(threads int) CheckOption {
	return func(o *checkOptions) { o.threads = threads }
}

// CheckResult is the result of a check or a repair. The chunks are counted by their IDs,
// so a chunk that several revisions reference counts once.
type CheckResult struct {
	// Revisions are the revisions selected for the check, as duplicacy reports them.
	Revisions int
	// MissingChunks are the chunks that the checked revisions reference and the storage
	// lacks.
	MissingChunks int64
	// CorruptedChunks are the downloaded chunks that fail to decrypt or whose content has
	// another ID.
	CorruptedChunks int64
	// EmptyChunks are the chunk files of the size 0 in the whole storage.
	EmptyChunks int64
	// CorruptedFiles are the files that fail to verify, counted in every checked revision.
	CorruptedFiles int64
	// Resurrected are the fossils turned back into chunks.
	Resurrected int64
	// Rewritten are the chunks with recoverable corruption uploaded again.
	Rewritten int64
	// Duration is the duration of the check.
	Duration time.Duration
}

// damaged tells whether the check has counted any damage.
func (r *CheckResult) damaged() bool {
	return r.MissingChunks+r.CorruptedChunks+r.EmptyChunks+r.CorruptedFiles > 0
}

// checkFailedError is the error of a check that has found damage: it is ErrCheckFailed
// and, when duplicacy has panicked, the *Error of the Exception for errors.Is and
// errors.As.
type checkFailedError struct {
	op     string
	result *CheckResult
	err    *Error
}

func (e *checkFailedError) Error() string {
	r := e.result
	var found []string
	for _, n := range []struct {
		count int64
		what  string
	}{
		{r.MissingChunks, "missing chunks"},
		{r.CorruptedChunks, "corrupted chunks"},
		{r.EmptyChunks, "empty chunks"},
		{r.CorruptedFiles, "corrupted files"},
	} {
		if n.count > 0 {
			found = append(found, fmt.Sprintf("%d %s", n.count, n.what))
		}
	}
	text := e.op + ": " + ErrCheckFailed.Error()
	if len(found) == 0 {
		return text
	}
	return text + ": " + strings.Join(found, ", ")
}

func (e *checkFailedError) Unwrap() []error {
	if e.err == nil {
		return []error{ErrCheckFailed}
	}
	return []error{ErrCheckFailed, e.err}
}

// checkRevisionError is the error of a check of a revision that the storage lacks: it is
// ErrRevisionNotFound and, when duplicacy has found the lack, the *Error of
// SNAPSHOT_NOT_EXIST for errors.Is and errors.As.
type checkRevisionError struct {
	op string
	// revision is the missing revision; 0 when the message of the *Error of duplicacy has
	// no number.
	revision int
	err      *Error
}

func (e *checkRevisionError) Error() string {
	if e.revision == 0 {
		return e.op + ": " + ErrRevisionNotFound.Error()
	}
	return fmt.Sprintf("%s: revision %d is not found", e.op, e.revision)
}

func (e *checkRevisionError) Unwrap() []error {
	if e.err == nil {
		return []error{ErrRevisionNotFound}
	}
	return []error{ErrRevisionNotFound, e.err}
}

// checkCounter counts the entries of the log of a check; the workers of duplicacy write
// them at the same time.
type checkCounter struct {
	mu sync.Mutex
	// revisions is the number of the selected revisions from the first summary of
	// duplicacy, and seen tells that the summary has come.
	revisions int
	seen      bool
	files     int64
	// The chunks by their IDs; resurrected holds the paths of the fossils, which its
	// entries have instead of the IDs.
	missing     map[string]struct{}
	corrupted   map[string]struct{}
	empty       map[string]struct{}
	resurrected map[string]struct{}
	rewritten   map[string]struct{}
	// failedRewrites are the chunks that have failed to upload again; duplicacy has made
	// their fossils before the upload.
	failedRewrites map[string]struct{}
	// failedFiles are the files of the revisions that have failed to upload again.
	failedFiles map[string]struct{}
	// failedReads are the chunks whose download or existence check has failed, so that
	// the check has not verified them.
	failedReads map[string]struct{}
	// lastLogID and lastMessage are the last entry of the level ERROR, the panic of
	// duplicacy, before the session masks the password in its message.
	lastLogID   string
	lastMessage string
}

// newCheckCounter returns an empty checkCounter.
func newCheckCounter() *checkCounter {
	return &checkCounter{
		missing:        map[string]struct{}{},
		corrupted:      map[string]struct{}{},
		empty:          map[string]struct{}{},
		resurrected:    map[string]struct{}{},
		rewritten:      map[string]struct{}{},
		failedRewrites: map[string]struct{}{},
		failedFiles:    map[string]struct{}{},
		failedReads:    map[string]struct{}{},
	}
}

// observe counts the log entry of the check with level, logID and message; the entries
// of the other forms and below INFO, such as the paths of the verified files, are
// skipped.
func (c *checkCounter) observe(level int, logID, message string) {
	if level < duplicacy.INFO {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if level >= duplicacy.ERROR {
		c.lastLogID, c.lastMessage = logID, message
	}
	switch logID {
	case logIDSnapshotCheck:
		var ids, revisions int
		n, err := fmt.Sscanf(message, "%d snapshots and %d revisions", &ids, &revisions)
		if err == nil && n == 2 && !c.seen {
			c.revisions, c.seen = revisions, true
		} else if id, ok := chunkIDOf(message, "Chunk ", " has a size of 0"); ok {
			c.empty[id] = struct{}{}
		}
	case logIDSnapshotValidate:
		id, ok := chunkIDOf(message, "Chunk ", " referenced by snapshot ")
		if ok && strings.HasSuffix(message, " does not exist") {
			c.missing[id] = struct{}{}
		} else if id, ok := chunkIDOf(message, "Failed to check the existence of chunk ",
			": "); ok {
			c.failedReads[id] = struct{}{}
		}
	case logIDDownloadChunk:
		if id, ok := chunkIDOf(message, "Chunk ", " can't be found"); ok {
			c.missing[id] = struct{}{}
		} else if id, ok := chunkIDOf(message, "Failed to find the chunk ", ": "); ok {
			c.failedReads[id] = struct{}{}
		} else if id, ok := chunkIDOf(message, "Failed to download the chunk ", ": "); ok {
			c.failedReads[id] = struct{}{}
		}
	case logIDDownloadDecrypt:
		if id, ok := chunkIDOf(message, "Failed to decrypt the chunk ", ": "); ok {
			c.corrupted[id] = struct{}{}
		}
	case logIDDownloadCorrupted:
		if id, ok := chunkIDOf(message, "The chunk ", " has a hash id of "); ok {
			c.corrupted[id] = struct{}{}
		}
	case logIDSnapshotVerify:
		text, ok := strings.CutSuffix(message, " corrupted files")
		i := strings.LastIndex(text, " contains ")
		if !ok || i < 0 {
			return
		}
		if n, err := strconv.ParseInt(text[i+len(" contains "):], 10, 64); err == nil {
			c.files += n
		}
	case logIDFossilResurrect:
		text, ok := strings.CutSuffix(message, " has been resurrected")
		if path, found := strings.CutPrefix(text, "The chunk "); ok && found {
			c.resurrected[path] = struct{}{}
		}
	case logIDChunkRewrite:
		if id, ok := chunkIDOf(message, "The chunk ", " has been re-uploaded"); ok {
			c.rewritten[id] = struct{}{}
		} else if id, ok := chunkIDOf(message, "Failed to re-upload the chunk ", ": "); ok {
			c.failedRewrites[id] = struct{}{}
		}
	case logIDDownloadRewrite:
		// duplicacy writes "re-uploaded" in the entry of the failure.
		text, ok := strings.CutPrefix(message, "Failed to re-uploaded the file ")
		if i := strings.Index(text, ": "); ok && i > 0 {
			c.failedFiles[text[:i]] = struct{}{}
		}
	}
}

// checkFailures are the numbers of the chunks that have failed to upload again, of the
// files of the revisions that have failed to upload again and of the chunks that have
// failed to read.
type checkFailures struct {
	rewrites int
	files    int
	reads    int
}

// failed returns the numbers of the failures of the check.
func (c *checkCounter) failed() checkFailures {
	c.mu.Lock()
	defer c.mu.Unlock()
	return checkFailures{
		rewrites: len(c.failedRewrites),
		files:    len(c.failedFiles),
		reads:    len(c.failedReads),
	}
}

// unmasked returns the message of the last entry of the level ERROR as duplicacy has
// written it when err holds the *Error of that entry, and "" otherwise.
func (c *checkCounter) unmasked(err error) string {
	e, ok := errors.AsType[*Error](err)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !ok || e.LogID != c.lastLogID {
		return ""
	}
	return c.lastMessage
}

// result returns the counts as a CheckResult without the duration.
func (c *checkCounter) result() *CheckResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	return &CheckResult{
		Revisions:       c.revisions,
		MissingChunks:   int64(len(c.missing)),
		CorruptedChunks: int64(len(c.corrupted)),
		EmptyChunks:     int64(len(c.empty)),
		CorruptedFiles:  c.files,
		Resurrected:     int64(len(c.resurrected)),
		Rewritten:       int64(len(c.rewritten)),
	}
}

// chunkIDOf returns the chunk ID, a run of lowercase hexadecimal digits, that message
// holds right after before and right before after, and false for a message of another
// form.
func chunkIDOf(message, before, after string) (string, bool) {
	rest, ok := strings.CutPrefix(message, before)
	if !ok {
		return "", false
	}
	end := strings.IndexFunc(rest, func(r rune) bool {
		return !strings.ContainsRune("0123456789abcdef", r)
	})
	if end <= 0 || !strings.HasPrefix(rest[end:], after) {
		return "", false
	}
	return rest[:end], true
}

// checkSettings returns the settings of opts over the defaults and checks them; op names
// the method in the errors.
func (s *Session) checkSettings(op string, opts []CheckOption) (checkOptions, error) {
	o := checkOptions{threads: s.threads}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	// duplicacy would check a repeated revision again and count it twice.
	slices.Sort(o.revisions)
	o.revisions = slices.Compact(o.revisions)
	switch {
	case o.all && o.id != "":
		return o, fmt.Errorf("%s of all IDs takes no ID", op)
	case (o.stats || o.tabular) && (len(o.revisions) > 0 || o.id != ""):
		return o, fmt.Errorf("%s statistics check all revisions and take no revisions or ID",
			op)
	case slices.ContainsFunc(o.revisions, func(r int) bool { return r < 1 }):
		return o, fmt.Errorf("%s revisions must be at least 1", op)
	case o.threads < 1:
		return o, fmt.Errorf("%s threads must be at least 1", op)
	case o.threads > s.threads:
		return o, fmt.Errorf("%s threads must be at most the storage threads %d", op,
			s.threads)
	}
	return o, nil
}

// Check checks the revisions of the storage with CheckSnapshots of duplicacy, as the
// command check of the duplicacy CLI without -resurrect and -rewrite does: by default
// the existence of the chunks of all the revisions of the snapshot ID of the session by
// the listing of the storage, without a download of the data. The options select the
// revisions and the snapshot IDs and add the downloads of WithFiles and WithChunks;
// WithStats and WithTabular check all the revisions of all the snapshot IDs, so
// WithCheckRevisions and WithCheckID are an error with them. WithResurrect and
// WithRewrite are an error: Repair takes them.
//
// The storage is not changed: before duplicacy is called, a snapshot ID that the storage
// lacks gives ErrSnapshotNotFound and a revision of WithCheckRevisions that it lacks
// gives ErrRevisionNotFound, as the check of duplicacy would create the directory of the
// snapshot ID. With WithAllIDs, WithStats or WithTabular duplicacy lists the snapshot IDs
// and their revisions itself: a missing snapshot ID of the session is not an error, and
// a revision of WithAllIDs that it does not find is ErrRevisionNotFound. Otherwise a
// snapshot ID without revisions gives an empty result before duplicacy runs. A check of
// chunks writes the IDs of the verified chunks to the local snapshot cache only. The
// statistics and the rest of the output of duplicacy go to the log of the session.
//
// The damage found, which is missing, corrupted or empty chunks or corrupted files, gives
// the result with the counts and an error that is ErrCheckFailed for errors.Is, and the
// *Error of the Exception for errors.As when duplicacy has panicked on the damage; the
// files that fail to verify are damage even when duplicacy reports success. Any other
// error comes with a nil result: the invalid options, the cancellation, and a failure of
// the storage that duplicacy reports, such as a failed listing, a chunk that fails to
// download or whose existence fails to check, also with WithCheckPersist, even after
// some damage is counted. duplicacy itself reports a chunk whose lookup by the file
// information fails as missing, so such a failure is damage until a new check.
//
// A done ctx stops the check at the next check of duplicacy with an error that wraps
// ctx.Err(). The listings of the snapshot IDs and of the revisions before the check are
// retried on transient errors as the attempts of Open are, and the check itself is not.
// Check, Repair, Revisions, Files, Backup, Prune and Close of a session must not run at
// the same time.
func (s *Session) Check(ctx context.Context, opts ...CheckOption) (*CheckResult, error) {
	o, err := s.checkSettings(opCheck, opts)
	if err != nil {
		return nil, err
	}
	if o.resurrect || o.rewrite {
		return nil, errors.New("check does not repair the storage, Repair does")
	}
	return s.check(ctx, opCheck, o)
}

// Repair is Check with the repairs of the storage, as the command check of the duplicacy
// CLI with -resurrect or -rewrite does; one of them is required. WithResurrect turns the
// fossils that the checked revisions reference and that replace their missing chunks
// back into chunks; it looks for the fossils itself and does not work with WithFiles,
// whose check duplicacy makes without the fossils. WithRewrite uploads again the
// downloaded chunks with recoverable corruption, so it requires WithFiles or WithChunks;
// only a storage with erasure coding has such chunks; duplicacy turns such a chunk into a
// fossil before the upload, so a chunk that fails to upload again gives an error with a
// nil result, and Repair with WithResurrect brings the fossil back; a file of a revision
// that fails to upload again gives such an error too. The result counts the repairs as
// well; the rest is as with Check.
func (s *Session) Repair(ctx context.Context, opts ...CheckOption) (*CheckResult, error) {
	o, err := s.checkSettings(opRepair, opts)
	if err != nil {
		return nil, err
	}
	switch {
	case !o.resurrect && !o.rewrite:
		return nil, errors.New("repair requires resurrect or rewrite")
	case o.resurrect && o.files:
		return nil, errors.New("repair resurrect does not work with files")
	case o.rewrite && !o.files && !o.chunks:
		return nil, errors.New("repair rewrite requires files or chunks")
	}
	// duplicacy resurrects only the fossils that it has searched for.
	o.fossils = o.fossils || o.resurrect
	return s.check(ctx, opRepair, o)
}

// check runs CheckSnapshots of duplicacy as the operation op with the settings o, see
// Check.
func (s *Session) check(
	ctx context.Context, op string, o checkOptions,
) (*CheckResult, error) {
	start := time.Now()
	id := o.id
	if id == "" {
		id = s.preference.SnapshotID
	}
	// With all the IDs, the statistics or the table duplicacy lists the snapshot IDs of
	// the storage, so it creates no directory.
	if !o.all && !o.stats && !o.tabular {
		revisions, err := s.checkSelection(ctx, op, id, o.revisions)
		if err != nil {
			return nil, err
		}
		if len(revisions) == 0 {
			// duplicacy would list them again, without the retries, to check none.
			return &CheckResult{Duration: time.Since(start)}, nil
		}
		// Without the revisions duplicacy would list them again, without the retries.
		o.revisions = revisions
	}
	if o.chunks {
		if err := s.dropNullVerifiedChunks(); err != nil {
			return nil, fmt.Errorf("%s: %w", op, err)
		}
	}
	if o.all {
		id = ""
	}
	counter := newCheckCounter()
	passed := false
	err := s.operate(ctx, &work{op: op, c: newCollector(),
		f: func(manager *duplicacy.BackupManager) error {
			logFunction := duplicacy.LogFunction
			duplicacy.LogFunction = func(level int, logID, message string) {
				counter.observe(level, logID, message)
				if logFunction != nil {
					logFunction(level, logID, message)
				}
			}
			defer func() {
				duplicacy.LogFunction = logFunction
				// CheckSnapshots leaves there the save of the verified chunks, which it
				// has already made.
				duplicacy.RunAtError = doNothing
			}()
			passed = manager.SnapshotManager.CheckSnapshots(id, o.revisions, "", o.stats,
				o.tabular, o.files, o.chunks, o.fossils, o.resurrect, o.rewrite, o.threads,
				o.persist)
			return nil
		}})
	result := counter.result()
	result.Duration = time.Since(start)
	return checkOutcome(op, err, counter.unmasked(err), passed, result, counter.failed())
}

// checkOutcome returns the result and the error of the check as the operation op from
// the error err of the operation, the message raw of its *Error before the mask of the
// password or "" when it is not known, the verdict passed of CheckSnapshots, the counts
// of result and the failures failed.
func checkOutcome(
	op string, err error, raw string, passed bool, result *CheckResult,
	failed checkFailures,
) (*CheckResult, error) {
	// The fossils and the files left matter more than the rest, as the next check finds
	// them damaged, and a failed read leaves the counts of the damage unverified.
	for _, failure := range []struct {
		count int
		text  string
	}{
		{failed.rewrites, "chunks failed to upload again, their fossils stay"},
		{failed.files, "files of revisions failed to upload again"},
		{failed.reads, "chunks failed to read, the check is incomplete"},
	} {
		if failure.count == 0 {
			continue
		}
		text := fmt.Sprintf("%s: %d %s", op, failure.count, failure.text)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", text, err)
		}
		return nil, errors.New(text)
	}
	e, ok := errors.AsType[*Error](err)
	message := raw
	if ok && message == "" {
		message = e.Message
	}
	switch {
	case ok && e.LogID == logIDSnapshotNotExist:
		return nil, &checkRevisionError{op: op, revision: revisionOf(message), err: e}
	case ok && verdictPanic(e.LogID, message, result):
		return result, &checkFailedError{op: op, result: result, err: e}
	case err != nil:
		return nil, err
	case !passed || result.damaged():
		return result, &checkFailedError{op: op, result: result}
	}
	return result, nil
}

// verdictPanic tells whether the panic of duplicacy with the entry of logID and message
// is the verdict of the check on damage: the entry counts damage itself or is the summary
// of the empty chunks, or it is the summary of the listing or of the downloads or the
// failed load of the chunks of a revision and damage has been counted. A panic of
// another entry, such as a failed listing or download, is a failure of the storage,
// whatever damage has been counted.
func verdictPanic(logID, message string, result *CheckResult) bool {
	entry := newCheckCounter()
	entry.observe(duplicacy.ERROR, logID, message)
	if entry.result().damaged() || (logID == logIDSnapshotCheck &&
		strings.HasSuffix(message, " chunks have a size of 0")) {
		return true
	}
	switch logID {
	case logIDSnapshotCheck, logIDSnapshotVerify, logIDSnapshotChunk:
		return result.damaged()
	}
	return false
}

// revisionOf returns the revision in the message of SNAPSHOT_NOT_EXIST, "Snapshot %s at
// revision %d does not exist", and 0 for a message of another form.
func revisionOf(message string) int {
	i := strings.LastIndex(message, " at revision ")
	if i < 0 {
		return 0
	}
	text, ok := strings.CutSuffix(message[i+len(" at revision "):], " does not exist")
	revision, err := strconv.Atoi(text)
	if !ok || err != nil {
		return 0
	}
	return revision
}

// checkSelection returns the revisions of the check of the snapshot ID id: revisions,
// or all the revisions of id when revisions is empty. It fails when the storage lacks id
// or one of revisions, before the check of duplicacy creates the directory of the
// snapshot ID. The listings are retried as the attempts of Open are.
func (s *Session) checkSelection(
	ctx context.Context, op, id string, revisions []int,
) ([]int, error) {
	found := false
	missing := 0
	var numbers []int
	err := s.readAttempts(ctx, op, func(manager *duplicacy.BackupManager) error {
		found, missing, numbers = false, 0, nil
		ids, err := manager.SnapshotManager.ListSnapshotIDs()
		if err != nil {
			return err
		}
		if !slices.Contains(ids, id) {
			return nil
		}
		found = true
		numbers, err = manager.SnapshotManager.ListSnapshotRevisions(id)
		if err != nil {
			return err
		}
		for _, revision := range revisions {
			if !slices.Contains(numbers, revision) {
				missing = revision
				return nil
			}
		}
		return nil
	})
	switch {
	case err != nil:
		return nil, err
	case !found:
		return nil, fmt.Errorf("%s: snapshot ID %s: %w", op, id, ErrSnapshotNotFound)
	case missing > 0:
		return nil, &checkRevisionError{op: op, revision: missing}
	case len(revisions) > 0:
		return revisions, nil
	}
	return numbers, nil
}

// HasVerifiedChunks tells whether the snapshot cache of the session holds the IDs of the
// chunks that an earlier check of chunks has verified, which the next check of chunks
// skips. It is false, a full pass of the next check, when the file verified_chunks of the
// cache is missing, is not valid JSON or holds no chunk, as duplicacy then skips none;
// any other failure of the read is an error. The file is local, the storage is not read.
func (s *Session) HasVerifiedChunks() (bool, error) {
	content, err := os.ReadFile(s.verifiedChunksPath())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read verified chunks: %w", err)
	}
	var chunks map[string]int64
	if json.Unmarshal(content, &chunks) != nil {
		return false, nil
	}
	return len(chunks) > 0, nil
}

// verifiedChunksPath returns the path of the file verified_chunks of the snapshot cache
// of the session.
func (s *Session) verifiedChunksPath() string {
	return filepath.Join(s.stateDir, preferenceDir, "cache", s.preference.Name,
		verifiedChunksFile)
}

// dropNullVerifiedChunks removes the file verified_chunks of the snapshot cache when it
// holds the JSON null: duplicacy would read it as a nil map and fail on the first
// verified chunk, and without the file it verifies all the chunks, the full pass that
// HasVerifiedChunks tells of.
func (s *Session) dropNullVerifiedChunks() error {
	name := s.verifiedChunksPath()
	content, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read verified chunks: %w", err)
	}
	var chunks map[string]int64
	if json.Unmarshal(content, &chunks) != nil || chunks != nil {
		return nil
	}
	if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove verified chunks: %w", err)
	}
	return nil
}
