//go:build integration && linux

package integration

// cspell:ignore keygen mariadb mbstream sshd xbstream xtrabackup XBSTCK

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/source/xtrabackup"
)

// TestMysqlPhysical copies a server of every version with every form of the copy while
// rows are written and starts a server on each restored copy. MariaDB is also copied
// during a rename and a drop of tables.
func TestMysqlPhysical(t *testing.T) {
	requireProgram(t, "rsync")
	s := newMysqlStand(t)
	bin := megaDoubBinary(t)
	sshd := startSSHD(t, sshdProgram(t), requireProgram(t, "ssh-keygen"))
	setSSHTemp(t, sshd)
	for _, kind := range s.servers {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			requirePhysical(t, kind)
			newMysqlPhysicalScenario(t, s.start(t, kind), sshd, bin, "physical").run(t)
		})
	}
}

// mysqlPhysicalScenario backs up a server with the sources of the physical copies and
// starts servers on the copies of the restored revisions.
type mysqlPhysicalScenario struct {
	*mysqlScenario
	server    *mysqlServer
	sshd      *sshServer
	remoteTmp string // remote_tmp of the sources of target_dir
	sources   []mysqlPhysicalSource
	least     map[string]int64 // least rows of the writer in the copy of each source
	restored  string           // the restored revision 1
}

// newMysqlPhysicalScenario returns the scenario name of m without a configuration.
func newMysqlPhysicalScenario(t *testing.T, m *mysqlServer, sshd *sshServer, bin,
	name string) *mysqlPhysicalScenario {
	t.Helper()
	base := newMysqlScenario(t, name+"-"+m.key(), bin,
		[]string{mysqlPhysicalPasswordVar + "=" + m.password},
		[]string{m.rootPassword, m.password})
	base.global = mysqlPhysicalGlobal
	return &mysqlPhysicalScenario{mysqlScenario: base, server: m, sshd: sshd,
		remoteTmp: t.TempDir()}
}

// source returns the source id of target with the mode; target_dir is prepared.
func (s *mysqlPhysicalScenario) source(target, id, mode string) mysqlPhysicalSource {
	src := mysqlPhysicalSource{target: target, id: id, typ: physicalType(s.server.mysqlKind),
		bin: s.server.bin, host: s.server.socket, port: mysqlClosedPort, mode: mode}
	if mode == xtrabackup.ModeTargetDir {
		src.prepare, src.remoteTmp = true, s.remoteTmp
	}
	return src
}

// use writes the configuration with the sources.
func (s *mysqlPhysicalScenario) use(t *testing.T, sources ...mysqlPhysicalSource) {
	t.Helper()
	s.configure(t, mysqlPhysicalTargets(s.sshd, sources...))
}

// artifact returns the path of the artifact of src relative to the copy directory and
// its kind in the reports of verify.
func (s *mysqlPhysicalScenario) artifact(src mysqlPhysicalSource) (string, string) {
	name, kind := "backup", "mysql-backup"
	if src.mode == xtrabackup.ModeStream && !src.unpack {
		name = physicalFile(s.server.mysqlKind)
		kind = "mysql-" + strings.TrimPrefix(name, "backup.")
	}
	return filepath.Join(src.target, src.id, name), kind
}

// run runs the steps of the scenario in order, each a subtest; a failed step ends the
// scenario.
func (s *mysqlPhysicalScenario) run(t *testing.T) {
	t.Helper()
	s.server.createDatabase(t, mysqlPhysicalStatic, 2, 1500)
	unpack := s.source(mysqlDumpsLoop, "unpack", xtrabackup.ModeStream)
	unpack.unpack = true
	s.sources = []mysqlPhysicalSource{
		s.source(mysqlDumpsHere, "stream", xtrabackup.ModeStream), unpack,
		s.source(mysqlDumpsLoop, "target-dir", xtrabackup.ModeTargetDir)}
	s.use(t, s.sources...)
	dir := t.TempDir()
	type step struct {
		name string
		run  func(t *testing.T)
	}
	steps := []step{
		{name: "init", run: func(t *testing.T) { s.wait(t, s.start(t, "init"), 0) }},
		{name: "r1/backup", run: s.backupLoaded},
		{name: "r1/verify", run: func(t *testing.T) { s.verifySources(t, 1, s.sources...) }},
		{name: "r1/restore", run: func(t *testing.T) { s.restored = s.restoreIn(t, dir, 1) }},
	}
	for _, src := range s.sources {
		steps = append(steps, step{name: "r1/" + src.id,
			run: func(t *testing.T) { s.checkLoaded(t, src) }})
	}
	if s.server.family.mariadb {
		steps = append(steps, step{name: "ddl", run: s.changeDuringBackup})
	}
	steps = append(steps, step{name: "damaged", run: s.verifyStream})
	for _, st := range steps {
		if !t.Run(st.name, st.run) {
			return
		}
	}
}

// verifySources verifies the revision, whose artifacts are those of the sources.
func (s *mysqlPhysicalScenario) verifySources(t *testing.T, rev int,
	sources ...mysqlPhysicalSource) {
	t.Helper()
	want := map[string]string{}
	for _, src := range sources {
		path, kind := s.artifact(src)
		want[path] = kind + " ok"
	}
	s.verifyWhole(t, rev, want)
}

// checkSource checks that the source has completed without a warning and that its
// directory holds the artifact only.
func (s *mysqlPhysicalScenario) checkSource(t *testing.T, recs records,
	src mysqlPhysicalSource) {
	t.Helper()
	wantRecord(t, recs, "source completed", src.match())
	if found := recs.find("source warning", src.match()); len(found) > 0 {
		t.Errorf("warnings of %s: %v", src.id, found)
	}
	path, _ := s.artifact(src)
	dir := filepath.Join(s.copyDir, filepath.Dir(path))
	if got := dirNames(t, dir); !slices.Equal(got, []string{filepath.Base(path)}) {
		t.Errorf("files of %s = %q, want %s only", dir, got, filepath.Base(path))
	}
}

// backupLoaded makes revision 1 while the writer inserts rows, wants a row inside each
// copy and nothing left of target_dir on the target.
func (s *mysqlPhysicalScenario) backupLoaded(t *testing.T) {
	w := startMysqlWriter(t, s.server)
	select {
	case <-w.first:
	case <-w.done:
	case <-time.After(mysqlPhysicalFirstRow):
	}
	atBackup := w.count()
	if atBackup == 0 {
		_, err := w.stop()
		t.Fatalf("the writer confirmed no row in %s: %v", mysqlPhysicalFirstRow, err)
	}
	recs, rev := s.backup(t, 0)
	rows, err := w.stop()
	if err != nil {
		t.Errorf("writer: %v", err)
	}
	if rev != 1 {
		t.Fatalf("backup created the revision %d, want 1", rev)
	}
	s.least = map[string]int64{}
	for _, src := range s.sources {
		s.checkSource(t, recs, src)
		start, end, err := mysqlCopyWindow(recs.find("mysql output", src.match()))
		if err != nil {
			t.Errorf("copy of %s: %v", src.id, err)
		} else if writesInside(rows, start, end) == 0 {
			t.Errorf("no row of %d was written during the copy of %s from %s to %s",
				len(rows), src.id, start, end)
		}
		s.least[src.id] = leastRows(rows, start, atBackup)
		if src.mode == xtrabackup.ModeTargetDir {
			wantRecord(t, recs, "target directory created", src.match())
			wantRecord(t, recs, "target directory removed", src.match())
		}
	}
	if left := dirNames(t, s.remoteTmp); len(left) > 0 {
		t.Errorf("remote_tmp holds %q after the backup, want nothing", left)
	}
}

// runTool runs a program of the physical copies of the server with the standard input
// stdin, nil for none.
func (s *mysqlPhysicalScenario) runTool(t *testing.T, stdin io.Reader, program string,
	args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	cmd := s.server.clientCmd(ctx, program, args...)
	cmd.Stdin = stdin
	runMysqlProgram(t, s.server, program+" "+strings.Join(args, " "), cmd)
}

// unpackCopy returns the directory of the copy of src in the restored tree root, a
// stream unpacked by the program of the family into a new directory of the test.
func (s *mysqlPhysicalScenario) unpackCopy(t *testing.T, root string,
	src mysqlPhysicalSource) string {
	t.Helper()
	path, _ := s.artifact(src)
	path = filepath.Join(root, path)
	if src.unpack || src.mode == xtrabackup.ModeTargetDir {
		return path
	}
	file, err := os.Open(path)
	must(t, err)
	defer func() { _ = file.Close() }()
	dir := t.TempDir()
	s.runTool(t, file, strings.TrimPrefix(filepath.Base(path), "backup."), "-x", "-C", dir)
	return dir
}

// startOn prepares the copy of src in dir unless mega-doub has done it, starts a server
// on it and calls check with the server. Then the server and dir go away: the copies of
// all versions together take gigabytes.
func (s *mysqlPhysicalScenario) startOn(t *testing.T, dir string, src mysqlPhysicalSource,
	check func(m *mysqlServer)) {
	t.Helper()
	if !src.prepare {
		s.runTool(t, nil, src.typ, "--prepare", "--target-dir="+dir)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	}()
	m := s.server.startCopy(t, dir)
	defer m.remove(t)
	check(m)
}

// checkLoaded starts a server on the copy of src in revision 1. It has every row of the
// unchanged database and, of the writer's rows, an unbroken beginning with at least those
// confirmed before the copy's window.
func (s *mysqlPhysicalScenario) checkLoaded(t *testing.T, src mysqlPhysicalSource) {
	s.startOn(t, s.unpackCopy(t, s.restored, src), src, func(m *mysqlServer) {
		want := s.server.rowCounts(t, mysqlPhysicalStatic)
		if got := m.rowCounts(t, mysqlPhysicalStatic); !maps.Equal(got, want) {
			t.Errorf("rows of %s = %v, want %v", mysqlPhysicalStatic, got, want)
		}
		out := m.sql(t, "", "SELECT COUNT(*), MIN(id), MAX(id) FROM "+mysqlPhysicalLoad+
			".load_rows;\n")
		var count, first, last int64
		if _, err := fmt.Sscan(out, &count, &first, &last); err != nil {
			t.Fatalf("rows of the writer %q: %v", out, err)
		}
		if least := s.least[src.id]; count < least || first != 1 || last != count {
			t.Errorf("%d rows of the writer from %d to %d, want at least %d from 1 without "+
				"gaps", count, first, last, least)
		}
	})
}

// changeDuringBackup copies MariaDB as a stream and then with unpack, in a storage of its
// own, and renames and drops tables of MyISAM after the copy of their files, see
// holdMysqlCopy.
func (s *mysqlPhysicalScenario) changeDuringBackup(t *testing.T) {
	d := newMysqlPhysicalScenario(t, s.server, s.sshd, s.bin, "ddl")
	src := d.source(mysqlDumpsHere, "ddl", xtrabackup.ModeStream)
	d.use(t, src)
	d.wait(t, d.start(t, "init"), 0)
	for _, unpack := range []bool{false, true} {
		src.unpack = unpack
		t.Run(fmt.Sprintf("unpack=%t", unpack), func(t *testing.T) { d.backupChanged(t, src) })
	}
}

// backupChanged makes a revision of src with the changes, see changeDuringBackup.
func (s *mysqlPhysicalScenario) backupChanged(t *testing.T, src mysqlPhysicalSource) {
	const db = mysqlPhysicalDDL
	s.server.sql(t, "", "DROP DATABASE IF EXISTS "+db+";\nCREATE DATABASE "+db+
		";\nCREATE DATABASE IF NOT EXISTS "+mysqlPhysicalLock+";\nCREATE TABLE IF NOT "+
		"EXISTS "+mysqlPhysicalLock+".hold (x INT) ENGINE=MyISAM;\nUSE "+db+";\n"+
		"CREATE TABLE kept (x INT) ENGINE=InnoDB;\nINSERT INTO kept VALUES (1), (2);\n"+
		"CREATE TABLE moved (x INT PRIMARY KEY) ENGINE=MyISAM;\n"+
		"INSERT INTO moved VALUES (1), (2), (3);\n"+
		"CREATE TABLE dropped (x INT PRIMARY KEY) ENGINE=MyISAM;\n"+
		"INSERT INTO dropped VALUES (1);\n")
	s.use(t, src)
	ctx, cancel := context.WithTimeout(context.Background(), megaWaitTimeout)
	defer cancel()
	hold, err := holdMysqlCopy(ctx, openMysql(t, s.server))
	must(t, err)
	run := s.startBackup(t)
	changed := hold.change(ctx, "RENAME TABLE "+db+".moved TO "+db+".renamed",
		"DROP TABLE "+db+".dropped")
	released := hold.release(ctx)
	recs, rev := s.endBackup(t, run, 0)
	must(t, changed)
	must(t, released)
	s.checkSource(t, recs, src)
	if !src.unpack {
		path, _ := s.artifact(src)
		file, err := os.Open(filepath.Join(s.copyDir, path))
		must(t, err)
		defer func() { _ = file.Close() }()
		blocks, err := mysqlStreamBlocks(file)
		must(t, err)
		for _, problem := range mysqlBlockProblems(blocks) {
			t.Error(problem)
		}
	}
	s.verifySources(t, rev, src)
	dir := s.unpackCopy(t, s.restoreRevision(t, rev), src)
	for _, name := range dirNames(t, filepath.Join(dir, db)) {
		if strings.HasPrefix(name, "moved.") || strings.HasPrefix(name, "dropped.") {
			t.Errorf("the copy holds %s/%s", db, name)
		}
	}
	s.startOn(t, dir, src, func(m *mysqlServer) {
		want := map[string]int64{"kept": 2, "renamed": 3}
		if got := m.rowCounts(t, db); !maps.Equal(got, want) {
			t.Errorf("rows of %s = %v, want %v", db, got, want)
		}
	})
}

// verifyStream inverts a byte of the data in the second half of the stream of the first
// source and wants verify to fail this artifact only.
func (s *mysqlPhysicalScenario) verifyStream(t *testing.T) {
	path, kind := s.artifact(s.sources[0])
	file := filepath.Join(s.copyDir, path)
	stream, err := os.ReadFile(file)
	must(t, err)
	at := mysqlStreamData(stream, len(stream)/2)
	if at < 0 {
		t.Fatalf("no data in the second half of %s", path)
	}
	stream[at] ^= 0xff
	must(t, os.WriteFile(file, stream, 0o600))
	s.verifyDamaged(t, mysqlPhysicalTargets(s.sshd, s.sources...), path, kind)
}

// TestMysqlPhysicalKilled kills mega-doub in the middle of a copy of target_dir: the
// directory on the target goes away. The program is stopped before, since podman exec
// keeps it alive and it would make the directory again.
func TestMysqlPhysicalKilled(t *testing.T) {
	requireProgram(t, "rsync")
	s := newMysqlStand(t)
	bin := megaDoubBinary(t)
	kinds := firstPhysicalKinds(s.servers)
	if len(kinds) == 0 {
		t.Skip("no version of the stand has a physical copy")
	}
	for _, kind := range kinds {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			m := s.start(t, kind)
			m.createDatabase(t, mysqlPhysicalStatic, 1, 10)
			// Its own sshd: the processes below it are those of this test.
			sshd := startSSHD(t, sshdProgram(t), requireProgram(t, "ssh-keygen"))
			setSSHTemp(t, sshd)
			for _, target := range []string{mysqlDumpsHere, mysqlDumpsLoop} {
				t.Run(target, func(t *testing.T) {
					newMysqlPhysicalScenario(t, m, sshd, bin, "killed-"+target).kill(t, target)
				})
			}
		})
	}
}

// kill runs a backup of a source of target_dir on target and kills it, see
// TestMysqlPhysicalKilled.
func (s *mysqlPhysicalScenario) kill(t *testing.T, target string) {
	t.Helper()
	src := s.source(target, "killed", xtrabackup.ModeTargetDir)
	// One pair of a read and a write a second keeps the program at the copy.
	src.args = []string{"--throttle=1"}
	s.use(t, src)
	s.wait(t, s.start(t, "init"), 0)
	run := s.startBackup(t)
	t.Cleanup(func() {
		if run.cmd.ProcessState == nil {
			_ = run.cmd.Process.Kill()
			_ = run.finish()
		}
	})
	dir := s.waitTargetDir(t, run)
	// Also after a failure below: the program would go on to write into remote_tmp.
	t.Cleanup(func() {
		stats, err := processes()
		if err != nil {
			t.Error(err)
			return
		}
		left := matchProcesses(stats, copyArgs(src.typ, dir))
		killLeft(left, left)
	})
	program, err := copyProcess(src.typ, dir)
	must(t, err)
	must(t, freezeProcess(program))
	stats, err := processes()
	must(t, err)
	seen := descendants(stats, run.cmd.Process.Pid, s.sshd.pid())
	if err := holderProblem(stats, s.remoteTmp, run.cmd.Process.Pid, s.sshd.pid(),
		target == mysqlDumpsLoop); err != nil {
		t.Error(err)
	}
	if size, err := treeSize(dir); err != nil || size < mysqlPhysicalKillBytes {
		t.Errorf("%s has %d bytes before the kill, error %v", dir, size, err)
	}
	must(t, run.cmd.Process.Kill())
	if code := exitCode(run.finish()); code != -1 {
		t.Errorf("killed backup exited with %d, want -1 of a signal", code)
	}
	for deadline := time.Now().Add(megaGoneTimeout); len(dirNames(t, s.remoteTmp)) > 0; {
		if time.Now().After(deadline) {
			t.Fatalf("remote_tmp holds %q %s after the kill", dirNames(t, s.remoteTmp),
				megaGoneTimeout)
		}
		time.Sleep(mysqlPhysicalPoll)
	}
	st, err := readStat(program.pid)
	if err != nil || st.start != program.start || st.state != "T" {
		t.Errorf("the program is not stopped after the removal: %+v, error %v", st, err)
	}
	killLeft([]procStat{program}, []procStat{program})
	if err := awaitGone(append(seen, program), time.Now().Add(megaGoneTimeout)); err != nil {
		t.Error(err)
	}
	if left := dirNames(t, s.remoteTmp); len(left) > 0 {
		t.Errorf("remote_tmp holds %q after the end of the program", left)
	}
}

// waitTargetDir waits until the directory of target_dir of the backup run has
// mysqlPhysicalKillBytes and returns it.
func (s *mysqlPhysicalScenario) waitTargetDir(t *testing.T, run *megaRun) string {
	t.Helper()
	self, err := readStat(run.cmd.Process.Pid)
	must(t, err)
	for deadline := time.Now().Add(mysqlPhysicalWait); time.Now().Before(deadline) &&
		len(running([]procStat{self})) > 0; time.Sleep(mysqlPhysicalPoll) {
		names := dirNames(t, s.remoteTmp)
		if len(names) == 0 {
			continue
		}
		if len(names) > 1 || !strings.HasPrefix(names[0], project.Name+"-") {
			t.Fatalf("remote_tmp holds %q, want one directory of %s", names, project.Name)
		}
		dir := filepath.Join(s.remoteTmp, names[0])
		size, err := treeSize(dir)
		must(t, err)
		if size >= mysqlPhysicalKillBytes {
			return dir
		}
	}
	_ = run.cmd.Process.Kill()
	err = run.finish()
	t.Fatalf("no copy of %d bytes in remote_tmp during backup: %v\n%s",
		mysqlPhysicalKillBytes, err, s.redact(run.stderr.String()))
	return ""
}

func Test_mysqlPhysicalTargets(t *testing.T) {
	type args struct {
		ssh     *sshServer
		sources []mysqlPhysicalSource
	}
	here := mysqlPhysicalSource{target: mysqlDumpsHere, id: "a", typ: "xtrabackup",
		bin: "/b", host: "/s", port: 1, mode: "stream"}
	loop := here
	loop.target, loop.id, loop.mode = mysqlDumpsLoop, "b", "target_dir"
	loop.prepare, loop.remoteTmp, loop.args = true, "/r", []string{"--throttle=1"}
	unpack := here
	unpack.id, unpack.unpack = "c", true
	fields := "        type: xtrabackup\n        bin_dir: \"/b\"\n        host: \"/s\"\n" +
		"        port: 1\n        user: backup\n        password: \"env:" +
		mysqlPhysicalPasswordVar + "\"\n        mode: "
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "no sources"},
		{name: "local", args: args{sources: []mysqlPhysicalSource{here, unpack}},
			want: "targets:\n  - name: here\n    transport: local\n    sources:\n" +
				"      - id: a\n" + fields + "stream\n" +
				"      - id: c\n" + fields + "stream\n        unpack: true\n"},
		{name: "ssh", args: args{sources: []mysqlPhysicalSource{loop},
			ssh: &sshServer{port: 22, user: "me", clientKey: "/k", knownHosts: "/h"}},
			want: "targets:\n  - name: loop\n    transport: ssh\n" +
				"    host: \"127.0.0.1\"\n    port: 22\n    user: \"me\"\n" +
				"    auth: ['key']\n    key: \"file:/k\"\n    known_hosts: \"/h\"\n" +
				"    sources:\n      - id: b\n" + fields + "target_dir\n" +
				"        prepare: true\n        remote_tmp: \"/r\"\n" +
				"        args: [\"--throttle=1\"]\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mysqlPhysicalTargets(tt.args.ssh, tt.args.sources...); got != tt.want {
				t.Errorf("mysqlPhysicalTargets() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_mysqlCopyWindow(t *testing.T) {
	type args struct {
		output []map[string]any
	}
	at := func(second int, line string) map[string]any {
		return map[string]any{"line": line,
			"time": fmt.Sprintf("2026-12-28T10:00:%02d.5Z", second)}
	}
	tests := []struct {
		name    string
		args    args
		want    int
		want1   int
		wantErr bool
	}{
		{name: "program with a second version line and prepare", args: args{
			output: []map[string]any{at(1, "x version 8.4.0 based on MySQL server 8.4.0"),
				at(2, "arguments"), at(3, "x version 8.4.0 based on MySQL server 8.4.0"),
				at(4, "connecting"), at(5, "[00] completed OK!"),
				at(6, "based on MySQL"), at(7, "completed OK!")}}, want: 4, want1: 5},
		{name: "one version line", args: args{output: []map[string]any{
			at(1, "based on MariaDB server"), at(2, "a"), at(3, "completed OK! ")}},
			want: 2, want1: 3},
		{name: "not completed", args: args{output: []map[string]any{
			at(1, "based on MariaDB server"), at(2, "a")}}, wantErr: true},
		{name: "no version", args: args{output: []map[string]any{at(1, "completed OK!")}},
			wantErr: true},
		{name: "no time", args: args{output: []map[string]any{{"line": "a"}}},
			wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, got1, err := mysqlCopyWindow(tt.args.output)
			if (err != nil) != tt.wantErr {
				t.Fatalf("mysqlCopyWindow() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && (got.Second() != tt.want || got1.Second() != tt.want1) {
				t.Errorf("mysqlCopyWindow() = %s, %s, want the seconds %d and %d", got, got1,
					tt.want, tt.want1)
			}
		})
	}
}

// mysqlTestBlock returns a block of a stream of mariadb-backup: the flags, the type, the
// path and what follows it.
func mysqlTestBlock(flags, kind byte, path string, rest ...any) []byte {
	b := append([]byte("XBSTCK01"), flags, kind)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(path)))
	b = append(b, path...)
	for _, part := range rest {
		switch part := part.(type) {
		case string:
			b = append(b, part...)
		case uint32:
			b = binary.LittleEndian.AppendUint32(b, part)
		case uint64:
			b = binary.LittleEndian.AppendUint64(b, part)
		}
	}
	return b
}

func Test_mysqlStreamBlocks(t *testing.T) {
	type args struct {
		stream io.Reader
	}
	data := func(flags byte, path string) []byte {
		return mysqlTestBlock(flags, 'P', path, uint64(3), uint64(0), uint32(7), "XBS")
	}
	tests := []struct {
		name    string
		args    args
		want    []string
		wantErr bool
	}{
		{name: "empty", args: args{stream: bytes.NewReader(nil)}},
		{name: "all blocks", args: args{stream: bytes.NewReader(slices.Concat(data(0, "a"),
			mysqlTestBlock(0, 'S', "a", uint64(9)), mysqlTestBlock(0, 'E', "a"),
			mysqlTestBlock(0, 'R', "a", uint32(2), "bc"), data(2, "bc"),
			mysqlTestBlock(0, 'D', "d")))}, want: []string{"E a", "R a bc", "W bc", "D d"}},
		{name: "cut data", args: args{stream: bytes.NewReader(data(0, "a")[:36])},
			wantErr: true},
		{name: "cut header", args: args{stream: strings.NewReader("XBSTCK")}, wantErr: true},
		{name: "other signature", args: args{stream: strings.NewReader("XBSTCK02\x00E")},
			wantErr: true},
		{name: "unknown type", args: args{stream: bytes.NewReader(mysqlTestBlock(0, 'Z',
			"a"))}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := mysqlStreamBlocks(tt.args.stream)
			if (err != nil) != tt.wantErr {
				t.Fatalf("mysqlStreamBlocks() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("mysqlStreamBlocks() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_mysqlStreamData(t *testing.T) {
	type args struct {
		stream []byte
		from   int
	}
	data := mysqlTestBlock(0, 'P', "a", uint64(3), uint64(0), uint32(7), "XBS")
	end := mysqlTestBlock(0, 'E', "a")
	hollow := mysqlTestBlock(0, 'P', "a", uint64(0), uint64(0), uint32(0))
	tests := []struct {
		name string
		args args
		want int
	}{
		{name: "empty", want: -1},
		{name: "first block", args: args{stream: data}, want: 35},
		{name: "block after from", args: args{stream: slices.Concat(data, data), from: 1},
			want: len(data) + 35},
		{name: "after blocks without data", args: args{stream: slices.Concat(end, hollow,
			data)}, want: len(end) + len(hollow) + 35},
		{name: "no data", args: args{stream: slices.Concat(hollow, end)}, want: -1},
		{name: "cut header", args: args{stream: data[:12]}, want: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mysqlStreamData(tt.args.stream, tt.args.from); got != tt.want {
				t.Errorf("mysqlStreamData() = %d, want %d", got, tt.want)
			}
		})
	}
}

func Test_mysqlBlockProblems(t *testing.T) {
	type args struct {
		blocks []string
	}
	whole := []string{"E it_ddl/moved.MYD", "E it_ddl/moved.MYI", "E it_ddl/dropped.MYD",
		"E it_ddl/dropped.MYI", "R it_ddl/moved.MYD it_ddl/renamed.MYD",
		"R it_ddl/moved.MYI it_ddl/renamed.MYI", "D it_ddl/dropped.MYD",
		"D it_ddl/dropped.MYI", "W it_ddl/renamed.frm"}
	early := slices.Concat(whole[4:5], whole[:4], whole[5:])
	tests := []struct {
		name string
		args args
		want int // number of the problems
	}{
		{name: "whole", args: args{blocks: whole}},
		{name: "nothing", want: 5},
		{name: "rename before the end of the file", args: args{blocks: early}, want: 1},
		{name: "no rewrite", args: args{blocks: whole[:8]}, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mysqlBlockProblems(tt.args.blocks); len(got) != tt.want {
				t.Errorf("mysqlBlockProblems() = %q, want %d problems", got, tt.want)
			}
		})
	}
}

func Test_firstPhysicalKinds(t *testing.T) {
	type args struct {
		kinds []mysqlKind
	}
	kind := func(i int, version string) mysqlKind {
		return mysqlKind{family: mysqlFamilies[i], version: version}
	}
	tests := []struct {
		name string
		args args
		want []mysqlKind
	}{
		{name: "none"},
		{name: "first of each family", args: args{kinds: []mysqlKind{kind(0, "8.4"),
			kind(0, "9.7"), kind(1, "10.11"), kind(1, "11.8")}},
			want: []mysqlKind{kind(0, "8.4"), kind(1, "10.11")}},
		{name: "no image of xtrabackup", args: args{kinds: []mysqlKind{kind(0, "9.9"),
			kind(0, "9.7")}}, want: []mysqlKind{kind(0, "9.7")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := firstPhysicalKinds(tt.args.kinds); !slices.Equal(got, tt.want) {
				t.Errorf("firstPhysicalKinds() = %v, want %v", got, tt.want)
			}
		})
	}
}

// startNamed starts a shell with the arguments args, args[0] as its program name, which
// waits at read until the end of the test.
func startNamed(t *testing.T, args ...string) procStat {
	t.Helper()
	cmd := exec.Command("sh")
	cmd.Args = args
	stdin, err := cmd.StdinPipe()
	must(t, err)
	stdout, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = stdin.Close()
	})
	// The line shows that /proc has the arguments, which may lag behind Start.
	_, err = io.WriteString(stdin, "ready\n")
	must(t, err)
	_, err = bufio.NewReader(stdout).ReadString('\n')
	must(t, err)
	st, err := readStat(cmd.Process.Pid)
	must(t, err)
	return st
}

// echoRead prints a line for the first line of stdin and waits for the second.
const echoRead = `read x; echo "$x"; read x`

func Test_matchProcesses(t *testing.T) {
	type args struct {
		stats []procStat
		match func(args []string) bool
	}
	a := startNamed(t, "sh", "-c", echoRead, "a")
	b := startNamed(t, "sh", "-c", echoRead, "b")
	last := func(name string) func([]string) bool {
		return func(args []string) bool { return args[len(args)-1] == name }
	}
	tests := []struct {
		name string
		args args
		want []procStat
	}{
		{name: "no processes", args: args{match: last("a")}},
		{name: "one of two", args: args{stats: []procStat{a, b}, match: last("b")},
			want: []procStat{b}},
		{name: "none", args: args{stats: []procStat{a, b}, match: last("c")}},
		{name: "gone", args: args{stats: []procStat{{pid: -1}}, match: last("a")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := matchProcesses(tt.args.stats, tt.args.match)
			if !slices.Equal(got, tt.want) {
				t.Errorf("matchProcesses() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_copyArgs(t *testing.T) {
	type args struct {
		program string
		dir     string
	}
	tests := []struct {
		name string
		args args
		line []string
		want bool
	}{
		{name: "program", args: args{program: "xtrabackup", dir: "/d"},
			line: []string{"/usr/bin/xtrabackup", "--backup", "--target-dir=/d"}, want: true},
		{name: "wrapper", args: args{program: "xtrabackup", dir: "/d"},
			line: []string{"sh", "xtrabackup", "--target-dir=/d"}},
		{name: "other directory", args: args{program: "xtrabackup", dir: "/d"},
			line: []string{"xtrabackup", "--target-dir=/d2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := copyArgs(tt.args.program, tt.args.dir)(tt.line); got != tt.want {
				t.Errorf("copyArgs()(%q) = %t, want %t", tt.line, got, tt.want)
			}
		})
	}
}

func Test_copyProcess(t *testing.T) {
	type args struct {
		program string
		dir     string
	}
	dir := t.TempDir()
	program := startNamed(t, "/bin/mariadb-backup", "-c", echoRead, "sh",
		"--target-dir="+dir)
	tests := []struct {
		name    string
		args    args
		want    int
		wantErr bool
	}{
		{name: "found", args: args{program: "mariadb-backup", dir: dir}, want: program.pid},
		{name: "other program", args: args{program: "xtrabackup", dir: dir}, wantErr: true},
		{name: "other directory", args: args{program: "mariadb-backup", dir: dir + "2"},
			wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := copyProcess(tt.args.program, tt.args.dir)
			if (err != nil) != tt.wantErr {
				t.Fatalf("copyProcess() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got.pid != tt.want {
				t.Errorf("copyProcess() = %d, want %d", got.pid, tt.want)
			}
		})
	}
}

func Test_holderProblem(t *testing.T) {
	type args struct {
		stats     []procStat
		remoteTmp string
		mega      int
		sshd      int
		ssh       bool
	}
	// The test process stands for the parent of the holder, the program other for a
	// process without the holder below it.
	dir, twice := t.TempDir(), t.TempDir()
	for _, remoteTmp := range []string{dir, twice, twice} {
		startNamed(t, "sh", "-c", echoRead, "sh", remoteTmp)
	}
	self, other := os.Getpid(), startNamed(t, "sh", "-c", echoRead, "other").pid
	stats, err := processes()
	must(t, err)
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{name: "local", args: args{stats: stats, remoteTmp: dir, mega: self, sshd: other}},
		{name: "local not below mega-doub", args: args{stats: stats, remoteTmp: dir,
			mega: other, sshd: self}, wantErr: true},
		{name: "ssh", args: args{stats: stats, remoteTmp: dir, mega: other, sshd: self,
			ssh: true}},
		{name: "ssh below mega-doub", args: args{stats: stats, remoteTmp: dir, mega: self,
			sshd: other, ssh: true}, wantErr: true},
		{name: "ssh below both", args: args{stats: stats, remoteTmp: dir, mega: self,
			sshd: self, ssh: true}, wantErr: true},
		{name: "no holder", args: args{stats: stats, remoteTmp: dir + "2", mega: self},
			wantErr: true},
		{name: "two holders", args: args{stats: stats, remoteTmp: twice, mega: self},
			wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := holderProblem(tt.args.stats, tt.args.remoteTmp, tt.args.mega, tt.args.sshd,
				tt.args.ssh)
			if (err != nil) != tt.wantErr {
				t.Errorf("holderProblem() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func Test_leastRows(t *testing.T) {
	type args struct {
		writes   []basebackupWrite
		start    time.Time
		atBackup int64
	}
	at := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	writes := []basebackupWrite{{confirmed: at.Add(-2 * time.Second)},
		{confirmed: at.Add(-time.Second)}, {confirmed: at}, {confirmed: at.Add(time.Second)}}
	tests := []struct {
		name string
		args args
		want int64
	}{
		{name: "confirmed before the window", args: args{writes: writes, start: at,
			atBackup: 1}, want: 2},
		{name: "at least those of the start of backup", args: args{writes: writes,
			start: at.Add(-time.Hour), atBackup: 1}, want: 1},
		{name: "no window", args: args{writes: writes, atBackup: 3}, want: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := leastRows(tt.args.writes, tt.args.start, tt.args.atBackup)
			if got != tt.want {
				t.Errorf("leastRows() = %d, want %d", got, tt.want)
			}
		})
	}
}

func Test_freezeProcess(t *testing.T) {
	type args struct {
		p procStat
	}
	gone := exec.Command("true")
	must(t, gone.Run())
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{name: "running", args: args{p: startNamed(t, "sh", "-c", echoRead)}},
		{name: "ended", args: args{p: procStat{pid: gone.Process.Pid}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := freezeProcess(tt.args.p)
			if (err != nil) != tt.wantErr {
				t.Fatalf("freezeProcess() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if st, err := readStat(tt.args.p.pid); err != nil || st.state != "T" {
				t.Errorf("the process is not stopped: %+v, error %v", st, err)
			}
		})
	}
}

func Test_treeSize(t *testing.T) {
	type args struct {
		root string
	}
	root := t.TempDir()
	must(t, os.Mkdir(filepath.Join(root, "sub"), 0o700))
	for name, size := range map[string]int{"a": 3, "sub/b": 4} {
		must(t, os.WriteFile(filepath.Join(root, name), make([]byte, size), 0o600))
	}
	must(t, os.Symlink("a", filepath.Join(root, "link")))
	tests := []struct {
		name    string
		args    args
		want    int64
		wantErr bool
	}{
		{name: "regular files of all levels", args: args{root: root}, want: 7},
		{name: "gone", args: args{root: filepath.Join(root, "none")}},
		{name: "below a file", args: args{root: filepath.Join(root, "a", "x")},
			wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := treeSize(tt.args.root)
			if (err != nil) != tt.wantErr {
				t.Fatalf("treeSize() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("treeSize() = %d, want %d", got, tt.want)
			}
		})
	}
}

func Test_noteMysqlWrite(t *testing.T) {
	type args struct {
		w   *basebackupWriter
		row basebackupWrite
		err error
	}
	writer := func(rows int) *basebackupWriter {
		w := &basebackupWriter{first: make(chan struct{})}
		for range rows {
			noteMysqlWrite(w, basebackupWrite{}, nil)
		}
		return w
	}
	failed := errors.New("failed")
	tests := []struct {
		name     string
		args     args
		want     bool
		wantRows int64
	}{
		{name: "first row", args: args{w: writer(0)}, want: true, wantRows: 1},
		{name: "next row", args: args{w: writer(1)}, want: true, wantRows: 2},
		{name: "error", args: args{w: writer(1), err: failed}, wantRows: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := noteMysqlWrite(tt.args.w, tt.args.row, tt.args.err); got != tt.want {
				t.Errorf("noteMysqlWrite() = %t, want %t", got, tt.want)
			}
			if got := tt.args.w.count(); got != tt.wantRows {
				t.Errorf("rows = %d, want %d", got, tt.wantRows)
			}
			if !errors.Is(tt.args.w.err, tt.args.err) {
				t.Errorf("error = %v, want %v", tt.args.w.err, tt.args.err)
			}
			select {
			case <-tt.args.w.first:
			default:
				t.Error("first is not closed after a row")
			}
		})
	}
}
