// cspell:ignore nobackup

package rclonefilter

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/filter"
)

func TestWithFlags(t *testing.T) {
	saved := filter.Opt
	t.Cleanup(func() { filter.Opt = saved })
	filter.Opt.MinSize = 7
	type args struct {
		flags          map[string]string
		deleteExcluded bool
	}
	tests := []struct {
		name    string
		args    args
		want    filter.Options
		wantErr string
	}{
		{
			name: "no flags",
			args: args{},
			want: filter.Options{MinAge: fs.DurationOff, MaxAge: fs.DurationOff,
				MinSize: -1, MaxSize: -1},
		},
		{
			name: "all the filter flags",
			args: args{flags: map[string]string{
				"exclude_if_present": ".nobackup", "hash_filter": "1/3", "ignore_case": "true",
				"max_age": "2d", "max_size": "1M", "min_age": "1h", "min_size": "1Ki",
			}},
			want: filter.Options{
				ExcludeFile: []string{".nobackup"}, HashFilter: "1/3", IgnoreCase: true,
				MaxAge: fs.Duration(48 * time.Hour), MaxSize: 1 << 20,
				MinAge: fs.Duration(time.Hour), MinSize: 1 << 10,
			},
		},
		{
			name: "delete excluded stays",
			args: args{flags: map[string]string{"min_size": "1Ki"}, deleteExcluded: true},
			want: filter.Options{DeleteExcluded: true, MinAge: fs.DurationOff,
				MaxAge: fs.DurationOff, MinSize: 1 << 10, MaxSize: -1},
		},
		{
			name: "empty values of the rule options and of the filter options",
			args: args{flags: map[string]string{"include": "", "delete_excluded": "",
				"max_age": ""}},
			want: filter.Options{MinAge: fs.DurationOff, MaxAge: fs.DurationOff,
				MinSize: -1, MaxSize: -1},
		},
		{
			name:    "rule option",
			args:    args{flags: map[string]string{"include": "*.txt"}},
			wantErr: `rclone flag "include" is no filter option that the filter takes`,
		},
		{
			name:    "delete excluded flag",
			args:    args{flags: map[string]string{"delete_excluded": "false"}},
			wantErr: `rclone flag "delete_excluded" is no filter option that the filter takes`,
		},
		{
			name:    "option of the block main",
			args:    args{flags: map[string]string{"transfers": "8"}},
			wantErr: `rclone flag "transfers" is no filter option that the filter takes`,
		},
		{
			name:    "wrong value",
			args:    args{flags: map[string]string{"min_size": "big"}},
			wantErr: "min_size",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := New(SyntaxRclone, nil, WithFlags(tt.args.flags),
				WithDeleteExcluded(tt.args.deleteExcluded))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("New() error = %v, want %q in it", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			// The fields that the flags and WithDeleteExcluded set.
			gotOpt := filter.Options{
				DeleteExcluded: got.Opt.DeleteExcluded, ExcludeFile: got.Opt.ExcludeFile,
				HashFilter: got.Opt.HashFilter,
				IgnoreCase: got.Opt.IgnoreCase, MinAge: got.Opt.MinAge,
				MaxAge: got.Opt.MaxAge, MinSize: got.Opt.MinSize, MaxSize: got.Opt.MaxSize,
			}
			if !reflect.DeepEqual(gotOpt, tt.want) {
				t.Errorf("New().Opt = %+v, want %+v", gotOpt, tt.want)
			}
		})
	}
}

func TestWithFlags_tree(t *testing.T) {
	root := newTree(t)
	tests := []struct {
		name  string
		flags map[string]string
		// excluded are the files of treeFiles the filter does not take.
		excluded []string
	}{
		{
			name: "case of the pattern",
		},
		{
			name:     "ignore case",
			flags:    map[string]string{"ignore_case": "true"},
			excluded: []string{"docs/draft.tmp", "releases/notes.tmp", "z\ny.tmp"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := New(SyntaxRclone, []string{"- *.TMP"}, WithFlags(tt.flags))
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			files, _, err := walkTree(root, f)
			if err != nil {
				t.Fatalf("walk.Walk() error = %v", err)
			}
			want := slices.DeleteFunc(slices.Clone(treeFiles), func(name string) bool {
				return slices.Contains(tt.excluded, name)
			})
			if !slices.Equal(files, want) {
				t.Errorf("files = %q, want %q", files, want)
			}
		})
	}
}

func TestSplitFlags(t *testing.T) {
	tests := []struct {
		name       string
		flags      map[string]string
		wantMain   map[string]string
		wantFilter map[string]string
		wantErr    string
	}{
		{
			name:       "no flags",
			wantMain:   map[string]string{},
			wantFilter: map[string]string{},
		},
		{
			name: "both blocks",
			flags: map[string]string{"transfers": "8", "fast_list": "true",
				"min_size": "1Ki", "include": "*.txt"},
			wantMain:   map[string]string{"transfers": "8", "fast_list": "true"},
			wantFilter: map[string]string{"min_size": "1Ki", "include": "*.txt"},
		},
		{
			name: "empty values",
			flags: map[string]string{"no_such_flag": "", "rc_addr": "",
				"track_renames_strategy": "", "user_agent": "", "include": "",
				"max_age": "", "transfers": "8", "min_size": "1Ki"},
			wantMain:   map[string]string{"transfers": "8"},
			wantFilter: map[string]string{"min_size": "1Ki"},
		},
		{
			name:    "unknown name",
			flags:   map[string]string{"transfers": "8", "no_such_flag": "1"},
			wantErr: `unknown rclone flag "no_such_flag"`,
		},
		{
			name:    "option of another block",
			flags:   map[string]string{"log_file": "/var/log/rclone.log"},
			wantErr: `unknown rclone flag "log_file"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotMain, gotFilter, err := SplitFlags(tt.flags)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("SplitFlags() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("SplitFlags() error = %v", err)
			}
			if !reflect.DeepEqual(gotMain, tt.wantMain) {
				t.Errorf("SplitFlags() main = %v, want %v", gotMain, tt.wantMain)
			}
			if !reflect.DeepEqual(gotFilter, tt.wantFilter) {
				t.Errorf("SplitFlags() filter = %v, want %v", gotFilter, tt.wantFilter)
			}
		})
	}
}
