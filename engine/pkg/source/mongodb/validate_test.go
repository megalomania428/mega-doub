// cspell:ignore oplog

package mongodb

import (
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
)

func TestConfig_Validate(t *testing.T) {
	tests := []struct {
		name string
		c    Config
		want []config.Problem
	}{
		{
			name: "defaults",
			c:    Config{SourceBase: base},
		},
		{
			name: "supported values",
			c: Config{SourceBase: base, DatabasesInclude: []string{"app_.*"},
				CollectionsExclude: []string{"tmp_.*"}, Format: ptr(formatBSON),
				Archive: ptr(false), Oplog: ptr(false), ParallelCollections: ptr(1),
				Timeout: ptr(config.Duration(1))},
		},
		{
			name: "json",
			c:    Config{SourceBase: base, Format: ptr(formatJSON)},
		},
		{
			name: "json with archive and oplog",
			c: Config{SourceBase: base, Format: ptr(formatJSON), Archive: ptr(true),
				Oplog: ptr(true), DatabasesExclude: []string{}},
			want: []config.Problem{
				{Path: "format", Message: "json does not support archive and oplog"},
			},
		},
		{
			name: "archive and oplog without a selection",
			c: Config{SourceBase: base, Archive: ptr(true), Oplog: ptr(true),
				DatabasesExclude: []string{}},
		},
		{
			name: "oplog with a selection",
			c: Config{SourceBase: base, Oplog: ptr(true), DatabasesInclude: []string{"a"},
				CollectionsExclude: []string{"b"}},
			want: []config.Problem{{Path: "oplog", Message: "true dumps the whole server " +
				"and allows no databases_include, collections_exclude"}},
		},
		{
			name: "wrong values",
			c: Config{SourceBase: base, Format: ptr("csv"), ParallelCollections: ptr(0),
				Timeout: ptr(config.Duration(0))},
			want: []config.Problem{
				{Path: "format", Message: msgFormat},
				{Path: "parallel_collections", Message: msgAtLeastOne},
				{Path: "timeout", Message: msgPositive},
			},
		},
		{
			name: "patterns of the four fields",
			c: Config{SourceBase: base, DatabasesInclude: []string{"("},
				DatabasesExclude: []string{"ok", "["}, CollectionsInclude: []string{"*"},
				CollectionsExclude: []string{")"}},
			want: []config.Problem{
				{Path: "databases_include[0]",
					Message: "must be a regular expression of Go: missing closing )"},
				{Path: "databases_exclude[1]",
					Message: "must be a regular expression of Go: missing closing ]"},
				{Path: "collections_include[0]",
					Message: "must be a regular expression of Go: missing argument to " +
						"repetition operator"},
				{Path: "collections_exclude[0]",
					Message: "must be a regular expression of Go: unexpected )"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.c.Validate()
			if len(got) == 0 && len(tt.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Validate() = %#v, want %#v", got, tt.want)
			}
		})
	}
}
