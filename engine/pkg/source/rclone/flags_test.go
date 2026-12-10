// cspell:ignore bwlimit tpslimit

package rclone

import (
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
)

func TestFlagProblems(t *testing.T) {
	tests := []struct {
		name  string
		flags map[string]string
		want  []config.Problem
	}{
		{
			name: "allowed flags",
			flags: map[string]string{
				"transfers": "8", "fast_list": "true", "timeout": "5m",
				"bwlimit": "10M:1M", "tpslimit": "5", "tpslimit_burst": "3",
				"bwlimit_file": "1M", "client_cert": "/etc/mega-doub/client.pem",
				"client_key": "/etc/mega-doub/client.key", "ca_cert": "/etc/mega-doub/ca.pem",
				"min_size": "1Ki", "max_age": "7d", "ignore_case": "true",
			},
		},
		{
			name: "wrong values",
			flags: map[string]string{
				"transfers": "many", "fast_list": "yes", "timeout": "soon",
				"bwlimit": "fast", "max_age": "old",
			},
			want: []config.Problem{
				{Path: "flags.bwlimit", Message: msgFlagValue + "BwTimetable"},
				{Path: "flags.fast_list", Message: msgFlagValue + "bool"},
				{Path: "flags.max_age", Message: msgFlagValue + "Duration"},
				{Path: "flags.timeout", Message: msgFlagValue + "Duration"},
				{Path: "flags.transfers", Message: msgFlagValue + "int"},
			},
		},
		{
			name:  "empty values of known options",
			flags: map[string]string{"checkers": "", "bwlimit": "", "max_age": ""},
		},
		{
			name:  "empty values of forbidden and unknown names",
			flags: map[string]string{"dry_run": "", "no_such_flag": ""},
		},
		{
			name:  "unknown names",
			flags: map[string]string{"no_such_flag": "1", "log_file": "/tmp/x", "a.b": "1"},
			want: []config.Problem{
				{Path: `flags["a.b"]`, Message: msgUnknownFlag},
				{Path: "flags.log_file", Message: msgUnknownFlag},
				{Path: "flags.no_such_flag", Message: msgUnknownFlag},
			},
		},
		{
			name:  "prefixes",
			flags: map[string]string{"rc_addr": ":5572", "metadata_include": "x"},
			want: []config.Problem{
				{Path: "flags.metadata_include", Message: msgManaged},
				{Path: "flags.rc_addr", Message: msgManaged},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := flagProblems(tt.flags); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("flagProblems() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFlagProblems_forbidden(t *testing.T) {
	// The forbidden options of the plan of the part and of the answers of the user, by
	// name; filter_rule is no option of rclone, filter is. track_renames stays allowed.
	names := []string{
		"config", "cache_dir", "temp_dir", "partial_suffix", "inplace", "dry_run",
		"interactive", "delete_excluded", "delete_mode", "backup_dir", "suffix",
		"compare_dest", "copy_dest", "log_level", "stats_log_level", "use_json_log",
		"stats_unit", "stats_file_name_length", "stats_one_line", "stats_one_line_date",
		"stats_one_line_date_format", "progress", "progress_terminal_title",
		"max_stats_groups", "password_command", "ask_password", "dump", "rc",
		"filter_rule", "filter", "filter_from", "include", "include_from", "exclude",
		"exclude_from", "files_from", "files_from_raw", "files_from0", "metadata_filter",
		"metadata_filter_from", "metadata_exclude", "metadata_exclude_from",
		"metadata_include_from", "retries", "retries_sleep", "metadata_mapper",
		"name_transform", "links", "http_proxy", "client_pass", "ignore_errors",
		"track_renames_strategy", "no_check_certificate", "allow_https_downgrade",
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			got := flagProblems(map[string]string{name: "1"})
			want := []config.Problem{{Path: "flags." + name, Message: msgManaged}}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("flagProblems() = %v, want %v", got, want)
			}
		})
	}
}
