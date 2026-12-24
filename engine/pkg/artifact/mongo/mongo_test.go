// cspell:ignore fapp mongodump oplog timeseries

package mongo

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mongodb/mongo-tools/common/archive"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/megalomania428/mega-doub/engine/pkg/source/mongodb"
	"github.com/megalomania428/mega-doub/pkg/artifact"
)

func sample(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", path))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type fixture struct{ *testing.T }

func (f fixture) put(path string, b []byte) string {
	f.Helper()
	if err := os.WriteFile(path, b, 0o600); err != nil {
		f.Fatal(err)
	}
	return path
}

func TestRegister(t *testing.T) {
	Register()
	Register()
	types := func(_, _ string) string { return "mongodb" }
	const root = "host/src/"
	files := []artifact.File{
		{Path: root + "a/"},
		{Path: root + "a/items.metadata.json", Size: 20},
		{Path: root + "a/items.bson", Size: 4},
		{Path: root + "b/prelude.json", Size: 8, ModTime: time.Unix(1, 0)},
		{Path: root + "b/x.metadata.json", Size: 7},
	}
	all := artifact.Artifacts(files, types)
	if len(all) != 2 || all[0].Size != 24 || len(all[0].Files) != 3 ||
		all[0].Kind != kindDatabase || all[1].Kind != kindDatabase {
		t.Fatalf("Artifacts() = %+v", all)
	}
	fresh := artifact.Fresh(files, types)
	if len(fresh) != 1 || fresh[0].Path != root+"b" || fresh[0].Size != 15 {
		t.Errorf("Fresh() = %+v", fresh)
	}
}

func TestLayout(t *testing.T) {
	Register()
	type args struct {
		rel string
		dir bool
	}
	tests := []struct {
		name string
		args args
		root string
		kind string
	}{
		{"source", args{"", true}, "", ""},
		{"database", args{"app", true}, "app", kindDatabase},
		{"encoded", args{"%5Fapp/a.json", false}, "%5Fapp", kindDatabase},
		{"nested", args{"app/f/x", false}, "app", kindDatabase},
		{"same name", args{"dump.archive", true}, "dump.archive", kindDatabase},
		{"archive", args{"dump.archive", false}, "dump.archive", kindArchive},
		{"oplog", args{"oplog.bson", false}, "oplog.bson", kindOplog},
		{"prelude", args{preludeFile, false}, preludeFile, kindPrelude},
		{"other", args{"other.bson", false}, "", ""},
		{"old", args{".app.old/x.bson", false}, "", ""},
		{"partial", args{"app.part/a.bson", false}, "", ""},
		{"staging", args{"_mongodump.part/db/x.bson", false}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, kind := layout(tt.args.rel, tt.args.dir)
			if root != tt.root || kind != tt.kind {
				t.Errorf("layout() = %q, %q, want %q, %q", root, kind, tt.root, tt.kind)
			}
		})
	}
}

func TestSamples(t *testing.T) {
	Register()
	tests := []struct {
		name    string
		kind    string
		wantErr bool
	}{
		{"bson-good", kindDatabase, false},
		{"bson-cut", kindDatabase, true},
		{"bson-missing", kindDatabase, true},
		{"dump.archive", kindArchive, false},
		{"cut-data.archive", kindArchive, true},
		{"cut-block.archive", kindArchive, true},
		{"lines-good.txt", kindDatabase, false},
		{"lines-bad.txt", kindDatabase, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join("testdata", tt.name)
			switch tt.name {
			case "bson-good", "bson-cut":
				// The formatter requires a final LF in the JSON fixture, but
				// mongodump writes the metadata object without it.
				path = t.TempDir()
				data := sample(t, tt.name+"/items.bson")
				meta := sample(t, tt.name+"/items.metadata.json")
				fixture{t}.put(filepath.Join(path, "items.bson"), data)
				fixture{t}.put(filepath.Join(path, "items.metadata.json"),
					bytes.TrimSuffix(meta, []byte("\n")))
			case "lines-good.txt", "lines-bad.txt":
				path = t.TempDir()
				fixture{t}.put(filepath.Join(path, "items.json"), sample(t, tt.name))
			}
			err := artifact.Verify(t.Context(), tt.kind, path)
			if (err != nil) != tt.wantErr || errors.Is(err, os.ErrNotExist) {
				t.Fatalf("Verify() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestCheckDatabase(t *testing.T) {
	Register()
	const meta = `{"collectionName":"a"}`
	const series = `{"collectionName":"a","type":"timeseries"}`
	const view = `{"collectionName":"a","type":"view"}`
	const side = "a.metadata.json"
	const prelude = `{"ServerVersion":"7.0.4","ToolVersion":""}`
	const line = "{}\n"
	const other = `{"collectionName":"a","type":"other"}`
	const wrongCase = `{"CollectionName":"a"}`
	long := strings.Repeat("é", 50)
	buckets := mongodb.FileStem("system.buckets."+long) + ".bson"
	longMeta := mongodb.FileStem(long) + metadataSuffix
	type files map[string]string
	tests := []struct {
		name    string
		files   files
		wantErr bool
	}{
		{"empty", files{}, false},
		{"only prelude", files{preludeFile: prelude}, false},
		{"bad prelude", files{preludeFile: "{}"}, true},
		{"empty data", files{side: meta, "a.bson": ""}, false},
		{"missing data", files{side: meta}, true},
		{"bad metadata", files{side: "{", "a.bson": ""}, true},
		{"wrong name", files{"b.metadata.json": meta, "b.bson": ""}, true},
		{"other type", files{side: other, "a.bson": ""}, false},
		{"other without data", files{side: other}, true},
		{"field case", files{side: wrongCase, "a.bson": ""}, true},
		{"view field case", files{
			side: strings.Replace(view, "collectionName", "CollectionName", 1),
		}, true},
		{"series field case", files{
			side:     strings.Replace(series, "collectionName", "CollectionName", 1),
			"a.bson": "",
		}, true},
		{"view", files{side: view}, false},
		{"view data", files{side: view, "a.bson": ""}, true},
		{"buckets", files{side: series, "system.buckets.a.bson": ""}, false},
		{"logical", files{side: series, "a.bson": ""}, false},
		{"shortened", files{longMeta: strings.Replace(series, `"a"`, `"`+long+`"`, 1),
			buckets: ""}, false},
		{"mixed", files{side: meta, "a.bson": "", "b.json": line}, true},
		{"other", files{"extra.txt": line}, true},
		{"reserved names", files{side: line, preludeFile: line}, false},
		{"NUL export", files{"%00.json": line}, true},
		{"invalid UTF-8 export", files{"%FF.json": line}, true},
		{"encoded percent", files{"%2500.json": line}, false},
		{"NUL pair", files{"%00.metadata.json": `{"collectionName":"\u0000"}`,
			"%00.bson": ""}, true},
		{"NUL view", files{
			"%00.metadata.json": `{"collectionName":"\u0000","type":"view"}`,
		}, true},
		{"NUL series", files{
			"%00.metadata.json":       `{"collectionName":"\u0000","type":"timeseries"}`,
			"system.buckets.%00.bson": "",
		}, true},
		{"bad UTF-8 metadata", files{
			"%FF.metadata.json": "{\"collectionName\":\"\xff\"}",
			"%FF.bson":          "",
		}, true},
		{"export as prelude", files{side: meta, "a.bson": "",
			preludeFile: prelude + "\n"}, true},
		{"export before data", files{"z.metadata.json": `{"collectionName":"z"}`, "z.bson": "",
			preludeFile: prelude + "\n"}, true},
		{"export as metadata", files{side: meta + "\n", "a.bson": ""}, true},
		{"export as series", files{side: series + "\n", "a.bson": ""}, true},
		{"export as view", files{side: view + "\n", preludeFile: prelude}, true},
		{"export with view", files{side: view, preludeFile: prelude + "\n"}, true},
		{"only exports", files{side: view + "\n", preludeFile: prelude + "\n"}, false},
		{"empty export", files{side: "", "a.json": ""}, false},
		{"blank", files{"a.json": line + "\n" + line}, true},
		{"trailing", files{"a.json": "{} x\n"}, true},
		{"two objects", files{"a.json": "{}{}\n"}, true},
		{"array", files{"a.json": "[]\n"}, true},
		{"null", files{"a.json": "null\n"}, true},
		{"no LF", files{"a.json": line + "{}"}, true},
		{"relaxed", files{"a.json": `{"d":{"$date":"2020-01-01T00:00:00Z"}}` + "\n"},
			true},
		{"large", files{"a.json": `{"x":"` + strings.Repeat("a", 70000) + "\"}\n"},
			false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, text := range tt.files {
				fixture{t}.put(filepath.Join(dir, name), []byte(text))
			}
			err := artifact.Verify(t.Context(), kindDatabase, dir)
			if (err != nil) != tt.wantErr {
				t.Errorf("Verify() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestDatabaseName(t *testing.T) {
	Register()
	for _, tt := range []struct {
		name    string
		wantErr bool
	}{
		{"%00", true},
		{"%FF", true},
		{"%2500", false},
		{"%C3%A9", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, contents := range []string{"empty", "export", "dump"} {
				dir := filepath.Join(t.TempDir(), tt.name)
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				switch contents {
				case "export":
					fixture{t}.put(filepath.Join(dir, "a.json"), []byte("{}\n"))
				case "dump":
					fixture{t}.put(filepath.Join(dir, "a.bson"), nil)
					fixture{t}.put(filepath.Join(dir, "a.metadata.json"),
						[]byte(`{"collectionName":"a"}`))
				}
				err := artifact.Verify(t.Context(), kindDatabase, dir)
				if (err != nil) != tt.wantErr {
					t.Errorf("%s: error %v, wantErr %v", contents, err, tt.wantErr)
				}
			}
		})
	}
}

func TestCheckArchive(t *testing.T) {
	Register()
	good := sample(t, "dump.archive")
	changed := bytes.Replace(good, []byte("garden"), []byte("forest"), 1)
	future := bytes.Replace(good, []byte("0.1\x00"), []byte("0.2\x00"), 1)
	if bytes.Equal(changed, good) || bytes.Equal(future, good) {
		t.Fatal("archive lacks the expected value or version")
	}
	cut := bytes.Index(good, []byte("items"))
	if cut < 0 {
		t.Fatal("archive lacks the expected collection")
	}
	version := bson.E{Key: "version", Value: "0.2"}
	incompatible := bson.E{Key: "concurrent_collections", Value: "auto"}
	for _, tt := range []struct {
		name        string
		header      bson.D
		unsupported bool
	}{
		{"version last", bson.D{incompatible, version}, true},
		{"version first", bson.D{version, incompatible}, true},
		{"empty version", bson.D{{Key: "version", Value: ""}}, false},
		{"absent version", bson.D{}, false},
		{"invalid version type", bson.D{{Key: "version", Value: 1}}, false},
		{"incompatible current", bson.D{
			incompatible, {Key: "version", Value: "0.1"},
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			header, err := bson.Marshal(tt.header)
			if err != nil {
				t.Fatal(err)
			}
			data := append(bytes.Clone(good[:4]), header...)
			data = append(data, 0xff, 0xff, 0xff, 0xff)
			path := fixture{t}.put(filepath.Join(t.TempDir(), "dump.archive"), data)
			err = artifact.Verify(t.Context(), kindArchive, path)
			skipped := errors.Is(err, artifact.ErrUnsupported)
			if err == nil || skipped != tt.unsupported {
				t.Errorf("Verify() error = %v, unsupported %v", err, tt.unsupported)
			}
		})
	}
	var a archive.SimpleArchive
	a.Header.ServerVersion = "8.0.4"
	a.CollectionMetadata = []archive.CollectionMetadata{
		{Database: "app", Collection: "a", Type: "timeseries"},
		{Database: "app", Collection: "v", Type: "view"},
		{Collection: "oplog"},
	}
	a.Namespaces = []archive.SimpleNamespace{
		{Database: "app", Collection: "system.buckets.a"},
		{Database: "app", Collection: "v"},
		{Collection: "oplog", Documents: []bson.D{{}}},
	}
	encode := func() []byte {
		b, err := a.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	old := encode()
	a.Header.ServerVersion = "8.3.0"
	a.Namespaces[0].Collection = "a"
	current := encode()
	// Keep the declaration and block names identical, so an unmatched stream
	// cannot mask a name validation failure.
	badName := func(database, collection string) []byte {
		m, ns := &a.CollectionMetadata[0], &a.Namespaces[0]
		m.Database, ns.Database = database, database
		m.Collection, ns.Collection = collection, collection
		data := encode()
		m.Database, ns.Database = "app", "app"
		m.Collection, ns.Collection = "a", "a"
		return data
	}
	badMeta := func(kind, text string) []byte {
		m := &a.CollectionMetadata[0]
		m.Type, m.Metadata = kind, text
		data := encode()
		m.Type, m.Metadata = "timeseries", ""
		return data
	}
	const wrong = `{"collectionName":"b"}`
	wrongCase := strings.ToLower(`{"collectionName":"a"}`)
	for _, tt := range []struct {
		name string
		data []byte
	}{
		{"NUL in database", badName("d\x00b", "a")},
		{"NUL in collection", badName("app", "a\x00b")},
		{"invalid database UTF-8", badName("d\xffb", "a")},
		{"invalid collection UTF-8", badName("app", "a\xffb")},
		{"null metadata", badMeta("", "null")},
		{"wrong collection", badMeta("", wrong)},
		{"null view metadata", badMeta("view", "null")},
		{"wrong view", badMeta("view", wrong)},
		{"null series metadata", badMeta("timeseries", "null")},
		{"wrong series", badMeta("timeseries", wrong)},
		{"field case", badMeta("collection", wrongCase)},
		{"view field case", badMeta("view", wrongCase)},
		{"series field case", badMeta("timeseries", wrongCase)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := fixture{t}.put(filepath.Join(t.TempDir(), "dump.archive"), tt.data)
			err := artifact.Verify(t.Context(), kindArchive, path)
			if err == nil || errors.Is(err, artifact.ErrUnsupported) {
				t.Errorf("Verify() error = %v, want invalid prelude", err)
			}
		})
	}
	a.CollectionMetadata[0].Metadata = `{"collectionName":"a"}`
	a.CollectionMetadata = append(a.CollectionMetadata, a.CollectionMetadata[0])
	duplicate := encode()
	a.CollectionMetadata = a.CollectionMetadata[:2]
	undeclared := encode()
	a.CollectionMetadata = []archive.CollectionMetadata{
		{Database: "app", Collection: "audit.daily"},
	}
	a.Namespaces = []archive.SimpleNamespace{
		{Database: "app", Collection: "audit.daily"},
	}
	dotted := encode()
	split := func(end bool) []byte {
		h := archive.NamespaceHeader{
			Database: "app", Collection: "audit.daily", EOF: end,
		}
		from, err := bson.Marshal(&h)
		if err != nil {
			t.Fatal(err)
		}
		h.Database, h.Collection = "app.audit", "daily"
		to, err := bson.Marshal(&h)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Count(dotted, from) != 1 {
			t.Fatal("expected one matching block header")
		}
		return bytes.Replace(dotted, from, to, 1)
	}
	tests := []struct {
		name        string
		data        []byte
		wantErr     bool
		unsupported bool
	}{
		{"buckets", old, false, false},
		{"logical", current, false, false},
		{"duplicate", duplicate, true, false},
		{"undeclared", undeclared, true, false},
		{"dotted collection", dotted, false, false},
		{"split data", split(false), true, false},
		{"split end", split(true), true, false},
		{"garbage", append(bytes.Clone(good), 1), true, false},
		{"checksum", changed, true, false},
		{"future", future, true, true},
		{"future prelude", future[:cut], true, true},
		{"cut prelude", good[:cut], true, false},
		{"no magic", good[4:], true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := fixture{t}.put(filepath.Join(t.TempDir(), "dump.archive"), tt.data)
			err := artifact.Verify(t.Context(), kindArchive, path)
			if (err != nil) != tt.wantErr ||
				errors.Is(err, artifact.ErrUnsupported) != tt.unsupported {
				t.Errorf("Verify() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestCheckFiles(t *testing.T) {
	Register()
	for _, kind := range []string{kindArchive, kindDatabase, kindOplog} {
		t.Run("read error "+kind, func(t *testing.T) {
			f, err := os.Open(filepath.Join("testdata", "dump.archive"))
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			in := input{ctx: t.Context(), file: f}
			switch kind {
			case kindArchive:
				err = checkArchive(in)
			case kindOplog:
				err = checkOplog(in)
			default:
				err = in.bson(false)
			}
			if !errors.Is(err, os.ErrClosed) {
				t.Errorf("got %v, want closed file error", err)
			}
		})
	}
	good := sample(t, "bson-good/items.bson")
	tests := []struct {
		name    string
		kind    string
		data    []byte
		wantErr bool
	}{
		{"empty oplog", kindOplog, nil, false},
		{"oplog", kindOplog, good, false},
		{"short header", kindOplog, append(bytes.Clone(good), 5), true},
		{"no body", kindOplog, []byte{5, 0, 0, 0}, true},
		{"bad element", kindOplog, []byte{7, 0, 0, 0, 33, 0, 0}, true},
		{"prelude", kindPrelude, []byte(`{"ServerVersion":"8.0.4"}`), false},
		{"missing version", kindPrelude, []byte(`{}`), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := fixture{t}.put(filepath.Join(t.TempDir(), "data"), tt.data)
			err := artifact.Verify(t.Context(), tt.kind, path)
			if (err != nil) != tt.wantErr {
				t.Errorf("Verify() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestVerify(t *testing.T) {
	Register()
	dir := t.TempDir()
	path := fixture{t}.put(filepath.Join(dir, "a.json"), []byte("{}\n"))
	if err := os.Symlink(path, filepath.Join(dir, "b.json")); err != nil {
		t.Fatal(err)
	}
	if err := artifact.Verify(t.Context(), kindDatabase, dir); err == nil {
		t.Error("accepted a symbolic link")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, kind := range []string{kindDatabase, kindArchive, kindOplog, kindPrelude} {
		t.Run(kind, func(t *testing.T) {
			err := artifact.Verify(ctx, kind, path)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Verify() error = %v, want cancellation", err)
			}
		})
	}
}
