//go:build integration && linux

package integration

// cspell:ignore Aria mariadb mbstream processlist xtrabackup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/executable"
	"github.com/megalomania428/mega-doub/pkg/source/xtrabackup"
)

const (
	// mysqlAria is the database of the tables of Aria that are renamed during a copy.
	mysqlAria = "it_aria"
	// mysqlAriaParts partitions a table of Aria.
	mysqlAriaParts = "PARTITION BY HASH (x) PARTITIONS 2"
	// mysqlAriaLocked is the state of a session that waits for the lock of a table.
	mysqlAriaLocked = "Waiting for table metadata lock"
)

// mysqlLogTables names the tables whose files end first after the blocks of DDL, in an
// order that depends on the file system. An empty file has no data, and mbstream -x fails
// when such a file comes first after a rename.
var mysqlLogTables = []string{"general_log", "slow_log"}

// TestMysqlAria renames tables of Aria during a copy of every version of MariaDB with
// every form of the copy. A source that fails names the tables and keeps the previous
// artifact.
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
	changes []string // statements, a single one for early
	want    []string // names of the tables of the error, each from the first to the last
	// stale holds the renames of files, one of which the error of stream names.
	stale []string
	// logs prepares the log tables of the server for the copy of stream.
	logs func(s mysqlAriaScenario, t *testing.T)
	only string // ID of the only source of the case, "" for all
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
	drop := []string{"RENAME TABLE " + db + "gone TO " + db + "dropped",
		"DROP TABLE " + db + "dropped"}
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
		{name: "dropped", changes: drop, logs: mysqlAriaScenario.emptyLogStates,
			stale: []string{"it_aria/gone.MAD -> it_aria/dropped.MAD",
				"it_aria/gone.MAI -> it_aria/dropped.MAI"}},
		{name: "dropped-logged", changes: drop, logs: mysqlAriaScenario.fillLogTables,
			only: "stream"},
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
			if c.only != "" && c.only != src.id {
				continue
			}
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

// backupRenamed makes a revision of src with the DDL of c during the copy. The outcome
// depends on c.want, c.stale, the mode of src and unpack. A verdict of stream without
// names in c.want is checked against mbstream -x.
func (s mysqlAriaScenario) backupRenamed(t *testing.T, src mysqlPhysicalSource,
	c mysqlAriaCase) {
	s.seed(t)
	raw := src.mode == xtrabackup.ModeStream && !src.unpack
	stale := raw && len(c.stale) > 0
	code := 0
	if len(c.want) > 0 || stale {
		code = 1
	}
	if raw && len(c.want) == 0 {
		var stream string
		src.bin, stream = s.captureStream(t, src.typ)
		// Deferred, since a wrong exit code of mega-doub stops the test.
		defer func() { s.checkUnpack(t, src, stream, code) }()
	}
	s.use(t, src)
	dir := filepath.Join(s.copyDir, src.target, src.id)
	before := mongoDumpsSums(t, dir)
	ctx, cancel := context.WithTimeout(context.Background(), megaWaitTimeout)
	defer cancel()
	if raw && c.logs != nil {
		c.logs(s, t)
	}
	var recs records
	if c.early {
		run, err := s.renameEarly(ctx, t, c.changes[0])
		if err != nil {
			t.Errorf("rename before the copy of the table: %v", err)
		}
		if run == nil {
			return
		}
		recs, _ = s.endBackup(t, run, code)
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

// renameEarly renames moved to renamed once the program has found the files of moved and
// returns the backup, nil if not begun. BACKUP LOCK of renamed holds the RENAME that has
// locked moved: the server locks in name order.
func (s mysqlAriaScenario) renameEarly(ctx context.Context, t *testing.T,
	statement string) (*megaRun, error) {
	t.Helper()
	db := openMysql(t, s.server)
	hold, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	// A failed start of mega-doub stops the test here: the end of the session, which needs
	// both calls in this order, releases the lock.
	defer func() {
		_ = hold.Close()
		_ = db.Close()
	}()
	_, err = hold.ExecContext(ctx, "BACKUP LOCK "+mysqlAria+".renamed")
	if err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() {
		_, err := db.ExecContext(ctx, statement)
		done <- err
	}()
	var run *megaRun
	err = awaitMysqlSession(ctx, hold, statement, mysqlAriaLocked)
	if err == nil {
		run = s.startBackup(t)
		// The program waits for the lock of moved before it opens the files.
		err = awaitMysqlSession(ctx, hold, "BACKUP LOCK %moved%", mysqlAriaLocked)
	}
	if _, unlock := hold.ExecContext(ctx, "BACKUP UNLOCK"); unlock != nil {
		// The rename waits for the end of the session then.
		err = errors.Join(err, unlock, hold.Close(), db.Close())
	}
	return run, errors.Join(err, <-done)
}

// captureStream returns a bin_dir with the wrappers of the server in which the program
// also writes its stream into the returned file.
func (s mysqlAriaScenario) captureStream(t *testing.T, program string) (bin,
	stream string) {
	t.Helper()
	bash, tee := requireProgram(t, "bash"), requireProgram(t, "tee")
	bin, stream = t.TempDir(), filepath.Join(t.TempDir(), "stream")
	for _, name := range dirNames(t, s.server.bin) {
		if name != program {
			must(t, os.Symlink(filepath.Join(s.server.bin, name), filepath.Join(bin, name)))
		}
	}
	// tee outlives the signals of a cancellation, which the program may still answer.
	script := "#!" + bash + "\nfor arg in \"$@\"; do\n" +
		"\tif [[ $arg == --stream=* ]]; then\n" +
		"\t\texec > >(trap '' HUP INT TERM; exec " + shellQuote(tee) + " -- " +
		shellQuote(stream) + ")\n\t\tbreak\n\tfi\ndone\nexec " +
		shellQuote(filepath.Join(s.server.bin, program)) + " \"$@\"\n"
	must(t, executable.Write(filepath.Join(bin, program), script))
	return bin, stream
}

// checkUnpack wants mbstream -x to exit with code on the captured stream, which is also
// the artifact of src for code 0. A failed test logs the deciding blocks.
func (s mysqlAriaScenario) checkUnpack(t *testing.T, src mysqlPhysicalSource,
	stream string, code int) {
	t.Helper()
	data, err := os.ReadFile(stream)
	if err != nil {
		t.Errorf("captured stream: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	cmd := s.server.clientCmd(ctx, "mbstream", "-x", "-C", t.TempDir())
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stderr = bytes.NewReader(data), &stderr
	err = cmd.Run()
	if got := exitCode(err); got != code {
		t.Errorf("mbstream -x exited with %d, want %d: %v", got, code, err)
	}
	// Only this error shows the case under test: a file without data after a rename makes
	// mbstream -x check the sum of the previous block.
	if code != 0 && !strings.Contains(stderr.String(), "invalid checksum") {
		t.Error("mbstream -x did not fail on a checksum")
	}
	if code == 0 {
		path, _ := s.artifact(src)
		kept, keptErr := os.ReadFile(filepath.Join(s.copyDir, path))
		if keptErr != nil || !bytes.Equal(kept, data) {
			t.Errorf("the artifact is not the stream of the program (%v)", keptErr)
		}
	}
	if t.Failed() {
		blocks, tailErr := mysqlStreamTail(bytes.NewReader(data))
		t.Logf("mbstream -x exited with %d: %s\nblocks from the last rename (%v):\n%s",
			exitCode(err), s.server.redact(strings.TrimSpace(stderr.String())), tailErr,
			strings.Join(blocks, "\n"))
	}
}

// mysqlStreamTail returns the blocks of a stream of mariadb-backup from the last rename:
// "R <path> <new path>", then "<type> <path> <length of the data>".
func mysqlStreamTail(stream io.Reader) ([]string, error) {
	var tail []string
	err := walkMysqlStream(stream, func(b mysqlBlock) {
		switch {
		case b.kind == 'R':
			tail = []string{"R " + b.path + " " + b.to}
		case tail != nil:
			tail = append(tail, fmt.Sprintf("%c %s %d", b.kind, b.path, b.length))
		}
	})
	return tail, err
}

// emptyLogStates empties the .CSM files of the log tables until the end of the test: the
// .CSV files are empty too, so whichever file ends first has no data.
func (s mysqlAriaScenario) emptyLogStates(t *testing.T) {
	t.Helper()
	s.server.sql(t, "", "FLUSH TABLES;\n")
	states := map[string][]byte{}
	for _, table := range mysqlLogTables {
		path := filepath.Join(s.server.data, "mysql", table+".CSM")
		data, err := os.ReadFile(path)
		must(t, err)
		states[path] = data
	}
	t.Cleanup(func() { s.restoreLogStates(t, states) })
	for path := range states {
		must(t, os.Truncate(path, 0))
	}
}

// restoreLogStates writes the files of emptyLogStates back. The server repairs an empty
// file when it opens the table, which leaves the order of the blocks to the file system.
func (s mysqlAriaScenario) restoreLogStates(t *testing.T, states map[string][]byte) {
	t.Helper()
	for path := range states {
		if info, err := os.Stat(path); err != nil {
			t.Error(err)
		} else if info.Size() > 0 {
			t.Errorf("%s is not empty after the copy: the server has opened the log table, "+
				"so the test did not decide whether mbstream -x can unpack the stream", path)
		}
	}
	s.server.sql(t, "", "FLUSH TABLES;\n")
	for path, data := range states {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Error(err)
		}
	}
	s.server.sql(t, "", "FLUSH TABLES;\n")
	for _, table := range mysqlLogTables {
		want := "mysql." + table + "\tcheck\tstatus\tOK"
		if got := s.server.sql(t, "", "CHECK TABLE mysql."+table+";\n"); got != want {
			t.Errorf("CHECK TABLE of the restored %s = %q, want %q", table, got, want)
		}
	}
}

// fillLogTables logs statements into the log tables: every file of them has data then,
// so whichever ends first, mbstream -x can unpack the stream.
func (s mysqlAriaScenario) fillLogTables(t *testing.T) {
	t.Helper()
	names := []string{"general_log", "slow_query_log", "long_query_time", "log_output"}
	values := strings.Split(s.server.sql(t, "", "SELECT @@GLOBAL."+
		strings.Join(names, ", @@GLOBAL.")+";\n"), "\t")
	if len(values) != len(names) {
		t.Fatalf("values of %q = %q", names, values)
	}
	restore := func() {
		script := ""
		for i, name := range names {
			value := values[i]
			if name == "log_output" {
				value = mysqlString(value)
			}
			script += "SET GLOBAL " + name + " = " + value + ";\n"
		}
		s.server.sql(t, "", script)
	}
	t.Cleanup(restore)
	s.server.sql(t, "", "SET GLOBAL log_output = 'TABLE';\n"+
		"SET GLOBAL long_query_time = 0;\nSET GLOBAL general_log = 1;\n"+
		"SET GLOBAL slow_query_log = 1;\n")
	// Only a new session has the new long_query_time.
	s.server.sql(t, "", "SELECT SLEEP(0.1);\n")
	restore()
	for _, table := range mysqlLogTables {
		if s.server.sql(t, "", "SELECT COUNT(*) FROM mysql."+table+";\n") == "0" {
			t.Fatalf("no rows in mysql.%s", table)
		}
	}
	s.server.sql(t, "", "FLUSH TABLES;\n")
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

func Test_mysqlStreamTail(t *testing.T) {
	type args struct {
		stream io.Reader
	}
	data := mysqlTestBlock(0, 'P', "a", uint64(3), uint64(0), uint32(7), "XBS")
	end := mysqlTestBlock(0, 'E', "a")
	rename := mysqlTestBlock(0, 'R', "a", uint32(1), "b")
	remove := mysqlTestBlock(0, 'D', "b")
	tests := []struct {
		name    string
		args    args
		want    []string
		wantErr bool
	}{
		{name: "no rename", args: args{stream: bytes.NewReader(slices.Concat(data, end))}},
		{name: "last rename", args: args{stream: bytes.NewReader(slices.Concat(data, end,
			rename, end, rename, remove, data, end))},
			want: []string{"R a b", "D b 0", "P a 3", "E a 0"}},
		{name: "cut after the rename", args: args{stream: bytes.NewReader(slices.Concat(
			rename, data[:36]))}, want: []string{"R a b"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := mysqlStreamTail(tt.args.stream)
			if (err != nil) != tt.wantErr {
				t.Fatalf("mysqlStreamTail() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("mysqlStreamTail() = %q, want %q", got, tt.want)
			}
		})
	}
}
