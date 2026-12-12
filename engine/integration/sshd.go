//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore keygen pdeathsig pgid pgrp ppid procs setpgid sftp sshd

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// loopback is the only address of the network of the tests.
const loopback = "127.0.0.1" // DevSkim: ignore DS162092

// sshServer is the sshd of the current user that a test runs on a free port of loopback
// with the keys and the configuration in its temporary directory.
type sshServer struct {
	port       int
	user       string
	clientKey  string        // private key that authorized_keys allows
	knownHosts string        // the host key for [127.0.0.1]:<port>
	log        string        // file of the output of sshd
	cmd        *exec.Cmd     // running sshd, nil before the start and after the stop
	done       chan struct{} // closed when sshd has exited
}

// procStat is what /proc/<pid>/stat tells about a process. The process ID with the
// start time identifies a process, since an ID is reused and the group can change.
type procStat struct {
	pid   int
	name  string
	state string
	ppid  int
	pgid  int
	start uint64 // start time in clock ticks after the boot
}

// missing skips the test for the reason or fails it in GitHub Actions, where the
// workflow runs every test.
func missing(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}

// requireProgram returns the path of the program name from PATH; without the program
// the test is skipped, and fails in GitHub Actions.
func requireProgram(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		missing(t, err.Error())
	}
	return path
}

// sshdProgram returns the program of MEGA_DOUB_IT_SSHD or /usr/sbin/sshd as an absolute
// path, which sshd needs to start its sessions; without the program the test is skipped,
// and fails in GitHub Actions.
func sshdProgram(t *testing.T) string {
	t.Helper()
	program := os.Getenv("MEGA_DOUB_IT_SSHD")
	if program == "" {
		program = "/usr/sbin/sshd"
	}
	path, err := exec.LookPath(program)
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		missing(t, fmt.Sprintf("sshd: %v", err))
	}
	return path
}

// startSSHD starts sshd with a new host key and a new client key of ssh-keygen in a
// temporary directory of the test and stops it when the test ends. A port that another
// process takes before sshd binds it gets two more tries with other ports.
func startSSHD(t *testing.T, sshd, keygen string) *sshServer {
	t.Helper()
	dir := t.TempDir()
	hostKey := filepath.Join(dir, "host_key")
	clientKey := filepath.Join(dir, "client_key")
	for _, key := range []string{hostKey, clientKey} {
		output(t, exec.Command(keygen, "-q", "-t", "ed25519", "-N", "", "-C",
			"mega-doub-it", "-f", key))
	}
	clientPub, err := os.ReadFile(clientKey + ".pub")
	must(t, err)
	authorized := filepath.Join(dir, "authorized_keys")
	must(t, os.WriteFile(authorized, clientPub, 0o600))
	hostPub, err := os.ReadFile(hostKey + ".pub")
	must(t, err)
	fields := strings.Fields(string(hostPub))
	if len(fields) < 2 {
		t.Fatalf("%s.pub holds no key: %q", hostKey, hostPub)
	}
	current, err := user.Current()
	must(t, err)
	s := &sshServer{user: current.Username, clientKey: clientKey,
		knownHosts: filepath.Join(dir, "known_hosts"), log: filepath.Join(dir, "sshd.log")}
	t.Cleanup(func() { s.stop(t) })
	for try := 1; ; try++ {
		s.port = freePort(t)
		err = s.start(sshd, dir, hostKey, authorized)
		if err == nil {
			break
		}
		if try == 3 {
			t.Fatalf("sshd: %v", err)
		}
	}
	line := fmt.Sprintf("[%s]:%d %s %s\n", loopback, s.port, fields[0], fields[1])
	must(t, os.WriteFile(s.knownHosts, []byte(line), 0o600))
	return s
}

// freePort returns a port of loopback that was free a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(loopback, "0"))
	must(t, err)
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address %v is not TCP", l.Addr())
	}
	must(t, l.Close())
	return addr.Port
}

// start writes the configuration for the port of s, runs sshd in the foreground with its
// output in the log and waits up to 10 seconds for the line of the log that sshd writes
// after it has bound the port; a connection could reach another process on the port. An
// sshd that exits before is an error.
func (s *sshServer) start(sshd, dir, hostKey, authorized string) error {
	config := filepath.Join(dir, "sshd_config")
	text := strings.Join([]string{
		"ListenAddress " + loopback,
		"Port " + strconv.Itoa(s.port),
		"HostKey " + hostKey,
		"PidFile " + filepath.Join(dir, "sshd.pid"),
		"AuthorizedKeysFile " + authorized,
		"UsePAM no",
		"StrictModes no",
		"PasswordAuthentication no",
		"LogLevel DEBUG1",
		// sshd serves sftp itself, so the sftp remote of TestRclone needs no program.
		"Subsystem sftp internal-sftp",
	}, "\n") + "\n"
	if err := os.WriteFile(config, []byte(text), 0o600); err != nil {
		return err
	}
	log, err := os.OpenFile(s.log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(sshd, "-D", "-e", "-f", config)
	cmd.Stdout, cmd.Stderr = log, log
	// The panic of -timeout skips the cleanups, so the death of the test binary kills
	// sshd; Go ends no thread of the tests before the binary exits.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	err = errors.Join(cmd.Start(), log.Close())
	if err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	s.cmd, s.done = cmd, done
	address := net.JoinHostPort(loopback, strconv.Itoa(s.port))
	listening := fmt.Sprintf("Server listening on %s port %d.", loopback, s.port)
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, err := os.ReadFile(s.log)
		if err == nil && strings.Contains(string(data), listening) {
			return nil
		}
		select {
		case <-done:
			s.cmd = nil
			return fmt.Errorf("sshd exited before it listened on %s:\n%s", address,
				s.tail())
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			s.halt()
			return fmt.Errorf("sshd does not listen on %s after 10s:\n%s", address,
				s.tail())
		}
	}
}

// halt ends a running sshd with SIGTERM, or with SIGKILL when it is still running 10
// seconds later, and waits for its exit.
func (s *sshServer) halt() {
	if s.cmd == nil {
		return
	}
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.done:
	case <-time.After(10 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.done
	}
	s.cmd = nil
}

// stop halts sshd and prints the end of its log when the test has failed.
func (s *sshServer) stop(t *testing.T) {
	s.halt()
	if t.Failed() {
		t.Logf("end of the log of sshd:\n%s", s.tail())
	}
}

// pid returns the process ID of the running sshd, or 0 without one.
func (s *sshServer) pid() int {
	if s.cmd == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// tail returns the last 40 lines of the log of sshd.
func (s *sshServer) tail() string {
	data, err := os.ReadFile(s.log)
	if err != nil {
		return err.Error()
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-40):], "\n")
}

// parseStat reads the process ID, the name, the state, the parent, the process group and
// the start time from the content of /proc/<pid>/stat; the name in parentheses may hold
// spaces and parentheses.
func parseStat(data string) (procStat, error) {
	open := strings.IndexByte(data, '(')
	end := strings.LastIndexByte(data, ')')
	if open < 0 || end < open {
		return procStat{}, fmt.Errorf("stat %q has no name", data)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(data[:open]))
	if err != nil {
		return procStat{}, fmt.Errorf("stat %q: %w", data, err)
	}
	// The name is followed by the state, the parent and the process group; field 22 of
	// the file, the start time, is the 20th word after the name.
	rest := strings.Fields(data[end+1:])
	if len(rest) < 20 {
		return procStat{}, fmt.Errorf("stat %q is too short", data)
	}
	ppid, err := strconv.Atoi(rest[1])
	if err != nil {
		return procStat{}, fmt.Errorf("stat %q: %w", data, err)
	}
	pgid, err := strconv.Atoi(rest[2])
	if err != nil {
		return procStat{}, fmt.Errorf("stat %q: %w", data, err)
	}
	start, err := strconv.ParseUint(rest[19], 10, 64)
	if err != nil {
		return procStat{}, fmt.Errorf("stat %q: %w", data, err)
	}
	return procStat{pid: pid, name: data[open+1 : end], state: rest[0], ppid: ppid,
		pgid: pgid, start: start}, nil
}

// readStat reads /proc/<pid>/stat of the process pid.
func readStat(pid int) (procStat, error) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return procStat{}, err
	}
	return parseStat(string(data))
}

// processes reads the stat of every process of /proc; a process that ends meanwhile is
// left out.
func processes() ([]procStat, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var stats []procStat
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		st, err := readStat(pid)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err != nil {
			return nil, err
		}
		stats = append(stats, st)
	}
	return stats, nil
}

// descendants returns the processes of stats below the roots, without the roots.
func descendants(stats []procStat, roots ...int) []procStat {
	children := map[int][]procStat{}
	for _, st := range stats {
		children[st.ppid] = append(children[st.ppid], st)
	}
	var found []procStat
	queue := slices.Clone(roots)
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		for _, child := range children[pid] {
			found = append(found, child)
			queue = append(queue, child.pid)
		}
	}
	return found
}

// running returns the processes of procs that still run. A process that has ended, is a
// zombie or whose ID now belongs to a process with another start time counts as ended;
// a change of the process group does not end a process.
func running(procs []procStat) []procStat {
	var left []procStat
	for _, p := range procs {
		st, err := readStat(p.pid)
		if err != nil || st.state == "Z" || st.start != p.start {
			continue
		}
		left = append(left, p)
	}
	return left
}

// killLeft kills with SIGKILL each process of left, which are processes of procs seen
// before: its current process group when the leader of the group is a process of procs
// with the same start time, otherwise the process alone.
func killLeft(procs, left []procStat) {
	for _, p := range left {
		st, err := readStat(p.pid)
		if err != nil || st.start != p.start {
			continue
		}
		led := slices.ContainsFunc(procs, func(q procStat) bool {
			if q.pid != st.pgid {
				return false
			}
			leader, err := readStat(q.pid)
			return err == nil && leader.start == q.start
		})
		if led {
			_ = syscall.Kill(-st.pgid, syscall.SIGKILL)
		} else {
			_ = syscall.Kill(st.pid, syscall.SIGKILL)
		}
	}
}

// awaitGone waits until the deadline for the end of every process of procs. Then it
// kills with SIGKILL each process left, see killLeft, waits up to 5 more seconds for
// their end and returns an error that names them.
func awaitGone(procs []procStat, deadline time.Time) error {
	for {
		left := running(procs)
		if len(left) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			killLeft(procs, left)
			var names []string
			for _, p := range left {
				names = append(names, fmt.Sprintf("%d (%s)", p.pid, p.name))
			}
			for end := time.Now().Add(5 * time.Second); len(running(left)) > 0 &&
				time.Now().Before(end); {
				time.Sleep(100 * time.Millisecond)
			}
			return fmt.Errorf("processes still run at %s: %s",
				deadline.Format(time.RFC3339), strings.Join(names, ", "))
		}
		time.Sleep(100 * time.Millisecond)
	}
}
