//go:build integration && linux

package integration

// cspell:ignore mariadb mysqlconn

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// mysqlConnSchemas are the schemas of TestMysqlConn, with a space, a tab, a line feed, a
// backslash and a backtick in their names. The client of the stand may send other
// letters as latin1, the unit tests check them.
var mysqlConnSchemas = []string{"it conn", "it\ttab", "it\nline", `it\back`, "it`tick"}

// mysqlConnRef is the reference of the password of mysqlBackupUser in TestMysqlConn.
const mysqlConnRef = secret.Ref("it:backup")

// mysqlClosedPort is the port of the places over the socket. Nothing listens on it, so
// a client that goes over TCP instead of the socket fails.
const mysqlClosedPort = 1

// mysqlConnOptions in the option file of TestMysqlConn change the output of the client,
// and mysqlconn turns them off. Without that, safe-updates with select-limit leaves two
// schemas and init-command no rows.
const mysqlConnOptions = `[mysql]
safe-updates
select-limit=2
init-command="SET SESSION sql_select_limit = 0"
vertical
auto-vertical-output
html
xml
table
show-warnings
`

// TestMysqlConn checks in parallel on a server of every version of the stand the places
// of mysqlconn: run_on target and local over the socket and TCP and an option file.
func TestMysqlConn(t *testing.T) {
	s := newMysqlStand(t)
	for _, kind := range s.servers {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			testMysqlConn(t, s, kind)
		})
	}
}

// testMysqlConn checks the places of a server of kind, see TestMysqlConn.
func testMysqlConn(t *testing.T, s *mysqlStand, kind mysqlKind) {
	m := s.start(t, kind)
	must(t, m.startLocal(t))
	for _, name := range mysqlConnSchemas {
		m.sql(t, "", "CREATE DATABASE "+mysqlIdent(name)+";\n")
	}
	family := mysqlconn.FamilyMySQL
	if kind.family.mariadb {
		family = mysqlconn.FamilyMariaDB
	}
	inner, err := strconv.Atoi(mysqlPort)
	must(t, err)
	places := []struct {
		name  string
		host  string
		port  int
		runOn string
	}{
		{name: "target socket", host: m.socket, port: mysqlClosedPort,
			runOn: mysqlconn.RunOnTarget},
		// The programs run in the container, where the server listens on mysqlPort.
		{name: "target tcp", host: loopback, port: inner, runOn: mysqlconn.RunOnTarget},
		{name: "local socket", host: m.socket, port: mysqlClosedPort,
			runOn: mysqlconn.RunOnLocal},
		// The tunnel dials from the host the port that the container publishes.
		{name: "local tcp", host: loopback, port: m.port, runOn: mysqlconn.RunOnLocal},
	}
	for _, pl := range places {
		t.Run(pl.name, func(t *testing.T) {
			user := mysqlBackupUser
			bin := m.bin
			if pl.runOn == mysqlconn.RunOnLocal {
				// The programs of run_on: local reach the tunnel on the host.
				bin = m.localBin
			}
			checkMysqlPlace(t, m, kind, family, mysqlconn.Config{BinDir: &bin,
				Host: &pl.host, Port: &pl.port, User: &user, Password: mysqlConnRef,
				RunOn: &pl.runOn})
		})
	}
	t.Run("option file", func(t *testing.T) {
		dir, err := os.MkdirTemp("", "options")
		must(t, err)
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		file := filepath.Join(dir, "my.cnf")
		must(t, os.WriteFile(file, []byte("[client]\nuser="+mysqlBackupUser+
			"\npassword=\""+m.password+"\"\n"+mysqlConnOptions), 0o600))
		// A limit of the server is the default of the sessions.
		m.sql(t, "", "SET GLOBAL sql_select_limit = 2;\n")
		t.Cleanup(func() { m.sql(t, "", "SET GLOBAL sql_select_limit = DEFAULT;\n") })
		port, runOn := mysqlClosedPort, mysqlconn.RunOnTarget
		checkMysqlPlace(t, m, kind, family, mysqlconn.Config{BinDir: &m.bin,
			Host: &m.socket, Port: &port, DefaultsFile: &file, RunOn: &runOn})
	})
}

// checkMysqlPlace checks the tunnel, the version, the schemas and the client program of
// the place of c on m after FLUSH PRIVILEGES: the cache of caching_sha2_password of MySQL
// lets a client in without TLS.
func checkMysqlPlace(t *testing.T, m *mysqlServer, kind mysqlKind,
	family mysqlconn.Family, c mysqlconn.Config) {
	t.Helper()
	m.sql(t, "", "FLUSH PRIVILEGES;\n")
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	p, err := c.Open(ctx, mysqlconn.WithTransport(transport.NewLocal()),
		mysqlconn.WithLocalTransport(transport.NewLocal()),
		mysqlconn.WithSecrets(connSecrets{mysqlConnRef: m.password}),
		mysqlconn.WithFamily(family))
	if err != nil {
		t.Fatalf("Config.Open() error = %v", err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Errorf("Place.Close() error = %v", err)
		}
	}()
	if (p.Tunnel() != nil) != (*c.RunOn == mysqlconn.RunOnLocal) {
		t.Errorf("Place.Tunnel() = %v with run_on %s", p.Tunnel(), *c.RunOn)
	}
	v, err := p.Client().Version(ctx)
	if err != nil {
		t.Fatalf("Client.Version() error = %s", m.redact(err.Error()))
	}
	if v.Family != family || !strings.HasPrefix(v.String(), kind.version+".") {
		t.Errorf("Client.Version() = %+v, want %s %s.*", v, family, kind.version)
	}
	names, err := p.Client().Databases(ctx)
	if err != nil {
		t.Fatalf("Client.Databases() error = %s", m.redact(err.Error()))
	}
	for _, name := range mysqlConnSchemas {
		if !slices.Contains(names, name) {
			t.Errorf("Client.Databases() = %q, want %q in it", names, name)
		}
	}
	if !slices.IsSorted(names) {
		t.Errorf("Client.Databases() = %q, want the order of the bytes", names)
	}
	if err := p.CheckClientVersion(ctx, kind.family.client); err != nil {
		t.Errorf("Place.CheckClientVersion() error = %s", m.redact(err.Error()))
	}
}
