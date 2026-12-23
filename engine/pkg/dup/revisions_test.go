// cspell:ignore duplicacy

package dup

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	duplicacy "duplicacy.invalid/v3/src"
)

// revisionFiles are the files that the second revision of the tests adds.
var revisionFiles = map[string]string{"d.txt": "fake text d\n"}

// testSnapshotDir is the directory of the snapshot files of the snapshot ID of the tests.
const testSnapshotDir = "snapshots/" + testSnapshotID + "/"

// errFakePermanent is the permanent failure of revisionFailStorage.
var errFakePermanent = errors.New("fake permanent failure")

// revisionFailStorage fails the reads of the revisions of the snapshot ID of the tests:
// the listing of the revisions listFails times with a transient error or always with
// errFakePermanent when permanent is set, and the information of a snapshot file
// infoFails times with a transient error. phantom, when it is not 0, is a revision that
// the listing adds and the storage lacks; cancel, when it is set, is called by the
// listing before it reads the storage.
type revisionFailStorage struct {
	duplicacy.Storage
	mu        sync.Mutex
	listFails int
	infoFails int
	permanent bool
	phantom   int
	cancel    context.CancelFunc
}

// transientFailure returns the transient error of a read and counts *fails down while
// it is positive, and nil after.
func (r *revisionFailStorage) transientFailure(fails *int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if *fails <= 0 {
		return nil
	}
	*fails--
	return &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
}

func (r *revisionFailStorage) ListFiles(
	threadIndex int, dir string,
) ([]string, []int64, error) {
	if dir != testSnapshotDir {
		return r.Storage.ListFiles(threadIndex, dir)
	}
	if r.cancel != nil {
		r.cancel()
	}
	if r.permanent {
		return nil, nil, errFakePermanent
	}
	if err := r.transientFailure(&r.listFails); err != nil {
		return nil, nil, err
	}
	files, sizes, err := r.Storage.ListFiles(threadIndex, dir)
	if err != nil || r.phantom == 0 {
		return files, sizes, err
	}
	return append(files, strconv.Itoa(r.phantom)), append(sizes, 1), nil
}

func (r *revisionFailStorage) GetFileInfo(
	threadIndex int, filePath string,
) (bool, bool, int64, error) {
	if strings.HasPrefix(filePath, testSnapshotDir) {
		if err := r.transientFailure(&r.infoFails); err != nil {
			return false, false, 0, err
		}
	}
	return r.Storage.GetFileInfo(threadIndex, filePath)
}

// revisionStore is a local storage of the tests with the revisions of the snapshot ID
// of the tests that Backup has made.
type revisionStore struct {
	url     string
	results []*BackupResult
	tags    []string
	// starts and ends are the times before and after the backup of every revision.
	starts []time.Time
	ends   []time.Time
	// copies are the entries of the copy directory at the backup of every revision.
	copies []map[string]fs.FileInfo
}

// newRevisionStore backs the copy directory of the tests up revisions times with the
// tags fake-tag-<number> to a new storage and closes the session; the second revision
// adds revisionFiles. The copy holds testFiles and the directory sub with a file and,
// but on Windows, a symbolic link to it.
func newRevisionStore(t *testing.T, revisions int) *revisionStore {
	t.Helper()
	keepGlobals(t)
	runAtError := duplicacy.RunAtError
	t.Cleanup(func() { duplicacy.RunAtError = runAtError })
	store := &revisionStore{url: filepath.Join(t.TempDir(), "storage")}
	opts := testOptions(t, store.url, testPassword, nil, fastRetry())
	s, err := Open(t.Context(), opts...)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer s.Close()
	writeCopy(t, s.copyDir, testFiles)
	sub := filepath.Join(s.copyDir, "sub")
	writeCopy(t, sub, map[string]string{"e.txt": "fake text e\n"})
	if runtime.GOOS != "windows" {
		if err := os.Symlink("e.txt", filepath.Join(sub, "link")); err != nil {
			t.Fatal(err)
		}
	}
	for i := range revisions {
		if i == 1 {
			writeCopy(t, s.copyDir, revisionFiles)
		}
		tag := "fake-tag-" + strconv.Itoa(i+1)
		start := time.Now()
		got, err := s.Backup(t.Context(), WithTag(tag))
		if err != nil {
			t.Fatalf("Backup() %d error = %v", i+1, err)
		}
		store.results = append(store.results, got)
		store.tags = append(store.tags, tag)
		store.starts = append(store.starts, start)
		store.ends = append(store.ends, time.Now())
		store.copies = append(store.copies, lstatCopy(t, s.copyDir))
	}
	return store
}

// lstatCopy returns the entries of the copy directory dir by their paths relative to
// it, with / as the separator and after the path of a directory, as duplicacy keeps
// them; symbolic links are not followed.
func lstatCopy(t *testing.T, dir string) map[string]fs.FileInfo {
	t.Helper()
	entries := map[string]fs.FileInfo{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			rel += "/"
		}
		entries[rel] = info
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// openReadTest opens a session of the test on storageURL without a copy directory, with
// a new state directory and storage over the storage of duplicacy; the session is
// closed after the test.
func openReadTest(
	t *testing.T, storageURL string, storage *revisionFailStorage, logger *slog.Logger,
) *Session {
	t.Helper()
	replaceCreateStorage(t, func(
		p duplicacy.Preference, readOnly bool, threads int,
	) duplicacy.Storage {
		storage.Storage = duplicacy.CreateStorage(p, readOnly, threads)
		return storage
	})
	return openTest(t, []SessionOption{
		WithStateDir(filepath.Join(t.TempDir(), "state")),
		WithURL(storageURL),
		WithSnapshotID(testSnapshotID),
		WithPassword(testPassword),
		WithThreads(1),
		WithLogger(logger),
		WithRetry(fastRetry()),
	})
}

// checkFiles checks that got holds every entry of want once with its path and type,
// and the size, the modification time and the mode of every regular file.
func checkFiles(t *testing.T, got []File, want map[string]fs.FileInfo) {
	t.Helper()
	seen := map[string]bool{}
	for _, f := range got {
		info, ok := want[f.Path]
		if !ok || seen[f.Path] {
			t.Errorf("Files() has an unexpected or repeated entry %+v", f)
			continue
		}
		seen[f.Path] = true
		if f.Mode.Type() != info.Mode().Type() {
			t.Errorf("Files() %s mode = %v, want the type of %v", f.Path, f.Mode,
				info.Mode())
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if f.Size != info.Size() || f.Mode != info.Mode() ||
			f.Time.Unix() != info.ModTime().Unix() {
			t.Errorf("Files() %s = %+v, want size %d, mode %v, time %v", f.Path, f,
				info.Size(), info.Mode(), info.ModTime())
		}
	}
	for path := range want {
		if !seen[path] {
			t.Errorf("Files() lacks %s", path)
		}
	}
}

func TestSession_Revisions(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	listing, cancelListing := context.WithCancel(t.Context())
	defer cancelListing()
	failing, cancelFailing := context.WithCancel(t.Context())
	defer cancelFailing()
	type args struct {
		ctx context.Context
	}
	tests := []struct {
		name string
		// revisions is the number of the backups before the read.
		revisions int
		storage   *revisionFailStorage
		args      args
		// want are the numbers of the revisions that the read gives.
		want    []int
		wantErr error
		// wantAttempts are the attempt numbers of the records of failed reads.
		wantAttempts []float64
	}{
		{
			name:    "no revisions",
			storage: &revisionFailStorage{},
			args:    args{ctx: t.Context()},
		},
		{
			name:      "two revisions",
			revisions: 2,
			storage:   &revisionFailStorage{},
			args:      args{ctx: t.Context()},
			want:      []int{1, 2},
		},
		{
			name:      "listed revision is gone",
			revisions: 2,
			storage:   &revisionFailStorage{phantom: 3},
			args:      args{ctx: t.Context()},
			want:      []int{1, 2},
		},
		{
			name:         "listing fails once",
			revisions:    2,
			storage:      &revisionFailStorage{listFails: 1},
			args:         args{ctx: t.Context()},
			want:         []int{1, 2},
			wantAttempts: []float64{1},
		},
		{
			name:      "listing fails permanently",
			revisions: 1,
			storage:   &revisionFailStorage{permanent: true},
			args:      args{ctx: t.Context()},
			wantErr:   errFakePermanent,
		},
		{
			name:      "canceled",
			revisions: 1,
			storage:   &revisionFailStorage{},
			args:      args{ctx: canceled},
			wantErr:   context.Canceled,
		},
		{
			name:    "canceled during the listing of no revisions",
			storage: &revisionFailStorage{cancel: cancelListing},
			args:    args{ctx: listing},
			wantErr: context.Canceled,
		},
		{
			name:      "canceled during the failing listing",
			revisions: 1,
			storage:   &revisionFailStorage{permanent: true, cancel: cancelFailing},
			args:      args{ctx: failing},
			wantErr:   context.Canceled,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newRevisionStore(t, tt.revisions)
			var buf bytes.Buffer
			s := openReadTest(t, store.url, tt.storage, newLogger(&buf, slog.LevelDebug))
			got, err := s.Revisions(tt.args.ctx)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Revisions() error = %v, want %v", err, tt.wantErr)
			}
			if err != nil {
				if got != nil || !strings.HasPrefix(err.Error(), opRevisions+": ") {
					t.Errorf("Revisions() = %+v, error = %q", got, err.Error())
				}
				return
			}
			if len(got) != len(tt.want) {
				t.Fatalf("Revisions() = %+v, want the revisions %v", got, tt.want)
			}
			for i, number := range tt.want {
				r, k := got[i], number-1
				result := store.results[k]
				if r.Number != number || r.Tag != store.tags[k] ||
					r.Files != result.Files || r.Bytes != result.Bytes {
					t.Errorf("Revisions()[%d] = %+v, want %d with the tag %s and %+v",
						i, r, number, store.tags[k], result)
				}
				if r.Time.Before(store.starts[k].Truncate(time.Second)) ||
					r.Time.After(store.ends[k]) {
					t.Errorf("Revisions()[%d] time = %v, want from %v to %v", i, r.Time,
						store.starts[k], store.ends[k])
				}
			}
			if got := attempts(t, &buf, opRevisions); !reflect.DeepEqual(got,
				tt.wantAttempts) {
				t.Errorf("attempts = %v, want %v", got, tt.wantAttempts)
			}
		})
	}
}

func TestSession_Files(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	type args struct {
		ctx      context.Context
		revision int
	}
	tests := []struct {
		name    string
		storage *revisionFailStorage
		args    args
		// wantErr is the error that the read gives; wantFail – any error.
		wantErr  error
		wantFail bool
		// wantAttempts are the attempt numbers of the records of failed reads.
		wantAttempts []float64
	}{
		{
			name:    "first revision",
			storage: &revisionFailStorage{},
			args:    args{ctx: t.Context(), revision: 1},
		},
		{
			name:    "second revision",
			storage: &revisionFailStorage{},
			args:    args{ctx: t.Context(), revision: 2},
		},
		{
			name:         "snapshot read fails once",
			storage:      &revisionFailStorage{infoFails: 1},
			args:         args{ctx: t.Context(), revision: 2},
			wantAttempts: []float64{1},
		},
		{
			name:    "missing revision",
			storage: &revisionFailStorage{},
			args:    args{ctx: t.Context(), revision: 3},
			wantErr: ErrRevisionNotFound,
		},
		{
			name:     "revision zero",
			storage:  &revisionFailStorage{},
			args:     args{ctx: t.Context()},
			wantFail: true,
		},
		{
			name:    "canceled",
			storage: &revisionFailStorage{},
			args:    args{ctx: canceled, revision: 1},
			wantErr: context.Canceled,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newRevisionStore(t, 2)
			var buf bytes.Buffer
			s := openReadTest(t, store.url, tt.storage, newLogger(&buf, slog.LevelDebug))
			goroutines := runtime.NumGoroutine()
			got, err := s.Files(tt.args.ctx, tt.args.revision)
			waitGoroutines(t, goroutines)
			wrongErr := tt.wantErr != nil && !errors.Is(err, tt.wantErr)
			if (err != nil) != (tt.wantFail || tt.wantErr != nil) || wrongErr {
				t.Fatalf("Files() error = %v, want %v, any error %v", err, tt.wantErr,
					tt.wantFail)
			}
			if err != nil {
				if got != nil || !strings.HasPrefix(err.Error(), opFiles+": ") {
					t.Errorf("Files() = %+v, error = %q", got, err.Error())
				}
				if _, ok := errors.AsType[*Error](err); tt.wantFail && ok {
					t.Errorf("Files() error = %v, want one before a read", err)
				}
				if errors.Is(tt.wantErr, ErrRevisionNotFound) {
					e, ok := errors.AsType[*Error](err)
					want := "list files: revision 3 is not found"
					if !ok || e.LogID != logIDSnapshotNotExist || err.Error() != want {
						t.Errorf("Files() error = %q, want %q with the log ID %s",
							err.Error(), want, logIDSnapshotNotExist)
					}
				}
				return
			}
			checkFiles(t, got, store.copies[tt.args.revision-1])
			if got := attempts(t, &buf, opFiles); !reflect.DeepEqual(got,
				tt.wantAttempts) {
				t.Errorf("attempts = %v, want %v", got, tt.wantAttempts)
			}
		})
	}
}

func TestSession_listFiles(t *testing.T) {
	type args struct {
		ctx context.Context
		// snapshot is nil for the first revision of a new store.
		snapshot *duplicacy.Snapshot
	}
	tests := []struct {
		name string
		args args
		// extraFiles is added to the count of the files of the downloaded snapshot.
		extraFiles int64
		wantErr    bool
	}{
		{
			name: "no files",
			args: args{ctx: t.Context(), snapshot: &duplicacy.Snapshot{}},
		},
		{
			name: "files without their list",
			args: args{
				ctx:      t.Context(),
				snapshot: &duplicacy.Snapshot{NumberOfFiles: 2, FileSize: 10},
			},
			wantErr: true,
		},
		{
			name: "bytes without their list",
			args: args{
				ctx:      t.Context(),
				snapshot: &duplicacy.Snapshot{FileSize: 4096},
			},
			wantErr: true,
		},
		{
			name: "list as long as the count",
			args: args{ctx: t.Context()},
		},
		{
			// duplicacy counts a file that has become empty during the backup and does
			// not list it.
			name:       "list shorter than the count",
			args:       args{ctx: t.Context()},
			extraFiles: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Session{}
			var got []File
			list := func(snapshot *duplicacy.Snapshot) error {
				return s.listFiles(tt.args.ctx, snapshot, func(f File) {
					got = append(got, f)
				})
			}
			var err error
			if tt.args.snapshot != nil {
				err = list(tt.args.snapshot)
			} else {
				store := newRevisionStore(t, 1)
				s = openReadTest(t, store.url, &revisionFailStorage{}, nil)
				err = s.readAttempts(t.Context(), opFiles,
					func(manager *duplicacy.BackupManager) error {
						snapshot := manager.SnapshotManager.DownloadSnapshot(
							testSnapshotID, 1)
						snapshot.NumberOfFiles += tt.extraFiles
						return list(snapshot)
					})
			}
			if (err != nil) != tt.wantErr || tt.args.snapshot != nil && got != nil {
				t.Errorf("listFiles() = %+v, error = %v, wantErr %v", got, err,
					tt.wantErr)
			}
		})
	}
}

func TestSession_Backup_noCopyDir(t *testing.T) {
	type args struct {
		ctx  context.Context
		opts []BackupOption
	}
	tests := []struct {
		name string
		args args
	}{
		{
			name: "session without a copy directory",
			args: args{ctx: t.Context()},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newRevisionStore(t, 0)
			s := openReadTest(t, store.url, &revisionFailStorage{}, nil)
			got, err := s.Backup(tt.args.ctx, tt.args.opts...)
			if got != nil || err == nil ||
				!strings.Contains(err.Error(), "copy directory") {
				t.Errorf("Backup() = %+v, error = %v, want an error about the copy "+
					"directory", got, err)
			}
			revisions, err := s.Revisions(t.Context())
			if err != nil || len(revisions) != 0 {
				t.Errorf("Revisions() after Backup() = %+v, error = %v, want none",
					revisions, err)
			}
		})
	}
}
