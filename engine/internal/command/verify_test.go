// cspell:ignore basebackup chtimes duplicacy pgdmp

package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	duplicacy "duplicacy.invalid/v3/src"
	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/internal/cli"
	"github.com/megalomania428/mega-doub/pkg/artifact"
	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/units"
)

// The artifacts of the tests of verify in the directory of the source databases of
// pg_dump: a complete dump in the plain format, the same dump cut before its marker and
// the header of a dump in the custom format of the unknown archive version 1.17.
const (
	verifyPlain     = "SELECT 1;\n\n--\n-- PostgreSQL database dump complete\n--\n\n"
	verifyCut       = "SELECT 1;\n"
	verifyNewCustom = "PGDMP\x01\x11\x00\x04\x08\x01fake-custom-body\n"
)

// verifyTargets is the section targets of the tests of verify: the source databases of
// pg_dump of the target local.
var verifyTargets = targetLocal("[{type: pg_dump, id: databases}]")

// verifyFile is an entry of the copy directory of a test of verify: its path under the
// copy directory and its content.
type verifyFile struct {
	path, data string
}

// backUpCopyFiles writes files to the copy directory of the setup with the modification
// times one second apart in their order, then links, symbolic links from their paths to
// their data with the time of their creation, initializes the storage and makes the
// revision 1 of the copy directory with a backup without targets.
func (s *initSetup) backUpCopyFiles(t *testing.T, files []verifyFile,
	links ...verifyFile) {
	t.Helper()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	for i, f := range files {
		path := filepath.Join(s.copyDir, filepath.FromSlash(f.path))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFiles(t, map[string]string{path: f.data})
		at := base.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range links {
		path := filepath.Join(s.copyDir, filepath.FromSlash(l.path))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(l.data, path); err != nil {
			t.Fatal(err)
		}
	}
	s.initialize(t)
	config := s.writeTargets(t, "")
	if code, _, stderr := execute(t, Deps{}, "backup", "-c", config); code != 0 {
		t.Fatalf("backup = %d, want 0: %s", code, stderr)
	}
}

// noTestRestoreDirs fails the test when a directory of a test restore is left under
// global.restore_dir of restoreTo or under b/restore of the setup, where the system
// resolves the restore directory through a link of linkedRestore.
func noTestRestoreDirs(t *testing.T, s *initSetup) {
	t.Helper()
	var left []string
	for _, dir := range []string{"restore", filepath.Join("b", "restore")} {
		found, err := filepath.Glob(filepath.Join(s.dir, dir, verifyDirPrefix+"*"))
		if err != nil {
			t.Fatal(err)
		}
		left = append(left, found...)
	}
	if len(left) > 0 {
		t.Errorf("directories of the test restore left: %q", left)
	}
}

func Test_budgetBytes(t *testing.T) {
	type args struct {
		b      units.Budget
		volume int64
	}
	tests := []struct {
		name string
		args args
		want int64
	}{
		{name: "size", args: args{b: units.Budget{Value: 100}, volume: 10}, want: 100},
		{name: "share", args: args{b: units.Budget{Kind: units.BudgetShare, Value: 500},
			volume: 1000}, want: 50},
		{name: "share rounded down", args: args{b: units.Budget{Kind: units.BudgetShare,
			Value: 3333}, volume: 10}, want: 3},
		{name: "share below one byte", args: args{b: units.Budget{Kind: units.BudgetShare,
			Value: 1}, volume: 9999}, want: 0},
		{name: "whole share of a huge volume", args: args{b: units.Budget{
			Kind: units.BudgetShare, Value: 10000}, volume: 1 << 62}, want: 1 << 62},
		{name: "whole revision", args: args{b: units.Budget{Kind: units.BudgetAll},
			volume: 10}, want: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := budgetBytes(tt.args.b, tt.args.volume); got != tt.want {
				t.Errorf("budgetBytes() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_verifyBudgetProblem(t *testing.T) {
	type args struct {
		b units.Budget
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "zero size", args: args{b: units.Budget{}},
			want: "must be greater than zero for the command verify"},
		{name: "zero share", args: args{b: units.Budget{Kind: units.BudgetShare}},
			want: "must be greater than zero for the command verify"},
		{name: "share above 100%", args: args{b: units.Budget{Kind: units.BudgetShare,
			Value: 10001}}, want: "must not exceed 100% for the command verify"},
		{name: "share of 100%", args: args{b: units.Budget{Kind: units.BudgetShare,
			Value: 10000}}, want: ""},
		{name: "one byte", args: args{b: units.Budget{Value: 1}}, want: ""},
		{name: "whole revision", args: args{b: units.Budget{Kind: units.BudgetAll}},
			want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := verifyBudgetProblem(tt.args.b); got != tt.want {
				t.Errorf("verifyBudgetProblem() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_pickRevision(t *testing.T) {
	type args struct {
		revisions []dup.Revision
		number    int
	}
	revisions := []dup.Revision{{Number: 1}, {Number: 3, Bytes: 30}, {Number: 7}}
	tests := []struct {
		name    string
		args    args
		want    dup.Revision
		wantErr error
	}{
		{name: "latest", args: args{revisions: revisions}, want: dup.Revision{Number: 7}},
		{name: "by number", args: args{revisions: revisions, number: 3},
			want: dup.Revision{Number: 3, Bytes: 30}},
		{name: "missing number", args: args{revisions: revisions, number: 2},
			wantErr: dup.ErrRevisionNotFound},
		{name: "latest of none", args: args{}, wantErr: errNoRevisions},
		{name: "number of none", args: args{number: 1}, wantErr: dup.ErrRevisionNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := pickRevision(tt.args.revisions, tt.args.number)
			if !errors.Is(err, tt.wantErr) || (tt.wantErr != nil) != (err != nil) {
				t.Fatalf("pickRevision() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("pickRevision() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_selectFiles(t *testing.T) {
	// The tests choose the files in the order of the revision.
	saved := shuffle
	shuffle = func(int, func(i, j int)) {}
	t.Cleanup(func() { shuffle = saved })
	base := time.Now().Truncate(time.Second)
	file := func(path string, size int64, age time.Duration) artifact.File {
		return artifact.File{Path: path, Size: size, ModTime: base.Add(-age)}
	}
	dir := func(path string) artifact.File {
		return artifact.File{Path: path, ModTime: base, Mode: fs.ModeDir | 0o700}
	}
	// databases: t/s of pg_dump; the fresh artifacts are b.sql of pg-plain and z.txt of
	// unknown.
	databases := []artifact.File{dir("t/"), dir("t/s/"), file("t/s/a.sql", 10, 2*time.Hour),
		file("t/s/b.sql", 30, time.Hour), file("t/s/x.txt", 5, 2*time.Hour),
		file("t/s/y.txt", 50, 2*time.Hour), file("t/s/z.txt", 0, 0)}
	// base: t/b of pg_basebackup with the tree basebackup and the tar nested in it.
	backup := []artifact.File{dir("t/b/basebackup/"),
		file("t/b/basebackup/backup_manifest", 5, 0),
		file("t/b/basebackup/base.tar", 100, 0)}
	// linked: the tree basebackup of t/b with a link, whose size counts for no budget.
	linked := []artifact.File{dir("t/b/basebackup/"),
		file("t/b/basebackup/backup_manifest", 5, 0),
		{Path: "t/b/basebackup/l", Size: 20, ModTime: base, Mode: fs.ModeSymlink | 0o777}}
	// withLink: databases with the link l of unknown kind, older than the fresh z.txt.
	withLink := append(slices.Clone(databases), artifact.File{Path: "t/s/l", Size: 3,
		ModTime: base.Add(-2 * time.Hour), Mode: fs.ModeSymlink | 0o777})
	types := func(target, source string) string {
		switch target + "/" + source {
		case "t/s":
			return "pg_dump"
		case "t/b":
			return "pg_basebackup"
		}
		return ""
	}
	// view is what a test compares: the paths of the selection and its counts.
	type view struct {
		all, whole                       bool
		roots, excluded, random, skipped []string
		files, bytes                     int64
	}
	type args struct {
		files []artifact.File
		limit int64
	}
	tests := []struct {
		name string
		args args
		want view
	}{
		{name: "whole revision", args: args{files: databases, limit: -1},
			want: view{all: true, files: 5, bytes: 95}},
		{name: "fresh artifacts and random files that fit",
			args: args{files: databases, limit: 40},
			want: view{roots: []string{"t/s/b.sql", "t/s/z.txt"},
				random: []string{"t/s/a.sql"}, files: 3, bytes: 40}},
		{name: "fresh artifact above the budget",
			args: args{files: databases, limit: 20},
			want: view{roots: []string{"t/s/z.txt"}, random: []string{"t/s/a.sql", "t/s/x.txt"},
				skipped: []string{"t/s/b.sql"}, files: 3, bytes: 15}},
		{name: "no content within the budget", args: args{files: databases, limit: 0},
			want: view{roots: []string{"t/s/z.txt"}, skipped: []string{"t/s/b.sql"},
				files: 1, bytes: 0}},
		{name: "all regular files", args: args{files: databases, limit: 95},
			want: view{whole: true, roots: []string{"t/s/b.sql", "t/s/z.txt"},
				random: []string{"t/s/a.sql", "t/s/x.txt", "t/s/y.txt"}, files: 5,
				bytes: 95}},
		{name: "all regular files and a link", args: args{files: withLink, limit: 95},
			want: view{whole: true, roots: []string{"t/s/b.sql", "t/s/z.txt"},
				random: []string{"t/s/a.sql", "t/s/x.txt", "t/s/y.txt"}, files: 6,
				bytes: 95}},
		{name: "artifact with a link", args: args{files: linked, limit: 5},
			want: view{whole: true, roots: []string{"t/b/basebackup"}, files: 2, bytes: 5}},
		{name: "nested artifact left out", args: args{files: backup, limit: 10},
			want: view{roots: []string{"t/b/basebackup"},
				excluded: []string{"t/b/basebackup/base.tar"},
				skipped:  []string{"t/b/basebackup/base.tar"}, files: 1, bytes: 5}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := selectFiles(tt.args.files, artifact.Artifacts(tt.args.files, types),
				artifact.Fresh(tt.args.files, types), tt.args.limit)
			got := view{all: s.all, whole: s.whole, roots: s.roots, excluded: s.excluded,
				random: s.random, files: s.files, bytes: s.bytes}
			for _, a := range s.skipped {
				got.skipped = append(got.skipped, a.Path)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("selectFiles() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func Test_restoreSelection_patterns(t *testing.T) {
	// many are 100 000 paths, nine of ten of them random files, which a budget that takes
	// them all gives. The race detector slows the matching down by orders of magnitude, so
	// the test with it takes a tenth of them.
	total, manyName := 100000, "100 000 paths"
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "-race" && setting.Value == "true" {
				total, manyName = 10000, "10 000 paths with the race detector"
			}
		}
	}
	var many, manyRandom []string
	for i := range total {
		p := fmt.Sprintf("local/data/d%03d/f%05d.dat", i%1000, i)
		many = append(many, p)
		if i%10 != 0 {
			manyRandom = append(manyRandom, p)
		}
	}
	// spread are paths each in its own directory, spreadRandom the random files of them.
	var spread, spreadRandom []string
	for i := range 3000 {
		p := fmt.Sprintf("local/spread/d%04d/f.dat", i)
		spread = append(spread, p)
		if i%10 != 0 {
			spreadRandom = append(spreadRandom, p)
		}
	}
	tests := []struct {
		name string
		s    restoreSelection
		// paths are the entries of the revision, want those that the patterns include in
		// the same order.
		paths, want []string
	}{
		{
			name: "roots and random files",
			s: restoreSelection{roots: []string{"t/s/b.sql", "t/d"},
				random: []string{"t/s/a+b.sql", " lead.txt", "#hash", "x*y"}},
			paths: []string{"t/", "t/s/", "t/s/a.sql", "t/s/b.sql", "t/s/b.sql.old",
				"t/s/a+b.sql", "t/d/", "t/d/1", "t/d/sub/2", "t/dd", " lead.txt", "#hash",
				"x*y", "xay"},
			want: []string{"t/s/b.sql", "t/s/a+b.sql", "t/d/", "t/d/1", "t/d/sub/2",
				" lead.txt", "#hash", "x*y"},
		},
		{
			name: "nested artifact left out",
			s: restoreSelection{roots: []string{"t/b/basebackup"},
				excluded: []string{"t/b/basebackup/base.tar"},
				random:   []string{"t/b/basebackup/x.tar"}},
			paths: []string{"\n", "t/b/", "t/b/basebackup/", "t/b/basebackup/backup_manifest",
				"t/b/basebackup/base.tar", "t/b/basebackup/x.tar", "t/b/other"},
			want: []string{"t/b/basebackup/", "t/b/basebackup/backup_manifest",
				"t/b/basebackup/x.tar"},
		},
		{
			name: "line feeds in the names",
			s: restoreSelection{roots: []string{"t/d"},
				random: []string{"t/a\nb", "t/e\nf/g"}},
			paths: []string{"t/", "t/a", "t/a\nb", "t/d/", "t/d/x\ny", "t/d/x\ny/z",
				"t/dx\ny", "t/e\nf/", "t/e\nf/g", "t/e\nf/h"},
			want: []string{"t/a\nb", "t/d/", "t/d/x\ny", "t/d/x\ny/z", "t/e\nf/g"},
		},
		{
			name: "link roots",
			s: restoreSelection{roots: []string{"t/o/l", "t/s/a.sql"},
				parents: []string{"t/", "t/o/"}},
			paths: []string{"t/", "t/o/", "t/o/l", "t/o/m", "t/p/", "t/s/", "t/s/a.sql"},
			want:  []string{"t/", "t/o/", "t/o/l", "t/s/a.sql"},
		},
		{
			name: "names outside UTF-8",
			s: restoreSelection{roots: []string{"t/\xff"},
				random: []string{"t/a\xfe.dat", "u/\xfe/b"}},
			paths: []string{"t/", "t/\xff", "t/\xff/x", "t/a\xfe.dat", "t/ab.dat", "u/",
				"u/\xfe/", "u/\xfe/b", "u/\xfe/c"},
			want: []string{"t/\xff", "t/\xff/x", "t/a\xfe.dat", "u/\xfe/b"},
		},
		{
			name: "exclusion outside UTF-8 like a selected entry",
			s: restoreSelection{roots: []string{"t/b"}, excluded: []string{"t/b/\xff.tar"},
				entries: map[string]bool{"t/b/\xfe.tar": true}},
			paths: []string{"t/", "t/b/", "t/b/\xfe.tar", "t/b/\xff.tar", "t/c"},
			want:  []string{"t/b/", "t/b/\xfe.tar", "t/b/\xff.tar"},
		},
		{
			name: "exclusion with U+FFFD like a selected entry",
			s: restoreSelection{roots: []string{"t/b"}, excluded: []string{"t/b/\uFFFD.tar"},
				entries: map[string]bool{"t/b/\xff.tar": true}},
			paths: []string{"t/", "t/b/", "t/b/\uFFFD.tar", "t/b/\xff.tar", "t/c"},
			want:  []string{"t/b/", "t/b/\uFFFD.tar", "t/b/\xff.tar"},
		},
		{name: "whole revision", s: restoreSelection{all: true}},
		{name: "all regular files", s: restoreSelection{whole: true,
			roots: []string{"t/d"}, random: []string{"t/a"}}},
		{name: manyName, s: restoreSelection{random: manyRandom}, paths: many,
			want: manyRandom},
		{name: "files in their own directories", s: restoreSelection{random: spreadRandom},
			paths: spread, want: spreadRandom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			start := time.Now()
			got := tt.s.patterns()
			if tt.s.all || tt.s.whole {
				if got != nil {
					t.Errorf("restoreSelection.patterns() = %q, want none", got)
				}
				return
			}
			filters := duplicacy.ProcessFilterLines(got, nil)
			var included []string
			for _, p := range tt.paths {
				if duplicacy.MatchPath(p, filters) {
					included = append(included, p)
				}
			}
			elapsed := time.Since(start)
			runtime.ReadMemStats(&after)
			t.Logf("%d paths, %d patterns: matched in %v, %d bytes allocated",
				len(tt.paths), len(got), elapsed, after.TotalAlloc-before.TotalAlloc)
			if !slices.Equal(included, tt.want) {
				t.Errorf("restoreSelection.patterns() include %d paths, want %d: %q",
					len(included), len(tt.want), firstDiff(included, tt.want))
			}
			limit := (len(tt.s.random)+pathsPerPattern-1)/pathsPerPattern +
				len(tt.s.roots) + len(tt.s.excluded)
			if len(tt.s.excluded) > 0 {
				limit++
			}
			if len(tt.s.parents) > 0 {
				limit++
			}
			if len(got) > limit {
				t.Errorf("restoreSelection.patterns() = %d patterns, want at most %d", len(got),
					limit)
			}
			// Every random file counts for the first pattern that includes it.
			counts := make([]int, len(got))
			res := make([]*regexp.Regexp, len(got))
			for i, p := range got {
				if strings.HasPrefix(p, "i:") {
					res[i] = regexp.MustCompile(p[2:])
				}
			}
			for _, p := range tt.s.random {
				for i, re := range res {
					if re != nil && re.MatchString(p) {
						counts[i]++
						break
					}
				}
			}
			for i, n := range counts {
				if n > pathsPerPattern {
					t.Errorf("pattern %d includes %d random files, want at most %d", i, n,
						pathsPerPattern)
				}
			}
		})
	}
}

func Test_restoreSelection_covers(t *testing.T) {
	dir := artifact.File{Path: "t/d/", Mode: fs.ModeDir | 0o700}
	sub := artifact.File{Path: "t/d/s/", Mode: fs.ModeDir | 0o700}
	file := artifact.File{Path: "t/d/s/f", Size: 1, Mode: 0o600}
	link := artifact.File{Path: "t/d/l", Size: 1, Mode: fs.ModeSymlink | 0o777}
	tests := []struct {
		name    string
		entries []string
		a       artifact.Artifact
		want    bool
	}{
		{name: "files without their directories", entries: []string{"t/d/s/f", "t/d/l"},
			a: artifact.Artifact{Files: []artifact.File{dir, sub, file, link}}, want: true},
		{name: "a link left out", entries: []string{"t/d/s/f"},
			a: artifact.Artifact{Files: []artifact.File{dir, sub, file, link}}},
		{name: "directories only", entries: []string{"t/d/", "t/d/s/"},
			a: artifact.Artifact{Files: []artifact.File{dir, sub}}, want: true},
		{name: "directories only, one left out", entries: []string{"t/d/"},
			a: artifact.Artifact{Files: []artifact.File{dir, sub}}},
		{name: "no entries", entries: []string{"t/d/"}, a: artifact.Artifact{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := restoreSelection{entries: map[string]bool{}}
			for _, p := range tt.entries {
				s.entries[p] = true
			}
			if got := s.covers(tt.a); got != tt.want {
				t.Errorf("restoreSelection.covers() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_compareEntry(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, map[string]string{filepath.Join(dir, "f"): "abc"})
	if err := os.Symlink("f", filepath.Join(dir, "l")); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		f       artifact.File
		wantErr string
	}{
		{name: "regular file", f: artifact.File{Path: "f", Size: 3, Mode: 0o600}},
		{name: "other size", f: artifact.File{Path: "f", Size: 4, Mode: 0o600},
			wantErr: "size 3, want 4"},
		{name: "missing file", f: artifact.File{Path: "x", Mode: 0o600},
			wantErr: "not restored"},
		{name: "directory", f: artifact.File{Path: "d/", Mode: fs.ModeDir | 0o700}},
		{name: "directory by its slash", f: artifact.File{Path: "d/"}},
		{name: "missing directory", f: artifact.File{Path: "e/", Mode: fs.ModeDir | 0o700},
			wantErr: "not restored"},
		{name: "file instead of a directory",
			f: artifact.File{Path: "f/", Mode: fs.ModeDir | 0o700}, wantErr: "type"},
		{name: "link", f: artifact.File{Path: "l", Size: 1,
			Mode: fs.ModeSymlink | 0o777}},
		{name: "file instead of a link", f: artifact.File{Path: "f", Size: 1,
			Mode: fs.ModeSymlink | 0o777}, wantErr: "type"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := compareEntry(dir, tt.f)
			if (err != nil) != (tt.wantErr != "") ||
				(err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Errorf("compareEntry() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func Test_contentBytes(t *testing.T) {
	files := []artifact.File{{Path: "d/", Size: 4096, Mode: fs.ModeDir | 0o700},
		{Path: "d/f", Size: 10, Mode: 0o600},
		{Path: "d/l", Size: 3, Mode: fs.ModeSymlink | 0o777}}
	if got := contentBytes(files); got != 10 {
		t.Errorf("contentBytes() = %v, want 10", got)
	}
}

func Test_storageRun_checkRestored(t *testing.T) {
	// The restored directory d has no search permission for its owner, as a directory of
	// a tree from an archive may have.
	dir := t.TempDir()
	locked := filepath.Join(dir, "t", "s", "d")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, map[string]string{filepath.Join(locked, "f"): "abc"})
	if err := os.Chmod(locked, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	files := []artifact.File{{Path: "t/s/d/", Mode: fs.ModeDir | 0o600},
		{Path: "t/s/d/f", Size: 3, Mode: 0o600}}
	all := artifact.Artifacts(files, nil)
	var buf bytes.Buffer
	sr := storageRun{logger: slog.New(slog.NewTextHandler(&buf, nil))}
	result := &verifyResult{FilesFailed: []fileFailure{}}
	err := sr.checkRestored(context.Background(), dir, files, all,
		selectFiles(files, all, nil, -1), result)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.FilesFailed) > 0 || result.count(resultFailed) > 0 {
		t.Errorf("checkRestored() = %+v, want no failures: %s", result, buf.String())
	}
}

func Test_writeReport_canceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dir := t.TempDir()
	path := filepath.Join(dir, "report.json")
	if err := writeReport(ctx, path, &verifyResult{}); !errors.Is(err, context.Canceled) {
		t.Errorf("writeReport() error = %v, want %v", err, context.Canceled)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		t.Errorf("%s holds %v, want no report and no temporary file", dir, entries)
	}
}

// firstDiff returns the first path where got and want differ, with its position.
func firstDiff(got, want []string) string {
	for i := range max(len(got), len(want)) {
		var g, w string
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			w = want[i]
		}
		if g != w {
			return fmt.Sprintf("at %d got %q, want %q", i, g, w)
		}
	}
	return ""
}

func Test_handle_verify(t *testing.T) {
	type args struct {
		// flags are the flags of verify after the configuration.
		flags []string
	}
	// completed and failed are the patterns of the records verify completed and verify
	// failed with the fields after duration_ms.
	completed := func(fields string) string {
		return `level=INFO msg="verify completed" ` + fields + ` duration_ms=\d+`
	}
	failed := func(fields string) string {
		return `level=ERROR msg="verify failed" ` + fields + ` duration_ms=\d+`
	}
	const (
		unsupported = `level=WARN msg="artifact skipped" path=local/databases/a\.dump` +
			` reason=".+"`
		overBudget = `level=WARN msg="artifact skipped" path=local/databases/b\.sql` +
			` reason="exceeds the remaining budget"`
	)
	// big is a complete dump in the plain format above the budgets of the tests.
	big := strings.Repeat("-- filler\n", 400) + verifyPlain
	tests := []struct {
		name string
		args args
		// files are the entries of the copy directory of the revision 1, no revision
		// without them; missing makes the revision 1 of missingChunk instead, with the
		// configuration of write.
		files   []verifyFile
		missing bool
		// links are the symbolic links of the copy directory after files, path to data.
		links []verifyFile
		// linkedRestore sets global.restore_dir to <setup>/link/../restore, where link is
		// a link to the directory b/d of the setup, so the system resolves it to
		// b/restore.
		linkedRestore bool
		// check is the section check of the configuration, none when empty.
		check string
		// report adds --report with the file report.json under the setup, missingDir
		// under a missing directory of the setup.
		report, missingDir bool
		want               int
		// wantCommand are the fields of the record command after no_progress, empty –
		// no record command; wantRecords are the records after it. REPORT stands for
		// the path of the report, FILE for the configuration. lastOnly matches only the
		// last record with the last pattern.
		wantCommand string
		wantRecords []string
		lastOnly    bool
	}{
		{
			name: "whole revision with an unsupported version",
			args: args{flags: []string{"--bytes", "-1"}},
			files: []verifyFile{{"local/databases/a.dump", verifyNewCustom},
				{"local/databases/b.sql", verifyPlain}},
			want:        model.ExitOK,
			wantCommand: ` revision=0 bytes=-1 report=""`,
			wantRecords: []string{unsupported, completed(`revision=1 revision_bytes=\d+` +
				` budget=-1 budget_bytes=-1 files=2 bytes=\d+ failed_files=0` +
				` restore_failed_files=0 artifacts=2 artifacts_failed=0 artifacts_skipped=1` +
				` warnings=1`)},
		},
		{
			name:        "corrupted artifact",
			args:        args{flags: []string{"--bytes", "-1"}},
			files:       []verifyFile{{"local/databases/a.sql", verifyCut}},
			want:        model.ExitVerify,
			wantCommand: ` revision=0 bytes=-1 report=""`,
			wantRecords: []string{`level=ERROR msg="artifact failed"` +
				` path=local/databases/a\.sql kind=pg-plain error=".+"`,
				failed(`revision=1 revision_bytes=\d+ budget=-1 budget_bytes=-1 files=1` +
					` bytes=\d+ failed_files=0 restore_failed_files=0 artifacts=1` +
					` artifacts_failed=1 artifacts_skipped=0 warnings=0`)},
		},
		{
			name: "size budget",
			args: args{flags: []string{"--bytes", "100"}},
			files: []verifyFile{{"local/databases/a.sql", verifyPlain},
				{"local/databases/b.sql", big}},
			want:        model.ExitOK,
			wantCommand: ` revision=0 bytes=100 report=""`,
			wantRecords: []string{overBudget, completed(`revision=1 revision_bytes=\d+` +
				` budget=100 budget_bytes=100 files=1 bytes=\d+ failed_files=0` +
				` restore_failed_files=0 artifacts=2 artifacts_failed=0 artifacts_skipped=1` +
				` warnings=1`)},
		},
		{
			name: "share budget",
			args: args{flags: []string{"--bytes", "50%"}},
			files: []verifyFile{{"local/databases/a.sql", verifyPlain},
				{"local/databases/b.sql", big}},
			want:        model.ExitOK,
			wantCommand: ` revision=0 bytes=50% report=""`,
			wantRecords: []string{overBudget, completed(`revision=1 revision_bytes=\d+` +
				` budget=50% budget_bytes=\d+ files=1 bytes=\d+ failed_files=0` +
				` restore_failed_files=0 artifacts=2 artifacts_failed=0 artifacts_skipped=1` +
				` warnings=1`)},
		},
		{
			name: "fresh link",
			args: args{flags: []string{"--bytes", "100"}},
			files: []verifyFile{{"local/databases/b.sql", big},
				{"local/databases/a.sql", verifyPlain}},
			links:       []verifyFile{{"local/other/l", "../databases/a.sql"}},
			want:        model.ExitOK,
			wantCommand: ` revision=0 bytes=100 report=""`,
			wantRecords: []string{completed(`revision=1 revision_bytes=\d+ budget=100` +
				` budget_bytes=100 files=2 bytes=\d+ failed_files=0 restore_failed_files=0` +
				` artifacts=2 artifacts_failed=0 artifacts_skipped=0 warnings=0`)},
		},
		{
			name:          "restore directory through a link",
			args:          args{flags: []string{"--bytes", "-1"}},
			files:         []verifyFile{{"local/databases/a.sql", verifyPlain}},
			linkedRestore: true,
			want:          model.ExitOK,
			wantCommand:   ` revision=0 bytes=-1 report=""`,
			wantRecords: []string{completed(`revision=1 revision_bytes=\d+ budget=-1` +
				` budget_bytes=-1 files=1 bytes=\d+ failed_files=0 restore_failed_files=0` +
				` artifacts=1 artifacts_failed=0 artifacts_skipped=0 warnings=0`)},
		},
		{
			name:        "missing chunk",
			args:        args{flags: []string{"--bytes", "-1"}},
			missing:     true,
			want:        model.ExitVerify,
			wantCommand: ` revision=0 bytes=-1 report=""`,
			wantRecords: []string{failed(`revision=1 revision_bytes=\d+ budget=-1` +
				` budget_bytes=-1 files=\d+ bytes=\d+ failed_files=[1-9]\d*` +
				` restore_failed_files=[1-9]\d* artifacts=\d+ artifacts_failed=[1-9]\d*` +
				` artifacts_skipped=0 warnings=0`)},
			lastOnly: true,
		},
		{
			name:        "nothing verified",
			args:        args{flags: []string{"--bytes", "1"}},
			files:       []verifyFile{{"local/databases/b.sql", verifyPlain}},
			want:        model.ExitOK,
			wantCommand: ` revision=0 bytes=1 report=""`,
			wantRecords: []string{overBudget, `level=WARN msg="nothing verified" revision=1`,
				completed(`revision=1 revision_bytes=\d+ budget=1 budget_bytes=1 files=0` +
					` bytes=0 failed_files=0 restore_failed_files=0 artifacts=1` +
					` artifacts_failed=0 artifacts_skipped=1 warnings=2`)},
		},
		{
			name: "nothing restored",
			args: args{flags: []string{"--bytes", "1"}},
			files: []verifyFile{{"local/databases/a.sql", verifyPlain},
				{"local/databases/e.sql", ""}},
			want:        model.ExitOK,
			wantCommand: ` revision=0 bytes=1 report=""`,
			wantRecords: []string{`level=WARN msg="artifact skipped"` +
				` path=local/databases/e\.sql reason="nothing restored"`,
				`level=WARN msg="nothing verified" revision=1`,
				completed(`revision=1 revision_bytes=\d+ budget=1 budget_bytes=1 files=1` +
					` bytes=0 failed_files=0 restore_failed_files=0 artifacts=1` +
					` artifacts_failed=0 artifacts_skipped=1 warnings=2`)},
		},
		{
			name:        "revision not found",
			args:        args{flags: []string{"--revision", "2"}},
			files:       []verifyFile{{"local/databases/a.sql", verifyPlain}},
			want:        model.ExitConfig,
			wantCommand: ` revision=2 bytes=256M report=""`,
			wantRecords: []string{`level=ERROR msg="revision not found" operation=verify` +
				` error=.+`},
		},
		{
			name:        "no revisions",
			want:        model.ExitStorage,
			wantCommand: ` revision=0 bytes=256M report=""`,
			wantRecords: []string{`level=ERROR msg="no revisions" instance=init storage=.+` +
				` snapshot_id=init-main`},
		},
		{
			name:        "report",
			args:        args{flags: []string{"--bytes", "-1"}},
			files:       []verifyFile{{"local/databases/a.sql", verifyPlain}},
			report:      true,
			want:        model.ExitOK,
			wantCommand: ` revision=0 bytes=-1 report=REPORT`,
			wantRecords: []string{completed(`revision=1 revision_bytes=\d+ budget=-1` +
				` budget_bytes=-1 files=1 bytes=\d+ failed_files=0 restore_failed_files=0` +
				` artifacts=1 artifacts_failed=0 artifacts_skipped=0 warnings=0`)},
		},
		{
			name:        "report to a missing directory",
			args:        args{flags: []string{"--bytes", "-1"}},
			files:       []verifyFile{{"local/databases/a.sql", verifyPlain}},
			report:      true,
			missingDir:  true,
			want:        model.ExitConfig,
			wantCommand: ` revision=0 bytes=-1 report=REPORT`,
			wantRecords: []string{completed(`revision=1 revision_bytes=\d+ budget=-1` +
				` budget_bytes=-1 files=1 bytes=\d+ failed_files=0 restore_failed_files=0` +
				` artifacts=1 artifacts_failed=0 artifacts_skipped=0 warnings=0`),
				`level=ERROR msg="report write failed" report=REPORT error=.+`},
		},
		{
			name:  "zero budget of the configuration",
			check: "check:\n  test_restore_bytes: 0\n",
			want:  model.ExitConfig,
			wantRecords: []string{`level=ERROR msg="invalid configuration" file=FILE` +
				` line=\d+ column=\d+ path=check\.test_restore_bytes` +
				` error="must be greater than zero for the command verify"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			s.restoreTo()
			if tt.linkedRestore {
				if err := os.MkdirAll(filepath.Join(s.dir, "b", "d"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(s.dir, "b", "d"),
					filepath.Join(s.dir, "link")); err != nil {
					t.Fatal(err)
				}
				s.global = "  restore_dir: " +
					strconv.Quote(filepath.Join(s.dir, "link")+"/../restore") + "\n"
			}
			s.prune = tt.check
			switch {
			case tt.missing:
				s.missingChunk(t)
			case tt.files != nil:
				s.backUpCopyFiles(t, tt.files, tt.links...)
			default:
				s.initialize(t)
			}
			file := s.writeTargets(t, verifyTargets)
			if tt.missing {
				file = s.write(t)
			}
			report := filepath.Join(s.dir, "report.json")
			if tt.missingDir {
				report = filepath.Join(s.dir, "missing", "report.json")
			}
			argv := append([]string{"verify", "-c", file}, tt.args.flags...)
			if tt.report {
				argv = append(argv, "--report", report)
			}
			got, out, log := execute(t, Deps{}, argv...)
			checkOutput(t, out, log)
			if got != tt.want || out != "" {
				t.Fatalf("exit %v, want %v and no stdout: %s", got, tt.want, log)
			}
			fields := strings.NewReplacer("REPORT", slogValue(t, report),
				"FILE", slogValue(t, file))
			var records []string
			if tt.wantCommand != "" {
				records = append(records, resolvedOne, strings.Replace(commandRecord(t, file),
					"command=init", "command=verify", 1)+fields.Replace(tt.wantCommand))
			}
			for _, r := range tt.wantRecords {
				records = append(records, fields.Replace(r))
			}
			// Without the record command no session opens, so duplicacy writes nothing.
			logged := storageRecords(log)
			if tt.wantCommand == "" {
				logged = textRecords(log)
			}
			if tt.lastOnly && len(logged) > 0 {
				logged, records = logged[len(logged)-1:], records[len(records)-1:]
			}
			matchRecords(t, logged, records)
			noTestRestoreDirs(t, s)
			if !tt.report || tt.missingDir {
				return
			}
			info, err := os.Stat(report)
			if err != nil {
				t.Fatal(err)
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Errorf("%s: permissions %v, want 0600", report, perm)
			}
			data, err := os.ReadFile(report)
			if err != nil {
				t.Fatal(err)
			}
			var r verifyResult
			if err := json.Unmarshal(data, &r); err != nil {
				t.Fatalf("json.Unmarshal() error = %v: %s", err, data)
			}
			if r.Result != resultOK || r.Revision != 1 || r.BudgetBytes != -1 ||
				len(r.Artifacts) != 1 || r.Artifacts[0].Kind != artifact.KindPlain ||
				r.Artifacts[0].Result != resultOK || r.FilesFailed == nil ||
				r.Warnings == nil {
				t.Errorf("report = %s, want the result ok of revision 1 with the artifact "+
					"pg-plain ok and empty lists", data)
			}
		})
	}
}

// verifyCancelWriter writes to buf and calls cancel at the first write that holds text.
type verifyCancelWriter struct {
	buf    bytes.Buffer
	text   string
	cancel func()
}

func (w *verifyCancelWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(w.text)) {
		w.cancel()
	}
	return w.buf.Write(p)
}

func Test_handle_verifyCancel(t *testing.T) {
	s := newInitSetup(t)
	s.restoreTo()
	// The artifact a.dump is checked before b.sql, its skip cancels the run.
	s.backUpCopyFiles(t, []verifyFile{{"local/databases/a.dump", verifyNewCustom},
		{"local/databases/b.sql", verifyPlain}})
	file := s.writeTargets(t, verifyTargets)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stderr := &verifyCancelWriter{text: `msg="artifact skipped"`, cancel: cancel}
	got := cli.Execute(ctx, []string{"verify", "-c", file, "--bytes", "-1"},
		&bytes.Buffer{}, stderr, cli.Build{}, New(Deps{}))
	if got != model.ExitInterrupted {
		t.Errorf("cli.Execute() = %v, want %v: %s", got, model.ExitInterrupted,
			stderr.buf.String())
	}
	if strings.Contains(stderr.buf.String(), `msg="verify completed"`) {
		t.Errorf("cli.Execute() completed after the cancellation: %s", stderr.buf.String())
	}
	noTestRestoreDirs(t, s)
}
