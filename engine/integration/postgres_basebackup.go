//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore basebackup bigserial clock_timestamp dbname jackc localdir pgoptions
// cspell:ignore pgrequireauth pgservice pgx sshd sslmode spcname tablespace tablespaces
// cspell:ignore timestamptz verifybackup

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// basebackupProgram is the main program of the sources.
	basebackupProgram = "pg_basebackup"
	// basebackupDatabase holds the table that the writer fills while backup runs.
	basebackupDatabase = "it_basebackup"
	// basebackupTable is the table of the writer.
	basebackupTable = "it_load"
	// basebackupSpace is the tablespace that r2 creates; with it pg_basebackup -D - of
	// run_on: target and unpack of run_on: local fail.
	basebackupSpace = "it_space"
	// basebackupFirstRow is how long the writer may take to confirm its first row.
	basebackupFirstRow = time.Minute
	// basebackupPause keeps the writer from flooding the server and its WAL.
	basebackupPause = 10 * time.Millisecond
	// basebackupTablespaceError starts the error of a local source with unpack when the
	// cluster has tablespaces; the OIDs of the tablespaces follow it.
	basebackupTablespaceError = "unpack is not supported with tablespaces: "
	// basebackupSingleTablespace is in the error of pg_basebackup -D - when the cluster
	// has tablespaces.
	basebackupSingleTablespace = "can only write single tablespace to stdout"
	// basebackupStreamTarget is the problem of wal_method: stream with run_on: target.
	basebackupStreamTarget = "stream is not supported with run_on: target"
)

// basebackupSegment matches the name of a segment of WAL.
var basebackupSegment = regexp.MustCompile(`^[0-9A-F]{24}$`)

// basebackupSource is a pg_basebackup source of the target loop.
type basebackupSource struct {
	id     string
	local  bool // run_on: local with wal_method: stream, else run_on: target with fetch
	unpack bool
}

// basebackupSources are the sources of the target loop: both places of the run, each
// with and without unpack.
var basebackupSources = []basebackupSource{
	{id: "tar"},
	{id: "dir", unpack: true},
	{id: "local", local: true},
	{id: "localdir", local: true, unpack: true},
}

// match returns the fields of the records of the source.
func (b basebackupSource) match() map[string]string {
	return map[string]string{"target": "loop", "source": b.id}
}

// basebackupScenario backs up the source cluster of one version while a writer inserts
// rows, restores r1 and starts a cluster from every copy. The second cluster and the
// counts of dumpsScenario stay empty.
type basebackupScenario struct {
	*dumpsScenario
	tar        string              // the program tar
	remembered int64               // rows confirmed before the backup of r1 started
	trees      map[string]manifest // directory of each source after r1 by its id
	restored   string              // restored r1, "" before its restore
}

// basebackupWrite is a row of the writer: when its INSERT began and when the server
// confirmed its commit.
type basebackupWrite struct {
	began     time.Time
	confirmed time.Time
}

// basebackupWriter inserts rows into a table with pgx over the socket of a cluster, one
// INSERT in autocommit at a time, until stop.
type basebackupWriter struct {
	cancel context.CancelFunc
	done   chan struct{} // closed when the goroutine of the writer ends
	first  chan struct{} // closed at the first confirmed row
	mu     sync.Mutex
	writes []basebackupWrite
	err    error // the error that stopped the writer before stop
}

// rejectedConfig writes the configuration base followed by targets into a new directory,
// runs config validate on it and fails the test unless the exit code is 2.
func rejectedConfig(t *testing.T, bin, snapshotID, targets string) *megaRun {
	t.Helper()
	dir := t.TempDir()
	base := storageConfig{dir: dir, url: filepath.Join(dir, "storage"),
		snapshotID: snapshotID}
	config := filepath.Join(dir, "invalid.yaml")
	must(t, os.WriteFile(config, []byte(base.yaml()+targets), 0o600))
	env := pgClientEnv(environ(passwordVariable + "=fake-validate-password"))
	run := startMega(t, bin, config, env, "config validate")
	if code := exitCode(run.finish()); code != 2 {
		t.Fatalf("mega-doub config validate: exit code %d, want 2\n%s", code,
			run.stderr.String())
	}
	return run
}

// validateStreamTarget checks that config validate rejects wal_method: stream with
// run_on: target with the exit code 2 and the problem of wal_method.
func validateStreamTarget(t *testing.T, bin string) {
	run := rejectedConfig(t, bin, "it-basebackup-validate",
		"targets:\n  - name: here\n    transport: local\n"+
			"    sources:\n      - id: stream\n        type: pg_basebackup\n"+
			"        run_on: target\n        wal_method: stream\n")
	for _, rec := range parseRecords(run.stderr.Bytes()).find("invalid configuration",
		nil) {
		msg, _ := rec["error"].(string)
		if strings.Contains(msg, basebackupStreamTarget) {
			return
		}
	}
	t.Errorf("no record invalid configuration with %q:\n%s", basebackupStreamTarget,
		run.stderr.String())
}

// newBasebackupScenario starts the source cluster of the version with wal_keep_size for
// wal_method: fetch, creates the table of the writer, the spies of the sources and the
// configuration of mega-doub.
func newBasebackupScenario(t *testing.T, stand *pgStand, version int,
	shared dumpsShared, tar string) *basebackupScenario {
	t.Helper()
	src := stand.start(t, version, false)
	// The stand keeps no WAL for -X fetch, which reads it at the end of the copy.
	src.sql(t, "postgres", "ALTER SYSTEM SET wal_keep_size = '256MB';\n"+
		"SELECT pg_reload_conf();\n")
	src.sql(t, "postgres", "CREATE DATABASE "+pgIdent(basebackupDatabase)+";\n")
	src.sql(t, basebackupDatabase, "CREATE TABLE "+basebackupTable+
		" (id bigserial PRIMARY KEY, written timestamptz NOT NULL"+
		" DEFAULT clock_timestamp());\n")
	s := &basebackupScenario{
		dumpsScenario: newScenarioBase(t, "basebackup", stand, version, shared, src),
		tar:           tar,
		trees:         map[string]manifest{},
	}
	s.spies = map[string]string{}
	for _, src := range basebackupSources {
		s.spies[src.id] = s.spyBin(t, s.base.dir, src.id)
	}
	must(t, os.WriteFile(s.config, []byte(s.yaml()), 0o600))
	return s
}

// yaml returns the configuration as YAML: base followed by the target loop, ssh, on the
// sshd of the test with basebackupSources.
func (s *basebackupScenario) yaml() string {
	var b strings.Builder
	b.WriteString(s.base.yaml())
	b.WriteString("targets:\n")
	s.loopTarget(&b)
	password := func() {
		fmt.Fprintf(&b, "        password: %s\n",
			strconv.Quote("env:"+dumpsPasswordVariable))
		b.WriteString("        sslmode: disable\n")
	}
	for _, src := range basebackupSources {
		fmt.Fprintf(&b, "      - id: %s\n        type: pg_basebackup\n", src.id)
		switch {
		case src.local:
			// The tunnel dials from the sshd of the host, where the server listens on the
			// published port.
			s.connection(&b, src.id, loopback, strconv.Itoa(s.src.port), s.stand.role)
			password()
			b.WriteString("        run_on: local\n        wal_method: stream\n")
		case s.sudo == nil:
			s.connection(&b, src.id, s.src.socket, pgPort, s.stand.user)
			fmt.Fprintf(&b, "        run_as: %s\n", strconv.Quote(s.stand.user))
			b.WriteString("        wal_method: fetch\n")
		default:
			// The programs run in the container of the source cluster, where the server
			// listens on the loopback.
			s.connection(&b, src.id, loopback, pgPort, s.stand.role)
			password()
			b.WriteString("        wal_method: fetch\n")
		}
		fmt.Fprintf(&b, "        unpack: %t\n", src.unpack)
	}
	return b.String()
}

// runFirst runs init, the backup of r1 with backup and its restore into *restored, each
// a subtest. A failed step stops the scenario.
func (s *dumpsScenario) runFirst(t *testing.T, backup func(*testing.T),
	restored *string) {
	t.Helper()
	if !t.Run("init", func(t *testing.T) { s.mega(t, "init", 0) }) {
		t.FailNow()
	}
	if !t.Run("r1/backup", backup) {
		t.FailNow()
	}
	// The directory belongs to the test of the version: the copies are checked after the
	// subtest of the restore ends.
	dir := t.TempDir()
	restore := func(t *testing.T) { *restored = s.restoreIn(t, dir, 1) }
	if !t.Run("r1/restore", restore) {
		t.FailNow()
	}
}

// run runs the steps of the scenario, each a subtest. A failed init, backup of r1 or
// restore stops the scenario, while the checks of the copies do not stop it.
func (s *basebackupScenario) run(t *testing.T) {
	t.Helper()
	s.runFirst(t, s.backupFirst, &s.restored)
	for _, src := range basebackupSources {
		t.Run("r1/"+src.id, func(t *testing.T) { s.checkCopy(t, src) })
	}
	t.Run("r2/tablespace", s.backupTablespace)
}

// backupFirst runs the backup of r1 while the writer inserts rows and checks that a row
// began after the start of the process of backup and was confirmed before its exit, the
// records and the artifacts of every source.
func (s *basebackupScenario) backupFirst(t *testing.T) {
	w := startWriter(t, s.src, basebackupDatabase, basebackupTable)
	select {
	case <-w.first:
	case <-w.done:
	case <-time.After(basebackupFirstRow):
	}
	s.remembered = w.count()
	if s.remembered == 0 {
		_, err := w.stop()
		t.Fatalf("the writer confirmed no row in %s: %v", basebackupFirstRow, err)
	}
	run := startMega(t, s.bin, s.config, s.env, "backup")
	recs := s.finishBackup(t, run, 1, 0)
	writes, err := w.stop()
	if err != nil {
		t.Errorf("writer: %v", err)
	}
	if writesInside(writes, run.started, run.ended) == 0 {
		t.Errorf("none of %d rows of the writer began after the start of backup at %s "+
			"and was confirmed before its end at %s", len(writes), run.started, run.ended)
	}
	for _, msg := range []string{"source item failed", "source failed"} {
		if failed := recs.find(msg, nil); len(failed) > 0 {
			t.Errorf("records %s in r1: %v", msg, failed)
		}
	}
	for _, src := range basebackupSources {
		wantRecord(t, recs, "source completed", src.match())
		dir := filepath.Join(s.copyDir, "loop", src.id)
		checkBasebackup(t, dir, src)
		tree, err := scanTree(dir, nil)
		must(t, err)
		s.trees[src.id] = tree
		s.checkSpy(t, src)
	}
	s.checkTunnel(t)
}

// checkSpy checks the calls that the spies of the source logged in r1: every program of
// run_on: target is over ssh, through sudo -n -u when run_as works; run_on: local is
// against the tunnel, not over ssh.
func (s *basebackupScenario) checkSpy(t *testing.T, src basebackupSource) {
	t.Helper()
	calls := s.calls(t, src.id)
	if src.local {
		problems := tunnelProblems(calls, s.src.socket, basebackupProgram, true)
		if len(problems) > 0 {
			t.Errorf("loop/%s did not run as run_on: local: %v", src.id, problems)
		}
		return
	}
	if problems := sshProblems(calls, basebackupProgram, true); len(problems) > 0 {
		t.Errorf("loop/%s did not run over ssh: %v", src.id, problems)
	}
	if s.sudo != nil || len(calls) == 0 {
		return
	}
	problems := runAsProblems(calls, s.stand.user, basebackupProgram)
	if len(problems) > 0 {
		t.Errorf("loop/%s did not run through sudo -n -u %s: %v", src.id,
			s.stand.user, problems)
	}
}

// checkTunnel checks that sshd opened a channel to the published port of the source
// cluster for each connection of the programs of the sources of run_on: local. The log
// does not tell the sources apart, so their connections are summed.
func (s *basebackupScenario) checkTunnel(t *testing.T) {
	t.Helper()
	var ids []string
	want := 0
	for _, src := range basebackupSources {
		if src.local {
			ids = append(ids, "loop/"+src.id)
			want += tunnelConnections(s.calls(t, src.id))
		}
	}
	log, err := os.ReadFile(s.sshd.log)
	must(t, err)
	target := fmt.Sprintf("%s port %d", loopback, s.src.port)
	problems := channelProblems(string(log), tcpipRequest, target, want)
	if len(problems) > 0 {
		t.Errorf("%s did not connect through ssh: %v", strings.Join(ids, " and "),
			problems)
	}
}

// checkBasebackup checks the artifacts of the source in its directory dir of a copy
// directory: base.tar or base/ of run_on: target, basebackup/ of run_on: local with the
// archives or with base/, and no other form.
func checkBasebackup(t *testing.T, dir string, src basebackupSource) {
	t.Helper()
	top := dir
	if src.local {
		checkEntry(t, dir, "basebackup", true, true)
		checkEntry(t, dir, "base.tar", false, false)
		checkEntry(t, dir, "base", false, false)
		top = filepath.Join(dir, "basebackup")
	} else {
		checkEntry(t, dir, "basebackup", false, false)
	}
	checkEntry(t, top, "base.tar", false, !src.unpack)
	checkEntry(t, top, "base", src.unpack, src.unpack)
	if src.local {
		checkEntry(t, top, "backup_manifest", false, !src.unpack)
		checkEntry(t, top, "pg_wal.tar", false, !src.unpack)
	}
	if !src.unpack {
		return
	}
	base := filepath.Join(top, "base")
	checkEntry(t, base, "backup_label", false, true)
	checkEntry(t, base, "backup_manifest", false, true)
	found, err := hasSegment(filepath.Join(base, "pg_wal"))
	if err != nil {
		t.Error(err)
	} else if !found {
		t.Errorf("no segment of WAL in %s", filepath.Join(base, "pg_wal"))
	}
}

// hasSegment reports whether the directory dir has a regular file named as a segment
// of WAL.
func hasSegment(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return e.Type().IsRegular() && basebackupSegment.MatchString(e.Name())
	}), nil
}

// checkCopy unpacks the copy of the source from the restored r1, verifies run_on: local
// with pg_verifybackup and starts a cluster on it, which must be consistent and have the
// rows confirmed before the backup.
func (s *basebackupScenario) checkCopy(t *testing.T, src basebackupSource) {
	if s.restored == "" {
		t.Fatal("no restored revision 1")
	}
	dir := filepath.Join(s.restored, "loop", src.id)
	data := s.deploy(t, dir, src)
	if !src.unpack && !checkUnpacked(t, data, src) {
		return
	}
	if src.local {
		s.verify(t, dir, data, src)
	}
	// The server refuses a data directory that others may read.
	must(t, os.Chmod(data, 0o700))
	copied := s.src.startCopy(t, data)
	defer copied.remove(t)
	out := copied.sql(t, basebackupDatabase,
		"SELECT count(*) FROM "+basebackupTable+";\n")
	rows, err := strconv.ParseInt(out, 10, 64)
	must(t, err)
	if rows < s.remembered {
		t.Errorf("%d rows in %s of the copy of loop/%s, want at least %d", rows,
			basebackupTable, src.id, s.remembered)
	}
	if got := copied.sql(t, "postgres", "SELECT pg_is_in_recovery();\n"); got != "f" {
		t.Errorf("the copy of loop/%s is in recovery: %q", src.id, got)
	}
}

// checkUnpacked reports whether the directory data that tar unpacked has backup_label,
// a segment of WAL and, with run_on: target, backup_manifest; it reports each miss.
func checkUnpacked(t *testing.T, data string, src basebackupSource) bool {
	t.Helper()
	names := []string{"backup_label"}
	if !src.local {
		names = append(names, "backup_manifest")
	}
	ok := true
	for _, name := range names {
		if info, err := os.Lstat(filepath.Join(data, name)); err != nil {
			t.Error(err)
			ok = false
		} else if !info.Mode().IsRegular() {
			t.Errorf("%s of the copy of loop/%s is not a regular file", name, src.id)
			ok = false
		}
	}
	found, err := hasSegment(filepath.Join(data, "pg_wal"))
	if err != nil {
		t.Error(err)
	} else if !found {
		t.Errorf("no segment of WAL in %s", filepath.Join(data, "pg_wal"))
	}
	return ok && found && err == nil
}

// deploy returns the data directory of the copy of the source in its restored
// directory dir: base/ of unpack, or a new directory where tar unpacks base.tar and,
// with run_on: local, pg_wal.tar into pg_wal/.
func (s *basebackupScenario) deploy(t *testing.T, dir string,
	src basebackupSource) string {
	t.Helper()
	top := dir
	if src.local {
		top = filepath.Join(dir, "basebackup")
	}
	if src.unpack {
		return filepath.Join(top, "base")
	}
	data := filepath.Join(t.TempDir(), "data")
	must(t, os.Mkdir(data, 0o700))
	output(t, exec.Command(s.tar, "-x", "-f", filepath.Join(top, "base.tar"), "-C", data))
	if src.local {
		output(t, exec.Command(s.tar, "-x", "-f", filepath.Join(top, "pg_wal.tar"), "-C",
			filepath.Join(data, "pg_wal")))
	}
	return data
}

// verify runs pg_verifybackup on the unpacked copy data of a local source before a
// server changes it. The archives keep backup_manifest in dir, unpack moves it into data.
func (s *basebackupScenario) verify(t *testing.T, dir, data string,
	src basebackupSource) {
	t.Helper()
	args := []string{data}
	if !src.unpack {
		args = []string{"-m", filepath.Join(dir, "basebackup", "backup_manifest"), data}
	}
	ctx, cancel := context.WithTimeout(context.Background(), pgCommandTimeout)
	defer cancel()
	out, err := s.src.clientCmd(ctx, "pg_verifybackup", args...).CombinedOutput()
	if err != nil {
		t.Errorf("pg_verifybackup of loop/%s: %v: %s", src.id, err, bytes.TrimSpace(out))
	}
}

// backupTablespace creates a tablespace and runs the backup of r2 with exit code 1.
// local adds <oid>.tar to its archives; the others fail and keep their r1 copies:
// run_on: target in pg_basebackup, localdir in mega-doub.
func (s *basebackupScenario) backupTablespace(t *testing.T) {
	space := filepath.Join(s.base.dir, "space")
	must(t, os.Mkdir(space, 0o700))
	s.src.sql(t, "postgres", fmt.Sprintf("CREATE TABLESPACE %s LOCATION '%s';\n",
		pgIdent(basebackupSpace), strings.ReplaceAll(space, "'", "''")))
	s.src.sql(t, basebackupDatabase, fmt.Sprintf("CREATE TABLE it_spaced (id bigint) "+
		"TABLESPACE %s;\nINSERT INTO it_spaced VALUES (1);\n", pgIdent(basebackupSpace)))
	oid := s.src.sql(t, "postgres", fmt.Sprintf(
		"SELECT oid FROM pg_tablespace WHERE spcname = '%s';\n", basebackupSpace))
	recs := s.backup(t, 2, 1)
	for _, src := range basebackupSources {
		dir := filepath.Join(s.copyDir, "loop", src.id)
		if src.local && !src.unpack {
			wantRecord(t, recs, "source completed", src.match())
			checkBasebackup(t, dir, src)
			checkEntry(t, filepath.Join(dir, "basebackup"), oid+".tar", false, true)
			continue
		}
		failed := recs.find("source failed", src.match())
		if len(failed) == 0 {
			t.Errorf("no record source failed of loop/%s in r2", src.id)
		}
		if src.local {
			want := basebackupTablespaceError + oid
			if msg := firstError(failed); !strings.Contains(msg, want) {
				t.Errorf("error of loop/%s in r2: %q, want %q", src.id, msg, want)
			}
		} else if !hasOutput(recs, src, basebackupSingleTablespace) {
			t.Errorf("no record postgres output of pg_basebackup of loop/%s in r2 "+
				"with %q", src.id, basebackupSingleTablespace)
		}
		got, err := scanTree(dir, nil)
		must(t, err)
		for _, line := range s.trees[src.id].diff(got) {
			t.Errorf("copy of loop/%s after r2: %s", src.id, line)
		}
	}
}

// hasOutput reports whether recs have a record postgres output of pg_basebackup of the
// source whose line holds text.
func hasOutput(recs records, src basebackupSource, text string) bool {
	match := src.match()
	match["program"] = "pg_basebackup"
	for _, rec := range recs.find("postgres output", match) {
		if line, _ := rec["line"].(string); strings.Contains(line, text) {
			return true
		}
	}
	return false
}

// firstError returns the field error of the first of the records, "" without it.
func firstError(recs []map[string]any) string {
	if len(recs) == 0 {
		return ""
	}
	msg, _ := recs[0]["error"].(string)
	return msg
}

// unsetPgEnv removes the variables PG* of the process until the end of the test: pgx
// takes them as defaults, and PGSERVICE, PGREQUIREAUTH or PGOPTIONS break the writer.
func unsetPgEnv(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "PG") {
			// Setenv restores the value at the end of the test.
			t.Setenv(name, "")
			must(t, os.Unsetenv(name))
		}
	}
}

// startWriter connects to the database db of c as the superuser over the socket of c
// and starts the writer of the table; the end of the test stops it.
func startWriter(t *testing.T, c *pgCluster, db, table string) *basebackupWriter {
	t.Helper()
	cfg, err := pgx.ParseConfig(basebackupConnString(c.socket, c.stand.user, db))
	must(t, err)
	connectCtx, connectCancel := context.WithTimeout(context.Background(), pgCallTimeout)
	defer connectCancel()
	conn, err := pgx.ConnectConfig(connectCtx, cfg)
	if err != nil {
		t.Fatalf("connect with pgx to %s: %v", c.name, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &basebackupWriter{cancel: cancel, done: make(chan struct{}),
		first: make(chan struct{})}
	go w.loop(ctx, conn, table)
	t.Cleanup(func() { _, _ = w.stop() })
	return w
}

// loop inserts the rows into the table until ctx is done or an INSERT fails, then
// closes conn.
func (w *basebackupWriter) loop(ctx context.Context, conn *pgx.Conn, table string) {
	defer close(w.done)
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), pgCallTimeout)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	query := "INSERT INTO " + pgIdent(table) + " DEFAULT VALUES RETURNING id"
	for ctx.Err() == nil {
		began := time.Now()
		var id int64
		if err := conn.QueryRow(ctx, query).Scan(&id); err != nil {
			if ctx.Err() == nil {
				w.mu.Lock()
				w.err = err
				w.mu.Unlock()
			}
			return
		}
		w.mu.Lock()
		w.writes = append(w.writes, basebackupWrite{began: began, confirmed: time.Now()})
		if len(w.writes) == 1 {
			close(w.first)
		}
		w.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-time.After(basebackupPause):
		}
	}
}

// count returns the number of the rows confirmed so far.
func (w *basebackupWriter) count() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return int64(len(w.writes))
}

// stop stops the writer, waits for its end and returns its rows and the error that
// stopped it before; a later call returns the same.
func (w *basebackupWriter) stop() ([]basebackupWrite, error) {
	w.cancel()
	<-w.done
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.writes), w.err
}

// writesInside returns how many of the writes began after start and were confirmed
// before end.
func writesInside(writes []basebackupWrite, start, end time.Time) int {
	n := 0
	for _, w := range writes {
		if w.began.After(start) && w.confirmed.Before(end) {
			n++
		}
	}
	return n
}

// basebackupConnString returns the connection string of pgx for the database db as
// the user over the socket in the directory socket, without TLS, which a socket does
// not use.
func basebackupConnString(socket, user, db string) string {
	quote := strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace
	return fmt.Sprintf("host='%s' port=%s user='%s' dbname='%s' sslmode=disable",
		quote(socket), pgPort, quote(user), quote(db))
}
