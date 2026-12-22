//go:build integration && linux

package integration

// cspell:ignore fsynclock mongoconn mongofsync

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/engine/pkg/freezer/mongofsync"
	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

const (
	// mongoFreezeDatabase is the database of the writes of TestMongoFreeze.
	mongoFreezeDatabase = "it_freeze"
	// freezeTimeout limits one call of the provider in TestMongoFreeze.
	freezeTimeout = 2 * time.Minute
	// writeAllowed is the result of writeResult when the server takes the write.
	writeAllowed = "ok"
	// writeLocked is the result of writeResult when the lock holds the write up to its
	// maxTimeMS: the code MaxTimeMSExpired.
	writeLocked = "code 50"
)

// Variables of the child process of TestMongoFreeze: its directory, the port of the
// server and the password of mongoAdmin.
var (
	freezeChildDir      = project.EnvPrefix + "IT_FREEZE_CHILD_DIR"
	freezeChildPort     = project.EnvPrefix + "IT_FREEZE_CHILD_PORT"
	freezeChildPassword = project.EnvPrefix + "IT_FREEZE_CHILD_PASSWORD"
)

// lockMarker is a part of the command fsyncLock of the provider in the wire message:
// the key forBackup, which only that command has.
var lockMarker = []byte("forBackup\x00")

// errReplyLost is the error of the read of lossyConn that drops the reply.
var errReplyLost = errors.New("reply dropped by the test")

// TestMongoFreeze runs the provider mongo-fsynclock on a server of every version in
// parallel: the window holds the writes until Thaw, a second provider on the same
// server fails while the first holds it, a lost reply of fsyncLock and a killed process
// leave the lock, and Recover releases it.
func TestMongoFreeze(t *testing.T) {
	if dir := os.Getenv(freezeChildDir); dir != "" {
		runFreezeChild(t, dir)
		return
	}
	s := newMongoStand(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			t.Parallel()
			testMongoFreeze(t, s, version)
		})
	}
}

// testMongoFreeze is TestMongoFreeze for one version.
func testMongoFreeze(t *testing.T, s *mongoStand, version string) {
	m := s.start(t, version)
	requireWrite(t, m, writeAllowed)
	direct := mongoconn.ThroughDirect
	t.Run("window", func(t *testing.T) {
		f := newMongoFreezer(t, m.port, m.adminPassword, transport.NewLocal(), direct)
		freeze(t, f)
		requireWrite(t, m, writeLocked)
		thaw(t, f)
		requireWrite(t, m, writeAllowed)
	})
	t.Run("exclusive", func(t *testing.T) {
		first := newMongoFreezer(t, m.port, m.adminPassword, transport.NewLocal(), direct)
		second := newMongoFreezer(t, m.port, m.adminPassword, transport.NewLocal(),
			direct)
		freeze(t, first)
		ctx, cancel := context.WithTimeout(context.Background(), freezeTimeout)
		defer cancel()
		if err := second.Freeze(ctx); err == nil ||
			!strings.Contains(err.Error(), "already locked") {
			t.Fatalf("second Freeze() error = %v, want already locked", err)
		}
		recoverFreeze(t, second)
		requireWrite(t, m, writeLocked)
		thaw(t, first)
		requireWrite(t, m, writeAllowed)
	})
	t.Run("lost reply", func(t *testing.T) {
		tr := &lossyTransport{Transport: transport.NewLocal()}
		f := newMongoFreezer(t, m.port, m.adminPassword, tr, mongoconn.ThroughTunnel)
		ctx, cancel := context.WithTimeout(context.Background(), freezeTimeout)
		defer cancel()
		if err := f.Freeze(ctx); err == nil {
			t.Fatal("Freeze() error = nil, want the lost reply")
		}
		if !tr.dropped.Load() {
			t.Fatal("the reply of fsyncLock was not dropped")
		}
		requireWrite(t, m, writeLocked)
		recoverFreeze(t, f)
		requireWrite(t, m, writeAllowed)
		recoverFreeze(t, f)
	})
	t.Run("killed", func(t *testing.T) {
		killFrozenChild(t, m)
		requireWrite(t, m, writeLocked)
		f := newMongoFreezer(t, m.port, m.adminPassword, transport.NewLocal(), direct)
		recoverFreeze(t, f)
		requireWrite(t, m, writeAllowed)
	})
}

// newMongoFreezer returns the provider for the server on the port of loopback with the
// user mongoAdmin, the transport tr and through.
func newMongoFreezer(t *testing.T, port int, password string, tr transport.Transport,
	through string) hook.Freezer {
	t.Helper()
	mongofsync.Register()
	user, ref := mongoAdmin, secret.Ref("it:admin")
	address := net.JoinHostPort(loopback, strconv.Itoa(port))
	cfg := mongofsync.Config{
		FreezerBase: config.FreezerBase{Provider: mongofsync.Provider},
		Config: mongoconn.Config{Hosts: []string{address}, User: &user, Password: ref,
			Through: &through},
	}
	f, err := hook.BuildFreezer(mongofsync.Provider, hook.WithFreezerConfig(cfg),
		hook.WithFreezerTransport(tr),
		hook.WithFreezerResolver(connSecrets{ref: password}))
	if err != nil {
		t.Fatalf("hook.BuildFreezer() error = %v", err)
	}
	return f
}

// freeze calls Freeze of f and fails the test on its error.
func freeze(t *testing.T, f hook.Freezer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), freezeTimeout)
	defer cancel()
	if err := f.Freeze(ctx); err != nil {
		t.Fatalf("Freeze() error = %v", err)
	}
}

// thaw calls Thaw of f and fails the test on its error.
func thaw(t *testing.T, f hook.Freezer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), freezeTimeout)
	defer cancel()
	if err := f.Thaw(ctx); err != nil {
		t.Fatalf("Thaw() error = %v", err)
	}
}

// recoverFreeze calls Recover of f and fails the test on its error.
func recoverFreeze(t *testing.T, f hook.Freezer) {
	t.Helper()
	r, ok := f.(hook.Recoverer)
	if !ok {
		t.Fatalf("%T is not a hook.Recoverer", f)
	}
	ctx, cancel := context.WithTimeout(context.Background(), freezeTimeout)
	defer cancel()
	if err := r.Recover(ctx); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
}

// requireWrite checks that an insert of mongoAdmin with maxTimeMS of 3 seconds into
// mongoFreezeDatabase ends with want: writeAllowed or writeLocked.
func requireWrite(t *testing.T, m *mongoServer, want string) {
	t.Helper()
	script := `try {
	const r = db.getSiblingDB("` + mongoFreezeDatabase + `").runCommand(
		{insert: "items", documents: [{n: 1}], maxTimeMS: 3000});
	print(r.ok === 1 ? "` + writeAllowed + `" : "code " + r.code);
} catch (e) {
	print("code " + e.code);
}`
	got, err := m.mongosh(mongoAdmin, script)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("write = %q, want %q", got, want)
	}
}

// killFrozenChild runs the test binary as a child that freezes the server of m, waits
// for its file ready and kills it.
func killFrozenChild(t *testing.T, m *mongoServer) {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMongoFreeze$", "-test.count=1")
	cmd.Env = append(os.Environ(), freezeChildDir+"="+dir,
		freezeChildPort+"="+strconv.Itoa(m.port),
		freezeChildPassword+"="+m.adminPassword)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	ready := filepath.Join(dir, "ready")
	deadline := time.After(freezeTimeout)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case <-done:
			t.Fatalf("child ended before the freeze, output:\n%s", output.String())
		case <-deadline:
			_ = cmd.Process.Kill()
			<-done
			t.Fatalf("child did not freeze in %s, output:\n%s", freezeTimeout,
				output.String())
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-done
}

// runFreezeChild freezes the server of the variables of the child process, creates the
// file ready in dir and waits to be killed.
func runFreezeChild(t *testing.T, dir string) {
	port, err := strconv.Atoi(os.Getenv(freezeChildPort))
	must(t, err)
	f := newMongoFreezer(t, port, os.Getenv(freezeChildPassword), transport.NewLocal(),
		mongoconn.ThroughDirect)
	freeze(t, f)
	must(t, os.WriteFile(filepath.Join(dir, "ready"), nil, 0o600))
	time.Sleep(5 * time.Minute)
	t.Fatal("child is not killed in 5 minutes")
}

// lossyTransport is the transport local whose connections drop the reply of the first
// fsyncLock of the provider: the server takes the lock, the client never learns it.
type lossyTransport struct {
	transport.Transport
	dropped atomic.Bool
}

// Dial dials through the transport local.
func (l *lossyTransport) Dial(ctx context.Context, network,
	address string) (net.Conn, error) {
	conn, err := l.Transport.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &lossyConn{Conn: conn, owner: l}, nil
}

// lossyConn is a connection of lossyTransport. After it sends the first fsyncLock of
// the provider, its next read waits for the reply, so the server has taken the lock,
// then closes the connection and fails.
type lossyConn struct {
	net.Conn
	owner  *lossyTransport
	losing atomic.Bool
}

func (c *lossyConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err == nil && bytes.Contains(p, lockMarker) &&
		c.owner.dropped.CompareAndSwap(false, true) {
		c.losing.Store(true)
	}
	return n, err
}

func (c *lossyConn) Read(p []byte) (int, error) {
	if !c.losing.Load() {
		return c.Conn.Read(p)
	}
	_, _ = c.Conn.Read(p)
	_ = c.Close()
	return 0, errReplyLost
}
