//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore duplicacy

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	// megaWaitTimeout is how long a command of mega-doub may run after wait begins: a
	// command that hangs is killed, so that the test fails with the cleanup of its
	// containers instead of the panic of go test -timeout.
	megaWaitTimeout = 5 * time.Minute
	// megaGoneTimeout is how long the programs of a killed mega-doub may run on.
	megaGoneTimeout = 30 * time.Second
)

// megaScenario is a configuration of mega-doub in a temporary directory of a test with
// the copy, the state and the storage there, the binary that runs it and the patched
// CLI that restores its revisions. The tests of the servers of MongoDB share it.
type megaScenario struct {
	client   *mongoServer // only for a binary running in a separate container
	bin      string
	patched  duplicacyCLI
	base     storageConfig
	config   string   // file of the configuration
	copyDir  string   // copy_dir of the configuration
	stateDir string   // state_dir of the configuration
	env      []string // environment of mega-doub
	access   access
	secrets  []string         // values that no output of mega-doub and no copy may hold
	expected map[int]manifest // copy directory after the backup by revision
}

// newMegaScenario returns the scenario kind in a new temporary directory with a new
// snapshot ID and a new password of the storage. env, NAME=value, goes into the
// environment of mega-doub; secrets are the values that neither its output nor a copy
// may hold.
func newMegaScenario(t *testing.T, kind, bin string, patched duplicacyCLI, env,
	secrets []string) *megaScenario {
	t.Helper()
	work := t.TempDir()
	id := snapshotName(fmt.Sprintf("it-%s-%d-%d", kind, os.Getpid(),
		time.Now().UnixNano()))
	password := "fake-" + id + "-password"
	base := storageConfig{dir: work, url: filepath.Join(work, "storage"), snapshotID: id}
	cli := []string{"DUPLICACY_PASSWORD=" + password}
	return &megaScenario{
		bin:      bin,
		patched:  patched,
		base:     base,
		config:   filepath.Join(work, "mega-doub.yaml"),
		copyDir:  filepath.Join(work, "copy"),
		stateDir: filepath.Join(work, "state"),
		env:      environ(append([]string{passwordVariable + "=" + password}, env...)...),
		access: access{snapshotID: id, url: base.url, env: environ(cli...), vars: cli,
			commands: &commandLog{}},
		secrets:  secrets,
		expected: map[int]manifest{},
	}
}

// snapshotName returns name with "-" for every character that a snapshot ID of
// duplicacy cannot have, which allows only letters, digits, "_" and "-".
func snapshotName(name string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_',
			r == '-':
			return r
		default:
			return '-'
		}
	}, name)
}

// configure writes the configuration file: the storage of the scenario followed by
// targets, the YAML of the key targets.
func (s *megaScenario) configure(t *testing.T, targets string) {
	t.Helper()
	must(t, os.WriteFile(s.config, []byte(s.base.yaml()+targets), 0o600))
}

// start starts the command of mega-doub with the configuration of the scenario, see
// startMega.
func (s *megaScenario) start(t *testing.T, command string) *megaRun {
	t.Helper()
	return startMega(t, s.bin, s.config, s.env, command)
}

// wait checks the exit code and secrets and returns the records from stderr.
// On timeout, remove the isolated client or wait for local descendants to exit
// before reporting the redacted stderr.
func (s *megaScenario) wait(t *testing.T, run *megaRun, want int) records {
	t.Helper()
	var started []procStat
	fired := make(chan struct{})
	timer := time.AfterFunc(megaWaitTimeout, func() {
		defer close(fired)
		if stats, err := processes(); err == nil {
			started = descendants(stats, run.cmd.Process.Pid)
		}
		_ = run.cmd.Process.Kill()
	})
	err := run.finish()
	if !timer.Stop() {
		<-fired
		if s.client != nil {
			// Killing podman exec alone would leave the binary running.
			s.client.remove(t)
			t.Fatalf("isolated %s timed out after %s:\n%s", run.command,
				megaWaitTimeout, s.redact(run.stderr.String()))
		}
		if exitCode(err) == -1 {
			// Every program of mega-doub has a process group of its own and outlives it.
			if gone := awaitGone(started, time.Now().Add(megaGoneTimeout)); gone != nil {
				t.Error(gone)
			}
			t.Fatalf("mega-doub %s did not end in %s:\n%s", run.command,
				megaWaitTimeout, s.redact(run.stderr.String()))
		}
	}
	for _, out := range [][]byte{run.stdout.Bytes(), run.stderr.Bytes()} {
		s.checkSecrets(t, "output of mega-doub "+run.command, out)
	}
	if got := exitCode(err); got != want {
		t.Fatalf("mega-doub %s exited with %d, want %d (%v):\n%s", run.command, got,
			want, err, s.redact(run.stderr.String()))
	}
	return parseRecords(run.stderr.Bytes())
}

// finishBackup waits for the backup that start started, see wait, and returns its
// records and the revision of its record backup completed. The tree of the copy
// directory after the backup is kept for the restore of that revision; no file of it
// may hold a secret.
func (s *megaScenario) finishBackup(t *testing.T, run *megaRun, want int) (records, int) {
	t.Helper()
	recs := s.wait(t, run, want)
	var done backupCompleted
	if err := recs.decode("backup completed", &done); err != nil {
		t.Fatalf("mega-doub %s: %v", run.command, err)
	}
	tree, err := scanTree(s.copyDir, nil)
	must(t, err)
	s.expected[done.Revision] = tree
	s.checkTree(t, s.copyDir)
	return recs, done.Revision
}

// restore restores the revision rev with the patched CLI into a new temporary directory
// of the test, compares its tree with the copy directory after the backup of rev and
// returns the directory. No restored file may hold a secret.
func (s *megaScenario) restore(t *testing.T, rev int) string {
	t.Helper()
	want, ok := s.expected[rev]
	if !ok {
		t.Fatalf("no backup of revision %d to compare its restore with", rev)
	}
	repo := s.patched.open(t, s.access)
	if _, err := repo.run("restore", "-r", strconv.Itoa(rev), "-ignore-owner"); err != nil {
		t.Fatal(err)
	}
	got, err := scanTree(repo.dir, skipSettings)
	must(t, err)
	for _, line := range want.diff(got) {
		t.Errorf("restore of revision %d: %s", rev, line)
	}
	s.checkTree(t, repo.dir)
	return repo.dir
}

// checkTree fails the test for every regular file under root that holds a secret.
func (s *megaScenario) checkTree(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			var data []byte
			if data, err = os.ReadFile(path); err == nil {
				s.checkSecrets(t, path, data)
			}
		}
		return err
	})
	must(t, err)
}

// checkSecrets fails the test when data, the content of what, holds a secret of the
// scenario; the message names the secret by its number only.
func (s *megaScenario) checkSecrets(t *testing.T, what string, data []byte) {
	t.Helper()
	for _, n := range s.leaks(data) {
		t.Errorf("%s holds the secret %d of the scenario", what, n)
	}
}

// leaks returns the numbers, from 1, of the secrets of the scenario that data holds;
// an empty secret is never held.
func (s *megaScenario) leaks(data []byte) []int {
	var found []int
	for i, secret := range s.secrets {
		if secret != "" && bytes.Contains(data, []byte(secret)) {
			found = append(found, i+1)
		}
	}
	return found
}

// redact returns text without the secrets of the scenario.
func (s *megaScenario) redact(text string) string {
	return redactSecrets(text, s.secrets...)
}
