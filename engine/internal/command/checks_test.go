// cspell:ignore doub

package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/internal/cli"
	"github.com/megalomania428/mega-doub/pkg/model"
)

// healthyCounts ends the record check completed of a level without damage.
const healthyCounts = ` missing_chunks=0 corrupted_chunks=0 empty_chunks=0` +
	` corrupted_files=0 duration_ms=\d+`

// testRestoreCompleted is the pattern of the record check completed of the level
// test_restore without failures.
const testRestoreCompleted = `level=INFO msg="check completed" check_level=test_restore` +
	` revision=\d+ revision_bytes=\d+ budget=\S+ budget_bytes=\d+ files=\d+ bytes=\d+` +
	` failed_files=0 restore_failed_files=0 artifacts=\d+ artifacts_failed=0` +
	` artifacts_skipped=0 warnings=0 duration_ms=\d+`

// levelCompleted returns the pattern of the record check completed of the level with
// revisions revisions and no damage.
func levelCompleted(level string, revisions int) string {
	return `level=INFO msg="check completed" check_level=` + level + ` revisions=` +
		strconv.Itoa(revisions) + healthyCounts
}

// levelSkipped returns the pattern of the record check skipped of the level whose
// period has not passed.
func levelSkipped(level string) string {
	return `level=INFO msg="check skipped" check_level=` + level +
		` reason="the period has not passed" last_success=\S+`
}

// levelRefused returns the pattern of the record check skipped of the expensive level
// without --accept-large-expensive-downloads with the reason.
func levelRefused(level, reason string) string {
	return `level=ERROR msg="check skipped" check_level=` + level + ` reason="` + reason +
		`" hint="run 'mega-doub backup --accept-large-expensive-downloads' to allow it"`
}

// levelDamaged returns the pattern of the record check failed of the level that finds
// the one missing chunk that initSetup.missingChunk removes.
func levelDamaged(level string) string {
	return `level=ERROR msg="check failed" check_level=` + level + ` revisions=\d+` +
		` missing_chunks=1 corrupted_chunks=0 empty_chunks=0 corrupted_files=0` +
		` duration_ms=\d+ error=.+`
}

// costWarning returns the pattern of the warning of the price of the key of the
// section check.
func costWarning(key string) string {
	return `level=WARN msg="configuration warning" file=.+ line=\d+ column=\d+` +
		` path=check\.` + key + ` warning=.+`
}

// writeState writes check.json of the setup with the last success at for every level
// of levels and revision as the revision of the level chunks.
func (s *initSetup) writeState(t *testing.T, at time.Time, revision int,
	levels ...string) {
	t.Helper()
	state := checkState{Version: checkStateVersion, Levels: map[string]checkLevelState{},
		ChunksRevision: revision}
	for _, level := range levels {
		state.Levels[level] = checkLevelState{LastSuccess: at.UTC()}
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.stateDir, checkStateFile)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// readState returns the state of check.json of the setup, an empty one when the file
// is missing or does not decode.
func (s *initSetup) readState(t *testing.T) checkState {
	t.Helper()
	var state checkState
	data, err := os.ReadFile(filepath.Join(s.stateDir, checkStateFile))
	if err == nil && json.Unmarshal(data, &state) != nil {
		state = checkState{}
	}
	return state
}

// acceptedBackup runs backup with --accept-large-expensive-downloads on the setup and
// fails the test unless it succeeds.
func (s *initSetup) acceptedBackup(t *testing.T) {
	t.Helper()
	code, _, stderr := execute(t, Deps{}, "backup", "-c", s.write(t),
		"--accept-large-expensive-downloads")
	if code != 0 {
		t.Fatalf("backup = %d, want 0: %s", code, stderr)
	}
}

func Test_handle_backupChecks(t *testing.T) {
	all := levelNames
	const allOn = "check:\n  test_restore: true\n  chunks: true\n  files: true\n"
	type args struct {
		// accept adds --accept-large-expensive-downloads.
		accept bool
	}
	tests := []struct {
		name string
		args args
		// check is the section check of the configuration, none when empty.
		check string
		// prepare prepares the initialized setup; nil – nothing.
		prepare func(t *testing.T, s *initSetup)
		want    int
		// revision is the revision that the run creates.
		revision int
		// warnings are the patterns of the warnings of the configuration.
		warnings []string
		// wantRecords are the patterns of the records after the record backup completed.
		wantRecords []string
		// wantUpdated are the levels whose last success the run moves; the others keep
		// the state before the run.
		wantUpdated []string
		// wantDropped are the levels that the run drops from an ignored state.
		wantDropped []string
		// wantChunksRevision is the revision of the level chunks after the run.
		wantChunksRevision int
	}{
		{
			name:     "default levels",
			want:     model.ExitOK,
			revision: 1,
			wantRecords: []string{levelCompleted(levelAfterBackup, 1),
				levelCompleted(levelAllRevisions, 1)},
			wantUpdated: []string{levelAfterBackup, levelAllRevisions},
		},
		{
			name: "own period of each level",
			check: "check:\n  every: 10h\n  test_restore: true\n" +
				"  test_restore_every: 20h\n  chunks: true\n  chunks_every: 30h\n" +
				"  files: true\n  files_every: 40h\n",
			prepare: func(t *testing.T, s *initSetup) {
				s.writeState(t, time.Now().Add(-25*time.Hour), 1, all...)
			},
			want:     model.ExitOK,
			revision: 1,
			warnings: []string{costWarning("chunks"), costWarning("files")},
			wantRecords: []string{levelCompleted(levelAfterBackup, 1),
				levelCompleted(levelAllRevisions, 1), testRestoreCompleted,
				levelSkipped(levelChunks), levelSkipped(levelFiles)},
			wantUpdated:        []string{levelAfterBackup, levelAllRevisions, levelTestRestore},
			wantChunksRevision: 1,
		},
		{
			name:  "periods passed with the slack and the flag",
			args:  args{accept: true},
			check: allOn,
			prepare: func(t *testing.T, s *initSetup) {
				s.writeState(t, time.Now().Add(-160*time.Hour), 1, all...)
			},
			want:     model.ExitOK,
			revision: 1,
			warnings: []string{costWarning("chunks"), costWarning("files")},
			wantRecords: []string{levelCompleted(levelAfterBackup, 1),
				levelCompleted(levelAllRevisions, 1), testRestoreCompleted,
				levelCompleted(levelChunks, 1), levelCompleted(levelFiles, 1)},
			wantUpdated:        all,
			wantChunksRevision: 1,
		},
		{
			name: "failure keeps the time",
			prepare: func(t *testing.T, s *initSetup) {
				s.missingChunk(t)
				s.writeState(t, time.Now().Add(-200*time.Hour), 0, levelAfterBackup,
					levelAllRevisions)
			},
			want:     model.ExitOK,
			revision: 2,
			wantRecords: []string{levelDamaged(levelAfterBackup),
				levelDamaged(levelAllRevisions)},
		},
		{
			name:  "failure with fail_run",
			check: "check:\n  fail_run: true\n",
			prepare: func(t *testing.T, s *initSetup) {
				s.missingChunk(t)
				s.writeState(t, time.Now().Add(-200*time.Hour), 0, levelAfterBackup,
					levelAllRevisions)
			},
			want:     model.ExitVerify,
			revision: 2,
			wantRecords: []string{levelDamaged(levelAfterBackup),
				levelDamaged(levelAllRevisions)},
		},
		{
			name:  "chunks without the flag at empty verified chunks",
			check: "check:\n  chunks: true\n",
			prepare: func(t *testing.T, s *initSetup) {
				s.writeState(t, time.Now().Add(-200*time.Hour), 1, levelChunks)
			},
			want:     model.ExitVerify,
			revision: 1,
			warnings: []string{costWarning("chunks")},
			wantRecords: []string{levelCompleted(levelAfterBackup, 1),
				levelCompleted(levelAllRevisions, 1),
				levelRefused(levelChunks, reasonNoVerified)},
			wantUpdated:        []string{levelAfterBackup, levelAllRevisions},
			wantChunksRevision: 1,
		},
		{
			name:  "chunks without the flag over chunks_max_revisions",
			check: "check:\n  chunks: true\n  chunks_max_revisions: 1\n",
			prepare: func(t *testing.T, s *initSetup) {
				s.acceptedBackup(t)
				s.acceptedBackup(t)
				s.writeState(t, time.Now().Add(-200*time.Hour), 1, levelChunks)
			},
			want:     model.ExitVerify,
			revision: 3,
			warnings: []string{costWarning("chunks")},
			wantRecords: []string{levelCompleted(levelAfterBackup, 1),
				levelCompleted(levelAllRevisions, 3),
				levelRefused(levelChunks, "more than 1 new revisions")},
			wantUpdated:        []string{levelAfterBackup, levelAllRevisions},
			wantChunksRevision: 1,
		},
		{
			name:  "chunks without the flag incrementally",
			check: "check:\n  chunks: true\n",
			prepare: func(t *testing.T, s *initSetup) {
				s.acceptedBackup(t)
				s.writeState(t, time.Now().Add(-200*time.Hour), 1, levelChunks)
			},
			want:     model.ExitOK,
			revision: 2,
			warnings: []string{costWarning("chunks")},
			wantRecords: []string{levelCompleted(levelAfterBackup, 1),
				levelCompleted(levelAllRevisions, 2), levelCompleted(levelChunks, 2)},
			wantUpdated:        []string{levelAfterBackup, levelAllRevisions, levelChunks},
			wantChunksRevision: 2,
		},
		{
			name:  "chunks without the flag after a later chunks_revision",
			check: "check:\n  chunks: true\n",
			prepare: func(t *testing.T, s *initSetup) {
				s.acceptedBackup(t)
				s.writeState(t, time.Now().Add(-200*time.Hour), 5, levelChunks)
			},
			want:     model.ExitVerify,
			revision: 2,
			warnings: []string{costWarning("chunks")},
			wantRecords: []string{levelCompleted(levelAfterBackup, 1),
				levelCompleted(levelAllRevisions, 2),
				levelRefused(levelChunks, reasonNoChunksCheck)},
			wantUpdated:        []string{levelAfterBackup, levelAllRevisions},
			wantChunksRevision: 5,
		},
		{
			name:     "files without the flag",
			check:    "check:\n  files: true\n",
			want:     model.ExitVerify,
			revision: 1,
			warnings: []string{costWarning("files")},
			wantRecords: []string{levelCompleted(levelAfterBackup, 1),
				levelCompleted(levelAllRevisions, 1), levelRefused(levelFiles, reasonFiles)},
			wantUpdated: []string{levelAfterBackup, levelAllRevisions},
		},
		{
			name:     "whole test restore without the flag",
			check:    "check:\n  test_restore: true\n  test_restore_bytes: -1\n",
			want:     model.ExitVerify,
			revision: 1,
			warnings: []string{costWarning("test_restore_bytes")},
			wantRecords: []string{levelCompleted(levelAfterBackup, 1),
				levelCompleted(levelAllRevisions, 1),
				levelRefused(levelTestRestore, reasonWholeRestore)},
			wantUpdated: []string{levelAfterBackup, levelAllRevisions},
		},
		{
			name: "unreadable state",
			prepare: func(t *testing.T, s *initSetup) {
				writeFiles(t, map[string]string{filepath.Join(s.stateDir, checkStateFile): "{"})
			},
			want:     model.ExitOK,
			revision: 1,
			wantRecords: []string{`level=WARN msg="check state ignored" path=.+ error=.+`,
				levelCompleted(levelAfterBackup, 1), levelCompleted(levelAllRevisions, 1)},
			wantUpdated: []string{levelAfterBackup, levelAllRevisions},
		},
		{
			name: "state with a level without last_success",
			prepare: func(t *testing.T, s *initSetup) {
				writeFiles(t, map[string]string{filepath.Join(s.stateDir, checkStateFile): `{` +
					`"version":1,"levels":{"after_backup":{}},"chunks_revision":0}`})
			},
			want:     model.ExitOK,
			revision: 1,
			wantRecords: []string{`level=WARN msg="check state ignored" path=.+` +
				` error="level \\"after_backup\\" without last_success"`,
				levelCompleted(levelAfterBackup, 1), levelCompleted(levelAllRevisions, 1)},
			wantUpdated: []string{levelAfterBackup, levelAllRevisions},
		},
		{
			name: "state with an unknown level",
			prepare: func(t *testing.T, s *initSetup) {
				writeFiles(t, map[string]string{filepath.Join(s.stateDir, checkStateFile): `{` +
					`"version":1,"levels":{"daily":{"last_success":"2026-01-01T00:00:00Z"}},` +
					`"chunks_revision":0}`})
			},
			want:     model.ExitOK,
			revision: 1,
			wantRecords: []string{`level=WARN msg="check state ignored" path=.+` +
				` error="unknown level \\"daily\\""`,
				levelCompleted(levelAfterBackup, 1), levelCompleted(levelAllRevisions, 1)},
			wantUpdated: []string{levelAfterBackup, levelAllRevisions},
		},
		{
			name:  "state with the level chunks without chunks_revision",
			check: "check:\n  chunks: true\n",
			prepare: func(t *testing.T, s *initSetup) {
				s.acceptedBackup(t)
				writeFiles(t, map[string]string{filepath.Join(s.stateDir, checkStateFile): `{` +
					`"version":1,"levels":{"chunks":{"last_success":"2026-01-01T00:00:00Z"}}}`})
			},
			want:     model.ExitVerify,
			revision: 2,
			warnings: []string{costWarning("chunks")},
			wantRecords: []string{`level=WARN msg="check state ignored" path=.+` +
				` error="level \\"chunks\\" without chunks_revision"`,
				levelCompleted(levelAfterBackup, 1), levelCompleted(levelAllRevisions, 2),
				levelRefused(levelChunks, reasonNoChunksCheck)},
			wantUpdated: []string{levelAfterBackup, levelAllRevisions},
			wantDropped: []string{levelChunks},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			s.restoreTo()
			s.prune = tt.check
			s.fill(t)
			s.initialize(t)
			if tt.prepare != nil {
				tt.prepare(t, s)
			}
			file := s.write(t)
			before := s.readState(t)
			flags := []string{"backup", "-c", file}
			if tt.args.accept {
				flags = append(flags, "--accept-large-expensive-downloads")
			}
			got, out, log := execute(t, Deps{}, flags...)
			checkOutput(t, out, log)
			if got != tt.want || out != "" {
				t.Fatalf("exit %v, want %v and no stdout: %s", got, tt.want, log)
			}
			matchRecords(t, storageRecords(log), slices.Concat(tt.warnings,
				s.backupStarted(t, "a.txt"), []string{s.backupRecord(t, tt.revision)},
				tt.wantRecords))
			exist(t, filepath.Join(s.storage, "snapshots", "init-main",
				strconv.Itoa(tt.revision)))
			after := s.readState(t)
			for _, level := range all {
				was, wasOK := before.Levels[level]
				now, nowOK := after.Levels[level]
				if slices.Contains(tt.wantDropped, level) {
					if nowOK {
						t.Errorf("level %s: last success %v, want none", level, now.LastSuccess)
					}
					continue
				}
				if slices.Contains(tt.wantUpdated, level) {
					if !nowOK || (wasOK && !now.LastSuccess.After(was.LastSuccess)) {
						t.Errorf("level %s: last success %v, was %v, want it moved", level,
							now.LastSuccess, was.LastSuccess)
					}
					continue
				}
				if nowOK != wasOK || !now.LastSuccess.Equal(was.LastSuccess) {
					t.Errorf("level %s: last success %v (%t), want %v (%t)", level,
						now.LastSuccess, nowOK, was.LastSuccess, wasOK)
				}
			}
			if after.ChunksRevision != tt.wantChunksRevision {
				t.Errorf("chunks_revision = %d, want %d", after.ChunksRevision,
					tt.wantChunksRevision)
			}
		})
	}
}

// Test_handle_backupChecksTimeout expires global.timeout inside the check of the level
// after_backup, the first check of the run: the run ends with the exit code 4, no level
// logs its record and check.json is not written.
func Test_handle_backupChecksTimeout(t *testing.T) {
	const timedOut = `level=ERROR msg="timed out" timeout=1h0m0s`
	s := newInitSetup(t)
	s.fill(t)
	s.initialize(t)
	s.global = "  timeout: 1h\n"
	path := s.write(t)
	stderr := &stopWriter{text: "id=SNAPSHOT_CHECK"}
	// The setup above has run with the real timer, the run expires at the text.
	saved := withTimeoutCause
	t.Cleanup(func() { withTimeoutCause = saved })
	withTimeoutCause = func(parent context.Context, _ time.Duration,
		cause error) (context.Context, context.CancelFunc) {
		expired, expire := context.WithCancelCause(parent)
		stderr.stop = func() { expire(cause) }
		return expired, func() { expire(context.Canceled) }
	}
	stdout := &bytes.Buffer{}
	got := cli.Execute(t.Context(), []string{"backup", "-c", path}, stdout, stderr,
		cli.Build{}, New(Deps{}))
	if got != model.ExitInterrupted {
		t.Errorf("cli.Execute() = %v, want %v: %s", got, model.ExitInterrupted, &stderr.buf)
	}
	if !stderr.stopped {
		t.Errorf("cli.Execute() wrote no record with %q", stderr.text)
	}
	if stdout.Len() > 0 {
		t.Errorf("cli.Execute() stdout = %q, want none", stdout)
	}
	matchRecords(t, storageRecords(stderr.buf.String()),
		append(s.backupStarted(t, "a.txt"), s.backupRecord(t, 1), timedOut))
	checkOutput(t, stdout.String(), stderr.buf.String())
	exist(t, filepath.Join(s.storage, "snapshots", "init-main", "1"))
	notExist(t, filepath.Join(s.stateDir, checkStateFile))
}

// Test_handle_backupChecksCleanup fails the restore of the level test_restore and then
// the removal of its directory: the run logs both errors, keeps the time of the level
// and ends with the exit code 3 with either value of check.fail_run.
func Test_handle_backupChecksCleanup(t *testing.T) {
	savedRestore, savedRemove := restoreRevision, removeRestoreDir
	t.Cleanup(func() { restoreRevision, removeRestoreDir = savedRestore, savedRemove })
	restoreRevision = func(*dup.Session, context.Context, int, string,
		...dup.RestoreOption) (*dup.RestoreResult, error) {
		return nil, errors.New("fake-restore")
	}
	removeRestoreDir = func(string) error { return errors.New("fake-cleanup") }
	for _, failRun := range []bool{false, true} {
		t.Run("fail_run "+strconv.FormatBool(failRun), func(t *testing.T) {
			s := newInitSetup(t)
			s.restoreTo()
			s.prune = "check:\n  test_restore: true\n  fail_run: " +
				strconv.FormatBool(failRun) + "\n"
			s.fill(t)
			s.initialize(t)
			got, out, log := execute(t, Deps{}, "backup", "-c", s.write(t))
			checkOutput(t, out, log)
			if got != model.ExitStorage || out != "" {
				t.Fatalf("exit %v, want %v and no stdout: %s", got, model.ExitStorage, log)
			}
			matchRecords(t, storageRecords(log), append(s.backupStarted(t, "a.txt"),
				s.backupRecord(t, 1), levelCompleted(levelAfterBackup, 1),
				levelCompleted(levelAllRevisions, 1),
				`level=ERROR msg="test restore cleanup failed" dir=.+ error=fake-cleanup`,
				`level=ERROR msg="storage operation failed" operation=check`+
					` check_level=test_restore error=fake-restore`))
			if _, ok := s.readState(t).Levels[levelTestRestore]; ok {
				t.Error("check.json holds the level test_restore, want no success")
			}
		})
	}
}

// hookWriter collects the records of a run and calls hook once at the first write that
// holds text.
type hookWriter struct {
	buf  bytes.Buffer
	text string
	hook func()
	done bool
}

func (w *hookWriter) Write(p []byte) (int, error) {
	if !w.done && bytes.Contains(p, []byte(w.text)) {
		w.done = true
		w.hook()
	}
	return w.buf.Write(p)
}

// Test_handle_backupChecksNoRevisions removes the revisions of storage.snapshot_id
// after the level all_revisions: the check of the level chunks finds no revision, which
// is the record check failed with the exit code of check.fail_run and no success of
// the level in check.json.
func Test_handle_backupChecksNoRevisions(t *testing.T) {
	s := newInitSetup(t)
	s.prune = "check:\n  chunks: true\n  fail_run: true\n"
	s.fill(t)
	s.initialize(t)
	path := s.write(t)
	stderr := &hookWriter{text: `msg="check completed" check_level=all_revisions`}
	stderr.hook = func() {
		if err := os.Rename(filepath.Join(s.storage, "snapshots", "init-main", "1"),
			filepath.Join(s.dir, "gone")); err != nil {
			t.Error(err)
		}
	}
	stdout := &bytes.Buffer{}
	got := cli.Execute(t.Context(), []string{"backup", "-c", path,
		"--accept-large-expensive-downloads"}, stdout, stderr, cli.Build{}, New(Deps{}))
	if got != model.ExitVerify {
		t.Errorf("cli.Execute() = %v, want %v: %s", got, model.ExitVerify, &stderr.buf)
	}
	if !stderr.done {
		t.Errorf("cli.Execute() wrote no record with %q", stderr.text)
	}
	if stdout.Len() > 0 {
		t.Errorf("cli.Execute() stdout = %q, want none", stdout)
	}
	matchRecords(t, storageRecords(stderr.buf.String()), slices.Concat(
		[]string{costWarning("chunks")}, s.backupStarted(t, "a.txt"),
		[]string{s.backupRecord(t, 1), levelCompleted(levelAfterBackup, 1),
			levelCompleted(levelAllRevisions, 1),
			`level=ERROR msg="check failed" check_level=chunks revisions=0` +
				` missing_chunks=0 corrupted_chunks=0 empty_chunks=0 corrupted_files=0` +
				` duration_ms=\d+ error="no revision was checked"`}))
	checkOutput(t, stdout.String(), stderr.buf.String())
	state := s.readState(t)
	if _, ok := state.Levels[levelChunks]; ok || state.ChunksRevision != 0 {
		t.Errorf("check.json = %+v, want no success of the level chunks", state)
	}
}
