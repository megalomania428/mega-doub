// cspell:ignore duplicacy fsl

package dup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	duplicacy "duplicacy.invalid/v3/src"
)

// The damage that a test of the check makes to a file chunk of the storage.
const (
	damageMissing   = "missing"
	damageCorrupted = "corrupted"
	damageEmpty     = "empty"
)

// openCheckTest opens a session of the test on a new storage with revisions backups of
// testFiles, which do not change between them, so that the revisions share their chunks;
// it returns the session and the root of the storage.
func openCheckTest(t *testing.T, revisions int) (*Session, string) {
	t.Helper()
	s := openBackupTest(t)
	writeCopy(t, s.copyDir, testFiles)
	for range revisions {
		if _, err := s.Backup(t.Context()); err != nil {
			t.Fatalf("Backup() error = %v", err)
		}
	}
	return s, s.preference.StorageURL
}

// checkFileChunk returns the path of a file chunk in the local storage root: the chunk
// file with the least ID that the revisions 1 to revisions of the snapshot ID of the
// tests do not use as metadata.
func checkFileChunk(t *testing.T, s *Session, root string, revisions int) string {
	t.Helper()
	metadata := map[string]bool{}
	for revision := 1; revision <= revisions; revision++ {
		snapshot := downloadSnapshot(t, s, revision)
		for _, sequence := range [][]string{
			snapshot.FileSequence, snapshot.ChunkSequence, snapshot.LengthSequence,
		} {
			for _, hash := range sequence {
				metadata[s.config.GetChunkIDFromHash(hash)] = true
			}
		}
	}
	chunks := filepath.Join(root, "chunks")
	paths := map[string]string{}
	err := filepath.WalkDir(chunks, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(chunks, path)
		if err != nil {
			return err
		}
		// The ID of a chunk is its path in the directory chunks without the separators.
		id := strings.ReplaceAll(filepath.ToSlash(rel), "/", "")
		if !metadata[id] {
			paths[id] = path
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("storage %s has no file chunk", root)
	}
	return paths[slices.Min(slices.Collect(maps.Keys(paths)))]
}

// damageChunk makes the damage to the chunk file path.
func damageChunk(t *testing.T, path, damage string) {
	t.Helper()
	var err error
	switch damage {
	case damageMissing:
		err = os.Remove(path)
	case damageCorrupted:
		err = os.WriteFile(path, []byte("fake corrupted chunk"), 0o600)
	case damageEmpty:
		err = os.Truncate(path, 0)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestSession_Check(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	type args struct {
		ctx  context.Context
		opts []CheckOption
	}
	tests := []struct {
		name string
		// damage is made to a file chunk of the two revisions before the check.
		damage string
		args   args
		// want is the result without the duration; corruptedFiles tells that the
		// result has corrupted files, whose number is not compared.
		want           *CheckResult
		corruptedFiles bool
		wantErr        error
		// wantFail is an error before duplicacy is called.
		wantFail  bool
		wantLogID string
		wantText  string
	}{
		{
			name: "all revisions",
			args: args{ctx: t.Context()},
			want: &CheckResult{Revisions: 2},
		},
		{
			name: "one revision",
			args: args{ctx: t.Context(), opts: []CheckOption{WithCheckRevisions(2)}},
			want: &CheckResult{Revisions: 1},
		},
		{
			name: "repeated revision",
			args: args{ctx: t.Context(), opts: []CheckOption{
				WithCheckRevisions(1, 1), WithCheckRevisions(1),
			}},
			want: &CheckResult{Revisions: 1},
		},
		{
			name: "all IDs",
			args: args{ctx: t.Context(), opts: []CheckOption{WithAllIDs(true)}},
			want: &CheckResult{Revisions: 2},
		},
		{
			name: "ID of the session",
			args: args{ctx: t.Context(), opts: []CheckOption{WithCheckID(testSnapshotID)}},
			want: &CheckResult{Revisions: 2},
		},
		{
			name: "files",
			args: args{ctx: t.Context(), opts: []CheckOption{WithFiles(true)}},
			want: &CheckResult{Revisions: 2},
		},
		{
			name: "chunks",
			args: args{ctx: t.Context(), opts: []CheckOption{WithChunks(true)}},
			want: &CheckResult{Revisions: 2},
		},
		{
			name: "fossils and persist",
			args: args{ctx: t.Context(), opts: []CheckOption{
				WithFossils(true), WithCheckPersist(true),
			}},
			want: &CheckResult{Revisions: 2},
		},
		{
			name: "stats",
			args: args{ctx: t.Context(), opts: []CheckOption{WithStats(true)}},
			want: &CheckResult{Revisions: 2},
		},
		{
			name: "tabular",
			args: args{ctx: t.Context(), opts: []CheckOption{WithTabular(true)}},
			want: &CheckResult{Revisions: 2},
		},
		{
			name:    "missing ID",
			args:    args{ctx: t.Context(), opts: []CheckOption{WithCheckID("fake-id")}},
			wantErr: ErrSnapshotNotFound,
		},
		{
			name:     "missing revision",
			args:     args{ctx: t.Context(), opts: []CheckOption{WithCheckRevisions(3)}},
			wantErr:  ErrRevisionNotFound,
			wantText: "check: revision 3 is not found",
		},
		{
			name: "missing revision of all IDs",
			args: args{ctx: t.Context(), opts: []CheckOption{
				WithAllIDs(true), WithCheckRevisions(3),
			}},
			wantErr:   ErrRevisionNotFound,
			wantLogID: logIDSnapshotNotExist,
			wantText:  "check: revision 3 is not found",
		},
		{
			name:      "missing chunk",
			damage:    damageMissing,
			args:      args{ctx: t.Context()},
			want:      &CheckResult{Revisions: 2, MissingChunks: 1},
			wantErr:   ErrCheckFailed,
			wantLogID: logIDSnapshotCheck,
			wantText:  "check: damage found: 1 missing chunks",
		},
		{
			name:   "missing chunk with files and persist",
			damage: damageMissing,
			args: args{ctx: t.Context(), opts: []CheckOption{
				WithFiles(true), WithCheckPersist(true),
			}},
			want:           &CheckResult{Revisions: 2, MissingChunks: 1},
			corruptedFiles: true,
			wantErr:        ErrCheckFailed,
		},
		{
			name:      "corrupted chunk with chunks",
			damage:    damageCorrupted,
			args:      args{ctx: t.Context(), opts: []CheckOption{WithChunks(true)}},
			want:      &CheckResult{Revisions: 2, CorruptedChunks: 1},
			wantErr:   ErrCheckFailed,
			wantLogID: logIDDownloadDecrypt,
		},
		{
			name:   "corrupted chunk with chunks and persist",
			damage: damageCorrupted,
			args: args{ctx: t.Context(), opts: []CheckOption{
				WithChunks(true), WithCheckPersist(true),
			}},
			want:      &CheckResult{Revisions: 2, CorruptedChunks: 1},
			wantErr:   ErrCheckFailed,
			wantLogID: logIDSnapshotVerify,
		},
		{
			name:   "corrupted chunk with files and persist",
			damage: damageCorrupted,
			args: args{ctx: t.Context(), opts: []CheckOption{
				WithFiles(true), WithCheckPersist(true),
			}},
			want:           &CheckResult{Revisions: 2, CorruptedChunks: 1},
			corruptedFiles: true,
			wantErr:        ErrCheckFailed,
		},
		{
			name:      "empty chunk",
			damage:    damageEmpty,
			args:      args{ctx: t.Context()},
			want:      &CheckResult{Revisions: 2, EmptyChunks: 1},
			wantErr:   ErrCheckFailed,
			wantLogID: logIDSnapshotCheck,
		},
		{
			name:    "canceled",
			args:    args{ctx: canceled},
			wantErr: context.Canceled,
		},
		{
			name:     "threads above the storage threads",
			args:     args{ctx: t.Context(), opts: []CheckOption{WithCheckThreads(2)}},
			wantFail: true,
		},
		{
			name:     "revision zero",
			args:     args{ctx: t.Context(), opts: []CheckOption{WithCheckRevisions(0)}},
			wantFail: true,
		},
		{
			name: "all IDs and an ID",
			args: args{ctx: t.Context(), opts: []CheckOption{
				WithAllIDs(true), WithCheckID(testSnapshotID),
			}},
			wantFail: true,
		},
		{
			name:     "repair option",
			args:     args{ctx: t.Context(), opts: []CheckOption{WithResurrect(true)}},
			wantFail: true,
		},
		{
			name: "stats and a revision",
			args: args{ctx: t.Context(), opts: []CheckOption{
				WithStats(true), WithCheckRevisions(1),
			}},
			wantFail: true,
		},
		{
			name: "tabular and an ID",
			args: args{ctx: t.Context(), opts: []CheckOption{
				WithTabular(true), WithCheckID(testSnapshotID),
			}},
			wantFail: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, root := openCheckTest(t, 2)
			if tt.damage != "" {
				damageChunk(t, checkFileChunk(t, s, root, 2), tt.damage)
			}
			before := treeOf(t, root)
			got, err := s.Check(tt.args.ctx, tt.args.opts...)
			if after := treeOf(t, root); !maps.Equal(after, before) {
				t.Errorf("Check() changed the storage: %v, want %v", after, before)
			}
			switch {
			case tt.wantFail:
				if err == nil {
					t.Fatal("Check() error = nil, want an error")
				}
				if _, ok := errors.AsType[*Error](err); ok {
					t.Errorf("Check() error = %v, want one before duplicacy", err)
				}
			case !errors.Is(err, tt.wantErr):
				t.Fatalf("Check() error = %v, want %v", err, tt.wantErr)
			}
			if e, ok := errors.AsType[*Error](err); tt.wantLogID != "" &&
				(!ok || e.LogID != tt.wantLogID) {
				t.Errorf("Check() error = %v, want the log ID %s", err, tt.wantLogID)
			}
			if tt.wantText != "" && (err == nil || !strings.Contains(err.Error(),
				tt.wantText)) {
				t.Errorf("Check() error = %v, want the text %q", err, tt.wantText)
			}
			if tt.want == nil {
				if got != nil {
					t.Errorf("Check() = %+v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("Check() = nil, want %+v", tt.want)
			}
			if got.Duration <= 0 {
				t.Errorf("Check() duration = %v, want a positive one", got.Duration)
			}
			got.Duration = 0
			if tt.corruptedFiles {
				if got.CorruptedFiles <= 0 {
					t.Errorf("Check() = %+v, want corrupted files", got)
				}
				got.CorruptedFiles = 0
			}
			if *got != *tt.want {
				t.Errorf("Check() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestSession_Check_retries(t *testing.T) {
	type args struct {
		ctx  context.Context
		opts []CheckOption
	}
	tests := []struct {
		name    string
		storage *revisionFailStorage
		args    args
		want    *CheckResult
		wantErr error
		// wantAttempts are the attempt numbers of the records of failed reads.
		wantAttempts []float64
	}{
		{
			name:         "listing of the revisions fails once",
			storage:      &revisionFailStorage{listFails: 1},
			args:         args{ctx: t.Context(), opts: []CheckOption{WithCheckRevisions(1)}},
			want:         &CheckResult{Revisions: 1},
			wantAttempts: []float64{1},
		},
		{
			name:    "listing of the revisions fails permanently",
			storage: &revisionFailStorage{permanent: true},
			args:    args{ctx: t.Context(), opts: []CheckOption{WithCheckRevisions(1)}},
			wantErr: errFakePermanent,
		},
		{
			name:         "listing of all the revisions fails once",
			storage:      &revisionFailStorage{listFails: 1},
			args:         args{ctx: t.Context()},
			want:         &CheckResult{Revisions: 2},
			wantAttempts: []float64{1},
		},
		{
			name:    "listing of all the revisions fails permanently",
			storage: &revisionFailStorage{permanent: true},
			args:    args{ctx: t.Context()},
			wantErr: errFakePermanent,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newRevisionStore(t, 2)
			var buf bytes.Buffer
			s := openReadTest(t, store.url, tt.storage, newLogger(&buf, slog.LevelDebug))
			got, err := s.Check(tt.args.ctx, tt.args.opts...)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Check() error = %v, want %v", err, tt.wantErr)
			}
			if err != nil {
				if got != nil {
					t.Errorf("Check() = %+v, want nil", got)
				}
				return
			}
			got.Duration = 0
			if *got != *tt.want {
				t.Errorf("Check() = %+v, want %+v", got, tt.want)
			}
			if got := attempts(t, &buf, opCheck); !reflect.DeepEqual(got,
				tt.wantAttempts) {
				t.Errorf("attempts = %v, want %v", got, tt.wantAttempts)
			}
		})
	}
}

// chunkReadFailStorage fails with a reset connection the downloads of the chunk with
// the ID download and the lookups of the chunk with the ID find; an empty ID fails
// nothing.
type chunkReadFailStorage struct {
	duplicacy.Storage
	download string
	find     string
}

func (r *chunkReadFailStorage) DownloadFile(
	threadIndex int, filePath string, chunk *duplicacy.Chunk,
) error {
	// The path of a chunk is its ID with separators.
	if r.download != "" &&
		strings.HasSuffix(strings.ReplaceAll(filePath, "/", ""), r.download) {
		return &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	}
	return r.Storage.DownloadFile(threadIndex, filePath, chunk)
}

func (r *chunkReadFailStorage) FindChunk(
	threadIndex int, chunkID string, isFossil, isMetadata bool,
) (string, bool, int64, error) {
	if r.find != "" && chunkID == r.find {
		return "", false, 0, &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	}
	return r.Storage.FindChunk(threadIndex, chunkID, isFossil, isMetadata)
}

func TestSession_Check_failedReads(t *testing.T) {
	tests := []struct {
		name string
		// missing removes the file chunk before the check; download and find fail its
		// download and its lookup.
		missing  bool
		download bool
		find     bool
		opts     []CheckOption
		// wantLogID is the log ID of the *Error that the error wraps; it is not checked
		// when it is empty.
		wantLogID string
	}{
		{
			name:     "download with files and persist",
			download: true,
			opts:     []CheckOption{WithFiles(true), WithCheckPersist(true)},
		},
		{
			name:      "download with chunks and persist",
			download:  true,
			opts:      []CheckOption{WithChunks(true), WithCheckPersist(true)},
			wantLogID: logIDSnapshotVerify,
		},
		{
			name:      "download with chunks",
			download:  true,
			opts:      []CheckOption{WithChunks(true)},
			wantLogID: logIDDownloadChunk,
		},
		{
			name:      "existence check of a missing chunk",
			missing:   true,
			find:      true,
			wantLogID: logIDSnapshotCheck,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, root := openCheckTest(t, 2)
			path := checkFileChunk(t, s, root, 2)
			rel, err := filepath.Rel(filepath.Join(root, "chunks"), path)
			if err != nil {
				t.Fatal(err)
			}
			id := strings.ReplaceAll(filepath.ToSlash(rel), "/", "")
			if tt.missing {
				damageChunk(t, path, damageMissing)
			}
			// Only one session is open at a time.
			s.Close()
			storage := &chunkReadFailStorage{}
			if tt.download {
				storage.download = id
			}
			if tt.find {
				storage.find = id
			}
			replaceCreateStorage(t, func(
				p duplicacy.Preference, readOnly bool, threads int,
			) duplicacy.Storage {
				storage.Storage = duplicacy.CreateStorage(p, readOnly, threads)
				return storage
			})
			failing := openTest(t, []SessionOption{
				WithStateDir(filepath.Join(t.TempDir(), "state")),
				WithURL(root),
				WithSnapshotID(testSnapshotID),
				WithPassword(testPassword),
				WithThreads(1),
				WithRetry(fastRetry()),
			})
			got, err := failing.Check(t.Context(), tt.opts...)
			if got != nil || err == nil || errors.Is(err, ErrCheckFailed) ||
				!strings.Contains(err.Error(), "check: 1 chunks failed to read") {
				t.Fatalf("Check() = %+v, error = %v, want a failed read", got, err)
			}
			if e, ok := errors.AsType[*Error](err); tt.wantLogID != "" &&
				(!ok || e.LogID != tt.wantLogID) {
				t.Errorf("Check() error = %v, want the log ID %s", err, tt.wantLogID)
			}
		})
	}
}

// secondListFailStorage fails with a reset connection the second listing of the
// revisions of the snapshot ID of the tests.
type secondListFailStorage struct {
	duplicacy.Storage
	mu    sync.Mutex
	lists int
}

func (r *secondListFailStorage) ListFiles(
	threadIndex int, dir string,
) ([]string, []int64, error) {
	if dir == testSnapshotDir {
		r.mu.Lock()
		r.lists++
		second := r.lists == 2
		r.mu.Unlock()
		if second {
			return nil, nil, &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
		}
	}
	return r.Storage.ListFiles(threadIndex, dir)
}

func TestSession_Check_emptyID(t *testing.T) {
	s, root := openCheckTest(t, 1)
	// The directory of the snapshot ID stays after its last revision is removed.
	err := os.Remove(filepath.Join(root, filepath.FromSlash(testSnapshotDir), "1"))
	if err != nil {
		t.Fatal(err)
	}
	// Only one session is open at a time.
	s.Close()
	storage := &secondListFailStorage{}
	replaceCreateStorage(t, func(
		p duplicacy.Preference, readOnly bool, threads int,
	) duplicacy.Storage {
		storage.Storage = duplicacy.CreateStorage(p, readOnly, threads)
		return storage
	})
	failing := openTest(t, []SessionOption{
		WithStateDir(filepath.Join(t.TempDir(), "state")),
		WithURL(root),
		WithSnapshotID(testSnapshotID),
		WithPassword(testPassword),
		WithThreads(1),
		WithRetry(fastRetry()),
	})
	got, err := failing.Check(t.Context())
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	got.Duration = 0
	if want := (CheckResult{}); *got != want {
		t.Errorf("Check() = %+v, want %+v", got, want)
	}
}

func TestSession_Check_filePaths(t *testing.T) {
	s := openBackupTest(t)
	// duplicacy writes the path of every verified file to the log at the level TRACE.
	writeCopy(t, s.copyDir, map[string]string{"x contains 3 corrupted files": "fake text\n"})
	if _, err := s.Backup(t.Context()); err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	got, err := s.Check(t.Context(), WithFiles(true))
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	got.Duration = 0
	if want := (CheckResult{Revisions: 1}); *got != want {
		t.Errorf("Check() = %+v, want %+v", got, want)
	}
}

func TestSession_Check_nullVerifiedChunks(t *testing.T) {
	s, _ := openCheckTest(t, 1)
	name := s.verifiedChunksPath()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := s.Check(t.Context(), WithChunks(true))
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	got.Duration = 0
	if want := (CheckResult{Revisions: 1}); *got != want {
		t.Errorf("Check() = %+v, want %+v", got, want)
	}
	if has, err := s.HasVerifiedChunks(); err != nil || !has {
		t.Errorf("HasVerifiedChunks() = %v, %v, want true", has, err)
	}
}

func TestSession_Repair(t *testing.T) {
	type args struct {
		ctx  context.Context
		opts []CheckOption
	}
	tests := []struct {
		name string
		args args
		want *CheckResult
		// wantFail is an error before duplicacy is called.
		wantFail bool
	}{
		{
			name: "resurrect without fossils",
			args: args{ctx: t.Context(), opts: []CheckOption{WithResurrect(true)}},
			want: &CheckResult{Revisions: 1},
		},
		{
			name: "rewrite with chunks",
			args: args{ctx: t.Context(), opts: []CheckOption{
				WithRewrite(true), WithChunks(true),
			}},
			want: &CheckResult{Revisions: 1},
		},
		{
			name:     "no repair",
			args:     args{ctx: t.Context(), opts: []CheckOption{WithFossils(true)}},
			wantFail: true,
		},
		{
			name: "resurrect with files",
			args: args{ctx: t.Context(), opts: []CheckOption{
				WithResurrect(true), WithFiles(true),
			}},
			wantFail: true,
		},
		{
			name:     "rewrite without files and chunks",
			args:     args{ctx: t.Context(), opts: []CheckOption{WithRewrite(true)}},
			wantFail: true,
		},
		{
			name: "statistics and a revision",
			args: args{ctx: t.Context(), opts: []CheckOption{
				WithResurrect(true), WithStats(true), WithCheckRevisions(1),
			}},
			wantFail: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := openCheckTest(t, 1)
			got, err := s.Repair(tt.args.ctx, tt.args.opts...)
			if tt.wantFail {
				_, isErr := errors.AsType[*Error](err)
				if err == nil || isErr || got != nil {
					t.Errorf("Repair() = %+v, error = %v, want an error before duplicacy",
						got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Repair() error = %v", err)
			}
			got.Duration = 0
			if *got != *tt.want {
				t.Errorf("Repair() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestSession_Repair_resurrect makes a fossil that a revision references, as a
// non-exclusive prune does when a backup uses a chunk of the deleted revision during the
// prune: the revisions 1 and 3 have the same files and the revision 2 others, and the
// file of the revision 3 is away while the prune deletes the revision 1.
func TestSession_Repair_resurrect(t *testing.T) {
	s := openBackupTest(t)
	root := s.preference.StorageURL
	backup := func() {
		t.Helper()
		if _, err := s.Backup(t.Context()); err != nil {
			t.Fatalf("Backup() error = %v", err)
		}
	}
	otherFiles := map[string]string{"y.txt": strings.Repeat("fake text y\n", 500)}
	removeFiles := func(files map[string]string) {
		t.Helper()
		for name := range files {
			if err := os.Remove(filepath.Join(s.copyDir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeCopy(t, s.copyDir, testFiles)
	backup()
	chunk := checkFileChunk(t, s, root, 1)
	removeFiles(testFiles)
	writeCopy(t, s.copyDir, otherFiles)
	backup()
	removeFiles(otherFiles)
	writeCopy(t, s.copyDir, testFiles)
	backup()
	third := revisionFile(root, 3)
	content, err := os.ReadFile(third)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(third); err != nil {
		t.Fatal(err)
	}
	err = s.operate(t.Context(), &work{op: opPrune, c: newCollector(),
		f: func(manager *duplicacy.BackupManager) error {
			if !manager.SnapshotManager.PruneSnapshots(testSnapshotID, testSnapshotID,
				[]int{1}, nil, nil, false, false, nil, false, false, false, 1) {
				return errors.New("fake prune failed")
			}
			return nil
		}})
	if err != nil {
		t.Fatalf("PruneSnapshots() error = %v", err)
	}
	if err := os.WriteFile(third, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(chunk + ".fsl"); err != nil {
		t.Fatalf("fossil of the chunk after the prune: %v", err)
	}
	checked, err := s.Check(t.Context())
	if !errors.Is(err, ErrCheckFailed) || checked == nil || checked.MissingChunks < 1 {
		t.Fatalf("Check() before Repair() = %+v, error = %v, want missing chunks", checked,
			err)
	}
	got, err := s.Repair(t.Context(), WithResurrect(true))
	if err != nil {
		t.Fatalf("Repair() error = %v", err)
	}
	if got.Resurrected < 1 || got.MissingChunks != 0 {
		t.Errorf("Repair() = %+v, want resurrected and no missing chunks", got)
	}
	if _, err := os.Stat(chunk); err != nil {
		t.Errorf("chunk after Repair(): %v", err)
	}
	if _, err := os.Stat(chunk + ".fsl"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("fossil after Repair(): %v, want it removed", err)
	}
	if _, err := s.Check(t.Context()); err != nil {
		t.Errorf("Check() after Repair() error = %v", err)
	}
}

func TestSession_HasVerifiedChunks(t *testing.T) {
	tests := []struct {
		name string
		// chunks runs a check of chunks before the call; content, when it is not nil, is
		// written to the file of the verified chunks, and dir makes the file a directory.
		chunks  bool
		content []byte
		dir     bool
		want    bool
		wantErr bool
	}{
		{
			name: "no check of chunks",
		},
		{
			name:   "after a check of chunks",
			chunks: true,
			want:   true,
		},
		{
			name:    "no chunks",
			content: []byte("{}"),
		},
		{
			name:    "invalid JSON",
			content: []byte("{"),
		},
		{
			name:    "directory",
			dir:     true,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := openCheckTest(t, 1)
			name := filepath.Join(s.stateDir, preferenceDir, "cache", s.preference.Name,
				verifiedChunksFile)
			if tt.chunks {
				if _, err := s.Check(t.Context(), WithChunks(true)); err != nil {
					t.Fatalf("Check() error = %v", err)
				}
			}
			if tt.content != nil {
				if err := os.WriteFile(name, tt.content, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tt.dir {
				if err := os.MkdirAll(name, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			got, err := s.HasVerifiedChunks()
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Errorf("HasVerifiedChunks() = %v, error = %v, want %v, error %v", got,
					err, tt.want, tt.wantErr)
			}
		})
	}
}

func Test_checkCounter_observe(t *testing.T) {
	type entry struct {
		logID   string
		message string
	}
	tests := []struct {
		name    string
		entries []entry
		want    *CheckResult
		// trace are the entries of the level TRACE.
		trace      []entry
		wantFailed checkFailures
	}{
		{
			name: "counted entries",
			entries: []entry{
				{"SNAPSHOT_CHECK", "1 snapshots and 2 revisions"},
				{"SNAPSHOT_CHECK", "Chunk 7890 has a size of 0"},
				{"SNAPSHOT_VALIDATE", "Chunk ab12 referenced by snapshot test at revision 1 " +
					"does not exist"},
				{"SNAPSHOT_VALIDATE", "Chunk ab12 referenced by snapshot test at revision 2 " +
					"does not exist"},
				{"DOWNLOAD_CHUNK", "Chunk ab12 can't be found"},
				{"DOWNLOAD_CHUNK", "Chunk cd00 can't be found: fake error"},
				{"DOWNLOAD_DECRYPT", "Failed to decrypt the chunk cd34: fake error"},
				{"DOWNLOAD_CORRUPTED", "The chunk ef56 has a hash id of 0123"},
				{"SNAPSHOT_VERIFY", "Snapshot test at revision 1 contains 3 corrupted files"},
				{"SNAPSHOT_VERIFY", "Snapshot test at revision 2 contains 2 corrupted files"},
				{"FOSSIL_RESURRECT", "The chunk chunks/ab/12.fsl has been resurrected"},
				{"CHUNK_REWRITE", "The chunk ab12 has been re-uploaded"},
				{"CHUNK_REWRITE", "Failed to re-upload the chunk cd34: fake error"},
				{"SNAPSHOT_VALIDATE", "Failed to check the existence of chunk ab34: fake"},
				{"DOWNLOAD_CHUNK", "Failed to find the chunk ab56: fake error"},
				{"DOWNLOAD_CHUNK", "Failed to download the chunk ab78: fake error"},
				{"DOWNLOAD_CHUNK", "Failed to download the chunk ab78: fake error"},
				{"DOWNLOAD_REWRITE", "Failed to re-uploaded the file snapshots/test/1: fake"},
				{"DOWNLOAD_REWRITE",
					"Failed to re-uploaded the file snapshots/test/1: fake: other error"},
			},
			want: &CheckResult{
				Revisions: 2, MissingChunks: 2, CorruptedChunks: 2, EmptyChunks: 1,
				CorruptedFiles: 5, Resurrected: 1, Rewritten: 1,
			},
			wantFailed: checkFailures{rewrites: 1, files: 1, reads: 3},
		},
		{
			name: "other entries",
			entries: []entry{
				{"SNAPSHOT_CHECK", "Total chunk size is 1K in 3 chunks"},
				{"SNAPSHOT_CHECK", "3 chunks have a size of 0"},
				{"SNAPSHOT_CHECK", "Some chunks referenced by some snapshots do not exist " +
					"in the storage"},
				{"SNAPSHOT_VALIDATE", "Chunk ab12 is confirmed to exist"},
				{"SNAPSHOT_VALIDATE", "Failed to check the existence of fossil ab12: fake"},
				{"DOWNLOAD_RETRY", "Failed to download the chunk ab12: fake; retrying"},
				{"DOWNLOAD_RETRY", "Failed to decrypt the chunk cd34: fake; retrying"},
				{"DOWNLOAD_DECRYPT", "Failed to decrypt the file snapshots/test/1: fake"},
				{"SNAPSHOT_VERIFY", "All files in snapshot test at revision 1 have been " +
					"successfully verified"},
				{"FOSSIL_RESURRECT", "The chunk ab12 already exists"},
				{"FOSSIL_RECREATE", "The chunk ab12 already exists"},
				{"CHUNK_REWRITE", "Failed to fossilize the chunk ab12: fake error"},
				{"DOWNLOAD_REWRITE", "The file snapshots/test/1 has been re-uploaded"},
			},
			trace: []entry{
				{"SNAPSHOT_VERIFY", "x contains 3 corrupted files"},
				{"SNAPSHOT_VERIFY", "Snapshot test at revision 1 contains 3 corrupted files"},
			},
			want: &CheckResult{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCheckCounter()
			for _, e := range tt.entries {
				c.observe(duplicacy.INFO, e.logID, e.message)
			}
			for _, e := range tt.trace {
				c.observe(duplicacy.TRACE, e.logID, e.message)
			}
			if got := c.result(); *got != *tt.want {
				t.Errorf("result() = %+v, want %+v", got, tt.want)
			}
			if got := c.failed(); got != tt.wantFailed {
				t.Errorf("failed() = %+v, want %+v", got, tt.wantFailed)
			}
		})
	}
}

func Test_checkCounter_unmasked(t *testing.T) {
	const message = "Snapshot test at revision 12345 does not exist"
	c := newCheckCounter()
	c.observe(duplicacy.ERROR, logIDSnapshotNotExist, message)
	c.observe(duplicacy.WARN, logIDDownloadChunk, "Chunk ab12 can't be found")
	masked := &Error{Op: opCheck, LogID: logIDSnapshotNotExist,
		Message: "Snapshot test at revision ***5 does not exist"}
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "entry of the error", err: fmt.Errorf("wrapped: %w", masked), want: message},
		{name: "other entry", err: &Error{Op: opCheck, LogID: logIDDownloadChunk}},
		{name: "no entry", err: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := c.unmasked(tt.err); got != tt.want {
				t.Errorf("unmasked() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_checkOutcome(t *testing.T) {
	listing := &Error{Op: opCheck, LogID: "LIST_FILES", Message: "fake listing failed"}
	download := &Error{Op: opCheck, LogID: logIDDownloadChunk,
		Message: "Failed to download the chunk ab12: fake error"}
	ioSummary := &Error{Op: opCheck, LogID: logIDSnapshotVerify,
		Message: "1 out of 2 chunks are corrupted"}
	missingSummary := &Error{Op: opCheck, LogID: logIDSnapshotCheck,
		Message: "Some chunks referenced by some snapshots do not exist in the storage"}
	decrypt := &Error{Op: opCheck, LogID: logIDDownloadDecrypt,
		Message: "Failed to decrypt the chunk cd34: fake error"}
	revision := &Error{Op: opCheck, LogID: logIDSnapshotNotExist,
		Message: "Snapshot test at revision 7 does not exist"}
	canceled := fmt.Errorf("%s: %w", opCheck, context.Canceled)
	// The password 1234 is masked in the messages of maskedRevision and maskedDecrypt.
	maskedRevision := &Error{Op: opCheck, LogID: logIDSnapshotNotExist,
		Message: "Snapshot test at revision ***5 does not exist"}
	maskedDecrypt := &Error{Op: opCheck, LogID: logIDDownloadDecrypt,
		Message: "Failed to decrypt the chunk ab***cd: fake error"}
	chunkLoad := &Error{Op: opCheck, LogID: logIDSnapshotChunk,
		Message: "Failed to load chunks for snapshot test at revision 1: fake error"}
	emptySummary := &Error{Op: opCheck, LogID: logIDSnapshotCheck,
		Message: "1 chunks have a size of 0"}
	type args struct {
		err error
		// raw is the message of the *Error of err before the mask of the password.
		raw            string
		passed         bool
		result         *CheckResult
		failedRewrites int
		failedFiles    int
		failedReads    int
	}
	tests := []struct {
		name string
		args args
		// wantResult tells that the result of args comes back; wantIs are the errors
		// that the error is for errors.Is.
		wantResult bool
		wantIs     []error
		wantNot    []error
		wantText   string
	}{
		{
			name:       "passed",
			args:       args{passed: true, result: &CheckResult{Revisions: 1}},
			wantResult: true,
		},
		{
			name:       "corrupted files of a passed check",
			args:       args{passed: true, result: &CheckResult{Revisions: 1, CorruptedFiles: 2}},
			wantResult: true,
			wantIs:     []error{ErrCheckFailed},
			wantText:   "check: damage found: 2 corrupted files",
		},
		{
			name:       "failed check without a panic",
			args:       args{result: &CheckResult{Revisions: 1}},
			wantResult: true,
			wantIs:     []error{ErrCheckFailed},
			wantText:   "check: damage found",
		},
		{
			name: "summary of missing chunks",
			args: args{err: missingSummary,
				result: &CheckResult{Revisions: 1, MissingChunks: 1}},
			wantResult: true,
			wantIs:     []error{ErrCheckFailed, missingSummary},
		},
		{
			name: "corrupted chunk",
			args: args{err: decrypt,
				result: &CheckResult{Revisions: 1, CorruptedChunks: 1}},
			wantResult: true,
			wantIs:     []error{ErrCheckFailed, decrypt},
		},
		{
			name:    "failed downloads with persist",
			args:    args{err: ioSummary, result: &CheckResult{Revisions: 1}},
			wantIs:  []error{ioSummary},
			wantNot: []error{ErrCheckFailed},
		},
		{
			name:    "failed download",
			args:    args{err: download, result: &CheckResult{Revisions: 1}},
			wantIs:  []error{download},
			wantNot: []error{ErrCheckFailed},
		},
		{
			name:    "failed listing after damage",
			args:    args{err: listing, result: &CheckResult{Revisions: 1, EmptyChunks: 1}},
			wantIs:  []error{listing},
			wantNot: []error{ErrCheckFailed},
		},
		{
			name:     "missing revision",
			args:     args{err: revision, result: &CheckResult{}},
			wantIs:   []error{ErrRevisionNotFound, revision},
			wantText: "check: revision 7 is not found",
		},
		{
			name:    "canceled after damage",
			args:    args{err: canceled, result: &CheckResult{MissingChunks: 1}},
			wantIs:  []error{context.Canceled},
			wantNot: []error{ErrCheckFailed},
		},
		{
			name: "failed rewrite",
			args: args{passed: true, result: &CheckResult{Revisions: 1},
				failedRewrites: 1},
			wantNot:  []error{ErrCheckFailed},
			wantText: "check: 1 chunks failed to upload again",
		},
		{
			name: "failed rewrite and a corrupted chunk",
			args: args{err: decrypt,
				result: &CheckResult{Revisions: 1, CorruptedChunks: 1}, failedRewrites: 1},
			wantIs:   []error{decrypt},
			wantNot:  []error{ErrCheckFailed},
			wantText: "check: 1 chunks failed to upload again",
		},
		{
			name: "failed read with corrupted files",
			args: args{passed: true, failedReads: 1,
				result: &CheckResult{Revisions: 1, CorruptedFiles: 1}},
			wantNot:  []error{ErrCheckFailed},
			wantText: "check: 1 chunks failed to read",
		},
		{
			name: "failed read and the summary of the downloads",
			args: args{err: ioSummary,
				result: &CheckResult{Revisions: 1, CorruptedChunks: 1}, failedReads: 1},
			wantIs:   []error{ioSummary},
			wantNot:  []error{ErrCheckFailed},
			wantText: "check: 1 chunks failed to read",
		},
		{
			name:     "failed rewrite of a file",
			args:     args{passed: true, result: &CheckResult{Revisions: 1}, failedFiles: 1},
			wantNot:  []error{ErrCheckFailed},
			wantText: "check: 1 files of revisions failed to upload again",
		},
		{
			name: "masked missing revision",
			args: args{err: maskedRevision, result: &CheckResult{},
				raw: "Snapshot test at revision 12345 does not exist"},
			wantIs:   []error{ErrRevisionNotFound, maskedRevision},
			wantText: "check: revision 12345 is not found",
		},
		{
			name: "masked corrupted chunk",
			args: args{err: maskedDecrypt, result: &CheckResult{Revisions: 1, CorruptedChunks: 1},
				raw: "Failed to decrypt the chunk ab1234cd: fake error"},
			wantResult: true,
			wantIs:     []error{ErrCheckFailed, maskedDecrypt},
		},
		{
			name: "failed load of the chunks after damage",
			args: args{err: chunkLoad,
				result: &CheckResult{Revisions: 1, MissingChunks: 1}},
			wantResult: true,
			wantIs:     []error{ErrCheckFailed, chunkLoad},
		},
		{
			name:    "failed load of the chunks",
			args:    args{err: chunkLoad, result: &CheckResult{Revisions: 1}},
			wantIs:  []error{chunkLoad},
			wantNot: []error{ErrCheckFailed},
		},
		{
			name:       "summary of the empty chunks",
			args:       args{err: emptySummary, result: &CheckResult{Revisions: 1}},
			wantResult: true,
			wantIs:     []error{ErrCheckFailed, emptySummary},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := checkOutcome(opCheck, tt.args.err, tt.args.raw, tt.args.passed,
				tt.args.result, checkFailures{
					rewrites: tt.args.failedRewrites,
					files:    tt.args.failedFiles,
					reads:    tt.args.failedReads,
				})
			var want *CheckResult
			if tt.wantResult {
				want = tt.args.result
			}
			if got != want {
				t.Errorf("checkOutcome() = %+v, want %+v", got, want)
			}
			if (err != nil) != (len(tt.wantIs) > 0 || len(tt.wantNot) > 0) {
				t.Errorf("checkOutcome() error = %v", err)
			}
			for _, target := range tt.wantIs {
				if !errors.Is(err, target) {
					t.Errorf("checkOutcome() error = %v, want %v", err, target)
				}
			}
			for _, target := range tt.wantNot {
				if errors.Is(err, target) {
					t.Errorf("checkOutcome() error = %v, want no %v", err, target)
				}
			}
			if tt.wantText != "" && (err == nil || !strings.Contains(err.Error(),
				tt.wantText)) {
				t.Errorf("checkOutcome() error = %v, want the text %q", err, tt.wantText)
			}
		})
	}
}
