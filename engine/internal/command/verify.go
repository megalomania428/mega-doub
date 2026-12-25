// cspell:ignore duplicacy

// Package command is documented in command.go.
package command

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/pkg/artifact"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/units"
)

// operationVerify is the command verify and its operation in the records storage
// operation failed, revision not found and restore refused.
const operationVerify = "verify"

// The msg of the records of verify and of its test restore.
const (
	msgVerifyCompleted = "verify completed"
	msgVerifyFailed    = "verify failed"
	msgArtifactFailed  = "artifact failed"
	msgArtifactSkipped = "artifact skipped"
	msgNothingVerified = "nothing verified"
	msgCleanupFailed   = "test restore cleanup failed"
	msgReportFailed    = "report write failed"
)

// The results of an artifact and of a whole test restore in the report of verify.
const (
	resultOK      = "ok"
	resultFailed  = "failed"
	resultSkipped = "skipped"
)

// reasonBudget is the reason of a fresh artifact that exceeds the remaining budget.
const reasonBudget = "exceeds the remaining budget"

// reasonNothing is the reason of a selected artifact of a test restore that restores
// nothing.
const reasonNothing = "nothing restored"

// pathsPerPattern is the most paths in one pattern of the random files of a test
// restore: the number of the patterns grows with the files, the size of each one is
// bounded.
const pathsPerPattern = 1000

// verifyDirPrefix is the prefix of the directory of a test restore under
// global.restore_dir.
const verifyDirPrefix = ".verify-"

// errNoRevisions is the error of a test restore of the latest revision of a storage
// without revisions.
var errNoRevisions = errors.New("no revisions")

// shuffle shuffles the candidates of the random files of a test restore, a variable of
// the package for its tests.
var shuffle = rand.Shuffle

// verifyResult is the result of a test restore and the report of verify in JSON.
type verifyResult struct {
	Revision int `json:"revision"`
	// RevisionBytes is the volume of the revision: the size from its metadata, the sum
	// of the sizes of its regular files without it.
	RevisionBytes int64  `json:"revision_bytes"`
	Budget        string `json:"budget"`
	// BudgetBytes is the budget in bytes, -1 for the whole revision.
	BudgetBytes int64 `json:"budget_bytes"`
	// Files counts the selected entries except directories, Bytes the sizes of the
	// selected regular files.
	Files int64 `json:"files"`
	Bytes int64 `json:"bytes"`
	// FailedFiles is the number of the selected entries that differ from the revision
	// after the restore, RestoreFailedFiles the number of the files that the restore
	// reports as not restored.
	FailedFiles        int              `json:"failed_files"`
	RestoreFailedFiles int64            `json:"restore_failed_files"`
	Artifacts          []artifactResult `json:"artifacts"`
	FilesFailed        []fileFailure    `json:"files_failed"`
	Warnings           []string         `json:"warnings"`
	DurationMS         int64            `json:"duration_ms"`
	Result             string           `json:"result"`
	// cleanupFailed tells that the directory of the restore is left behind.
	cleanupFailed bool
}

// cleanupError is an error of testRestore without a result after which the directory
// of the restore is left behind; its text and its chain are those of err.
type cleanupError struct {
	err error
}

func (e *cleanupError) Error() string { return e.err.Error() }

func (e *cleanupError) Unwrap() error { return e.err }

// restoreRevision and removeRestoreDir restore the revision and remove the directory of
// a test restore; a test replaces them to fail the restore and the removal.
var (
	restoreRevision  = (*dup.Session).Restore
	removeRestoreDir = dump.RemoveAll
)

// artifactResult is the result of one artifact: ok, failed with the error or skipped
// with the reason.
type artifactResult struct {
	Target string `json:"target"`
	Source string `json:"source"`
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Size   int64  `json:"size"`
	Result string `json:"result"`
	Error  string `json:"error,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// fileFailure is a selected entry that differs from the revision after the restore.
type fileFailure struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

// verifyBudgetProblem returns the problem of the budget of verify taken from
// check.test_restore_bytes, "" for a valid one: a zero size or share and a share above
// 100% are rejected, as the flag --bytes rejects them.
func verifyBudgetProblem(b units.Budget) string {
	switch {
	case b.Kind != units.BudgetAll && b.Value <= 0:
		return "must be greater than zero for the command verify"
	case b.Kind == units.BudgetShare && b.Value > 10000:
		return "must not exceed 100% for the command verify"
	}
	return ""
}

// verify runs the command verify with the storage without the run lock: the test
// restore of testRestore of the revision number, the latest one for 0, under budget.
// The session opens with global.copy_dir, which guards the restore, and storage.threads.
// A result without failures is the record verify completed with the exit code 0, a
// failure of a file or an artifact is the record verify failed with the same fields and
// the exit code 6. A storage without revisions is the record no revisions with the exit
// code 3; a revision that the storage lacks, a forbidden directory and other failures
// are reported by failed. A directory of the restore left behind turns the exit code 0
// into 3. With report the result goes there as JSON after the record; a failed write is
// the record report write failed and turns the exit code 0 into 2. A cancellation after
// the result gives the exit code 4 without the report.
func (sr storageRun) verify(ctx context.Context, number int, budget units.Budget,
	report string) int {
	c := sr.loaded.Config
	// jscpd:ignore-start
	sr.operation = operationOpen
	sr.read = true
	sr.options = []dup.SessionOption{dup.WithCopyDir(c.Global.CopyDir),
		dup.WithThreads(c.Storage.Threads)}
	if sr.progress != nil {
		sr.options = append(sr.options, withProgress(sr.progress, c.Global.Progress...))
	}
	// jscpd:ignore-end
	return sr.run(ctx, func(ctx context.Context, session *dup.Session) int {
		result, err := sr.testRestore(ctx, session, number, budget)
		if errors.Is(err, errNoRevisions) {
			sr.logger.Error(msgNoRevisions, sr.storageAttrs()...)
			return model.ExitStorage
		}
		if err != nil {
			return sr.failed(ctx, stepFailure{operation: operationVerify, err: err,
				session: session})
		}
		code := model.ExitOK
		if result.Result == resultFailed {
			code = model.ExitVerify
			sr.logger.Error(msgVerifyFailed, result.attrs()...)
		} else {
			sr.logger.Info(msgVerifyCompleted, result.attrs()...)
		}
		if ctx.Err() != nil {
			return model.ExitInterrupted
		}
		if result.cleanupFailed && code == model.ExitOK {
			code = model.ExitStorage
		}
		if report == "" {
			return code
		}
		if err := writeJSON(ctx, report, result); err != nil {
			if ctx.Err() != nil {
				return model.ExitInterrupted
			}
			sr.logger.Error(msgReportFailed, "report", report, "error", err.Error())
			if code == model.ExitOK {
				code = model.ExitConfig
			}
		}
		return code
	})
}

// testRestore restores a part of the revision number of the open session, the latest
// one for 0, under budget into a new directory under global.restore_dir, checks it and
// removes the directory on every return, also on a panic. The budget goes first to the
// fresh artifacts of every source, an artifact above the remaining budget is skipped with
// a warning, and the rest to random regular files; -1 restores the whole revision. A
// selection without content restores nothing: its artifacts are skipped and it gives
// the warning nothing verified.
// The restored entries are compared with the revision by their type and size, then
// every artifact whose entries are all restored is checked by its kind. The records
// artifact failed and artifact skipped tell the failures and the skips; the result
// tells all of them. A storage without revisions gives errNoRevisions; the errors of
// the storage, of the restore and of the directory, and ctx.Err() of a cancellation
// during the checks give no result, wrapped in a *cleanupError when the directory of
// the restore is left behind.
func (sr storageRun) testRestore(ctx context.Context, session *dup.Session, number int,
	budget units.Budget) (result *verifyResult, err error) {
	start := time.Now()
	defer func() {
		if result != nil {
			result.finish(time.Since(start))
		}
	}()
	revisions, err := session.Revisions(ctx)
	if err != nil {
		return nil, err
	}
	rev, err := pickRevision(revisions, number)
	if err != nil {
		return nil, err
	}
	entries, err := session.Files(ctx, rev.Number)
	if err != nil {
		return nil, err
	}
	files := artifactFiles(entries)
	volume := rev.Bytes
	if volume == 0 {
		volume = contentBytes(files)
	}
	limit := budgetBytes(budget, volume)
	types := artifact.ConfigTypes(sr.loaded.Config)
	all := artifact.Artifacts(files, types)
	sel := selectFiles(files, all, artifact.Fresh(files, types), limit)
	result = &verifyResult{Revision: rev.Number, RevisionBytes: volume,
		Budget: budget.String(), BudgetBytes: limit, Files: sel.files, Bytes: sel.bytes,
		Artifacts: []artifactResult{}, FilesFailed: []fileFailure{}, Warnings: []string{}}
	for _, a := range sel.skipped {
		sr.logger.Warn(msgArtifactSkipped, "path", a.Path, "reason", reasonBudget)
		result.Artifacts = append(result.Artifacts,
			artifactEntry(a, resultSkipped, "", reasonBudget))
		result.Warnings = append(result.Warnings, a.Path+" "+reasonBudget)
	}
	if sel.bytes == 0 {
		// No patterns would restore the whole revision, and duplicacy fails the restore
		// of entries without content.
		for _, a := range all {
			if sel.covers(a) {
				sr.logger.Warn(msgArtifactSkipped, "path", a.Path, "reason", reasonNothing)
				result.Artifacts = append(result.Artifacts,
					artifactEntry(a, resultSkipped, "", reasonNothing))
				result.Warnings = append(result.Warnings, a.Path+" "+reasonNothing)
			}
		}
		sr.logger.Warn(msgNothingVerified, "revision", rev.Number)
		result.Warnings = append(result.Warnings, msgNothingVerified)
		return result, nil
	}
	dir, err := sr.verifyDir()
	if err != nil {
		return nil, err
	}
	defer func() {
		if rmErr := removeRestoreDir(dir); rmErr != nil {
			sr.logger.Error(msgCleanupFailed, "dir", dir, "error", rmErr.Error())
			if result != nil {
				result.cleanupFailed = true
				result.Warnings = append(result.Warnings,
					msgCleanupFailed+": "+rmErr.Error())
			} else if err != nil {
				err = &cleanupError{err: err}
			}
		}
	}()
	restored, err := restoreRevision(session, ctx, rev.Number, dir,
		dup.WithPatterns(sel.patterns()...), dup.WithIgnoreOwner(true),
		dup.WithPersist(true), dup.WithRestoreThreads(sr.loaded.Config.Storage.Threads))
	if err != nil && !errors.Is(err, dup.ErrFilesNotRestored) {
		return nil, err
	}
	if restored != nil {
		result.RestoreFailedFiles = restored.Failed
	}
	if err := sr.checkRestored(ctx, dir, files, all, sel, result); err != nil {
		return nil, err
	}
	return result, nil
}

// verifyDir creates the directory of a test restore under global.restore_dir, which it
// creates with the mode 0700 when it is missing, and returns its path without links:
// duplicacy cleans the path of the restore, which with a link before .. leads
// elsewhere than the path that the system resolves.
func (sr storageRun) verifyDir() (string, error) {
	parent := sr.loaded.Config.Global.RestoreDir
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(parent, verifyDirPrefix)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		_ = os.Remove(dir)
		return "", err
	}
	return resolved, nil
}

// checkRestored compares the selected entries of files under dir with the revision and
// then checks every artifact of all that sel covers, in the order of all. A failed
// entry is the record artifact failed with the kind of its artifact and fails the
// artifact without its check; an artifact whose check cannot read the version of its
// format is the record artifact skipped. It returns ctx.Err() of a cancellation before
// or during a check. The directories under dir first get the mode 0700: duplicacy
// restores their modes, also those without search for the owner, which a tree from an
// archive may hold.
func (sr storageRun) checkRestored(ctx context.Context, dir string, files []artifact.File,
	all []artifact.Artifact, sel restoreSelection, result *verifyResult) error {
	dump.Unlock(dir)
	owners := map[string]artifact.Artifact{}
	for _, a := range all {
		for _, f := range a.Files {
			owners[f.Path] = a
		}
	}
	broken := map[string]string{}
	for _, f := range files {
		if !sel.entries[f.Path] {
			continue
		}
		err := compareEntry(dir, f)
		if err == nil {
			continue
		}
		a := owners[f.Path]
		sr.logger.Error(msgArtifactFailed, "path", f.Path, "kind", a.Kind,
			"error", err.Error())
		result.FilesFailed = append(result.FilesFailed,
			fileFailure{Path: f.Path, Error: err.Error()})
		if _, ok := broken[a.Path]; !ok && a.Path != "" {
			broken[a.Path] = err.Error()
		}
	}
	for _, a := range all {
		if !sel.covers(a) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if text, ok := broken[a.Path]; ok {
			result.Artifacts = append(result.Artifacts, artifactEntry(a, resultFailed, text, ""))
			continue
		}
		err := artifact.Verify(ctx, a.Kind, filepath.Join(dir, filepath.FromSlash(a.Path)))
		switch {
		case err == nil:
			result.Artifacts = append(result.Artifacts, artifactEntry(a, resultOK, "", ""))
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, artifact.ErrUnsupported):
			sr.logger.Warn(msgArtifactSkipped, "path", a.Path, "reason", err.Error())
			result.Artifacts = append(result.Artifacts,
				artifactEntry(a, resultSkipped, "", err.Error()))
			result.Warnings = append(result.Warnings, a.Path+" "+err.Error())
		default:
			sr.logger.Error(msgArtifactFailed, "path", a.Path, "kind", a.Kind,
				"error", err.Error())
			result.Artifacts = append(result.Artifacts,
				artifactEntry(a, resultFailed, err.Error(), ""))
		}
	}
	return nil
}

// compareEntry compares the entry f of a revision restored under dir with the revision:
// it has to exist with the same type, a regular file with the same size.
func compareEntry(dir string, f artifact.File) error {
	info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(f.Path)))
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("not restored")
	}
	if err != nil {
		return err
	}
	want := f.Mode.Type()
	if isDirEntry(f) {
		want = fs.ModeDir
	}
	if got := info.Mode().Type(); got != want {
		return fmt.Errorf("type %v, want %v", got, want)
	}
	if want == 0 && info.Size() != f.Size {
		return fmt.Errorf("size %d, want %d", info.Size(), f.Size)
	}
	return nil
}

// pickRevision returns the revision number of revisions, the last one for 0. No
// revisions for 0 give errNoRevisions, a missing number dup.ErrRevisionNotFound.
func pickRevision(revisions []dup.Revision, number int) (dup.Revision, error) {
	if number == 0 {
		if len(revisions) == 0 {
			return dup.Revision{}, errNoRevisions
		}
		return revisions[len(revisions)-1], nil
	}
	i := slices.IndexFunc(revisions, func(r dup.Revision) bool { return r.Number == number })
	if i < 0 {
		return dup.Revision{}, fmt.Errorf("%w: %d", dup.ErrRevisionNotFound, number)
	}
	return revisions[i], nil
}

// budgetBytes returns the bytes of the budget b for a revision of volume bytes, -1 for
// the whole revision; a share is rounded down.
func budgetBytes(b units.Budget, volume int64) int64 {
	switch b.Kind {
	case units.BudgetAll:
		return -1
	case units.BudgetShare:
		// The parts keep the product within int64 for any volume.
		return volume/10000*b.Value + volume%10000*b.Value/10000
	}
	return b.Value
}

// artifactFiles returns the entries of a revision as the files of package artifact.
func artifactFiles(entries []dup.File) []artifact.File {
	files := make([]artifact.File, len(entries))
	for i, e := range entries {
		files[i] = artifact.File{Path: e.Path, Size: e.Size, ModTime: e.Time, Mode: e.Mode}
	}
	return files
}

// contentBytes returns the sum of the sizes of the regular files of files.
func contentBytes(files []artifact.File) int64 {
	var n int64
	for _, f := range files {
		if f.Mode.IsRegular() && !isDirEntry(f) {
			n += f.Size
		}
	}
	return n
}

// isDirEntry tells whether the entry f of a revision is a directory.
func isDirEntry(f artifact.File) bool {
	return f.Mode.IsDir() || strings.HasSuffix(f.Path, "/")
}

// restoreSelection is the choice of the entries of a revision for a test restore.
type restoreSelection struct {
	// all restores the whole revision.
	all bool
	// whole tells that every regular file of the revision is selected, so the restore
	// needs no patterns.
	whole bool
	// entries are the paths of the selected entries, those of directories end with /.
	entries map[string]bool
	// roots are the paths of the taken fresh artifacts, excluded those of the artifacts
	// nested in them that the selection does not take, random the paths of the random
	// files.
	roots, excluded, random []string
	// parents are the directories above the roots that are links, which duplicacy does
	// not create for a link.
	parents []string
	// skipped are the fresh artifacts above the remaining budget.
	skipped []artifact.Artifact
	// files counts the selected entries except directories, bytes the sizes of the
	// selected regular files.
	files, bytes int64
}

// selectFiles selects the entries of files, a revision with its artifacts all and
// fresh, for a budget of limit bytes, the whole revision for a negative limit. The fresh
// artifacts go first in their order, each one whole while its regular files fit into
// the remaining budget and skipped otherwise; then the regular files that are not
// selected yet go in the order of shuffle, each one that fits. A selection of all the
// regular files is whole and selects every entry of the revision.
func selectFiles(files []artifact.File, all, fresh []artifact.Artifact,
	limit int64) restoreSelection {
	s := restoreSelection{entries: map[string]bool{}}
	if limit < 0 {
		s.all = true
		for _, f := range files {
			s.add(f)
		}
		return s
	}
	remaining := limit
	taken, parents := map[string]bool{}, map[string]bool{}
	for _, a := range fresh {
		size := contentBytes(a.Files)
		if size > remaining {
			s.skipped = append(s.skipped, a)
			continue
		}
		remaining -= size
		taken[a.Path] = true
		s.roots = append(s.roots, a.Path)
		for _, f := range a.Files {
			s.add(f)
		}
		if len(a.Files) == 1 && a.Files[0].Mode&fs.ModeSymlink != 0 {
			for i := range len(a.Path) {
				if p := a.Path[:i+1]; a.Path[i] == '/' && !parents[p] {
					parents[p] = true
					s.parents = append(s.parents, p)
				}
			}
		}
	}
	for _, a := range all {
		if taken[a.Path] {
			continue
		}
		for _, root := range s.roots {
			if strings.HasPrefix(a.Path, root+"/") {
				s.excluded = append(s.excluded, a.Path)
				break
			}
		}
	}
	var candidates []artifact.File
	for _, f := range files {
		if f.Mode.IsRegular() && !s.entries[f.Path] {
			candidates = append(candidates, f)
		}
	}
	shuffle(len(candidates), func(i, j int) {
		candidates[i], candidates[j] = candidates[j], candidates[i]
	})
	for _, f := range candidates {
		if f.Size <= remaining {
			remaining -= f.Size
			s.random = append(s.random, f.Path)
			s.add(f)
		}
	}
	s.whole = len(s.random) == len(candidates)
	if s.whole {
		// The restore without patterns brings every entry, so all of them are compared.
		for _, f := range files {
			if !s.entries[f.Path] {
				s.add(f)
			}
		}
	}
	return s
}

// add selects the entry f.
func (s *restoreSelection) add(f artifact.File) {
	s.entries[f.Path] = true
	if isDirEntry(f) {
		return
	}
	s.files++
	if f.Mode.IsRegular() {
		s.bytes += f.Size
	}
}

// covers tells whether the selection holds every entry of the artifact a except its
// directories, which the restore of the entries under them creates. An artifact of
// directories only needs all of them.
func (s restoreSelection) covers(a artifact.Artifact) bool {
	dirs := true
	for _, f := range a.Files {
		if isDirEntry(f) {
			continue
		}
		dirs = false
		if !s.entries[f.Path] {
			return false
		}
	}
	if !dirs {
		return true
	}
	for _, f := range a.Files {
		if !s.entries[f.Path] {
			return false
		}
	}
	return len(a.Files) > 0
}

// patterns returns the patterns of duplicacy for the selection, none for the whole
// revision and for a whole selection, which selects every entry. The first pattern that
// matches a path decides: the random files come first, then the nested artifacts left
// out of the roots, except those whose pattern matches a selected entry, then the
// roots with all the entries under them and the directories above the roots that are
// links. After an exclusion duplicacy includes a path that no pattern matches, so the
// last pattern then excludes the rest.
func (s restoreSelection) patterns() []string {
	if s.all || s.whole {
		return nil
	}
	patterns := pathPatterns(s.random)
	for _, p := range s.excluded {
		pattern := treePattern(p)
		// regexp reads a byte of a path outside UTF-8 as U+FFFD, so the pattern may match
		// a selected entry too; then the nested artifact is restored as well.
		if s.matchesEntry(pattern) {
			continue
		}
		patterns = append(patterns, "e:"+pattern)
	}
	for _, p := range s.roots {
		patterns = append(patterns, "i:"+treePattern(p))
	}
	if len(s.parents) > 0 {
		quoted := make([]string, len(s.parents))
		for i, p := range s.parents {
			quoted[i] = quotePath(p)
		}
		patterns = append(patterns, "i:^(?:"+strings.Join(quoted, "|")+")$")
	}
	if len(s.excluded) > 0 {
		patterns = append(patterns, "e:(?s:.)")
	}
	return patterns
}

// matchesEntry tells whether the regular expression pattern matches the path of a
// selected entry.
func (s restoreSelection) matchesEntry(pattern string) bool {
	re := regexp.MustCompile(pattern)
	for p := range s.entries {
		if re.MatchString(p) {
			return true
		}
	}
	return false
}

// pathPatterns returns the patterns i: that include exactly paths, at most
// pathsPerPattern of them in one pattern. A pattern holds each of its directories once
// with its names, in the order of the directories: duplicacy formats the pattern of
// every match and tries the patterns one by one for every path, so the patterns stay
// short and few.
func pathPatterns(paths []string) []string {
	names := map[string][]string{}
	for _, p := range paths {
		i := strings.LastIndexByte(p, '/') + 1
		names[p[:i]] = append(names[p[:i]], quotePath(p[i:]))
	}
	var patterns, groups []string
	count := 0
	flush := func() {
		patterns = append(patterns, "i:^(?:"+strings.Join(groups, "|")+")$")
		groups, count = nil, 0
	}
	for _, dir := range slices.Sorted(maps.Keys(names)) {
		for rest := names[dir]; len(rest) > 0; {
			n := min(len(rest), pathsPerPattern-count)
			groups = append(groups,
				quotePath(dir)+"(?:"+strings.Join(rest[:n], "|")+")")
			rest, count = rest[n:], count+n
			if count == pathsPerPattern {
				flush()
			}
		}
	}
	if count > 0 {
		flush()
	}
	return patterns
}

// treePattern returns the regular expression of the entry p and of all the entries
// under it, also those with a line feed in the name.
func treePattern(p string) string {
	return "^" + quotePath(p) + "(?s:/.*)?$"
}

// quotePath returns regexp.QuoteMeta of the path p with \x{FFFD} for every byte outside
// UTF-8: regexp rejects such bytes in a pattern and reads them in a path as
// utf8.RuneError, so the pattern also matches the paths that differ from p in them.
func quotePath(p string) string {
	if utf8.ValidString(p) {
		return regexp.QuoteMeta(p)
	}
	var b strings.Builder
	for p != "" {
		r, n := utf8.DecodeRuneInString(p)
		if r == utf8.RuneError && n == 1 {
			b.WriteString(`\x{FFFD}`)
		} else {
			b.WriteString(regexp.QuoteMeta(p[:n]))
		}
		p = p[n:]
	}
	return b.String()
}

// artifactEntry returns the result of the artifact a.
func artifactEntry(a artifact.Artifact, result, text, reason string) artifactResult {
	return artifactResult{Target: a.Target, Source: a.Source, Path: a.Path, Kind: a.Kind,
		Size: a.Size, Result: result, Error: text, Reason: reason}
}

// finish sets the duration d, the number of the failed files and the result.
func (r *verifyResult) finish(d time.Duration) {
	r.DurationMS = d.Milliseconds()
	r.FailedFiles = len(r.FilesFailed)
	r.Result = resultOK
	if r.FailedFiles > 0 || r.RestoreFailedFiles > 0 || r.count(resultFailed) > 0 {
		r.Result = resultFailed
	}
}

// count returns the number of the artifacts with the result.
func (r *verifyResult) count(result string) int {
	n := 0
	for _, a := range r.Artifacts {
		if a.Result == result {
			n++
		}
	}
	return n
}

// attrs returns the fields of the records verify completed and verify failed.
func (r *verifyResult) attrs() []any {
	return []any{"revision", r.Revision, "revision_bytes", r.RevisionBytes,
		"budget", r.Budget, "budget_bytes", r.BudgetBytes, "files", r.Files,
		"bytes", r.Bytes, "failed_files", r.FailedFiles,
		"restore_failed_files", r.RestoreFailedFiles, "artifacts", len(r.Artifacts),
		"artifacts_failed", r.count(resultFailed),
		"artifacts_skipped", r.count(resultSkipped), "warnings", len(r.Warnings),
		"duration_ms", r.DurationMS}
}

// writeJSON writes value as JSON to path through a temporary file with the mode 0600
// in the directory of path, which has to exist, replaces a file at path and syncs the
// directory. A cancellation of ctx before the replacement leaves path as it is and
// gives ctx.Err().
func writeJSON(ctx context.Context, path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	// After the rename the temporary file is gone.
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(append(data, '\n'))
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		return err
	}
	// jscpd:ignore-start
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
	// jscpd:ignore-end
}
