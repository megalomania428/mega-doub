//go:build integration && linux

package integration

// cspell:ignore keygen mariadb mysqlconn sshd

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// TestMysqlDriver checks in parallel on a server of every version of the stand the client
// driver of mysqlconn over the socket and TCP through the transport local and through
// the transport ssh on the sshd of the test, whose channels refuse deadlines.
func TestMysqlDriver(t *testing.T) {
	s := newMysqlStand(t)
	sshd := startSSHD(t, sshdProgram(t), requireProgram(t, "ssh-keygen"))
	for _, kind := range s.servers {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			testMysqlDriver(t, s, sshd, kind)
		})
	}
}

// testMysqlDriver checks the client driver on a server of kind, see TestMysqlDriver.
func testMysqlDriver(t *testing.T, s *mysqlStand, sshd *sshServer, kind mysqlKind) {
	m := s.start(t, kind)
	for _, name := range mysqlConnSchemas {
		m.sql(t, "", "CREATE DATABASE "+mysqlIdent(name)+";\n")
	}
	family := mysqlconn.FamilyMySQL
	if kind.family.mariadb {
		family = mysqlconn.FamilyMariaDB
	}
	settings := config.TargetSettings{Name: "loop", Transport: transport.KindSSH,
		Host: loopback, Port: sshd.port, User: sshd.user, Auth: []string{"key"},
		Key: secret.Ref("file:" + sshd.clientKey), KnownHosts: sshd.knownHosts,
		ConnectTimeout: config.Duration(10 * time.Second)}
	ssh, err := transport.NewSSH(transport.WithTarget(settings),
		transport.WithResolver(secret.New(secret.VaultOptions{})))
	must(t, err)
	t.Cleanup(func() { _ = ssh.Close() })
	transports := []struct {
		name string
		tr   transport.Transport
	}{{name: "local", tr: transport.NewLocal()}, {name: "ssh", tr: ssh}}
	addresses := []struct {
		name string
		host string
		port int
	}{
		{name: "socket", host: m.socket, port: mysqlClosedPort},
		// The sshd of the test runs on the host, where the container publishes the port.
		{name: "tcp", host: loopback, port: m.port},
	}
	for _, tr := range transports {
		for _, addr := range addresses {
			t.Run(tr.name+" "+addr.name, func(t *testing.T) {
				user, client := mysqlBackupUser, mysqlconn.ClientDriver
				checkMysqlDriver(t, m, kind, family, tr.tr, mysqlconn.Config{
					Host: &addr.host, Port: &addr.port, User: &user,
					Password: mysqlConnRef, Client: &client})
			})
		}
	}
}

// checkMysqlDriver checks the version and the schemas of the client driver of c on m
// through target after FLUSH PRIVILEGES: the cache of caching_sha2_password of MySQL
// lets a client in without the exchange of the password.
func checkMysqlDriver(t *testing.T, m *mysqlServer, kind mysqlKind,
	family mysqlconn.Family, target transport.Transport, c mysqlconn.Config) {
	t.Helper()
	m.sql(t, "", "FLUSH PRIVILEGES;\n")
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	counting := &countingTransport{Transport: target}
	p, err := c.Open(ctx, mysqlconn.WithTransport(counting),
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
	if got := counting.dials.Load(); got != 2 {
		t.Errorf("Dial calls of the target = %d, want 2", got)
	}
}
