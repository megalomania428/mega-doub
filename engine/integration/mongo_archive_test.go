//go:build integration && linux

package integration

// cspell:ignore metadatas mongoconn mongodb mongodump norc nounixsocket oplog

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mongodb/mongo-tools/common/archive"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/engine/pkg/source/mongodb"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// The databases of the tests of the archive and the oplog of the source mongodb.
const (
	mongoArchA    = "it_arch_a"    // items, the empty empty, the view recent, skip_me
	mongoArchB    = "it_arch_b"    // c1
	mongoArchC    = "it_arch_c"    // skip_only, which collections_exclude skips
	mongoArchBig  = "it_arch_big"  // big, which keeps a throttled dump running
	mongoArchLive = "it_arch_live" // marks, written during the dump
	// mongoArchCancel holds mongoArchCancelCollections collections c<N> whose dump is
	// canceled.
	mongoArchCancel            = "it_arch_cancel"
	mongoArchCancelCollections = 8
	// mongoArchBreak holds the collection c0 of mongoArchBreakBatches batches of
	// mongoBatch documents of a kilobyte, about 30 MiB, and mongoArchBreakSmall
	// collections s<NNN> of one document.
	mongoArchBreak        = "it_arch_break"
	mongoArchBreakBatches = 30
	mongoArchBreakSmall   = 400
	// mongoArchUser is the user that may not read local.oplog.rs.
	mongoArchUser = "no_oplog"
	// mongoArchWait bounds every wait of the tests of the archive and the oplog.
	mongoArchWait = 5 * time.Minute
)

// mongoArchSelection is the selection of the tests of the archive: that of
// testMongoDump with the databases of these tests.
func mongoArchSelection(c *mongodb.Config) {
	c.DatabasesInclude = []string{"it_arch_[abc]"}
	c.CollectionsExclude = []string{"skip_.*"}
}

// TestMongoArchive dumps the selected databases of a server of every version into the
// archive in parallel, direct to its port.
func TestMongoArchive(t *testing.T) {
	s := newMongoStand(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			t.Parallel()
			testMongoArchive(t, s, version)
		})
	}
}

// testMongoArchive is TestMongoArchive for one version: the archive holds only the
// selection and skips as the directories do; it removes the directories and
// oplog.bson, and the next run into the directories removes it.
func testMongoArchive(t *testing.T, s *mongoStand, version string) {
	m := s.start(t, version)
	m.fill(t, mongoArchA, map[string]int{"items": 5, "empty": 0, "skip_me": 3})
	m.fill(t, mongoArchB, map[string]int{"c1": 2})
	m.fill(t, mongoArchC, map[string]int{"skip_only": 1})
	_, err := m.mongosh(mongoAdmin, `db.getSiblingDB("`+mongoArchA+
		`").createView("recent", "items", []);`)
	must(t, err)
	on := true
	src := mongoDumpSource(t, m, mongoconn.ThroughDirect, func(c *mongodb.Config) {
		mongoArchSelection(c)
		c.Archive = &on
	})
	rt := mongoDumpRuntime(m, transport.NewLocal())
	dst := t.TempDir()
	stale := filepath.Join(dst, "it_arch_gone")
	must(t, os.MkdirAll(stale, 0o700))
	must(t, os.WriteFile(filepath.Join(stale, "x.bson"), nil, 0o600))
	must(t, os.WriteFile(filepath.Join(dst, "oplog.bson"), nil, 0o600))
	ctx, cancel := context.WithTimeout(context.Background(), mongoArchWait)
	defer cancel()
	report, err := src.Run(ctx, rt, dst)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got, want := dirNames(t, dst), []string{"dump.archive"}; !slices.Equal(got, want) {
		t.Errorf("entries of dst = %v, want %v", got, want)
	}
	path := filepath.Join(dst, "dump.archive")
	if len(report.Artifacts) != 1 || report.Artifacts[0].Kind != source.KindArchive ||
		report.Artifacts[0].Path != path {
		t.Errorf("artifacts = %v, want the archive %s", report.Artifacts, path)
	}
	for _, want := range []source.SkippedItem{
		{Name: mongoArchA + ".skip_me", Reason: "matched by collections_exclude"},
		{Name: mongoArchC + ".skip_only", Reason: "matched by collections_exclude"},
		{Name: mongoArchC, Reason: "no collections selected"},
		{Name: "admin", Reason: "not matched by databases_include"},
	} {
		if !slices.Contains(report.SkippedItems, want) {
			t.Errorf("skipped items %v have no %v", report.SkippedItems, want)
		}
	}
	prelude := archivePrelude(t, path)
	want := []string{mongoArchA + ".empty", mongoArchA + ".items", mongoArchA + ".recent",
		mongoArchB + ".c1"}
	if !slices.Equal(prelude, want) {
		t.Errorf("namespaces of the archive = %q, want %q", prelude, want)
	}
	counts := archiveCounts(t, path)
	if want := map[string]int{mongoArchA + ".items": 5, mongoArchB + ".c1": 2}; !maps.Equal(
		counts, want) {
		t.Errorf("documents of the blocks of the archive = %v, want %v", counts, want)
	}
	dirs := mongoDumpSource(t, m, mongoconn.ThroughDirect, mongoArchSelection)
	if _, err := dirs.Run(ctx, rt, dst); err != nil {
		t.Fatalf("Run() into the directories error = %v", err)
	}
	if got, want := dirNames(t, dst), []string{mongoArchA, mongoArchB}; !slices.Equal(got,
		want) {
		t.Errorf("entries of dst after the run into the directories = %v, want %v", got,
			want)
	}
}

// TestMongoArchive_cancel cancels a throttled dump of a server of every version into
// the archive, see testMongoArchiveCancel.
func TestMongoArchive_cancel(t *testing.T) {
	s := newMongoStand(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			testMongoArchiveCancel(t, s, version)
		})
	}
}

// testMongoArchiveCancel is TestMongoArchive_cancel for one version: with
// parallel_collections 4 the cancel returns within mongoDumpStopWithin without a
// panic; the previous archive stays without a part.
func testMongoArchiveCancel(t *testing.T, s *mongoStand, version string) {
	m := s.start(t, version)
	counts := make(map[string]int, mongoArchCancelCollections)
	for i := range mongoArchCancelCollections {
		counts[fmt.Sprintf("c%d", i)] = mongoDumpBigCount / mongoArchCancelCollections
	}
	m.fill(t, mongoArchCancel, counts)
	on, four := true, 4
	src := mongoDumpSource(t, m, mongoconn.ThroughTunnel, func(c *mongodb.Config) {
		c.DatabasesInclude = []string{mongoArchCancel}
		c.Archive, c.ParallelCollections = &on, &four
	})
	dst := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), mongoArchWait)
	defer cancel()
	// The first run is the previous archive; it is not throttled.
	if _, err := src.Run(ctx, mongoDumpRuntime(m, transport.NewLocal()), dst); err != nil {
		t.Fatalf("first Run() error = %v", err)
	}
	path := filepath.Join(dst, "dump.archive")
	before, err := os.ReadFile(path)
	must(t, err)
	rt := mongoDumpRuntime(m, throttledTransport{Transport: transport.NewLocal()})
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	done := make(chan error, 1)
	go func() {
		_, err := src.Run(runCtx, rt, dst)
		done <- err
	}()
	waitDumpStarted(t, dst, true, done)
	canceledAt := time.Now()
	cancelRun()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Run() error = %v, want %v", err, context.Canceled)
		}
		if elapsed := time.Since(canceledAt); elapsed > mongoDumpStopWithin {
			t.Errorf("Run() returned %v after the cancel, want within %v", elapsed,
				mongoDumpStopWithin)
		}
	case <-time.After(mongoArchWait):
		t.Fatal("Run() did not return after the cancel")
	}
	if got, want := dirNames(t, dst), []string{"dump.archive"}; !slices.Equal(got, want) {
		t.Errorf("entries of dst after the cancel = %v, want %v", got, want)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
		t.Errorf("the archive after the cancel changed, error %v", err)
	}
}

// breakingTransport is the embedded Transport whose first connection to read more than
// breakAfter bytes fails the read that passes them, as a broken network of one
// collection does.
type breakingTransport struct {
	transport.Transport
	broken *atomic.Bool
}

// breakAfter is the size of the data that a connection reads before breakingTransport
// breaks it.
const breakAfter = 4 << 20

func (t breakingTransport) Dial(ctx context.Context, network,
	address string) (net.Conn, error) {
	conn, err := t.Transport.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &breakingConn{Conn: conn, broken: t.broken}, nil
}

// breakingConn is a connection of breakingTransport.
type breakingConn struct {
	net.Conn
	broken *atomic.Bool
	read   int
}

func (c *breakingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read += n
	if c.read > breakAfter && c.broken.CompareAndSwap(false, true) {
		_ = c.Close()
		return 0, errors.New("connection broken by the test")
	}
	return n, err
}

// TestMongoArchive_failed breaks the connection of one collection during a dump of a
// server of every version into the archive, see testMongoArchiveFailed.
func TestMongoArchive_failed(t *testing.T) {
	s := newMongoStand(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			testMongoArchiveFailed(t, s, version)
		})
	}
}

// testMongoArchiveFailed is TestMongoArchive_failed for one version: the broken
// connection of c0 fails the run within mongoArchWait with the error of the break
// alone; the instance stops and no part stays.
func testMongoArchiveFailed(t *testing.T, s *mongoStand, version string) {
	m := s.start(t, version)
	_, err := m.mongosh(mongoAdmin, fmt.Sprintf(`const d = db.getSiblingDB(%q);
const payload = 'x'.repeat(1000);
for (let i = 0; i < %d; i++) {
	d.c0.insertMany(Array.from({length: %d}, (_, j) => ({_id: i * %[3]d + j, payload})));
}
for (let i = 0; i < %d; i++) {
	d.getCollection('s' + String(i).padStart(3, '0')).insertOne({_id: i});
}`, mongoArchBreak, mongoArchBreakBatches, mongoBatch, mongoArchBreakSmall))
	must(t, err)
	// Four workers would still open their next small collection s<NNN> in the gone
	// multiplexer after the break: a panic of mongo-tools or "selectCases still open".
	on, four := true, 4
	src := mongoDumpSource(t, m, mongoconn.ThroughTunnel, func(c *mongodb.Config) {
		c.DatabasesInclude = []string{mongoArchBreak}
		c.Archive, c.ParallelCollections = &on, &four
	})
	rt := mongoDumpRuntime(m, breakingTransport{Transport: transport.NewLocal(),
		broken: new(atomic.Bool)})
	dst := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), mongoArchWait)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := src.Run(ctx, rt, dst)
		done <- err
	}()
	select {
	case err := <-done:
		t.Logf("Run() after the break error = %v", err)
		if err == nil {
			t.Error("Run() after the break error = nil, want the error of the break")
		} else if strings.Contains(err.Error(), "did not stop") ||
			strings.Contains(err.Error(), "selectCases still open") {
			t.Errorf("Run() after the break error = %v, want the instance stopped and "+
				"no other collection open", err)
		}
	case <-time.After(mongoArchWait):
		t.Fatal("Run() did not return after the break")
	}
	if got := dirNames(t, dst); slices.Contains(got, "dump.archive.part") {
		t.Errorf("entries of dst after the break = %v, want no part", got)
	}
}

// TestMongoArchive_oplog dumps a server of every version with oplog in parallel, see
// testMongoArchiveOplog.
func TestMongoArchive_oplog(t *testing.T) {
	s := newMongoStand(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			t.Parallel()
			testMongoArchiveOplog(t, s, version)
		})
	}
}

// testMongoArchiveOplog is TestMongoArchive_oplog for one version: a throttled dump of
// the whole server with oplog, into the directories and then into the archive, holds in
// its oplog the documents written during the dump.
func testMongoArchiveOplog(t *testing.T, s *mongoStand, version string) {
	m := s.start(t, version)
	m.fill(t, mongoArchBig, map[string]int{"big": mongoDumpBigCount})
	for _, archived := range []bool{false, true} {
		t.Run(fmt.Sprintf("archive=%v", archived), func(t *testing.T) {
			on, one := true, 1
			src := mongoDumpSource(t, m, mongoconn.ThroughTunnel, func(c *mongodb.Config) {
				c.Oplog, c.Archive, c.ParallelCollections = &on, &archived, &one
			})
			rt := mongoDumpRuntime(m, throttledTransport{Transport: transport.NewLocal()})
			dst := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), mongoArchWait)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := src.Run(ctx, rt, dst)
				done <- err
			}()
			waitDumpStarted(t, dst, archived, done)
			marks := []string{fmt.Sprintf("mark-%v-1", archived),
				fmt.Sprintf("mark-%v-2", archived)}
			_, err := m.mongosh(mongoAdmin, fmt.Sprintf(
				`db.getSiblingDB(%q).marks.insertMany([{_id: %q}, {_id: %q}]);`,
				mongoArchLive, marks[0], marks[1]))
			must(t, err)
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Run() error = %v", err)
				}
			case <-time.After(mongoArchWait):
				t.Fatal("Run() did not return")
			}
			var entries []bson.Raw
			if archived {
				if got, want := dirNames(t, dst), []string{"dump.archive"}; !slices.Equal(
					got, want) {
					t.Errorf("entries of dst = %v, want %v", got, want)
				}
				entries = archiveOplog(t, filepath.Join(dst, "dump.archive"))
			} else {
				got := dirNames(t, dst)
				for _, want := range []string{"admin", mongoArchBig, "oplog.bson",
					"prelude.json"} {
					if !slices.Contains(got, want) {
						t.Errorf("entries of dst %v have no %s", got, want)
					}
				}
				entries = readBSON(t, filepath.Join(dst, "oplog.bson"))
			}
			for _, mark := range marks {
				if !slices.ContainsFunc(entries, func(e bson.Raw) bool {
					return slices.ContainsFunc(oplogOps(e), func(op bson.Raw) bool {
						ns, _ := op.Lookup("ns").StringValueOK()
						id, _ := op.Lookup("o", "_id").StringValueOK()
						return ns == mongoArchLive+".marks" && id == mark
					})
				}) {
					t.Errorf("oplog of %d entries has no insert of %s", len(entries), mark)
				}
			}
		})
	}
}

// oplogOps returns the operations of the oplog entry e: the operations of applyOps,
// which MongoDB 8.0 writes for a batch of inserts, or e itself.
func oplogOps(e bson.Raw) []bson.Raw {
	array, ok := e.Lookup("o", "applyOps").ArrayOK()
	if !ok {
		return []bson.Raw{e}
	}
	ops, err := array.Values()
	if err != nil {
		return []bson.Raw{e}
	}
	var docs []bson.Raw
	for _, op := range ops {
		docs = append(docs, op.Document())
	}
	return docs
}

// waitDumpStarted waits until the dump into dst has taken the start of the oplog: the
// data file of big in the temporary directory or the first bytes of the archive. A run
// that ends before fails the test.
func waitDumpStarted(t *testing.T, dst string, archived bool, done <-chan error) {
	t.Helper()
	deadline := time.Now().Add(mongoArchWait)
	for {
		if archived {
			if info, err := os.Stat(filepath.Join(dst, "dump.archive.part")); err == nil &&
				info.Size() > 0 {
				return
			}
		} else if hasFile(filepath.Join(dst, "_mongodump.part"), "big.bson") {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("Run() returned before the writes: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("the dump did not start")
		}
	}
}

// archivePrelude returns the sorted namespaces <database>.<collection> of the prelude of
// the archive at path.
func archivePrelude(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	must(t, err)
	defer func() { _ = f.Close() }()
	var p archive.Prelude
	must(t, p.Read(f))
	var names []string
	for _, m := range p.NamespaceMetadatas {
		names = append(names, m.Database+"."+m.Collection)
	}
	slices.Sort(names)
	return names
}

// blockCounts counts the documents of the blocks of an archive by namespace.
type blockCounts struct {
	current string
	counts  map[string]int
}

func (b *blockCounts) HeaderBSON(data []byte) error {
	var h archive.NamespaceHeader
	if err := bson.Unmarshal(data, &h); err != nil {
		return err
	}
	b.current = h.Database + "." + h.Collection
	return nil
}

func (b *blockCounts) BodyBSON([]byte) error {
	b.counts[b.current]++
	return nil
}

func (b *blockCounts) End() error { return nil }

// archiveCounts returns the numbers of the documents of the namespaces
// <database>.<collection> in the blocks of the archive at path.
func archiveCounts(t *testing.T, path string) map[string]int {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	r := bytes.NewReader(data)
	var p archive.Prelude
	must(t, p.Read(r))
	b := &blockCounts{counts: make(map[string]int)}
	must(t, (&archive.Parser{In: r}).ReadAllBlocks(b))
	return b.counts
}

// oplogEntries collects the documents of the blocks of the oplog of an archive.
type oplogEntries struct {
	oplog   bool
	entries []bson.Raw
}

func (o *oplogEntries) HeaderBSON(data []byte) error {
	var h archive.NamespaceHeader
	if err := bson.Unmarshal(data, &h); err != nil {
		return err
	}
	o.oplog = h.Database == "" && h.Collection == "oplog"
	return nil
}

func (o *oplogEntries) BodyBSON(data []byte) error {
	if o.oplog {
		o.entries = append(o.entries, bson.Raw(bytes.Clone(data)))
	}
	return nil
}

func (o *oplogEntries) End() error { return nil }

// archiveOplog returns the entries of the oplog of the archive at path.
func archiveOplog(t *testing.T, path string) []bson.Raw {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	r := bytes.NewReader(data)
	var p archive.Prelude
	must(t, p.Read(r))
	o := &oplogEntries{}
	must(t, (&archive.Parser{In: r}).ReadAllBlocks(o))
	return o.entries
}

// readBSON returns the documents of the BSON file at path.
func readBSON(t *testing.T, path string) []bson.Raw {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	var docs []bson.Raw
	for len(data) > 0 {
		if len(data) < 4 {
			t.Fatalf("%s ends with %d bytes", path, len(data))
		}
		size := int(binary.LittleEndian.Uint32(data))
		if size < 5 || size > len(data) {
			t.Fatalf("%s has a document of %d bytes with %d left", path, size, len(data))
		}
		docs = append(docs, bson.Raw(data[:size]))
		data = data[size:]
	}
	return docs
}

// TestMongoArchive_oplogErrors runs the source with oplog against a server of every
// version outside a replica set and as a user that may not read local.oplog.rs, in
// parallel: both runs fail and leave nothing in dst.
func TestMongoArchive_oplogErrors(t *testing.T) {
	s := newMongoStand(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			t.Parallel()
			testMongoArchiveOplogErrors(t, s, version)
		})
	}
}

// testMongoArchiveOplogErrors is TestMongoArchive_oplogErrors for one version.
func testMongoArchiveOplogErrors(t *testing.T, s *mongoStand, version string) {
	mongodb.Register()
	ctx, cancel := context.WithTimeout(context.Background(), mongoArchWait)
	defer cancel()
	on := true
	through := mongoconn.ThroughDirect
	port := startStandalone(t, s, version)
	solo, err := source.Build(mongodb.Config{
		SourceBase: config.SourceBase{Type: mongodb.Type, ID: "mongo"},
		Config: mongoconn.Config{Hosts: []string{net.JoinHostPort(loopback,
			strconv.Itoa(port))}, Through: &through},
		Oplog: &on})
	must(t, err)
	dst := t.TempDir()
	_, err = solo.Run(ctx, &source.Runtime{Log: slog.New(slog.DiscardHandler),
		Transport: transport.NewLocal()}, dst)
	if err == nil || !strings.Contains(err.Error(), "oplog requires a replica set member") {
		t.Errorf("Run() outside a replica set error = %v, want the replica set named", err)
	}
	if got := dirNames(t, dst); len(got) != 0 {
		t.Errorf("entries of dst outside a replica set = %v, want none", got)
	}
	m := s.start(t, version)
	// The user gets the password of mongoAdmin from the environment of mongosh, so no
	// password is in an argv.
	_, err = m.mongosh(mongoAdmin, fmt.Sprintf(`const admin = db.getSiblingDB("admin");
admin.createRole({role: %q, roles: ["readAnyDatabase"], privileges: [
	{resource: {db: "config", collection: ""}, actions: ["find", "listCollections",
		"listIndexes"]},
	{resource: {db: "admin", collection: "system.users"}, actions: ["find"]},
	{resource: {db: "admin", collection: "system.roles"}, actions: ["find"]},
	{resource: {db: "admin", collection: "system.version"}, actions: ["find"]}]});
admin.createUser({user: %[1]q, pwd: process.env.%s, roles: [%[1]q]});`, mongoArchUser,
		mongoPasswordVar))
	must(t, err)
	src := mongoDumpSource(t, m, mongoconn.ThroughDirect, func(c *mongodb.Config) {
		user := mongoArchUser
		c.User, c.Oplog = &user, &on
	})
	rt := &source.Runtime{Log: slog.New(slog.DiscardHandler),
		Transport: transport.NewLocal(), Secrets: connSecrets{mongoDumpRef: m.adminPassword}}
	dst = t.TempDir()
	_, err = src.Run(ctx, rt, dst)
	if err == nil || !strings.Contains(err.Error(), "not authorized on local") {
		t.Errorf("Run() without the read of the oplog error = %v, want not authorized "+
			"on local", err)
	}
	if got := dirNames(t, dst); len(got) != 0 {
		t.Errorf("entries of dst without the read of the oplog = %v, want none", got)
	}
	archived := mongoDumpSource(t, m, mongoconn.ThroughDirect, func(c *mongodb.Config) {
		user := mongoArchUser
		c.User, c.Oplog, c.Archive = &user, &on, &on
	})
	dst = t.TempDir()
	_, err = archived.Run(ctx, rt, dst)
	if err == nil || !strings.Contains(err.Error(), "not authorized on local") {
		t.Errorf("Run() into the archive without the read of the oplog error = %v, "+
			"want not authorized on local", err)
	}
	if got := dirNames(t, dst); len(got) != 0 {
		t.Errorf("entries of dst of the archive without the read of the oplog = %v, "+
			"want none", got)
	}
}

// startStandalone runs a server of MongoDB of the version outside a replica set and
// without users and returns its port on loopback. The container goes away with the
// test.
func startStandalone(t *testing.T, s *mongoStand, version string) int {
	t.Helper()
	var port int
	err := runOnLoopbackPort(t, func(p int) (func() error, error) {
		name := fmt.Sprintf("%s-mongo%s-solo-%s", standLabel, version,
			strings.ToLower(rand.Text()[:10]))
		discard := func() error { return removeContainer(s.podman, name) }
		t.Cleanup(func() {
			if err := discard(); err != nil {
				t.Errorf("remove %s: %v", name, err)
			}
		})
		published := strconv.Itoa(p)
		cmd := podmanCommand(context.Background(), s.podman, "run", "-d", "--name", name,
			"--label", standLabel,
			"--label", fmt.Sprintf("%s=%d", standLabelPID, s.pid),
			"--label", fmt.Sprintf("%s=%d", standLabelStart, s.startTime),
			"--network=pasta", "-p", loopback+":"+published+":"+published,
			mongoImage+":"+version, "mongod", "--bind_ip_all", "--port", published,
			"--nounixsocket")
		if _, err := commandOutput("podman run "+name, cmd); err != nil {
			return discard, err
		}
		uri := "mongodb://" + net.JoinHostPort(loopback, published) +
			"/?directConnection=true"
		err := waitContainer(s.podman, name, s.ready, func(ctx context.Context) error {
			_, err := commandOutput("ping of "+name, podmanCommand(ctx, s.podman, "exec",
				name, "mongosh", "--quiet", "--norc", uri, "--eval",
				"quit(db.runCommand({ping: 1}).ok === 1 ? 0 : 1)"))
			return err
		}, func() string { return containerLogs(s.podman, name) })
		if err != nil {
			return discard, err
		}
		port = p
		return discard, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return port
}
