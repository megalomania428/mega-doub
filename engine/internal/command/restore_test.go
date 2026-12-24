// cspell:ignore doub duplicacy

package command

import (
	"bytes"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/internal/cli"
	"github.com/megalomania428/mega-doub/pkg/model"
)

// restoreTo sets global.restore_dir of the setup to the directory restore next to the
// storage, so that no test writes to the default of the configuration.
func (s *initSetup) restoreTo() {
	s.global = "  restore_dir: " + strconv.Quote(filepath.Join(s.dir, "restore")) + "\n"
}

// restoredFiles returns the regular files under dir by their paths relative to dir with
// their content.
func restoredFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	for path, entry := range checkTree(t, dir) {
		if !entry.mode.IsRegular() {
			continue
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			t.Fatal(err)
		}
		files[rel] = entry.data
	}
	return files
}

func Test_handle_restore(t *testing.T) {
	type args struct {
		// flags are the flags of restore after the configuration and --dir.
		flags []string
	}
	// The fields of the record command after no_progress for the defaults of the flags
	// with 4 threads of storage.threads and no patterns; DIR stands for the directory.
	const plain = ` revision=1 dir=DIR overwrite=false delete=false ignore_owner=false` +
		` hash=false persist=false threads=4 patterns=\[\]`
	// completed is the record restore completed; FILES and BYTES stand for the number
	// and the size of the restored files of the copy directory.
	const completed = `level=INFO msg="restore completed" revision=1 dir=DIR` +
		` files=FILES bytes=BYTES failed_files=0 duration_ms=\d+`
	const refused = `level=ERROR msg="restore refused" operation=restore error=.+`
	tests := []struct {
		name string
		args args
		// dir is --dir under the directory of the setup, none when it is empty;
		// relative gives it relative to that directory as the working directory, gone
		// relative to the removed working directory gone under it.
		dir            string
		relative, gone bool
		// target is the directory of the restore under the directory of the setup.
		target string
		// extra are the files that the copy directory gets beside the files of fill
		// before the backup; existing are the files of target before the restore.
		extra, existing map[string]string
		// missing removes the data chunk of the files of fill after the backup.
		missing bool
		want    int
		// wantCommand are the fields of the record command after no_progress, empty –
		// no record command; wantLast is the last record. DIR stands for the absolute
		// target in both.
		wantCommand, wantLast string
		// only limits the restored files to these files of the copy directory.
		only []string
		// restored puts the restored files to target, keep leaves the existing files
		// there; target is missing without both. anyTree leaves target unchecked.
		restored, keep, anyTree bool
	}{
		{
			name:        "default directory with a busy lock",
			args:        args{flags: []string{"--revision", "1"}},
			target:      "restore/1",
			want:        model.ExitOK,
			wantCommand: plain,
			wantLast:    completed,
			restored:    true,
		},
		{
			name:        "directory and threads",
			args:        args{flags: []string{"--revision", "1", "--threads", "6"}},
			dir:         "out",
			target:      "out",
			want:        model.ExitOK,
			wantCommand: strings.Replace(plain, "threads=4", "threads=6", 1),
			wantLast:    completed,
			restored:    true,
		},
		{
			name:        "relative directory",
			args:        args{flags: []string{"--revision", "1"}},
			dir:         "out",
			relative:    true,
			target:      "out",
			want:        model.ExitOK,
			wantCommand: plain,
			wantLast:    completed,
			restored:    true,
		},
		{
			name:   "patterns",
			args:   args{flags: []string{"--revision", "1", "--", "+b.txt"}},
			target: "restore/1",
			extra:  map[string]string{"b.txt": "b\n"},
			want:   model.ExitOK,
			wantCommand: strings.Replace(plain, `patterns=\[\]`, `patterns=\[\+b\.txt\]`,
				1),
			wantLast: completed,
			only:     []string{"b.txt"},
			restored: true,
		},
		{
			name:     "overwrite",
			args:     args{flags: []string{"--revision", "1", "--overwrite"}},
			target:   "restore/1",
			existing: map[string]string{"a.txt": "old\n", "extra.txt": "extra\n"},
			want:     model.ExitOK,
			wantCommand: strings.Replace(plain, "overwrite=false", "overwrite=true",
				1),
			wantLast: completed,
			restored: true,
			keep:     true,
		},
		{
			name:     "overwrite and delete",
			args:     args{flags: []string{"--revision", "1", "--overwrite", "--delete"}},
			target:   "restore/1",
			existing: map[string]string{"a.txt": "old\n", "extra.txt": "extra\n"},
			want:     model.ExitOK,
			wantCommand: strings.Replace(strings.Replace(plain, "overwrite=false",
				"overwrite=true", 1), "delete=false", "delete=true", 1),
			wantLast: completed,
			restored: true,
		},
		{
			name:        "directory with an entry",
			args:        args{flags: []string{"--revision", "1"}},
			target:      "restore/1",
			existing:    map[string]string{"extra.txt": "extra\n"},
			want:        model.ExitConfig,
			wantCommand: plain,
			wantLast:    refused,
			keep:        true,
		},
		{
			name:        "directory inside the copy directory",
			args:        args{flags: []string{"--revision", "1"}},
			dir:         "copy/out",
			target:      "copy/out",
			want:        model.ExitConfig,
			wantCommand: plain,
			wantLast:    refused,
		},
		{
			name:     "removed working directory",
			args:     args{flags: []string{"--revision", "1"}},
			dir:      "out",
			gone:     true,
			target:   "gone/out",
			want:     model.ExitConfig,
			wantLast: refused,
		},
		{
			name:     "removed working directory with dry run",
			args:     args{flags: []string{"--revision", "1", "--dry-run"}},
			dir:      "out",
			gone:     true,
			target:   "gone/out",
			want:     model.ExitConfig,
			wantLast: refused,
		},
		{
			name:        "absent revision",
			args:        args{flags: []string{"--revision", "3"}},
			target:      "restore/3",
			want:        model.ExitConfig,
			wantCommand: strings.Replace(plain, "revision=1", "revision=3", 1),
			wantLast:    `level=ERROR msg="revision not found" operation=restore .+`,
		},
		{
			name:        "missing chunk",
			args:        args{flags: []string{"--revision", "1"}},
			target:      "restore/1",
			missing:     true,
			want:        model.ExitStorage,
			wantCommand: plain,
			wantLast: `level=ERROR msg="storage operation failed"` +
				` operation=restore .+`,
			anyTree: true,
		},
		{
			name:        "missing chunk with persist",
			args:        args{flags: []string{"--revision", "1", "--persist"}},
			target:      "restore/1",
			missing:     true,
			want:        model.ExitVerify,
			wantCommand: strings.Replace(plain, "persist=false", "persist=true", 1),
			wantLast: `level=ERROR msg="restore failed" revision=1 dir=DIR files=\d+` +
				` bytes=\d+ failed_files=[1-9]\d* duration_ms=\d+ error=.+`,
			anyTree: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			s.restoreTo()
			if tt.missing {
				s.missingChunk(t)
			} else {
				s.fill(t)
				for name, data := range tt.extra {
					writeFiles(t, map[string]string{filepath.Join(s.copyDir, name): data})
				}
				s.backedUp(t, 1)
			}
			// The copy directory right after the backup is the content of the revision.
			picked := restoredFiles(t, s.copyDir)
			if tt.only != nil {
				all := picked
				picked = make(map[string]string)
				for _, name := range tt.only {
					picked[name] = all[name]
				}
			}
			size := 0
			for _, data := range picked {
				size += len(data)
			}
			s.hold(t)
			target := filepath.Join(s.dir, tt.target)
			if tt.existing != nil {
				if err := os.MkdirAll(target, 0o700); err != nil {
					t.Fatal(err)
				}
				for name, data := range tt.existing {
					writeFiles(t, map[string]string{filepath.Join(target, name): data})
				}
			}
			file := s.write(t)
			argv := []string{"restore", "-c", file}
			switch {
			case tt.gone:
				cwd := filepath.Join(s.dir, "gone")
				if err := os.Mkdir(cwd, 0o700); err != nil {
					t.Fatal(err)
				}
				t.Chdir(cwd)
				if err := os.Remove(cwd); err != nil {
					t.Fatal(err)
				}
				argv = append(argv, "--dir", tt.dir)
			case tt.relative:
				t.Chdir(s.dir)
				argv = append(argv, "--dir", tt.dir)
			case tt.dir != "":
				argv = append(argv, "--dir", filepath.Join(s.dir, tt.dir))
			}
			got, out, log := execute(t, Deps{}, append(argv, tt.args.flags...)...)
			checkOutput(t, out, log)
			if got != tt.want || out != "" {
				t.Fatalf("exit %v, want %v and no stdout: %s", got, tt.want, log)
			}
			fields := strings.NewReplacer("DIR", slogValue(t, target),
				"FILES", strconv.Itoa(len(picked)), "BYTES", strconv.Itoa(size))
			records := []string{resolvedOne}
			if tt.wantCommand != "" {
				records = append(records, strings.Replace(commandRecord(t, file),
					"command=init", "command=restore", 1)+fields.Replace(tt.wantCommand))
			}
			// Without the record command no session opens, so duplicacy writes nothing.
			logged := storageRecords(log)
			if tt.wantCommand == "" {
				logged = textRecords(log)
			}
			matchRecords(t, logged, append(records, fields.Replace(tt.wantLast)))
			switch {
			case tt.anyTree:
			case !tt.restored && !tt.keep:
				notExist(t, target)
			default:
				want := make(map[string]string)
				if tt.keep {
					maps.Copy(want, tt.existing)
				}
				if tt.restored {
					maps.Copy(want, picked)
				}
				if files := restoredFiles(t, target); !reflect.DeepEqual(files, want) {
					t.Errorf("restored files = %q, want %q", files, want)
				}
			}
			if tt.existing == nil && tt.want == model.ExitOK {
				info, err := os.Stat(target)
				if err != nil {
					t.Fatal(err)
				}
				if perm := info.Mode().Perm(); perm != 0o700 {
					t.Errorf("%s: permissions %v, want 0700", target, perm)
				}
			}
		})
	}
}

func Test_handle_restoreProgress(t *testing.T) {
	type args struct {
		// noProgress adds --no-progress.
		noProgress bool
	}
	tests := []struct {
		name string
		args args
		// progress is the value of global.progress.
		progress string
		// want are the elements of the bar given to the session; nil – no bar.
		want []string
	}{
		{name: "elements", progress: "[percent, bar]", want: []string{"percent", "bar"}},
		{name: "--no-progress", args: args{noProgress: true}, progress: "[percent]"},
		{name: "without elements", progress: "[]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			s.restoreTo()
			s.backedUp(t, 1)
			s.progress = tt.progress
			path := s.write(t)
			saved := withProgress
			t.Cleanup(func() { withProgress = saved })
			calls := 0
			var gotWriter io.Writer
			var got []string
			withProgress = func(w io.Writer, elements ...string) dup.SessionOption {
				calls++
				gotWriter, got = w, elements
				// No elements draw nothing, so the records stay the only output.
				return dup.WithProgress(w)
			}
			args := []string{"restore", "-c", path, "--revision", "1"}
			if tt.args.noProgress {
				args = append(args, "--no-progress")
			}
			stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
			if code := cli.Execute(t.Context(), args, stdout, stderr, cli.Build{},
				New(Deps{})); code != model.ExitOK {
				t.Errorf("cli.Execute() = %v, want %v: %s", code, model.ExitOK, stderr)
			}
			checkOutput(t, stdout.String(), stderr.String())
			if tt.want == nil {
				if calls != 0 {
					t.Errorf("withProgress() called %d times, want none", calls)
				}
				return
			}
			if calls != 1 || gotWriter != stderr || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("withProgress() called %d times with %v and %q, want once with "+
					"the stderr of cli.Execute() and %q", calls, gotWriter, got, tt.want)
			}
		})
	}
}

// Test_handle_restoreProgressApplied checks that the session of restore applies the
// option that withProgress returns: an option with an unknown element fails the opening
// of the session, which a lost option would not.
func Test_handle_restoreProgressApplied(t *testing.T) {
	s := newInitSetup(t)
	s.restoreTo()
	s.backedUp(t, 1)
	s.progress = "[percent]"
	path := s.write(t)
	saved := withProgress
	t.Cleanup(func() { withProgress = saved })
	withProgress = func(w io.Writer, _ ...string) dup.SessionOption {
		return dup.WithProgress(w, "no-such-element")
	}
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	code := cli.Execute(t.Context(), []string{"restore", "-c", path, "--revision", "1"},
		stdout, stderr, cli.Build{}, New(Deps{}))
	if code != model.ExitStorage || !strings.Contains(stderr.String(),
		"unknown progress element") {
		t.Errorf("cli.Execute() = %v, want %v with the unknown progress element: %s", code,
			model.ExitStorage, stderr)
	}
	notExist(t, filepath.Join(s.dir, "restore", "1"))
}

// Test_handle_restoreDryRun checks that --dry-run logs one record command that ends with
// the fields of the request once, with the absolute dir, and restores nothing.
func Test_handle_restoreDryRun(t *testing.T) {
	s := newInitSetup(t)
	s.restoreTo()
	file := s.write(t)
	t.Chdir(s.dir)
	got, out, log := execute(t, Deps{}, "restore", "-c", file, "--dry-run",
		"--revision", "1", "--dir", "out")
	checkOutput(t, out, log)
	if got != model.ExitOK {
		t.Fatalf("exit %v, want %v: %s", got, model.ExitOK, log)
	}
	want := ` revision=1 dir=` + slogValue(t, filepath.Join(s.dir, "out")) +
		` overwrite=false delete=false ignore_owner=false hash=false persist=false` +
		` threads=4 patterns=[]`
	var records []string
	for _, r := range textRecords(log) {
		if strings.Contains(r, " msg=command ") {
			records = append(records, r)
		}
	}
	if len(records) != 1 || strings.Count(records[0], " revision=") != 1 ||
		!strings.HasSuffix(records[0], want) {
		t.Errorf("records command = %q, want one that ends with %q", records, want)
	}
	notExist(t, filepath.Join(s.dir, "out"))
}
