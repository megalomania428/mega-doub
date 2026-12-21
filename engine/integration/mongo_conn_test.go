//go:build integration && linux

package integration

// cspell:ignore mongoconn

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// mongoConnDatabase is the database of TestMongoConn with the collection items and the
// view recent of it.
const mongoConnDatabase = "it_conn"

// connSecrets resolves the references of TestMongoConn from the map.
type connSecrets map[secret.Ref]string

func (m connSecrets) Resolve(_ context.Context, ref secret.Ref) (secret.Value, error) {
	value, ok := m[ref]
	if !ok {
		return secret.Value{}, errors.New("unknown reference")
	}
	return secret.NewValue(value), nil
}

// errNoDeadline is the error of the deadlines of noDeadlineConn.
var errNoDeadline = errors.New("deadlines are not supported")

// noDeadlineConn is a connection that refuses every deadline, as a channel of ssh.
type noDeadlineConn struct {
	net.Conn
}

func (noDeadlineConn) SetDeadline(time.Time) error      { return errNoDeadline }
func (noDeadlineConn) SetReadDeadline(time.Time) error  { return errNoDeadline }
func (noDeadlineConn) SetWriteDeadline(time.Time) error { return errNoDeadline }

// countingTransport is the transport local that counts its Dial calls and, as the
// transport ssh, gives connections that refuse deadlines.
type countingTransport struct {
	transport.Transport
	dials atomic.Int32
}

// Dial counts the call and dials through the transport local.
func (c *countingTransport) Dial(ctx context.Context, network,
	address string) (net.Conn, error) {
	c.dials.Add(1)
	conn, err := c.Transport.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return noDeadlineConn{conn}, nil
}

// connRecords keeps the records of its logger.
type connRecords struct {
	mu      sync.Mutex
	records []slog.Record
}

func (c *connRecords) Enabled(context.Context, slog.Level) bool { return true }

func (c *connRecords) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, r.Clone())
	return nil
}

func (c *connRecords) WithAttrs([]slog.Attr) slog.Handler { return c }

func (c *connRecords) WithGroup(string) slog.Handler { return c }

// attrs returns the attributes of every record with the message msg as text.
func (c *connRecords) attrs(msg string) []map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []map[string]string
	for _, r := range c.records {
		if r.Message != msg {
			continue
		}
		attrs := map[string]string{}
		r.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.String()
			return true
		})
		out = append(out, attrs)
	}
	return out
}

// TestMongoConn opens a server of every version in parallel with the fields of
// mongoconn, direct to its port and tunnel through the transport local with connections
// that refuse deadlines, and checks the version, the record mongo server, the lists of
// the databases and the collections and, with tunnel, the connections after a deadline.
func TestMongoConn(t *testing.T) {
	s := newMongoStand(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			t.Parallel()
			testMongoConn(t, s, version)
		})
	}
}

// testMongoConn is TestMongoConn for one version.
func testMongoConn(t *testing.T, s *mongoStand, version string) {
	m := s.start(t, version)
	script := `const d = db.getSiblingDB("` + mongoConnDatabase + `");
d.items.insertOne({n: 1});
d.createView("recent", "items", [{$match: {n: 1}}]);`
	if _, err := m.mongosh(mongoAdmin, script); err != nil {
		t.Fatal(err)
	}
	address := net.JoinHostPort(loopback, strconv.Itoa(m.port))
	user, ref := mongoBackup, secret.Ref("it:backup")
	secrets := mongoconn.WithSecrets(connSecrets{ref: m.backupPassword})
	direct, tunnel := mongoconn.ThroughDirect, mongoconn.ThroughTunnel
	replicaSet, preference := mongoReplicaSet, "primaryPreferred"
	cases := []struct {
		name string
		c    mongoconn.Config
	}{
		{direct, mongoconn.Config{Hosts: []string{address}, User: &user, Password: ref,
			Through: &direct}},
		// The replica set has one member, which secondary would never select.
		{tunnel, mongoconn.Config{Hosts: []string{address}, ReplicaSet: &replicaSet,
			User: &user, Password: ref, Through: &tunnel, ReadPreference: &preference}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			tr := &countingTransport{Transport: transport.NewLocal()}
			records := &connRecords{}
			srv, err := tt.c.Open(ctx, mongoconn.WithTransport(tr), secrets,
				mongoconn.WithLogger(slog.New(records)))
			if err != nil {
				t.Fatalf("Open() error = %v", err)
			}
			defer func() {
				if err := srv.Close(ctx); err != nil {
					t.Errorf("Close() error = %v", err)
				}
			}()
			if srv.Through() != tt.name {
				t.Errorf("Through() = %q, want %q", srv.Through(), tt.name)
			}
			dials := tr.dials.Load()
			if wantDials := tt.name == mongoconn.ThroughTunnel; wantDials != (dials > 0) {
				t.Errorf("Dial calls of the transport = %d with through %s", dials,
					tt.name)
			}
			if (srv.Tool().GravesDialer != nil) != (tt.name == mongoconn.ThroughTunnel) {
				t.Errorf("Tool().GravesDialer = %v with through %s",
					srv.Tool().GravesDialer, tt.name)
			}
			if srv.Tool().GravesPingContext != ctx {
				t.Error("Tool().GravesPingContext is not the context of Open")
			}
			for range 2 {
				got, err := srv.Version(ctx)
				if err != nil || !strings.HasPrefix(got, version+".") {
					t.Errorf("Version() = %q, %v, want %s.x", got, err, version)
				}
			}
			servers := records.attrs("mongo server")
			if len(servers) != 1 || !strings.HasPrefix(servers[0]["version"], version+".") ||
				servers[0]["replica_set"] != mongoReplicaSet {
				t.Errorf("records mongo server = %v, want one with version %s.x and "+
					"replica_set %s", servers, version, mongoReplicaSet)
			}
			databases, err := srv.Databases(ctx)
			if err != nil || !slices.Contains(databases, mongoConnDatabase) ||
				!slices.Contains(databases, "admin") {
				t.Errorf("Databases() = %v, %v, want %s and admin among them", databases,
					err, mongoConnDatabase)
			}
			collections, err := srv.Collections(ctx, mongoConnDatabase)
			if err != nil {
				t.Fatalf("Collections() error = %v", err)
			}
			for _, want := range []mongoconn.Collection{{Name: "items", Type: "collection"},
				{Name: "recent", Type: "view"}} {
				if !slices.Contains(collections, want) {
					t.Errorf("Collections() = %v, want %v among them", collections, want)
				}
			}
			if tt.name != mongoconn.ThroughTunnel {
				return
			}
			// A deadline that comes while the connections are idle leaves them open, as
			// with deadlines of TCP: the next command dials nothing.
			short, cancelShort := context.WithTimeout(ctx, time.Second)
			_, err = srv.Databases(short)
			cancelShort()
			if err != nil {
				t.Fatalf("Databases() error = %v", err)
			}
			before := tr.dials.Load()
			time.Sleep(2 * time.Second)
			if _, err := srv.Collections(ctx, mongoConnDatabase); err != nil {
				t.Errorf("Collections() after the deadline error = %v", err)
			}
			if after := tr.dials.Load(); after != before {
				t.Errorf("Dial calls after the deadline = %d, want %d", after, before)
			}
		})
	}
}
