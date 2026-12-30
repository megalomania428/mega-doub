//go:build integration && linux

package integration

// cspell:ignore binlog ftwrl keygen mariadb sshd

import (
	"bytes"
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

// TestMysqlFreeze backs up the data directory of a server of every version with
// mega-doub, the source files and the freezer mysql-ftwrl: with the client driver on the
// target here and with the client mysql on the ssh target loop. A write waits in the
// window and passes after Thaw, after SIGKILL of mega-doub and after max_freeze.
func TestMysqlFreeze(t *testing.T) {
	s := newMysqlStand(t)
	rsync := requireProgram(t, "rsync")
	requireProgram(t, "ssh")
	bin := megaDoubBinary(t)
	sshd := startSSHD(t, sshdProgram(t), requireProgram(t, "ssh-keygen"))
	for _, kind := range s.servers {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			newMysqlFreezeScenario(t, s.start(t, kind), sshd, bin, rsync).run(t)
		})
	}
}

// mysqlFreezeScenario backs up the data directory of the server with a source on each
// target, one after another, and holds their windows with the gates of rsync.
type mysqlFreezeScenario struct {
	*mysqlScenario
	server  *mysqlServer
	sshd    *sshServer
	db      *sql.DB
	sources []mysqlFreezeSourceConfig
	gates   map[string]freezeGate // gate of the source by target
	row     int                   // the last row of the writes
}

// newMysqlFreezeScenario creates the table of the writes on m and returns the scenario
// without a configuration.
func newMysqlFreezeScenario(t *testing.T, m *mysqlServer, sshd *sshServer, bin,
	rsync string) *mysqlFreezeScenario {
	t.Helper()
	m.sql(t, "", "CREATE DATABASE "+mysqlFreezeDatabase+";\nCREATE TABLE "+
		mysqlFreezeDatabase+".t (id INT PRIMARY KEY) ENGINE=MyISAM;\nINSERT INTO "+
		mysqlFreezeDatabase+".t VALUES (0);\n")
	base := newMysqlScenario(t, "freeze-"+m.key(), bin,
		[]string{mysqlDumpsPasswordVar + "=" + m.password},
		[]string{m.rootPassword, m.password})
	base.global = mysqlPhysicalGlobal
	s := &mysqlFreezeScenario{mysqlScenario: base, server: m, sshd: sshd,
		db: openMysql(t, m), gates: map[string]freezeGate{}}
	for _, target := range []string{mysqlDumpsHere, mysqlDumpsLoop} {
		s.gates[target] = newFreezeGate(t, filepath.Join(base.base.dir, "gate-"+target),
			rsync)
	}
	s.sources = []mysqlFreezeSourceConfig{
		{target: mysqlDumpsHere, data: m.data, rsync: s.gates[mysqlDumpsHere].script,
			client: mysqlconn.ClientDriver, host: m.socket,
			port: strconv.Itoa(mysqlClosedPort)},
		// The program runs in the container of the server and reaches it on its port there.
		{target: mysqlDumpsLoop, data: m.data, rsync: s.gates[mysqlDumpsLoop].script,
			client: mysqlconn.ClientMysql, flavor: m.family.name, bin: m.bin,
			host: loopback, port: mysqlPort},
	}
	return s
}

// run runs the steps of the scenario in order, each a subtest; a failed step ends the
// scenario.
func (s *mysqlFreezeScenario) run(t *testing.T) {
	t.Helper()
	s.use(t, "", s.sources...)
	type step struct {
		name string
		run  func(t *testing.T)
	}
	steps := []step{
		{name: "init", run: func(t *testing.T) { s.wait(t, s.start(t, "init"), 0) }},
		{name: "window", run: s.backupWindows},
	}
	for _, src := range s.sources {
		steps = append(steps, step{name: "killed/" + src.target,
			run: func(t *testing.T) { s.backupKilled(t, src) }})
	}
	steps = append(steps, step{name: "after killed", run: s.backupAfterKilled},
		step{name: "max_freeze", run: s.backupExceeded})
	for _, st := range steps {
		if !t.Run(st.name, st.run) {
			return
		}
	}
}

// use closes the gates and writes the configuration with the sources and max_freeze.
func (s *mysqlFreezeScenario) use(t *testing.T, maxFreeze string,
	sources ...mysqlFreezeSourceConfig) {
	t.Helper()
	items := map[string]string{}
	for _, src := range sources {
		s.gates[src.target].reset(t)
		items[src.target] = src.yaml(maxFreeze)
	}
	s.configure(t, mysqlTargets(s.sshd, items[mysqlDumpsHere], items[mysqlDumpsLoop]))
}

// startFrozen starts backup. The end of the subtest kills a backup that still runs, and
// no process of a gate outlives the subtest.
func (s *mysqlFreezeScenario) startFrozen(t *testing.T) *megaRun {
	t.Helper()
	run := s.startBackup(t)
	t.Cleanup(func() {
		if run.ended.IsZero() {
			for _, gate := range s.gates {
				_ = gate.stop()
			}
			_ = run.cmd.Process.Kill()
			_ = run.finish()
			t.Logf("stderr of the unfinished backup:\n%s", s.redact(run.stderr.String()))
		}
		for _, gate := range s.gates {
			if err := gate.waitGone(time.Now().Add(freezeGoneTimeout)); err != nil {
				t.Error(err)
			}
		}
	})
	return run
}

// enterWindow waits until rsync of src reaches its gate, which it does after Freeze, and
// returns a write that waits for the lock.
func (s *mysqlFreezeScenario) enterWindow(t *testing.T,
	src mysqlFreezeSourceConfig) *mysqlWrite {
	t.Helper()
	must(t, s.gates[src.target].wait(time.Now().Add(freezeEnterTimeout)))
	s.row++
	write := startMysqlWrite(t, s.db, fmt.Sprintf("INSERT INTO %s.t VALUES (%d)",
		mysqlFreezeDatabase, s.row))
	write.waitForLock(t)
	return write
}

// table returns the data file of the table of the writes in the data directory dir.
func (s *mysqlFreezeScenario) table(t *testing.T, dir string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, mysqlFreezeDatabase, "t.MYD"))
	must(t, err)
	return data
}

// checkFrozen checks the records of a source that was copied in a window of the freezer.
func (s *mysqlFreezeScenario) checkFrozen(t *testing.T, recs records,
	src mysqlFreezeSourceConfig) {
	t.Helper()
	match := src.match()
	wantRecord(t, recs, "source completed", match)
	match["provider"] = "mysql-ftwrl"
	wantRecord(t, recs, "freezer frozen", match)
	for _, problem := range thawedProblems(recs, match) {
		t.Error(problem)
	}
}

// backupWindows makes a revision. In the window of each source a write waits, and it
// passes after Thaw. The restored directory of the source has the coordinates of the
// binary log and the table without the write.
func (s *mysqlFreezeScenario) backupWindows(t *testing.T) {
	run := s.startFrozen(t)
	tables, statuses := map[string][]byte{}, map[string]ftwrlStatus{}
	for _, src := range s.sources {
		write := s.enterWindow(t, src)
		statuses[src.target] = ftwrlExpected(t, s.server)
		tables[src.target] = s.table(t, s.server.data)
		must(t, s.gates[src.target].open())
		write.finish(t, "after Thaw")
		if bytes.Equal(s.table(t, s.server.data), tables[src.target]) {
			t.Fatal("the write did not change the file of the table")
		}
	}
	recs, rev := s.endBackup(t, run, 0)
	noRecords(t, recs, "window", "source failed", "freezer failed")
	restored := s.restoreRevision(t, rev)
	for _, src := range s.sources {
		s.checkFrozen(t, recs, src)
		dir := src.dir(restored)
		if !bytes.Equal(s.table(t, dir), tables[src.target]) {
			t.Errorf("the table in the copy of %s is not the one of the window", src.target)
		}
		data, err := os.ReadFile(filepath.Join(dir, ftwrlStatusFile))
		must(t, err)
		var got ftwrlStatus
		must(t, yaml.Load(data, &got))
		if got != statuses[src.target] {
			t.Errorf("%s of %s = %+v, want %+v", ftwrlStatusFile, src.target, got,
				statuses[src.target])
		}
	}
}

// backupKilled kills mega-doub in the window of src: the waiting write passes while the
// gate still holds rsync, and neither a freeze marker nor the coordinates are left.
func (s *mysqlFreezeScenario) backupKilled(t *testing.T, src mysqlFreezeSourceConfig) {
	s.use(t, "", src)
	run := s.startFrozen(t)
	write := s.enterWindow(t, src)
	stats, err := processes()
	must(t, err)
	seen := descendants(stats, run.cmd.Process.Pid)
	killed := time.Now()
	must(t, run.cmd.Process.Kill())
	write.finish(t, "after SIGKILL")
	t.Logf("the write passed %s after SIGKILL", time.Since(killed))
	// The gate, like every program of mega-doub, outlives it; cancelled, it ends without
	// rsync, which would write into the directory of the next backup.
	must(t, s.gates[src.target].stop())
	if code := exitCode(run.finish()); code != -1 {
		t.Errorf("killed backup exited with %d, want -1 of a signal", code)
	}
	if err := awaitGone(seen, time.Now().Add(megaGoneTimeout)); err != nil {
		t.Error(err)
	}
	markers, err := filepath.Glob(filepath.Join(s.stateDir, "hooks", "*", "*"))
	must(t, err)
	if len(markers) > 0 {
		t.Errorf("markers after SIGKILL: %q, want none", markers)
	}
	checkEntry(t, src.dir(s.copyDir), ftwrlStatusFile, false, false)
}

// backupAfterKilled makes a revision after the killed backups without a recovery.
func (s *mysqlFreezeScenario) backupAfterKilled(t *testing.T) {
	s.use(t, "", s.sources...)
	for _, gate := range s.gates {
		must(t, gate.open())
	}
	must(t, touchTree(s.server.data, s.ended))
	recs, _ := s.endBackup(t, s.startFrozen(t), 0)
	noRecords(t, recs, "after killed", "source failed", "freezer failed",
		"freezer recovered", "freezer recovery failed")
	for _, src := range s.sources {
		s.checkFrozen(t, recs, src)
		checkEntry(t, src.dir(s.copyDir), ftwrlStatusFile, false, true)
	}
}

// backupExceeded keeps the gates closed until max_freeze ends the window of each source:
// the waiting write passes, the source fails after Thaw, and backup exits with 1 and
// makes a revision with the coordinates.
func (s *mysqlFreezeScenario) backupExceeded(t *testing.T) {
	s.use(t, mysqlFreezeMax, s.sources...)
	run := s.startFrozen(t)
	for _, src := range s.sources {
		s.enterWindow(t, src).finish(t, "after max_freeze")
	}
	recs, rev := s.endBackup(t, run, 1)
	noRecords(t, recs, "max_freeze", "source completed", "freezer failed")
	restored := s.restoreRevision(t, rev)
	limit, err := time.ParseDuration(mysqlFreezeMax)
	must(t, err)
	for _, src := range s.sources {
		match := src.match()
		match["max_freeze"] = mysqlFreezeMax
		found := recs.find("freeze window exceeded", match)
		if len(found) != 1 {
			t.Errorf("%d records \"freeze window exceeded\" with %v, want 1", len(found),
				match)
		}
		for _, rec := range found {
			ms, ok := rec["freeze_ms"].(float64)
			if !ok || ms != math.Trunc(ms) || ms < float64(limit.Milliseconds()) {
				t.Errorf("freeze_ms of %s: %v, want an integer of at least %d", src.target,
					rec["freeze_ms"], limit.Milliseconds())
			}
		}
		if err := recordsInOrder(recs, src.match(), "freezer frozen",
			"freeze window exceeded", "freezer thawed", "source failed"); err != nil {
			t.Error(err)
		}
		checkEntry(t, src.dir(restored), ftwrlStatusFile, false, true)
	}
}

func Test_mysqlFreezeSourceConfig_yaml(t *testing.T) {
	type args struct {
		maxFreeze string
	}
	head := "      - id: data\n        type: files\n        paths: " +
		quoteList([]string{"/srv/my data/./"}) + "\n        rsync: \"/tmp/gate/rsync\"\n" +
		"        exit_codes:\n          24: ok\n        hooks:\n"
	login := "            user: " + mysqlBackupUser + "\n            password: \"env:" +
		mysqlDumpsPasswordVar + "\"\n"
	tests := []struct {
		name string
		s    mysqlFreezeSourceConfig
		args args
		want string
	}{
		{
			name: "driver",
			s: mysqlFreezeSourceConfig{data: "/srv/my data", rsync: "/tmp/gate/rsync",
				client: "driver", host: "/tmp/s.sock", port: "1"},
			want: head + "          freeze:\n            provider: mysql-ftwrl\n" +
				"            client: driver\n            host: \"/tmp/s.sock\"\n" +
				"            port: 1\n" + login,
		},
		{
			name: "mysql with max_freeze",
			s: mysqlFreezeSourceConfig{data: "/srv/my data", rsync: "/tmp/gate/rsync",
				client: "mysql", flavor: "mariadb", bin: "/tmp/bin", host: loopback,
				port: "3306"},
			args: args{maxFreeze: "15s"},
			want: head + "          max_freeze: 15s\n          freeze:\n" +
				"            provider: mysql-ftwrl\n            client: mysql\n" +
				"            flavor: mariadb\n            bin_dir: \"/tmp/bin\"\n" +
				"            host: \"" + loopback + "\"\n            port: 3306\n" + login,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.s.yaml(tt.args.maxFreeze); got != tt.want {
				t.Errorf("mysqlFreezeSourceConfig.yaml() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_recordsInOrder(t *testing.T) {
	type args struct {
		out      string
		messages []string
	}
	match := map[string]string{"target": "here"}
	rec := func(msg, target string) string {
		return fmt.Sprintf("{\"msg\": %q, \"target\": %q}\n", msg, target)
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "in order among others",
			args: args{out: rec("x", "here") + rec("a", "here") + rec("b", "loop") +
				rec("b", "here"), messages: []string{"a", "b"}},
		},
		{
			name: "other order",
			args: args{out: rec("b", "here") + rec("a", "here"),
				messages: []string{"a", "b"}},
			wantErr: true,
		},
		{
			name: "of another target",
			args: args{out: rec("a", "here") + rec("b", "loop"),
				messages: []string{"a", "b"}},
			wantErr: true,
		},
		{name: "no records", args: args{messages: []string{"a"}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := recordsInOrder(parseRecords([]byte(tt.args.out)), match,
				tt.args.messages...)
			if (err != nil) != tt.wantErr {
				t.Errorf("recordsInOrder() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
