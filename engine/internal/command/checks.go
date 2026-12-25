// cspell:ignore doub duplicacy

// Package command is documented in command.go.
package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/units"
)

// The msg of the records of the checks of backup.
const (
	msgCheckCompleted    = "check completed"
	msgCheckFailed       = "check failed"
	msgCheckSkipped      = "check skipped"
	msgCheckStateIgnored = "check state ignored"
	msgCheckStateFailed  = "check state write failed"
)

// The levels of the checks of backup in their order: the values of the field
// check_level of their records and the keys of check.json.
const (
	levelAfterBackup  = "after_backup"
	levelAllRevisions = "all_revisions"
	levelTestRestore  = "test_restore"
	levelChunks       = "chunks"
	levelFiles        = "files"
)

// levelNames are the levels of the checks of backup in their order.
var levelNames = []string{levelAfterBackup, levelAllRevisions, levelTestRestore,
	levelChunks, levelFiles}

// reasonNotDue is the reason of a level whose period has not passed since its last
// success.
const reasonNotDue = "the period has not passed"

// noRevisionsChecked is the error of the record check failed of a level whose check
// has found no revision, such as after the revisions were removed during the run.
const noRevisionsChecked = "no revision was checked"

// The reasons of an expensive level that runs only with
// --accept-large-expensive-downloads.
const (
	reasonFiles          = "checking the files downloads the whole new revision"
	reasonWholeRestore   = "the test restore downloads the whole revision"
	reasonNoVerified     = "no verified chunks"
	reasonNoChunksCheck  = "no successful chunks check"
	reasonVerifiedFailed = "the verified chunks are unreadable: "
)

// hintAccept is the field hint of an expensive level that does not run.
var hintAccept = "run '" + project.Name +
	" backup --accept-large-expensive-downloads' to allow it"

// checkStateFile is the file of the schedule of the checks of backup in
// global.state_dir, checkStateVersion the version of its content.
const (
	checkStateFile    = "check.json"
	checkStateVersion = 1
)

// checkState is the content of check.json: the last success of every level and the
// newest revision that the level chunks has covered.
type checkState struct {
	Version        int                        `json:"version"`
	Levels         map[string]checkLevelState `json:"levels"`
	ChunksRevision int                        `json:"chunks_revision"`
}

// checkLevelState is the state of one level: the start of the command backup whose
// level succeeded last.
type checkLevelState struct {
	LastSuccess time.Time `json:"last_success"`
}

// backupLevel is a level of the checks of backup: its name, whether the section check
// enables it and its period, zero for every backup.
type backupLevel struct {
	name    string
	enabled bool
	every   time.Duration
}

// backupLevels returns the levels of the section check in their order.
func (sr storageRun) backupLevels() []backupLevel {
	c := sr.loaded.Config.Check
	return []backupLevel{
		{name: levelAfterBackup, enabled: c.AfterBackup},
		{name: levelAllRevisions, enabled: c.AllRevisions, every: time.Duration(c.Every)},
		{name: levelTestRestore, enabled: c.TestRestore,
			every: time.Duration(c.TestRestoreEvery)},
		{name: levelChunks, enabled: c.Chunks, every: time.Duration(c.ChunksEvery)},
		{name: levelFiles, enabled: c.Files, every: time.Duration(c.FilesEvery)},
	}
}

// checks runs the enabled levels of the checks of backup in their order after the
// backup has created revision and returns their exit code by worseCode: 6 for a level
// without --accept-large-expensive-downloads or for a failed level with check.fail_run,
// 3 for a directory of the test restore left behind, otherwise 0. A failed level does
// not stop the next ones; a done ctx stops them with the exit code 4. check.enabled off
// runs nothing.
func (sr storageRun) checks(ctx context.Context, session *dup.Session, revision int) int {
	if !sr.loaded.Config.Check.Enabled {
		return model.ExitOK
	}
	state := sr.readCheckState()
	code := model.ExitOK
	for _, level := range sr.backupLevels() {
		if ctx.Err() != nil {
			return model.ExitInterrupted
		}
		if !level.enabled {
			continue
		}
		code = worseCode(code, sr.runLevel(ctx, session, state, level, revision))
	}
	if ctx.Err() != nil {
		return model.ExitInterrupted
	}
	return code
}

// runLevel runs level after the backup of revision and returns its exit code. A level
// with a period that has not passed since its last success in state is the record
// check skipped with the fields check_level, reason and last_success and the exit code
// 0. An expensive level without --accept-large-expensive-downloads is the record check
// skipped of the level error with the fields check_level, reason and hint and the exit
// code 6. A level that passes notes the start of the command in state, the level chunks
// also revision, and writes state to check.json. A ctx done after the reason is known
// gives the exit code 4 without a record.
func (sr storageRun) runLevel(ctx context.Context, session *dup.Session,
	state *checkState, level backupLevel, revision int) int {
	last, ok := state.Levels[level.name]
	if ok && level.every > 0 && !sr.due(last.LastSuccess, level.every) {
		sr.logger.Info(msgCheckSkipped, "check_level", level.name, "reason", reasonNotDue,
			"last_success", last.LastSuccess.Format(time.RFC3339))
		return model.ExitOK
	}
	reason := sr.expensive(session, state, level.name, revision)
	if ctx.Err() != nil {
		return model.ExitInterrupted
	}
	if reason != "" && !sr.acceptExpensive {
		sr.logger.Error(msgCheckSkipped, "check_level", level.name, "reason", reason,
			"hint", hintAccept)
		return model.ExitVerify
	}
	var passed bool
	var code int
	if level.name == levelTestRestore {
		passed, code = sr.testRestoreLevel(ctx, session, revision)
	} else {
		passed, code = sr.checkLevel(ctx, session, level.name, revision)
	}
	if passed {
		state.Levels[level.name] = checkLevelState{LastSuccess: sr.started.UTC()}
		if level.name == levelChunks {
			state.ChunksRevision = revision
		}
		sr.writeCheckState(ctx, state)
	}
	return code
}

// due tells that the period every has passed since last at the start of the command,
// with the slack of a twentieth of every for the jitter of a schedule. A last success
// after the start, such as after the clock went back, is due as well.
func (sr storageRun) due(last time.Time, every time.Duration) bool {
	return last.After(sr.started) || sr.started.Sub(last) >= every-every/20
}

// expensive returns the reason why the level needs --accept-large-expensive-downloads,
// "" for a level that runs without it: files always, test_restore with the budget -1
// and chunks by expensiveChunks.
func (sr storageRun) expensive(session *dup.Session, state *checkState, level string,
	revision int) string {
	c := sr.loaded.Config.Check
	switch level {
	case levelFiles:
		return reasonFiles
	case levelTestRestore:
		if units.Budget(c.TestRestoreBytes).Kind == units.BudgetAll {
			return reasonWholeRestore
		}
	case levelChunks:
		return expensiveChunks(session, state, revision, c.ChunksMaxRevisions)
	}
	return ""
}

// expensiveChunks returns why the level chunks after the backup of revision is
// expensive by T181, "" otherwise: the cache of the session has no verified chunks or
// fails to read them, state has no success of the level or one at revision or later,
// such as of a storage that was initialized again, or the level has covered a revision
// more than maxRevisions numbers before revision. The pass itself is always
// incremental: duplicacy adds the chunks that it checks to verified_chunks, which the
// level never resets.
func expensiveChunks(session *dup.Session, state *checkState,
	revision, maxRevisions int) string {
	verified, err := session.HasVerifiedChunks()
	switch {
	case err != nil:
		return reasonVerifiedFailed + err.Error()
	case !verified:
		return reasonNoVerified
	}
	if _, ok := state.Levels[levelChunks]; !ok || state.ChunksRevision >= revision {
		return reasonNoChunksCheck
	}
	if revision-state.ChunksRevision > maxRevisions {
		return fmt.Sprintf("more than %d new revisions", maxRevisions)
	}
	return ""
}

// checkLevel runs the level after_backup, all_revisions, chunks or files with
// check.threads threads, the persist of dup.WithCheckPersist and the revisions of
// storage.snapshot_id: revision for after_backup and files, all of them otherwise. It
// returns whether the level passed and its exit code. A result without damage is the
// record check completed, damage is the record check failed with the masked error and
// the exit code of failRun, and so is a result without revisions with the error
// noRevisionsChecked; an error without a result goes to levelError. A level that
// returns after ctx is done gives the exit code 4 without a record.
func (sr storageRun) checkLevel(ctx context.Context, session *dup.Session, level string,
	revision int) (bool, int) {
	c := sr.loaded.Config.Check
	opts := []dup.CheckOption{dup.WithCheckThreads(c.Threads), dup.WithCheckPersist(true)}
	switch level {
	case levelAfterBackup:
		opts = append(opts, dup.WithCheckRevisions(revision))
	case levelChunks:
		opts = append(opts, dup.WithChunks(true))
	case levelFiles:
		opts = append(opts, dup.WithFiles(true), dup.WithCheckRevisions(revision))
	}
	result, err := session.Check(ctx, opts...)
	if ctx.Err() != nil {
		return false, model.ExitInterrupted
	}
	if err != nil && !errors.Is(err, dup.ErrCheckFailed) {
		return false, sr.levelError(ctx, session, level, err)
	}
	if err != nil {
		sr.logger.Error(msgCheckFailed, append(checkCounts(level, result),
			"error", session.ErrorText(err))...)
		return false, sr.failRun()
	}
	if result.Revisions == 0 {
		sr.logger.Error(msgCheckFailed, append(checkCounts(level, result),
			"error", noRevisionsChecked)...)
		return false, sr.failRun()
	}
	sr.logger.Info(msgCheckCompleted, checkCounts(level, result)...)
	return true, model.ExitOK
}

// testRestoreLevel runs the level test_restore: testRestore of revision under
// check.test_restore_bytes. It returns whether the level passed and its exit code. The
// record check completed or check failed has the field check_level and the fields of
// the record verify completed, check failed also the error with the counts of the
// failures and the exit code of failRun. A result with nothing verified passes. An
// error without a result goes to levelError. A directory of the restore left behind
// raises the exit code to 3, also after such an error. A restore that returns after ctx
// is done gives the exit code 4 without a record.
func (sr storageRun) testRestoreLevel(ctx context.Context, session *dup.Session,
	revision int) (bool, int) {
	budget := units.Budget(sr.loaded.Config.Check.TestRestoreBytes)
	result, err := sr.testRestore(ctx, session, revision, budget)
	if ctx.Err() != nil {
		return false, model.ExitInterrupted
	}
	if err != nil {
		code := sr.levelError(ctx, session, levelTestRestore, err)
		if _, ok := errors.AsType[*cleanupError](err); ok {
			code = worseCode(code, model.ExitStorage)
		}
		return false, code
	}
	attrs := append([]any{"check_level", levelTestRestore}, result.attrs()...)
	passed, code := true, model.ExitOK
	if result.Result == resultFailed {
		passed, code = false, sr.failRun()
		sr.logger.Error(msgCheckFailed, append(attrs, "error", fmt.Sprintf(
			"%d files differ, %d files are not restored, %d artifacts failed",
			result.FailedFiles, result.RestoreFailedFiles, result.count(resultFailed)))...)
	} else {
		sr.logger.Info(msgCheckCompleted, attrs...)
	}
	if result.cleanupFailed {
		code = worseCode(code, model.ExitStorage)
	}
	return passed, code
}

// levelError reports the error of a level without a result by failed with the
// operation check and the field check_level and returns the exit code: 4 for a stop of
// ctx, which failed reports without a record, otherwise the exit code of failRun.
func (sr storageRun) levelError(ctx context.Context, session *dup.Session, level string,
	err error) int {
	f := stepFailure{operation: operationCheck, err: err, session: session, level: level}
	if sr.failed(ctx, f) == model.ExitInterrupted {
		return model.ExitInterrupted
	}
	return sr.failRun()
}

// failRun returns the exit code of a failed level: 6 with check.fail_run, otherwise 0.
func (sr storageRun) failRun() int {
	if sr.loaded.Config.Check.FailRun {
		return model.ExitVerify
	}
	return model.ExitOK
}

// checkStatePath returns the path of check.json in global.state_dir.
func (sr storageRun) checkStatePath() string {
	return filepath.Join(sr.loaded.Config.Global.StateDir, checkStateFile)
}

// readCheckState returns the state of check.json. A missing file is an empty state. A
// symbolic link, a file that is not a regular one, fails to read, holds another
// version, an unknown field, an unknown level, a level without last_success, the level
// chunks without chunks_revision or data after the state is the warning check state
// ignored with the fields path and error and an empty state as well.
func (sr storageRun) readCheckState() *checkState {
	path := sr.checkStatePath()
	state, err := loadCheckState(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			sr.logger.Warn(msgCheckStateIgnored, "path", path, "error", err.Error())
		}
		return &checkState{Version: checkStateVersion, Levels: map[string]checkLevelState{}}
	}
	return state
}

// loadCheckState reads the state at path, see readCheckState.
func loadCheckState(path string) (*checkState, error) {
	// jscpd:ignore-start
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	// jscpd:ignore-end
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var state checkState
	if err := dec.Decode(&state); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("data after the state")
	}
	if state.Version != checkStateVersion {
		return nil, fmt.Errorf("unknown version %d", state.Version)
	}
	for name, level := range state.Levels {
		if !slices.Contains(levelNames, name) {
			return nil, fmt.Errorf("unknown level %q", name)
		}
		if level.LastSuccess.IsZero() {
			return nil, fmt.Errorf("level %q without last_success", name)
		}
	}
	if _, ok := state.Levels[levelChunks]; ok && state.ChunksRevision < 1 {
		return nil, fmt.Errorf("level %q without chunks_revision", levelChunks)
	}
	if state.Levels == nil {
		state.Levels = map[string]checkLevelState{}
	}
	return &state, nil
}

// writeCheckState writes state to check.json by writeJSON. A failure other than a stop
// of ctx is the record check state write failed with the fields path and error and
// keeps the exit code.
func (sr storageRun) writeCheckState(ctx context.Context, state *checkState) {
	path := sr.checkStatePath()
	if err := writeJSON(ctx, path, state); err != nil && ctx.Err() == nil {
		sr.logger.Error(msgCheckStateFailed, "path", path, "error", err.Error())
	}
}

// worseCode returns the exit code of a and b that comes first in the order of backup:
// 4, 3, 1, 6, then 0; any other code comes before them all.
func worseCode(a, b int) int {
	if codeRank(b) > codeRank(a) {
		return b
	}
	return a
}

// codeRank returns the rank of the exit code in the order of worseCode, the higher the
// earlier.
func codeRank(code int) int {
	switch code {
	case model.ExitOK:
		return 0
	case model.ExitVerify:
		return 1
	case model.ExitSource:
		return 2
	case model.ExitStorage:
		return 3
	case model.ExitInterrupted:
		return 4
	}
	return 5
}
