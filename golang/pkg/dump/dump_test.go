// cspell:ignore Umask cdefg efgh

package dump

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/source"
)

// marker is the tail marker of the tests.
const marker = "-- dump complete"

// writeFile writes content to path with the mode 0600.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// readFile returns the content of the file at path.
func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// mustCreate starts the artifact at path.
func mustCreate(t *testing.T, path string, opts ...Option) *Writer {
	t.Helper()
	w, err := Create(path, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// writeAll writes each chunk to w in its own call.
func writeAll(t *testing.T, w *Writer, chunks ...string) {
	t.Helper()
	for _, c := range chunks {
		if _, err := w.Write([]byte(c)); err != nil {
			t.Fatal(err)
		}
	}
}

// assertMissing fails unless nothing is at path.
func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat(%s) error = %v, want not exist", path, err)
	}
}

// assertMode fails unless path has the permission bits mode.
func assertMode(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != mode {
		t.Errorf("mode of %s = %v, want %v", path, got, mode)
	}
}

// setRename replaces rename for the test.
func setRename(t *testing.T, fn func(string, string) error) {
	t.Helper()
	saved := rename
	rename = fn
	t.Cleanup(func() { rename = saved })
}

// setSyncFile replaces syncFile for the test.
func setSyncFile(t *testing.T, fn func(*os.File) error) {
	t.Helper()
	saved := syncFile
	syncFile = fn
	t.Cleanup(func() { syncFile = saved })
}

// setSyncAll replaces syncAll for the test and returns the counter of its calls.
func setSyncAll(t *testing.T) *int {
	t.Helper()
	saved := syncAll
	calls := new(int)
	syncAll = func() { *calls++ }
	t.Cleanup(func() { syncAll = saved })
	return calls
}

// snapshot returns the names under dir with the content of the files, one level deep.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string, len(entries))
	for _, e := range entries {
		got[e.Name()] = ""
		if e.Type().IsRegular() {
			got[e.Name()] = readFile(t, filepath.Join(dir, e.Name()))
		}
	}
	return got
}

// assertSnapshot fails unless the snapshot of dir equals want.
func assertSnapshot(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	got := snapshot(t, dir)
	if len(got) != len(want) {
		t.Errorf("entries of %s = %v, want %v", dir, got, want)
		return
	}
	for name, content := range want {
		if v, ok := got[name]; !ok || v != content {
			t.Errorf("entries of %s = %v, want %v", dir, got, want)
			return
		}
	}
}

func TestCreate_rejected(t *testing.T) {
	root := t.TempDir()
	dst := filepath.Join(root, "dst")
	vol := filepath.Join(root, "vol")
	for _, d := range []string{dst, filepath.Join(vol, "db")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(vol, "db"), filepath.Join(dst, "live")); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"a": "artifact", "a.part": "part", ".a.old": "old", "b.PART": "published",
	} {
		writeFile(t, filepath.Join(dst, name), content)
	}
	writeFile(t, filepath.Join(vol, "a"), "foreign")
	tests := []struct {
		name string
		path string
		want error
	}{
		{"upper case part", filepath.Join(dst, "a.PART"), errReserved},
		{"mixed case part", filepath.Join(dst, "a.Part"), errReserved},
		{"upper case old", filepath.Join(dst, ".A.OLD"), errReserved},
		{"mixed case old", filepath.Join(dst, ".a.Old"), errReserved},
		{"trailing dot part", filepath.Join(dst, "a.part."), errReserved},
		{"trailing space part", filepath.Join(dst, "a.part "), errReserved},
		{"trailing dots upper case part", filepath.Join(dst, "a.PART.."), errReserved},
		{"trailing dot old", filepath.Join(dst, ".a.old."), errReserved},
		{"trailing space and dot old", filepath.Join(dst, ".A.OLD ."), errReserved},
		{"dots only", filepath.Join(dst, "..."), errReserved},
		{"parent element", dst + "/sub/../a", errNotClean},
		{"parent element after a link", dst + "/live/../a", errNotClean},
		{"current element", dst + "/./a", errNotClean},
		{"double slash", dst + "//a", errNotClean},
		{"trailing slash", dst + "/a/", errNotClean},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wantDst, wantVol := snapshot(t, dst), snapshot(t, vol)
			w, err := Create(tt.path, WithKind(source.KindSQL))
			if !errors.Is(err, tt.want) || w != nil {
				t.Fatalf("Create() = %v, %v, want nil, %v", w, err, tt.want)
			}
			if strings.Contains(err.Error(), root) {
				t.Errorf("Create() error %q holds the path", err)
			}
			assertSnapshot(t, dst, wantDst)
			assertSnapshot(t, vol, wantVol)
			if got := readFile(t, filepath.Join(dst, "a")); got != "artifact" {
				t.Errorf("artifact = %q, want artifact", got)
			}
			if got := readFile(t, filepath.Join(vol, "a")); got != "foreign" {
				t.Errorf("foreign artifact = %q, want foreign", got)
			}
		})
	}
}

func TestCreate_allowedNames(t *testing.T) {
	dst := t.TempDir()
	for _, name := range []string{"a.b", "a.part.x", "a.old", ".a.old.x", "a."} {
		t.Run(name, func(t *testing.T) {
			w, err := Create(filepath.Join(dst, name), WithKind(source.KindSQL))
			if err != nil {
				t.Fatalf("Create() = %v, want nil", err)
			}
			if err := w.Abort(); err != nil {
				t.Errorf("Abort() = %v", err)
			}
		})
	}
}

func TestCreate_errors(t *testing.T) {
	dir := t.TempDir()
	check := func(Probe) error { return nil }
	tests := []struct {
		name string
		path string
		opts []Option
		want error
	}{
		{"relative path", "a.sql", []Option{WithKind(source.KindSQL)}, errNotAbs},
		{"part suffix", filepath.Join(dir, "a.part"),
			[]Option{WithKind(source.KindSQL)}, errReserved},
		{"old name", filepath.Join(dir, ".a.old"),
			[]Option{WithKind(source.KindSQL)}, errReserved},
		{"root", "/", []Option{WithKind(source.KindSQL)}, errReserved},
		{"no kind", filepath.Join(dir, "a.sql"), nil, errNoKind},
		{"zero tail size", filepath.Join(dir, "a.sql"),
			[]Option{WithKind(source.KindSQL), WithTailSize(0)}, errSize},
		{"long head", filepath.Join(dir, "a.sql"),
			[]Option{WithKind(source.KindSQL), WithHeadSize(2), WithHead([]byte("abc"))},
			errLongHead},
		{"long tail", filepath.Join(dir, "a.sql"),
			[]Option{WithKind(source.KindSQL), WithTail([]byte("abc")), WithTailSize(2)},
			errLongTail},
		{"directory with head", filepath.Join(dir, "a"),
			[]Option{WithKind(source.KindTree), WithDir(), WithHead([]byte("a"))},
			errDirStream},
		{"directory with tail size", filepath.Join(dir, "a"),
			[]Option{WithKind(source.KindTree), WithDir(), WithTailSize(8)},
			errDirStream},
		{"check without name", filepath.Join(dir, "a.sql"),
			[]Option{WithKind(source.KindSQL), WithCheck("", check)}, errNoCheck},
		{"check without function", filepath.Join(dir, "a.sql"),
			[]Option{WithKind(source.KindSQL), WithCheck("toc", nil)}, errNoCheck},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, err := Create(tt.path, tt.opts...)
			if !errors.Is(err, tt.want) || w != nil {
				t.Fatalf("Create() = %v, %v, want nil, %v", w, err, tt.want)
			}
			assertMissing(t, tt.path+partSuffix)
		})
	}
}

func TestCreate_part(t *testing.T) {
	tests := []struct {
		name string
		dir  bool
		mode fs.FileMode
	}{
		{"file", false, 0o600},
		{"directory", true, 0o700},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "a")
			// A previous part of the other type with content gives way.
			if tt.dir {
				writeFile(t, path+partSuffix, "previous")
			} else {
				if err := os.Mkdir(path+partSuffix, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(path+partSuffix, "f"), "previous")
			}
			saved := syscall.Umask(0o277)
			defer syscall.Umask(saved)
			opts := []Option{WithKind(source.KindTree)}
			if tt.dir {
				opts = append(opts, WithDir())
			}
			w := mustCreate(t, path, opts...)
			syscall.Umask(saved)
			if w.Part() != path+partSuffix {
				t.Errorf("Part() = %q, want %q", w.Part(), path+partSuffix)
			}
			assertMode(t, w.Part(), tt.mode)
			info, err := os.Lstat(w.Part())
			if err != nil {
				t.Fatal(err)
			}
			if info.IsDir() != tt.dir || (!tt.dir && info.Size() != 0) {
				t.Errorf("part is dir %v of size %d, want dir %v and empty",
					info.IsDir(), info.Size(), tt.dir)
			}
			if err := w.Abort(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCreate_partLink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	writeFile(t, target, "kept")
	path := filepath.Join(dir, "a.sql")
	if err := os.Symlink(target, path+partSuffix); err != nil {
		t.Fatal(err)
	}
	w := mustCreate(t, path, WithKind(source.KindSQL))
	assertMode(t, w.Part(), 0o600)
	if got := readFile(t, target); got != "kept" {
		t.Errorf("target of the link = %q, want kept", got)
	}
	if err := w.Abort(); err != nil {
		t.Fatal(err)
	}
}

func TestWriter_Commit_file(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.sql")
	writeFile(t, path, "previous")
	w := mustCreate(t, path, WithKind(source.KindSQL))
	writeAll(t, w, "one ", "two")
	art, err := w.Commit(context.Background())
	want := source.Artifact{Path: path, Kind: source.KindSQL, Bytes: 7}
	if err != nil || art != want {
		t.Fatalf("Commit() = %+v, %v, want %+v, nil", art, err, want)
	}
	if got := readFile(t, path); got != "one two" {
		t.Errorf("artifact = %q, want %q", got, "one two")
	}
	assertMode(t, path, 0o600)
	assertMissing(t, path+partSuffix)
	if art, err := w.Commit(context.Background()); err != nil || art != want {
		t.Errorf("second Commit() = %+v, %v, want %+v, nil", art, err, want)
	}
	if err := w.Abort(); err != nil {
		t.Errorf("Abort() after Commit = %v, want nil", err)
	}
	if got := readFile(t, path); got != "one two" {
		t.Errorf("artifact after Abort = %q, want %q", got, "one two")
	}
	if _, err := w.Write([]byte("x")); !errors.Is(err, errClosed) {
		t.Errorf("Write() after Commit error = %v, want %v", err, errClosed)
	}
}

func TestWriter_Commit_fileOverDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.sql")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	w := mustCreate(t, path, WithKind(source.KindSQL))
	writeAll(t, w, "data")
	if _, err := w.Commit(context.Background()); !errors.Is(err, errFinalDir) {
		t.Fatalf("Commit() error = %v, want %v", err, errFinalDir)
	}
	assertMissing(t, path+partSuffix)
	if info, err := os.Lstat(path); err != nil || !info.IsDir() {
		t.Errorf("final path after Commit = %v, %v, want the directory", info, err)
	}
}

func TestWriter_Abort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.sql")
	writeFile(t, path, "previous")
	w := mustCreate(t, path, WithKind(source.KindSQL))
	writeAll(t, w, "new")
	if err := w.Abort(); err != nil {
		t.Fatal(err)
	}
	if err := w.Abort(); err != nil {
		t.Errorf("second Abort() = %v, want nil", err)
	}
	assertMissing(t, path+partSuffix)
	if got := readFile(t, path); got != "previous" {
		t.Errorf("artifact after Abort = %q, want previous", got)
	}
	if _, err := w.Commit(context.Background()); !errors.Is(err, errAborted) {
		t.Errorf("Commit() after Abort error = %v, want %v", err, errAborted)
	}
	if _, err := w.Write([]byte("x")); !errors.Is(err, errClosed) {
		t.Errorf("Write() after Abort error = %v, want %v", err, errClosed)
	}
}

func TestWriter_Commit_checks(t *testing.T) {
	head := []Option{WithHead([]byte("MAGIC"))}
	tail := []Option{WithTail([]byte(marker)), WithTailSize(32)}
	tests := []struct {
		name   string
		opts   []Option
		chunks []string
		want   string // name of the failed check, empty for success
	}{
		{"head matches", head, []string{"MA", "GIC rest"}, ""},
		{"head differs", head, []string{"BASIC rest"}, CheckHead},
		{"stream shorter than head", head, []string{"MA"}, CheckHead},
		{"marker at the end", tail, []string{strings.Repeat("x", 100), marker}, ""},
		{"marker split between writes", tail,
			[]string{strings.Repeat("x", 100) + marker[:5], marker[5:]}, ""},
		{"marker exactly the tail", []Option{WithTail([]byte(marker)),
			WithTailSize(len(marker))}, []string{"x", marker}, ""},
		{"marker cut by the tail", tail,
			[]string{marker, strings.Repeat("y", 32-len(marker)+1)}, CheckTail},
		{"stream shorter than tail", tail, []string{marker}, ""},
		{"no marker", tail, []string{strings.Repeat("x", 100)}, CheckTail},
		{"empty stream", nil, nil, CheckEmpty},
		{"empty stream allowed", []Option{WithEmpty()}, nil, ""},
		{"own check", []Option{WithCheck("toc", func(Probe) error {
			return errors.New("no toc")
		})}, []string{"data"}, "toc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "a.dump")
			writeFile(t, path, "previous")
			w := mustCreate(t, path, append(tt.opts, WithKind(source.KindSQL))...)
			writeAll(t, w, tt.chunks...)
			_, err := w.Commit(context.Background())
			if tt.want == "" {
				if err != nil {
					t.Fatalf("Commit() error = %v, want nil", err)
				}
				return
			}
			var cerr *CheckError
			if !errors.As(err, &cerr) || cerr.Check != tt.want || cerr.Err == nil {
				t.Fatalf("Commit() error = %v, want check %s", err, tt.want)
			}
			if strings.Contains(err.Error(), "x") || strings.Contains(err.Error(), "data") {
				t.Errorf("Commit() error %q holds data of the stream", err)
			}
			assertMissing(t, path+partSuffix)
			if got := readFile(t, path); got != "previous" {
				t.Errorf("artifact after failed check = %q, want previous", got)
			}
		})
	}
}

func TestWriter_Commit_probe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.tar")
	var got Probe
	var content string
	w := mustCreate(t, path, WithKind(source.KindArchive), WithHeadSize(3),
		WithTailSize(4), WithCheck("all", func(p Probe) error {
			got = p
			content = readFile(t, p.Path)
			return nil
		}))
	writeAll(t, w, "ab", "cdefg", "h")
	if _, err := w.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.Path != path+partSuffix || string(got.Head) != "abc" ||
		string(got.Tail) != "efgh" || got.Bytes != 8 || content != "abcdefgh" {
		t.Errorf("probe = %+v with content %q, want the part, abc, efgh, 8, abcdefgh",
			got, content)
	}
}

func TestWriter_Commit_context(t *testing.T) {
	tests := []struct {
		name string
		dir  bool
	}{
		{"file", false},
		{"directory", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "a")
			writeFile(t, path, "previous")
			opts := []Option{WithKind(source.KindTree)}
			if tt.dir {
				opts = append(opts, WithDir())
			}
			w := mustCreate(t, path, opts...)
			if tt.dir {
				writeFile(t, filepath.Join(w.Part(), "f"), "new")
			} else {
				writeAll(t, w, "new")
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := w.Commit(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("Commit() error = %v, want %v", err, context.Canceled)
			}
			assertMissing(t, path+partSuffix)
			if got := readFile(t, path); got != "previous" {
				t.Errorf("artifact = %q, want previous", got)
			}
		})
	}
}

func TestWriter_Commit_published(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.sql")
	w := mustCreate(t, path, WithKind(source.KindSQL))
	writeAll(t, w, "data")
	fail := errors.New("sync failed")
	setSyncFile(t, func(f *os.File) error {
		if filepath.Clean(f.Name()) == filepath.Clean(dir) {
			return fail
		}
		return f.Sync()
	})
	art, err := w.Commit(context.Background())
	if !errors.Is(err, ErrPublished) || !errors.Is(err, fail) || art.Path != path {
		t.Fatalf("Commit() = %+v, %v, want the artifact and %v", art, err, ErrPublished)
	}
	if got := readFile(t, path); got != "data" {
		t.Errorf("artifact = %q, want data", got)
	}
	if again, err2 := w.Commit(context.Background()); again != art || err2 != err {
		t.Errorf("second Commit() = %+v, %v, want %+v, %v", again, err2, art, err)
	}
}

// fillDir makes the files a (3 bytes) and sub/b (2 bytes) and a symbolic link in dir.
func fillDir(t *testing.T, dir string) {
	t.Helper()
	writeFile(t, filepath.Join(dir, "a"), "abc")
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "sub", "b"), "de")
	if err := os.Symlink("a-long-target-name", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
}

func TestWriter_Commit_dir(t *testing.T) {
	tests := []struct {
		name     string
		previous string // "", "dir" or "file"
	}{
		{"new", ""},
		{"over a directory", "dir"},
		{"over a file", "file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "base")
			switch tt.previous {
			case "dir":
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(path, "old"), "previous")
			case "file":
				writeFile(t, path, "previous")
			}
			w := mustCreate(t, path, WithKind(source.KindTree), WithDir())
			if _, err := w.Write([]byte("x")); !errors.Is(err, errDirWrite) {
				t.Errorf("Write() error = %v, want %v", err, errDirWrite)
			}
			fillDir(t, w.Part())
			art, err := w.Commit(context.Background())
			want := source.Artifact{Path: path, Kind: source.KindTree, Bytes: 5}
			if err != nil || art != want {
				t.Fatalf("Commit() = %+v, %v, want %+v, nil", art, err, want)
			}
			if got := readFile(t, filepath.Join(path, "sub", "b")); got != "de" {
				t.Errorf("sub/b = %q, want de", got)
			}
			assertMissing(t, filepath.Join(path, "old"))
			assertMissing(t, path+partSuffix)
			assertMissing(t, oldPath(path))
		})
	}
}

func TestWriter_Commit_dirEmpty(t *testing.T) {
	tests := []struct {
		name string
		opts []Option
		fill bool
		want error
	}{
		{"no entries", nil, false, errEmpty},
		{"no entries allowed", []Option{WithEmpty()}, false, nil},
		{"empty file", nil, true, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "base")
			w := mustCreate(t, path, append(tt.opts, WithKind(source.KindTree), WithDir())...)
			if tt.fill {
				writeFile(t, filepath.Join(w.Part(), "empty"), "")
			}
			_, err := w.Commit(context.Background())
			if !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
				t.Fatalf("Commit() error = %v, want %v", err, tt.want)
			}
			if tt.want != nil {
				assertMissing(t, path+partSuffix)
			}
		})
	}
}

func TestWriter_Commit_dirRenameFails(t *testing.T) {
	tests := []struct {
		name    string
		restore bool // whether the move of the previous directory back works
	}{
		{"previous goes back", true},
		{"previous stays under the temporary name", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "base")
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(path, "old"), "previous")
			w := mustCreate(t, path, WithKind(source.KindTree), WithDir())
			fillDir(t, w.Part())
			fail := errors.New("rename failed")
			calls := 0
			setRename(t, func(from, to string) error {
				calls++
				if calls == 2 || calls == 3 && !tt.restore {
					return fail
				}
				return os.Rename(from, to)
			})
			_, err := w.Commit(context.Background())
			if !errors.Is(err, fail) {
				t.Fatalf("Commit() error = %v, want %v", err, fail)
			}
			assertMissing(t, path+partSuffix)
			kept := path
			if !tt.restore {
				kept = oldPath(path)
				if !strings.Contains(err.Error(), kept) {
					t.Errorf("Commit() error %q does not name %s", err, kept)
				}
				assertMissing(t, path)
			}
			if got := readFile(t, filepath.Join(kept, "old")); got != "previous" {
				t.Errorf("previous artifact = %q, want previous", got)
			}
			if tt.restore {
				return
			}
			// The next Create brings the previous directory back.
			setRename(t, os.Rename)
			w = mustCreate(t, path, WithKind(source.KindTree), WithDir())
			if got := readFile(t, filepath.Join(path, "old")); got != "previous" {
				t.Errorf("previous artifact after Create = %q, want previous", got)
			}
			assertMissing(t, oldPath(path))
			if err := w.Abort(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCreate_leftover(t *testing.T) {
	path := filepath.Join(t.TempDir(), "base")
	for _, p := range []string{path, oldPath(path)} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(path, "a"), "current")
	writeFile(t, filepath.Join(oldPath(path), "a"), "leftover")
	w := mustCreate(t, path, WithKind(source.KindTree), WithDir())
	assertMissing(t, oldPath(path))
	if got := readFile(t, filepath.Join(path, "a")); got != "current" {
		t.Errorf("artifact = %q, want current", got)
	}
	if err := w.Abort(); err != nil {
		t.Fatal(err)
	}
}

func TestWriter_Commit_dirUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a file without the read permission")
	}
	path := filepath.Join(t.TempDir(), "base")
	calls := setSyncAll(t)
	w := mustCreate(t, path, WithKind(source.KindTree), WithDir())
	name := filepath.Join(w.Part(), "locked")
	writeFile(t, name, "data")
	if err := os.Chmod(name, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(filepath.Join(path, "locked"), 0o600); err != nil {
			t.Error(err)
		}
	})
	art, err := w.Commit(context.Background())
	if err != nil || art.Bytes != 4 {
		t.Fatalf("Commit() = %+v, %v, want 4 bytes, nil", art, err)
	}
	if *calls != 1 {
		t.Errorf("syncAll calls = %d, want 1", *calls)
	}
}

func TestWriter_Write_failed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.sql")
	w := mustCreate(t, path, WithKind(source.KindSQL), WithEmpty())
	// A read-only handle of the part fails every write, yet it can be synced, so only
	// the remembered error of the write keeps Commit from publishing.
	ro, err := os.Open(w.part)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.file.Close(); err != nil {
		t.Fatal(err)
	}
	w.file = ro
	_, writeErr := w.Write([]byte("data"))
	if writeErr == nil {
		t.Fatal("Write() error = nil, want the error of the file")
	}
	if _, err := w.Write([]byte("more")); !errors.Is(err, writeErr) {
		t.Errorf("second Write() error = %v, want %v", err, writeErr)
	}
	if _, err := w.Commit(context.Background()); !errors.Is(err, writeErr) {
		t.Fatalf("Commit() error = %v, want %v", err, writeErr)
	}
	assertMissing(t, path)
	assertMissing(t, path+partSuffix)
	if len(w.tail) != 0 {
		t.Errorf("tail = %q, want nothing of a write that wrote no bytes", w.tail)
	}
}

// lockedTree makes in dir the directory sub with the file f and gives sub the mode mode.
func lockedTree(t *testing.T, dir string, mode fs.FileMode) {
	t.Helper()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(sub, "f"), "data")
	if err := os.Chmod(sub, mode); err != nil {
		t.Fatal(err)
	}
}

func TestWriter_lockedTree(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a tree without the permissions")
	}
	fail := func(Probe) error { return errors.New("bad") }
	tests := []struct {
		name  string
		mode  fs.FileMode
		check bool // whether a check fails Commit
	}{
		{"read-only directory, failed check", 0o555, true},
		{"unreadable directory", 0, false},
		{"directory without search permission", 0o444, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "base")
			opts := []Option{WithKind(source.KindTree), WithDir()}
			if tt.check {
				opts = append(opts, WithCheck("bad", fail))
			}
			w := mustCreate(t, path, opts...)
			lockedTree(t, w.Part(), tt.mode)
			if _, err := w.Commit(context.Background()); err == nil {
				t.Fatal("Commit() error = nil, want an error")
			}
			assertMissing(t, path+partSuffix)
		})
	}
	t.Run("previous part", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "base")
		if err := os.Mkdir(path+partSuffix, 0o700); err != nil {
			t.Fatal(err)
		}
		lockedTree(t, path+partSuffix, 0o555)
		w := mustCreate(t, path, WithKind(source.KindTree), WithDir())
		if err := w.Abort(); err != nil {
			t.Fatal(err)
		}
		assertMissing(t, path+partSuffix)
	})
	t.Run("previous directory", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "base")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		lockedTree(t, path, 0o555)
		w := mustCreate(t, path, WithKind(source.KindTree), WithDir())
		writeFile(t, filepath.Join(w.Part(), "a"), "new")
		if _, err := w.Commit(context.Background()); err != nil {
			t.Fatalf("Commit() error = %v, want nil", err)
		}
		assertMissing(t, oldPath(path))
		assertMissing(t, filepath.Join(path, "sub"))
	})
}

func TestWriter_Commit_emptyDirWithoutSearch(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a tree without the permissions")
	}
	path := filepath.Join(t.TempDir(), "base")
	w := mustCreate(t, path, WithKind(source.KindTree), WithDir())
	writeFile(t, filepath.Join(w.Part(), "a"), "data")
	sub := filepath.Join(w.Part(), "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(filepath.Join(path, "sub"), 0o700); err != nil {
			t.Error(err)
		}
	})
	art, err := w.Commit(context.Background())
	if err != nil || art.Bytes != 4 {
		t.Fatalf("Commit() = %+v, %v, want 4 bytes, nil", art, err)
	}
	if got := readFile(t, filepath.Join(path, "a")); got != "data" {
		t.Errorf("artifact file = %q, want data", got)
	}
	assertMissing(t, path+partSuffix)
}

func TestWriter_Commit_syncFails(t *testing.T) {
	tests := []struct {
		name string
		dir  bool
	}{
		{"file", false},
		{"directory", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "a")
			opts := []Option{WithKind(source.KindTree), WithCheck("ok",
				func(Probe) error { return nil })}
			if tt.dir {
				opts = append(opts, WithDir())
			}
			w := mustCreate(t, path, opts...)
			if tt.dir {
				writeFile(t, filepath.Join(w.Part(), "f"), "data")
			} else {
				writeAll(t, w, "data")
			}
			calls := setSyncAll(t)
			// The sync itself refuses, after the entry opened.
			setSyncFile(t, func(*os.File) error { return fs.ErrPermission })
			_, err := w.Commit(context.Background())
			if !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("Commit() error = %v, want %v", err, fs.ErrPermission)
			}
			var cerr *CheckError
			if errors.As(err, &cerr) {
				t.Errorf("Commit() error = %v, want a sync error, not a check", err)
			}
			if *calls != 0 {
				t.Errorf("syncAll calls = %d, want 0", *calls)
			}
			assertMissing(t, path)
			assertMissing(t, path+partSuffix)
		})
	}
}

func TestWriter_Commit_dirCancel(t *testing.T) {
	tests := []struct {
		name  string
		files []string // the walk syncs the first file before the second one
	}{
		{"before the sync of a file", []string{"a", "b"}},
		{"before the sync of a directory", []string{"a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "base")
			writeFile(t, path, "previous")
			w := mustCreate(t, path, WithKind(source.KindTree), WithDir())
			for _, name := range tt.files {
				writeFile(t, filepath.Join(w.Part(), name), name)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var synced []string
			// The first sync cancels the context; nothing may be synced after it.
			setSyncFile(t, func(f *os.File) error {
				synced = append(synced, f.Name())
				cancel()
				return f.Sync()
			})
			if _, err := w.Commit(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("Commit() error = %v, want %v", err, context.Canceled)
			}
			if len(synced) != 1 {
				t.Errorf("synced %q, want one entry", synced)
			}
			assertMissing(t, path+partSuffix)
			if got := readFile(t, path); got != "previous" {
				t.Errorf("artifact = %q, want previous", got)
			}
		})
	}
}

func TestWriter_Commit_cancelInLastSync(t *testing.T) {
	tests := []struct {
		name string
		dir  bool
	}{
		{"file", false},
		{"directory", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "a")
			writeFile(t, path, "previous")
			opts := []Option{WithKind(source.KindTree)}
			if tt.dir {
				opts = append(opts, WithDir())
			}
			w := mustCreate(t, path, opts...)
			if tt.dir {
				writeFile(t, filepath.Join(w.Part(), "f"), "new")
			} else {
				writeAll(t, w, "new")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			last := false
			// The last sync is the part itself: the file, or the directory after
			// its entries.
			setSyncFile(t, func(f *os.File) error {
				if f.Name() == w.Part() {
					last = true
					cancel()
				}
				return f.Sync()
			})
			if _, err := w.Commit(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("Commit() error = %v, want %v", err, context.Canceled)
			}
			if !last {
				t.Error("the part was not synced, the test checks nothing")
			}
			assertMissing(t, path+partSuffix)
			if got := readFile(t, path); got != "previous" {
				t.Errorf("artifact = %q, want previous", got)
			}
		})
	}
}

// countCtx reports the cancellation from the call of Err after left calls.
type countCtx struct {
	context.Context
	left int
}

func (c *countCtx) Err() error {
	c.left--
	if c.left < 0 {
		return context.Canceled
	}
	return nil
}

func TestWriter_Commit_walkCancel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "base")
	w := mustCreate(t, path, WithKind(source.KindTree), WithDir())
	for _, name := range []string{"a", "b"} {
		writeFile(t, filepath.Join(w.Part(), name), name)
	}
	syncs := 0
	setSyncFile(t, func(f *os.File) error {
		syncs++
		return f.Sync()
	})
	// The calls of Err are the start of Commit, the part and then the file a: the walk
	// stops before it, so nothing is synced.
	ctx := &countCtx{Context: context.Background(), left: 2}
	if _, err := w.Commit(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Commit() error = %v, want %v", err, context.Canceled)
	}
	if syncs != 0 {
		t.Errorf("syncs = %d, want 0", syncs)
	}
	assertMissing(t, path+partSuffix)
	assertMissing(t, path)
}

func TestWriter_Commit_checkBeforeSync(t *testing.T) {
	fail := func(Probe) error { return errors.New("bad") }
	tests := []struct {
		name   string
		opts   []Option
		chunks []string
		locked bool // an entry the process cannot open, which wakes up syncAll
		want   string
	}{
		{"file empty", nil, nil, false, CheckEmpty},
		{"file head", []Option{WithHead([]byte("MAGIC"))}, []string{"other"}, false,
			CheckHead},
		{"file tail", []Option{WithTail([]byte(marker))}, []string{"data"}, false,
			CheckTail},
		{"file own check", []Option{WithCheck("bad", fail)}, []string{"data"}, false,
			"bad"},
		{"directory empty", []Option{WithDir()}, nil, false, CheckEmpty},
		{"directory own check", []Option{WithDir(), WithCheck("bad", fail)},
			[]string{"data"}, false, "bad"},
		{"directory own check with a locked entry",
			[]Option{WithDir(), WithCheck("bad", fail)}, []string{"data"}, true, "bad"},
	}
	for _, tt := range tests {
		for _, syncErr := range []error{nil, errors.New("sync failed")} {
			t.Run(fmt.Sprintf("%s, sync error %v", tt.name, syncErr), func(t *testing.T) {
				if tt.locked && os.Geteuid() == 0 {
					t.Skip("root opens a file without the read permission")
				}
				path := filepath.Join(t.TempDir(), "a")
				writeFile(t, path, "previous")
				opts := append([]Option{WithKind(source.KindTree)}, tt.opts...)
				w := mustCreate(t, path, opts...)
				if w.opts.dir {
					for _, c := range tt.chunks {
						name := filepath.Join(w.Part(), "f")
						writeFile(t, name, c)
						if tt.locked {
							if err := os.Chmod(name, 0); err != nil {
								t.Fatal(err)
							}
						}
					}
				} else {
					writeAll(t, w, tt.chunks...)
				}
				syncs := 0
				setSyncFile(t, func(f *os.File) error {
					syncs++
					if syncErr != nil {
						return syncErr
					}
					return f.Sync()
				})
				calls := setSyncAll(t)
				_, err := w.Commit(context.Background())
				var cerr *CheckError
				if !errors.As(err, &cerr) || cerr.Check != tt.want {
					t.Fatalf("Commit() error = %v, want check %s", err, tt.want)
				}
				if syncs != 0 || *calls != 0 {
					t.Errorf("syncFile calls = %d, syncAll calls = %d, want none",
						syncs, *calls)
				}
				assertMissing(t, path+partSuffix)
				if got := readFile(t, path); got != "previous" {
					t.Errorf("artifact = %q, want previous", got)
				}
			})
		}
	}
}

func TestWriter_Commit_replaceSyncs(t *testing.T) {
	for _, failSecond := range []bool{false, true} {
		t.Run(fmt.Sprintf("second sync fails %v", failSecond), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "base")
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(path, "old"), "previous")
			w := mustCreate(t, path, WithKind(source.KindTree), WithDir())
			fillDir(t, w.Part())
			fail := errors.New("sync failed")
			var oldSeen []bool // whether the previous directory existed at a sync of dir
			setSyncFile(t, func(f *os.File) error {
				if filepath.Clean(f.Name()) != filepath.Clean(dir) {
					return f.Sync()
				}
				_, err := os.Lstat(oldPath(path))
				oldSeen = append(oldSeen, err == nil)
				if failSecond && len(oldSeen) == 2 {
					return fail
				}
				return f.Sync()
			})
			art, err := w.Commit(context.Background())
			if len(oldSeen) != 2 || !oldSeen[0] || oldSeen[1] {
				t.Errorf("previous existed at the syncs of the parent = %v, want [true false]",
					oldSeen)
			}
			if failSecond {
				if !errors.Is(err, ErrPublished) || !errors.Is(err, fail) {
					t.Fatalf("Commit() error = %v, want %v and %v", err, ErrPublished, fail)
				}
			} else if err != nil {
				t.Fatalf("Commit() error = %v, want nil", err)
			}
			if art.Path != path {
				t.Errorf("artifact = %+v, want the path %s", art, path)
			}
			if got := readFile(t, filepath.Join(path, "sub", "b")); got != "de" {
				t.Errorf("sub/b = %q, want de", got)
			}
			assertMissing(t, oldPath(path))
		})
	}
}

func TestWriter_Commit_checksOwnCopies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.sql")
	var seen []string
	w := mustCreate(t, path, WithKind(source.KindSQL), WithHeadSize(3), WithTailSize(3),
		WithHead([]byte("abc")), WithTail([]byte("def")),
		WithCheck("spoil", func(p Probe) error {
			p.Head[0], p.Tail[0] = 'X', 'Y'
			return nil
		}),
		WithCheck("see", func(p Probe) error {
			seen = append(seen, string(p.Head), string(p.Tail))
			return nil
		}))
	writeAll(t, w, "abcdef")
	if _, err := w.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != "abc" || seen[1] != "def" {
		t.Errorf("head and tail seen by the second check = %q, want abc and def", seen)
	}
}

// deepTree makes in dir a chain of directories with a path longer than 4096 bytes; the
// deepest directory holds the file f and has the mode 0555.
func deepTree(t *testing.T, dir string) {
	t.Helper()
	name := strings.Repeat("d", 200)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	var parent *os.Root
	for n := len(dir); n <= 4200; n += len(name) + 1 {
		if err := root.Mkdir(name, 0o700); err != nil {
			t.Fatal(err)
		}
		next, err := root.OpenRoot(name)
		if err != nil {
			t.Fatal(err)
		}
		if parent != nil {
			_ = parent.Close()
		}
		parent, root = root, next
	}
	f, err := root.Create("f")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := parent.Chmod(name, 0o555); err != nil {
		t.Fatal(err)
	}
	_ = root.Close()
	_ = parent.Close()
}

func TestWriter_lockedDeepTree(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a tree without the permissions")
	}
	t.Run("abort", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "base")
		w := mustCreate(t, path, WithKind(source.KindTree), WithDir())
		deepTree(t, w.Part())
		if err := w.Abort(); err != nil {
			t.Fatalf("Abort() error = %v, want nil", err)
		}
		assertMissing(t, path+partSuffix)
		next := mustCreate(t, path, WithKind(source.KindTree), WithDir())
		if err := next.Abort(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("previous part", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "base")
		if err := os.Mkdir(path+partSuffix, 0o700); err != nil {
			t.Fatal(err)
		}
		deepTree(t, path+partSuffix)
		w := mustCreate(t, path, WithKind(source.KindTree), WithDir())
		if err := w.Abort(); err != nil {
			t.Fatal(err)
		}
		assertMissing(t, path+partSuffix)
	})
	t.Run("previous directory", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "base")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		deepTree(t, path)
		w := mustCreate(t, path, WithKind(source.KindTree), WithDir())
		writeFile(t, filepath.Join(w.Part(), "a"), "new")
		if _, err := w.Commit(context.Background()); err != nil {
			t.Fatalf("Commit() error = %v, want nil", err)
		}
		assertMissing(t, oldPath(path))
		assertMissing(t, filepath.Join(path, strings.Repeat("d", 200)))
	})
}
