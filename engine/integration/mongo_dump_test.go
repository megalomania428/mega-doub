//go:build integration && linux

package integration

// cspell:ignore mongoconn mongodb

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/engine/pkg/source/mongodb"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// The databases of the tests of the source mongodb.
const (
	mongoDumpA   = "it_dump_a"   // items, the empty empty, the view recent, skip_me
	mongoDumpB   = "it_dump_b"   // c1, then c2
	mongoDumpC   = "it_dump_c"   // skip_only, which collections_exclude skips
	mongoDumpBig = "it_dump_big" // big, large enough to cancel its dump midway
	// mongoDumpBigCount is the number of the documents of big.
	mongoDumpBigCount = 200000
	// mongoDumpWait bounds every wait of the tests of the source.
	mongoDumpWait = 2 * time.Minute
	// mongoDumpStopWithin bounds the return of Run after the cancel; the throttled dump
	// of big is several times longer, so a run that did not stop its dump misses it.
	mongoDumpStopWithin = 8 * time.Second
)

// The throttle of the connections: a read takes at most throttleChunk bytes and is
// followed by a pause, so a dump takes at least its size over throttleChunk times
// throttleStep.
const (
	throttleChunk = 4096
	throttleStep  = 15 * time.Millisecond
)

// mongoDumpRef is the reference of the password of mongoBackup in the tests.
const mongoDumpRef = secret.Ref("it:backup")

// throttledConn slows its reads, see throttleChunk.
type throttledConn struct {
	net.Conn
}

func (c throttledConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p[:min(len(p), throttleChunk)])
	time.Sleep(throttleStep)
	return n, err
}

// throttledTransport is the transport local whose connections are throttled.
type throttledTransport struct {
	transport.Transport
}

func (t throttledTransport) Dial(ctx context.Context, network,
	address string) (net.Conn, error) {
	conn, err := t.Transport.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return throttledConn{conn}, nil
}

// mongoDumpSource returns the source mongodb of the server of m with the user
// mongoBackup: direct to its port, or through the tunnel with the replica set and
// primaryPreferred, which a replica set of one member needs.
func mongoDumpSource(t *testing.T, m *mongoServer, through string,
	edit func(*mongodb.Config)) source.Source {
	t.Helper()
	mongodb.Register()
	user := mongoBackup
	c := mongodb.Config{SourceBase: config.SourceBase{Type: mongodb.Type, ID: "mongo"},
		Config: mongoconn.Config{Hosts: []string{net.JoinHostPort(loopback,
			strconv.Itoa(m.port))}, User: &user, Password: mongoDumpRef,
			Through: &through}}
	if through == mongoconn.ThroughTunnel {
		replicaSet, preference := mongoReplicaSet, "primaryPreferred"
		c.ReplicaSet, c.ReadPreference = &replicaSet, &preference
	}
	if edit != nil {
		edit(&c)
	}
	src, err := source.Build(c)
	must(t, err)
	return src
}

// mongoDumpRuntime returns the runtime of the source with the transport tr.
func mongoDumpRuntime(m *mongoServer, tr transport.Transport) *source.Runtime {
	return &source.Runtime{Log: slog.New(slog.DiscardHandler), Transport: tr,
		Secrets: connSecrets{mongoDumpRef: m.backupPassword}}
}

// dirNames returns the sorted names of the entries of dir.
func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	return names
}

// TestMongoDump dumps the databases of a server of every version in parallel with the
// source mongodb, direct to its port.
func TestMongoDump(t *testing.T) {
	s := newMongoStand(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			t.Parallel()
			testMongoDump(t, s, version)
		})
	}
}

// testMongoDump is TestMongoDump for one version: it checks the selection, the files
// of a view and of an empty collection, the cleanup of a stale directory and the
// replacement of the directories by the next run.
func testMongoDump(t *testing.T, s *mongoStand, version string) {
	m := s.start(t, version)
	m.fill(t, mongoDumpA, map[string]int{"items": 5, "empty": 0, "skip_me": 3})
	m.fill(t, mongoDumpB, map[string]int{"c1": 2})
	m.fill(t, mongoDumpC, map[string]int{"skip_only": 1})
	_, err := m.mongosh(mongoAdmin, `db.getSiblingDB("`+mongoDumpA+
		`").createView("recent", "items", []);`)
	must(t, err)
	src := mongoDumpSource(t, m, mongoconn.ThroughDirect, func(c *mongodb.Config) {
		c.DatabasesInclude = []string{"it_dump_[abc]"}
		c.CollectionsExclude = []string{"skip_.*"}
	})
	rt := mongoDumpRuntime(m, transport.NewLocal())
	dst := t.TempDir()
	stale := filepath.Join(dst, "it_dump_gone")
	must(t, os.MkdirAll(stale, 0o700))
	must(t, os.WriteFile(filepath.Join(stale, "x.bson"), nil, 0o600))
	ctx, cancel := context.WithTimeout(context.Background(), mongoDumpWait)
	defer cancel()
	report, err := src.Run(ctx, rt, dst)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got, want := dirNames(t, dst), []string{mongoDumpA, mongoDumpB}; !slices.Equal(got,
		want) {
		t.Errorf("entries of dst = %v, want %v", got, want)
	}
	wantA := []string{"empty.bson", "empty.metadata.json", "items.bson",
		"items.metadata.json", "prelude.json", "recent.metadata.json"}
	if got := dirNames(t, filepath.Join(dst, mongoDumpA)); !slices.Equal(got, wantA) {
		t.Errorf("files of %s = %v, want %v", mongoDumpA, got, wantA)
	}
	if info, err := os.Stat(filepath.Join(dst, mongoDumpA, "empty.bson")); err != nil ||
		info.Size() != 0 {
		t.Errorf("empty.bson = %v, %v, want an empty file", info, err)
	}
	for _, want := range []source.SkippedItem{
		{Name: mongoDumpA + ".skip_me", Reason: "matched by collections_exclude"},
		{Name: mongoDumpC + ".skip_only", Reason: "matched by collections_exclude"},
		{Name: mongoDumpC, Reason: "no collections selected"},
		{Name: "admin", Reason: "not matched by databases_include"},
	} {
		if !slices.Contains(report.SkippedItems, want) {
			t.Errorf("skipped items %v have no %v", report.SkippedItems, want)
		}
	}
	if len(report.Artifacts) != 2 || report.Artifacts[0].Kind != source.KindTree {
		t.Errorf("artifacts = %v, want two directories", report.Artifacts)
	}
	marker := filepath.Join(dst, mongoDumpA, "marker")
	must(t, os.WriteFile(marker, nil, 0o600))
	m.fill(t, mongoDumpB, map[string]int{"c2": 1})
	if _, err := src.Run(ctx, rt, dst); err != nil {
		t.Fatalf("second Run() error = %v", err)
	}
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("marker after the second run: %v, want the directory replaced", err)
	}
	wantB := []string{"c1.bson", "c1.metadata.json", "c2.bson", "c2.metadata.json",
		"prelude.json"}
	if got := dirNames(t, filepath.Join(dst, mongoDumpB)); !slices.Equal(got, wantB) {
		t.Errorf("files of %s after the second run = %v, want %v", mongoDumpB, got, wantB)
	}
}

// TestMongoDump_cancel cancels a dump of a server of every version midway, through the
// tunnel with throttled connections. The versions go one after another, since the
// goroutines of the process are counted.
func TestMongoDump_cancel(t *testing.T) {
	s := newMongoStand(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			testMongoDumpCancel(t, s, version)
		})
	}
}

// testMongoDumpCancel is TestMongoDump_cancel for one version: Run returns the error of
// the context within mongoDumpStopWithin and leaves the previous directory and no
// goroutine of mongo-tools or of the driver.
func testMongoDumpCancel(t *testing.T, s *mongoStand, version string) {
	m := s.start(t, version)
	m.fill(t, mongoDumpBig, map[string]int{"big": mongoDumpBigCount})
	src := mongoDumpSource(t, m, mongoconn.ThroughTunnel, func(c *mongodb.Config) {
		c.DatabasesInclude = []string{mongoDumpBig}
		one := 1
		c.ParallelCollections = &one
	})
	rt := mongoDumpRuntime(m, throttledTransport{Transport: transport.NewLocal()})
	dst := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), mongoDumpWait)
	defer cancel()
	// The first run is the previous dump and warms up the process; it is not throttled.
	if _, err := src.Run(ctx, mongoDumpRuntime(m, transport.NewLocal()),
		dst); err != nil {
		t.Fatalf("first Run() error = %v", err)
	}
	bson := filepath.Join(dst, mongoDumpBig, "big.bson")
	before, err := os.Stat(bson)
	must(t, err)
	// The wire carries at least the bytes of the file, a read passes throttleChunk bytes.
	if least := time.Duration(before.Size()/throttleChunk) * throttleStep; least <
		3*mongoDumpStopWithin {
		t.Fatalf("a throttled dump of %d bytes takes at least %v, want %v: raise "+
			"mongoDumpBigCount", before.Size(), least, 3*mongoDumpStopWithin)
	}
	goroutines := runtime.NumGoroutine()
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	done := make(chan error, 1)
	go func() {
		_, err := src.Run(runCtx, rt, dst)
		done <- err
	}()
	part := filepath.Join(dst, mongoDumpBig+".part")
	deadline := time.Now().Add(mongoDumpWait)
	// mongodump gets the documents in a few large replies, so the file of big exists
	// long before it holds data; the dump reads its next reply when the run is canceled.
	for !hasFile(part, "big.bson") {
		if time.Now().After(deadline) {
			t.Fatalf("no big.bson in %s", part)
		}
		time.Sleep(5 * time.Millisecond)
	}
	canceledAt := time.Now()
	cancelRun()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Run() error = %v, want %v", err, context.Canceled)
		}
		elapsed := time.Since(canceledAt)
		t.Logf("Run() returned %v after the cancel", elapsed)
		if elapsed > mongoDumpStopWithin {
			t.Errorf("Run() returned %v after the cancel, want within %v: the dump did "+
				"not stop", elapsed, mongoDumpStopWithin)
		}
	case <-time.After(mongoDumpWait):
		t.Fatal("Run() did not return after the cancel")
	}
	if got, want := dirNames(t, dst), []string{mongoDumpBig}; !slices.Equal(got, want) {
		t.Errorf("entries of dst after the cancel = %v, want %v", got, want)
	}
	if after, err := os.Stat(bson); err != nil || after.Size() != before.Size() {
		t.Errorf("previous big.bson = %v, %v, want %d bytes", after, err, before.Size())
	}
	deadline = time.Now().Add(10 * time.Second)
	for runtime.NumGoroutine() > goroutines {
		if time.Now().After(deadline) {
			t.Errorf("goroutines = %d, want at most %d", runtime.NumGoroutine(),
				goroutines)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestMongoDump_unreachable runs the source against a listener that accepts the
// connections and never answers: the run ends by the timeout of the source of 5
// seconds with the error that names it, and writes nothing.
func TestMongoDump_unreachable(t *testing.T) {
	// The selection of the server of the driver would wait 30 seconds.
	mongodb.Register()
	listener, err := net.Listen("tcp", net.JoinHostPort(loopback, "0"))
	must(t, err)
	var conns []net.Conn
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conns = append(conns, conn)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-accepted
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	address := listener.Addr().String()
	through := mongoconn.ThroughDirect
	timeout := config.Duration(5 * time.Second)
	src, err := source.Build(mongodb.Config{
		SourceBase: config.SourceBase{Type: mongodb.Type, ID: "mongo"},
		Config:     mongoconn.Config{Hosts: []string{address}, Through: &through},
		Timeout:    &timeout})
	must(t, err)
	dst := t.TempDir()
	start := time.Now()
	_, err = src.Run(context.Background(), &source.Runtime{
		Log: slog.New(slog.DiscardHandler), Transport: transport.NewLocal()}, dst)
	if err == nil || !strings.Contains(err.Error(), "timeout 5s exceeded") {
		t.Fatalf("Run() error = %v, want the timeout of the source", err)
	}
	if elapsed := time.Since(start); elapsed < 5*time.Second || elapsed > 20*time.Second {
		t.Errorf("Run() took %v, want about the timeout of 5s", elapsed)
	}
	if got := dirNames(t, dst); len(got) != 0 {
		t.Errorf("entries of dst = %v, want none", got)
	}
}

// hasFile reports whether dir holds a file name.
func hasFile(dir, name string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == name {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}
