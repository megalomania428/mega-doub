// cspell:ignore metadatas metas mongodump oplog

package mongodb

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mongodb/mongo-tools/common/archive"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
)

// namespace is a database and a collection of a test archive.
type namespace struct {
	database, collection string
}

// put appends the BSON of v to buf.
func put(t *testing.T, buf *bytes.Buffer, v any) {
	t.Helper()
	b, err := bson.Marshal(v)
	if err != nil {
		t.Fatalf("bson.Marshal() error = %v", err)
	}
	buf.Write(b)
}

// testPrelude returns the prelude of an archive of mongodump with the metadata of the
// namespaces.
func testPrelude(t *testing.T, namespaces ...namespace) []byte {
	t.Helper()
	p := archive.Prelude{Header: &archive.Header{FormatVersion: "0.1",
		ConcurrentCollections: 1}}
	for _, ns := range namespaces {
		p.NamespaceMetadatas = append(p.NamespaceMetadatas,
			&archive.CollectionMetadata{Database: ns.database, Collection: ns.collection})
	}
	var buf bytes.Buffer
	if err := p.Write(&buf); err != nil {
		t.Fatalf("Prelude.Write() error = %v", err)
	}
	return buf.Bytes()
}

// testArchive returns the archive of the prelude of the namespaces of meta and, for
// every namespace of data, a block with one document and the block of its end.
func testArchive(t *testing.T, meta, data []namespace) []byte {
	t.Helper()
	buf := bytes.NewBuffer(testPrelude(t, meta...))
	for _, ns := range data {
		put(t, buf, archive.NamespaceHeader{Database: ns.database,
			Collection: ns.collection})
		put(t, buf, bson.D{{Key: "_id", Value: ns.database + "." + ns.collection}})
		buf.Write(archiveTerminator)
		put(t, buf, archive.NamespaceHeader{Database: ns.database,
			Collection: ns.collection, EOF: true})
		buf.Write(archiveTerminator)
	}
	return buf.Bytes()
}

// blockNames collects the namespaces of the documents of the blocks of an archive.
type blockNames struct {
	current string
	names   []string
}

func (b *blockNames) HeaderBSON(data []byte) error {
	var h archive.NamespaceHeader
	if err := bson.Unmarshal(data, &h); err != nil {
		return err
	}
	b.current = h.Database + "." + h.Collection
	return nil
}

func (b *blockNames) BodyBSON([]byte) error {
	b.names = append(b.names, b.current)
	return nil
}

func (b *blockNames) End() error { return nil }

// readArchive returns the namespaces of the prelude of the archive data and those of
// the documents of its blocks, in their order.
func readArchive(t *testing.T, data []byte) (prelude, blocks []string) {
	t.Helper()
	r := bytes.NewReader(data)
	var p archive.Prelude
	if err := p.Read(r); err != nil {
		t.Fatalf("Prelude.Read() error = %v", err)
	}
	for _, m := range p.NamespaceMetadatas {
		prelude = append(prelude, m.Database+"."+m.Collection)
	}
	names := &blockNames{}
	if err := (&archive.Parser{In: r}).ReadAllBlocks(names); err != nil {
		t.Fatalf("ReadAllBlocks() error = %v", err)
	}
	return prelude, names.names
}

func TestFilterArchive(t *testing.T) {
	in := testArchive(t,
		[]namespace{{"a", "x"}, {"a", "y"}, {"a", "ts"}, {"b", "x"}, {"c", "x"},
			{"d", "x"}},
		[]namespace{{"a", "x"}, {"a", "y"}, {"a", "system.buckets.ts"}, {"b", "x"},
			{"c", "x"}, {"d", "x"}})
	// b is planned without selected collections, so it is not an item; c is listed,
	// but not planned; d appeared during the dump.
	removed := make(map[string][]string)
	keep := keepOf([]string{"a"}, map[string]plan{"a": {
		selected: func(name string) bool { return name != "y" }}, "b": {}},
		[]string{"a", "b", "c"}, removed)
	var out bytes.Buffer
	if err := filterArchive(bytes.NewReader(in), &out, keep); err != nil {
		t.Fatalf("filterArchive() error = %v", err)
	}
	prelude, blocks := readArchive(t, out.Bytes())
	if want := []string{"a.ts", "a.x"}; !slices.Equal(prelude, want) {
		t.Errorf("prelude = %q, want %q", prelude, want)
	}
	if want := []string{"a.x", "a.system.buckets.ts"}; !slices.Equal(blocks, want) {
		t.Errorf("blocks = %q, want %q", blocks, want)
	}
	want := map[string][]string{"a": {"y"}, "b": {"x"}, "d": {"x"}}
	if !reflect.DeepEqual(removed, want) {
		t.Errorf("removed = %q, want %q", removed, want)
	}
}

func TestFilterArchive_order(t *testing.T) {
	metas := []*archive.CollectionMetadata{
		{Database: "b", Collection: "x", Metadata: `{"indexes":[]}`, Size: 7,
			Type: "collection"},
		{Database: "a", Collection: "y", Metadata: `{"options":{}}`, Size: 3,
			Type: "collection"},
		{Database: "a", Collection: "recent", Metadata: `{"options":{"viewOn":"y"}}`,
			Type: "view"},
		{Database: "a", Collection: "skip", Size: 1, Type: "collection"},
		{Database: "a", Collection: "x", Size: 5, Type: "collection"},
	}
	// The blocks of a.skip are rejected; the others keep their order.
	blocks := testArchive(t, nil, []namespace{{"a", "y"}, {"b", "x"}, {"a", "skip"},
		{"a", "x"}})[len(testPrelude(t)):]
	keep := func(_, collection string) bool { return collection != "skip" }
	var first []byte
	for _, order := range [][]int{{0, 1, 2, 3, 4}, {4, 3, 2, 1, 0}, {2, 0, 4, 1, 3}} {
		p := archive.Prelude{Header: &archive.Header{FormatVersion: "0.1",
			ConcurrentCollections: 1}}
		for _, i := range order {
			p.NamespaceMetadatas = append(p.NamespaceMetadatas, metas[i])
		}
		var in bytes.Buffer
		if err := p.Write(&in); err != nil {
			t.Fatalf("Prelude.Write() error = %v", err)
		}
		in.Write(blocks)
		var out bytes.Buffer
		if err := filterArchive(&in, &out, keep); err != nil {
			t.Fatalf("filterArchive() of the prelude in the order %v error = %v", order,
				err)
		}
		if first == nil {
			first = out.Bytes()
		} else if !bytes.Equal(out.Bytes(), first) {
			t.Errorf("filterArchive() of the prelude in the order %v differs from that "+
				"of the order of metas", order)
		}
	}
	prelude, got := readArchive(t, first)
	if want := []string{"a.recent", "a.x", "a.y", "b.x"}; !slices.Equal(prelude, want) {
		t.Errorf("prelude = %q, want %q", prelude, want)
	}
	if want := []string{"a.y", "b.x", "a.x"}; !slices.Equal(got, want) {
		t.Errorf("blocks = %q, want %q", got, want)
	}
	// The whole output: the metadata of metas of the kept namespaces in their order,
	// then the blocks of the input without those of a.skip, byte for byte.
	sorted := archive.Prelude{Header: &archive.Header{FormatVersion: "0.1",
		ConcurrentCollections: 1}}
	for _, i := range []int{2, 4, 1, 0} {
		sorted.NamespaceMetadatas = append(sorted.NamespaceMetadatas, metas[i])
	}
	var want bytes.Buffer
	if err := sorted.Write(&want); err != nil {
		t.Fatalf("Prelude.Write() error = %v", err)
	}
	want.Write(testArchive(t, nil, []namespace{{"a", "y"}, {"b", "x"},
		{"a", "x"}})[len(testPrelude(t)):])
	if !bytes.Equal(first, want.Bytes()) {
		t.Errorf("filterArchive() = %q,\nwant %q", first, want.Bytes())
	}
	var p archive.Prelude
	if err := p.Read(bytes.NewReader(first)); err != nil {
		t.Fatalf("Prelude.Read() error = %v", err)
	}
	for _, m := range p.NamespaceMetadatas {
		i := slices.IndexFunc(metas, func(want *archive.CollectionMetadata) bool {
			return want.Database == m.Database && want.Collection == m.Collection
		})
		if i < 0 || !reflect.DeepEqual(m, metas[i]) {
			t.Errorf("metadata of %s.%s = %+v, want that of metas", m.Database,
				m.Collection, m)
		}
	}
}

func TestFilterArchive_broken(t *testing.T) {
	in := testArchive(t, []namespace{{"a", "x"}}, []namespace{{"a", "x"}})
	keepAll := func(string, string) bool { return true }
	bad := bytes.Clone(in)
	bad[0] ^= 0xff
	if err := filterArchive(bytes.NewReader(bad), io.Discard,
		keepAll); !errors.Is(err, errNoMagic) {
		t.Errorf("filterArchive() of a bad magic number error = %v, want %v", err,
			errNoMagic)
	}
	for _, n := range []int{0, 2, len(in) - 3} {
		if err := filterArchive(bytes.NewReader(in[:n]), io.Discard, keepAll); err == nil {
			t.Errorf("filterArchive() of the first %d bytes error = nil", n)
		}
	}
}

// failingWriter fails every write.
type failingWriter struct{}

var errWrite = errors.New("write failed")

func (failingWriter) Write([]byte) (int, error) { return 0, errWrite }

// bigArchive returns a test archive of n blocks of the namespace a.x.
func bigArchive(t *testing.T, n int) []byte {
	t.Helper()
	return testArchive(t, []namespace{{"a", "x"}},
		slices.Repeat([]namespace{{"a", "x"}}, n))
}

// writeInChunks writes data into w in chunks of size bytes up to the first error.
func writeInChunks(w io.Writer, data []byte, size int) error {
	for rest := data; len(rest) > 0; {
		n := min(len(rest), size)
		if _, err := w.Write(rest[:n]); err != nil {
			return err
		}
		rest = rest[n:]
	}
	return nil
}

func TestFilterWriter_outFails(t *testing.T) {
	// The archive outgrows the buffers of the filter, so the failure reaches the writes.
	in := bigArchive(t, 4*filterBuffer/100)
	f := newFilterWriter(failingWriter{}, func(string, string) bool { return true })
	// The parser of mongo-tools wraps the failure of the writes as text, so it is
	// compared as text.
	if err := writeInChunks(f, in, 4096); err == nil ||
		!strings.Contains(err.Error(), errWrite.Error()) {
		t.Errorf("Write() error = %v, want %v", err, errWrite)
	}
	if err := f.Close(); err == nil || !strings.Contains(err.Error(), errWrite.Error()) {
		t.Errorf("Close() error = %v, want %v", err, errWrite)
	}
}

// countingWriter counts the writes into buf.
type countingWriter struct {
	buf    bytes.Buffer
	writes int
}

func (c *countingWriter) Write(p []byte) (int, error) {
	c.writes++
	return c.buf.Write(p)
}

func TestFilterWriter_buffered(t *testing.T) {
	// Small writes as those of mongodump, one per document or less.
	in := bigArchive(t, 2*filterBuffer/100)
	out := &countingWriter{}
	f := newFilterWriter(out, func(string, string) bool { return true })
	if err := writeInChunks(f, in, 64); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if !bytes.Equal(out.buf.Bytes(), in) {
		t.Errorf("the filter that keeps everything wrote %d bytes, want the %d of the "+
			"archive", out.buf.Len(), len(in))
	}
	if limit := len(in)/filterBuffer + 2; out.writes > limit {
		t.Errorf("the filter wrote %d bytes in %d writes, want at most %d", len(in),
			out.writes, limit)
	}
}

func TestCheckArchive(t *testing.T) {
	plain := testArchive(t, []namespace{{"a", "x"}}, []namespace{{"a", "x"}})
	withOplog := testArchive(t, []namespace{{"a", "x"}, {"", oplogCollection}},
		[]namespace{{"a", "x"}, {"", oplogCollection}})
	size := len(testPrelude(t, namespace{"a", "x"}))
	badMagic := bytes.Clone(plain)
	badMagic[1] ^= 0xff
	badLength := bytes.Clone(plain)
	badLength[len(archiveMagic)+3] = 0x7f
	tests := []struct {
		name    string
		data    []byte
		oplog   bool
		wantErr bool
	}{
		{name: "whole", data: plain},
		{name: "body cut", data: plain[:size+1]},
		{name: "oplog", data: withOplog, oplog: true},
		{name: "no oplog", data: plain, oplog: true, wantErr: true},
		{name: "empty", data: nil, wantErr: true},
		{name: "magic only", data: plain[:len(archiveMagic)], wantErr: true},
		{name: "header cut", data: plain[:len(archiveMagic)+6], wantErr: true},
		{name: "prelude cut", data: plain[:size-1], wantErr: true},
		{name: "bad magic", data: badMagic, wantErr: true},
		{name: "bad length", data: badLength, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "dump.archive.part")
			if err := os.WriteFile(path, tt.data, 0o600); err != nil {
				t.Fatal(err)
			}
			err := checkArchive(path, tt.oplog)
			if (err != nil) != tt.wantErr {
				t.Errorf("checkArchive() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestVerifyArchive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dump.archive.part")
	data := testArchive(t, []namespace{{"a", "x"}, {"a", "system.buckets.ts"}}, nil)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// b has only the excluded tmp1 at the plan, so it is not an item; its plan comes
	// from planWhole, as in runArchive.
	lister := fakeLister{"b": {{Name: "tmp1", Type: "collection"}}}
	items, plans, _ := planWhole(ctx, lister, filter(t, nil, []string{"tmp1"}),
		[]string{"b"}, nil)
	if len(items) != 0 {
		t.Fatalf("planWhole() items = %q, want none", items)
	}
	plans["a"] = plan{excluded: []string{"skip"},
		expected: map[string]string{"x": "collection", "ts": "timeseries",
			"gone": "collection"}}
	removed := map[string][]string{"a": {"skip", "new"}, "b": {"tmp1", "tmp2"},
		"d": {"x"}}
	lister["a"] = []mongoconn.Collection{{Name: "x", Type: "collection"}}
	warnings, err := verifyArchive(ctx, lister, path, []string{"a"}, plans, removed)
	if err != nil {
		t.Fatalf("verifyArchive() error = %v", err)
	}
	want := []string{
		"a: collections that appeared during the dump are removed from it: new",
		"a: collections dropped during the dump: gone",
		"b: collections that appeared during the dump are removed from it: tmp2",
		"databases that appeared during the dump are removed from it: d",
	}
	if !slices.Equal(warnings, want) {
		t.Errorf("verifyArchive() warnings = %q, want %q", warnings, want)
	}
	// A missing collection that the server still lists fails the archive.
	lister["a"] = append(lister["a"], mongoconn.Collection{Name: "gone"})
	if _, err := verifyArchive(ctx, lister, path, []string{"a"}, plans,
		nil); err == nil {
		t.Error("verifyArchive() with a listed missing collection error = nil")
	}
}
