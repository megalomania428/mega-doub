// cspell:ignore mariadb mbstream ibdata XBSTCK

package xtrabackup

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Lines of stderr of mariadb-backup about the files of tables.
const (
	copyLine = "[01] 2026-12-26 10:00:00 Copying ./"
	ariaLine = "[00] 2026-12-26 10:00:00 aria table file ./"
	// The only line about the locks of the builds before MariaDB 10.11.14.
	lockLine = "[00] 2026-12-26 10:00:00 Acquiring BACKUP LOCKS...\n"
	// The line of a build since then, with no-lock too.
	startedLine = "[00] 2026-12-26 10:00:00 Started BACKUP STAGE BLOCK_DDL\n"
	doneLine    = "[00] 2026-12-26 10:00:00 completed OK!\n"
)

// copied returns the line of the copy of the file into a directory.
func copied(file string) string {
	return copyLine + file + " to /var/tmp/x/" + file
}

// streamBlock returns a block of a stream of mariadb-backup without data: R with the new
// path to, D and E without it.
func streamBlock(kind byte, name, to string) []byte {
	b := append([]byte("XBSTCK01"), 0, kind)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(name)))
	b = append(b, name...)
	if kind == 'R' {
		b = binary.LittleEndian.AppendUint32(b, uint32(len(to)))
		b = append(b, to...)
	}
	return b
}

// tableDefinition returns the start of the definition of a table with the codes of its
// engine and of the engine of its partitions.
func tableDefinition(engine, partEngine byte) string {
	head := make([]byte, 64)
	copy(head, defMagic)
	head[defEngine], head[defPartEngine] = engine, partEngine
	return string(head)
}

func Test_errRenamed(t *testing.T) {
	type args struct {
		tables []string
	}
	tests := []struct {
		name string
		args args
		want string // text of the error, "" for nil
	}{
		{name: "none"},
		{name: "two tables", args: args{tables: []string{"d/a -> d/b", "d/c"}},
			want: "mariadb-backup: tables of Aria were renamed during the copy, which may " +
				"lack their rows: d/a -> d/b, d/c"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ""
			if err := errRenamed(tt.args.tables); err != nil {
				got = err.Error()
			}
			if got != tt.want {
				t.Errorf("errRenamed() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_ariaRenames_err(t *testing.T) {
	// step is a rename of the files .MAD and .MAI of a table or, without to, the path of a
	// block D.
	type step struct{ from, to string }
	// dropped returns the blocks D of a DROP of a table of the engine with the files.
	dropped := func(table string, exts ...string) (steps []step) {
		for _, ext := range exts {
			steps = append(steps, step{from: table + ext})
		}
		return steps
	}
	drop := func(table string) []step {
		return dropped(table, ariaData, ariaIndex, tableDef)
	}
	renamedAB := []step{{"d/a", "d/b"}}
	bad := []string{"d/a -> d/b"}
	tests := []struct {
		name  string
		steps []step
		exts  []string // extensions of the files, those of Aria by default
		want  []string // tables of the error
	}{
		{name: "nothing"},
		{name: "rename", steps: []step{{"d/a", "e/b"}}, want: []string{"d/a -> e/b"}},
		{name: "chain and back", steps: []step{{"d/a", "d/b"}, {"d/b", "d/a"}},
			want: []string{"d/a -> d/b -> d/a"}},
		{name: "swap", steps: []step{{"d/a", "d/t"}, {"d/b", "d/a"}, {"d/t", "d/b"}},
			want: []string{"d/a -> d/t -> d/b", "d/b -> d/a"}},
		{name: "rename and drop", steps: append(renamedAB[:1:1], drop("d/b")...)},
		{name: "drop of another table", steps: append(renamedAB[:1:1], drop("d/a")...),
			want: bad},
		{name: "rename and change to InnoDB", want: bad,
			steps: append(renamedAB[:1:1], dropped("d/b", ariaData, ariaIndex)...)},
		{name: "rename and drop of the database", steps: append(append(renamedAB[:1:1],
			drop("d/b")...), step{from: "d"})},
		{name: "rename, change to MyISAM and drop",
			steps: append(renamedAB[:1:1], dropped("d/b", ".MYD", ".MYI", tableDef)...)},
		{name: "MyISAM", steps: []step{{"d/a", "d/b"}}, exts: []string{".MYD", ".MYI"}},
		{name: "indexes only", steps: []step{{"d/a", "d/b"}}, exts: []string{ariaIndex},
			want: []string{"d/a -> d/b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exts := tt.exts
			if exts == nil {
				exts = []string{ariaData, ariaIndex}
			}
			a := ariaRenames{}
			for _, s := range tt.steps {
				if s.to == "" {
					a.remove(func(name string) bool {
						return name == s.from || strings.HasPrefix(name, s.from+"/")
					})
					continue
				}
				for _, ext := range exts {
					a.rename(s.from+ext, s.to+ext)
				}
			}
			if err := a.err(); !reflect.DeepEqual(err, errRenamed(tt.want)) {
				t.Errorf("ariaRenames.err() = %v, want %v", err, errRenamed(tt.want))
			}
		})
	}
}

func Test_tableCopies_check(t *testing.T) {
	const memory, myisam, innodb = 6, 9, 12 // codes of other engines
	aria := []string{"d/t.frm", "d/t.MAD", "d/t.MAI"}
	first := []string{ariaLine + "d/t.MAI is copied successfully.",
		ariaLine + "d/t.MAD is copied successfully.", copied("d/t.frm")}
	twice := []string{copied("d/t.frm"), copied("d/t.frm")}
	renamed := errRenamed([]string{"d/t"})
	tests := []struct {
		name  string
		files []string
		def   string // content of the definitions, that of Aria by default
		lines []string
		want  error
	}{
		{name: "empty copy"},
		{name: "no definitions", files: []string{"ibdata1"}},
		{name: "unchanged", files: aria, lines: first},
		{name: "renamed after the copy", files: aria, want: renamed,
			lines: append(twice[:2:2], ariaLine+"d/old.MAD is copied successfully.")},
		{name: "swapped", files: aria, lines: append(first[:3:3], copied("d/t.frm")),
			want: renamed},
		{name: "renamed before the copy with a trigger",
			files: []string{"d/t.frm", "d/t.TRG"}, lines: twice, want: renamed},
		{name: "rebuilt or created", files: aria,
			lines: append(first[:3:3], copied("d/t.MAD"), copied("d/t.frm"))},
		{name: "renamed with partitions", def: tableDefinition(enginePart, engineAria),
			files: []string{"d/t.frm", "d/t.par", "d/t#P#p0.MAD", "d/t#P#p0.MAI"},
			lines: twice},
		{name: "renamed before the copy, then partitioned",
			def:   tableDefinition(enginePart, engineAria),
			files: []string{"d/t.frm", "d/t.par"}, lines: twice, want: renamed},
		{name: "renamed after the copy, then partitioned", files: aria,
			def: tableDefinition(enginePart, engineAria), lines: twice, want: renamed},
		{name: "partitions of InnoDB in the system tablespace",
			def:   tableDefinition(enginePart, innodb),
			files: []string{"d/t.frm", "d/t.par"}, lines: twice},
		{name: "renamed and changed to MEMORY", def: tableDefinition(memory, 0),
			files: []string{"d/t.frm"}, lines: twice},
		{name: "renamed after the copy, then changed to MyISAM",
			def:   tableDefinition(myisam, 0),
			files: append(aria[:3:3], "d/t.MYD", "d/t.MYI"), lines: twice},
		{name: "view", def: "TYPE=VIEW\n" + strings.Repeat("query=select 1\n", 8),
			files: []string{"d/t.frm"}, lines: twice},
		{name: "short definition", def: defMagic, files: []string{"d/t.frm"}, lines: twice},
		{name: "text before the line and an encoded name",
			files: []string{"d/a@002eb.frm", "d/a@002eb.MAD"},
			lines: []string{"mariadb-backup: " + copied("d/a@002eb.frm"),
				copied("d/a@002eb.frm")},
			want: errRenamed([]string{"d/a@002eb"})},
		{name: "renamed after a rebuild", files: aria, want: renamed,
			lines: append(first[:3:3], copied("d/t.MAD"), copied("d/t.frm"),
				copied("d/t.frm"))},
		// A creation after a rename and a rename after the copy of a table that had
		// partitions print the same.
		{name: "renamed, dropped and created", files: aria, want: renamed,
			lines: append(first[:3:3], copied("d/t.frm"), copied("d/t.MAD"),
				copied("d/t.frm"))},
		{name: "partitioning removed", files: aria,
			lines: append(first[:3:3], copied("d/t.frm"), copied("d/t.MAI"),
				copied("d/t.MAD"))},
		{name: "renamed, dropped, partitioned, partitioning removed", files: aria,
			lines: append(first[:3:3], copied("d/t.frm"), copied("d/t.frm"),
				copied("d/t.MAD"))},
		// CREATE b, RENAME b TO c, RENAME a TO b.
		{name: "created, renamed away and replaced by a rename",
			files: []string{"d/b.frm", "d/b.MAD", "d/c.frm", "d/c.MAD"},
			lines: []string{copied("d/c.frm"), copied("d/b.frm"), copied("d/b.MAD"),
				copied("d/b.MAI"), copied("d/b.frm"), copied("d/c.frm"), copied("d/b.frm")},
			want: errRenamed([]string{"d/b", "d/c"})},
		{name: "two files in a line", files: aria,
			lines: []string{copied("d/t.frm") + copied("d/t.frm")}, want: renamed},
		{name: "output of another form", files: aria,
			lines: []string{"[01] Copied d/t.frm"}, want: errNoCopyLines},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def := tt.def
			if def == "" {
				def = tableDefinition(engineAria, 0)
			}
			root := t.TempDir()
			for _, name := range tt.files {
				file, content := filepath.Join(root, name), ""
				if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
					t.Fatal(err)
				}
				if strings.HasSuffix(name, tableDef) {
					content = def
				}
				if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			c := newOutput(func(string) {})
			for _, line := range tt.lines {
				c.line(line)
			}
			if err := c.copies.check(root); !reflect.DeepEqual(err, tt.want) {
				t.Errorf("tableCopies.check() = %v, want %v", err, tt.want)
			}
		})
	}
}

// streamEnd returns the end block of a file without data, after a block P of another
// file with no data when written is true.
func streamEnd(written bool) (b []byte) {
	if written {
		// The length, the offset and the checksum of no data are zeros.
		b = append(streamBlock('P', "d/x", ""), make([]byte, 20)...)
		b = append(b, streamBlock('E', "d/x", "")...)
	}
	return append(b, streamBlock('E', "d/y", "")...)
}

// TestSource_Run_mariadbDDL runs mariadb-backup in every form of the copy with DDL during
// it: a failed run leaves the previous artifacts. A drop after a rename is an error only
// of a stream that mbstream -x rejects.
func TestSource_Run_mariadbDDL(t *testing.T) {
	requireTarget(t)
	renamed := []byte{}
	for _, ext := range []string{ariaData, ariaIndex} {
		// The stream has no file of the table: the rename came before its copy.
		renamed = append(renamed, streamBlock('R', "d/a"+ext, "d/b"+ext)...)
	}
	dropped := append([]byte{}, renamed...)
	for _, ext := range []string{ariaData, ariaIndex, tableDef} {
		dropped = append(dropped, streamBlock('D', "d/b"+ext, "")...)
	}
	followed := append(append([]byte{}, dropped...), streamEnd(true)...)
	dropped = append(dropped, streamEnd(false)...)
	ended := append(append([]byte{}, renamed...), streamEnd(false)...)
	unreadable := (&staleEnd{"d/a.MAI", "d/b.MAI"}).err()
	// The definition starts as that of a table of Aria, see tableDefinition.
	const files = `mkdir "$d/d" && : > "$d/d/b.MAD" && ` +
		`printf '\376\001\012\052%058d' 0 > "$d/d/b.frm"`
	frm := copied("d/b.frm") + "\n"
	chain := errRenamed([]string{"d/a -> d/b"})
	tests := []struct {
		name   string
		c      Config
		blocks []byte // more blocks of the stream
		tail   string // shell commands of --backup of target_dir
		stderr string
		want   error
	}{
		{name: "stream renamed", blocks: renamed, stderr: lockLine + doneLine, want: chain},
		{name: "stream renamed and ended", blocks: ended, stderr: lockLine + doneLine,
			want: chain},
		{name: "stream renamed and dropped", blocks: dropped, stderr: lockLine + doneLine,
			want: unreadable},
		{name: "stream renamed, dropped and followed by data", blocks: followed,
			stderr: lockLine + doneLine},
		{name: "stream unreadable without locks", blocks: dropped,
			stderr: startedLine + doneLine, want: errNoLocks},
		{name: "stream of an old build", stderr: lockLine + doneLine},
		{name: "stream without locks", stderr: startedLine + doneLine, want: errNoLocks},
		{name: "unpack renamed", c: Config{Unpack: ptr(true)}, blocks: renamed,
			stderr: lockLine + doneLine, want: chain},
		{name: "unpack renamed and dropped", c: Config{Unpack: ptr(true)}, blocks: dropped,
			stderr: lockLine + doneLine},
		{name: "target_dir renamed", c: Config{Mode: ptr(ModeTargetDir)}, tail: files,
			stderr: lockLine + frm + frm + doneLine, want: errRenamed([]string{"d/b"})},
		{name: "target_dir prepared", c: Config{Mode: ptr(ModeTargetDir),
			Prepare: ptr(true)}, tail: files, stderr: lockLine + frm + frm + doneLine,
			want: errRenamed([]string{"d/b"})},
		{name: "target_dir of an old build", c: Config{Mode: ptr(ModeTargetDir)}, tail: files,
			stderr: lockLine + frm + doneLine},
		{name: "target_dir without lines of files", c: Config{Mode: ptr(ModeTargetDir)},
			tail: files, stderr: lockLine + doneLine, want: errNoCopyLines},
		{name: "target_dir without locks", c: Config{Mode: ptr(ModeTargetDir)},
			tail: files, stderr: startedLine + frm + doneLine, want: errNoLocks},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t, TypeMariaDB)
			f.stream, f.stderr = append(f.stream, tt.blocks...), tt.stderr
			remote, dst := t.TempDir(), previousCopy(t)
			var err error
			if tt.c.Mode != nil {
				p := newSteps(f)
				p.backupTail = tt.tail
				_, err = runTarget(context.Background(), t, tt.c, f, p, remote, dst)
			} else {
				_, err = runWith(context.Background(), t, tt.c, f, dst)
			}
			if tt.want == nil {
				if err != nil {
					t.Fatalf("Source.Run() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want.Error()) {
				t.Fatalf("Source.Run() error = %v, want %v", err, tt.want)
			}
			if got := readFile(t, filepath.Join(dst, dirName, "stale")); got != "old\n" {
				t.Errorf("previous backup/stale = %q, want it intact", got)
			}
			want := []string{dirName, dirName + "." + streamMySQL}
			if names := entries(t, dst); !reflect.DeepEqual(names, want) {
				t.Errorf("dst holds %q, want %q", names, want)
			}
			if names := entries(t, remote); len(names) != 0 {
				t.Errorf("remote_tmp holds %q, want nothing", names)
			}
		})
	}
}
