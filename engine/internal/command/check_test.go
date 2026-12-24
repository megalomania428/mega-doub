// cspell:ignore doub duplicacy

package command

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/internal/cli"
	"github.com/megalomania428/mega-doub/pkg/model"
)

func Test_handle_checkOptions(t *testing.T) {
	type args struct {
		flags []string
	}
	tests := []struct {
		name string
		args args
		want int
	}{
		{"all and id", args{[]string{"check", "--all", "--id", "other"}}, 2},
		{"stats and id", args{[]string{"repair", "--resurrect", "--stats", "--id=x"}}, 2},
		{"table and revision", args{[]string{"check", "--tabular", "--revision=1"}}, 2},
		{"files and fossils", args{[]string{"repair", "--files", "--resurrect"}}, 2},
		{"no download", args{[]string{"repair", "--rewrite", "--dry-run"}}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "absent")
			argv := slices.Concat(tt.args.flags, []string{"-c", file})
			got, out, log := execute(t, Deps{}, argv...)
			if got != tt.want || out != "" {
				t.Errorf("exit %v, want %v and no stdout: %s", got, tt.want, out)
			}
			matchRecords(t, textRecords(log), []string{
				`level=ERROR msg="invalid command options" command=` +
					argv[0] + ` error=.+`,
			})
		})
	}
}

func Test_handle_check(t *testing.T) {
	type args struct {
		flags []string
	}
	const success = `level=INFO msg="check completed" check_level=`
	const healthy = ` missing_chunks=0 corrupted_chunks=0 empty_chunks=0` +
		` corrupted_files=0 duration_ms=\d+`
	tests := []struct {
		name string
		args args
		want int
		last string
	}{
		{"all revisions with a busy lock", args{[]string{"check"}}, 0,
			success + `presence revisions=2` + healthy},
		{"chunks", args{[]string{"check", "--chunks", "--revision=1", "--threads=5"}}, 0,
			success + `chunks revisions=1` + healthy},
		{"files", args{[]string{"check", "--files", "--chunks", "--id=init-main"}}, 0,
			success + `files revisions=2` + healthy},
		{"absent id", args{[]string{"check", "--id=missing"}}, 3,
			`level=ERROR msg="storage operation failed" operation=check .+`},
		{"absent revision", args{[]string{"check", "--revision=3"}}, 2,
			`level=ERROR msg="revision not found" operation=check .+`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			s.backedUp(t, 2)
			s.hold(t)
			s.prune = "check:\n  enabled: false\n  threads: 2\n" +
				"  files: true\n  chunks: true\n"
			file := s.write(t)
			before := checkTree(t, s.storage)
			got, out, log := execute(t, Deps{}, append(tt.args.flags, "-c", file)...)
			checkOutput(t, out, log)
			if got != tt.want || out != "" {
				t.Fatalf("exit %v, want %v and no stdout: %s", got, tt.want, log)
			}
			records := storageRecords(log)
			matchRecords(t, records, []string{resolvedOne,
				`level=INFO msg=command command=check .+`, tt.last})
			if len(tt.args.flags) == 1 && !strings.HasSuffix(records[1], "threads=2") {
				t.Errorf("check.threads not used: %s", records[1])
			}
			if !maps.Equal(before, checkTree(t, s.storage)) {
				t.Error("check changed the storage")
			}
		})
	}
}

type checkEntry struct {
	mode fs.FileMode
	data string
}

func checkTree(t *testing.T, root string) map[string]checkEntry {
	t.Helper()
	tree := make(map[string]checkEntry)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entry := checkEntry{mode: info.Mode()}
		switch {
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			entry.data = string(data)
		case info.Mode()&fs.ModeSymlink != 0:
			entry.data, err = os.Readlink(path)
		}
		tree[path] = entry
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// A single incompressible file makes its data chunk much larger than all the
// metadata chunks. Removing metadata would exercise a storage error instead.
func (s *initSetup) missingChunk(t *testing.T) string {
	t.Helper()
	s.fill(t)
	data := make([]byte, 256<<10)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.copyDir, "a.txt"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	s.initialize(t)
	s.succeed(t, "backup")
	var chunk string
	for path, entry := range checkTree(t, filepath.Join(s.storage, "chunks")) {
		if len(entry.data) > len(data)/2 {
			if chunk != "" {
				t.Fatal("more than one large chunk")
			}
			chunk = path
		}
	}
	if chunk == "" {
		t.Fatal("no large data chunk")
	}
	if err := os.Rename(chunk, filepath.Join(s.dir, "removed")); err != nil {
		t.Fatal(err)
	}
	return chunk
}

func Test_handle_checkDamage(t *testing.T) {
	s := newInitSetup(t)
	chunk := s.missingChunk(t)
	file := s.write(t)
	type args struct {
		flags []string
	}
	tests := []struct {
		name string
		args args
		want int
		last string
	}{
		{"check missing", args{[]string{"check"}}, model.ExitVerify,
			`level=ERROR msg="check failed" check_level=presence revisions=\d+ ` +
				`missing_chunks=1 corrupted_chunks=0 empty_chunks=0 corrupted_files=0 ` +
				`duration_ms=\d+ error=.+`},
		{"repair missing", args{[]string{"repair", "--resurrect"}}, model.ExitVerify,
			`level=ERROR msg="repair failed" check_level=presence revisions=1 ` +
				`missing_chunks=1 corrupted_chunks=0 empty_chunks=0 corrupted_files=0 ` +
				`duration_ms=\d+ resurrected=0 rewritten=0 error=.+`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := checkTree(t, s.storage)
			got, out, log := execute(t, Deps{}, append(tt.args.flags, "-c", file)...)
			checkOutput(t, out, log)
			if got != tt.want || out != "" {
				t.Fatalf("exit %v, want %v and no stdout: %s", got, tt.want, log)
			}
			want := []string{resolvedOne, `level=INFO msg=command command=` +
				tt.args.flags[0] + ` .+`}
			if tt.args.flags[0] == "repair" {
				want = append(want, `level=WARN msg="repair may modify storage" .+`)
			} else if !maps.Equal(before, checkTree(t, s.storage)) {
				t.Error("failed check changed the storage")
			}
			matchRecords(t, storageRecords(log), append(want, tt.last))
		})
	}
	fossil := chunk + ".fsl"
	if err := os.Rename(filepath.Join(s.dir, "removed"), fossil); err != nil {
		t.Fatal(err)
	}
	before := checkTree(t, s.storage)
	got, out, log := execute(t, Deps{}, "check", "--fossils", "-c", file)
	checkOutput(t, out, log)
	if got != model.ExitOK || out != "" || !strings.Contains(log, "id=SNAPSHOT_FOSSIL") {
		t.Fatalf("check --fossils = %d, want the fossil reported: %s", got, log)
	}
	if !maps.Equal(before, checkTree(t, s.storage)) {
		t.Fatal("check --fossils changed the storage")
	}
	got, out, log = execute(t, Deps{}, "repair", "--resurrect", "-c", file)
	checkOutput(t, out, log)
	if got != model.ExitOK || out != "" {
		t.Fatalf("repair = %d, want success and no stdout: %s", got, log)
	}
	matchRecords(t, storageRecords(log), []string{resolvedOne,
		`level=INFO msg=command command=repair .+ fossils=true .+ ` +
			`resurrect=true rewrite=false`,
		`level=WARN msg="repair may modify storage" instance=init storage=` +
			slogValue(t, s.storage) + ` all=false snapshot_id=init-main ` +
			`resurrect=true rewrite=false`,
		`level=INFO msg="repair completed" resurrected=1 rewritten=0 duration_ms=\d+`,
	})
	notExist(t, fossil)
	if _, err := os.Stat(chunk); err != nil {
		t.Fatal(err)
	}
	s.succeed(t, "check")
}

func Test_handle_checkPaths(t *testing.T) {
	type args struct {
		flags []string
	}
	check := args{[]string{"check"}}
	repair := args{[]string{"repair", "--resurrect"}}
	const overlap = `the local storage contains the state or cache path`
	const unresolved = `cannot resolve the local storage or state path`
	tests := []struct {
		name   string
		args   args
		layout string
		prefix string
		want   string
	}{
		{"missing root", check, "missing", "", overlap},
		{"state below storage", check, "inside", "", overlap},
		{"state is storage", check, "same", "flat://", overlap},
		{"storage link", check, "storage", "samba://", overlap},
		{"lock before open", repair, "inside", "", overlap},
		{"preferences link", check, "prefs", "", overlap},
		{"cache link", args{[]string{"check", "--all", "--chunks"}},
			"cache", "", overlap},
		{"verified link", args{[]string{"check", "--stats", "--chunks"}},
			"verified", "", overlap},
		{"cache before lock", repair, "cache", "", overlap},
		{"loop", check, "loop", "", unresolved},
		{"dangling", check, "dangling", "", unresolved},
		{"sibling", check, "sibling", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			if tt.layout != "missing" {
				s.backedUp(t, 1)
			}
			s.checkLayout(t, tt.layout)
			s.url = tt.prefix + s.url
			argv := slices.Concat(tt.args.flags, []string{"-c", s.write(t)})
			before := checkTree(t, s.dir)
			got, out, log := execute(t, Deps{}, argv...)
			checkOutput(t, out, log)
			if tt.want == "" {
				if got != 0 || out != "" {
					t.Errorf("exit %v for disjoint paths: %s", got, log)
				}
				return
			}
			if !maps.Equal(before, checkTree(t, s.dir)) {
				t.Error("storage or state changed before refusal")
			}
			if got != model.ExitStorage || out != "" {
				t.Errorf("exit %v, want 3 and no stdout: %s", got, log)
			}
			op := tt.args.flags[0]
			matchRecords(t, storageRecords(log), []string{resolvedOne,
				`level=INFO msg=command command=` + op + ` .+`,
				`level=ERROR msg="storage operation failed" operation=` + op +
					` error="` + tt.want + `"`,
			})
		})
	}
}

func (s *initSetup) checkLayout(t *testing.T, layout string) {
	t.Helper()
	link := func(target, name string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(s.dir, "alias")
	link(s.dir, alias)
	s.stateDir = filepath.Join(s.dir, "fresh")
	prefs := filepath.Join(s.stateDir, "duplicacy")
	cache := filepath.Join(prefs, "cache", "default")
	switch layout {
	case "missing", "inside":
		s.stateDir = filepath.Join(alias, "storage", "state")
	case "same":
		s.stateDir = filepath.Join(alias, "storage")
	case "storage":
		s.url = filepath.Join(alias, "storage")
		s.stateDir = filepath.Join(s.storage, "state")
	case "prefs":
		link(s.storage, prefs)
	case "cache":
		link(s.storage, cache)
		file := filepath.Join(s.storage, "verified_chunks")
		writeFiles(t, map[string]string{file: "null"})
	case "verified":
		file := filepath.Join(s.storage, "sentinel")
		writeFiles(t, map[string]string{file: "{}"})
		link(file, filepath.Join(cache, "verified_chunks"))
	case "loop":
		link(prefs, prefs)
	case "dangling":
		link(filepath.Join(s.storage, "absent"), prefs)
	case "sibling":
		s.stateDir = filepath.Join(alias, "storage-other", "state")
	default:
		t.Fatal(layout)
	}
}

func Test_handle_checkContent(t *testing.T) {
	type args struct {
		flags []string
	}
	const damaged = `level=ERROR msg="check failed" check_level=`
	const counts = ` revisions=1 missing_chunks=0 corrupted_chunks=1 empty_chunks=0 `
	const files = damaged + "files" + counts +
		`corrupted_files=[1-9]\d* duration_ms=\d+ error=.+`
	tests := []struct {
		name string
		args args
		want int
		last string
	}{
		{"presence", args{[]string{"check"}}, 0,
			`level=INFO msg="check completed" check_level=presence revisions=1 ` +
				`missing_chunks=0 corrupted_chunks=0 empty_chunks=0 corrupted_files=0 ` +
				`duration_ms=\d+`},
		{"chunks", args{[]string{"check", "--chunks"}}, 6, damaged + "chunks" + counts +
			`corrupted_files=0 duration_ms=\d+ error=.+`},
		{"files", args{[]string{"check", "--files", "--persist"}}, 6, files},
		{"both", args{[]string{"check", "--files", "--chunks", "--persist"}}, 6, files},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			chunk := s.missingChunk(t)
			bad := []byte("fake corrupted chunk")
			if err := os.WriteFile(chunk, bad, 0o600); err != nil {
				t.Fatal(err)
			}
			before := checkTree(t, s.storage)
			argv := slices.Concat(tt.args.flags, []string{"-c", s.write(t)})
			got, out, log := execute(t, Deps{}, argv...)
			checkOutput(t, out, log)
			if got != tt.want || out != "" {
				t.Fatalf("exit %v, want %v and no stdout: %s", got, tt.want, log)
			}
			matchRecords(t, storageRecords(log), []string{resolvedOne,
				`level=INFO msg=command command=check .+`, tt.last})
			if !maps.Equal(before, checkTree(t, s.storage)) {
				t.Error("content check changed the storage")
			}
		})
	}
}

func Test_handle_checkCancel(t *testing.T) {
	type args struct {
		flags []string
	}
	tests := []struct {
		name string
		args args
		want int
	}{
		{"check completed", args{[]string{"check"}}, model.ExitInterrupted},
		{"repair completed", args{[]string{"repair", "--resurrect"}},
			model.ExitInterrupted},
		{"check failed", args{[]string{"check"}}, model.ExitInterrupted},
		{"repair failed", args{[]string{"repair", "--resurrect"}},
			model.ExitInterrupted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			if strings.HasSuffix(tt.name, "failed") {
				s.missingChunk(t)
			} else {
				s.backedUp(t, 1)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var stdout bytes.Buffer
			log := &cancelWriter{text: `msg="` + tt.name + `"`, cancel: cancel}
			argv := slices.Concat(tt.args.flags, []string{"-c", s.write(t)})
			got := cli.Execute(ctx, argv, &stdout, log, cli.Build{}, New(Deps{}))
			records := storageRecords(log.buf.String())
			if got != tt.want || stdout.Len() != 0 || len(records) < 2 {
				t.Fatalf("exit %v, want %v with no stdout: %s",
					got, tt.want, log.buf.String())
			}
			matchRecords(t, records[len(records)-2:], []string{
				`level=(INFO|ERROR) ` + log.text + ` .+ duration_ms=\d+.*`,
				`level=ERROR msg=interrupted error="context canceled"`,
			})
		})
	}
}

func Test_handle_repairBusy(t *testing.T) {
	s := newInitSetup(t)
	file := s.backedUp(t, 1)
	s.hold(t)
	before := checkTree(t, s.storage)
	got, out, log := execute(t, Deps{}, "repair", "--rewrite", "--chunks", "-c", file)
	checkOutput(t, out, log)
	if got != model.ExitStorage || out != "" {
		t.Fatalf("repair = %d, want busy and no stdout: %s", got, log)
	}
	matchRecords(t, storageRecords(log), []string{resolvedOne,
		`level=INFO msg=command command=repair .+ resurrect=false rewrite=true`,
		s.busyRecord(t)})
	if !maps.Equal(before, checkTree(t, s.storage)) {
		t.Error("busy repair changed the storage")
	}
}

func Test_handle_checkJSON(t *testing.T) {
	s := newInitSetup(t)
	file := s.backedUp(t, 2)
	type args struct {
		flags []string
	}
	tests := []struct {
		name string
		args args
		want int
		all  bool
		revs string
	}{
		{"selection", args{[]string{"check", "--revision=2", "--revision=1-2"}},
			0, false, "[1,2]"},
		{"statistics", args{[]string{"check", "--stats"}}, 0, true, "[]"},
		{"table", args{[]string{"check", "--tabular"}}, 0, true, "[]"},
		{"both", args{[]string{"check", "--stats", "--tabular"}}, 0, true, "[]"},
		{"all", args{[]string{"check", "--all", "--revision=1"}}, 0, true, "[1]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := checkTree(t, s.storage)
			flags := []string{"--log-format=json", "-c", file}
			argv := slices.Concat(tt.args.flags, flags)
			got, out, log := execute(t, Deps{}, argv...)
			if got != tt.want || out != "" {
				t.Fatalf("exit %v, want %v and no stdout: %s", got, tt.want, log)
			}
			if !maps.Equal(before, checkTree(t, s.storage)) {
				t.Error("check changed the storage")
			}
			var command, completed, stats, table bool
			for line := range strings.Lines(log) {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(line), &fields); err != nil {
					t.Fatal(err)
				}
				switch string(fields["msg"]) {
				case `"command"`:
					command = true
					id := `"init-main"`
					if tt.all {
						id = ""
					}
					if string(fields["revisions"]) != tt.revs ||
						string(fields["all"]) != strconv.FormatBool(tt.all) ||
						string(fields["snapshot_id"]) != id {
						t.Errorf("wrong selection: %s", line)
					}
				case `"duplicacy"`:
					if string(fields["id"]) != `"SNAPSHOT_CHECK"` ||
						string(fields["level"]) != `"INFO"` {
						continue
					}
					var text string
					if err := json.Unmarshal(fields["text"], &text); err != nil {
						t.Fatal(err)
					}
					stats = stats || strings.Contains(text,
						"Snapshot init-main at revision 1:")
					table = table || (strings.Contains(text, "snap") &&
						strings.Contains(text, "uniq") && strings.Contains(text, "\n") &&
						strings.Contains(text, "init-main"))
				case `"check completed"`:
					completed = true
					if bytes.Count([]byte(line), []byte(`"level":`)) != 1 ||
						string(fields["check_level"]) != `"presence"` {
						t.Errorf("wrong level: %s", line)
					}
				}
			}
			wantTable := slices.Contains(tt.args.flags, "--tabular")
			wantStats := !wantTable && slices.Contains(tt.args.flags, "--stats")
			if table != wantTable || stats != wantStats {
				t.Errorf("unexpected statistics: %s", log)
			}
			if !command || !completed {
				t.Errorf("missing command or check completed: %s", log)
			}
		})
	}
}
