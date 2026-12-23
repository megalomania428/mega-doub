// cspell:ignore mdb oplog

package mongodb

import (
	"context"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/source"
)

func TestEffective_oplog(t *testing.T) {
	s := effective(Config{SourceBase: base, Oplog: ptr(true)})
	if s.DatabasesExclude == nil || len(s.DatabasesExclude) != 0 {
		t.Fatalf("databases_exclude with oplog = %#v, want an empty list",
			s.DatabasesExclude)
	}
	// The shown configuration loads back without a problem.
	back := Config{SourceBase: base, DatabasesInclude: s.DatabasesInclude,
		DatabasesExclude: s.DatabasesExclude, CollectionsInclude: s.CollectionsInclude,
		CollectionsExclude: s.CollectionsExclude, Oplog: ptr(s.Oplog)}
	if problems := back.Validate(); len(problems) != 0 {
		t.Errorf("Validate() of the shown configuration = %v, want none", problems)
	}
	explicit := effective(Config{SourceBase: base, Oplog: ptr(true),
		DatabasesExclude: []string{"x"}})
	if want := []string{"x"}; !slices.Equal(explicit.DatabasesExclude, want) {
		t.Errorf("explicit databases_exclude = %q, want %q", explicit.DatabasesExclude,
			want)
	}
}

func TestWholeSkips(t *testing.T) {
	tests := []struct {
		database, collection string
		want                 bool
	}{
		{"config", "chunks", false},
		{"config", "system.sessions", true},
		{"config", "transactions", true},
		{"admin", "system.users", false},
		{"admin", "system.keys", true},
		{"app", "system.views", true},
		{"app", "items", false},
	}
	for _, tt := range tests {
		if got := wholeSkips(tt.database, tt.collection); got != tt.want {
			t.Errorf("wholeSkips(%q, %q) = %v, want %v", tt.database, tt.collection, got,
				tt.want)
		}
	}
}

func TestWholeDatabases(t *testing.T) {
	dumped, skipped := wholeDatabases([]string{"app", "local", "__mdb_internal_x",
		"admin"})
	if want := []string{"app", "admin"}; !slices.Equal(dumped, want) {
		t.Errorf("dumped = %q, want %q", dumped, want)
	}
	want := []source.SkippedItem{{Name: "local", Reason: reasonWhole},
		{Name: "__mdb_internal_x", Reason: reasonWhole}}
	if !reflect.DeepEqual(skipped, want) {
		t.Errorf("skipped = %#v, want %#v", skipped, want)
	}
}

func TestPlanWhole(t *testing.T) {
	lister := fakeLister{
		"app": {{Name: "items", Type: "collection"}},
		"config": {{Name: "chunks", Type: "collection"},
			{Name: "custom", Type: "collection"}},
	}
	selection := []source.SkippedItem{{Name: "db", Reason: "matched by databases_exclude"}}
	items, plans, skipped := planWhole(context.Background(), lister, filter(t, nil, nil),
		[]string{"app", "config", "local"}, selection)
	if want := []string{"app", "config"}; !slices.Equal(items, want) {
		t.Errorf("planWhole() items = %q, want %q", items, want)
	}
	if got := slices.Sorted(maps.Keys(plans["config"].expected)); !slices.Equal(got,
		[]string{"chunks"}) {
		t.Errorf("expected of config = %q, want [chunks]", got)
	}
	if plans["config"].selected("custom") || !plans["config"].selected("chunks") {
		t.Error("the selection of config keeps custom or drops chunks")
	}
	want := []source.SkippedItem{selection[0], {Name: "local", Reason: reasonWhole},
		{Name: "config.custom", Reason: reasonWhole}}
	if !reflect.DeepEqual(skipped, want) {
		t.Errorf("planWhole() skipped = %#v, want %#v", skipped, want)
	}
	// A database with only the collections that mongodump skips there is skipped.
	items, plans, skipped = planWhole(context.Background(),
		fakeLister{"config": {{Name: "custom", Type: "collection"}}}, filter(t, nil, nil),
		[]string{"config"}, nil)
	want = []source.SkippedItem{{Name: "config.custom", Reason: reasonWhole},
		{Name: "config", Reason: reasonNoCollections}}
	if len(items) != 0 || !reflect.DeepEqual(skipped, want) {
		t.Errorf("planWhole() of config.custom = %q, %#v, want none, %#v", items, skipped,
			want)
	}
	// Its plan stays for the collections that appear during the dump.
	if _, ok := plans["config"]; !ok {
		t.Error("planWhole() of config.custom dropped the plan of config")
	}
}

func TestRemoveTrees(t *testing.T) {
	dst := t.TempDir()
	for _, dir := range []string{"app", "%5Fx", "_own", ".hidden", "app.part", "bad%zz"} {
		if err := os.Mkdir(filepath.Join(dst, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dst, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("app.part", filepath.Join(dst, "link")); err != nil {
		t.Fatal(err)
	}
	rec := &records{}
	report := &source.Report{}
	removeTrees(slog.New(rec), report, dst)
	want := []string{".hidden", "_own", "app.part", "bad%zz", "file", "link"}
	if got := entryNames(t, dst); !slices.Equal(got, want) {
		t.Errorf("entries after removeTrees() = %q, want %q", got, want)
	}
	if len(report.Warnings) != 0 || !rec.has("source item removed") {
		t.Errorf("warnings = %q, removed record = %v, want none and a record",
			report.Warnings, rec.has("source item removed"))
	}
}

func TestRemoveFiles(t *testing.T) {
	dst := t.TempDir()
	if err := os.WriteFile(filepath.Join(dst, archiveFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dst, oplogFile), 0o700); err != nil {
		t.Fatal(err)
	}
	rec := &records{}
	report := &source.Report{}
	removeFiles(slog.New(rec), report, dst, archiveFile, oplogFile, preludeFile)
	if got, want := entryNames(t, dst), []string{oplogFile}; !slices.Equal(got, want) {
		t.Errorf("entries after removeFiles() = %q, want %q", got, want)
	}
	if len(report.Warnings) != 0 || !rec.has("source item removed") {
		t.Errorf("warnings = %q, removed record = %v, want none and a record",
			report.Warnings, rec.has("source item removed"))
	}
}

// entryNames returns the sorted names of the entries of dir.
func entryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	return names
}
