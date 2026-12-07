package dump

import (
	"reflect"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/source"
)

func TestCheckPatterns(t *testing.T) {
	type args struct {
		p Patterns
	}
	tests := []struct {
		name string
		args args
		want []config.Problem
	}{
		{name: "empty list", args: args{p: Patterns{Key: "databases_include"}}},
		{name: "valid", args: args{p: Patterns{Key: "databases_include",
			Values: []string{"app_.*", "(?i)prod", `\Qa)b`}}}},
		{name: "invalid with the path of the field", args: args{p: Patterns{
			Key: "databases_exclude", Values: []string{"ok", "secret(", "a)(b"}}},
			want: []config.Problem{
				{Path: "databases_exclude[1]",
					Message: "must be a regular expression of Go: missing closing )"},
				{Path: "databases_exclude[2]",
					Message: "must be a regular expression of Go: unexpected )"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CheckPatterns(tt.args.p)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("CheckPatterns() = %v, want %v", got, tt.want)
			}
			for _, p := range got {
				if strings.Contains(p.Message, "secret") {
					t.Errorf("CheckPatterns() message %q holds the expression", p.Message)
				}
			}
		})
	}
}

func TestNewFilter(t *testing.T) {
	type args struct {
		include Patterns
		exclude Patterns
		always  []string
	}
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{name: "valid", args: args{include: Patterns{Key: "i", Values: []string{"a"}},
			exclude: Patterns{Key: "e", Values: []string{"b"}}, always: []string{"c"}}},
		{name: "invalid include", args: args{include: Patterns{Key: "i",
			Values: []string{"a", "["}}},
			wantErr: "i[1]: must be a regular expression of Go: missing closing ]"},
		{name: "invalid exclude", args: args{exclude: Patterns{Key: "e",
			Values: []string{"*"}}},
			wantErr: "e[0]: must be a regular expression of Go: missing argument to " +
				"repetition operator"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewFilter(tt.args.include, tt.args.exclude, tt.args.always...)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Errorf("NewFilter() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got == nil {
				t.Errorf("NewFilter() = %v, %v, want a filter", got, err)
			}
		})
	}
}

func TestFilter_Select(t *testing.T) {
	type args struct {
		items []string
	}
	items := []string{"app", "app_test", "template0", "postgres", "production"}
	include := Patterns{Key: "databases_include"}
	exclude := Patterns{Key: "databases_exclude"}
	notIncluded := "not matched by databases_include"
	excluded := "matched by databases_exclude"
	tests := []struct {
		name         string
		include      []string
		exclude      []string
		always       []string
		args         args
		wantSelected []string
		wantSkipped  []source.SkippedItem
	}{
		{name: "empty lists", args: args{items: items}, wantSelected: items},
		{name: "only include", include: []string{"app.*"}, args: args{items: items},
			wantSelected: []string{"app", "app_test"},
			wantSkipped: []source.SkippedItem{{Name: "template0", Reason: notIncluded},
				{Name: "postgres", Reason: notIncluded},
				{Name: "production", Reason: notIncluded}}},
		{name: "only exclude matches the whole name", exclude: []string{"prod", "app"},
			args: args{items: items}, wantSelected: []string{"app_test", "template0",
				"postgres", "production"},
			wantSkipped: []source.SkippedItem{{Name: "app", Reason: excluded}}},
		{name: "both", include: []string{"app.*", "postgres"},
			exclude: []string{".*_test"}, args: args{items: items},
			wantSelected: []string{"app", "postgres"},
			wantSkipped: []source.SkippedItem{{Name: "app_test", Reason: excluded},
				{Name: "template0", Reason: notIncluded},
				{Name: "production", Reason: notIncluded}}},
		{name: "quoted expression", include: []string{`\Qa.b`},
			args: args{items: []string{"a.b", "axb"}}, wantSelected: []string{"a.b"},
			wantSkipped: []source.SkippedItem{{Name: "axb", Reason: notIncluded}}},
		{name: "excluded always before include", include: []string{"template.*"},
			always: []string{"template0", "template1"}, args: args{items: items},
			wantSkipped: []source.SkippedItem{{Name: "app", Reason: notIncluded},
				{Name: "app_test", Reason: notIncluded},
				{Name: "template0", Reason: ReasonSystem},
				{Name: "postgres", Reason: notIncluded},
				{Name: "production", Reason: notIncluded}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			include.Values, exclude.Values = tt.include, tt.exclude
			f, err := NewFilter(include, exclude, tt.always...)
			if err != nil {
				t.Fatalf("NewFilter() error = %v", err)
			}
			gotSelected, gotSkipped := f.Select(tt.args.items)
			if !reflect.DeepEqual(gotSelected, tt.wantSelected) {
				t.Errorf("Filter.Select() gotSelected = %v, want %v", gotSelected,
					tt.wantSelected)
			}
			if !reflect.DeepEqual(gotSkipped, tt.wantSkipped) {
				t.Errorf("Filter.Select() gotSkipped = %v, want %v", gotSkipped,
					tt.wantSkipped)
			}
		})
	}
}
