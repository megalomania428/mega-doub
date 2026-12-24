//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore AQIDBA duplicacy ejson mongoexport mongoimport mongorestore negzero ninf

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/dump"
)

// The databases of TestMongoDumps on every server.
const (
	mongoDumpsA    = "it_dumps_a"    // items, empty, types, the view recent, skip_me
	mongoDumpsB    = "it_dumps_ёж"   // mongoDumpsSpaced and skip_me, in encoded directories
	mongoDumpsSkip = "it_dumps_skip" // x, which databases_exclude skips
	// mongoDumpsSpaced is the collection of mongoDumpsB with a space and Unicode.
	mongoDumpsSpaced = "c ж"
	// mongoDumpsExcluded is the collection of both databases that collections_exclude
	// skips.
	mongoDumpsExcluded = "skip_me"
	// Both transports use the same target name for the shared restore checks.
	mongoDumpsTarget = "here"
	// mongoDumpsGap is the least time between the end of a backup and the start of the
	// next: duplicacy takes a file of the same size whose time in seconds differs by at
	// most one for the file of the previous revision without reading it.
	mongoDumpsGap = 2*time.Second + 100*time.Millisecond
)

// mongoDumpsPasswordVariable holds the password of mongoBackup for the env: reference
// of the sources.
var mongoDumpsPasswordVariable = project.EnvPrefix + "IT_MONGO_BACKUP_PASSWORD"

// mongoDumpsForm is a source of TestMongoDumps, one form of the copy, and the prefix of
// the databases that its restored copy is loaded into.
type mongoDumpsForm struct {
	source string // ID of the source and its directory in the copy of the target
	keys   string // YAML keys of the form in the source
	prefix string // prefix of the names of the databases of the load
	full   bool   // the load keeps the indexes, the options, the views and empty collections
}

// mongoDumpsForms are the forms of the copy: format bson into directories and into
// dump.archive, and format json.
var mongoDumpsForms = []mongoDumpsForm{
	{source: "dir", keys: "format: bson", prefix: "dir_", full: true},
	{source: "archive", keys: "archive: true", prefix: "arc_", full: true},
	{source: "json", keys: "format: json", prefix: "json_"},
}

// mongoDumpsData are the collections with documents of the dumped databases, whose
// documents a load must have.
var mongoDumpsData = map[string][]string{
	mongoDumpsA: {"items", "types"},
	mongoDumpsB: {mongoDumpsSpaced},
}

// mongoDumpsSeed adds to the database %q, which fill has filled, the collection types
// with values of the types of BSON, indexes of items, the empty collection empty with a
// validator and an index, and the view recent.
const mongoDumpsSeed = `const a = db.getSiblingDB(%q);
a.types.insertMany([
	{_id: 1, i32: NumberInt(42), i32min: NumberInt(-2147483648),
		i64: NumberLong("9007199254740993"), i64max: NumberLong("9223372036854775807"),
		dbl: 3.14159, negzero: Double(-0), inf: Infinity, ninf: -Infinity, nan: NaN,
		dblInt: Double(5), dblBig: Double(1e300), dblTiny: Double(5e-324),
		dec: NumberDecimal("1234.5678"), decBig: NumberDecimal("1E+6144"),
		decNaN: NumberDecimal("NaN"), d: new Date(1714979289123),
		dOld: new Date(-62135596800000), dFar: new Date(253402300800000),
		oid: ObjectId("6650a1b2c3d4e5f601234567"), bin0: BinData(0, "AQIDBA=="),
		bin128: BinData(128, "AQIDBA=="), uuid: UUID("01234567-89ab-cdef-0123-456789abcdef"),
		ts: Timestamp(1714979289, 7), re: new BSONRegExp("ab+c", "imsx"),
		reEmpty: new BSONRegExp("", ""), s: "ёж юникод \"кавычки\" \\ \n\t", emptyS: "",
		t: true, f: false, nul: null, min: MinKey(), max: MaxKey(),
		code: Code("function(){return 1}"), codeScope: Code("x + y", {x: 1}),
		ref: new DBRef("items", ObjectId("6650a1b2c3d4e5f601234568")),
		sub: {a: 1, b: {c: [1, "two", 3.5, null, {d: NumberLong(4)}]}}, arr: [],
		arr2: [1, 2, 3]},
	{_id: "строка", note: "string id"},
	{_id: ObjectId("6650a1b2c3d4e5f601234569"), note: "oid id"},
	{_id: {k: 1, j: "x"}, note: "doc id"},
	{_id: NumberLong(7), note: "long id"},
	{_id: new Date(0), note: "date id"}]);
a.items.createIndex({payload: 1}, {name: "payload_1"});
a.items.createIndex({payload: -1, _id: 1}, {unique: true, name: "payload_id"});
a.items.createIndex({payload: "text"}, {name: "payload_text"});
a.createCollection("empty", {validator: {$jsonSchema: {bsonType: "object"}}});
a.empty.createIndex({z: 1}, {name: "z_1"});
a.createView("recent", "items", [{$match: {_id: {$lte: 10}}}]);`

// mongoDumpsCompare compares the database %[2]q, a load of a restored copy, with the
// database %[1]q of the source. With %[3]t, a load of the format bson, every collection
// and view must be there with its options, the number and the types of the fields of
// its documents and its indexes; without, a load of the format json, only the
// collections with documents, with the index _id_ only. The collections of the JSON
// array %[4]s must not be there, nor collections that the source has not. It prints the
// differences as a JSON array of strings.
const mongoDumpsCompare = `const src = db.getSiblingDB(%[1]q);
const dst = db.getSiblingDB(%[2]q);
const full = %[3]t, excluded = %[4]s;
const problems = [];
const own = name => !/^system\./.test(name);
const fields = c => c.aggregate([{$sort: {_id: 1}}, {$project: {_id: 0, f: {$map: {
	input: {$objectToArray: "$$ROOT"}, as: "f", in: {k: "$$f.k", t: {$type: "$$f.v"}}}}}}])
	.toArray().map(d => JSON.stringify(d.f)).join("|");
const indexes = c => c.getIndexes().map(i => EJSON.stringify(i, {relaxed: false})).sort();
const infos = src.getCollectionInfos().filter(i => own(i.name));
for (const info of infos) {
	const name = info.name;
	const kept = dst.getCollectionInfos({name: name})[0];
	const data = info.type === "collection" &&
		src.getCollection(name).countDocuments({}) > 0;
	if (excluded.includes(name) || (!full && !data)) {
		if (kept) {
			problems.push(name + ": loaded, want none");
		}
		continue;
	}
	if (!kept) {
		problems.push(name + ": missing");
		continue;
	}
	if (kept.type !== info.type) {
		problems.push(name + ": " + kept.type + ", want " + info.type);
		continue;
	}
	if (full && EJSON.stringify(kept.options) !== EJSON.stringify(info.options)) {
		problems.push(name + ": options " + EJSON.stringify(kept.options) + ", want " +
			EJSON.stringify(info.options));
	}
	if (info.type !== "collection") {
		continue;
	}
	const s = src.getCollection(name), d = dst.getCollection(name);
	const want = s.countDocuments({}), got = d.countDocuments({});
	if (got !== want) {
		problems.push(name + ": " + got + " documents, want " + want);
	}
	if (fields(d) !== fields(s)) {
		problems.push(name + ": the types of the fields differ");
	}
	const wantIndexes = full ? indexes(s) :
		indexes(s).filter(i => JSON.parse(i).name === "_id_");
	if (EJSON.stringify(indexes(d)) !== EJSON.stringify(wantIndexes)) {
		problems.push(name + ": indexes " + EJSON.stringify(indexes(d)) + ", want " +
			EJSON.stringify(wantIndexes));
	}
}
for (const name of dst.getCollectionNames().filter(own)) {
	if (!infos.some(i => i.name === name)) {
		problems.push(name + ": not in the source");
	}
}
print(JSON.stringify(problems));`

// mongoDumpsScenario backs up two databases of a server with the forms of the source
// mongodb into one revision, restores the revisions with the patched CLI and loads the
// restored copies with the tools of the container of the server.
type mongoDumpsScenario struct {
	*megaScenario
	server *mongoServer
	// contents of the copy directory after the backup by revision
	sums map[int]map[string]string
	// contents of the restored directory of r1
	restored map[string]string
	// end of the last backup
	ended time.Time
}

// newMongoDumpsScenario starts a server of the version, fills mongoDumpsA, mongoDumpsB
// and mongoDumpsSkip and writes the configuration of mega-doub.
func newMongoDumpsScenario(t *testing.T, s *mongoStand, version, bin string,
	patched duplicacyCLI) *mongoDumpsScenario {
	t.Helper()
	server := s.start(t, version)
	server.fill(t, mongoDumpsA, map[string]int{"items": 1500, mongoDumpsExcluded: 3})
	server.fill(t, mongoDumpsB, map[string]int{mongoDumpsSpaced: 300,
		mongoDumpsExcluded: 2})
	server.fill(t, mongoDumpsSkip, map[string]int{"x": 3})
	_, err := server.mongosh(mongoAdmin, fmt.Sprintf(mongoDumpsSeed, mongoDumpsA))
	must(t, err)
	base := newMegaScenario(t, "dumps"+version, bin, patched,
		[]string{mongoDumpsPasswordVariable + "=" + server.backupPassword},
		[]string{server.adminPassword, server.backupPassword})
	sc := &mongoDumpsScenario{megaScenario: base, server: server,
		sums: map[int]map[string]string{}}
	sc.configure(t, sc.targets())
	return sc
}

// targets returns the YAML of the target here with a source mongodb of every form of
// mongoDumpsForms: direct to the port of the server as mongoBackup, the databases
// mongoDumpsA and mongoDumpsB without mongoDumpsSkip and without the collection
// mongoDumpsExcluded.
func (s *mongoDumpsScenario) targets() string {
	return s.dumpTargets(nil)
}

func (s *mongoDumpsScenario) dumpTargets(ssh *sshServer) string {
	var b strings.Builder
	through := "direct"
	if ssh == nil {
		fmt.Fprintf(&b, "targets:\n  - name: %s\n    transport: local\n    sources:\n",
			mongoDumpsTarget)
	} else {
		through = "tunnel"
		var loop strings.Builder
		mongoSSHTarget(&loop, ssh)
		b.WriteString("targets:\n")
		b.WriteString(strings.Replace(loop.String(), "name: loop",
			"name: "+mongoDumpsTarget, 1))
	}
	for _, f := range mongoDumpsForms {
		// editorconfig-checker-disable
		fmt.Fprintf(&b, `      - id: %s
        type: mongodb
        hosts: %s
        through: %s
        user: %s
        password: %s
        databases_include: %s
        databases_exclude: %s
        collections_exclude: %s
        %s
`, f.source,
			quoteList([]string{net.JoinHostPort(loopback, strconv.Itoa(s.server.port))}),
			through, strconv.Quote(mongoBackup), strconv.Quote("env:"+mongoDumpsPasswordVariable),
			quoteList(mongoDumpsPatterns(mongoDumpsA, mongoDumpsB, mongoDumpsSkip)),
			quoteList(mongoDumpsPatterns(mongoDumpsSkip)),
			quoteList(mongoDumpsPatterns(mongoDumpsExcluded)), f.keys)
		// editorconfig-checker-enable
	}
	return b.String()
}

// mongoDumpsPatterns returns the regular expressions that match exactly the names.
func mongoDumpsPatterns(names ...string) []string {
	patterns := make([]string, len(names))
	for i, name := range names {
		patterns[i] = regexp.QuoteMeta(name)
	}
	return patterns
}

// mongoDumpsFile returns the name of the file or directory of the item, as mega-doub
// encodes it.
func mongoDumpsFile(t *testing.T, item string) string {
	t.Helper()
	name, err := dump.FileName(item)
	must(t, err)
	return name
}

// backup runs backup after mongoDumpsGap since the end of the previous one, wants code 0
// and the revision rev, keeps the contents of the copy directory for rev and returns
// the records.
func (s *mongoDumpsScenario) backup(t *testing.T, rev int) records {
	t.Helper()
	time.Sleep(time.Until(s.ended.Add(mongoDumpsGap)))
	recs, got := s.finishBackup(t, s.start(t, "backup"), 0)
	s.ended = time.Now()
	if got != rev {
		t.Fatalf("backup created the revision %d, want %d", got, rev)
	}
	s.sums[rev] = mongoDumpsSums(t, s.copyDir)
	return recs
}

// mongoDumpsSums returns the size and the SHA-256 of every regular file under root by
// its path relative to root, without the settings .duplicacy of a restore: the content
// of a tree without the times of its files.
func mongoDumpsSums(t *testing.T, root string) map[string]string {
	t.Helper()
	sums := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() && rel == ".duplicacy" {
			return fs.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		sums[rel] = fmt.Sprintf("%d %s", len(data), hex.EncodeToString(sum[:]))
		return nil
	})
	must(t, err)
	return sums
}

// diffSums fails the test for every file whose size and SHA-256 in got, the contents of
// what, differ from want, and for every file of only one of them.
func diffSums(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	for _, path := range slices.Sorted(maps.Keys(want)) {
		if sum, ok := got[path]; !ok {
			t.Errorf("%s: no %s", what, path)
		} else if sum != want[path] {
			t.Errorf("%s: %s is %s, want %s", what, path, sum, want[path])
		}
	}
	for _, path := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[path]; !ok {
			t.Errorf("%s: extra %s", what, path)
		}
	}
}

// compareLoad fails the test for every difference that mongoDumpsCompare finds between
// the database loaded and the database of the source, full for a load of the format
// bson, and for every collection of mongoDumpsData of the database whose documents
// differ.
func (s *mongoDumpsScenario) compareLoad(t *testing.T, database, loaded string,
	full bool) {
	t.Helper()
	excluded, err := json.Marshal([]string{mongoDumpsExcluded})
	must(t, err)
	out, err := s.server.mongosh(mongoAdmin, fmt.Sprintf(mongoDumpsCompare, database,
		loaded, full, excluded))
	must(t, err)
	var problems []string
	if err := json.Unmarshal([]byte(out), &problems); err != nil {
		t.Fatalf("comparison of %q with %q: %v: %s", loaded, database, err, out)
	}
	for _, p := range problems {
		t.Errorf("%q loaded into %q: %s", database, loaded, p)
	}
	for _, name := range mongoDumpsData[database] {
		want := s.docs(t, database, name)
		if got := s.docs(t, loaded, name); !bytes.Equal(got, want) {
			t.Errorf("documents of %q in %q loaded into %q:\n%s\nwant:\n%s", name,
				database, loaded, got, want)
		}
	}
}

// docs returns the documents of the collection of the database sorted by _id as the
// canonical extended JSON of mongoexport of the container of the server: it keeps the
// types of the values, also of the regular expressions that mongosh cannot print.
func (s *mongoDumpsScenario) docs(t *testing.T, database, collection string) []byte {
	t.Helper()
	var out bytes.Buffer
	must(t, s.server.tool(&out, "mongoexport", "--db="+database,
		"--collection="+collection, "--jsonFormat=canonical", `--sort={"_id": 1}`,
		"--quiet"))
	return out.Bytes()
}
