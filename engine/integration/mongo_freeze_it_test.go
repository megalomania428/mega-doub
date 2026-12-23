//go:build integration && linux

package integration

// cspell:ignore duplicacy EJSON fsynclock inprog mongofsync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/engine/pkg/freezer/mongofsync"
	"github.com/megalomania428/mega-doub/internal/project"
)

const (
	// mongoITDatabase is the database whose documents the copy of r1 must have.
	mongoITDatabase = "it_window"
	// mongoITPending is the collection of the insert that waits in the window of r1.
	mongoITPending = "pending"
	// mongoITTarget is the target of the configuration, local.
	mongoITTarget = "here"
	// mongoITSource is the source files of the data directory of the server.
	mongoITSource = "database"
	// mongoITEnterTimeout is how long rsync of the source may take to reach the gate:
	// it includes Freeze, which waits up to 90 seconds for the writing transactions.
	mongoITEnterTimeout = 2 * time.Minute
	// mongoITWaitTimeout is how long the insert of the window may take to wait for the
	// lock, and then to end after Thaw.
	mongoITWaitTimeout = time.Minute
	// mongoITPoll is the pause between two looks at the gate or the server.
	mongoITPoll = 100 * time.Millisecond
	// mongoITNotRecovered is the error of the source whose freeze marker the recovery
	// has left.
	mongoITNotRecovered = "freeze of a previous run is not recovered"
)

// mongoITPasswordVariable holds the password of mongoAdmin for the env: reference of
// the freezer.
var mongoITPasswordVariable = project.EnvPrefix + "IT_MONGO_ADMIN_PASSWORD"

// mongoITScenario backs up the data directory of a server with the source files of
// mega-doub under the freezer mongo-fsynclock, holds the window with the gate of rsync
// and restores the revisions.
type mongoITScenario struct {
	*megaScenario
	server *mongoServer
	data   string           // data directory of the server on the host
	gate   freezeGate       // the program rsync of the source
	post   string           // file that post of the source creates
	marker string           // freeze marker of the source
	window map[string]int64 // documents of mongoITDatabase in the window of r1
	killed []byte           // content of the freeze marker that the kill of r2 left
	failed int              // revision that the failed backup of r3 created, 0 for none
}

// pendingInsert is an insert of one document into mongoITPending by its own mongosh in
// the background; its comment is the ID of the document.
type pendingInsert struct {
	server *mongoServer
	id     string
	cmd    *exec.Cmd
	out    bytes.Buffer
	done   chan struct{} // closed when cmd has ended
	err    error         // error of Wait of cmd, set before done is closed
}

// mongoITConfigSource is a source of the YAML of mongoITScenario.targets.
type mongoITConfigSource struct {
	ID        string         `yaml:"id"`
	Type      string         `yaml:"type"`
	Paths     []string       `yaml:"paths"`
	Rsync     string         `yaml:"rsync"`
	ExitCodes map[int]string `yaml:"exit_codes"`
	Hooks     struct {
		Post struct {
			Command []string `yaml:"command"`
		} `yaml:"post"`
		Freeze struct {
			Provider string   `yaml:"provider"`
			Hosts    []string `yaml:"hosts"`
			User     string   `yaml:"user"`
			Password string   `yaml:"password"`
		} `yaml:"freeze"`
	} `yaml:"hooks"`
}

// mongoITConfigTarget is a target of the YAML of mongoITScenario.targets.
type mongoITConfigTarget struct {
	Name      string                `yaml:"name"`
	Transport string                `yaml:"transport"`
	Sources   []mongoITConfigSource `yaml:"sources"`
}

// TestMongoFreezeIT backs up the data directory of a server of every version in
// parallel with mega-doub, the source files and the freezer mongo-fsynclock: the window
// holds an insert until Thaw, the restored copy starts as a second server with the
// documents of the window, a killed backup leaves the server locked with its freeze
// marker, a backup that cannot reach the server keeps both, and the next backup
// recovers the freeze.
func TestMongoFreezeIT(t *testing.T) {
	s := newMongoStand(t)
	patched := duplicacyCLI{name: "patched", bin: requireEnv(t, "MEGA_DOUB_IT_PATCHED")}
	rsync := requireProgram(t, "rsync")
	bin := megaDoubBinary(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			t.Parallel()
			newMongoITScenario(t, s, version, bin, patched, rsync).run(t)
		})
	}
}

// newMongoITScenario starts a server of the version on a data directory of the host,
// fills mongoITDatabase and writes the configuration of mega-doub with the gate of
// rsync.
func newMongoITScenario(t *testing.T, s *mongoStand, version, bin string,
	patched duplicacyCLI, rsync string) *mongoITScenario {
	t.Helper()
	data := t.TempDir()
	server := s.startIn(t, version, data)
	server.fill(t, mongoITDatabase, map[string]int{"alpha": 3000, "beta": 1000,
		"empty": 0})
	base := newMegaScenario(t, "mongo"+version, bin, patched,
		[]string{mongoITPasswordVariable + "=" + server.adminPassword},
		[]string{server.adminPassword, server.backupPassword})
	sc := &mongoITScenario{
		megaScenario: base,
		server:       server,
		data:         data,
		gate:         newFreezeGate(t, filepath.Join(base.base.dir, "gate"), rsync),
		post:         filepath.Join(base.base.dir, "post"),
		marker: filepath.Join(base.stateDir, "hooks", mongoITTarget,
			mongoITSource+".freeze"),
	}
	sc.configure(t, sc.targets(server.port))
	return sc
}

// targets returns the YAML of the target here with the source files of the data
// directory: rsync is the gate, whose code 24 of files that vanish during the copy is
// ok, post creates the file post, and the freezer mongo-fsynclock logs in as mongoAdmin
// to the server on the port of loopback.
func (s *mongoITScenario) targets(port int) string {
	// editorconfig-checker-disable
	return fmt.Sprintf(`targets:
  - name: %s
    transport: local
    sources:
      - id: %s
        type: files
        paths: %s
        rsync: %s
        exit_codes:
          24: ok
        hooks:
          post:
            command: %s
          freeze:
            provider: %s
            hosts: %s
            user: %s
            password: %s
`, mongoITTarget, mongoITSource, quoteList([]string{s.data + "/./"}),
		strconv.Quote(s.gate.script), quoteList([]string{"touch", s.post}),
		mongofsync.Provider,
		quoteList([]string{net.JoinHostPort(loopback, strconv.Itoa(port))}),
		strconv.Quote(mongoAdmin), strconv.Quote("env:"+mongoITPasswordVariable))
	// editorconfig-checker-enable
}

// match returns the fields of the records of the source.
func (s *mongoITScenario) match() map[string]string {
	return map[string]string{"target": mongoITTarget, "source": mongoITSource}
}

// run runs the steps of the scenario in order, each a subtest; a failed step ends the
// scenario. A failed test unlocks the server before its removal.
func (s *mongoITScenario) run(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			// A failed step can leave the lock of a backup; without one this fails.
			_, _ = s.server.mongosh(mongoAdmin, "db.fsyncUnlock()")
		}
	})
	steps := []struct {
		name string
		step func(t *testing.T)
	}{
		{name: "init", step: func(t *testing.T) { s.wait(t, s.start(t, "init"), 0) }},
		{name: "r1/backup", step: s.backupWindow},
		{name: "r1/copy", step: s.checkCopy},
		{name: "r2/kill", step: s.backupKilled},
		{name: "r3/unreachable", step: s.backupUnreachable},
		{name: "r4/recover", step: s.backupRecovered},
	}
	for _, st := range steps {
		if !t.Run(st.name, st.step) {
			return
		}
	}
}

// reset closes the gate and removes the file of post before a backup.
func (s *mongoITScenario) reset(t *testing.T) {
	t.Helper()
	s.gate.reset(t)
	if err := os.Remove(s.post); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}

// startBackup starts backup. The end of the subtest opens the gate and, for a backup
// that the subtest left running, cancels the gate first, then kills mega-doub, waits
// for it and the process of the gate and logs its stderr, so that no rsync starts into
// a removed directory.
func (s *mongoITScenario) startBackup(t *testing.T) *megaRun {
	t.Helper()
	run := s.start(t, "backup")
	t.Cleanup(func() {
		unfinished := run.ended.IsZero()
		if unfinished {
			_ = s.gate.stop()
		}
		_ = s.gate.open()
		if !unfinished {
			return
		}
		_ = run.cmd.Process.Kill()
		_ = run.finish()
		if err := s.gate.waitGone(time.Now().Add(megaGoneTimeout)); err != nil {
			t.Error(err)
		}
		t.Logf("stderr of the unfinished backup:\n%s", s.redact(run.stderr.String()))
	})
	return run
}

// waitGate waits until rsync of the source enters the gate, which it does after
// Freeze; a backup that ends before fails the test.
func (s *mongoITScenario) waitGate(t *testing.T, run *megaRun) {
	t.Helper()
	pid := strconv.Itoa(run.cmd.Process.Pid)
	deadline := time.Now().Add(mongoITEnterTimeout)
	for {
		_, err := os.Stat(s.gate.entered)
		switch {
		case err == nil:
			return
		case !errors.Is(err, fs.ErrNotExist):
			t.Fatal(err)
		case processEnded(pid):
			t.Fatalf("mega-doub %s ended before rsync reached the gate", run.command)
		case time.Now().After(deadline):
			t.Fatalf("rsync did not reach the gate in %s", mongoITEnterTimeout)
		}
		time.Sleep(mongoITPoll)
	}
}

// checkMarker checks that the freeze marker of the source exists and names the provider,
// the target and the source, see markerProblem, and returns its content.
func (s *mongoITScenario) checkMarker(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(s.marker)
	must(t, err)
	if err := markerProblem(data); err != nil {
		t.Fatalf("freeze marker %s: %v", s.marker, err)
	}
	return data
}

// markerProblem returns why data is not the freeze marker of the source of
// mongoITScenario with the freezer mongo-fsynclock, or nil.
func markerProblem(data []byte) error {
	var got struct {
		Provider string `json:"provider"`
		Target   string `json:"target"`
		Source   string `json:"source"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		return err
	}
	if got.Provider != mongofsync.Provider || got.Target != mongoITTarget ||
		got.Source != mongoITSource {
		return fmt.Errorf("%s, want %s of %s/%s", data, mongofsync.Provider,
			mongoITTarget, mongoITSource)
	}
	return nil
}

// requireLocked checks with currentOp that fsyncLock holds the server.
func (s *mongoITScenario) requireLocked(t *testing.T) {
	t.Helper()
	got, err := s.server.mongosh(mongoAdmin,
		"print(db.adminCommand({currentOp: 1, $ownOps: true}).fsyncLock === true)")
	must(t, err)
	if got != "true" {
		t.Fatalf("fsyncLock of currentOp = %q, want true", got)
	}
}

// checkFrozen checks the records of a backup that copied the source in a window of the
// freezer: source completed, freezer frozen and one freezer thawed with freeze_ms an
// integer above 0.
func (s *mongoITScenario) checkFrozen(t *testing.T, recs records) {
	t.Helper()
	match := s.match()
	wantRecord(t, recs, "source completed", match)
	match["provider"] = mongofsync.Provider
	wantRecord(t, recs, "freezer frozen", match)
	for _, problem := range thawedProblems(recs, match) {
		t.Error(problem)
	}
}

// thawedProblems returns what is wrong with the records freezer thawed of recs with the
// fields of match: there must be one, with freeze_ms an integer above 0.
func thawedProblems(recs records, match map[string]string) []string {
	var problems []string
	thawed := recs.find("freezer thawed", match)
	if len(thawed) != 1 {
		problems = append(problems, fmt.Sprintf(
			"records freezer thawed with %v: %v, want one", match, thawed))
	}
	for _, rec := range thawed {
		if ms, ok := rec["freeze_ms"].(float64); !ok || ms <= 0 || ms != math.Trunc(ms) {
			problems = append(problems, fmt.Sprintf(
				"freeze_ms %v, want an integer above 0", rec["freeze_ms"]))
		}
	}
	return problems
}

// recordBefore reports whether recs has a record with the message first before every
// record with the message then, and a record with then.
func recordBefore(recs records, first, then string) bool {
	at := func(msg string) int {
		return slices.IndexFunc(recs, func(r record) bool { return r.msg == msg })
	}
	before, after := at(first), at(then)
	return before >= 0 && after > before
}

// noRecords fails the test for every record of recs with one of the messages.
func noRecords(t *testing.T, recs records, step string, messages ...string) {
	t.Helper()
	for _, msg := range messages {
		if found := recs.find(msg, nil); len(found) > 0 {
			t.Errorf("records %s in %s: %v", msg, step, found)
		}
	}
}

// backupWindow runs the backup of r1. In the window, with rsync at the gate, the freeze
// marker exists, the server is locked, the documents of mongoITDatabase are counted and
// an insert waits for the lock; after the gate opens the backup thaws the server and
// creates revision 1, the same insert succeeds, post runs and the marker is gone.
func (s *mongoITScenario) backupWindow(t *testing.T) {
	s.reset(t)
	run := s.startBackup(t)
	s.waitGate(t, run)
	s.checkMarker(t)
	s.requireLocked(t)
	s.window = s.server.counts(t, mongoITDatabase)
	insert := startPendingInsert(t, s.server, "window")
	insert.waitForLock(t)
	must(t, s.gate.open())
	recs, rev := s.finishBackup(t, run, 0)
	if rev != 1 {
		t.Errorf("backup created revision %d, want 1", rev)
	}
	insert.finish(t)
	if got := s.server.counts(t, mongoITDatabase)[mongoITPending]; got != 1 {
		t.Errorf("%d documents in %s after Thaw, want the insert of the window", got,
			mongoITPending)
	}
	s.checkFrozen(t, recs)
	noRecords(t, recs, "r1", "source failed", "freezer failed", "freezer recovered",
		"freezer recovery failed")
	checkEntry(t, filepath.Dir(s.marker), filepath.Base(s.marker), false, false)
	checkEntry(t, s.base.dir, filepath.Base(s.post), false, true)
	requireWrite(t, s.server, writeAllowed)
}

// checkCopy restores revision 1 and starts a second server of the version on the copy
// of the data directory: it has the documents of the window, without the insert that
// waited in it.
func (s *mongoITScenario) checkCopy(t *testing.T) {
	if s.window == nil {
		t.Fatal("no documents of the window of r1")
	}
	restored := s.restore(t, 1)
	copied := s.server.startCopy(t, filepath.Join(restored, mongoITTarget, mongoITSource))
	defer copied.remove(t)
	if got := copied.counts(t, mongoITDatabase); !maps.Equal(got, s.window) {
		t.Errorf("documents of the copy %v, want %v of the window", got, s.window)
	}
}

// backupKilled kills mega-doub with SIGKILL in the window of r2, after the check of the
// marker and of the lock: the processes that it started end, while the server stays
// locked, the marker stays as it was, and post does not run.
func (s *mongoITScenario) backupKilled(t *testing.T) {
	s.reset(t)
	run := s.startBackup(t)
	s.waitGate(t, run)
	s.killed = s.checkMarker(t)
	s.requireLocked(t)
	stats, err := processes()
	must(t, err)
	seen := descendants(stats, run.cmd.Process.Pid)
	killed := time.Now()
	must(t, run.cmd.Process.Kill())
	// The gate, like every program of mega-doub, has a process group of its own and
	// outlives it; cancelled, it ends without rsync.
	must(t, s.gate.stop())
	if code := exitCode(run.finish()); code != -1 {
		t.Errorf("killed backup exited with %d, want -1 of a signal", code)
	}
	if err := awaitGone(seen, killed.Add(megaGoneTimeout)); err != nil {
		t.Error(err)
	}
	got, err := os.ReadFile(s.marker)
	must(t, err)
	if !bytes.Equal(got, s.killed) {
		t.Errorf("freeze marker after the kill = %s, want %s", got, s.killed)
	}
	s.requireLocked(t)
	requireWrite(t, s.server, writeLocked)
	checkEntry(t, s.base.dir, filepath.Base(s.post), false, false)
}

// backupUnreachable runs the backup of r3 with the freezer on a closed port of
// loopback: the recovery of the freeze of r2 cannot reach the server, the source fails
// without a copy and without post, the backup exits with 1, and the server stays
// locked with the same marker.
func (s *mongoITScenario) backupUnreachable(t *testing.T) {
	if s.killed == nil {
		t.Fatal("no freeze marker of the killed backup of r2")
	}
	s.reset(t)
	s.configure(t, s.targets(freePort(t)))
	recs := s.wait(t, s.startBackup(t), 1)
	// The revision holds the copy directory as it is after the failed source.
	var done backupCompleted
	if err := recs.decode("backup completed", &done); err == nil {
		s.failed = done.Revision
	}
	match := s.match()
	match["provider"] = mongofsync.Provider
	failed := recs.find("freezer recovery failed", match)
	if len(failed) != 1 {
		t.Errorf("records freezer recovery failed with %v: %v, want one", match, failed)
	}
	for _, rec := range failed {
		if msg, _ := rec["error"].(string); msg == "" {
			t.Errorf("freezer recovery failed without an error: %v", rec)
		}
	}
	notRecovered := s.match()
	notRecovered["error"] = mongoITNotRecovered
	wantRecord(t, recs, "source failed", notRecovered)
	noRecords(t, recs, "r3", "freezer frozen", "freezer recovered", "source completed")
	checkEntry(t, filepath.Dir(s.gate.entered), filepath.Base(s.gate.entered), false,
		false)
	got, err := os.ReadFile(s.marker)
	must(t, err)
	if !bytes.Equal(got, s.killed) {
		t.Errorf("freeze marker after r3 = %s, want %s", got, s.killed)
	}
	s.requireLocked(t)
	requireWrite(t, s.server, writeLocked)
	checkEntry(t, s.base.dir, filepath.Base(s.post), false, false)
}

// backupRecovered runs the backup of r4 with the freezer on the server again: the
// recovery unlocks the server with freezer recovered before the new freeze, the source
// is copied in a new window with the marker and fsyncLock, the backup exits with 0 and
// a revision after those of r1 and r3, no marker is left, post runs and the server
// takes writes.
func (s *mongoITScenario) backupRecovered(t *testing.T) {
	if len(s.expected) == 0 {
		t.Fatal("no revision of the backup of r1")
	}
	last := max(slices.Max(slices.Collect(maps.Keys(s.expected))), s.failed)
	s.reset(t)
	s.configure(t, s.targets(s.server.port))
	run := s.startBackup(t)
	s.waitGate(t, run)
	s.checkMarker(t)
	s.requireLocked(t)
	must(t, s.gate.open())
	recs, rev := s.finishBackup(t, run, 0)
	if rev <= last {
		t.Errorf("backup created revision %d, want a new one after %d", rev, last)
	}
	match := s.match()
	match["provider"] = mongofsync.Provider
	wantRecord(t, recs, "freezer recovered", match)
	if !recordBefore(recs, "freezer recovered", "freezer frozen") {
		t.Error("no record freezer recovered before freezer frozen")
	}
	s.checkFrozen(t, recs)
	noRecords(t, recs, "r4", "source failed", "freezer failed",
		"freezer recovery failed")
	checkEntry(t, filepath.Dir(s.marker), filepath.Base(s.marker), false, false)
	checkEntry(t, s.base.dir, filepath.Base(s.post), false, true)
	requireWrite(t, s.server, writeAllowed)
}

// startPendingInsert starts the insert of the document id into mongoITPending as
// mongoAdmin without maxTimeMS. The end of the test ends a mongosh that still runs.
func startPendingInsert(t *testing.T, m *mongoServer, id string) *pendingInsert {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), mongoCommandTimeout)
	script := fmt.Sprintf(`const r = db.getSiblingDB(%q).runCommand({insert: %q,
	documents: [{_id: %q}], comment: %[3]q});
print(r.ok === 1 && r.n === 1 ? "ok" : EJSON.stringify(r));`, mongoITDatabase,
		mongoITPending, id)
	p := &pendingInsert{server: m, id: id, cmd: m.shell(ctx, mongoAdmin, script),
		done: make(chan struct{})}
	p.cmd.Stdout, p.cmd.Stderr = &p.out, &p.out
	if err := p.cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	go func() {
		p.err = p.cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		cancel()
		<-p.done
	})
	return p
}

// waitForLock waits until currentOp shows the insert waiting for the lock. An insert
// that ends before, or no wait within mongoITWaitTimeout, fails the test.
func (p *pendingInsert) waitForLock(t *testing.T) {
	t.Helper()
	script := fmt.Sprintf(`const ops = db.adminCommand({currentOp: 1, $all: true}).inprog;
print(ops.filter((o) => o.command && o.command.comment === %q &&
	o.waitingForLock === true).length);`, p.id)
	deadline := time.Now().Add(mongoITWaitTimeout)
	for {
		select {
		case <-p.done:
			t.Fatalf("insert %s ended in the window: %v: %s", p.id, p.err,
				p.server.redact(p.out.String()))
		default:
		}
		got, err := p.server.mongosh(mongoAdmin, script)
		must(t, err)
		if got == "1" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("insert %s does not wait for the lock in %s: %s operations", p.id,
				mongoITWaitTimeout, got)
		}
		time.Sleep(mongoITPoll)
	}
}

// finish waits up to mongoITWaitTimeout for the end of the insert, which must succeed.
func (p *pendingInsert) finish(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(mongoITWaitTimeout):
		t.Fatalf("insert %s does not end in %s after Thaw", p.id, mongoITWaitTimeout)
	}
	if got := strings.TrimSpace(p.out.String()); p.err != nil || got != "ok" {
		t.Fatalf("insert %s: %v: %s", p.id, p.err, p.server.redact(got))
	}
}

func Test_mongoITScenario_targets(t *testing.T) {
	source := mongoITConfigSource{ID: mongoITSource, Type: "files",
		Paths: []string{"/tmp/it's data/./"}, Rsync: "/tmp/work/gate/rsync",
		ExitCodes: map[int]string{24: "ok"}}
	source.Hooks.Post.Command = []string{"touch", "/tmp/work/post"}
	source.Hooks.Freeze.Provider = "mongo-fsynclock"
	source.Hooks.Freeze.Hosts = []string{net.JoinHostPort(loopback, "40001")}
	source.Hooks.Freeze.User = "admin"
	source.Hooks.Freeze.Password = "env:" + mongoITPasswordVariable
	type fields struct {
		data   string
		script string
		post   string
	}
	type args struct {
		port int
	}
	tests := []struct {
		name   string
		fields fields
		args   args
		want   []mongoITConfigTarget
	}{
		{
			name: "port of the server",
			fields: fields{data: "/tmp/it's data", script: "/tmp/work/gate/rsync",
				post: "/tmp/work/post"},
			args: args{port: 40001},
			want: []mongoITConfigTarget{{Name: "here", Transport: "local",
				Sources: []mongoITConfigSource{source}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &mongoITScenario{data: tt.fields.data,
				gate: freezeGate{script: tt.fields.script}, post: tt.fields.post}
			var got struct {
				Targets []mongoITConfigTarget `yaml:"targets"`
			}
			text := s.targets(tt.args.port)
			if err := yaml.Unmarshal([]byte(text), &got); err != nil {
				t.Fatalf("mongoITScenario.targets() is not YAML: %v\n%s", err, text)
			}
			if !reflect.DeepEqual(got.Targets, tt.want) {
				t.Errorf("mongoITScenario.targets() = %+v, want %+v", got.Targets,
					tt.want)
			}
		})
	}
}

func Test_markerProblem(t *testing.T) {
	type args struct {
		data string
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "marker of the source",
			args: args{data: `{"version": 1, "provider": "mongo-fsynclock", ` +
				`"target": "here", "source": "database"}`},
		},
		{
			name: "other source",
			args: args{data: `{"version": 1, "provider": "mongo-fsynclock", ` +
				`"target": "here", "source": "other"}`},
			wantErr: true,
		},
		{
			name: "other provider",
			args: args{data: `{"version": 1, "provider": "postgres-backup", ` +
				`"target": "here", "source": "database"}`},
			wantErr: true,
		},
		{
			name:    "not JSON",
			args:    args{data: "frozen"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := markerProblem([]byte(tt.args.data)); (err != nil) != tt.wantErr {
				t.Errorf("markerProblem() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func Test_thawedProblems(t *testing.T) {
	match := map[string]string{"target": "here", "source": "database",
		"provider": "mongo-fsynclock"}
	thawed := func(ms string) string {
		return `{"msg": "freezer thawed", "target": "here", "source": "database", ` +
			`"provider": "mongo-fsynclock", "freeze_ms": ` + ms + "}\n"
	}
	type args struct {
		out string
	}
	tests := []struct {
		name string
		args args
		want int
	}{
		{name: "one with an integer", args: args{out: thawed("1534")}},
		{name: "none", args: args{out: `{"msg": "freezer frozen"}` + "\n"}, want: 1},
		{name: "two", args: args{out: thawed("3") + thawed("4")}, want: 1},
		{name: "zero", args: args{out: thawed("0")}, want: 1},
		{name: "fraction", args: args{out: thawed("1.5")}, want: 1},
		{name: "string", args: args{out: thawed(`"7"`)}, want: 1},
		{
			name: "other source",
			args: args{out: `{"msg": "freezer thawed", "target": "here", ` +
				`"source": "other", "provider": "mongo-fsynclock", "freeze_ms": 9}` + "\n"},
			want: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := thawedProblems(parseRecords([]byte(tt.args.out)), match)
			if len(got) != tt.want {
				t.Errorf("thawedProblems() = %q, want %d problems", got, tt.want)
			}
		})
	}
}

func Test_recordBefore(t *testing.T) {
	type args struct {
		msgs  []string
		first string
		then  string
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "first before",
			args: args{msgs: []string{"a", "x", "b", "a", "b"}, first: "a", then: "b"},
			want: true,
		},
		{
			name: "then first",
			args: args{msgs: []string{"b", "a", "b"}, first: "a", then: "b"},
		},
		{name: "no first", args: args{msgs: []string{"b"}, first: "a", then: "b"}},
		{name: "no then", args: args{msgs: []string{"a"}, first: "a", then: "b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out strings.Builder
			for _, msg := range tt.args.msgs {
				fmt.Fprintf(&out, "{\"msg\": %q}\n", msg)
			}
			got := recordBefore(parseRecords([]byte(out.String())), tt.args.first,
				tt.args.then)
			if got != tt.want {
				t.Errorf("recordBefore() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_snapshotName(t *testing.T) {
	type args struct {
		name string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "allowed", args: args{name: "it-Mongo_8-1"}, want: "it-Mongo_8-1"},
		{name: "version", args: args{name: "it-mongo7.0-12"}, want: "it-mongo7-0-12"},
		{name: "other characters", args: args{name: "a b/é"}, want: "a-b--"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := snapshotName(tt.args.name); got != tt.want {
				t.Errorf("snapshotName() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_megaScenario_leaks(t *testing.T) {
	s := &megaScenario{secrets: []string{"first-secret", "", "second-secret"}}
	type args struct {
		data string
	}
	tests := []struct {
		name string
		args args
		want []int
	}{
		{name: "none", args: args{data: "the log"}},
		{name: "second", args: args{data: "x second-secret y"}, want: []int{3}},
		{
			name: "both",
			args: args{data: "second-secret first-secret"},
			want: []int{1, 3},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := s.leaks([]byte(tt.args.data)); !slices.Equal(got, tt.want) {
				t.Errorf("megaScenario.leaks() = %v, want %v", got, tt.want)
			}
		})
	}
}
