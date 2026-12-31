//go:build integration && linux

package integration

// cspell:ignore binlog ftwrl gtid innodb keygen mariadb mysqlconn mysqlftwrl processlist
// cspell:ignore sshd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/freezer/mysqlftwrl"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

const (
	// ftwrlDatabase holds the table t of the writes and the table w of the long UPDATE
	// of TestMysqlFtwrl.
	ftwrlDatabase = "it_ftwrl"
	// ftwrlStatusFile is the result file of the provider in the directory of the source.
	ftwrlStatusFile = "binlog_status.yaml"
	// ftwrlWait is how long a check of TestMysqlFtwrl waits for the server.
	ftwrlWait = 30 * time.Second
	// ftwrlPoll is the pause between the polls of the server.
	ftwrlPoll = 200 * time.Millisecond
	// ftwrlWaitingQuery counts the sessions that wait for the lock of the provider:
	// MySQL and MariaDB name the state differently.
	ftwrlWaitingQuery = "SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE " +
		"STATE IN ('Waiting for global read lock', 'Waiting for backup lock');\n"
	// ftwrlUserLock is the user lock that the long UPDATE of the table w waits for.
	ftwrlUserLock = "it_ftwrl_update"
	// ftwrlUpdateQuery counts the sessions whose long UPDATE waits for ftwrlUserLock.
	ftwrlUpdateQuery = "SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE " +
		"INFO LIKE 'UPDATE " + ftwrlDatabase + ".w%' AND STATE = 'User lock';\n"
)

// ftwrlStatus is the content of the result file of the provider.
type ftwrlStatus struct {
	Binlog   string `yaml:"binlog"`
	File     string `yaml:"file"`
	Position uint64 `yaml:"position"`
	GTID     string `yaml:"gtid"`
}

// ftwrlAddress is the address of the server in the fields of the provider.
type ftwrlAddress struct {
	host string
	port int
}

// ftwrlClient is the client of the provider: driver, or mysql with the wrappers of the
// programs in bin, run_on and, for run_on: local, the local transport.
type ftwrlClient struct {
	client string
	bin    string
	runOn  string
	local  transport.Transport
}

// TestMysqlFtwrl runs the provider mysql-ftwrl on a server of every version of the stand
// in parallel, with the client driver and with the client mysql: a write waits in the
// window and passes after Thaw, which writes the coordinates of the binary log; a killed
// session drops the lock and fails Thaw; a long UPDATE makes Freeze fail after
// lock_wait_timeout and leaves nothing locked.
func TestMysqlFtwrl(t *testing.T) {
	mysqlftwrl.Register()
	s := newMysqlStand(t)
	sshd := startSSHD(t, sshdProgram(t), requireProgram(t, "ssh-keygen"))
	for _, kind := range s.servers {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			testMysqlFtwrl(t, s, sshd, kind)
		})
	}
}

// testMysqlFtwrl is TestMysqlFtwrl for one server.
func testMysqlFtwrl(t *testing.T, s *mysqlStand, sshd *sshServer, kind mysqlKind) {
	m := s.start(t, kind)
	m.sql(t, "", fmt.Sprintf("CREATE DATABASE %[1]s;\n"+
		"CREATE TABLE %[1]s.t (id INT PRIMARY KEY) ENGINE=InnoDB;\n"+
		"CREATE TABLE %[1]s.w (id INT PRIMARY KEY, v INT) ENGINE=InnoDB;\n"+
		"INSERT INTO %[1]s.w VALUES (1, 0);\n", ftwrlDatabase))
	must(t, m.startLocal(t))
	socket := ftwrlAddress{host: m.socket, port: mysqlClosedPort}
	// The sshd of the test runs on the host, where the container publishes the port.
	tcp := ftwrlAddress{host: loopback, port: m.port}
	inner, err := strconv.Atoi(mysqlPort)
	must(t, err)
	// The programs in the container of the server reach it on its port there.
	innerTCP := ftwrlAddress{host: loopback, port: inner}
	driver := ftwrlClient{client: mysqlconn.ClientDriver}
	// The programs of the client mysql run in the container of the server, where the
	// socket of the server is, or, with run_on: local, reach the tunnel on the host.
	program := ftwrlClient{client: mysqlconn.ClientMysql, bin: m.bin}
	local := ftwrlClient{client: mysqlconn.ClientMysql, bin: m.localBin,
		runOn: mysqlconn.RunOnLocal, local: transport.NewLocal()}
	t.Run("window local socket", func(t *testing.T) {
		testFtwrlWindow(t, m, transport.NewLocal(), socket, driver, 1)
	})
	t.Run("window ssh tcp", func(t *testing.T) {
		testFtwrlWindow(t, m, ftwrlSSH(t, sshd), tcp, driver, 2)
	})
	t.Run("killed session", func(t *testing.T) {
		testFtwrlKilled(t, m, socket, driver, 3)
	})
	t.Run("lock wait timeout", func(t *testing.T) {
		testFtwrlLockWait(t, m, socket, driver, 4)
	})
	t.Run("mysql window local socket", func(t *testing.T) {
		testFtwrlWindow(t, m, transport.NewLocal(), socket, program, 5)
	})
	t.Run("mysql window ssh tcp", func(t *testing.T) {
		testFtwrlWindow(t, m, ftwrlSSH(t, sshd), innerTCP, program, 6)
	})
	t.Run("mysql window run_on local", func(t *testing.T) {
		testFtwrlWindow(t, m, transport.NewLocal(), socket, local, 7)
	})
	t.Run("mysql killed session", func(t *testing.T) {
		testFtwrlKilled(t, m, socket, program, 8)
	})
	t.Run("mysql lock wait timeout", func(t *testing.T) {
		testFtwrlLockWait(t, m, socket, program, 9)
	})
}

// ftwrlSSH returns the transport ssh on the sshd of the test, closed after the test.
func ftwrlSSH(t *testing.T, sshd *sshServer) transport.Transport {
	t.Helper()
	settings := config.TargetSettings{Name: "ftwrl", Host: loopback, Port: sshd.port,
		Transport: transport.KindSSH, User: sshd.user, KnownHosts: sshd.knownHosts,
		Auth: []string{"key"}, Key: secret.Ref("file:" + sshd.clientKey),
		ConnectTimeout: config.Duration(10 * time.Second)}
	tr, err := transport.NewSSH(transport.WithResolver(secret.New(secret.VaultOptions{})),
		transport.WithTarget(settings))
	must(t, err)
	t.Cleanup(func() { _ = tr.Close() })
	return tr
}

// newFtwrlFreezer returns the provider for m at addr as mysqlBackupUser with the client
// c, the transport tr and lock_wait_timeout wait, with its directory of the source and
// the buffer of its JSON log. The client mysql gets the flavor of m. It runs FLUSH
// PRIVILEGES first, as checkMysqlDriver does.
func newFtwrlFreezer(t *testing.T, m *mysqlServer, tr transport.Transport,
	addr ftwrlAddress, c ftwrlClient, wait time.Duration) (hook.Freezer, string,
	*bytes.Buffer) {
	t.Helper()
	m.sql(t, "", "FLUSH PRIVILEGES;\n")
	user, timeout := mysqlBackupUser, config.Duration(wait)
	cfg := mysqlftwrl.Config{
		FreezerBase: config.FreezerBase{Provider: mysqlftwrl.Provider},
		Config: mysqlconn.Config{Host: &addr.host, Port: &addr.port, User: &user,
			Password: mysqlConnRef, Client: &c.client},
		LockWaitTimeout: &timeout,
	}
	if c.client == mysqlconn.ClientMysql {
		flavor := mysqlconn.FamilyMySQL
		if m.family.mariadb {
			flavor = mysqlconn.FamilyMariaDB
		}
		cfg.BinDir, cfg.Flavor = &c.bin, &flavor
	}
	if c.runOn != "" {
		cfg.RunOn = &c.runOn
	}
	dir, logs := t.TempDir(), &bytes.Buffer{}
	f, err := hook.BuildFreezer(mysqlftwrl.Provider, hook.WithFreezerConfig(cfg),
		hook.WithFreezerDir(dir), hook.WithFreezerTransport(tr),
		hook.WithFreezerLocalTransport(c.local),
		hook.WithFreezerResolver(connSecrets{mysqlConnRef: m.password}),
		hook.WithFreezerLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	if err != nil {
		t.Fatalf("hook.BuildFreezer() error = %v", err)
	}
	return f, dir, logs
}

// startFtwrlQuery runs script as root on m in the background and returns the channel of
// its error; the run ends with the test at the latest.
func startFtwrlQuery(t *testing.T, m *mysqlServer, script string) <-chan error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		_, err := m.query(ctx, "root", m.rootPassword, "", script)
		done <- err
	}()
	return done
}

// startFtwrlInsert inserts id into the table t in the background, see startFtwrlQuery.
func startFtwrlInsert(t *testing.T, m *mysqlServer, id int) <-chan error {
	t.Helper()
	return startFtwrlQuery(t, m, fmt.Sprintf("INSERT INTO %s.t VALUES (%d);\n",
		ftwrlDatabase, id))
}

// waitFtwrlCount polls the count of query until it is not zero and fails the test
// after ftwrlWait; what names the awaited state.
func waitFtwrlCount(t *testing.T, m *mysqlServer, query, what string) {
	t.Helper()
	deadline := time.Now().Add(ftwrlWait)
	for {
		if out := strings.TrimSpace(m.sql(t, "", query)); out != "" && out != "0" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not seen in %s", what, ftwrlWait)
		}
		time.Sleep(ftwrlPoll)
	}
}

// requireFtwrlDone waits for done for ftwrlWait and fails the test on its error.
func requireFtwrlDone(t *testing.T, done <-chan error, what string) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(ftwrlWait):
		t.Fatalf("%s: did not end in %s", what, ftwrlWait)
	}
}

// ftwrlExpected returns the coordinates of m by a second session of root, while the
// lock of the provider holds them still.
func ftwrlExpected(t *testing.T, m *mysqlServer) ftwrlStatus {
	t.Helper()
	statusQuery := "SHOW BINARY LOG STATUS;\n"
	gtidQuery := "SELECT REPLACE(@@GLOBAL.gtid_executed, '\\n', '');\n"
	if m.family.mariadb {
		statusQuery, gtidQuery = "SHOW BINLOG STATUS;\n", "SELECT @@GLOBAL.gtid_binlog_pos;\n"
	}
	out := strings.TrimSpace(m.sql(t, "", statusQuery))
	if out == "" {
		return ftwrlStatus{Binlog: "off"}
	}
	fields := strings.Split(out, "\t")
	if len(fields) < 2 {
		t.Fatalf("binary log status = %q, want the file and the position", out)
	}
	position, err := strconv.ParseUint(fields[1], 10, 64)
	must(t, err)
	return ftwrlStatus{Binlog: "on", File: fields[0], Position: position,
		GTID: strings.TrimSpace(m.sql(t, "", gtidQuery))}
}

// testFtwrlWindow checks that a write with id waits in the window of the provider with
// the client c at addr through tr and passes after Thaw, and the result file of Thaw.
func testFtwrlWindow(t *testing.T, m *mysqlServer, tr transport.Transport,
	addr ftwrlAddress, c ftwrlClient, id int) {
	f, dir, logs := newFtwrlFreezer(t, m, tr, addr, c, time.Minute)
	// The end of ctx of Freeze aborts the session, so ctx lasts the whole window.
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	if err := f.Freeze(ctx); err != nil {
		t.Fatalf("Freeze() error = %v", err)
	}
	insert := startFtwrlInsert(t, m, id)
	waitFtwrlCount(t, m, ftwrlWaitingQuery, "the write waiting for the lock")
	want := ftwrlExpected(t, m)
	select {
	case err := <-insert:
		t.Fatalf("the write ended in the window, error = %v", err)
	default:
	}
	if err := f.Thaw(ctx); err != nil {
		t.Fatalf("Thaw() error = %v", err)
	}
	requireFtwrlDone(t, insert, "the write after Thaw")
	data, err := os.ReadFile(filepath.Join(dir, ftwrlStatusFile))
	must(t, err)
	var got ftwrlStatus
	if err := yaml.Load(data, &got); err != nil {
		t.Fatalf("load %s %q: %v", ftwrlStatusFile, data, err)
	}
	if got != want {
		t.Errorf("%s = %+v, want %+v", ftwrlStatusFile, got, want)
	}
	record := `"msg":"mysql server","version":"` + m.version + "."
	if !strings.Contains(logs.String(), record) {
		t.Errorf("log of the provider = %q, want the record mysql server of %s",
			logs.String(), m.version)
	}
}

// testFtwrlKilled checks that KILL of the session of the provider with the client c drops
// the lock, so a waiting write with id passes, and that Thaw then fails without the
// result file.
func testFtwrlKilled(t *testing.T, m *mysqlServer, addr ftwrlAddress, c ftwrlClient,
	id int) {
	f, dir, _ := newFtwrlFreezer(t, m, transport.NewLocal(), addr, c, time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	if err := f.Freeze(ctx); err != nil {
		t.Fatalf("Freeze() error = %v", err)
	}
	insert := startFtwrlInsert(t, m, id)
	waitFtwrlCount(t, m, ftwrlWaitingQuery, "the write waiting for the lock")
	session := strings.TrimSpace(m.sql(t, "", "SELECT ID FROM "+
		"information_schema.PROCESSLIST WHERE USER = '"+mysqlBackupUser+"';\n"))
	if _, err := strconv.Atoi(session); err != nil {
		t.Fatalf("sessions of %s = %q, want the one of the provider", mysqlBackupUser,
			session)
	}
	m.sql(t, "", "KILL "+session+";\n")
	requireFtwrlDone(t, insert, "the write after KILL of the session")
	lost := "global read lock was lost before thaw"
	if err := f.Thaw(ctx); err == nil || !strings.Contains(err.Error(), lost) {
		t.Errorf("Thaw() error = %v, want %q in it", err, lost)
	}
	if _, err := os.Stat(filepath.Join(dir, ftwrlStatusFile)); !errors.Is(err,
		fs.ErrNotExist) {
		t.Errorf("stat of %s after a failed Thaw: error = %v, want none", ftwrlStatusFile,
			err)
	}
}

// testFtwrlLockWait checks that Freeze with the client c fails after lock_wait_timeout
// while a long UPDATE runs, and that a write with id then passes before the UPDATE ends.
// The UPDATE waits for a user lock of the test, so the test ends it after the write.
func testFtwrlLockWait(t *testing.T, m *mysqlServer, addr ftwrlAddress, c ftwrlClient,
	id int) {
	holder, err := openMysql(t, m).Conn(context.Background())
	must(t, err)
	t.Cleanup(func() { _ = holder.Close() })
	var locked int
	must(t, holder.QueryRowContext(context.Background(), "SELECT GET_LOCK(?, 10)",
		ftwrlUserLock).Scan(&locked))
	if locked != 1 {
		t.Fatalf("GET_LOCK of %s = %d, want 1", ftwrlUserLock, locked)
	}
	update := startFtwrlQuery(t, m, "UPDATE "+ftwrlDatabase+
		".w SET v = v + 1 WHERE GET_LOCK('"+ftwrlUserLock+"', 300) = 1;\n")
	waitFtwrlCount(t, m, ftwrlUpdateQuery, "the long UPDATE")
	f, _, _ := newFtwrlFreezer(t, m, transport.NewLocal(), addr, c, 2*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	err = f.Freeze(ctx)
	if err == nil || !strings.Contains(err.Error(), "lock_wait_timeout of 2s exceeded") {
		t.Fatalf("Freeze() error = %v, want lock_wait_timeout of 2s exceeded", err)
	}
	insert := startFtwrlInsert(t, m, id)
	select {
	case err := <-insert:
		if err != nil {
			t.Fatalf("the write after the failed Freeze: %v", err)
		}
	case err := <-update:
		t.Fatalf("the long UPDATE ended before the write, error = %v", err)
	case <-time.After(ftwrlWait):
		t.Fatalf("the write did not end in %s: it may wait for a lock that the failed "+
			"Freeze left", ftwrlWait)
	}
	_, err = holder.ExecContext(ctx, "DO RELEASE_LOCK(?)", ftwrlUserLock)
	must(t, err)
	requireFtwrlDone(t, update, "the long UPDATE")
	if err := f.Thaw(ctx); err != nil {
		t.Errorf("Thaw() after a failed Freeze error = %v, want nil", err)
	}
}
