// cspell:ignore mongoconn oplog

package mongodb

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/source"
)

func TestToolSkips(t *testing.T) {
	tests := []struct {
		database, collection string
		want                 bool
	}{
		{"app", "items", false},
		{"app", "system.js", false},
		{"app", "system.views", true},
		{"app", "system.buckets.ts", true},
		{"app", "system.profile", true},
		{"app", "a$b", true},
		{"app", "local.oplog.$main", false},
		{"admin", "system.keys", true},
		{"admin", "system.users", false},
		{"admin", "system.version", false},
		{"config", "system.sessions", false},
		{"config", "a$b", false},
	}
	for _, tt := range tests {
		if got := toolSkips(tt.database, tt.collection); got != tt.want {
			t.Errorf("toolSkips(%q, %q) = %v, want %v", tt.database, tt.collection, got,
				tt.want)
		}
	}
}

// filter returns the filter of the collections of include and exclude.
func filter(t *testing.T, include, exclude []string) *dump.Filter {
	t.Helper()
	f, err := dump.NewFilter(dump.Patterns{Key: keyCollectionsInclude, Values: include},
		dump.Patterns{Key: keyCollectionsExclude, Values: exclude})
	if err != nil {
		t.Fatalf("dump.NewFilter() error = %v", err)
	}
	return f
}

// appList is a list of collections of the database app with every type.
var appList = []mongoconn.Collection{
	{Name: "items", Type: "collection"},
	{Name: "tmp_x", Type: "collection"},
	{Name: "recent", Type: typeView},
	{Name: "ts", Type: typeTimeseries},
	{Name: "system.buckets.ts", Type: "collection"},
	{Name: "system.views", Type: "collection"},
	{Name: "system.js", Type: "collection"},
}

func TestSelectCollections(t *testing.T) {
	tests := []struct {
		name        string
		include     []string
		exclude     []string
		want        plan
		wantSkipped []source.SkippedItem
		// accepts and rejects are names outside the list that selected of the plan
		// accepts and rejects.
		accepts, rejects []string
	}{
		{
			name: "all",
			want: plan{expected: map[string]string{"items": "collection",
				"tmp_x": "collection", "recent": typeView, "ts": typeTimeseries,
				"system.js": "collection"}},
			wantSkipped: []source.SkippedItem{},
			accepts:     []string{"new", "system.js"},
			rejects:     []string{"system.profile", "a$b"},
		},
		{
			name:    "exclude and include",
			include: []string{"items|tmp_.*|ts"},
			exclude: []string{"tmp_.*"},
			want: plan{excluded: []string{"tmp_x", "recent", "system.js"},
				expected: map[string]string{"items": "collection", "ts": typeTimeseries}},
			wantSkipped: []source.SkippedItem{
				{Name: "app.tmp_x", Reason: "matched by collections_exclude"},
				{Name: "app.recent", Reason: "not matched by collections_include"},
				{Name: "app.system.js", Reason: "not matched by collections_include"},
			},
			accepts: []string{"ts"},
			rejects: []string{"tmp_new", "items2", "system.buckets.ts"},
		},
		{
			name:    "nothing selected",
			exclude: []string{".*"},
			want: plan{excluded: []string{"items", "tmp_x", "recent", "ts", "system.js"},
				expected: map[string]string{}},
			wantSkipped: []source.SkippedItem{
				{Name: "app.items", Reason: "matched by collections_exclude"},
				{Name: "app.tmp_x", Reason: "matched by collections_exclude"},
				{Name: "app.recent", Reason: "matched by collections_exclude"},
				{Name: "app.ts", Reason: "matched by collections_exclude"},
				{Name: "app.system.js", Reason: "matched by collections_exclude"},
			},
			rejects: []string{"new"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, skipped := selectCollections(filter(t, tt.include, tt.exclude), "app",
				appList)
			if !reflect.DeepEqual(got.excluded, tt.want.excluded) ||
				!reflect.DeepEqual(got.expected, tt.want.expected) || got.err != nil {
				t.Errorf("selectCollections() plan = %#v, want %#v", got, tt.want)
			}
			for _, name := range tt.accepts {
				if !got.selected(name) {
					t.Errorf("selected(%q) = false, want true", name)
				}
			}
			for _, name := range tt.rejects {
				if got.selected(name) {
					t.Errorf("selected(%q) = true, want false", name)
				}
			}
			if !reflect.DeepEqual(skipped, tt.wantSkipped) {
				t.Errorf("selectCollections() skipped = %#v, want %#v", skipped,
					tt.wantSkipped)
			}
		})
	}
}

// fakeLister returns the lists of the databases or the error for a database without one.
type fakeLister map[string][]mongoconn.Collection

var errNoList = errors.New("no list")

func (f fakeLister) Collections(_ context.Context,
	database string) ([]mongoconn.Collection, error) {
	list, ok := f[database]
	if !ok {
		return nil, errNoList
	}
	return list, nil
}

func TestPlanDatabases(t *testing.T) {
	lister := fakeLister{
		"app":   appList,
		"empty": {},
		"tmp":   {{Name: "tmp_a", Type: "collection"}},
		"sys":   {{Name: "system.views", Type: "collection"}},
	}
	items, plans, skipped := planDatabases(context.Background(), lister,
		filter(t, nil, []string{"tmp_.*"}), []string{"app", "empty", "tmp", "sys", "gone"})
	if want := []string{"app", "gone"}; !reflect.DeepEqual(items, want) {
		t.Errorf("planDatabases() items = %v, want %v", items, want)
	}
	if !errors.Is(plans["gone"].err, errNoList) {
		t.Errorf("plan of gone = %#v, want the error of the list", plans["gone"])
	}
	if got := plans["app"].excluded; !reflect.DeepEqual(got, []string{"tmp_x"}) {
		t.Errorf("plan of app excludes %v, want [tmp_x]", got)
	}
	// The skipped databases keep their plans for the filter of the archive.
	if got := plans["tmp"].excluded; !reflect.DeepEqual(got, []string{"tmp_a"}) {
		t.Errorf("plan of tmp excludes %v, want [tmp_a]", got)
	}
	if _, ok := plans["empty"]; !ok {
		t.Error("planDatabases() dropped the plan of empty")
	}
	want := []source.SkippedItem{
		{Name: "app.tmp_x", Reason: "matched by collections_exclude"},
		{Name: "empty", Reason: reasonNoCollections},
		{Name: "tmp.tmp_a", Reason: "matched by collections_exclude"},
		{Name: "tmp", Reason: reasonNoCollections},
		{Name: "sys", Reason: reasonNoCollections},
	}
	if !reflect.DeepEqual(skipped, want) {
		t.Errorf("planDatabases() skipped = %#v, want %#v", skipped, want)
	}
}

func TestDropped(t *testing.T) {
	lister := fakeLister{"app": appList}
	ctx := context.Background()
	if err := dropped(ctx, fakeLister{}, "app", nil); err != nil {
		t.Errorf("dropped() of none error = %v", err)
	}
	if err := dropped(ctx, lister, "app", []string{"gone", "old"}); err != nil {
		t.Errorf("dropped() of collections that are gone error = %v", err)
	}
	err := dropped(ctx, lister, "app", []string{"gone", "items"})
	if err == nil || err.Error() != `collection "items" has no metadata file` {
		t.Errorf("dropped() of a listed collection error = %v", err)
	}
	if err := dropped(ctx, lister, "other", []string{"x"}); !errors.Is(err, errNoList) {
		t.Errorf("dropped() with a failed list error = %v, want %v", err, errNoList)
	}
}

func TestPlanDatabases_none(t *testing.T) {
	items, _, skipped := planDatabases(context.Background(), fakeLister{"empty": {}},
		filter(t, nil, nil), []string{"empty"})
	if len(items) != 0 {
		t.Errorf("planDatabases() items = %v, want none", items)
	}
	ctx := context.Background()
	_, err := dump.RunItems(ctx, t.TempDir(), items, nil)
	if !errors.Is(err, dump.ErrNoItems) {
		t.Errorf("RunItems() of no database error = %v, want %v", err, dump.ErrNoItems)
	}
	want := []source.SkippedItem{{Name: "empty", Reason: reasonNoCollections}}
	if !reflect.DeepEqual(skipped, want) {
		t.Errorf("planDatabases() skipped = %#v, want %#v", skipped, want)
	}
}
