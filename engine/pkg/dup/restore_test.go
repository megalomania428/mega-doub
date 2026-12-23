// cspell:ignore duplicacy

package dup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	duplicacy "duplicacy.invalid/v3/src"
)

// openRestoreTest opens a session of the test with a copy directory on the storage
// storageURL with the options extra after the ones of the tests; the session is closed
// after the test.
func openRestoreTest(t *testing.T, storageURL string, extra ...SessionOption) *Session {
	t.Helper()
	opts := readOptions(t, storageURL, testPassword, nil, fastRetry())
	return openTest(t, append(opts, extra...))
}

// revisionTree returns the entries of the second revision of newRevisionStore by their
// paths, as restoredTree gives them.
func revisionTree() map[string]string {
	tree := map[string]string{"sub/": "dir", "sub/e.txt": "fake text e\n"}
	maps.Copy(tree, testFiles)
	maps.Copy(tree, revisionFiles)
	if runtime.GOOS != "windows" {
		tree["sub/link"] = "link to e.txt"
	}
	return tree
}

// restoredTree returns the entries of dir by their paths relative to it, as lstatCopy
// gives them: the content of a regular file, "dir" for a directory and "link to
// <target>" for a symbolic link.
func restoredTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	for rel, info := range lstatCopy(t, dir) {
		path := filepath.Join(dir, filepath.FromSlash(strings.TrimSuffix(rel, "/")))
		switch {
		case info.IsDir():
			tree[rel] = "dir"
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				t.Fatal(err)
			}
			tree[rel] = "link to " + target
		default:
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			tree[rel] = string(content)
		}
	}
	return tree
}

// treeFiles returns the number of the regular files of tree and their total size.
func treeFiles(tree map[string]string) (int64, int64) {
	var files, size int64
	for rel, entry := range tree {
		if strings.HasSuffix(rel, "/") || strings.HasPrefix(entry, "link to ") {
			continue
		}
		files++
		size += int64(len(entry))
	}
	return files, size
}

// failChunkStorage fails the downloads of the chunks with errFakePermanent once failing
// is set.
type failChunkStorage struct {
	duplicacy.Storage
	failing atomic.Bool
}

func (f *failChunkStorage) DownloadFile(
	threadIndex int, filePath string, chunk *duplicacy.Chunk,
) error {
	if f.failing.Load() && strings.HasPrefix(filePath, "chunks/") {
		return errFakePermanent
	}
	return f.Storage.DownloadFile(threadIndex, filePath, chunk)
}

// missingChunkStorage fails the downloads of the chunk with the ID id with
// errFakePermanent after the first skip ones, as if the chunk were lost.
type missingChunkStorage struct {
	duplicacy.Storage
	id    string
	skip  int32
	count atomic.Int32
}

func (m *missingChunkStorage) DownloadFile(
	threadIndex int, filePath string, chunk *duplicacy.Chunk,
) error {
	rest, ok := strings.CutPrefix(filePath, "chunks/")
	if ok && strings.ReplaceAll(rest, "/", "") == m.id && m.count.Add(1) > m.skip {
		return errFakePermanent
	}
	return m.Storage.DownloadFile(threadIndex, filePath, chunk)
}

// flakyChunkStorage disturbs the download of the chunk with the ID id that follows the
// first skip ones: it fails it once with io.ErrUnexpectedEOF, which duplicacy retries,
// or with fossil it turns the chunk into a fossil before it, which duplicacy then finds.
// count counts the downloads of the chunk and of its fossil.
type flakyChunkStorage struct {
	duplicacy.Storage
	id     string
	skip   int32
	fossil bool
	count  atomic.Int32
}

func (f *flakyChunkStorage) DownloadFile(
	threadIndex int, filePath string, chunk *duplicacy.Chunk,
) error {
	rest, ok := strings.CutPrefix(filePath, "chunks/")
	id := strings.TrimSuffix(strings.ReplaceAll(rest, "/", ""), ".fsl")
	if !ok || id != f.id {
		return f.Storage.DownloadFile(threadIndex, filePath, chunk)
	}
	n := f.count.Add(1)
	if !f.fossil && n == f.skip+1 {
		return io.ErrUnexpectedEOF
	}
	err := f.Storage.DownloadFile(threadIndex, filePath, chunk)
	if f.fossil && n == f.skip && err == nil {
		err = f.MoveFile(threadIndex, filePath, filePath+".fsl")
	}
	return err
}

// prunedStorage reports the file of a revision as missing after it has reported it once,
// as after a prune of another process.
type prunedStorage struct {
	duplicacy.Storage
	path string
	seen atomic.Bool
}

func (p *prunedStorage) GetFileInfo(
	threadIndex int, filePath string,
) (bool, bool, int64, error) {
	exist, isDir, size, err := p.Storage.GetFileInfo(threadIndex, filePath)
	if filePath == p.path && err == nil && exist && p.seen.Swap(true) {
		return false, false, 0, nil
	}
	return exist, isDir, size, err
}

func TestRestoreCounter_observe(t *testing.T) {
	type args struct {
		logID   string
		message string
	}
	tests := []struct {
		name      string
		args      args
		wantFiles int64
		wantBytes int64
	}{
		{name: "file", args: args{logID: logIDDownloadDone,
			message: "Downloaded sub/a b.txt (12)"}, wantFiles: 1, wantBytes: 12},
		{name: "parentheses in the path", args: args{logID: logIDDownloadDone,
			message: "Downloaded a (1).txt (7)"}, wantFiles: 1, wantBytes: 7},
		{name: "empty file", args: args{logID: logIDDownloadDone,
			message: "Downloaded e.txt (0)"}, wantFiles: 1},
		{name: "symbolic link", args: args{logID: logIDDownloadDone,
			message: "Symlink sub/link updated"}},
		{name: "other log ID", args: args{logID: "DOWNLOAD_SKIP",
			message: "Downloaded a.txt (5)"}},
		{name: "size is not a number", args: args{logID: logIDDownloadDone,
			message: "Downloaded a.txt (five)"}},
		{name: "negative size", args: args{logID: logIDDownloadDone,
			message: "Downloaded a.txt (-5)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var c restoreCounter
			c.observe(tt.args.logID, tt.args.message)
			if c.files != tt.wantFiles || c.bytes != tt.wantBytes {
				t.Errorf("restoreCounter.observe() files, bytes = %d, %d, want %d, %d",
					c.files, c.bytes, tt.wantFiles, tt.wantBytes)
			}
		})
	}
}

func TestSession_Restore(t *testing.T) {
	store := newRevisionStore(t, 2)
	bars := finishBars(t)
	s := openRestoreTest(t, store.url, WithProgress(&syncBuffer{}, "bytes"))
	dir := filepath.Join(t.TempDir(), "restore", "2")
	got, err := s.Restore(t.Context(), 2, dir)
	if err != nil {
		t.Fatalf("Session.Restore() error = %v", err)
	}
	want := revisionTree()
	if tree := restoredTree(t, dir); !reflect.DeepEqual(tree, want) {
		t.Errorf("restored tree = %v, want %v", tree, want)
	}
	for rel, info := range lstatCopy(t, dir) {
		original, ok := store.copies[1][rel]
		if !ok || !info.Mode().IsRegular() {
			continue
		}
		if info.Mode() != original.Mode() ||
			info.ModTime().Unix() != original.ModTime().Unix() {
			t.Errorf("%s: mode %v, time %v, want %v, %v", rel, info.Mode(),
				info.ModTime(), original.Mode(), original.ModTime())
		}
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o700 {
		t.Errorf("permissions of the created directory = %v, want 0700", perm)
	}
	files, size := treeFiles(want)
	if got.Revision != 2 || got.Files != files || got.Bytes != size || got.Failed != 0 ||
		got.Duration <= 0 {
		t.Errorf("Session.Restore() = %+v, want revision 2, %d files of %d bytes, no "+
			"failed files and a duration", got, files, size)
	}
	if len(*bars) != 1 {
		t.Fatalf("progress bars = %d, want 1", len(*bars))
	}
	bar := (*bars)[0]
	bar.mu.Lock()
	errs := bar.errs
	bar.mu.Unlock()
	if len(errs) != 1 || errs[0] != nil {
		t.Errorf("Finish() calls = %v, want one with nil", errs)
	}
}

func TestSession_Restore_patterns(t *testing.T) {
	store := newRevisionStore(t, 2)
	s := openRestoreTest(t, store.url)
	all := revisionTree()
	tests := []struct {
		name     string
		patterns []string
		// keep tells whether an entry of the revision is restored.
		keep func(rel string) bool
	}{
		{
			name:     "include",
			patterns: []string{"+a.txt"},
			keep:     func(rel string) bool { return rel == "a.txt" },
		},
		{
			name:     "path without a prefix",
			patterns: []string{"a.txt"},
			keep:     func(rel string) bool { return rel == "a.txt" },
		},
		{
			name:     "exclude",
			patterns: []string{"-a.txt"},
			keep:     func(rel string) bool { return rel != "a.txt" },
		},
		{
			name:     "exclude after --",
			patterns: []string{"--a.txt"},
			keep:     func(rel string) bool { return rel != "a.txt" },
		},
		{
			name:     "include regular expression",
			patterns: []string{`i:\.txt$`},
			// The parent directory of a selected file is created.
			keep: func(rel string) bool {
				return strings.HasSuffix(rel, ".txt") || rel == "sub/"
			},
		},
		{
			name:     "exclude regular expression",
			patterns: []string{`e:\.bin$`},
			keep:     func(rel string) bool { return rel != "c.bin" },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := maps.Clone(all)
			maps.DeleteFunc(want, func(rel, _ string) bool { return !tt.keep(rel) })
			dir := filepath.Join(t.TempDir(), "restore")
			got, err := s.Restore(t.Context(), 2, dir, WithPatterns(tt.patterns...))
			if err != nil {
				t.Fatalf("Session.Restore() error = %v", err)
			}
			if tree := restoredTree(t, dir); !reflect.DeepEqual(tree, want) {
				t.Errorf("restored tree = %v, want %v", tree, want)
			}
			files, size := treeFiles(want)
			if got.Files != files || got.Bytes != size || got.Failed != 0 {
				t.Errorf("Session.Restore() = %+v, want %d files of %d bytes", got, files,
					size)
			}
		})
	}
}

func TestSession_Restore_overwrite(t *testing.T) {
	store := newRevisionStore(t, 2)
	s := openRestoreTest(t, store.url)
	want := revisionTree()
	t.Run("changed and extra files", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "restore")
		if _, err := s.Restore(t.Context(), 2, dir); err != nil {
			t.Fatalf("Session.Restore() error = %v", err)
		}
		writeCopy(t, dir, map[string]string{"a.txt": "fake changed\n", "x.txt": "fake x\n"})
		got, err := s.Restore(t.Context(), 2, dir, WithOverwrite(true))
		if err != nil {
			t.Fatalf("Session.Restore() with overwrite error = %v", err)
		}
		withExtra := maps.Clone(want)
		withExtra["x.txt"] = "fake x\n"
		if tree := restoredTree(t, dir); !reflect.DeepEqual(tree, withExtra) {
			t.Errorf("tree after overwrite = %v, want %v", tree, withExtra)
		}
		if size := int64(len(testFiles["a.txt"])); got.Files != 1 || got.Bytes != size {
			t.Errorf("Session.Restore() with overwrite = %+v, want 1 file of %d bytes", got,
				size)
		}
		got, err = s.Restore(t.Context(), 2, dir, WithOverwrite(true), WithDelete(true))
		if err != nil {
			t.Fatalf("Session.Restore() with delete error = %v", err)
		}
		if tree := restoredTree(t, dir); !reflect.DeepEqual(tree, want) {
			t.Errorf("tree after delete = %v, want %v", tree, want)
		}
		if got.Files != 0 || got.Bytes != 0 {
			t.Errorf("Session.Restore() with delete = %+v, want no files", got)
		}
	})
	t.Run("own .duplicacy stays", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "restore")
		marker := filepath.Join(dir, duplicacy.DUPLICACY_DIRECTORY)
		if err := os.MkdirAll(marker, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Restore(t.Context(), 2, dir, WithOverwrite(true)); err != nil {
			t.Fatalf("Session.Restore() error = %v", err)
		}
		withMarker := maps.Clone(want)
		withMarker[duplicacy.DUPLICACY_DIRECTORY+"/"] = "dir"
		if tree := restoredTree(t, dir); !reflect.DeepEqual(tree, withMarker) {
			t.Errorf("restored tree = %v, want %v", tree, withMarker)
		}
	})
}

func TestSession_Restore_refused(t *testing.T) {
	store := newRevisionStore(t, 1)
	s := openRestoreTest(t, store.url)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	comments := filepath.Join(t.TempDir(), "patterns")
	if err := os.WriteFile(comments, []byte("# all\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	type args struct {
		ctx      context.Context
		revision int
		opts     []RestoreOption
	}
	tests := []struct {
		name string
		args args
		// dir returns the directory of the restore; nil – a new path in a temporary
		// directory.
		dir func(t *testing.T) string
		// prepare, unless nil, creates dir before the restore.
		prepare func(t *testing.T, dir string)
		// other tells that dir is not a directory of the test, so its state is not
		// checked.
		other     bool
		wantErr   error
		wantLogID string
		// wantPathOp, unless empty, is the operation of the *fs.PathError that the
		// restore returns, so that the refusal is before duplicacy starts.
		wantPathOp string
	}{
		{name: "revision 0", args: args{revision: 0}},
		{name: "relative directory", args: args{revision: 1},
			dir: func(*testing.T) string { return "restore-relative" }},
		{name: "delete with patterns", args: args{revision: 1,
			opts: []RestoreOption{WithDelete(true), WithPatterns("+a.txt")}}},
		{name: "delete with persist", args: args{revision: 1,
			opts: []RestoreOption{WithDelete(true), WithPersist(true)}}},
		{name: "no threads", args: args{revision: 1,
			opts: []RestoreOption{WithRestoreThreads(0)}}},
		{name: "more threads than the storage", args: args{revision: 1,
			opts: []RestoreOption{WithRestoreThreads(2)}}},
		{name: "copy directory", args: args{revision: 1},
			dir:   func(*testing.T) string { return s.copyDir },
			other: true, wantErr: ErrForbiddenDir},
		{name: "inside the copy directory", args: args{revision: 1},
			dir:     func(*testing.T) string { return filepath.Join(s.copyDir, "r") },
			wantErr: ErrForbiddenDir},
		{name: "holds the state directory", args: args{revision: 1},
			dir:   func(*testing.T) string { return filepath.Dir(s.stateDir) },
			other: true, wantErr: ErrForbiddenDir},
		{name: "inside the storage", args: args{revision: 1},
			dir:     func(*testing.T) string { return filepath.Join(store.url, "r") },
			wantErr: ErrForbiddenDir},
		{name: "not empty", args: args{revision: 1},
			prepare: func(t *testing.T, dir string) {
				writeCopy(t, dir, map[string]string{"keep.txt": "fake keep\n"})
			},
			wantErr: ErrDirNotEmpty},
		{name: "not a directory", args: args{revision: 1},
			prepare: func(t *testing.T, dir string) {
				if err := os.WriteFile(dir, []byte("fake file\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			other: true},
		{name: "bad regular expression", args: args{revision: 1,
			opts: []RestoreOption{WithPatterns("i:(")}}, wantLogID: "SNAPSHOT_FILTER"},
		{name: "only comments and empty lines", args: args{revision: 1,
			opts: []RestoreOption{WithPatterns("# all", "  ")}}},
		{name: "file of comments", args: args{revision: 1,
			opts: []RestoreOption{WithPatterns("@" + comments)}}},
		{name: "missing revision", args: args{revision: 9}, wantErr: ErrRevisionNotFound,
			wantLogID: logIDSnapshotNotExist},
		{name: "missing revision with a bad pattern", args: args{revision: 9,
			opts: []RestoreOption{WithPatterns("i:(")}}, wantErr: ErrRevisionNotFound,
			wantLogID: logIDSnapshotNotExist},
		{name: "missing revision in a directory with an entry", args: args{revision: 9},
			prepare: func(t *testing.T, dir string) {
				writeCopy(t, dir, map[string]string{"keep.txt": "fake keep\n"})
			},
			wantErr: ErrRevisionNotFound, wantLogID: logIDSnapshotNotExist},
		{name: "missing revision in the copy directory", args: args{revision: 9},
			dir:   func(*testing.T) string { return s.copyDir },
			other: true, wantErr: ErrRevisionNotFound, wantLogID: logIDSnapshotNotExist},
		{name: "directory without search permission", args: args{revision: 1},
			prepare: func(t *testing.T, dir string) {
				if runtime.GOOS == "windows" {
					t.Skip("Windows has no search permission of directories")
				}
				if os.Geteuid() == 0 {
					t.Skip("root ignores the permissions")
				}
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dir, 0o600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			},
			other: true, wantErr: fs.ErrPermission, wantPathOp: "lstat"},
		{name: "canceled context", args: args{ctx: canceled, revision: 1},
			wantErr: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := tt.args.ctx
			if ctx == nil {
				ctx = t.Context()
			}
			dir := filepath.Join(t.TempDir(), "restore")
			if tt.dir != nil {
				dir = tt.dir(t)
			}
			if tt.prepare != nil {
				tt.prepare(t, dir)
			}
			got, err := s.Restore(ctx, tt.args.revision, dir, tt.args.opts...)
			if err == nil || got != nil {
				t.Fatalf("Session.Restore() = %+v, %v, want an error", got, err)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("Session.Restore() error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantLogID != "" {
				if e, ok := errors.AsType[*Error](err); !ok || e.LogID != tt.wantLogID {
					t.Errorf("Session.Restore() error = %v, want the *Error of %s", err,
						tt.wantLogID)
				}
			}
			if tt.wantPathOp != "" {
				pe, ok := errors.AsType[*fs.PathError](err)
				if !ok || pe.Op != tt.wantPathOp {
					t.Errorf("Session.Restore() error = %v, want the *fs.PathError of %s",
						err, tt.wantPathOp)
				}
			}
			if !strings.HasPrefix(err.Error(), opRestore) {
				t.Errorf("Session.Restore() error = %q, want the prefix %q", err, opRestore)
			}
			switch {
			case tt.other:
			case tt.prepare != nil:
				want := map[string]string{"keep.txt": "fake keep\n"}
				if tree := restoredTree(t, dir); !reflect.DeepEqual(tree, want) {
					t.Errorf("tree after the refusal = %v, want %v", tree, want)
				}
			default:
				if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s after the refusal: error = %v, want it missing", dir, err)
				}
			}
		})
	}
}

func TestSession_Restore_relativeGuards(t *testing.T) {
	store := newRevisionStore(t, 1)
	base := filepath.Dir(store.url)
	t.Chdir(base)
	s := openRestoreTest(t, "flat://"+filepath.Base(store.url), WithCopyDir("copy"),
		WithStateDir("state"))
	tests := []struct {
		name string
		dir  string
	}{
		{name: "copy directory", dir: filepath.Join(base, "copy")},
		{name: "inside the copy directory", dir: filepath.Join(base, "copy", "r")},
		{name: "inside the state directory", dir: filepath.Join(base, "state", "r")},
		{name: "inside the storage", dir: filepath.Join(store.url, "r")},
		{name: "holds all", dir: base},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.Restore(t.Context(), 1, tt.dir)
			if got != nil || !errors.Is(err, ErrForbiddenDir) {
				t.Errorf("Session.Restore() = %+v, %v, want %v", got, err,
					ErrForbiddenDir)
			}
		})
	}
	for _, rel := range []string{"copy/r", "state/r", "storage/r"} {
		dir := filepath.Join(base, filepath.FromSlash(rel))
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s after the refusals: error = %v, want it missing", dir, err)
		}
	}
}

func TestSession_Restore_emptyFiles(t *testing.T) {
	s := openBackupTest(t)
	writeCopy(t, s.copyDir, map[string]string{"a.txt": ""})
	if _, err := s.Backup(t.Context()); err != nil {
		t.Fatalf("Session.Backup() error = %v", err)
	}
	dir := filepath.Join(t.TempDir(), "restore")
	got, err := s.Restore(t.Context(), 1, dir)
	if got != nil || err == nil || !strings.HasPrefix(err.Error(), opRestore) ||
		!strings.Contains(err.Error(), "duplicacy failed") {
		t.Fatalf("Session.Restore() = %+v, %v, want the failure of duplicacy in %s",
			got, err, opRestore)
	}
	marker := filepath.Join(dir, duplicacy.DUPLICACY_DIRECTORY)
	if _, err := os.Lstat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s after the failure: error = %v, want it missing", marker, err)
	}
	if _, err := s.Revisions(t.Context()); err != nil {
		t.Errorf("Session.Revisions() after the failure: error = %v", err)
	}
}

func TestSession_Restore_missingFileList(t *testing.T) {
	store := newRevisionStore(t, 1)
	tests := []struct {
		name string
		// skip is the number of the downloads of the list of the files that succeed.
		skip int32
	}{
		{name: "lost before the check"},
		{name: "lost after the check", skip: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			storage := &missingChunkStorage{skip: tt.skip}
			replaceCreateStorage(t, func(
				p duplicacy.Preference, readOnly bool, threads int,
			) duplicacy.Storage {
				storage.Storage = duplicacy.CreateStorage(p, readOnly, threads)
				return storage
			})
			s := openRestoreTest(t, store.url)
			snapshot := downloadSnapshot(t, s, 1)
			if len(snapshot.FileSequence) == 0 {
				t.Fatal("revision 1 has no list of the files")
			}
			storage.id = s.config.GetChunkIDFromHash(snapshot.FileSequence[0])
			dir := filepath.Join(t.TempDir(), "restore")
			keep := map[string]string{"keep.txt": "fake keep\n"}
			writeCopy(t, dir, keep)
			got, err := s.Restore(t.Context(), 1, dir, WithOverwrite(true),
				WithPersist(true))
			if e, ok := errors.AsType[*Error](err); got != nil || !ok ||
				e.LogID != "DOWNLOAD_CHUNK" {
				t.Errorf("Session.Restore() = %+v, %v, want the *Error of DOWNLOAD_CHUNK",
					got, err)
			}
			if tree := restoredTree(t, dir); !reflect.DeepEqual(tree, keep) {
				t.Errorf("tree after the failure = %v, want %v", tree, keep)
			}
		})
	}
}

func TestSession_Restore_metadataWarnings(t *testing.T) {
	tests := []struct {
		name   string
		fossil bool
		// downloads is the least number of the downloads of the list of the files.
		downloads int32
	}{
		{name: "retried download", downloads: 3},
		{name: "chunk found as a fossil", fossil: true, downloads: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newRevisionStore(t, 2)
			storage := &flakyChunkStorage{skip: 1, fossil: tt.fossil}
			replaceCreateStorage(t, func(
				p duplicacy.Preference, readOnly bool, threads int,
			) duplicacy.Storage {
				storage.Storage = duplicacy.CreateStorage(p, readOnly, threads)
				return storage
			})
			s := openRestoreTest(t, store.url)
			snapshot := downloadSnapshot(t, s, 2)
			if len(snapshot.FileSequence) == 0 {
				t.Fatal("revision 2 has no list of the files")
			}
			storage.id = s.config.GetChunkIDFromHash(snapshot.FileSequence[0])
			dir := filepath.Join(t.TempDir(), "restore")
			if _, err := s.Restore(t.Context(), 2, dir, WithPersist(true)); err != nil {
				t.Fatalf("Session.Restore() error = %v", err)
			}
			want := revisionTree()
			if tree := restoredTree(t, dir); !reflect.DeepEqual(tree, want) {
				t.Errorf("restored tree = %v, want %v", tree, want)
			}
			if n := storage.count.Load(); n < tt.downloads {
				t.Errorf("downloads of the list of the files = %d, want at least %d", n,
					tt.downloads)
			}
		})
	}
}

func TestSession_Restore_dirWithDotDot(t *testing.T) {
	store := newRevisionStore(t, 2)
	s := openRestoreTest(t, store.url)
	marker := duplicacy.DUPLICACY_DIRECTORY
	files := map[string]string{"keep.txt": "fake keep\n", marker + "/keep": "fake keep\n"}
	keep := maps.Clone(files)
	keep[marker+"/"] = "dir"
	withMarker := revisionTree()
	withMarker[marker+"/"] = "dir"
	withMarker[marker+"/keep"] = "fake keep\n"
	tests := []struct {
		name     string
		opts     []RestoreOption
		wantErr  error
		wantTree map[string]string
	}{
		{name: "refused", wantErr: ErrDirNotEmpty, wantTree: keep},
		{
			name:     "overwrite and delete",
			opts:     []RestoreOption{WithOverwrite(true), WithDelete(true)},
			wantTree: withMarker,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := t.TempDir()
			old := filepath.Join(base, "old")
			if err := os.MkdirAll(filepath.Join(old, marker), 0o700); err != nil {
				t.Fatal(err)
			}
			writeCopy(t, old, files)
			sep := string(filepath.Separator)
			dir := strings.Join([]string{base, "new", "..", "old"}, sep)
			got, err := s.Restore(t.Context(), 2, dir, tt.opts...)
			if (got == nil) != (tt.wantErr != nil) || !errors.Is(err, tt.wantErr) {
				t.Errorf("Session.Restore() = %+v, %v, want the error %v", got, err,
					tt.wantErr)
			}
			_, err = os.Lstat(filepath.Join(base, "new"))
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("new after the restore: error = %v, want it missing", err)
			}
			if tree := restoredTree(t, old); !reflect.DeepEqual(tree, tt.wantTree) {
				t.Errorf("tree of old = %v, want %v", tree, tt.wantTree)
			}
		})
	}
}

func TestSession_Restore_noCopyDir(t *testing.T) {
	store := newRevisionStore(t, 1)
	s := openReadTest(t, store.url, &revisionFailStorage{}, nil)
	dir := filepath.Join(t.TempDir(), "restore")
	got, err := s.Restore(t.Context(), 1, dir)
	if err == nil || got != nil || !strings.Contains(err.Error(), "copy directory") {
		t.Errorf("Session.Restore() = %+v, %v, want the error of the copy directory", got,
			err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s after the refusal: error = %v, want it missing", dir, err)
	}
}

func TestSession_Restore_closed(t *testing.T) {
	store := newRevisionStore(t, 1)
	s := openRestoreTest(t, store.url)
	s.Close()
	got, err := s.Restore(t.Context(), 1, filepath.Join(t.TempDir(), "restore"))
	if got != nil || !errors.Is(err, errSessionClosed) {
		t.Errorf("Session.Restore() = %+v, %v, want %v", got, err, errSessionClosed)
	}
}

func TestSession_Restore_failedFiles(t *testing.T) {
	store := newRevisionStore(t, 1)
	storage := &failChunkStorage{}
	replaceCreateStorage(t, func(
		p duplicacy.Preference, readOnly bool, threads int,
	) duplicacy.Storage {
		storage.Storage = duplicacy.CreateStorage(p, readOnly, threads)
		return storage
	})
	// The metadata chunks are downloaded before the start of the restore.
	replaceEventHook(t, func(event duplicacy.ProgressEvent) {
		if event.Operation == duplicacy.ProgressOperationRestore &&
			event.Kind == duplicacy.ProgressKindStart {
			storage.failing.Store(true)
		}
	})
	s := openRestoreTest(t, store.url)
	t.Run("persist", func(t *testing.T) {
		storage.failing.Store(false)
		got, err := s.Restore(t.Context(), 1, filepath.Join(t.TempDir(), "restore"),
			WithPersist(true))
		if !errors.Is(err, ErrFilesNotRestored) {
			t.Fatalf("Session.Restore() error = %v, want %v", err, ErrFilesNotRestored)
		}
		if err.Error() != "restore: 4 files are not restored" {
			t.Errorf("Session.Restore() error = %q", err)
		}
		if got == nil || got.Revision != 1 || got.Failed != 4 || got.Files != 0 {
			t.Errorf("Session.Restore() = %+v, want 4 failed files and none restored", got)
		}
	})
	t.Run("persist with one file", func(t *testing.T) {
		storage.failing.Store(false)
		got, err := s.Restore(t.Context(), 1, filepath.Join(t.TempDir(), "restore"),
			WithPersist(true), WithPatterns("+a.txt"))
		if !errors.Is(err, ErrFilesNotRestored) {
			t.Fatalf("Session.Restore() error = %v, want %v", err, ErrFilesNotRestored)
		}
		if err.Error() != "restore: 1 file is not restored" {
			t.Errorf("Session.Restore() error = %q", err)
		}
		if got == nil || got.Failed != 1 || got.Files != 0 {
			t.Errorf("Session.Restore() = %+v, want 1 failed file and none restored", got)
		}
	})
	t.Run("without persist", func(t *testing.T) {
		storage.failing.Store(false)
		got, err := s.Restore(t.Context(), 1, filepath.Join(t.TempDir(), "restore"))
		e, ok := errors.AsType[*Error](err)
		if got != nil || !ok || e.LogID != "DOWNLOAD_CHUNK" {
			t.Errorf("Session.Restore() = %+v, %v, want the *Error of DOWNLOAD_CHUNK", got,
				err)
		}
	})
}

func TestSession_Restore_pruned(t *testing.T) {
	store := newRevisionStore(t, 1)
	storage := &prunedStorage{path: "snapshots/" + testSnapshotID + "/1"}
	replaceCreateStorage(t, func(
		p duplicacy.Preference, readOnly bool, threads int,
	) duplicacy.Storage {
		storage.Storage = duplicacy.CreateStorage(p, readOnly, threads)
		return storage
	})
	s := openRestoreTest(t, store.url)
	dir := filepath.Join(t.TempDir(), "restore")
	got, err := s.Restore(t.Context(), 1, dir)
	if got != nil || !errors.Is(err, ErrRevisionNotFound) {
		t.Fatalf("Session.Restore() = %+v, %v, want %v", got, err, ErrRevisionNotFound)
	}
	// The directory is created only after the check of the revision has passed.
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("%s after the prune: error = %v, want it created", dir, err)
	}
	if tree := restoredTree(t, dir); len(tree) != 0 {
		t.Errorf("tree after the prune = %v, want it empty", tree)
	}
}

func TestSession_Restore_cancel(t *testing.T) {
	store := newRevisionStore(t, 1)
	bars := finishBars(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	replaceEventHook(t, stopAtStart(duplicacy.ProgressOperationRestore, cancel))
	var buf bytes.Buffer
	s := openRestoreTest(t, store.url, WithLogger(newLogger(&buf, slog.LevelDebug)),
		WithProgress(&syncBuffer{}, "bytes"))
	dir := filepath.Join(t.TempDir(), "restore")
	got, err := s.Restore(ctx, 1, dir)
	if got != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Session.Restore() = %+v, %v, want %v", got, err, context.Canceled)
	}
	checkCanceled(t, &buf)
	tree := restoredTree(t, dir)
	if tree["sub/"] != "dir" {
		t.Errorf("tree after the cancellation = %v, want the directory sub/ left", tree)
	}
	if files, _ := treeFiles(tree); files != 0 {
		t.Errorf("tree after the cancellation = %v, want no regular files", tree)
	}
	if _, ok := tree[duplicacy.DUPLICACY_DIRECTORY+"/"]; ok {
		t.Errorf("tree after the cancellation = %v, want no %s", tree,
			duplicacy.DUPLICACY_DIRECTORY)
	}
	if len(*bars) != 1 {
		t.Fatalf("progress bars = %d, want 1", len(*bars))
	}
	bar := (*bars)[0]
	bar.mu.Lock()
	errs := bar.errs
	bar.mu.Unlock()
	if len(errs) != 1 || !errors.Is(errs[0], errRestoreInterrupted) {
		t.Errorf("Finish() calls = %v, want one with %v", errs, errRestoreInterrupted)
	}
}
