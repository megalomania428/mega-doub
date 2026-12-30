//go:build integration && linux

package integration

// cspell:ignore Aria mariadb mbstream processlist xtrabackup

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/source/xtrabackup"
)

const (
	// mysqlAria is the database of the tables of Aria that are renamed during a copy.
	mysqlAria = "it_aria"
	// mysqlAriaBallast is the database of a table of InnoDB that the program copies
	// before the tables of Aria: they are renamed meanwhile.
	mysqlAriaBallast = "it_ballast"
	// mysqlAriaThrottle limits the pairs of a read and a write of the copy a second, so
	// that the ballast takes seconds.
	mysqlAriaThrottle = "--throttle=20"
	// mysqlAriaParts partitions a table of Aria.
	mysqlAriaParts = "PARTITION BY HASH (x) PARTITIONS 2"
)

// TestMysqlAria renames tables of Aria during a copy of every version of MariaDB with
// every form of the copy: the source fails with the names of the tables and the previous
// artifact stays. Copies without DDL and with a removal of partitioning succeed, and so
// does one with a rename and a drop, except in stream, which mbstream -x cannot unpack.
func TestMysqlAria(t *testing.T) {
	requireProgram(t, "rsync")
	s := newMysqlStand(t)
	bin := megaDoubBinary(t)
	for _, kind := range s.servers {
		if !kind.family.mariadb {
			continue
		}
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			a := mysqlAriaScenario{newMysqlPhysicalScenario(t, s.start(t, kind), nil, bin,
				"aria")}
			a.run(t)
		})
	}
}

// mysqlAriaScenario backs up MariaDB while its tables of Aria are renamed.
type mysqlAriaScenario struct {
	*mysqlPhysicalScenario
}

// mysqlAriaCase is DDL during a copy.
type mysqlAriaCase struct {
	name    string
	early   bool     // before the copy of the files of Aria, not after it
	changes []string // statements
	want    []string // names of the tables of the error, each from the first to the last
	// stale holds the renames of files, one of which the error of stream names.
	stale []string
}

// run makes a revision of all sources without DDL, then one of each source per case.
func (s mysqlAriaScenario) run(t *testing.T) {
	t.Helper()
	unpack := s.source(mysqlDumpsHere, "unpack", xtrabackup.ModeStream)
	unpack.unpack = true
	s.sources = []mysqlPhysicalSource{
		s.source(mysqlDumpsHere, "stream", xtrabackup.ModeStream), unpack,
		s.source(mysqlDumpsHere, "target-dir", xtrabackup.ModeTargetDir)}
	const db = mysqlAria + "."
	cases := []mysqlAriaCase{
		{name: "after", changes: []string{
			"RENAME TABLE " + db + "moved TO " + db + "renamed",
			"RENAME TABLE " + db + "a TO " + db + "t, " + db + "b TO " + db + "a, " + db +
				"t TO " + db + "b",
			"RENAME TABLE " + db + "gone TO " + db + "dropped", "DROP TABLE " + db + "dropped"},
			want: []string{"it_aria/a -> it_aria/t -> it_aria/b", "it_aria/b -> it_aria/a",
				"it_aria/moved -> it_aria/renamed"}},
		// The copy of a table that is created and dropped under the new name brings the
		// data of the renamed one, which the rename then replaces with the old copy.
		{name: "taken", changes: []string{
			"CREATE TABLE " + db + "taken LIKE " + db + "moved",
			"DROP TABLE " + db + "taken",
			"INSERT INTO " + db + "moved VALUES (4), (5)",
			"RENAME TABLE " + db + "moved TO " + db + "taken"},
			want: []string{"it_aria/moved -> it_aria/taken"}},
		// The same, but the replaced table had partitions: the copy of its files comes in
		// the order of the directory.
		{name: "taken-partitioned", changes: []string{
			"CREATE TABLE " + db + "taken (x INT PRIMARY KEY) ENGINE=Aria " + mysqlAriaParts,
			"DROP TABLE " + db + "taken",
			"INSERT INTO " + db + "moved VALUES (4), (5)",
			"RENAME TABLE " + db + "moved TO " + db + "taken"},
			want: []string{"it_aria/moved -> it_aria/taken"}},
		{name: "partitioning-removed", changes: []string{
			"ALTER TABLE " + db + "parted REMOVE PARTITIONING"}},
		{name: "dropped", changes: []string{
			"RENAME TABLE " + db + "gone TO " + db + "dropped",
			"DROP TABLE " + db + "dropped"},
			stale: []string{"it_aria/gone.MAD -> it_aria/dropped.MAD",
				"it_aria/gone.MAI -> it_aria/dropped.MAI"}},
		{name: "before", early: true, changes: []string{
			"RENAME TABLE " + db + "moved TO " + db + "renamed"},
			want: []string{"it_aria/moved -> it_aria/renamed"}},
	}
	s.seed(t)
	s.use(t, s.sources...)
	s.wait(t, s.start(t, "init"), 0)
	if !t.Run("unchanged", s.backupUnchanged) {
		return
	}
	for _, c := range cases {
		for _, src := range s.sources {
			t.Run(c.name+"/"+src.id, func(t *testing.T) { s.backupRenamed(t, src, c) })
		}
	}
}

// seed creates the tables anew.
func (s mysqlAriaScenario) seed(t *testing.T) {
	t.Helper()
	script := "DROP DATABASE IF EXISTS " + mysqlAria + ";\nCREATE DATABASE " + mysqlAria +
		";\nCREATE DATABASE IF NOT EXISTS " + mysqlPhysicalLock + ";\nCREATE TABLE IF NOT " +
		"EXISTS " + mysqlPhysicalLock + ".hold (x INT) ENGINE=MyISAM;\nUSE " + mysqlAria +
		";\n"
	for _, table := range []string{"a", "b", "gone", "kept", "moved"} {
		script += "CREATE TABLE " + table + " (x INT PRIMARY KEY) ENGINE=Aria;\n" +
			"INSERT INTO " + table + " VALUES (1), (2), (3);\n"
	}
	script += "CREATE TABLE parted (x INT PRIMARY KEY) ENGINE=Aria " + mysqlAriaParts +
		";\nINSERT INTO parted VALUES (1), (2), (3);\n"
	s.server.sql(t, "", script)
}

// backupUnchanged makes a revision of all sources without DDL. The output of target_dir
// has the lines that tell a renamed table.
func (s mysqlAriaScenario) backupUnchanged(t *testing.T) {
	recs, _ := s.backup(t, 0)
	for _, src := range s.sources {
		s.checkSource(t, recs, src)
		lines := []string{"Acquiring BACKUP LOCKS..."}
		if src.mode == xtrabackup.ModeTargetDir {
			lines = append(lines, "Copying ./"+mysqlAria+"/kept.frm to ",
				"aria table file ./"+mysqlAria+"/kept.MAD is copied successfully")
		}
		for _, line := range lines {
			if !mysqlOutputHas(recs, src, line) {
				t.Errorf("no line %q in the output of %s", line, src.id)
			}
		}
	}
}

// mysqlOutputHas reports whether a record mysql output of src has the text in its line.
func mysqlOutputHas(recs records, src mysqlPhysicalSource, text string) bool {
	return slices.ContainsFunc(recs.find("mysql output", src.match()),
		func(rec map[string]any) bool {
			line, _ := rec["line"].(string)
			return strings.Contains(line, text)
		})
}

// backupRenamed makes a revision of src with the DDL of c during the copy. With names in
// c.want the source fails with them, target_dir with the last ones only, and keeps the
// previous artifact, and so does stream with c.stale; else it completes.
func (s mysqlAriaScenario) backupRenamed(t *testing.T, src mysqlPhysicalSource,
	c mysqlAriaCase) {
	s.seed(t)
	if c.early {
		// The sequence gives the rows; the server drops the ballast after the case.
		s.server.sql(t, "", "CREATE DATABASE "+mysqlAriaBallast+";\nCREATE TABLE "+
			mysqlAriaBallast+".ballast (x INT PRIMARY KEY, y VARCHAR(8000)) "+
			"ENGINE=InnoDB CHARACTER SET latin1;\nINSERT INTO "+mysqlAriaBallast+
			".ballast SELECT seq, REPEAT('b', 8000) FROM "+mysqlAriaBallast+
			".seq_1_to_12000;\n")
		defer s.server.sql(t, "", "DROP DATABASE "+mysqlAriaBallast+";\n")
		src.args = []string{mysqlAriaThrottle}
	}
	s.use(t, src)
	dir := filepath.Join(s.copyDir, src.target, src.id)
	before := mongoDumpsSums(t, dir)
	ctx, cancel := context.WithTimeout(context.Background(), megaWaitTimeout)
	defer cancel()
	stale := src.mode == xtrabackup.ModeStream && !src.unpack && len(c.stale) > 0
	code := 0
	if len(c.want) > 0 || stale {
		code = 1
	}
	var recs records
	if c.early {
		run := s.startBackup(t)
		changed := s.changeEarly(ctx, t, src, c.changes)
		recs, _ = s.endBackup(t, run, code)
		must(t, changed)
		if !mysqlOutputHas(recs, src, "Error on aria table file open ./"+mysqlAria+
			"/moved.MAI") {
			t.Error("the program copied the table before its rename")
		}
	} else {
		hold, err := holdMysqlCopy(ctx, openMysql(t, s.server))
		must(t, err)
		run := s.startBackup(t)
		changed := hold.change(ctx, c.changes...)
		released := hold.release(ctx)
		recs, _ = s.endBackup(t, run, code)
		must(t, changed)
		must(t, released)
	}
	if left := dirNames(t, s.remoteTmp); len(left) > 0 {
		t.Errorf("remote_tmp holds %q after the backup, want nothing", left)
	}
	if code == 0 {
		s.checkSource(t, recs, src)
		return
	}
	diffSums(t, "previous artifact of "+src.id, mongoDumpsSums(t, dir), before)
	failed := recs.find("source failed", src.match())
	if len(failed) != 1 {
		t.Fatalf("records source failed: %v, want one", failed)
	}
	text, _ := failed[0]["error"].(string)
	if stale {
		if !slices.ContainsFunc(c.stale, func(rename string) bool {
			return strings.Contains(text, "mbstream -x cannot unpack the stream") &&
				strings.Contains(text, " "+rename+" ")
		}) {
			t.Errorf("error of %s = %q, want one of the renames %q", src.id, text, c.stale)
		}
		return
	}
	want := ": " + strings.Join(mysqlAriaNames(c.want, src.mode), ", ")
	if !strings.HasSuffix(text, want) {
		t.Errorf("error of %s = %q, want it to end with %q", src.id, text, want)
	}
}

// mysqlAriaNames returns the sorted names of the tables in the error of a source with
// the mode: target_dir knows only the last name of a table.
func mysqlAriaNames(tables []string, mode string) []string {
	names := slices.Clone(tables)
	if mode == xtrabackup.ModeTargetDir {
		for i, name := range names {
			names[i] = name[strings.LastIndex(name, " ")+1:]
		}
	}
	slices.Sort(names)
	return names
}

// changeEarly stops the program of src once it copies the ballast, runs the statements
// and lets the program go on: it has the list of the tables of Aria by then, but not
// their files.
func (s mysqlAriaScenario) changeEarly(ctx context.Context, t *testing.T,
	src mysqlPhysicalSource, statements []string) error {
	t.Helper()
	for deadline := time.Now().Add(mysqlPhysicalWait); ; time.Sleep(mysqlPhysicalPoll) {
		begun, err := s.ballastBegun(src)
		if err != nil {
			return err
		}
		if begun {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("no copy of the ballast in %s", mysqlPhysicalWait)
		}
	}
	stats, err := processes()
	if err != nil {
		return err
	}
	programs := matchProcesses(stats, func(args []string) bool {
		return filepath.Base(args[0]) == src.typ && slices.Contains(args, "--backup") &&
			slices.Contains(args, "--socket="+src.host)
	})
	if len(programs) != 1 {
		return fmt.Errorf("%d programs %s of %s, want 1", len(programs), src.typ, src.host)
	}
	defer func() { _ = syscall.Kill(programs[0].pid, syscall.SIGCONT) }()
	if err := freezeProcess(programs[0]); err != nil {
		return err
	}
	db := openMysql(t, s.server)
	for _, statement := range statements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

// ballastBegun reports whether the unfinished copy of src has the file of the ballast.
func (s mysqlAriaScenario) ballastBegun(src mysqlPhysicalSource) (bool, error) {
	const file = mysqlAriaBallast + "/ballast.ibd"
	if src.mode == xtrabackup.ModeTargetDir {
		found, err := filepath.Glob(filepath.Join(s.remoteTmp, "*", file))
		return len(found) > 0, err
	}
	path, _ := s.artifact(src)
	part := filepath.Join(s.copyDir, path) + ".part"
	if src.unpack {
		_, err := os.Stat(filepath.Join(part, file))
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	}
	data, err := os.ReadFile(part)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	// The redo log that the program copies first names the file too: only the header of
	// its chunk, with the length of the path before it, tells that its copy began.
	chunk := binary.LittleEndian.AppendUint32(nil, uint32(len(file)))
	return bytes.Contains(data, append(chunk, file...)), err
}

func Test_mysqlAriaNames(t *testing.T) {
	type args struct {
		tables []string
		mode   string
	}
	tables := []string{"d/a -> d/t -> d/z", "d/b -> d/a"}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{name: "none", args: args{mode: xtrabackup.ModeStream}},
		{name: "stream", args: args{tables: tables, mode: xtrabackup.ModeStream},
			want: tables},
		{name: "target_dir", args: args{tables: tables, mode: xtrabackup.ModeTargetDir},
			want: []string{"d/a", "d/z"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mysqlAriaNames(tt.args.tables, tt.args.mode)
			if !slices.Equal(got, tt.want) {
				t.Errorf("mysqlAriaNames() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_mysqlOutputHas(t *testing.T) {
	type args struct {
		recs records
		src  mysqlPhysicalSource
		text string
	}
	recs := parseRecords([]byte(`{"msg":"mysql output","target":"here","source":"a",` +
		`"line":"Copying ./d/t.frm to /x"}` + "\n"))
	a := mysqlPhysicalSource{target: "here", id: "a"}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{name: "no records", args: args{src: a, text: "Copying"}},
		{name: "part of the line", args: args{recs: recs, src: a, text: "d/t.frm to "},
			want: true},
		{name: "other text", args: args{recs: recs, src: a, text: "d/t.MAD"}},
		{name: "other source", args: args{recs: recs, src: mysqlPhysicalSource{
			target: "here", id: "b"}, text: "Copying"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mysqlOutputHas(tt.args.recs, tt.args.src, tt.args.text)
			if got != tt.want {
				t.Errorf("mysqlOutputHas() = %t, want %t", got, tt.want)
			}
		})
	}
}
