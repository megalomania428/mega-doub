//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore bigserial clock_timestamp pgdata pgx psql sshd sslmode tablespaces
// cspell:ignore timestamptz

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/executable"
)

const (
	// freezeDatabase holds the table that the writer fills while backup runs.
	freezeDatabase = "it_freeze"
	// freezeTable is the table of the writer.
	freezeTable = "it_load"
	// freezeSource is the id of the source files of both targets.
	freezeSource = "pgdata"
	// freezeProvider is the freezer of the sources.
	freezeProvider = "pg-backup"
	// freezeAppName is the application_name of the sessions of the freezer.
	freezeAppName = "mega-doub"
	// freezeTargetProblem is the problem of a freeze in the hooks of a target.
	freezeTargetProblem = "freeze is only allowed in source hooks"
	// freezeEnterTimeout is how long rsync of both sources may take to reach the gates:
	// it includes the checkpoint of pg_backup_start.
	freezeEnterTimeout = 2 * time.Minute
	// freezeGateSteps is how many steps of 0.1 s a gate waits for its release before it
	// fails, so that a lost test does not keep mega-doub forever.
	freezeGateSteps = 3000
	// freezeRecoveryTimeout is how long a copy may take to end its recovery.
	freezeRecoveryTimeout = 2 * time.Minute
	// freezeEndTimeout is how long the ended sessions of the freezer may stay in
	// pg_stat_activity.
	freezeEndTimeout = 30 * time.Second
	// freezeGoneTimeout is how long the process of a gate may stay after the end of a
	// backup that was killed.
	freezeGoneTimeout = 30 * time.Second
	// freezePoll is the pause between two looks at a gate, a session or a copy.
	freezePoll = 50 * time.Millisecond
)

// freezeTargets are the targets of the configuration, each with the source
// freezeSource.
var freezeTargets = []string{"here", "loop"}

// freezeArgs are the arguments of rsync of the sources: the copy needs no pid file of
// the server, and its WAL comes from the archive only.
var freezeArgs = []string{"-aHAX", "--delete", "--exclude", "postmaster.pid",
	"--exclude", "pg_wal/*"}

// freezeGate is the program rsync of a source: it lets rsync --version pass, writes its
// pid to the file pid, creates the file entered at a copy and starts rsync when the file
// release exists, but fails when the file cancel exists.
type freezeGate struct {
	script  string
	pid     string
	entered string
	release string
	cancel  string
}

// freezeScenario copies the data directory of the source cluster of one version with
// the sources files of here, client pgx, and loop, client psql, under the freezer
// pg-backup, restores the copies with the WAL of the archive and ends the sessions of
// the freezer in the window of r2.
type freezeScenario struct {
	*dumpsScenario
	gates      map[string]freezeGate // gate of the source by target
	posts      map[string]string     // file that post of the source creates by target
	remembered int64                 // rows confirmed before backup of r1 started
	restored   string                // restored r1, "" before its restore
}

// gateScript returns the sh script of the gate g that runs the program rsync.
func gateScript(rsync string, g freezeGate) string {
	return "#!/bin/sh\n" +
		"# Gate of TestPostgresFreeze, see freezeGate in postgres_freeze.go.\n" +
		"if [ \"$#\" -eq 1 ] && [ \"$1\" = --version ]; then\n" +
		"\texec " + shellQuote(rsync) + " \"$@\"\nfi\n" +
		"echo $$ >" + shellQuote(g.pid) + "\n: >" + shellQuote(g.entered) + "\ni=0\n" +
		"while [ ! -e " + shellQuote(g.release) + " ] && [ ! -e " +
		shellQuote(g.cancel) + " ]; do\n" +
		"\ti=$((i + 1))\n" +
		"\tif [ \"$i\" -gt " + strconv.Itoa(freezeGateSteps) + " ]; then\n" +
		"\t\techo 'gate: no release' >&2\n\t\texit 1\n\tfi\n" +
		"\tsleep 0.1\ndone\n" +
		"if [ -e " + shellQuote(g.cancel) + " ]; then\n" +
		"\techo 'gate: cancelled' >&2\n\texit 1\nfi\n" +
		"exec " + shellQuote(rsync) + " \"$@\"\n"
}

// newFreezeGate creates the directory dir with a gate for rsync; the end of the test
// opens the gate.
func newFreezeGate(t *testing.T, dir, rsync string) freezeGate {
	t.Helper()
	must(t, os.Mkdir(dir, 0o700))
	g := freezeGate{script: filepath.Join(dir, "rsync"), pid: filepath.Join(dir, "pid"),
		entered: filepath.Join(dir, "entered"), release: filepath.Join(dir, "release"),
		cancel: filepath.Join(dir, "cancel")}
	must(t, executable.Write(g.script, gateScript(rsync, g)))
	t.Cleanup(func() { _ = g.open() })
	return g
}

// open lets the copy of the gate start.
func (g freezeGate) open() error {
	return os.WriteFile(g.release, nil, 0o600)
}

// stop makes the gate fail instead of starting rsync.
func (g freezeGate) stop() error {
	return os.WriteFile(g.cancel, nil, 0o600)
}

// waitGone waits until deadline for the process of the gate, which may have become
// rsync, to end; a gate that no copy entered has none.
func (g freezeGate) waitGone(deadline time.Time) error {
	data, err := os.ReadFile(g.pid)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	pid := strings.TrimSpace(string(data))
	for {
		if processEnded(pid) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the process %s of the gate %s did not end by %s", pid,
				g.script, deadline.Format(time.TimeOnly))
		}
		time.Sleep(freezePoll)
	}
}

// processEnded reports whether the process pid is gone or ended and waits to be reaped.
func processEnded(pid string) bool {
	stat, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return true
	}
	// The state follows the name of the command, which ends with the last ")".
	i := strings.LastIndex(string(stat), ") ")
	return i >= 0 && strings.HasPrefix(string(stat)[i+2:], "Z")
}

// reset closes the gate and forgets the copy that entered it.
func (g freezeGate) reset(t *testing.T) {
	t.Helper()
	for _, path := range []string{g.pid, g.entered, g.release, g.cancel} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

// wait waits until deadline for a copy at the gate.
func (g freezeGate) wait(deadline time.Time) error {
	for {
		_, err := os.Stat(g.entered)
		if err == nil {
			return nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("rsync did not reach the gate %s by %s", g.script,
				deadline.Format(time.TimeOnly))
		}
		time.Sleep(freezePoll)
	}
}

// snapshot returns the rows of the writer confirmed so far.
func (w *basebackupWriter) snapshot() []basebackupWrite {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]basebackupWrite(nil), w.writes...)
}

// validateFreezeTarget checks that config validate rejects a freeze in the hooks of a
// target with the exit code 2 and the problem of its path.
func validateFreezeTarget(t *testing.T, bin string) {
	run := rejectedConfig(t, bin, "it-freeze-validate",
		"targets:\n  - name: here\n    transport: local\n"+
			"    hooks:\n      freeze:\n        provider: "+freezeProvider+"\n"+
			"    sources:\n      - id: "+freezeSource+"\n        type: files\n"+
			"        paths: ['/srv/pg/./']\n")
	match := map[string]string{"path": "targets[0].hooks.freeze"}
	for _, rec := range parseRecords(run.stderr.Bytes()).find("invalid configuration",
		match) {
		if msg, _ := rec["error"].(string); strings.Contains(msg, freezeTargetProblem) {
			return
		}
	}
	t.Errorf("no record invalid configuration with %v and %q:\n%s", match,
		freezeTargetProblem, run.stderr.String())
}

// newFreezeScenario starts the source cluster of the version with the archive of WAL,
// grants the role of the stand the functions of the freezer, creates the table of the
// writer, the gates and the configuration of mega-doub.
func newFreezeScenario(t *testing.T, stand *pgStand, version int, shared dumpsShared,
	rsync string) *freezeScenario {
	t.Helper()
	src := stand.start(t, version, true)
	// The grant of the README for a role of the freezer without superuser.
	src.sql(t, "postgres", "GRANT EXECUTE ON FUNCTION pg_backup_start(text, boolean), "+
		"pg_backup_stop(boolean) TO "+pgIdent(stand.role)+";\n")
	src.sql(t, "postgres", "CREATE DATABASE "+pgIdent(freezeDatabase)+";\n")
	src.sql(t, freezeDatabase, "CREATE TABLE "+pgIdent(freezeTable)+
		" (id bigserial PRIMARY KEY, written timestamptz NOT NULL"+
		" DEFAULT clock_timestamp());\n")
	s := &freezeScenario{
		dumpsScenario: newScenarioBase(t, "freeze", stand, version, shared, src),
		gates:         map[string]freezeGate{},
		posts:         map[string]string{},
	}
	for _, target := range freezeTargets {
		s.gates[target] = newFreezeGate(t, filepath.Join(s.base.dir, "gate-"+target),
			rsync)
		s.posts[target] = filepath.Join(s.base.dir, "post-"+target)
	}
	must(t, os.WriteFile(s.config, []byte(s.yaml()), 0o600))
	return s
}

// yaml returns the configuration as YAML: base followed by the target here, local, with
// pgx on the published port and the target loop, ssh, on the sshd of the test with psql
// through run_as or, without sudo -n, with the password of the role.
func (s *freezeScenario) yaml() string {
	var b strings.Builder
	b.WriteString(s.base.yaml())
	b.WriteString("targets:\n  - name: here\n    transport: local\n    sources:\n")
	s.source(&b, "here")
	// pgx runs in mega-doub, which reaches the server on the published port.
	b.WriteString("            client: pgx\n")
	s.login(&b, loopback, strconv.Itoa(s.src.port))
	s.loopTarget(&b)
	s.source(&b, "loop")
	b.WriteString("            client: psql\n")
	fmt.Fprintf(&b, "            bin_dir: %s\n", strconv.Quote(s.src.bin))
	if s.sudo == nil {
		fmt.Fprintf(&b, "            host: %s\n            port: %s\n",
			strconv.Quote(s.src.socket), pgPort)
		fmt.Fprintf(&b, "            user: %s\n", strconv.Quote(s.stand.user))
		fmt.Fprintf(&b, "            run_as: %s\n", strconv.Quote(s.stand.user))
	} else {
		// psql runs in the container of the cluster, where the server listens on the
		// loopback.
		s.login(&b, loopback, pgPort)
	}
	return b.String()
}

// source writes the source files of the target up to the provider of its freeze.
func (s *freezeScenario) source(b *strings.Builder, target string) {
	fmt.Fprintf(b, "      - id: %s\n        type: files\n", freezeSource)
	fmt.Fprintf(b, "        paths: %s\n", quoteList([]string{s.src.data + "/./"}))
	fmt.Fprintf(b, "        args: %s\n", quoteList(freezeArgs))
	fmt.Fprintf(b, "        rsync: %s\n", strconv.Quote(s.gates[target].script))
	// The files of the server can vanish during the copy.
	b.WriteString("        exit_codes:\n          24: ok\n        hooks:\n")
	fmt.Fprintf(b, "          post:\n            command: %s\n",
		quoteList([]string{"touch", s.posts[target]}))
	fmt.Fprintf(b, "          freeze:\n            provider: %s\n", freezeProvider)
}

// login writes the fields of a freeze that logs in as the role of the stand with its
// password over TCP.
func (s *freezeScenario) login(b *strings.Builder, host, port string) {
	fmt.Fprintf(b, "            host: %s\n            port: %s\n", strconv.Quote(host),
		port)
	fmt.Fprintf(b, "            user: %s\n", strconv.Quote(s.stand.role))
	fmt.Fprintf(b, "            password: %s\n",
		strconv.Quote("env:"+dumpsPasswordVariable))
	b.WriteString("            sslmode: disable\n")
}

// match returns the fields of the records of the source of the target.
func (s *freezeScenario) match(target string) map[string]string {
	return map[string]string{"target": target, "source": freezeSource}
}

// run runs the steps of the scenario, each a subtest. A failed init, backup of r1 or
// restore stops the scenario, while the checks of the copies do not stop it.
func (s *freezeScenario) run(t *testing.T) {
	t.Helper()
	s.runFirst(t, s.backupFirst, &s.restored)
	for _, target := range freezeTargets {
		t.Run("r1/"+target, func(t *testing.T) { s.checkCopy(t, target) })
	}
	t.Run("r2/kill", s.backupKilled)
}

// startBackup starts backup; the end of the subtest opens the gates and, for a backup
// that the subtest left running, cancels them, kills and waits for mega-doub and waits
// for the processes of the gates, so that a failed subtest leaves neither mega-doub nor
// a gate that would start rsync into a removed directory.
func (s *freezeScenario) startBackup(t *testing.T) *megaRun {
	t.Helper()
	run := startMega(t, s.bin, s.config, s.env, "backup")
	t.Cleanup(func() {
		unfinished := run.ended.IsZero()
		for _, g := range s.gates {
			if unfinished {
				_ = g.stop()
			}
			_ = g.open()
		}
		if unfinished {
			_ = run.cmd.Process.Kill()
			_ = run.finish()
			deadline := time.Now().Add(freezeGoneTimeout)
			for target, g := range s.gates {
				if err := g.waitGone(deadline); err != nil {
					t.Errorf("%s/%s: %v", target, freezeSource, err)
				}
			}
		}
	})
	return run
}

// waitGates waits for rsync of both sources at their gates and returns the time when
// both have entered; a miss fails the test and gives false.
func (s *freezeScenario) waitGates(t *testing.T) (time.Time, bool) {
	t.Helper()
	deadline := time.Now().Add(freezeEnterTimeout)
	for _, target := range freezeTargets {
		if err := s.gates[target].wait(deadline); err != nil {
			t.Errorf("%s/%s: %v", target, freezeSource, err)
			return time.Time{}, false
		}
	}
	return time.Now(), true
}

// openGates lets the copies of both sources start.
func (s *freezeScenario) openGates(t *testing.T) {
	t.Helper()
	for _, target := range freezeTargets {
		must(t, s.gates[target].open())
	}
}

// backupFirst runs the backup of r1 while the writer inserts rows. The rows confirmed
// before backup started must be in the copies; the gates hold both windows until a row
// began after both copies entered them and was confirmed.
func (s *freezeScenario) backupFirst(t *testing.T) {
	w := startWriter(t, s.src, freezeDatabase, freezeTable)
	select {
	case <-w.first:
	case <-w.done:
	case <-time.After(basebackupFirstRow):
	}
	if w.count() == 0 {
		_, err := w.stop()
		t.Fatalf("the writer confirmed no row in %s: %v", basebackupFirstRow, err)
	}
	s.remembered = w.count()
	run := s.startBackup(t)
	entered, ok := s.waitGates(t)
	if !ok {
		s.openGates(t)
		s.wait(t, run, 0)
		t.FailNow()
	}
	deadline := time.Now().Add(basebackupFirstRow)
	for writesInside(w.snapshot(), entered, time.Now()) == 0 &&
		time.Now().Before(deadline) {
		time.Sleep(freezePoll)
	}
	released := time.Now()
	s.openGates(t)
	recs := s.finishBackup(t, run, 1, 0)
	writes, err := w.stop()
	if err != nil {
		t.Errorf("writer: %v", err)
	}
	if writesInside(writes, entered, released) == 0 {
		t.Errorf("none of %d rows of the writer began after rsync entered the gates at "+
			"%s and was confirmed before they opened at %s", len(writes), entered,
			released)
	}
	for _, msg := range []string{"source item failed", "source failed",
		"freezer failed"} {
		if failed := recs.find(msg, nil); len(failed) > 0 {
			t.Errorf("records %s in r1: %v", msg, failed)
		}
	}
	for _, target := range freezeTargets {
		s.checkSource(t, recs, target)
	}
}

// checkSource checks the records of the source of the target in r1, its copy directory
// and the run of its post.
func (s *freezeScenario) checkSource(t *testing.T, recs records, target string) {
	t.Helper()
	wantRecord(t, recs, "source completed", s.match(target))
	frozen := s.match(target)
	frozen["provider"] = freezeProvider
	wantRecord(t, recs, "freezer frozen", frozen)
	thawed := recs.find("freezer thawed", s.match(target))
	if len(thawed) == 0 {
		t.Errorf("no record freezer thawed of %s/%s in r1", target, freezeSource)
	}
	for _, rec := range thawed {
		if ms, ok := rec["freeze_ms"].(float64); !ok || ms <= 0 || ms != math.Trunc(ms) {
			t.Errorf("freeze_ms of %s/%s: %v, want an integer above 0", target,
				freezeSource, rec["freeze_ms"])
		}
	}
	dir := filepath.Join(s.copyDir, target, freezeSource)
	checkEntry(t, dir, "backup_label", false, true)
	// The stand has no tablespaces, and the freezer writes no empty tablespace_map.
	checkEntry(t, dir, "tablespace_map", false, false)
	checkEntry(t, dir, "postmaster.pid", false, false)
	checkEmptyWAL(t, filepath.Join(dir, "pg_wal"))
	checkEntry(t, s.base.dir, filepath.Base(s.posts[target]), false, true)
}

// checkEmptyWAL fails the test with the entries found when the directory dir is not
// empty; a missing directory is empty.
func checkEmptyWAL(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		t.Error(err)
	case len(entries) > 0:
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		t.Errorf("%s is not empty: %s", dir, strings.Join(names, ", "))
	}
}

// restoreCommand returns restore_command for postgresql.auto.conf: cp of a segment from
// the directory archive, quoted for sh and then for the file.
func restoreCommand(archive string) string {
	cmd := "cp " + shellQuote(strings.ReplaceAll(archive, "%", "%%")) + "/%f %p"
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(cmd) + "'"
}

// checkCopy starts a cluster on the copy of the source of the target in the restored
// r1 with recovery.signal and the archive of the source cluster as its only WAL; it must
// end its recovery and have the rows confirmed before backup started.
func (s *freezeScenario) checkCopy(t *testing.T, target string) {
	if s.restored == "" {
		t.Fatal("no restored revision 1")
	}
	data := filepath.Join(s.restored, target, freezeSource)
	checkEntry(t, data, "backup_label", false, true)
	checkEntry(t, data, "tablespace_map", false, false)
	wal := filepath.Join(data, "pg_wal")
	checkEmptyWAL(t, wal)
	// The server needs pg_wal and creates its subdirectories itself.
	must(t, os.MkdirAll(wal, 0o700))
	must(t, os.WriteFile(filepath.Join(data, "recovery.signal"), nil, 0o600))
	conf, err := os.OpenFile(filepath.Join(data, "postgresql.auto.conf"),
		os.O_APPEND|os.O_WRONLY, 0)
	must(t, err)
	_, err = fmt.Fprintf(conf, "restore_command = %s\n", restoreCommand(s.src.archive))
	must(t, errors.Join(err, conf.Close()))
	// The server refuses a data directory that others may read.
	must(t, os.Chmod(data, 0o700))
	copied := s.src.startCopy(t, data)
	defer copied.remove(t)
	waitPromoted(t, copied)
	out := copied.sql(t, freezeDatabase, "SELECT count(*) FROM "+pgIdent(freezeTable)+
		";\n")
	rows, err := strconv.ParseInt(out, 10, 64)
	must(t, err)
	if rows < s.remembered {
		t.Errorf("%d rows in %s of the copy of %s/%s, want at least %d", rows,
			freezeTable, target, freezeSource, s.remembered)
	}
}

// waitPromoted waits until the cluster c ends its recovery.
func waitPromoted(t *testing.T, c *pgCluster) {
	t.Helper()
	deadline := time.Now().Add(freezeRecoveryTimeout)
	for {
		got := c.sql(t, "postgres", "SELECT pg_is_in_recovery();\n")
		if got == "f" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is in recovery after %s: %q", c.name, freezeRecoveryTimeout, got)
		}
		time.Sleep(freezePoll)
	}
}

// backupKilled runs the backup of r2 and ends the sessions of the freezer while rsync of
// both sources waits at the gates: both freezers fail at thaw, the backup exits with 1,
// no copy has backup_label, and post of both sources runs.
func (s *freezeScenario) backupKilled(t *testing.T) {
	for _, target := range freezeTargets {
		s.gates[target].reset(t)
		err := os.Remove(s.posts[target])
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	run := s.startBackup(t)
	if _, ok := s.waitGates(t); ok {
		s.endSessions(t)
	}
	s.openGates(t)
	recs := s.finishBackup(t, run, 2, 1)
	for _, target := range freezeTargets {
		failed := s.match(target)
		failed["phase"] = "thaw"
		wantRecord(t, recs, "freezer failed", failed)
		wantRecord(t, recs, "source failed", s.match(target))
		if thawed := recs.find("freezer thawed", s.match(target)); len(thawed) > 0 {
			t.Errorf("records freezer thawed of %s/%s in r2: %v", target, freezeSource,
				thawed)
		}
		dir := filepath.Join(s.copyDir, target, freezeSource)
		checkEntry(t, dir, "backup_label", false, false)
		checkEntry(t, dir, "tablespace_map", false, false)
		checkEntry(t, s.base.dir, filepath.Base(s.posts[target]), false, true)
	}
}

// endSessions ends the sessions of the freezer with pg_terminate_backend, one per
// source, and waits until they leave pg_stat_activity.
func (s *freezeScenario) endSessions(t *testing.T) {
	t.Helper()
	where := " FROM pg_stat_activity WHERE application_name = '" + freezeAppName + "';\n"
	got := s.src.sql(t, "postgres", "SELECT count(pg_terminate_backend(pid))"+where)
	if want := strconv.Itoa(len(freezeTargets)); got != want {
		t.Errorf("pg_terminate_backend ended %s sessions of %s, want %s", got,
			freezeAppName, want)
	}
	deadline := time.Now().Add(freezeEndTimeout)
	for {
		left := s.src.sql(t, "postgres", "SELECT count(*)"+where)
		if left == "0" {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("%s sessions of %s after %s", left, freezeAppName, freezeEndTimeout)
			return
		}
		time.Sleep(freezePoll)
	}
}
