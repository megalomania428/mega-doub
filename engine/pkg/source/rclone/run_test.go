// cspell:ignore chtimes fdst fsrc rcloneremote rclonesync rclonex

package rclone

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rclone/rclone/fs"
	rclonesync "github.com/rclone/rclone/fs/sync"

	"github.com/megalomania428/mega-doub/engine/pkg/rcloneremote"
	"github.com/megalomania428/mega-doub/engine/pkg/rclonex"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/retry"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// Runs one after another: the first copies, the second transfers nothing, the third
// copies a file of the same size with another content. Each reports dst, one tree and
// rclone completed, without *.part.
func TestSource_Run_copy(t *testing.T) {
	root := t.TempDir()
	src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
	putFiles(t, src, map[string]string{"a.txt": "alpha", "sub/b.txt": "bravo"})
	mkdirs(t, dst, filepath.Join(src, "empty"))
	s := testSource(Config{Remote: Remote{Type: "local"}, Path: src})
	tests := []struct {
		name            string
		change          func()
		want            map[string]string
		wantTransferred int64
	}{
		{name: "first", want: map[string]string{"a.txt": "alpha", "sub/b.txt": "bravo"},
			wantTransferred: 2},
		{name: "unchanged",
			want: map[string]string{"a.txt": "alpha", "sub/b.txt": "bravo"}},
		{
			name: "same size",
			change: func() {
				putFiles(t, src, map[string]string{"a.txt": "ALPHA"})
				old := time.Now().Add(-time.Hour)
				if err := os.Chtimes(filepath.Join(src, "a.txt"), old, old); err != nil {
					t.Fatal(err)
				}
			},
			want:            map[string]string{"a.txt": "ALPHA", "sub/b.txt": "bravo"},
			wantTransferred: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.change != nil {
				tt.change()
			}
			rec := &logRecorder{}
			got, err := s.Run(context.Background(), newRuntime(t, rec, nil), dst)
			if err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			if files := filesOf(t, dst); !reflect.DeepEqual(files, tt.want) {
				t.Errorf("files of dst = %v, want %v", files, tt.want)
			}
			if dirs := dirsOf(t, dst); !reflect.DeepEqual(dirs, []string{"sub"}) {
				t.Errorf("directories of dst = %v, want [sub] without the empty one",
					dirs)
			}
			tree := source.Artifact{Path: dst, Kind: source.KindTree, Bytes: 10}
			want := &source.Report{Files: 2, Bytes: 10,
				Artifacts: []source.Artifact{tree}}
			got.Duration = 0
			if !reflect.DeepEqual(got, want) {
				t.Errorf("Source.Run() = %+v, want %+v", got, want)
			}
			completed := rec.records(msgCompleted)
			if len(completed) != 1 {
				t.Fatalf("records %q = %v, want one", msgCompleted, completed)
			}
			attrs := completed[0].attrs
			if attrs[logging.KeyTarget] != "t" || attrs[logging.KeySource] != "s" ||
				attrs[keyTransferredFiles] != tt.wantTransferred ||
				attrs[keyErrors] != int64(0) {
				t.Errorf("record %q = %v, want target t, source s, %d transferred "+
					"files and no errors", msgCompleted, attrs, tt.wantTransferred)
			}
			for _, key := range []string{keyTransferredBytes, keyChecks, keyDeletes,
				keyDuration} {
				if _, ok := attrs[key].(int64); !ok {
					t.Errorf("record %q = %v, want %s", msgCompleted, attrs, key)
				}
			}
			if tt.wantTransferred > 0 && attrs[keyTransferredBytes] == int64(0) {
				t.Errorf("record %q = %v, want transferred bytes", msgCompleted, attrs)
			}
			if tt.wantTransferred == 0 {
				return
			}
			found := false
			for _, r := range rec.records("rclone output") {
				found = found || r.attrs[logging.KeyTarget] == "t" &&
					r.attrs[logging.KeySource] == "s"
			}
			if !found {
				t.Error("no record rclone output with target t and source s")
			}
		})
	}
}

// delete_removed true deletes from the copy the file that is gone and the file that the
// filters exclude now, false keeps both.
func TestSource_Run_deleteRemoved(t *testing.T) {
	tests := []struct {
		name          string
		deleteRemoved bool
		want          map[string]string
	}{
		{name: "true", deleteRemoved: true, want: map[string]string{"c.txt": "c"}},
		{name: "false", deleteRemoved: false,
			want: map[string]string{"a.txt": "a", "b.log": "b", "c.txt": "c"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			putFiles(t, src, map[string]string{"a.txt": "a", "b.log": "b", "c.txt": "c"})
			mkdirs(t, dst)
			first := testSource(Config{Remote: Remote{Type: "local"}, Path: src,
				DeleteRemoved: ptr(tt.deleteRemoved)})
			rt := newRuntime(t, &logRecorder{}, nil)
			if _, err := first.Run(context.Background(), rt, dst); err != nil {
				t.Fatalf("first Source.Run() error = %v", err)
			}
			if err := os.Remove(filepath.Join(src, "a.txt")); err != nil {
				t.Fatal(err)
			}
			second := testSource(Config{Remote: Remote{Type: "local"}, Path: src,
				Filters: []string{"- *.log"}, DeleteRemoved: ptr(tt.deleteRemoved)})
			rt = newRuntime(t, &logRecorder{}, nil)
			if _, err := second.Run(context.Background(), rt, dst); err != nil {
				t.Fatalf("second Source.Run() error = %v", err)
			}
			if files := filesOf(t, dst); !reflect.DeepEqual(files, tt.want) {
				t.Errorf("files of dst = %v, want %v", files, tt.want)
			}
		})
	}
}

// The filters of both syntaxes on a tree with nested directories.
func TestSource_Run_filters(t *testing.T) {
	tree := map[string]string{"keep/a.txt": "a", "keep/deep/b.txt": "b",
		"keep/deep/c.tmp": "c", "drop/d.txt": "d", "e.tmp": "e"}
	want := map[string]string{"keep/a.txt": "a", "keep/deep/b.txt": "b"}
	tests := []struct {
		name    string
		syntax  string
		filters []string
	}{
		{name: "rclone", syntax: "rclone",
			filters: []string{"- *.tmp", "+ /keep/**", "- *"}},
		{name: "regexp", syntax: "regexp",
			filters: []string{`- \.tmp$`, "+ ^keep/", "- ."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			putFiles(t, src, tree)
			mkdirs(t, dst)
			s := testSource(Config{Remote: Remote{Type: "local"}, Path: src,
				FilterSyntax: ptr(tt.syntax), Filters: tt.filters})
			if _, err := s.Run(context.Background(), newRuntime(t, &logRecorder{}, nil),
				dst); err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			if files := filesOf(t, dst); !reflect.DeepEqual(files, want) {
				t.Errorf("files of dst = %v, want %v", files, want)
			}
		})
	}
}

// The empty root: with files in the copy and delete_removed it fails and keeps the copy,
// by List of local and ListP and ListR of memory. A copy without files is synced;
// excluded objects are not empty.
func TestSource_Run_emptyRoot(t *testing.T) {
	tests := []struct {
		name   string
		config func(t *testing.T, src string) Config
		dstHas map[string]string
		// noDst leaves dst missing before the run.
		noDst bool
		// want is the files of dst after the run, nil for any.
		want    map[string]string
		wantErr error
	}{
		{
			name: "local",
			config: func(_ *testing.T, src string) Config {
				return Config{Remote: Remote{Type: "local"}, Path: src}
			},
			dstHas:  map[string]string{"keep.txt": "k"},
			want:    map[string]string{"keep.txt": "k"},
			wantErr: errPathEmpty,
		},
		{
			name: "memory",
			config: func(t *testing.T, _ string) Config {
				return Config{Remote: Remote{Type: "memory"},
					Path: memoryBucket(t) + "/empty"}
			},
			dstHas:  map[string]string{"keep.txt": "k"},
			want:    map[string]string{"keep.txt": "k"},
			wantErr: errPathEmpty,
		},
		{
			name: "memory fast list",
			config: func(t *testing.T, _ string) Config {
				return Config{Remote: Remote{Type: "memory"},
					Path:  memoryBucket(t) + "/empty",
					Flags: map[string]string{"fast_list": "true"}}
			},
			dstHas:  map[string]string{"keep.txt": "k"},
			want:    map[string]string{"keep.txt": "k"},
			wantErr: errPathEmpty,
		},
		{
			name: "first run",
			config: func(_ *testing.T, src string) Config {
				return Config{Remote: Remote{Type: "local"}, Path: src}
			},
			want: map[string]string{},
		},
		{
			name: "missing copy",
			config: func(t *testing.T, src string) Config {
				putFiles(t, src, map[string]string{"a.txt": "a"})
				return Config{Remote: Remote{Type: "local"}, Path: src}
			},
			noDst: true, want: map[string]string{"a.txt": "a"},
		},
		{
			name: "only *.part in the copy",
			config: func(_ *testing.T, src string) Config {
				return Config{Remote: Remote{Type: "local"}, Path: src}
			},
			dstHas: map[string]string{"a.txt.12345678.part": "p"},
			want:   map[string]string{},
		},
		{
			name: "filtered out",
			config: func(t *testing.T, src string) Config {
				putFiles(t, src, map[string]string{"a.txt": "a"})
				return Config{Remote: Remote{Type: "local"}, Path: src,
					Filters: []string{"- *"}}
			},
			dstHas: map[string]string{"a.txt": "a"}, want: map[string]string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			mkdirs(t, src)
			if !tt.noDst {
				mkdirs(t, dst)
			}
			putFiles(t, dst, tt.dstHas)
			s := testSource(tt.config(t, src))
			rt := newRuntime(t, &logRecorder{}, nil)
			got, err := s.Run(context.Background(), rt, dst)
			if !errors.Is(err, tt.wantErr) || tt.wantErr != nil &&
				err.Error() != tt.wantErr.Error() {
				t.Errorf("Source.Run() error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil && (got == nil ||
				tt.want != nil && got.Files != int64(len(tt.want))) {
				t.Errorf("Source.Run() = %+v, want a report of the files %v", got,
					tt.want)
			}
			// A nil want leaves the files of dst to rclone.
			files := filesOf(t, dst)
			if tt.want != nil && !reflect.DeepEqual(files, tt.want) {
				t.Errorf("files of dst = %v, want %v", files, tt.want)
			}
		})
	}
}

// A local path that is the copy, holds it or lies in it fails at once and changes
// nothing, also behind a link, under one with a missing tail or, on a case-insensitive
// file system, in another case. A name prefix is not one.
func TestSource_Run_overlap(t *testing.T) {
	tests := []struct {
		name string
		// files are the files under the root, links map a link to its target there.
		files map[string]string
		links map[string]string
		src   string
		dst   string
		// keepDst leaves dst as the test found it; otherwise the test creates it.
		keepDst bool
		// caseless skips the test on a case sensitive file system.
		caseless bool
		// absent are the paths under the root that must not exist after the run.
		absent []string
		// want is the files under the root after the run, nil for the unchanged ones.
		want    map[string]string
		wantErr error
	}{
		{
			name:    "source in the copy",
			files:   map[string]string{"dst/keep.txt": "k", "dst/in/a.txt": "a"},
			src:     "dst/in",
			dst:     "dst",
			wantErr: errOverlap,
		},
		{
			name:    "copy in the source",
			files:   map[string]string{"src/a.txt": "a", "src/copy/keep.txt": "k"},
			src:     "src",
			dst:     "src/copy",
			wantErr: errOverlap,
		},
		{
			name:    "the same directory",
			files:   map[string]string{"dir/a.txt": "a"},
			src:     "dir",
			dst:     "dir",
			wantErr: errOverlap,
		},
		{
			name:    "source link into the copy",
			files:   map[string]string{"dst/keep.txt": "k", "dst/in/a.txt": "a"},
			links:   map[string]string{"link": "dst/in"},
			src:     "link",
			dst:     "dst",
			wantErr: errOverlap,
		},
		{
			name:    "missing copy under a link to the source",
			files:   map[string]string{"src/a.txt": "a"},
			links:   map[string]string{"link": "src"},
			src:     "src",
			dst:     "link/new",
			keepDst: true,
			absent:  []string{"src/new"},
			wantErr: errOverlap,
		},
		{
			name:    "missing copy under a link to another directory",
			files:   map[string]string{"src/a.txt": "a", "other/b.txt": "b"},
			links:   map[string]string{"link": "other"},
			src:     "src",
			dst:     "link/new",
			keepDst: true,
			want: map[string]string{"src/a.txt": "a", "other/b.txt": "b",
				"other/new/a.txt": "a"},
		},
		{
			name:     "another case of the same directory",
			files:    map[string]string{"dir/a.txt": "a"},
			src:      "dir",
			dst:      "DIR",
			caseless: true,
			wantErr:  errOverlap,
		},
		{
			name:  "name prefix, copy longer",
			files: map[string]string{"a/b/x.txt": "x"},
			src:   "a/b",
			dst:   "a/bc",
			want:  map[string]string{"a/b/x.txt": "x", "a/bc/x.txt": "x"},
		},
		{
			name:  "name prefix, source longer",
			files: map[string]string{"a/bc/x.txt": "x"},
			src:   "a/bc",
			dst:   "a/b",
			want:  map[string]string{"a/bc/x.txt": "x", "a/b/x.txt": "x"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			if tt.caseless && !caseInsensitive(t) {
				t.Skip("the file system of the test is case sensitive")
			}
			putFiles(t, root, tt.files)
			for link, target := range tt.links {
				if err := os.Symlink(filepath.Join(root, target),
					filepath.Join(root, link)); err != nil {
					t.Fatal(err)
				}
			}
			src, dst := filepath.Join(root, tt.src), filepath.Join(root, tt.dst)
			if !tt.keepDst {
				mkdirs(t, dst)
			}
			want := tt.want
			if want == nil {
				want = filesOf(t, root)
			}
			s := testSource(Config{Remote: Remote{Type: "local"}, Path: src})
			rec := &logRecorder{}
			_, err := s.Run(context.Background(), newRuntime(t, rec, nil), dst)
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("Source.Run() error = %v, want %v", err, tt.wantErr)
			}
			for _, name := range tt.absent {
				if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
					t.Errorf("%s exists, want it absent", name)
				}
			}
			if failed := rec.records(msgAttemptFailed); len(failed) != 0 {
				t.Errorf("records %q = %v, want none", msgAttemptFailed, failed)
			}
			if files := filesOf(t, root); !reflect.DeepEqual(files, want) {
				t.Errorf("files under the root = %v, want %v", files, want)
			}
		})
	}
}

// caseInsensitive reports whether the temporary directory of the test ignores the case
// of names.
func caseInsensitive(t *testing.T) bool {
	t.Helper()
	dir := t.TempDir()
	putFiles(t, dir, map[string]string{"case.txt": "x"})
	_, err := os.Stat(filepath.Join(dir, "CASE.TXT"))
	return err == nil
}

// With delete_removed and files in the copy, a broken link of the root that the filters
// exclude does not fail the runs after the first. Filters that exclude every entry
// of the root empty the copy.
func TestSource_Run_filteredRoot(t *testing.T) {
	tests := []struct {
		name    string
		filters []string
		// broken adds a link to a missing target to the root.
		broken bool
		dstHas map[string]string
		want   map[string]string
	}{
		{
			name:    "excluded broken link",
			filters: []string{"- /dangling"},
			broken:  true,
			want:    map[string]string{"a.txt": "a"},
		},
		{
			name:    "all excluded",
			filters: []string{"- *"},
			dstHas:  map[string]string{"old.txt": "o"},
			want:    map[string]string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			putFiles(t, src, map[string]string{"a.txt": "a"})
			if tt.broken {
				link := filepath.Join(src, "dangling")
				if err := os.Symlink("missing", link); err != nil {
					t.Fatal(err)
				}
			}
			mkdirs(t, dst)
			putFiles(t, dst, tt.dstHas)
			s := testSource(Config{Remote: Remote{Type: "local",
				Options: map[string]string{"copy_links": "true"}}, Path: src,
				Filters: tt.filters})
			for run := 1; run <= 3; run++ {
				rt := newRuntime(t, &logRecorder{}, nil)
				if _, err := s.Run(context.Background(), rt, dst); err != nil {
					t.Fatalf("run %d: Source.Run() error = %v", run, err)
				}
				if files := filesOf(t, dst); !reflect.DeepEqual(files, tt.want) {
					t.Errorf("run %d: files of dst = %v, want %v", run, files, tt.want)
				}
			}
		})
	}
}

// A run without the copy directory and with an empty source succeeds with no files.
func TestSource_Run_missingCopy(t *testing.T) {
	tests := []struct {
		name          string
		deleteRemoved bool
	}{
		{name: "delete_removed", deleteRemoved: true},
		{name: "copy only", deleteRemoved: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			mkdirs(t, src)
			s := testSource(Config{Remote: Remote{Type: "local"}, Path: src,
				DeleteRemoved: ptr(tt.deleteRemoved)})
			got, err := s.Run(context.Background(), newRuntime(t, &logRecorder{}, nil),
				dst)
			if err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			if got.Files != 0 || got.Bytes != 0 {
				t.Errorf("Source.Run() = %+v, want no files", got)
			}
		})
	}
}

// The errors of a run: a missing path keeps the copy, an unresolvable secret names the
// secret, the error of rclone has the values of the secrets masked.
func TestSource_Run_errors(t *testing.T) {
	const word = "secret-word-77"
	tests := []struct {
		name    string
		config  func(src string) Config
		secrets map[secret.Ref]string
		want    string
		wantNot string
	}{
		{
			name: "missing path",
			config: func(src string) Config {
				return Config{Remote: Remote{Type: "local"},
					Path: filepath.Join(src, "none")}
			},
			want: "path not found",
		},
		{
			name: "path not found by NewFs",
			config: func(src string) Config {
				return Config{Remote: Remote{Type: flakyBackend,
					Options: map[string]string{"mode": modeMissing}}, Path: src}
			},
			want: "path not found",
		},
		{
			name: "unresolvable secret",
			config: func(src string) Config {
				return Config{Remote: Remote{Type: flakyBackend,
					Secrets: map[string]secret.Ref{"word": "plain:" + word}}, Path: src}
			},
			want: "resolve secret word: ", wantNot: word,
		},
		{
			name: "masked secret",
			config: func(src string) Config {
				return Config{Remote: Remote{Type: flakyBackend,
					Options: map[string]string{"mode": modeAlways},
					Secrets: map[string]secret.Ref{"word": "plain:" + word}}, Path: src}
			},
			secrets: map[secret.Ref]string{"plain:" + word: word},
			want:    "boom ***", wantNot: word,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			putFiles(t, src, map[string]string{"a.txt": "a"})
			putFiles(t, dst, map[string]string{"keep.txt": "k"})
			s := testSource(tt.config(src))
			rt := newRuntime(t, &logRecorder{}, tt.secrets)
			_, err := s.Run(context.Background(), rt, dst)
			if err == nil || !strings.Contains(err.Error(), tt.want) ||
				tt.wantNot != "" && strings.Contains(err.Error(), tt.wantNot) {
				t.Errorf("Source.Run() error = %v, want it with %q and without %q", err,
					tt.want, tt.wantNot)
			}
			if files := filesOf(t, dst); files["keep.txt"] != "k" {
				t.Errorf("files of dst = %v, want keep.txt kept", files)
			}
		})
	}
}

// The retries: a temporary and a fatal error of the first attempt are retried. An error
// of every attempt ends with the budget, with the error count of the last attempt, as of
// a single attempt.
func TestSource_Run_retries(t *testing.T) {
	tests := []struct {
		name    string
		mode    string
		wantErr bool
	}{
		{name: "temporary", mode: modeFirst},
		{name: "fatal", mode: modeFatalFirst},
		{name: "exhausted", mode: modeAlways, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			putFiles(t, src, map[string]string{"a.txt": "a"})
			mkdirs(t, dst)
			s := testSource(Config{Remote: Remote{Type: flakyBackend,
				Options: map[string]string{"mode": tt.mode}}, Path: src,
				Flags: map[string]string{"low_level_retries": "1"}})
			rec := &logRecorder{}
			_, err := s.Run(context.Background(), newRuntime(t, rec, nil), dst)
			failed := rec.records(msgAttemptFailed)
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("Source.Run() error = %v", err)
				}
				if len(failed) != 1 || failed[0].level != slog.LevelWarn ||
					failed[0].attrs[logging.KeyAttempt] != int64(1) {
					t.Errorf("records %q = %v, want one warn of attempt 1",
						msgAttemptFailed, failed)
				}
				if files := filesOf(t, dst); files["a.txt"] != "a" {
					t.Errorf("files of dst = %v, want a.txt", files)
				}
				completed := rec.records(msgCompleted)
				if len(completed) != 1 || completed[0].attrs[keyErrors] != int64(0) {
					t.Errorf("records %q = %v, want one without errors", msgCompleted,
						completed)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), "rclone finished with ") {
				t.Fatalf("Source.Run() error = %v, want rclone finished with errors", err)
			}
			if len(failed) < 2 {
				t.Fatalf("records %q = %v, want one per attempt, at least two",
					msgAttemptFailed, failed)
			}
			for i, r := range failed {
				level := slog.LevelWarn
				if i == len(failed)-1 {
					level = slog.LevelError
				}
				if r.level != level || r.attrs[logging.KeyAttempt] != int64(i+1) ||
					r.attrs[keyError] != err.Error() && i == len(failed)-1 {
					t.Errorf("record %d of %q = %v, want %v of attempt %d", i,
						msgAttemptFailed, r, level, i+1)
				}
			}
			rt := newRuntime(t, &logRecorder{}, nil)
			rt.Retry = retry.Options{MaxRetriesTime: -1}
			_, single := s.Run(context.Background(), rt, dst)
			if single == nil || single.Error() != err.Error() {
				t.Errorf("error of one attempt = %v, want the error of the last "+
					"attempt %v", single, err)
			}
		})
	}
}

// The token: a broken token file is a warning of a successful run, a token that the
// backend refreshes is saved with the record rclone token saved, also after a failed
// attempt before the next one.
func TestSource_Run_token(t *testing.T) {
	const tokenRef = "plain:token"
	const token = `{"access_token":"initial","token_type":"Bearer"}`
	tests := []struct {
		name    string
		mode    string
		refresh string
		broken  bool
		// wantSaved is whether the token is saved; wantRetry is whether it is saved
		// before the record of the failed first attempt.
		wantSaved bool
		wantRetry bool
	}{
		{name: "broken file", broken: true},
		{name: "refreshed", refresh: "true", wantSaved: true},
		{name: "refreshed in a failed attempt", mode: modeFirst, refresh: "true",
			wantSaved: true, wantRetry: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
			putFiles(t, src, map[string]string{"a.txt": "a"})
			mkdirs(t, dst)
			rec := &logRecorder{}
			rt := newRuntime(t, rec, map[secret.Ref]string{tokenRef: token})
			path := filepath.Join(rt.StateDir, "rclone", "t", "s.token.json")
			if tt.broken {
				mkdirs(t, filepath.Dir(path))
				if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s := testSource(Config{Remote: Remote{Type: flakyBackend,
				Options: map[string]string{"mode": tt.mode, "refresh": tt.refresh},
				Secrets: map[string]secret.Ref{"token": tokenRef}}, Path: src,
				Flags: map[string]string{"low_level_retries": "1"}})
			got, err := s.Run(context.Background(), rt, dst)
			if err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			if tt.broken && (len(got.Warnings) != 1 ||
				!strings.Contains(got.Warnings[0], path)) {
				t.Errorf("Warnings = %q, want one about %s", got.Warnings, path)
			}
			if !tt.broken && len(got.Warnings) != 0 {
				t.Errorf("Warnings = %q, want none", got.Warnings)
			}
			saved := rec.index(msgTokenSaved)
			if (saved >= 0) != tt.wantSaved {
				t.Errorf("record %q at %d, want it %v", msgTokenSaved, saved,
					tt.wantSaved)
			}
			if failed := rec.index(msgAttemptFailed); tt.wantRetry &&
				(failed < 0 || saved < 0 || saved > failed) {
				t.Errorf("record %q at %d, want it before %q at %d", msgTokenSaved, saved,
					msgAttemptFailed, failed)
			}
			if !tt.wantSaved {
				return
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("token file %s: %v, %v, want mode 0600", path, info, err)
			}
			if data, err := os.ReadFile(path); err != nil ||
				fileToken(data) != refreshedToken {
				t.Errorf("token file %s = %q, %v, want the refreshed token", path, data,
					err)
			}
			// The second attempt opens its storage with the token that the first saved.
			if tokens := tokensOf(src); tt.wantRetry &&
				(len(tokens) < 2 || tokens[1] != refreshedToken) {
				t.Errorf("tokens of the attempts = %q, want the refreshed one second",
					tokens)
			}
		})
	}
}

// The token that the first attempt refreshed and saved is masked in the records of rclone
// of the next attempts, also in plain text.
func TestSource_Run_refreshedTokenMasked(t *testing.T) {
	const tokenRef = "plain:token"
	root := t.TempDir()
	src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
	putFiles(t, src, map[string]string{"a.txt": "a"})
	mkdirs(t, dst)
	rec := &logRecorder{}
	rt := newRuntime(t, rec, map[secret.Ref]string{
		tokenRef: `{"access_token":"initial","token_type":"Bearer"}`})
	s := testSource(Config{Remote: Remote{Type: flakyBackend,
		Options: map[string]string{"mode": modeAlways, "refresh": "true",
			"word": "refreshed"},
		Secrets: map[string]secret.Ref{"token": tokenRef}}, Path: src,
		Flags: map[string]string{"low_level_retries": "1"}})
	if _, err := s.Run(context.Background(), rt, dst); err == nil {
		t.Fatal("Source.Run() error = nil, want a failed run")
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	failed, seen := -1, 0
	for i, r := range rec.kept {
		if failed < 0 && r.msg == msgAttemptFailed {
			failed = i
		}
		if failed < 0 || r.msg != "rclone output" {
			continue
		}
		text, _ := r.attrs["text"].(string)
		if !strings.Contains(text, "boom") {
			continue
		}
		seen++
		if strings.Contains(text, "refreshed") {
			t.Errorf("record rclone output after the first failed attempt = %v, "+
				"want the refreshed token masked", r.attrs)
		}
	}
	if failed < 0 || seen == 0 {
		t.Errorf("first failure at %d, records with the error after it = %d, want some",
			failed, seen)
	}
}

// Register registers the builder of the type in the registry of the sources.
func TestRegister_builder(t *testing.T) {
	tests := []struct {
		name string
		id   string
	}{
		{name: "built", id: "s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			Register()
			cfg := Config{SourceBase: config.SourceBase{Type: Type, ID: tt.id},
				Remote: Remote{Type: "local"}}
			got, err := source.Build(cfg)
			if err != nil {
				t.Fatalf("source.Build() error = %v", err)
			}
			if s, ok := got.(*Source); !ok || s.ID() != tt.id {
				t.Errorf("source.Build() = %#v, want *Source with ID %s", got, tt.id)
			}
		})
	}
}

// A sync from an empty root into a copy with files: path is empty, unless the root of the
// copy failed, by error or counted as local does, or NewObject failed. The copy is kept.
func TestRunState_outcome(t *testing.T) {
	tests := []struct {
		name string
		dst  brokenFs
		// cutoff is list_cutoff: above it rclone sorts the listing of the copy on disk
		// and re-creates its objects with NewObject.
		cutoff int
		want   string
	}{
		{name: "empty root", want: errPathEmpty.Error()},
		{name: "copy root failed", dst: brokenFs{listErr: errors.New("copy root boom")},
			want: "copy root boom"},
		{name: "copy root counted",
			dst:  brokenFs{listErr: errors.New("copy root boom"), counted: true},
			want: "rclone finished with 2 errors"},
		{name: "copy object failed", dst: brokenFs{objectErr: errors.New("object boom")},
			cutoff: 1, want: "object boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			session, err := rclonex.Open(context.Background())
			if err != nil {
				t.Fatalf("rclonex.Open() error = %v", err)
			}
			defer func() { _ = session.Close() }()
			ctx := session.Context()
			storage, err := rcloneremote.New("local")
			if err != nil {
				t.Fatalf("rcloneremote.New() error = %v", err)
			}
			if tt.cutoff > 0 {
				var ci *fs.ConfigInfo
				ctx, ci = fs.AddConfig(ctx)
				ci.ListCutoff = tt.cutoff
			}
			dst := t.TempDir()
			putFiles(t, dst, map[string]string{"keep.txt": "k", "more.txt": "m",
				"most.txt": "m"})
			fsrc, err := fs.NewFs(ctx, t.TempDir())
			if err != nil {
				t.Fatalf("fs.NewFs() error = %v", err)
			}
			inner, err := fs.NewFs(ctx, dst)
			if err != nil {
				t.Fatalf("fs.NewFs() error = %v", err)
			}
			fdst := tt.dst
			fdst.Fs = inner
			g := newGuard(fsrc, func() bool { return session.Stats().Errors > 0 })
			w := newWatch(&fdst)
			err = rclonesync.Sync(ctx, w, g, false)
			r := &runState{session: session, fdst: inner}
			got := r.outcome(context.Background(), storage, fsrc, g, w, err)
			if got == nil || !strings.Contains(got.Error(), tt.want) {
				t.Errorf("runState.outcome() = %v, want %q", got, tt.want)
			}
			if files := filesOf(t, dst); files["keep.txt"] != "k" {
				t.Errorf("files of dst = %v, want keep.txt kept", files)
			}
		})
	}
}

// A file that comes between the filtered and the unfiltered listings of the root stays in
// the copy, by List, by ListR with fast_list and by ListP.
func TestGuard_fileComesBetweenListings(t *testing.T) {
	tests := []struct {
		name     string
		route    string
		fastList bool
	}{
		{name: "List", route: "List"},
		{name: "ListR with fast_list", route: "ListR", fastList: true},
		{name: "ListP", route: "ListP"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			session, err := rclonex.Open(context.Background())
			if err != nil {
				t.Fatalf("rclonex.Open() error = %v", err)
			}
			defer func() { _ = session.Close() }()
			ctx := session.Context()
			if tt.fastList {
				var ci *fs.ConfigInfo
				ctx, ci = fs.AddConfig(ctx)
				ci.UseListR = true
			}
			storage, err := rcloneremote.New("local")
			if err != nil {
				t.Fatalf("rcloneremote.New() error = %v", err)
			}
			dst := t.TempDir()
			putFiles(t, dst, map[string]string{"a.txt": "old"})
			srcDir := t.TempDir()
			putFiles(t, srcDir, map[string]string{"a.txt": "new"})
			inner, err := fs.NewFs(ctx, srcDir)
			if err != nil {
				t.Fatalf("fs.NewFs() error = %v", err)
			}
			fdst, err := fs.NewFs(ctx, dst)
			if err != nil {
				t.Fatalf("fs.NewFs() error = %v", err)
			}
			fsrc := &lateFs{Fs: inner, route: tt.route}
			g := newGuard(fsrc, func() bool { return session.Stats().Errors > 0 })
			w := newWatch(fdst)
			err = rclonesync.Sync(ctx, w, g, false)
			r := &runState{session: session, fdst: fdst}
			got := r.outcome(context.Background(), storage, fsrc, g, w, err)
			if got != nil {
				t.Errorf("runState.outcome() = %v, want nil", got)
			}
			if files := filesOf(t, dst); files["a.txt"] == "" {
				t.Errorf("files of dst = %v, want a.txt kept", files)
			}
		})
	}
}
