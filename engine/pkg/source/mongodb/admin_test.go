// cspell:ignore mongoconn

package mongodb

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/dump"
)

// dbFilter returns the filter of the databases of include and exclude.
func dbFilter(t *testing.T, include, exclude []string) *dump.Filter {
	t.Helper()
	f, err := dump.NewFilter(dump.Patterns{Key: keyDatabasesInclude, Values: include},
		dump.Patterns{Key: keyDatabasesExclude, Values: exclude})
	if err != nil {
		t.Fatalf("dump.NewFilter() error = %v", err)
	}
	return f
}

func Test_withAdmin(t *testing.T) {
	type args struct {
		include   []string
		exclude   []string
		databases []string
	}
	tests := []struct {
		name       string
		args       args
		want       []string
		wantHidden bool
	}{
		{name: "listed", args: args{exclude: defaultDatabasesExclude,
			databases: []string{"admin", "app"}}, want: []string{"admin", "app"}},
		{name: "hidden", args: args{exclude: defaultDatabasesExclude,
			databases: []string{"app"}}, want: []string{"app", "admin"}, wantHidden: true},
		{name: "hidden by include", args: args{include: []string{"adm.*", "app"},
			databases: []string{"app"}}, want: []string{"app", "admin"}, wantHidden: true},
		{name: "excluded", args: args{exclude: []string{"local", "config", "admin"},
			databases: []string{"app"}}, want: []string{"app"}},
		{name: "not included", args: args{include: []string{"app"},
			databases: []string{"app"}}, want: []string{"app"}},
		{name: "no other database", args: args{exclude: defaultDatabasesExclude,
			databases: []string{"local", "config"}}, want: []string{"local", "config"}},
		{name: "only admin", args: args{include: []string{"admin"},
			databases: []string{"app"}}, want: []string{"app"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			databases := slices.Clone(tt.args.databases)
			got, ls := withAdmin(dbFilter(t, tt.args.include, tt.args.exclude),
				fakeLister{"admin": appList, "app": appList}, databases)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("withAdmin() = %q, want %q", got, tt.want)
			}
			if !slices.Equal(databases, tt.args.databases) {
				t.Errorf("withAdmin() changed the databases to %q", databases)
			}
			_, err := ls.Collections(context.Background(), adminDatabase)
			if hidden := errors.Is(err, errHiddenAdmin); hidden != tt.wantHidden {
				t.Errorf("list of admin error = %v, want errHiddenAdmin %t", err,
					tt.wantHidden)
			}
			if _, err := ls.Collections(context.Background(), "app"); err != nil {
				t.Errorf("list of app error = %v", err)
			}
		})
	}
}

func TestWithAdmin_plans(t *testing.T) {
	f := dbFilter(t, nil, defaultDatabasesExclude)
	databases, ls := withAdmin(f, fakeLister{"app": appList},
		[]string{"app", "local", "config"})
	selected, _ := f.Select(databases)
	items, plans, _ := planDatabases(context.Background(), ls,
		filter(t, nil, nil), selected)
	if want := []string{"app", "admin"}; !reflect.DeepEqual(items, want) {
		t.Errorf("planDatabases() items = %q, want %q", items, want)
	}
	if !errors.Is(plans["admin"].err, errHiddenAdmin) {
		t.Errorf("plan of admin = %#v, want errHiddenAdmin", plans["admin"])
	}
	if plans["app"].err != nil {
		t.Errorf("plan of app error = %v", plans["app"].err)
	}
}

func TestWithAdmin_planAlone(t *testing.T) {
	f := dbFilter(t, nil, defaultDatabasesExclude)
	databases, ls := withAdmin(f, fakeLister{"app": appList}, []string{"app"})
	selected, _ := f.Select(databases)
	items, plans, _ := planDatabases(context.Background(), ls,
		filter(t, nil, []string{".*"}), selected)
	if len(items) != 0 {
		t.Errorf("planDatabases() items = %q, want none", items)
	}
	if p, ok := plans[adminDatabase]; ok {
		t.Errorf("planDatabases() kept the plan of admin %#v", p)
	}
}
