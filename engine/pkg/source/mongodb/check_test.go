// cspell:ignore esvca GNHAMI mongodump oplog

package mongodb

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestFileStem(t *testing.T) {
	long := strings.Repeat("L", 245)
	tests := []struct {
		name, collection, want string
	}{
		{name: "plain", collection: "items", want: "items"},
		{name: "dots", collection: "a..b", want: "a..b"},
		{name: "escaped", collection: "sp ace/x%", want: "sp+ace%2Fx%25"},
		{name: "unicode", collection: "x\u00e9", want: "x%C3%A9"},
		// The name and the stem of the files of mongodump 100.20.1 on the stand.
		{name: "long", collection: long,
			want: strings.Repeat("L", 208) + "%24nliVp_jp-esvca7mszX1aGNHAMI"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fileStem(tt.collection); got != tt.want {
				t.Errorf("fileStem(%q) = %q, want %q", tt.collection, got, tt.want)
			}
		})
	}
}

// putFiles writes the files of the map into dir.
func putFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// names returns the sorted names of the entries of dir.
func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	slices.Sort(out)
	return out
}

// meta returns the text of a file *.metadata.json of the collection and the type.
func meta(collection, typ string) string {
	return `{"indexes":[],"collectionName":"` + collection + `","type":"` + typ + `"}`
}

func TestFlatten(t *testing.T) {
	part := t.TempDir()
	out := filepath.Join(part, "run")
	putFiles(t, part, map[string]string{"run/app/items.bson": "x",
		"run/app/items.metadata.json": "{}", "run/app/prelude.json": "{}"})
	if err := flatten(part, out, "app"); err != nil {
		t.Fatalf("flatten() error = %v", err)
	}
	want := []string{"items.bson", "items.metadata.json", "prelude.json"}
	if got := names(t, part); !reflect.DeepEqual(got, want) {
		t.Errorf("entries after flatten() = %v, want %v", got, want)
	}
	empty := t.TempDir()
	if err := flatten(empty, filepath.Join(empty, "run"), "app"); err != nil {
		t.Errorf("flatten() of an empty part error = %v", err)
	}
	empty = t.TempDir()
	if err := os.Mkdir(filepath.Join(empty, "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := flatten(empty, filepath.Join(empty, "run"), "app"); err != nil {
		t.Errorf("flatten() of an empty out error = %v", err)
	}
	if got := names(t, empty); len(got) != 0 {
		t.Errorf("entries after flatten() of an empty out = %v, want none", got)
	}
	for _, files := range []map[string]string{{"run/other/x.bson": "x"},
		{"earlier/app/x.bson": "x"}, {"run/app/x.bson": "x", "earlier/app/y.bson": ""},
		{"run/app/x.bson": "x", "run/stray": "x"}} {
		part := t.TempDir()
		putFiles(t, part, files)
		if err := flatten(part, filepath.Join(part, "run"), "app"); !errors.Is(err,
			errNoDump) {
			t.Errorf("flatten() of %v error = %v, want %v", files, err, errNoDump)
		}
	}
}

func TestCheck(t *testing.T) {
	good := map[string]string{
		"items.bson": "data", "items.metadata.json": meta("items", "collection"),
		"empty.bson": "", "empty.metadata.json": meta("empty", "collection"),
		"recent.metadata.json":   meta("recent", "view"),
		"ts.metadata.json":       meta("ts", "timeseries"),
		"system.buckets.ts.bson": "data",
		"prelude.json":           `{"ServerVersion":"8.0.4"}`,
	}
	expected := map[string]string{"items": "collection", "empty": "collection",
		"recent": typeView, "ts": typeTimeseries}
	// later selects the collections whose names begin with later.
	later := func(name string) bool { return strings.HasPrefix(name, "later") }
	t.Run("complete", func(t *testing.T) {
		dir := t.TempDir()
		putFiles(t, dir, good)
		res, err := check(dir, expected, later)
		if err != nil || len(res.extras) != 0 || len(res.missing) != 0 ||
			res.files != int64(len(good)) {
			t.Errorf("check() = %+v, %v, want nothing else, %d files", res, err,
				len(good))
		}
	})
	t.Run("time series of 8.3", func(t *testing.T) {
		dir := t.TempDir()
		putFiles(t, dir, map[string]string{"ts.bson": "data",
			"ts.metadata.json": meta("ts", "timeseries")})
		if _, err := check(dir, map[string]string{"ts": typeTimeseries},
			later); err != nil {
			t.Errorf("check() error = %v", err)
		}
	})
	t.Run("extras are removed", func(t *testing.T) {
		dir := t.TempDir()
		putFiles(t, dir, good)
		putFiles(t, dir, map[string]string{"new.bson": "x",
			"new.metadata.json":       meta("new", "collection"),
			"nts.metadata.json":       meta("nts", "timeseries"),
			"system.buckets.nts.bson": "x", "nv.metadata.json": meta("nv", "view")})
		kept := map[string]string{"later_c.bson": "x",
			"later_c.metadata.json": meta("later_c", "collection")}
		putFiles(t, dir, kept)
		res, err := check(dir, expected, later)
		if err != nil {
			t.Fatalf("check() error = %v", err)
		}
		if want := []string{"new", "nts", "nv"}; !reflect.DeepEqual(res.extras, want) {
			t.Errorf("check() extras = %v, want %v", res.extras, want)
		}
		if res.files != int64(len(good)+len(kept)) {
			t.Errorf("check() files = %d, want %d", res.files, len(good)+len(kept))
		}
		var want []string
		for name := range good {
			want = append(want, name)
		}
		for name := range kept {
			want = append(want, name)
		}
		slices.Sort(want)
		if got := names(t, dir); !reflect.DeepEqual(got, want) {
			t.Errorf("entries after check() = %v, want %v", got, want)
		}
	})
	t.Run("orphans are removed", func(t *testing.T) {
		dir := t.TempDir()
		putFiles(t, dir, good)
		putFiles(t, dir, map[string]string{"gone.bson": "x", "recent.bson": ""})
		res, err := check(dir, expected, later)
		if err != nil {
			t.Fatalf("check() error = %v", err)
		}
		if want := []string{"gone.bson", "recent.bson"}; !reflect.DeepEqual(res.orphans,
			want) {
			t.Errorf("check() orphans = %v, want %v", res.orphans, want)
		}
		if res.files != int64(len(good)) {
			t.Errorf("check() files = %d, want %d", res.files, len(good))
		}
	})
	t.Run("directory", func(t *testing.T) {
		dir := t.TempDir()
		putFiles(t, dir, good)
		putFiles(t, dir, map[string]string{"earlier/app/x.bson": ""})
		if _, err := check(dir, expected, later); !errors.Is(err, errNoDump) {
			t.Errorf("check() error = %v, want %v", err, errNoDump)
		}
	})
	t.Run("missing", func(t *testing.T) {
		dir := t.TempDir()
		putFiles(t, dir, good)
		for _, name := range []string{"items.metadata.json", "items.bson",
			"recent.metadata.json"} {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		res, err := check(dir, expected, later)
		if err != nil {
			t.Fatalf("check() error = %v", err)
		}
		if want := []string{"items", "recent"}; !reflect.DeepEqual(res.missing, want) {
			t.Errorf("check() missing = %v, want %v", res.missing, want)
		}
	})
	failures := []struct {
		name   string
		change map[string]string
		remove string
		want   string
	}{
		{name: "no data", remove: "items.bson", want: `collection "items" has no data file`},
		{name: "no buckets", remove: "system.buckets.ts.bson",
			want: `collection "ts" has no data file`},
		{name: "not JSON", change: map[string]string{"empty.metadata.json": "{"},
			want: "empty.metadata.json is not valid JSON"},
		{name: "no name", change: map[string]string{"empty.metadata.json": "{}"},
			want: "empty.metadata.json has no collectionName"},
		{name: "repeated", change: map[string]string{"x.metadata.json": meta("items", "")},
			want: `repeats the collection "items"`},
	}
	for _, tt := range failures {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			putFiles(t, dir, good)
			putFiles(t, dir, tt.change)
			if tt.remove != "" {
				if err := os.Remove(filepath.Join(dir, tt.remove)); err != nil {
					t.Fatal(err)
				}
			}
			_, err := check(dir, expected, later)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("check() error = %v, want one with %q", err, tt.want)
			}
		})
	}
}

// failLstat makes lstat return the error of fail for a path, when it returns one, until
// the end of the test.
func failLstat(t *testing.T, fail func(path string) error) {
	t.Helper()
	original := lstat
	lstat = func(path string) (os.FileInfo, error) {
		if err := fail(path); err != nil {
			return nil, err
		}
		return original(path)
	}
	t.Cleanup(func() { lstat = original })
}

func TestCheck_lstatFails(t *testing.T) {
	errFS := errors.New("input/output error")
	files := map[string]string{"items.bson": "data",
		"items.metadata.json": meta("items", "collection"),
		"new.bson":            "x", "new.metadata.json": meta("new", "collection"),
		"prelude.json": "{}"}
	expected := map[string]string{"items": "collection"}
	for _, name := range []string{"items.bson", "new.bson"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			putFiles(t, dir, files)
			before := names(t, dir)
			failLstat(t, func(path string) error {
				if filepath.Base(path) == name {
					return errFS
				}
				return nil
			})
			_, err := check(dir, expected, func(string) bool { return false })
			if !errors.Is(err, errFS) {
				t.Errorf("check() error = %v, want %v", err, errFS)
			}
			if got := names(t, dir); !reflect.DeepEqual(got, before) {
				t.Errorf("entries after check() = %v, want %v", got, before)
			}
		})
	}
}

func TestCheck_lstatFailsOnce(t *testing.T) {
	errFS := errors.New("input/output error")
	dir := t.TempDir()
	files := map[string]string{"items.bson": "data",
		"items.metadata.json": meta("items", "collection"),
		"ts.metadata.json":    meta("ts", "timeseries"),
		"ts.bson":             "data", "system.buckets.ts.bson": "data",
		"prelude.json": "{}"}
	putFiles(t, dir, files)
	// The first look at every data file succeeds and any later one fails.
	seen := map[string]bool{}
	failLstat(t, func(path string) error {
		if filepath.Ext(path) != ".bson" {
			return nil
		}
		if seen[path] {
			return errFS
		}
		seen[path] = true
		return nil
	})
	res, err := check(dir, map[string]string{"items": "collection",
		"ts": typeTimeseries}, func(string) bool { return false })
	if err != nil {
		t.Fatalf("check() error = %v", err)
	}
	if len(res.orphans) != 0 {
		t.Errorf("check() orphans = %v, want none: a data file was taken for an orphan",
			res.orphans)
	}
	want := make([]string, 0, len(files))
	for name := range files {
		want = append(want, name)
	}
	slices.Sort(want)
	if got := names(t, dir); !reflect.DeepEqual(got, want) {
		t.Errorf("entries after check() = %v, want %v", got, want)
	}
}
