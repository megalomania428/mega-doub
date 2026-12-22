//go:build integration && linux

package integration

// cspell:ignore ejson mongoconn mongodb mongoexport mongoimport

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/engine/pkg/source/mongodb"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// The databases of the tests of the format json of the source mongodb.
const (
	mongoExportA    = "it_export_a"    // orders, events, the empty empty, the view recent
	mongoExportCopy = "it_export_copy" // the imports of the files of it_export_a
	mongoExportBig  = "it_export_big"  // big, large enough to cancel its export midway
	// mongoExportBigCount is the number of the documents of big.
	mongoExportBigCount = 600000
	// mongoExportStopWithin bounds the return of Run after the cancel; the throttled
	// export of big is several times longer, so a run that did not stop its export
	// misses it.
	mongoExportStopWithin = 8 * time.Second
)

// mongoExportSeed fills the database %q with the collections orders and events of an
// ObjectId, a Date and a Decimal128 each, the empty collection empty and the view
// recent.
const mongoExportSeed = `const d = db.getSiblingDB(%q);
d.orders.insertMany([
	{_id: ObjectId("6650a1b2c3d4e5f601234567"), at: new Date(1714979289123),
		price: NumberDecimal("1234.5678")},
	{_id: ObjectId("6650a1b2c3d4e5f601234568"), at: new Date(0),
		price: NumberDecimal("-0.01")}]);
d.events.insertMany([
	{_id: ObjectId(), at: ISODate("1960-01-02T03:04:05.678Z"),
		amount: NumberDecimal("1E+10")},
	{_id: ObjectId(), at: new Date(), amount: NumberDecimal("0")},
	{_id: ObjectId(), at: new Date(253402300800000), amount: NumberDecimal("3.14")}]);
d.createCollection("empty");
d.createView("recent", "orders", []);`

// hasData reports whether path is a file with data.
func hasData(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Size() > 0
}

// lostTransport is a transport whose connections drop every write once lost is set:
// the server no longer gets the requests and their replies never come.
type lostTransport struct {
	transport.Transport
	lost *atomic.Bool
}

func (t lostTransport) Dial(ctx context.Context, network,
	address string) (net.Conn, error) {
	conn, err := t.Transport.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return lostConn{Conn: conn, lost: t.lost}, nil
}

// lostConn is a connection of lostTransport.
type lostConn struct {
	net.Conn
	lost *atomic.Bool
}

func (c lostConn) Write(p []byte) (int, error) {
	if c.lost.Load() {
		return len(p), nil
	}
	return c.Conn.Write(p)
}

// mongoExportSource returns the source mongodb with format json of the server of m, see
// mongoDumpSource.
func mongoExportSource(t *testing.T, m *mongoServer, through,
	database string) source.Source {
	t.Helper()
	return mongoDumpSource(t, m, through, func(c *mongodb.Config) {
		format := "json"
		c.Format = &format
		c.DatabasesInclude = []string{database}
	})
}

// mongoExportDocs returns the documents of the collection of the database sorted by
// _id as canonical extended JSON, which keeps the types of the values.
func mongoExportDocs(t *testing.T, m *mongoServer, database, collection string) string {
	t.Helper()
	out, err := m.mongosh(mongoAdmin, fmt.Sprintf(`print(EJSON.stringify(
db.getSiblingDB(%q).getCollection(%q).find().sort({_id: 1}).toArray(),
	{relaxed: false}));`,
		database, collection))
	must(t, err)
	return out
}

// mongoExportTypes returns the types of _id, at and the field of the documents of the
// collection of the database sorted by _id, as JSON of mongosh.
func mongoExportTypes(t *testing.T, m *mongoServer, database, collection,
	field string) string {
	t.Helper()
	out, err := m.mongosh(mongoAdmin, fmt.Sprintf(`print(JSON.stringify(
db.getSiblingDB(%q).getCollection(%q).aggregate([{$sort: {_id: 1}},
	{$project: {_id: 0, id: {$type: "$_id"}, at: {$type: "$at"},
		value: {$type: "$%s"}}}]).toArray()));`, database, collection, field))
	must(t, err)
	return out
}

// TestMongoExport exports a database of a server of every version in parallel with the
// format json of the source mongodb, direct to its port, and imports the files with
// mongoimport of the container of the server into a clean database.
func TestMongoExport(t *testing.T) {
	s := newMongoStand(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			t.Parallel()
			testMongoExport(t, s, version)
		})
	}
}

// testMongoExport is TestMongoExport for one version: it checks the files, the skipped
// view, and the documents, their types and their number after mongoimport.
func testMongoExport(t *testing.T, s *mongoStand, version string) {
	m := s.start(t, version)
	_, err := m.mongosh(mongoAdmin, fmt.Sprintf(mongoExportSeed, mongoExportA))
	must(t, err)
	src := mongoExportSource(t, m, mongoconn.ThroughDirect, mongoExportA)
	dst := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), mongoDumpWait)
	defer cancel()
	report, err := src.Run(ctx, mongoDumpRuntime(m, transport.NewLocal()), dst)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	dir := filepath.Join(dst, mongoExportA)
	want := []string{"empty.json", "events.json", "orders.json"}
	if got := dirNames(t, dir); !slices.Equal(got, want) {
		t.Fatalf("files of %s = %v, want %v", mongoExportA, got, want)
	}
	if info, err := os.Stat(filepath.Join(dir, "empty.json")); err != nil ||
		info.Size() != 0 {
		t.Errorf("empty.json = %v, %v, want an empty file", info, err)
	}
	view := source.SkippedItem{Name: mongoExportA + ".recent",
		Reason: "view: json keeps no definition"}
	if !slices.Contains(report.SkippedItems, view) {
		t.Errorf("skipped items %v have no %v", report.SkippedItems, view)
	}
	if report.Files != 3 || len(report.Artifacts) != 1 {
		t.Errorf("report = %+v, want 3 files in one directory", report)
	}
	fields := map[string]string{"orders": "price", "events": "amount"}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if err := m.mongoimport("--db", mongoExportCopy, "--collection", name, "--file",
			filepath.Join(dir, name+".json")); err != nil {
			t.Fatal(err)
		}
	}
	counts := map[string]int64{"orders": 2, "events": 3}
	if got := m.counts(t, mongoExportCopy); !maps.Equal(got, counts) {
		t.Errorf("counts() of the imported database = %v, want %v", got, counts)
	}
	for name, field := range fields {
		types := mongoExportTypes(t, m, mongoExportA, name, field)
		one := `{"id":"objectId","at":"date","value":"decimal"}`
		if strings.Count(types, one) != int(counts[name]) {
			t.Errorf("types of %s = %s, want %d of %s", name, types, counts[name], one)
		}
		if got := mongoExportTypes(t, m, mongoExportCopy, name, field); got != types {
			t.Errorf("types of the imported %s = %s, want %s", name, got, types)
		}
		exported := mongoExportDocs(t, m, mongoExportA, name)
		if got := mongoExportDocs(t, m, mongoExportCopy, name); got != exported {
			t.Errorf("imported %s = %s, want %s", name, got, exported)
		}
	}
}

// TestMongoExport_cancel cancels an export of a server of every version midway,
// through the tunnel with throttled connections, kept and then lost at the cancel. The
// versions go one after another, since the goroutines of the process are counted.
func TestMongoExport_cancel(t *testing.T) {
	s := newMongoStand(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			testMongoExportCancel(t, s, version)
		})
	}
}

// testMongoExportCancel is TestMongoExport_cancel for one version, see
// cancelMongoExport.
func testMongoExportCancel(t *testing.T, s *mongoStand, version string) {
	m := s.start(t, version)
	m.fill(t, mongoExportBig, map[string]int{"big": mongoExportBigCount})
	src := mongoExportSource(t, m, mongoconn.ThroughTunnel, mongoExportBig)
	dst := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), mongoDumpWait)
	defer cancel()
	// The first run is the previous export and warms up the process; it is not
	// throttled.
	if _, err := src.Run(ctx, mongoDumpRuntime(m, transport.NewLocal()),
		dst); err != nil {
		t.Fatalf("first Run() error = %v", err)
	}
	file := filepath.Join(dst, mongoExportBig, "big.json")
	before, err := os.Stat(file)
	must(t, err)
	// The wire carries the documents in BSON, at least half the bytes of their JSON.
	if least := time.Duration(before.Size()/2/throttleChunk) * throttleStep; least <
		3*mongoExportStopWithin {
		t.Fatalf("a throttled export of %d bytes of JSON takes at least %v, want %v: "+
			"raise mongoExportBigCount", before.Size(), least, 3*mongoExportStopWithin)
	}
	for _, lost := range []bool{false, true} {
		name := "kept"
		if lost {
			name = "lost"
		}
		t.Run(name, func(t *testing.T) {
			cancelMongoExport(t, m, src, dst, before, lost)
		})
	}
}

// cancelMongoExport cancels the throttled export of src of m into dst midway, with the
// connections lost at the cancel if lost: Run returns the error of the context within
// mongoExportStopWithin and leaves the previous big.json of the size of before and no
// goroutine of mongo-tools or of the driver.
func cancelMongoExport(t *testing.T, m *mongoServer, src source.Source, dst string,
	before os.FileInfo, lost bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), mongoDumpWait)
	defer cancel()
	file := filepath.Join(dst, mongoExportBig, "big.json")
	goroutines := runtime.NumGoroutine()
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	var gone atomic.Bool
	rt := mongoDumpRuntime(m, lostTransport{
		Transport: throttledTransport{Transport: transport.NewLocal()}, lost: &gone})
	done := make(chan error, 1)
	go func() {
		_, err := src.Run(runCtx, rt, dst)
		done <- err
	}()
	part := filepath.Join(dst, mongoExportBig+".part", "big.json")
	deadline := time.Now().Add(mongoDumpWait)
	// The first batch of the cursor is written at once; the next reply is throttled.
	for !hasData(part) {
		if time.Now().After(deadline) {
			t.Fatalf("no data in %s", part)
		}
		time.Sleep(5 * time.Millisecond)
	}
	canceledAt := time.Now()
	gone.Store(lost)
	cancelRun()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Run() error = %v, want %v", err, context.Canceled)
		}
		elapsed := time.Since(canceledAt)
		t.Logf("Run() returned %v after the cancel", elapsed)
		if elapsed > mongoExportStopWithin {
			t.Errorf("Run() returned %v after the cancel, want within %v: the export "+
				"did not stop", elapsed, mongoExportStopWithin)
		}
	case <-time.After(mongoDumpWait):
		t.Fatal("Run() did not return after the cancel")
	}
	if got, want := dirNames(t, dst), []string{mongoExportBig}; !slices.Equal(got, want) {
		t.Errorf("entries of dst after the cancel = %v, want %v", got, want)
	}
	if after, err := os.Stat(file); err != nil || after.Size() != before.Size() {
		t.Errorf("previous big.json = %v, %v, want %d bytes", after, err, before.Size())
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
