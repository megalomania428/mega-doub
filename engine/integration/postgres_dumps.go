//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore doub duplicacy dumpall keygen nologin pdeathsig PGHOST psql rolname sshd
// cspell:ignore esac sslmode streamlocal
// cspell:ignore ёж

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/dump"
)

// The databases of the source cluster of TestPostgresDumps.
const (
	// dumpsSpaced has a space and letters outside ASCII, which the file names encode.
	dumpsSpaced = "it dump ёж"
	// dumpsRows has tables of different numbers of rows. Before r2 the role of the stand
	// loses CONNECT on it, so the source plain fails on it.
	dumpsRows = "it_rows"
	// dumpsGone is dropped before r2, so its artifacts leave the copy directory.
	dumpsGone = "it_gone"
	// dumpsSkip is left out by databases_exclude of every pg_dump source.
	dumpsSkip = "it_skip"
)

const (
	// dumpsGlobalsRole is the role that only _globals.sql brings into the second cluster.
	dumpsGlobalsRole = "it_globals"
	// dumpsPasswordVariable holds the password of the role of the stand for the env:
	// reference of the source plain.
	dumpsPasswordVariable = "MEGA_DOUB_IT_PG_ROLE_PASSWORD"
	// dumpsExcludeReason is the reason of the records source item skipped of the
	// databases that databases_exclude leaves out.
	dumpsExcludeReason = "matched by databases_exclude"
)

var (
	// dumpsKept are the databases that every pg_dump source dumps in r1.
	dumpsKept = []string{dumpsSpaced, dumpsRows, dumpsGone}
	// dumpsExcluded are the databases of databases_exclude of every pg_dump source.
	dumpsExcluded = []string{"postgres", dumpsSkip}
	// dumpsLeft are the databases with artifacts after r2: the artifact of dumpsRows of
	// the source plain stays from r1.
	dumpsLeft = []string{dumpsSpaced, dumpsRows}
	// dumpsAway are the databases without artifacts after r2.
	dumpsAway = []string{dumpsGone, "postgres", dumpsSkip}
)

// dumpsSource is a pg_dump source of TestPostgresDumps.
type dumpsSource struct {
	target  string
	id      string
	form    string // suffix of the artifact of a database, .dir for a directory
	globals bool   // the source writes _globals.sql
	role    bool   // the source logs in as the role of the stand, not as the superuser
}

// dumpsAll matches the records of the pg_dumpall source of the target loop.
var dumpsAll = map[string]string{"target": "loop", "source": "all"}

// dumpsSources are the pg_dump sources of the targets here and loop.
var dumpsSources = []dumpsSource{
	{target: "here", id: "dump", form: ".dump", globals: true},
	{target: "loop", id: "plain", form: ".sql", role: true},
	{target: "loop", id: "tar", form: ".dir", globals: true},
	{target: "loop", id: "tunnel", form: ".dump", globals: true},
}

// match returns the fields of the records of the source about the item.
func (d dumpsSource) match(item string) map[string]string {
	return map[string]string{"target": d.target, "source": d.id, "item": item}
}

// dumpsShared is what the tests of the versions share: one binary of mega-doub, one
// sshd and the result of the probe of sudo.
type dumpsShared struct {
	bin     string
	patched duplicacyCLI
	sshd    *sshServer
	sudo    error // why run_as cannot work, nil when sudo -n works
}

// dumpsScenario backs up with mega-doub the dumps of the source cluster of one version,
// restores the revisions with the patched CLI and loads the dumps back.
type dumpsScenario struct {
	dumpsShared
	stand    *pgStand
	src      *pgCluster // cluster of the databases that the sources dump
	dst      *pgCluster // empty cluster for _globals.sql and cluster.sql
	base     storageConfig
	config   string   // file of the configuration
	copyDir  string   // copy_dir of the configuration
	env      []string // environment of mega-doub
	access   access
	spies    map[string]string           // wrapper directory of the clients by source
	counts   map[string]map[string]int64 // rows of the tables by database before r1
	expected map[int]manifest            // copy directory after the backup by revision
	r1       records                     // records of the backup of r1
}

// dumpsCall is a call of a client program that a wrapper of spyBin logged.
type dumpsCall struct {
	program string
	sudo    string // command line of the sudo process above the program, up to "--"
	user    string // user of the process of the program
	host    string // PGHOST of the program
	ssh     string // SSH_CONNECTION of the program or, under sudo, sshd above it
	args    string // arguments of the program joined by spaces
}

// spyFindSudo sets sudo to the command line of the sudo process above the wrapper, up to
// "--". The pty of sudo adds a monitor process with the same name, so it goes up only
// through processes named sudo.
const spyFindSudo = `sudo=
p=$PPID
while [ "${p:-0}" -gt 1 ]; do
	cmd=$(tr '\0' '\n' </proc/$p/cmdline | sed '/^--$/q' | tr '\n' ' ')
	cmd=${cmd% }
	w=${cmd%% *}
	case $w in sudo | */sudo) ;; *) break ;; esac
	if [ "$w" != "$cmd" ]; then sudo=$cmd; break; fi
	p=$(sed -n 's/^PPid:[[:space:]]*//p' /proc/$p/status)
done
`

// spyFindSSH sets ssh to SSH_CONNECTION. Sudo drops it, so under sudo the process
// above sudo decides: the first one that is sshd gives "sshd", the first with the
// variable in its environment gives its value, and mega-doub sets it empty.
const spyFindSSH = `ssh=${SSH_CONNECTION-}
if [ -z "$ssh" ] && [ -n "$sudo" ]; then
	q=$(sed -n 's/^PPid:[[:space:]]*//p' /proc/$p/status)
	while [ "${q:-0}" -gt 1 ]; do
		case $(tr '\0' ' ' </proc/$q/cmdline) in sshd*) ssh=sshd; break ;; esac
		e=$(tr '\0' '\n' </proc/$q/environ 2>/dev/null | grep '^SSH_CONNECTION=')
		if [ -n "$e" ]; then ssh=${e#SSH_CONNECTION=}; break; fi
		q=$(sed -n 's/^PPid:[[:space:]]*//p' /proc/$q/status)
	done
fi
`

// spyScript returns a sh script that logs the call of program with the tab-separated
// fields program, sudo, user, PGHOST, SSH_CONNECTION and arguments to log and runs the
// program at target.
func spyScript(target, log, program string) string {
	return "#!/bin/sh\n" + spyFindSudo + spyFindSSH +
		"printf '%s\\t%s\\t%s\\t%s\\t%s\\t%s\\n' " + shellQuote(program) +
		` "${sudo}" "$(id -un)" "${PGHOST-}" "${ssh}" "$*" >> ` + shellQuote(log) +
		"\nexec " + shellQuote(target) + " \"$@\"\n"
}

// shellQuote returns s as one word of sh in single quotes.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// parseCalls returns the calls of the lines of a log of spyScript.
func parseCalls(log string) []dumpsCall {
	var calls []dumpsCall
	for line := range strings.Lines(log) {
		fields := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		if len(fields) == 6 {
			calls = append(calls, dumpsCall{fields[0], fields[1], fields[2], fields[3],
				fields[4], fields[5]})
		}
	}
	return calls
}

// spyBin creates under work a directory with a wrapper for every wrapper of the client
// programs of the source cluster, which logs each call on the host, and returns it. The
// log of the wrappers is the directory with the suffix .log.
func (s *dumpsScenario) spyBin(t *testing.T, work, id string) string {
	t.Helper()
	dir := filepath.Join(work, "spy-"+id)
	must(t, os.Mkdir(dir, 0o700))
	entries, err := os.ReadDir(s.src.bin)
	must(t, err)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		script := spyScript(filepath.Join(s.src.bin, entry.Name()), dir+".log",
			entry.Name())
		must(t, os.WriteFile(filepath.Join(dir, entry.Name()), []byte(script), 0o700))
	}
	return dir
}

// calls returns the calls that the wrappers of the source id logged so far.
func (s *dumpsScenario) calls(t *testing.T, id string) []dumpsCall {
	t.Helper()
	data, err := os.ReadFile(s.spies[id] + ".log")
	must(t, err)
	return parseCalls(string(data))
}

// sudoFlags are the flags of a command line of sudo that run_as depends on.
type sudoFlags struct {
	nonInteractive bool   // -n
	user           string // the argument of -u
}

// parseSudo returns the flags of the command line of sudo up to "--".
func parseSudo(line string) sudoFlags {
	var flags sudoFlags
	args := strings.Fields(line)
	for i := 1; i < len(args) && args[i] != "--"; i++ {
		switch args[i] {
		case "-n":
			flags.nonInteractive = true
		case "-u":
			if i+1 < len(args) {
				i++
				flags.user = args[i]
			}
		}
	}
	return flags
}

// runAsProblems returns what shows that a program in calls did not start through
// sudo -n -u user as user: no call of main, a call without sudo, without -n, with
// another -u or of another user.
func runAsProblems(calls []dumpsCall, user, main string) []string {
	var problems []string
	found := false
	for _, call := range calls {
		found = found || call.program == main
		if call.sudo == "" {
			problems = append(problems, call.program+" without sudo")
		} else {
			flags := parseSudo(call.sudo)
			if !flags.nonInteractive {
				problems = append(problems, call.program+" with sudo without -n")
			}
			if flags.user != user {
				problems = append(problems, fmt.Sprintf("%s with sudo -u %q, want %q",
					call.program, flags.user, user))
			}
		}
		if call.user != user {
			problems = append(problems, fmt.Sprintf("%s of user %q, want %q",
				call.program, call.user, user))
		}
	}
	if !found {
		problems = append(problems, "no call of "+main)
	}
	return problems
}

// tunnelProblems returns what shows that a program in calls skipped the tunnel: psql
// unless psqlOK, a start over ssh, PGHOST that is not an absolute directory or is
// socket, the directory of the server socket. It also reports no call of main.
func tunnelProblems(calls []dumpsCall, socket, main string, psqlOK bool) []string {
	var problems []string
	found := false
	for _, call := range calls {
		if call.program == "psql" && !psqlOK {
			problems = append(problems, "call of psql")
			continue
		}
		found = found || call.program == main
		if call.ssh != "" {
			problems = append(problems,
				fmt.Sprintf("%s over ssh %q", call.program, call.ssh))
		}
		if !strings.HasPrefix(call.host, "/") || call.host == socket {
			problems = append(problems,
				fmt.Sprintf("%s with PGHOST %q", call.program, call.host))
		}
	}
	if !found {
		problems = append(problems, "no call of "+main)
	}
	return problems
}

// pgxChannels is the number of channels that the pgx client of loop/tunnel opens over
// the ssh transport, not the tunnel: one for the version of the server, one for the
// list of databases.
const pgxChannels = 2

// tunnelConnections returns how many connections to the server the calls make through
// the tunnel: one per call except --version. At least one per call is certain, and
// pg_dumpall was seen to connect once.
func tunnelConnections(calls []dumpsCall) int {
	n := 0
	for _, call := range calls {
		if !slices.Contains(strings.Fields(call.args), "--version") {
			n++
		}
	}
	return n
}

// Requests that the DEBUG1 log of sshd has for the channels of a tunnel: to a socket
// file and to a TCP port.
const (
	streamlocalRequest = "server_request_direct_streamlocal"
	tcpipRequest       = "server_request_direct_tcpip"
)

// channelProblems returns what shows that the DEBUG1 log of sshd has fewer than want
// lines of request, such as streamlocalRequest, with the target target. A tunnel opens
// one channel per connection of pg_dump, a local dial none.
func channelProblems(log, request, target string, want int) []string {
	opened := 0
	for line := range strings.Lines(log) {
		line = strings.TrimRight(line, "\r\n")
		if strings.Contains(line, request) &&
			strings.HasSuffix(line, ", target "+target) {
			opened++
		}
	}
	if opened >= want {
		return nil
	}
	kind := strings.ReplaceAll(strings.TrimPrefix(request, "server_request_"), "_", "-")
	return []string{fmt.Sprintf("%d %s channels to %s in the log of sshd, want at "+
		"least %d", opened, kind, target, want)}
}

// sshProblems returns what shows that main in calls did not start over ssh, which
// proves that SSH_CONNECTION tells the start on a target from the local one: no call
// of main or a call without SSH_CONNECTION. Only main is checked unless all, then every
// program in calls.
func sshProblems(calls []dumpsCall, main string, all bool) []string {
	var problems []string
	found := false
	for _, call := range calls {
		if call.program != main && !all {
			continue
		}
		found = found || call.program == main
		if call.ssh == "" {
			problems = append(problems, call.program+" without SSH_CONNECTION")
		}
	}
	if !found {
		problems = append(problems, "no call of "+main)
	}
	return problems
}

// probeSudo runs true as the user through sudo -n, which run_as uses, and returns why
// it fails, or nil.
func probeSudo(user string) error {
	ctx, cancel := context.WithTimeout(context.Background(), pgCallTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sudo", "-n", "-u", user, "--", "true")
	cmd.WaitDelay = pgWaitDelay
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("sudo -n -u %s -- true: %w: %s", user, err,
			bytes.TrimSpace(out))
	}
	return nil
}

// newDumpsShared returns what the tests of the versions of stand share. Without the
// patched CLI, ssh-keygen or sshd the test is skipped, and fails in GitHub Actions.
func newDumpsShared(t *testing.T, stand *pgStand) dumpsShared {
	t.Helper()
	patched := duplicacyCLI{name: "patched", bin: requireEnv(t, "MEGA_DOUB_IT_PATCHED")}
	keygen := requireProgram(t, "ssh-keygen")
	sshd := sshdProgram(t)
	return dumpsShared{
		bin:     megaDoubBinary(t),
		patched: patched,
		sshd:    startSSHD(t, sshd, keygen),
		sudo:    probeSudo(stand.user),
	}
}

// createRowsDatabase creates the database name with a table t<i> of rows[i-1] rows for
// every value of rows.
func (c *pgCluster) createRowsDatabase(t *testing.T, name string, rows ...int) {
	t.Helper()
	c.sql(t, "postgres", "CREATE DATABASE "+pgIdent(name)+";\n")
	var script strings.Builder
	for i, n := range rows {
		fmt.Fprintf(&script,
			"CREATE TABLE t%d (id bigint PRIMARY KEY, payload text NOT NULL);\n", i+1)
		fmt.Fprintf(&script, "INSERT INTO t%d SELECT g, repeat(g::text, 3)"+
			" FROM generate_series(1, %d) AS g;\n", i+1, n)
	}
	c.sql(t, name, script.String())
}

// newDumpsScenario starts both clusters of the version, fills the source and writes
// the configuration of mega-doub into a temporary directory with the copy, the state
// and the storage.
func newDumpsScenario(t *testing.T, stand *pgStand, version int,
	shared dumpsShared) *dumpsScenario {
	t.Helper()
	src := stand.start(t, version, false)
	dst := stand.start(t, version, false)
	src.sql(t, "postgres", fmt.Sprintf(
		"CREATE ROLE %s NOLOGIN;\nGRANT pg_read_all_data TO %s;\n",
		pgIdent(dumpsGlobalsRole), pgIdent(stand.role)))
	src.createDatabase(t, dumpsSpaced, 2, 5)
	src.createRowsDatabase(t, dumpsRows, 0, 7, 1000)
	src.createDatabase(t, dumpsGone, 1, 3)
	src.createDatabase(t, dumpsSkip, 1, 2)
	counts := map[string]map[string]int64{}
	for _, db := range append(slices.Clone(dumpsKept), dumpsSkip) {
		counts[db] = src.rowCounts(t, db)
	}
	s := newScenarioBase(t, "dumps", stand, version, shared, src)
	s.dst, s.spies, s.counts = dst, map[string]string{}, counts
	for _, id := range []string{"dump", "tunnel", "plain"} {
		s.spies[id] = s.spyBin(t, s.base.dir, id)
	}
	must(t, os.WriteFile(s.config, []byte(s.yaml()), 0o600))
	return s
}

// newScenarioBase returns a scenario of the source cluster src without the second
// cluster, the spies and the configuration file: a temporary directory with the copy,
// the state and the storage, the snapshot ID and the environments.
func newScenarioBase(t *testing.T, kind string, stand *pgStand, version int,
	shared dumpsShared, src *pgCluster) *dumpsScenario {
	t.Helper()
	id := fmt.Sprintf("it-%s-pg%d-%d-%d", kind, version, time.Now().UnixNano(),
		os.Getpid())
	password := "fake-" + id + "-password"
	work := t.TempDir()
	url := filepath.Join(work, "storage")
	// An empty variable of global.retry counts as unset.
	// An empty SSH_CONNECTION lets the wrappers tell a start over ssh from the others.
	megaEnv := []string{passwordVariable + "=" + password, "SSH_CONNECTION=",
		"MAX_RETRIES_TIME=",
		"BACKOFF_INITIAL=", "BACKOFF_STEP=", "BACKOFF_STEP_ATTEMPTS=", "BACKOFF_CAP=",
		dumpsPasswordVariable + "=" + src.rolePassword}
	cliEnv := []string{"DUPLICACY_PASSWORD=" + password}
	return &dumpsScenario{
		dumpsShared: shared,
		stand:       stand,
		src:         src,
		base:        storageConfig{dir: work, url: url, snapshotID: id},
		config:      filepath.Join(work, "mega-doub.yaml"),
		copyDir:     filepath.Join(work, "copy"),
		// The variables of libpq of the caller must not reach the programs of here and
		// of the tunnel.
		env: pgClientEnv(environ(megaEnv...)),
		access: access{snapshotID: id, url: url, env: environ(cliEnv...), vars: cliEnv,
			commands: &commandLog{}},
		expected: map[int]manifest{},
	}
}

// sources returns dumpsSources without the source of the target here when sudo -n does
// not work.
func (s *dumpsScenario) sources() []dumpsSource {
	if s.sudo == nil {
		return dumpsSources
	}
	return slices.DeleteFunc(slices.Clone(dumpsSources), func(d dumpsSource) bool {
		return d.target == "here"
	})
}

// yaml returns the configuration as YAML: base followed by the target here, local, only
// when sudo -n works, and the target loop, ssh, on the sshd of the test.
func (s *dumpsScenario) yaml() string {
	var b strings.Builder
	b.WriteString(s.base.yaml())
	b.WriteString("targets:\n")
	exclude := quoteList(dumpsExcluded)
	socket := func(id, user string) {
		s.connection(&b, id, s.src.socket, pgPort, user)
	}
	if s.sudo == nil {
		b.WriteString("  - name: here\n    transport: local\n    sources:\n")
		b.WriteString("      - id: dump\n        type: pg_dump\n")
		socket("dump", s.stand.user)
		fmt.Fprintf(&b, "        run_as: %s\n", strconv.Quote(s.stand.user))
		b.WriteString("        format: custom\n")
		fmt.Fprintf(&b, "        databases_exclude: %s\n", exclude)
	}
	s.loopTarget(&b)
	b.WriteString("      - id: plain\n        type: pg_dump\n")
	// The programs run in the container of the source cluster, where the server listens
	// on the loopback: the published port of the host is not reachable there.
	s.connection(&b, "plain", loopback, pgPort, s.stand.role)
	fmt.Fprintf(&b, "        password: %s\n", strconv.Quote("env:"+dumpsPasswordVariable))
	b.WriteString("        sslmode: disable\n        format: plain\n")
	b.WriteString("        globals: false\n")
	fmt.Fprintf(&b, "        databases_exclude: %s\n", exclude)
	b.WriteString("      - id: tar\n        type: pg_dump\n")
	socket("tar", s.stand.user)
	b.WriteString("        format: tar\n        unpack: true\n")
	fmt.Fprintf(&b, "        databases_exclude: %s\n", exclude)
	b.WriteString("      - id: all\n        type: pg_dumpall\n")
	socket("all", s.stand.user)
	b.WriteString("      - id: tunnel\n        type: pg_dump\n")
	socket("tunnel", s.stand.user)
	b.WriteString("        run_on: local\n        client: pgx\n        format: custom\n")
	fmt.Fprintf(&b, "        databases_exclude: %s\n", exclude)
	return b.String()
}

// connection writes the fields bin_dir, host, port and user of the source id.
func (s *dumpsScenario) connection(b *strings.Builder, id, host, port, user string) {
	bin := s.src.bin
	if dir, ok := s.spies[id]; ok {
		bin = dir
	}
	fmt.Fprintf(b, "        bin_dir: %s\n", strconv.Quote(bin))
	fmt.Fprintf(b, "        host: %s\n        port: %s\n", strconv.Quote(host), port)
	fmt.Fprintf(b, "        user: %s\n", strconv.Quote(user))
}

// loopTarget writes the target loop, ssh, on the sshd of the test up to the key sources.
func (s *dumpsScenario) loopTarget(b *strings.Builder) {
	b.WriteString("  - name: loop\n    transport: ssh\n")
	fmt.Fprintf(b, "    host: %s\n    port: %d\n", strconv.Quote(loopback), s.sshd.port)
	fmt.Fprintf(b, "    user: %s\n    auth: ['key']\n", strconv.Quote(s.sshd.user))
	fmt.Fprintf(b, "    key: %s\n", strconv.Quote("file:"+s.sshd.clientKey))
	fmt.Fprintf(b, "    known_hosts: %s\n", strconv.Quote(s.sshd.knownHosts))
	b.WriteString("    sources:\n")
}

// run runs the steps of the scenario, each a subtest. A failed init or backup stops the
// scenario, since the later steps depend on it, while the checks and the restores do
// not stop it.
func (s *dumpsScenario) run(t *testing.T) {
	t.Helper()
	// jscpd:ignore-start
	step := func(name string, f func(t *testing.T)) {
		if !t.Run(name, f) {
			t.FailNow()
		}
	}
	// jscpd:ignore-end
	step("init", func(t *testing.T) { s.mega(t, "init", 0) })
	step("r1/backup", s.backupFirst)
	t.Run("r1/run_as", s.checkRunAs)
	t.Run("r1/restore", s.restoreFirst)
	step("r2/backup", s.backupSecond)
	t.Run("r2/restore", s.restoreSecond)
}

// megaRun is a command of mega-doub that startMega started.
type megaRun struct {
	cmd     *exec.Cmd
	command string
	stdout  bytes.Buffer
	stderr  bytes.Buffer
	started time.Time // when Start returned
	ended   time.Time // when Wait returned, zero before
}

// startMega starts the command of mega-doub, words separated by spaces, with the
// configuration config, the environment env and JSON log records.
func startMega(t *testing.T, bin, config string, env []string, command string) *megaRun {
	t.Helper()
	args := append([]string{"--config", config, "--log-format", "json"},
		strings.Fields(command)...)
	run := &megaRun{cmd: exec.Command(bin, args...), command: command}
	run.cmd.Env = env
	// The panic of -timeout skips the cleanups, so the death of the test binary kills
	// mega-doub.
	run.cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	// A program that mega-doub starts and that keeps stderr open must not hold Wait.
	run.cmd.WaitDelay = 10 * time.Second
	run.cmd.Stdout, run.cmd.Stderr = &run.stdout, &run.stderr
	must(t, run.cmd.Start())
	run.started = time.Now()
	return run
}

// finish waits for the end of the command and returns the error of Wait.
func (r *megaRun) finish() error {
	err := r.cmd.Wait()
	r.ended = time.Now()
	return err
}

// mega runs the command of mega-doub with JSON log records, stops the test at an exit
// code other than want and returns the records of its stderr. Neither stdout nor stderr
// may hold the password of the role of the stand.
func (s *dumpsScenario) mega(t *testing.T, command string, want int) records {
	t.Helper()
	return s.wait(t, startMega(t, s.bin, s.config, s.env, command), want)
}

// wait waits for the command that startMega started, see mega.
func (s *dumpsScenario) wait(t *testing.T, run *megaRun, want int) records {
	t.Helper()
	err := run.finish()
	secret := []byte(s.src.rolePassword)
	for name, out := range map[string][]byte{"stdout": run.stdout.Bytes(),
		"stderr": run.stderr.Bytes()} {
		if bytes.Contains(out, secret) {
			t.Errorf("%s of mega-doub %s holds the password of the role %s", name,
				run.command, s.stand.role)
		}
	}
	if code := exitCode(err); code != want {
		t.Fatalf("mega-doub %s: exit code %d, want %d: %v\n%s", run.command, code, want,
			err, s.src.redact(run.stderr.String()))
	}
	return parseRecords(run.stderr.Bytes())
}

// backup runs backup with the exit code code, checks the revision rev and keeps the
// copy directory for the restore of rev. No copied file may hold the role password.
func (s *dumpsScenario) backup(t *testing.T, rev, code int) records {
	t.Helper()
	return s.finishBackup(t, startMega(t, s.bin, s.config, s.env, "backup"), rev, code)
}

// finishBackup is backup of the run of backup that startMega started.
func (s *dumpsScenario) finishBackup(t *testing.T, run *megaRun, rev, code int) records {
	t.Helper()
	recs := s.wait(t, run, code)
	var got backupCompleted
	must(t, recs.decode("backup completed", &got))
	if got.Revision != rev {
		t.Fatalf("backup created revision %d, want %d", got.Revision, rev)
	}
	want, err := scanTree(s.copyDir, nil)
	must(t, err)
	s.expected[rev] = want
	s.noSecret(t, s.copyDir)
	return recs
}

// backupFirst runs the backup of r1, which no item may fail, and checks the sources of
// loop; checkRunAs checks the source of here.
func (s *dumpsScenario) backupFirst(t *testing.T) {
	s.r1 = s.backup(t, 1, 0)
	for _, src := range s.sources() {
		if src.target != "here" {
			s.checkFirst(t, src)
		}
	}
	for _, msg := range []string{"source item failed", "source failed"} {
		if failed := s.r1.find(msg, nil); len(failed) > 0 {
			t.Errorf("records %s in r1: %v", msg, failed)
		}
	}
	wantRecord(t, s.r1, "source completed", dumpsAll)
	checkEntry(t, filepath.Join(s.copyDir, "loop", "all"), "cluster.sql", false, true)
	s.checkGone(t, s.copyDir, true)
	s.checkTunnel(t)
}

// checkRunAs checks the source of here, whose programs run with run_as through sudo -n
// -u. Without a working sudo -n the target is left out and the subtest is skipped; in
// GitHub Actions it fails.
func (s *dumpsScenario) checkRunAs(t *testing.T) {
	if s.sudo != nil {
		missing(t, fmt.Sprintf("no target here with run_as: %v", s.sudo))
	}
	if s.r1 == nil {
		t.Fatal("no records of the backup of r1")
	}
	s.checkFirst(t, dumpsSources[0])
	calls := s.calls(t, "dump")
	if problems := runAsProblems(calls, s.stand.user, "pg_dump"); len(problems) > 0 {
		t.Errorf("here/dump did not run through sudo -n -u %s: %v", s.stand.user,
			problems)
	}
}

// checkTunnel checks that loop/tunnel ran every program locally against the tunnel
// socket, not over ssh, that pgx started no psql and that sshd opened a channel for each
// connection of the programs. loop/plain must use ssh.
func (s *dumpsScenario) checkTunnel(t *testing.T) {
	t.Helper()
	if problems := sshProblems(s.calls(t, "plain"), "pg_dump", false); len(problems) > 0 {
		t.Errorf("loop/plain did not run over ssh: %v", problems)
	}
	calls := s.calls(t, "tunnel")
	problems := tunnelProblems(calls, s.src.socket, "pg_dump", false)
	if len(problems) > 0 {
		t.Errorf("loop/tunnel did not run as run_on: local with pgx: %v", problems)
	}
	log, err := os.ReadFile(s.sshd.log)
	must(t, err)
	path := filepath.Join(s.src.socket, ".s.PGSQL."+pgPort)
	// A connection of a program that skips ssh leaves one channel fewer than this.
	want := pgxChannels + tunnelConnections(calls)
	problems = channelProblems(string(log), streamlocalRequest, path, want)
	if len(problems) > 0 {
		t.Errorf("loop/tunnel did not connect through ssh: %v", problems)
	}
}

// checkFirst checks the records and the copy of the source after r1: dumpsKept and
// _globals are completed with artifacts, dumpsExcluded are skipped without them.
func (s *dumpsScenario) checkFirst(t *testing.T, src dumpsSource) {
	t.Helper()
	items := slices.Clone(dumpsKept)
	if src.globals {
		items = append(items, "_globals")
	}
	for _, item := range items {
		wantRecord(t, s.r1, "source item completed", src.match(item))
	}
	for _, db := range dumpsExcluded {
		match := src.match(db)
		match["reason"] = dumpsExcludeReason
		wantRecord(t, s.r1, "source item skipped", match)
	}
	checkArtifacts(t, s.copyDir, src, dumpsKept, dumpsExcluded)
}

// backupSecond drops dumpsGone and revokes CONNECT on dumpsRows before r2: the source
// plain fails on dumpsRows with the exit code 1, and every artifact of dumpsGone goes.
func (s *dumpsScenario) backupSecond(t *testing.T) {
	s.src.sql(t, "postgres", fmt.Sprintf(
		"DROP DATABASE %s;\nREVOKE CONNECT ON DATABASE %s FROM PUBLIC, %s;\n",
		pgIdent(dumpsGone), pgIdent(dumpsRows), pgIdent(s.stand.role)))
	recs := s.backup(t, 2, 1)
	refused := dumpsSources[1].match(dumpsRows)
	failed := recs.find("source item failed", nil)
	if len(failed) != 1 || len(recs.find("source item failed", refused)) != 1 {
		t.Errorf("records source item failed in r2: %v, want one with %v", failed,
			refused)
	}
	// pg_dumpall has no records of items: only its records of the source show that it
	// dumped the cluster again in r2.
	if failed := recs.find("source failed", dumpsAll); len(failed) > 0 {
		t.Errorf("records source failed of loop/all in r2: %v", failed)
	}
	wantRecord(t, recs, "source completed", dumpsAll)
	for _, src := range s.sources() {
		wantRecord(t, recs, "source item completed", src.match(dumpsSpaced))
		if !src.role {
			wantRecord(t, recs, "source item completed", src.match(dumpsRows))
		}
		wantRecord(t, recs, "source item removed", src.match(dumpsGone))
		checkArtifacts(t, s.copyDir, src, dumpsLeft, dumpsAway)
	}
	s.checkGone(t, s.copyDir, false)
}

// checkGone checks that cluster.sql of loop/all under root, a copy directory or a
// restored tree, has CREATE DATABASE of dumpsGone as want says: after r2 the dump is a
// new one, not the file of r1.
func (s *dumpsScenario) checkGone(t *testing.T, root string, want bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "loop", "all", "cluster.sql"))
	must(t, err)
	if got := createsDatabase(string(data), dumpsGone); got != want {
		t.Errorf("cluster.sql of loop/all in %s creates %s: %t, want %t", root,
			dumpsGone, got, want)
	}
}

// restore restores rev with the patched CLI into a new directory, compares it with the
// copy after the backup of rev and returns it. No file may hold the role password.
func (s *dumpsScenario) restore(t *testing.T, rev int) string {
	t.Helper()
	return s.restoreIn(t, t.TempDir(), rev)
}

// restoreIn is restore into the empty directory dir, which outlives the restore subtest.
func (s *dumpsScenario) restoreIn(t *testing.T, dir string, rev int) string {
	t.Helper()
	want := s.expected[rev]
	if want == nil {
		t.Fatalf("no copy directory of revision %d", rev)
	}
	a := s.access
	repo := cliRepo{bin: s.patched.bin, dir: dir, env: a.env, vars: a.vars,
		commands: a.commands}
	_, err := repo.run("init", "-e", a.snapshotID, a.url)
	must(t, err)
	_, err = repo.run("restore", "-r", strconv.Itoa(rev), "-ignore-owner")
	must(t, err)
	got, err := scanTree(repo.dir, skipSettings)
	must(t, err)
	for _, line := range want.diff(got) {
		t.Errorf("restored revision %d: %s", rev, line)
	}
	s.noSecret(t, repo.dir)
	return repo.dir
}

// restoreFirst restores r1, loads every artifact of the databases into a new database
// of the source cluster and _globals.sql and cluster.sql into the second cluster.
func (s *dumpsScenario) restoreFirst(t *testing.T) {
	dir := s.restore(t, 1)
	for _, src := range s.sources() {
		for _, db := range dumpsKept {
			s.loadDatabase(t, dir, src, db)
		}
	}
	s.loadCluster(t, dir)
}

// restoreSecond restores r2 and checks the artifacts of the databases in it.
func (s *dumpsScenario) restoreSecond(t *testing.T) {
	dir := s.restore(t, 2)
	for _, src := range s.sources() {
		checkArtifacts(t, dir, src, dumpsLeft, dumpsAway)
	}
	s.checkGone(t, dir, false)
}

// loadDatabase loads the artifact of db from dir into a new database of the source
// cluster, dropped at the end, and compares its rows with those of db before r1.
func (s *dumpsScenario) loadDatabase(t *testing.T, dir string, src dumpsSource,
	db string) {
	t.Helper()
	path := filepath.Join(dir, src.target, src.id, artifactName(t, db, src.form))
	load := fmt.Sprintf("r1 %s/%s %s", src.target, src.id, db)
	s.src.sql(t, "postgres", "CREATE DATABASE "+pgIdent(load)+";\n")
	t.Cleanup(func() {
		drop := "DROP DATABASE " + pgIdent(load) + ";\n"
		if _, err := s.src.psql("postgres", s.stand.user, drop); err != nil {
			t.Error(err)
		}
	})
	conn := []string{"-h", s.src.socket, "-p", pgPort, "-U", s.stand.user, "-d",
		pgDBName(load)}
	program, args := "pg_restore", slices.Concat([]string{"--exit-on-error"}, conn,
		[]string{path})
	switch src.form {
	case ".sql":
		program = "psql"
		args = slices.Concat([]string{"-X", "-q", "-v", "ON_ERROR_STOP=1"}, conn,
			[]string{"-f", path})
	case ".dir":
		args = slices.Concat([]string{"--exit-on-error", "-j", "2"}, conn, []string{path})
	}
	ctx, cancel := context.WithTimeout(context.Background(), pgCommandTimeout)
	defer cancel()
	if out, err := s.src.clientCmd(ctx, program, args...).CombinedOutput(); err != nil {
		t.Errorf("%s of %s into %q: %v: %s", program, path, load, err,
			bytes.TrimSpace(out))
		return
	}
	if got := s.src.rowCounts(t, load); !maps.Equal(got, s.counts[db]) {
		t.Errorf("rows of %q loaded from %s: %v, want %v", load, path, got, s.counts[db])
	}
}

// loadCluster loads _globals.sql of tar and cluster.sql of all from dir into the
// second cluster, checks the role that only _globals.sql brings and compares the rows.
func (s *dumpsScenario) loadCluster(t *testing.T, dir string) {
	t.Helper()
	cluster := filepath.Join(dir, "loop", "all", "cluster.sql")
	data, err := os.ReadFile(cluster)
	must(t, err)
	// The second cluster has the database of the superuser, which cluster.sql creates
	// unless it is postgres.
	if createsDatabase(string(data), s.stand.user) {
		s.dst.sql(t, "postgres", "DROP DATABASE "+pgIdent(s.stand.user)+";\n")
	}
	s.loadScript(t, filepath.Join(dir, "loop", "tar", "_globals.sql"))
	query := fmt.Sprintf("SELECT rolname FROM pg_roles WHERE rolname = '%s';\n",
		dumpsGlobalsRole)
	if got := s.dst.sql(t, "postgres", query); got != dumpsGlobalsRole {
		t.Errorf("role %s in %s after _globals.sql: %q", dumpsGlobalsRole, s.dst.name,
			got)
	}
	s.loadScript(t, cluster)
	for _, db := range slices.Sorted(maps.Keys(s.counts)) {
		if got := s.dst.rowCounts(t, db); !maps.Equal(got, s.counts[db]) {
			t.Errorf("rows of %q in %s: %v, want %v", db, s.dst.name, got, s.counts[db])
		}
	}
}

// createsDatabase reports whether the script of pg_dumpall has CREATE DATABASE of name,
// which pg_dumpall quotes only when the name needs it.
func createsDatabase(script, name string) bool {
	for line := range strings.Lines(script) {
		for _, ident := range []string{name, pgIdent(name)} {
			if strings.HasPrefix(line, "CREATE DATABASE "+ident+" ") {
				return true
			}
		}
	}
	return false
}

// loadScript runs psql -f path in the second cluster without ON_ERROR_STOP: the
// scripts recreate roles that the cluster already has, and these errors are allowed.
func (s *dumpsScenario) loadScript(t *testing.T, path string) {
	t.Helper()
	roles := strings.Split(s.dst.sql(t, "postgres", "SELECT rolname FROM pg_roles;\n"),
		"\n")
	ctx, cancel := context.WithTimeout(context.Background(), pgCommandTimeout)
	defer cancel()
	cmd := s.dst.clientCmd(ctx, "psql", "-X", "-q", "-h", s.dst.socket, "-p", pgPort,
		"-U", s.stand.user, "-d", "postgres", "-f", path)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("psql -f %s on %s: %v: %s", path, s.dst.name, err, stderr.Bytes())
	}
	for _, line := range unexpectedErrors(stderr.String(), path, roles) {
		t.Errorf("psql -f %s on %s: %s", path, s.dst.name, line)
	}
}

// unexpectedErrors returns every non-empty line of stderr of psql -f path that
// harmlessLine rejects. The roles in existing were in the cluster before the script.
func unexpectedErrors(stderr, path string, existing []string) []string {
	allowed := map[string]bool{}
	for _, role := range existing {
		allowed[`ERROR:  role "`+role+`" already exists`] = true
	}
	var lines []string
	for line := range strings.Lines(stderr) {
		line = strings.TrimRight(line, "\r\n")
		if line != "" && !harmlessLine(line, path, allowed) {
			lines = append(lines, line)
		}
	}
	return lines
}

// harmlessLine accepts NOTICE, WARNING, INFO and allowed errors after the prefix
// "psql:<path>:<line>: ", which may hold ": ", and DETAIL, HINT, CONTEXT without it.
func harmlessLine(line, path string, allowed map[string]bool) bool {
	message, prefixed := strings.CutPrefix(line, "psql:"+path+":")
	if !prefixed {
		for _, field := range []string{"DETAIL:  ", "HINT:  ", "CONTEXT:  "} {
			if strings.HasPrefix(line, field) {
				return true
			}
		}
		return false
	}
	// The number of the line and a space come before the message.
	_, message, found := strings.Cut(message, ": ")
	if !found {
		return false
	}
	for _, severity := range []string{"NOTICE:  ", "WARNING:  ", "INFO:  "} {
		if strings.HasPrefix(message, severity) {
			return true
		}
	}
	return allowed[message]
}

// noSecret fails the test when a regular file under root holds the password of the role
// of the stand.
func (s *dumpsScenario) noSecret(t *testing.T, root string) {
	t.Helper()
	secret := []byte(s.src.rolePassword)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, secret) {
			t.Errorf("%s holds the password of the role %s", path, s.stand.role)
		}
		return nil
	})
	must(t, err)
}

// wantRecord fails the test when recs have no record with the message msg and the
// fields of match.
func wantRecord(t *testing.T, recs records, msg string, match map[string]string) {
	t.Helper()
	if len(recs.find(msg, match)) == 0 {
		t.Errorf("no record %q with %v", msg, match)
	}
}

// artifactName returns the name of the artifact of the database db with the suffix
// form, the file name of the item that mega-doub encodes.
func artifactName(t *testing.T, db, form string) string {
	t.Helper()
	name, err := dump.FileName(db)
	must(t, err)
	return name + form
}

// checkArtifacts checks the directory of the source under root, a copy directory or a
// restored tree: the artifacts of the databases of present, none of absent, and
// _globals.sql only with globals.
func checkArtifacts(t *testing.T, root string, src dumpsSource, present,
	absent []string) {
	t.Helper()
	dir := filepath.Join(root, src.target, src.id)
	for _, db := range present {
		checkEntry(t, dir, artifactName(t, db, src.form), src.form == ".dir", true)
	}
	for _, db := range absent {
		checkEntry(t, dir, artifactName(t, db, src.form), false, false)
	}
	checkEntry(t, dir, "_globals.sql", false, src.globals)
}

// checkEntry checks with want that the entry name of dir exists, a directory when isDir
// and not one otherwise, and without want that it does not exist.
func checkEntry(t *testing.T, dir, name string, isDir, want bool) {
	t.Helper()
	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	switch {
	case !want && errors.Is(err, fs.ErrNotExist):
	case !want && err == nil:
		t.Errorf("%s exists", path)
	case err != nil:
		t.Error(err)
	case info.IsDir() != isDir:
		t.Errorf("%s is a directory: %t, want %t", path, info.IsDir(), isDir)
	}
}
