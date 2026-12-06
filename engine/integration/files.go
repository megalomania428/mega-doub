//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore bwlimit chacha doub duplicacy esac keygen nanos nsec pdeathsig procs
// cspell:ignore setpgid sshd ünïcødé юникод

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// filesSource is the id of the files source of both targets of TestFiles.
const filesSource = "files"

// The variables of the environment of mega-doub that the hooks report. The hooks of the
// target loop name hookListed in env, so on the ssh target they get it and not
// hookHidden, while the local hooks of here inherit both.
const (
	hookListed      = "IT_ENV_LISTED"
	hookHidden      = "IT_ENV_HIDDEN"
	listedValue     = "listed-value"
	hiddenValue     = "hidden-value"
	transferSeconds = 4 // the --bwlimit of loop makes its first transfer last so long
)

// cancelLimit is the longest time from pre of loop to its post when the window of loop
// has failed: a collection that goes on would end its transfer after transferSeconds
// and only then run post, while the failure comes a second after pre.
const cancelLimit = transferSeconds * 3 * time.Second / 4

// editorconfig-checker-disable

// hookScript is the program of every hook of TestFiles, run by sh with the journal and
// the name of the phase of the configuration as its arguments. It appends its call to
// the journal, with the port of the sshd that SSH_CONNECTION names; pre of loop masks
// the content of the file secret next to the script, sets LOOP_LEASE, asks for renew
// every second and prints the secret, and renew of loop fails while the file renew-fail
// is there. The script has no first line #!, which would make the linters of shell
// scripts check it.
const hookScript = `# Hook of TestFiles, see hookScript in files.go.
set -eu
dir="$(dirname "$0")"
line="$(date +%s.%N) phase=${MEGA_DOUB_PHASE:-} target=${MEGA_DOUB_TARGET:-}"
line="${line} source=${MEGA_DOUB_SOURCE:-} run=${MEGA_DOUB_RUN_ID:-}"
line="${line} instance=${MEGA_DOUB_INSTANCE:-} attempt=${MEGA_DOUB_ATTEMPT:-}"
line="${line} lease=${LOOP_LEASE:-} listed=${IT_ENV_LISTED:-}"
line="${line} hidden=${IT_ENV_HIDDEN:-}"
conn="${SSH_CONNECTION:-}"
line="${line} cmd=${2:-} ssh=${conn##* }"
printf '%s\n' "${line}" >>"$1"
case "${MEGA_DOUB_PHASE:-}/${MEGA_DOUB_TARGET:-}/${MEGA_DOUB_SOURCE:-}" in
pre/loop/)
  secret="$(cat "${dir}/secret")"
  printf '%s\n' "::mega-doub::mask ${secret}" \
    "::mega-doub::set LOOP_LEASE=lease-${MEGA_DOUB_RUN_ID}" \
    '::mega-doub::renew-every 1s' "lease ${secret}"
  printf '%s\n' "lease ${secret}" >&2
  ;;
renew/loop/)
  if [ -e "${dir}/renew-fail" ]; then
    echo 'renew refused' >&2
    exit 1
  fi
  ;;
esac
`

// editorconfig-checker-enable

// sshTarget is how the target loop reaches the sshd of the test.
type sshTarget struct {
	port       int
	user       string
	key        string // file of the private key of the client
	knownHosts string
}

// filesConfig is the configuration of mega-doub for TestFiles: the storage of base and
// the targets here, local, and loop, ssh, each with a files source of the same paths.
type filesConfig struct {
	base      storageConfig
	paths     []string // paths of the sources
	hook      []string // command of every hook, the phase of the hook is its last word
	bwlimit   int      // --bwlimit of the source of loop in KiB/s
	ssh       sshTarget
	maxFreeze string // hooks.max_freeze of loop, not set when empty
}

// hookCall is a line of the journal of the hooks: a call of the hook script.
type hookCall struct {
	at       time.Time
	phase    string
	target   string
	source   string
	run      string
	instance string
	attempt  string
	lease    string // LOOP_LEASE that pre of loop sets
	listed   string // value of hookListed
	hidden   string // value of hookHidden
	cmd      string // name of the phase of the configuration, the last argument
	ssh      string // port of the sshd of SSH_CONNECTION, empty outside an ssh session
}

// backupRun is a run of backup to its end.
type backupRun struct {
	recs    records
	stderr  []byte
	code    int
	elapsed time.Duration
	calls   []hookCall // calls of the hooks that the run has added to the journal
}

// filesScenario backs up with mega-doub a tree that the files sources of the targets
// here and loop collect, restores the revisions with the patched duplicacy CLI and
// checks the hooks around the collection.
type filesScenario struct {
	mega      *megaDoub
	cfg       filesConfig
	config    string // file of the configuration
	access    access
	patched   duplicacyCLI
	sshd      *sshServer
	tree      *tree
	copyDir   string
	stateDir  string
	hooks     string // directory of the hook script, its journal and its files
	journal   string
	secret    string                      // value that pre of loop masks
	expected  map[int]map[string]manifest // trees of the paths by revision and path
	runs      map[int]backupRun           // runs of r1 and r2
	revisions map[string]int              // revisions of the other backups
	revision  int                         // newest revision that a backup has created
	killedRun string                      // run ID of the backup that recovery/kill kills
	summary   string                      // file of MEGA_DOUB_IT_SUMMARY, may be empty
	backups   []string                    // times of the backups for the summary
	restores  []string                    // times of the restores for the summary
}

// quoteList returns values as a YAML flow sequence of double-quoted strings.
func quoteList(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = strconv.Quote(v)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// yaml returns the configuration as YAML: base followed by the targets.
func (c filesConfig) yaml() string {
	var b strings.Builder
	b.WriteString(c.base.yaml())
	paths := quoteList(c.paths)
	listed := quoteList([]string{hookListed})
	hook := func(phase string) string {
		return quoteList(slices.Concat(c.hook, []string{phase}))
	}
	b.WriteString("targets:\n  - name: here\n    transport: local\n    sources:\n")
	fmt.Fprintf(&b, "      - id: %s\n        type: files\n", filesSource)
	fmt.Fprintf(&b, "        paths: %s\n", paths)
	b.WriteString("        args: ['-a', '--delete']\n        hooks:\n")
	for _, phase := range []string{"pre", "post"} {
		fmt.Fprintf(&b, "          %s:\n            command: %s\n", phase,
			hook(phase))
		fmt.Fprintf(&b, "            run_on: local\n            env: %s\n", listed)
	}
	b.WriteString("  - name: loop\n    transport: ssh\n")
	fmt.Fprintf(&b, "    host: %s\n", strconv.Quote(loopback))
	fmt.Fprintf(&b, "    port: %d\n", c.ssh.port)
	fmt.Fprintf(&b, "    user: %s\n", strconv.Quote(c.ssh.user))
	b.WriteString("    auth: ['key']\n")
	fmt.Fprintf(&b, "    key: %s\n", strconv.Quote("file:"+c.ssh.key))
	fmt.Fprintf(&b, "    known_hosts: %s\n", strconv.Quote(c.ssh.knownHosts))
	b.WriteString("    hooks:\n")
	if c.maxFreeze != "" {
		fmt.Fprintf(&b, "      max_freeze: %s\n", c.maxFreeze)
	}
	for _, phase := range []string{"pre", "renew", "post"} {
		fmt.Fprintf(&b, "      %s:\n        command: %s\n", phase, hook(phase))
		fmt.Fprintf(&b, "        env: %s\n", listed)
		if phase == "renew" {
			// The timeout must be below the interval of 1s that pre asks for.
			b.WriteString("        timeout: 500ms\n")
		}
	}
	b.WriteString("    sources:\n")
	fmt.Fprintf(&b, "      - id: %s\n        type: files\n", filesSource)
	fmt.Fprintf(&b, "        paths: %s\n", paths)
	fmt.Fprintf(&b, "        args: ['-a', '--delete', '--bwlimit=%d']\n", c.bwlimit)
	b.WriteString("        hooks:\n")
	for _, phase := range []string{"pre", "post"} {
		fmt.Fprintf(&b, "          %s:\n            command: %s\n", phase,
			hook(phase))
	}
	return b.String()
}

// parseUnix reads the time of date +%s.%N: Unix seconds and nine digits of
// nanoseconds.
func parseUnix(s string) (time.Time, error) {
	sec, nsec, ok := strings.Cut(s, ".")
	if !ok || len(nsec) != 9 {
		return time.Time{}, fmt.Errorf("time %q is not seconds.nanoseconds", s)
	}
	secs, err := strconv.ParseInt(sec, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	nanos, err := strconv.ParseInt(nsec, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(secs, nanos), nil
}

// parseJournal reads the calls of the journal of the hooks in the order of its lines. A
// last line without a newline is still being written and is left out.
func parseJournal(data []byte) ([]hookCall, error) {
	var calls []hookCall
	for line := range strings.Lines(string(data)) {
		if !strings.HasSuffix(line, "\n") {
			break
		}
		words := strings.Fields(line)
		if len(words) == 0 {
			continue
		}
		at, err := parseUnix(words[0])
		if err != nil {
			return nil, fmt.Errorf("journal line %q: %w", line, err)
		}
		c := hookCall{at: at}
		fields := map[string]*string{"phase": &c.phase, "target": &c.target,
			"source": &c.source, "run": &c.run, "instance": &c.instance,
			"attempt": &c.attempt, "lease": &c.lease, "listed": &c.listed,
			"hidden": &c.hidden, "cmd": &c.cmd, "ssh": &c.ssh}
		for _, word := range words[1:] {
			key, value, ok := strings.Cut(word, "=")
			field := fields[key]
			if !ok || field == nil {
				return nil, fmt.Errorf("journal line %q: unknown word %q", line, word)
			}
			*field = value
		}
		calls = append(calls, c)
	}
	return calls, nil
}

// find returns the records with the message msg whose string fields have the values of
// match, as maps of the fields; an empty value also matches a record without the field.
func (r records) find(msg string, match map[string]string) []map[string]any {
	var found []map[string]any
	for _, rec := range r {
		if rec.msg != msg {
			continue
		}
		var fields map[string]any
		if json.Unmarshal(rec.raw, &fields) != nil {
			continue
		}
		if matches(fields, match) {
			found = append(found, fields)
		}
	}
	return found
}

// matches reports whether the string fields have the values of match; an empty value
// also matches a missing field.
func matches(fields map[string]any, match map[string]string) bool {
	for key, want := range match {
		value, present := fields[key]
		if !present && want == "" {
			continue
		}
		s, ok := value.(string)
		if !ok || s != want {
			return false
		}
	}
	return true
}

// recordTime returns the field time of a record.
func recordTime(fields map[string]any) (time.Time, error) {
	s, _ := fields["time"].(string)
	return time.Parse(time.RFC3339Nano, s)
}

// exitCode returns the exit code of a finished run: 0 without an error, the code of an
// *exec.ExitError, which is -1 for a process that a signal has ended, and -1 otherwise.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

// indexCall returns the index of the first call of the phase, the target and the source
// in calls, or -1; an empty target matches any target.
func indexCall(calls []hookCall, phase, target, source string) int {
	return slices.IndexFunc(calls, func(c hookCall) bool {
		return c.phase == phase && (target == "" || c.target == target) &&
			c.source == source
	})
}

// buildTree writes revision 1 of the data of the sources into root: the paths alpha and
// beta, 10 to 20 MiB in all, with the kinds of the synthetic files of the scenario of
// the storages in a smaller volume and without *.part files.
func buildTree(t *testing.T, root string) *tree {
	t.Helper()
	tr := &tree{root: root, rev: 1}
	tr.write(t, file{rel: "alpha/random.bin", data: randomBytes(11, 8<<20)})
	tr.write(t, file{rel: "alpha/zero.bin", data: make([]byte, 1<<20)})
	sizes := rand.New(chacha(12))
	content := chacha(13)
	for i := range 100 {
		data := make([]byte, sizes.IntN(4<<10+1))
		_, _ = content.Read(data)
		tr.write(t, file{rel: fmt.Sprintf("alpha/small/%03d.dat", i), data: data})
	}
	tr.write(t, file{rel: "alpha/empty.txt"})
	tr.mkdir(t, "alpha/empty-dir")
	tr.write(t, file{rel: "alpha/deep/a/b/c/d/e/f/g/leaf.txt", data: []byte("leaf\n")})
	tr.write(t, file{rel: "alpha/with space.txt", data: []byte("space\n")})
	tr.write(t, file{rel: "alpha/ünïcødé юникод.txt", data: []byte("unicode\n")})
	tr.write(t, file{rel: "alpha/-leading-dash.txt", data: []byte("dash\n")})
	long := strings.Repeat("n", 251) + ".txt"
	tr.write(t, file{rel: "alpha/" + long, data: []byte("long\n")})
	tr.write(t, file{rel: "alpha/private.txt", data: []byte("private\n"), mode: 0o600})
	tr.write(t, file{rel: "alpha/run.sh", data: []byte("echo run\n"), mode: 0o755})
	tr.symlink(t, link{rel: "alpha/link-relative", target: "small/000.dat"})
	tr.symlink(t, link{rel: "alpha/link-dangling", target: "missing/target"})
	tr.write(t, file{rel: "beta/random.bin", data: randomBytes(14, 4<<20)})
	tr.write(t, file{rel: "beta/notes.txt", data: []byte("notes\n")})
	return tr
}

// newFilesScenario checks the programs, starts sshd, builds the tree and writes the
// configuration of mega-doub into a temporary directory of the test, which holds the
// copy and the state directories and the storage too.
func newFilesScenario(t *testing.T) *filesScenario {
	t.Helper()
	requireProgram(t, "rsync")
	requireProgram(t, "ssh")
	keygen := requireProgram(t, "ssh-keygen")
	sshd := sshdProgram(t)
	patched := duplicacyCLI{name: "patched", bin: requireEnv(t, "MEGA_DOUB_IT_PATCHED")}
	server := startSSHD(t, sshd, keygen)
	id := fmt.Sprintf("it-files-%d-%d", time.Now().UnixNano(), os.Getpid())
	password := "fake-" + id + "-password"
	work := t.TempDir()
	hooks := t.TempDir()
	s := &filesScenario{
		patched:   patched,
		sshd:      server,
		tree:      buildTree(t, t.TempDir()),
		copyDir:   filepath.Join(work, "copy"),
		stateDir:  filepath.Join(work, "state"),
		hooks:     hooks,
		journal:   filepath.Join(hooks, "journal"),
		secret:    "masked-" + strconv.FormatUint(rand.Uint64(), 36),
		config:    filepath.Join(work, "mega-doub.yaml"),
		expected:  map[int]map[string]manifest{},
		runs:      map[int]backupRun{},
		revisions: map[string]int{},
		summary:   os.Getenv("MEGA_DOUB_IT_SUMMARY"),
	}
	script := filepath.Join(hooks, "hook.sh")
	must(t, os.WriteFile(script, []byte(hookScript), 0o644))
	must(t, os.WriteFile(filepath.Join(hooks, "secret"), []byte(s.secret), 0o600))
	paths := []string{s.tree.abs("alpha"), s.tree.abs("beta")}
	s.cfg = filesConfig{
		base: storageConfig{dir: work, url: filepath.Join(work, "storage"),
			snapshotID: id},
		paths: paths,
		hook:  []string{"sh", script, s.journal},
		ssh: sshTarget{port: server.port, user: server.user, key: server.clientKey,
			knownHosts: server.knownHosts},
	}
	var size int64
	for _, m := range s.scanPaths(t) {
		size += m.totals().bytes
	}
	s.cfg.bwlimit = int(max(1, size/1024/transferSeconds))
	s.writeConfig(t, s.cfg)
	// An empty variable of global.retry counts as unset.
	megaEnv := []string{passwordVariable + "=" + password, "MAX_RETRIES_TIME=",
		"BACKOFF_INITIAL=", "BACKOFF_STEP=", "BACKOFF_STEP_ATTEMPTS=", "BACKOFF_CAP=",
		hookListed + "=" + listedValue, hookHidden + "=" + hiddenValue}
	cliEnv := []string{"DUPLICACY_PASSWORD=" + password}
	// The local hooks of here must not see an ssh session of the caller of the test.
	env := slices.DeleteFunc(environ(megaEnv...), func(v string) bool {
		return strings.HasPrefix(v, "SSH_CONNECTION=")
	})
	s.mega = &megaDoub{bin: megaDoubBinary(t), config: s.config,
		env: env, vars: megaEnv, commands: &commandLog{}}
	s.access = access{snapshotID: id, url: s.cfg.base.url, env: environ(cliEnv...),
		vars: cliEnv, commands: &commandLog{}}
	return s
}

// writeConfig writes cfg into the configuration file.
func (s *filesScenario) writeConfig(t *testing.T, cfg filesConfig) {
	t.Helper()
	must(t, os.WriteFile(s.config, []byte(cfg.yaml()), 0o600))
}

// run runs the steps of the scenario, each a subtest. A failed backup stops the
// scenario, since the later steps depend on it, while the checks and the restores do
// not stop it. The summary line is written also after a failure.
func (s *filesScenario) run(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { s.writeSummary(t) })
	step := func(name string, f func(t *testing.T)) {
		if !t.Run(name, f) {
			t.FailNow()
		}
	}
	step("init", func(t *testing.T) {
		_, err := s.mega.run("init")
		must(t, err)
	})
	step("r1/backup", func(t *testing.T) { s.backup(t, 1) })
	t.Run("r1/hooks", s.checkHooks)
	t.Run("r1/records", s.checkRecords)
	t.Run("r1/restore", func(t *testing.T) { s.restore(t, "r1", 1, s.expected[1]) })
	step("r2/backup", func(t *testing.T) { s.backup(t, 2) })
	t.Run("r2/restore", func(t *testing.T) { s.restore(t, "r2", 2, s.expected[2]) })
	step("fail-closed/renew", s.failRenew)
	step("fail-closed/max-freeze", s.exceedFreeze)
	step("recovery/kill", s.kill)
	step("recovery/backup", s.recover)
	step("stray/backup", s.stray)
	t.Run("stray/restore", s.restoreStray)
}

// writeSummary writes the times of the backups and of the restores as one line into the
// log of the test and into the file that scripts/tests/integration.sh prints.
func (s *filesScenario) writeSummary(t *testing.T) {
	line := fmt.Sprintf("files backups: %s; restores: %s", strings.Join(s.backups, ", "),
		strings.Join(s.restores, ", "))
	t.Log(line)
	if s.summary == "" {
		return
	}
	f, err := os.OpenFile(s.summary, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Errorf("summary: %v", err)
		return
	}
	if _, err = fmt.Fprintln(f, line); err != nil {
		_ = f.Close()
		t.Errorf("summary: %v", err)
		return
	}
	if err = f.Close(); err != nil {
		t.Errorf("summary: %v", err)
	}
}

// scanPaths describes the trees of the paths of the sources, keyed by the path.
func (s *filesScenario) scanPaths(t *testing.T) map[string]manifest {
	t.Helper()
	trees := map[string]manifest{}
	for _, p := range s.cfg.paths {
		m, err := scanTree(p, nil)
		must(t, err)
		trees[p] = m
	}
	return trees
}

// calls returns the calls of the journal of the hooks.
func (s *filesScenario) calls(t *testing.T) []hookCall {
	t.Helper()
	data, err := os.ReadFile(s.journal)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	must(t, err)
	calls, err := parseJournal(data)
	must(t, err)
	return calls
}

// startBackup starts backup with JSON log records in its own process group, so that
// the group can be killed. Its stderr goes into the buffer, to be read after Wait.
func (s *filesScenario) startBackup(t *testing.T) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	cmd := exec.Command(s.mega.bin, "--config", s.config, "--log-format", "json",
		"backup")
	cmd.Env = s.mega.env
	// The panic of -timeout skips the cleanups, so the death of the test binary kills
	// the backup; Go ends no thread of the tests before the binary exits.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	// A program that mega-doub starts and that keeps stderr open must not hold Wait.
	cmd.WaitDelay = 10 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	must(t, cmd.Start())
	return cmd, &stderr
}

// runBackup runs backup to its end and adds its time to the summary under label.
func (s *filesScenario) runBackup(t *testing.T, label string) backupRun {
	t.Helper()
	offset := len(s.calls(t))
	start := time.Now()
	cmd, stderr := s.startBackup(t)
	err := cmd.Wait()
	run := backupRun{elapsed: time.Since(start).Round(time.Millisecond),
		code: exitCode(err)}
	if run.code < 0 {
		t.Fatalf("backup: %v: %s", err, stderr.Bytes())
	}
	run.stderr = stderr.Bytes()
	run.recs = parseRecords(run.stderr)
	run.calls = s.calls(t)[offset:]
	s.backups = append(s.backups, fmt.Sprintf("%s %s", label, run.elapsed))
	return run
}

// want returns the first record of run with the message msg and the fields of match,
// or reports its absence.
func (s *filesScenario) want(t *testing.T, run backupRun, msg string,
	match map[string]string) map[string]any {
	t.Helper()
	found := run.recs.find(msg, match)
	if len(found) == 0 {
		t.Errorf("no record %q with %v", msg, match)
		return nil
	}
	return found[0]
}

// compare compares the trees of the paths under <root>/<target>/files for the targets,
// both without any, with want, the trees of the paths keyed by the path.
func (s *filesScenario) compare(t *testing.T, root string, want map[string]manifest,
	targets ...string) {
	t.Helper()
	if len(targets) == 0 {
		targets = []string{"here", "loop"}
	}
	reported := 0
	for _, target := range targets {
		for _, p := range s.cfg.paths {
			dir := filepath.Join(root, target, filesSource, p)
			got, err := scanTree(dir, nil)
			if err != nil {
				t.Error(err)
				continue
			}
			for _, line := range want[p].diff(got) {
				if reported == maxDiff {
					t.Error("and more differences")
					return
				}
				reported++
				t.Errorf("%s: %s", dir, line)
			}
		}
	}
}

// editR2 makes revision 2 of the tree: a changed, an added and a removed file.
func (s *filesScenario) editR2(t *testing.T) {
	t.Helper()
	s.tree.rev = 2
	s.tree.patch(t, patch{rel: "alpha/random.bin", offset: 4 << 20,
		data: randomBytes(15, 1<<20)})
	s.tree.write(t, file{rel: "beta/added.txt", data: []byte("added in r2\n")})
	s.tree.remove(t, "alpha/small/050.dat")
}

// backup builds revision n of the tree, backs it up with exit code 0, checks the layout
// of the copy directory and keeps the trees that the restore of the revision must
// reproduce.
func (s *filesScenario) backup(t *testing.T, n int) {
	t.Helper()
	if n == 2 {
		s.editR2(t)
	}
	want := s.scanPaths(t)
	run := s.runBackup(t, fmt.Sprintf("r%d", n))
	if run.code != 0 {
		t.Fatalf("backup exited with %d, want 0:\n%s", run.code, run.stderr)
	}
	var got backupCompleted
	must(t, run.recs.decode("backup completed", &got))
	if got.Revision != n {
		t.Fatalf("backup created revision %d, want %d", got.Revision, n)
	}
	s.revision = got.Revision
	s.compare(t, s.copyDir, want)
	if n == 2 {
		for _, target := range []string{"here", "loop"} {
			removed := filepath.Join(s.copyDir, target, filesSource,
				s.tree.abs("alpha/small/050.dat"))
			if _, err := os.Lstat(removed); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s: removed from the tree, but %v", removed, err)
			}
		}
	}
	s.expected[n] = want
	s.runs[n] = run
}

// runID returns run_id of the record collection started of run.
func (s *filesScenario) runID(t *testing.T, run backupRun) string {
	t.Helper()
	rec := s.want(t, run, "collection started", nil)
	id, _ := rec["run_id"].(string)
	if id == "" {
		t.Fatalf("collection started without run_id: %v", rec)
	}
	return id
}

// checkHooks checks the calls of the hooks in r1: the order of the phases of loop and
// of its source and of the source of here, renew at least twice, post after the end of
// the transfer, the variables of mega-doub, set and env, and the mask of pre of loop.
func (s *filesScenario) checkHooks(t *testing.T) {
	run := s.runs[1]
	id := s.runID(t, run)
	port := strconv.Itoa(s.sshd.port)
	for _, c := range run.calls {
		if c.run != id || c.instance == "" || c.attempt != "1" {
			t.Errorf("call %+v: want run %s, an instance and attempt 1", c, id)
		}
		if c.cmd != c.phase {
			t.Errorf("call %+v: the command is of the phase %q, want %q", c, c.cmd,
				c.phase)
		}
		// Only the hooks of loop and of its source run in a session of the sshd.
		if want := map[string]string{"here": "", "loop": port}[c.target]; c.ssh != want {
			t.Errorf("call %+v: SSH_CONNECTION names port %q, want %q", c, c.ssh, want)
		}
	}
	var here, loop []hookCall
	for _, c := range run.calls {
		switch c.target {
		case "here":
			here = append(here, c)
		case "loop":
			loop = append(loop, c)
		default:
			t.Errorf("call of an unknown target: %+v", c)
		}
	}
	if len(here) != 2 || indexCall(here, "pre", "", filesSource) != 0 ||
		indexCall(here, "post", "", filesSource) != 1 {
		t.Errorf("calls of here %+v, want pre and post of its source", here)
	}
	for _, c := range here {
		if c.listed != listedValue || c.hidden != hiddenValue {
			t.Errorf("local hook %+v does not inherit the environment", c)
		}
	}
	targetPre := indexCall(loop, "pre", "", "")
	sourcePre := indexCall(loop, "pre", "", filesSource)
	sourcePost := indexCall(loop, "post", "", filesSource)
	targetPost := indexCall(loop, "post", "", "")
	if targetPre != 0 || sourcePre <= targetPre || sourcePost <= sourcePre ||
		targetPost != len(loop)-1 || targetPost <= sourcePost {
		t.Errorf("calls of loop %+v, want pre of the target, pre and post of the "+
			"source, post of the target", loop)
	}
	renewals := 0
	for i, c := range loop {
		if c.phase == "renew" {
			renewals++
			if c.source != "" || i < targetPre || i > targetPost {
				t.Errorf("renew %+v outside the window of loop", c)
			}
		}
		if c.source == "" && (c.listed != listedValue || c.hidden != "") {
			t.Errorf("hook %+v of loop: want %s=%s and no %s", c, hookListed,
				listedValue, hookHidden)
		}
		want := "lease-" + id
		if i == targetPre {
			want = ""
		}
		if c.lease != want {
			t.Errorf("hook %+v of loop: LOOP_LEASE %q, want %q", c, c.lease, want)
		}
	}
	if renewals < 2 {
		t.Errorf("renew of loop ran %d times, want at least 2", renewals)
	}
	s.checkPostAfterTransfer(t, run, here, loop)
	if bytes.Contains(run.stderr, []byte(s.secret)) {
		t.Errorf("the output of mega-doub holds the masked value %s", s.secret)
	}
	for _, stream := range []string{"stdout", "stderr"} {
		s.want(t, run, "hook output", map[string]string{"target": "loop", "source": "",
			"phase": "pre", "stream": stream, "line": "lease ***"})
	}
}

// checkPostAfterTransfer checks that the hooks post of the sources and of loop start
// after the record rsync stats of their target, which ends the transfer.
func (s *filesScenario) checkPostAfterTransfer(t *testing.T, run backupRun, here,
	loop []hookCall) {
	t.Helper()
	posts := map[string][]hookCall{"here": here, "loop": loop}
	for target, calls := range posts {
		rec := s.want(t, run, "rsync stats", map[string]string{"target": target,
			"source": filesSource})
		if rec == nil {
			continue
		}
		end, err := recordTime(rec)
		if err != nil {
			t.Errorf("time of rsync stats of %s: %v", target, err)
			continue
		}
		for _, c := range calls {
			if c.phase == "post" && c.at.Before(end) {
				t.Errorf("post %+v of %s starts before the end of the transfer at %s",
					c, target, end.Format(time.RFC3339Nano))
			}
		}
	}
}

// checkRecords checks the records of the sources in r1.
func (s *filesScenario) checkRecords(t *testing.T) {
	run := s.runs[1]
	for _, side := range []string{"local", "remote"} {
		s.want(t, run, "rsync version", map[string]string{"target": "loop",
			"source": filesSource, "side": side})
	}
	s.want(t, run, "rsync version", map[string]string{"target": "here",
		"source": filesSource, "side": "local"})
	remote := run.recs.find("rsync version", map[string]string{"target": "here",
		"side": "remote"})
	if len(remote) > 0 {
		t.Errorf("rsync version of the remote side of the local target here: %v", remote)
	}
	for _, target := range []string{"here", "loop"} {
		match := map[string]string{"target": target, "source": filesSource}
		s.want(t, run, "rsync stats", match)
		s.want(t, run, "source completed", match)
	}
}

// restore restores the revision rev with the patched CLI into a new empty directory and
// compares the trees of the paths of the targets, both without any, with want.
func (s *filesScenario) restore(t *testing.T, label string, rev int,
	want map[string]manifest, targets ...string) string {
	t.Helper()
	if want == nil {
		t.Fatalf("no trees of revision %d", rev)
	}
	repo := s.patched.open(t, s.access)
	start := time.Now()
	_, err := repo.run("restore", "-r", strconv.Itoa(rev), "-ignore-owner")
	elapsed := time.Since(start).Round(time.Millisecond)
	s.restores = append(s.restores, fmt.Sprintf("%s %s", label, elapsed))
	must(t, err)
	s.compare(t, repo.dir, want, targets...)
	return repo.dir
}

// dropCopy removes the copy and the partial files of loop, so that the next backup
// transfers its tree again for transferSeconds under --bwlimit.
func (s *filesScenario) dropCopy(t *testing.T) {
	t.Helper()
	must(t, os.RemoveAll(filepath.Join(s.copyDir, "loop")))
	must(t, os.RemoveAll(filepath.Join(s.stateDir, "rsync-partial", "loop")))
}

// completed returns the revision of the record "backup completed" of run, which must
// be the one after the newest revision.
func (s *filesScenario) completed(t *testing.T, run backupRun) int {
	t.Helper()
	var got backupCompleted
	must(t, run.recs.decode("backup completed", &got))
	if got.Revision != s.revision+1 {
		t.Fatalf("backup created revision %d, want %d", got.Revision, s.revision+1)
	}
	s.revision = got.Revision
	return got.Revision
}

// checkFailedLoop checks a backup in which the window of loop has ended fail-closed:
// exit code 1, the record msg of loop, post of loop soon after its pre, which shows that
// the collection of loop was cancelled, no completed source of loop, the source of here
// completed and a new revision that the restore with the patched CLI returns with the
// tree of here.
func (s *filesScenario) checkFailedLoop(t *testing.T, label string, run backupRun,
	msg string) {
	t.Helper()
	if run.code != 1 {
		t.Errorf("backup exited with %d, want 1:\n%s", run.code, run.stderr)
	}
	s.want(t, run, msg, map[string]string{"target": "loop", "source": ""})
	pre := indexCall(run.calls, "pre", "loop", "")
	post := indexCall(run.calls, "post", "loop", "")
	switch {
	case pre < 0 || post < 0:
		t.Errorf("want pre and post of loop in the calls %+v", run.calls)
	case run.calls[post].at.Sub(run.calls[pre].at) > cancelLimit:
		t.Errorf("post of loop starts %s after its pre, want at most %s: the "+
			"collection of loop was not cancelled", run.calls[post].at.Sub(
			run.calls[pre].at), cancelLimit)
	}
	if done := run.recs.find("source completed", map[string]string{"target": "loop",
		"source": filesSource}); len(done) > 0 {
		t.Errorf("source loop/%s completed in a window that has failed: %v",
			filesSource, done)
	}
	s.want(t, run, "source completed", map[string]string{"target": "here",
		"source": filesSource})
	rev := s.completed(t, run)
	s.restore(t, label, rev, s.expected[2], "here")
}

// failRenew lets renew of loop fail during the transfer.
func (s *filesScenario) failRenew(t *testing.T) {
	s.dropCopy(t)
	flag := filepath.Join(s.hooks, "renew-fail")
	must(t, os.WriteFile(flag, nil, 0o600))
	t.Cleanup(func() {
		if err := os.Remove(flag); err != nil {
			t.Error(err)
		}
	})
	run := s.runBackup(t, "fail-closed/renew")
	s.checkFailedLoop(t, "fail-closed/renew", run, "lease renewal failed")
}

// exceedFreeze sets max_freeze of loop to 1s, shorter than its transfer.
func (s *filesScenario) exceedFreeze(t *testing.T) {
	s.dropCopy(t)
	cfg := s.cfg
	cfg.maxFreeze = "1s"
	s.writeConfig(t, cfg)
	t.Cleanup(func() { s.writeConfig(t, s.cfg) })
	run := s.runBackup(t, "fail-closed/max-freeze")
	s.checkFailedLoop(t, "fail-closed/max-freeze", run, "freeze window exceeded")
}

// kill kills the process group of a backup with SIGKILL during the transfer of loop,
// after its first renew and the start of rsync by sshd, waits up to 30 seconds for the
// end of the processes that the backup and sshd have started, and checks that the
// markers of loop stay.
func (s *filesScenario) kill(t *testing.T) {
	s.dropCopy(t)
	offset := len(s.calls(t))
	cmd, stderr := s.startBackup(t)
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()
	// The processes seen while the backup runs, by process ID: a program of a backup
	// that has exited has another parent and is no longer found below it.
	seen := map[int]procStat{}
	// Whether a process rsync has run below sshd: the transfer of loop goes by ssh.
	viaSSH := false
	note := func() error {
		stats, err := processes()
		for _, p := range descendants(stats, cmd.Process.Pid, s.sshd.pid()) {
			seen[p.pid] = p
		}
		for _, p := range descendants(stats, s.sshd.pid()) {
			viaSSH = viaSSH || p.name == "rsync"
		}
		return err
	}
	// killGroup kills the group of the backup and waits up to 30 seconds after the
	// signal for the end of the processes seen, which write into the temporary
	// directories of the test.
	killGroup := func() error {
		err := note()
		killed := time.Now()
		// The group outlives a backup that has exited by itself while a process of the
		// group runs; the ID of a group is not reused before its last process ends.
		if kill := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); kill != nil &&
			!errors.Is(kill, syscall.ESRCH) {
			err = errors.Join(err, kill)
		}
		<-exited
		procs := slices.Collect(maps.Values(seen))
		return errors.Join(err, awaitGone(procs, killed.Add(30*time.Second)))
	}
	awaited := false
	t.Cleanup(func() {
		if !awaited {
			if err := killGroup(); err != nil {
				t.Error(err)
			}
		}
	})
	deadline := time.Now().Add(60 * time.Second)
	for {
		must(t, note())
		calls := s.calls(t)[offset:]
		if i := indexCall(calls, "renew", "loop", ""); i >= 0 && viaSSH {
			s.killedRun = calls[i].run
			break
		}
		select {
		case <-exited:
			t.Fatalf("backup ended before renew of loop and rsync below sshd: %v:\n%s",
				waitErr, stderr.Bytes())
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("no renew of loop and rsync below sshd within 60s")
		}
	}
	awaited = true
	must(t, killGroup())
	for _, marker := range []string{"loop.json", "loop/files.json"} {
		_, err := os.Stat(filepath.Join(s.stateDir, "hooks", filepath.FromSlash(marker)))
		must(t, err)
	}
}

// recover runs the backup after the killed one: it runs post of the markers of loop
// with MEGA_DOUB_PHASE=recovery before any pre, collects both sources of both targets
// anew, so that the copy has the tree of r2 again, exits with 0 and leaves no marker.
func (s *filesScenario) recover(t *testing.T) {
	run := s.runBackup(t, "recovery/backup")
	if run.code != 0 {
		t.Errorf("backup exited with %d, want 0:\n%s", run.code, run.stderr)
	}
	s.completed(t, run)
	for _, source := range []string{filesSource, ""} {
		s.want(t, run, "marker recovered", map[string]string{"target": "loop",
			"source": source})
	}
	source := indexCall(run.calls, "recovery", "loop", filesSource)
	target := indexCall(run.calls, "recovery", "loop", "")
	last := -1
	if source < 0 || target < 0 || source > target {
		t.Errorf("calls %+v, want recovery of the source of loop, then of loop",
			run.calls)
	}
	for i, c := range run.calls {
		if c.phase != "recovery" {
			continue
		}
		last = max(last, i)
		if c.run != s.killedRun || c.cmd != "post" {
			t.Errorf("recovery %+v: want the run %s and the command of post",
				c, s.killedRun)
		}
	}
	if target >= 0 && run.calls[target].lease != "lease-"+s.killedRun {
		t.Errorf("recovery %+v: want LOOP_LEASE of the killed run", run.calls[target])
	}
	s.checkRecollected(t, run, last)
	s.compare(t, s.copyDir, s.expected[2])
	err := filepath.WalkDir(filepath.Join(s.stateDir, "hooks"),
		func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				t.Errorf("marker %s is left", p)
			}
			return err
		})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Error(err)
	}
}

// checkRecollected checks that the calls of run after the index last, the last call of
// recovery, collect anew: pre and then post of loop and of the sources of both targets,
// in a new run, and the record source completed of both targets.
func (s *filesScenario) checkRecollected(t *testing.T, run backupRun, last int) {
	t.Helper()
	after := run.calls[last+1:]
	for _, c := range run.calls[:last+1] {
		if c.phase == "pre" {
			t.Errorf("pre %+v before the last recovery, want recovery first", c)
		}
	}
	for _, id := range [][2]string{{"loop", ""}, {"here", filesSource},
		{"loop", filesSource}} {
		pre := indexCall(after, "pre", id[0], id[1])
		if pre < 0 {
			t.Errorf("no pre of %s/%s after the recovery: %+v", id[0], id[1], after)
			continue
		}
		if after[pre].run == s.killedRun {
			t.Errorf("pre %+v is of the killed run, want a new run", after[pre])
		}
		if indexCall(after[pre+1:], "post", id[0], id[1]) < 0 {
			t.Errorf("no post of %s/%s after its pre: %+v", id[0], id[1], after)
		}
	}
	for _, target := range []string{"here", "loop"} {
		s.want(t, run, "source completed", map[string]string{"target": target,
			"source": filesSource})
	}
}

// stray backs up the copy directory with an entry that no target has.
func (s *filesScenario) stray(t *testing.T) {
	p := filepath.Join(s.copyDir, "stray", "data.txt")
	must(t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(t, os.WriteFile(p, []byte("stray entry\n"), 0o644))
	run := s.runBackup(t, "stray")
	if run.code != 0 {
		t.Fatalf("backup exited with %d, want 0:\n%s", run.code, run.stderr)
	}
	s.want(t, run, "copy entry not in configuration", map[string]string{"path": "stray"})
	var got backupCompleted
	must(t, run.recs.decode("backup completed", &got))
	s.revision = got.Revision
	s.revisions["stray"] = got.Revision
}

// restoreStray restores the revision of stray: the trees of r2 and the stray entry.
func (s *filesScenario) restoreStray(t *testing.T) {
	rev, ok := s.revisions["stray"]
	if !ok {
		t.Fatal("no revision of stray")
	}
	dir := s.restore(t, "stray", rev, s.expected[2])
	data, err := os.ReadFile(filepath.Join(dir, "stray", "data.txt"))
	must(t, err)
	if string(data) != "stray entry\n" {
		t.Errorf("stray/data.txt holds %q", data)
	}
}
