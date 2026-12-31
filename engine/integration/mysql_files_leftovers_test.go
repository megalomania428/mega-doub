//go:build integration && linux

package integration

// cspell:ignore bwlimit keygen sshd

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/executable"
)

const (
	// leftoversBusy is the record of a backup that finds rsync of a killed run.
	leftoversBusy = "rsync of a previous run is still running"
	// leftoversCopyTimeout is how long rsync of a killed run may copy the data directory
	// after its gate opens.
	leftoversCopyTimeout = 3 * time.Minute
	// leftoversBwlimit is the --bwlimit in KiB/s of rsync of a killed run: its copy of a
	// data directory of more than 100 MB then lasts much longer than a refusal and ends
	// well within leftoversCopyTimeout.
	leftoversBwlimit = 4096
)

// TestMysqlFilesLeftovers kills mega-doub in the window of a source files, on the target
// here and on the ssh target loop with a key. While the gate of the killed run holds back
// rsync and then while this rsync copies, the next backup refuses without a freeze and
// without a second rsync. After its end backup makes a revision and removes the copies
// of the key. The first version of each family
// is enough: the server is only what the refusal must not freeze.
func TestMysqlFilesLeftovers(t *testing.T) {
	s := newMysqlStand(t)
	// The path of the program as /proc shows it.
	rsync, err := filepath.EvalSymlinks(requireProgram(t, "rsync"))
	must(t, err)
	requireProgram(t, "ssh")
	requireProgram(t, "ps")
	bin := megaDoubBinary(t)
	sshd := startSSHD(t, sshdProgram(t), requireProgram(t, "ssh-keygen"))
	for _, kind := range firstPhysicalKinds(s.servers) {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			wrapper, slow := filepath.Join(dir, "rsync"), filepath.Join(dir, "slow")
			must(t, executable.Write(wrapper, slowRsyncScript(rsync, slow)))
			must(t, os.WriteFile(slow, nil, 0o600))
			f := newMysqlFreezeScenario(t, s.start(t, kind), sshd, bin, wrapper)
			f.use(t, "", f.sources...)
			f.wait(t, f.start(t, "init"), 0)
			for _, src := range f.sources {
				if !t.Run(src.target, func(t *testing.T) { f.refuseLeftover(t, src, rsync) }) {
					return
				}
			}
			t.Run("after", func(t *testing.T) {
				must(t, os.Remove(slow))
				f.backupAfterKilled(t)
				if keys := f.keyDirs(t); len(keys) > 0 {
					t.Errorf("key directories after the backup: %q, want none", keys)
				}
			})
		})
	}
}

// slowRsyncScript returns the sh script that runs the program rsync, with the rate limit
// leftoversBwlimit while the file slow exists.
func slowRsyncScript(rsync, slow string) string {
	return "#!/bin/sh\nif [ -e " + shellQuote(slow) + " ]; then\n\texec " +
		shellQuote(rsync) + " --bwlimit=" + strconv.Itoa(leftoversBwlimit) +
		" \"$@\"\nfi\nexec " + shellQuote(rsync) + " \"$@\"\n"
}

// runsProgram reports whether the process pid runs the program, an ended one does not.
func runsProgram(pid, program string) bool {
	exe, err := os.Readlink("/proc/" + pid + "/exe")
	return err == nil && exe == program
}

// refuseLeftover kills the backup of src with rsync at the gate, wants the refusal of the
// next one at the gate and while the program rsync of the killed run copies, and lets
// this rsync end.
func (s *mysqlFreezeScenario) refuseLeftover(t *testing.T, src mysqlFreezeSourceConfig,
	rsync string) {
	t.Helper()
	s.use(t, "", src)
	gate := s.gates[src.target]
	run := s.startFrozen(t)
	// Runs before the cleanup of startFrozen, which waits for the end of the gate.
	t.Cleanup(func() { _ = gate.stop() })
	write := s.enterWindow(t, src)
	must(t, run.cmd.Process.Kill())
	if code := exitCode(run.finish()); code != -1 {
		t.Errorf("killed backup exited with %d, want -1 of a signal", code)
	}
	write.finish(t, "after SIGKILL")
	keys := s.keyDirs(t)
	if want := src.target == mysqlDumpsLoop; (len(keys) == 1) != want {
		t.Errorf("key directories of the killed backup: %q", keys)
	}
	entered, err := os.ReadFile(gate.pid)
	must(t, err)
	pid := strings.TrimSpace(string(entered))

	s.refused(t, src, run.cmd.Process.Pid, entered, keys)
	must(t, gate.open())
	opened := time.Now()
	for !runsProgram(pid, rsync) {
		if time.Since(opened) > freezeGoneTimeout || processEnded(pid) {
			t.Fatalf("the gate %s did not become %s", pid, rsync)
		}
		time.Sleep(freezePoll)
	}
	t.Logf("rsync %s of the killed backup copies", pid)
	s.refused(t, src, run.cmd.Process.Pid, entered, keys)
	// The refusal proves nothing when rsync has ended before it.
	if !runsProgram(pid, rsync) {
		t.Fatalf("rsync %s of the killed backup ended before the refusal", pid)
	}
	must(t, gate.waitGone(time.Now().Add(leftoversCopyTimeout)))
	t.Logf("rsync of the killed backup copied for %s", time.Since(opened))
}

// refused wants the next backup to refuse because of rsync of the backup with the process
// ID killed, without a second rsync at the gate of src, which entered holds, and without
// a change of the key directories keys.
func (s *mysqlFreezeScenario) refused(t *testing.T, src mysqlFreezeSourceConfig,
	killed int, entered []byte, keys []string) {
	t.Helper()
	recs := s.wait(t, s.startBackup(t), 3)
	s.ended = time.Now()
	noRecords(t, recs, "the refusal", "collection started", "freezer frozen",
		"backup completed")
	found := recs.find(leftoversBusy, src.match())
	if len(found) != 1 {
		t.Fatalf("%d records %q of %s, want 1", len(found), leftoversBusy, src.target)
	}
	pid := strings.TrimSpace(string(entered))
	pids, _ := found[0]["rsync_pids"].([]any)
	if !slices.ContainsFunc(pids, func(v any) bool {
		n, ok := v.(float64)
		return ok && strconv.Itoa(int(n)) == pid
	}) {
		t.Errorf("rsync_pids = %v, want %s among them", found[0]["rsync_pids"], pid)
	}
	if got := found[0]["run_pid"]; got != float64(killed) {
		t.Errorf("run_pid = %v, want %d", got, killed)
	}
	again, err := os.ReadFile(s.gates[src.target].pid)
	must(t, err)
	if string(again) != string(entered) {
		t.Errorf("a second rsync entered the gate: %q after %q", again, entered)
	}
	if got := s.keyDirs(t); !slices.Equal(got, keys) {
		t.Errorf("key directories after the refusal: %q, want %q", got, keys)
	}
}

// keyDirs returns the directories of the key files in the state directory.
func (s *mysqlFreezeScenario) keyDirs(t *testing.T) []string {
	t.Helper()
	keys, err := filepath.Glob(filepath.Join(s.stateDir, "files-*"))
	must(t, err)
	return keys
}
