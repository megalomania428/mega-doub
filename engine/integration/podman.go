//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore subtests

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// standLabel marks every container of the stands of the tests.
	standLabel = "mega-doub-it"
	// standLabelPID and standLabelStart hold the process ID of the test binary and its
	// start time (field 22 of /proc/<pid>/stat): if no such process runs, the container
	// belongs to a killed test.
	standLabelPID   = standLabel + ".pid"
	standLabelStart = standLabel + ".start"
	// callTimeout is how long one call of a program that probes a server or a
	// container, or prints a version, may take.
	callTimeout = 10 * time.Second
	// removeTimeout is how long podman rm of a container may take.
	removeTimeout = 2 * time.Minute
	// logsTimeout is how long podman logs of a container may take.
	logsTimeout = 5 * time.Second
	// waitDelay is how long a killed program may keep the test waiting: descendants
	// of a hung program can hold its pipes open.
	waitDelay = 2 * time.Second
	// logLines is how many last lines of the log of a container a failure prints.
	logLines = 40
	// secretMask replaces a password in a message of the test.
	secretMask = "***"
	// readyPoll is the pause of waitContainer between two probes of a server.
	readyPoll = 200 * time.Millisecond
	// loopbackPortAttempts is how many times runOnLoopbackPort starts a container while
	// podman cannot publish the port.
	loopbackPortAttempts = 5
	// loopbackPortPause is how long runOnLoopbackPort waits, after the removal of the
	// container of a busy port, before the next start.
	loopbackPortPause = time.Second
	// loopbackPortCandidates is how many candidate ports one start of runOnLoopbackPort
	// may take before there is no allowed port.
	loopbackPortCandidates = 32
)

// podmanCommand returns the command of the program podman with the arguments that the
// context ends.
func podmanCommand(ctx context.Context, podman string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, podman, args...)
	cmd.WaitDelay = waitDelay
	return cmd
}

// containerExists reports whether the program podman knows the container name. Only
// exit code 1 of podman container exists means that it does not: another failure, such
// as 125 of a broken storage, is an error.
func containerExists(podman, name string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	cmd := podmanCommand(ctx, podman, "container", "exists", name)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("podman container exists %s: %w: %s", name, err,
		bytes.TrimSpace(out))
}

// containerLogs returns the last logLines lines of the log of the container name
// without the secrets. A hung podman cannot hold the test for more than logsTimeout.
func containerLogs(podman, name string, secrets ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), logsTimeout)
	defer cancel()
	var out bytes.Buffer
	cmd := podmanCommand(ctx, podman, "logs", name)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return redactSecrets(fmt.Sprintf("podman logs %s: %v: %s", name, err, out.String()),
			secrets...)
	}
	return redactSecrets(lastLines(out.String(), logLines), secrets...)
}

// removeContainer removes the container name with its anonymous volumes at once,
// without a clean stop; a container that is already gone is no error.
func removeContainer(podman, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()
	_, err := commandOutput("podman rm "+name, podmanCommand(ctx, podman, "rm", "-f", "-v",
		"-t", "0", "--ignore", name))
	return err
}

// waitContainer polls probe of the server of the container name until it succeeds or
// ready passes. A stopped container or a late server is an error with the log end. A
// hung probe delays the end by callTimeout at most.
func waitContainer(podman, name string, ready time.Duration,
	probe func(ctx context.Context) error, logs func() string) error {
	return waitContainerUntil(podman, name, time.Now().Add(ready), ready, probe, logs)
}

// waitContainerUntil is waitContainer up to the moment deadline, which ready after the
// start of a wait of several steps is: a late step gets the rest, and an error names
// ready, the whole time.
func waitContainerUntil(podman, name string, deadline time.Time, ready time.Duration,
	probe func(ctx context.Context) error, logs func() string) error {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	var lastErr error
	for ctx.Err() == nil {
		call, stop := context.WithTimeout(ctx, callTimeout)
		err := probe(call)
		stop()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			break
		}
		call, stop = context.WithTimeout(ctx, callTimeout)
		state, err := commandOutput("podman inspect "+name, podmanCommand(call, podman,
			"inspect", "--format", "{{.State.Running}}", name))
		stop()
		if err != nil {
			lastErr = err
		} else if state != "true" {
			return fmt.Errorf("container %s stopped before the server was ready:\n%s",
				name, logs())
		}
		select {
		case <-ctx.Done():
		case <-time.After(readyPoll):
		}
	}
	if lastErr != nil {
		return fmt.Errorf("server of %s is not ready after %s (%v):\n%s", name, ready,
			lastErr, logs())
	}
	return fmt.Errorf("server of %s is not ready after %s:\n%s", name, ready, logs())
}

// probePort connects to the port that the container name publishes on the loopback of
// the host and runs exchange on the connection, which ends after callTimeout. Every
// failure names the published port of the container.
func probePort(name string, port int, exchange func(conn net.Conn) error) error {
	address := net.JoinHostPort(loopback, strconv.Itoa(port))
	conn, err := net.DialTimeout("tcp", address, callTimeout)
	if err != nil {
		return fmt.Errorf("published port of %s: %w", name, err)
	}
	// Only the answer matters, not the end of the connection that the server closes.
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(callTimeout)); err != nil {
		return fmt.Errorf("published port of %s: %w", name, err)
	}
	if err := exchange(conn); err != nil {
		return fmt.Errorf("published port of %s: %w", name, err)
	}
	return nil
}

// portBusy reports whether err of podman run says that the published port is taken: the
// port was free when the candidate was picked, but another process has bound it since.
func portBusy(err error) bool {
	return err != nil &&
		strings.Contains(strings.ToLower(err.Error()), "address already in use")
}

// loopbackPortConfig is what the options of runOnLoopbackPort set.
type loopbackPortConfig struct {
	candidate func() int // source of the candidate ports
	excluded  int        // the port that no start uses, 0 for none
}

// loopbackPortOption changes the choice of the ports of one runOnLoopbackPort.
type loopbackPortOption func(*loopbackPortConfig)

// withPortSource makes source, instead of freePort, give the candidate ports.
func withPortSource(source func() int) loopbackPortOption {
	return func(cfg *loopbackPortConfig) { cfg.candidate = source }
}

// withExcludedPort makes runOnLoopbackPort reject the candidate port before any start.
func withExcludedPort(port int) loopbackPortOption {
	return func(cfg *loopbackPortConfig) { cfg.excluded = port }
}

// pick returns the first candidate port that is not excluded and is not in busy, from
// at most loopbackPortCandidates candidates.
func (cfg *loopbackPortConfig) pick(busy []int) (int, error) {
	for range loopbackPortCandidates {
		port := cfg.candidate()
		if port != cfg.excluded && !slices.Contains(busy, port) {
			return port, nil
		}
	}
	return 0, fmt.Errorf("none of %d candidate ports is allowed: excluded port %d, "+
		"busy ports %v", loopbackPortCandidates, cfg.excluded, busy)
}

// runOnLoopbackPort starts a container on a free port of loopback with run, which gets
// the port and starts the container once, and returns the function that removes this
// container with its failure, if any. A start that fails because podman cannot publish
// the port, see portBusy, is repeated up to loopbackPortAttempts times on another port,
// after the removal of its container and loopbackPortPause. Any other failure, a failed
// removal and the last busy port end the repetition with an error. A successful start
// hands its container to the caller through the closure of run.
func runOnLoopbackPort(t *testing.T, run func(port int) (discard func() error,
	err error), opts ...loopbackPortOption) error {
	t.Helper()
	cfg := loopbackPortConfig{candidate: func() int { return freePort(t) }}
	for _, opt := range opts {
		opt(&cfg)
	}
	var busy []int
	for attempt := 1; ; attempt++ {
		port, err := cfg.pick(busy)
		if err != nil {
			return fmt.Errorf("attempt %d: %w", attempt, err)
		}
		discard, err := run(port)
		if err == nil {
			return nil
		}
		if !portBusy(err) {
			return err
		}
		if attempt == loopbackPortAttempts {
			return fmt.Errorf("port busy in all %d attempts, the last on %d: %w", attempt,
				port, err)
		}
		busy = append(busy, port)
		t.Logf("attempt %d: port %d is busy, the container goes away: %v", attempt, port,
			err)
		if rmErr := discard(); rmErr != nil {
			return errors.Join(fmt.Errorf("attempt %d on busy port %d: %w", attempt, port,
				err), fmt.Errorf("removal of the container of the attempt: %w", rmErr))
		}
		time.Sleep(loopbackPortPause)
	}
}

// commandOutput runs cmd and returns its stdout without the surrounding white space. A
// failure has what, the error and both outputs, but no arguments of the command.
func commandOutput(what string, cmd *exec.Cmd) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %w: %s %s", what, err,
			bytes.TrimSpace(stdout.Bytes()), bytes.TrimSpace(stderr.Bytes()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// redactSecrets returns s with every non-empty secret replaced by secretMask.
func redactSecrets(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, secretMask)
		}
	}
	return s
}

// lastLines returns the last n lines of s.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// serverTiming is the version of the server of a new container, such as 18.7, how long
// its podman run took, with the pull of its image, and how long its server took to
// become ready after that.
type serverTiming struct {
	server string
	run    time.Duration
	ready  time.Duration
}

// serverTimings keeps, for every version of a stand, the times of the new container
// whose podman run took longest, which pulled the image. Subtests note in parallel.
type serverTimings[K comparable] struct {
	mu      sync.Mutex
	slowest map[K]serverTiming
}

// note keeps the times of a new server of the version when its podman run took longer
// than that of every new server of the version noted before.
func (p *serverTimings[K]) note(version K, timing serverTiming) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if kept, ok := p.slowest[version]; !ok || timing.run > kept.run {
		p.slowest[version] = timing
	}
}

// times returns a copy of the kept times.
func (p *serverTimings[K]) times() map[K]serverTiming {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.slowest)
}

// summaryLine returns the line title of the summary of scripts/tests/integration.sh:
// for each version, the server version and the run and readiness times of the kept
// container, or "-" when no server became ready.
func summaryLine[K comparable](title, prefix string, versions []K,
	times map[K]serverTiming) string {
	parts := make([]string, 0, len(versions))
	for _, version := range versions {
		timing, ok := times[version]
		if !ok {
			parts = append(parts, fmt.Sprintf("%s%v -", prefix, version))
			continue
		}
		parts = append(parts, fmt.Sprintf("%s%v %s %s + %s", prefix, version,
			timing.server, timing.run.Round(time.Millisecond),
			timing.ready.Round(time.Millisecond)))
	}
	return title + ": " + strings.Join(parts, ", ")
}

// writeSummary writes the line into the log of the test and appends it to the file
// path that scripts/tests/integration.sh prints; with path "" only into the log.
func writeSummary(t *testing.T, path, line string) {
	t.Helper()
	t.Log(line)
	if path == "" {
		return
	}
	if err := appendLine(path, line); err != nil {
		t.Errorf("summary: %v", err)
	}
}

// appendLine appends the line to the file path, creating the file when it is absent.
func appendLine(path, line string) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	_, err = fmt.Fprintln(f, line)
	return err
}
