// cspell:ignore configstruct rclonex

// Package rclone is documented in rclone.go.
package rclone

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configstruct"

	"github.com/megalomania428/mega-doub/engine/pkg/rclonex"
	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/config"
)

// The problems of flags.
const (
	msgUnknownFlag = "unknown rclone flag"
	msgFlagValue   = "invalid value for type "
)

// msgManaged is the problem of a forbidden flag.
var msgManaged = "is managed by " + project.Name

// forbiddenFlags are the global options that mega-doub manages or that change the
// destination or the output, reveal secrets, run a program or read the terminal. Some
// are no options of main and filter.
var forbiddenFlags = []string{
	// The files and the operation of mega-doub.
	"config", "cache_dir", "temp_dir", "partial_suffix", "inplace", "dry_run",
	"interactive", "delete_excluded", "delete_mode", "backup_dir", "suffix",
	"compare_dest", "copy_dest", "links", "ignore_errors", "track_renames_strategy",
	// The log, the statistics and the progress.
	"log_level", "stats_log_level", "use_json_log", "stats_unit",
	"stats_file_name_length", "stats_one_line", "stats_one_line_date",
	"stats_one_line_date_format", "progress", "progress_terminal_title",
	"max_stats_groups",
	// The secrets, the terminal and the remote control.
	"password_command", "ask_password", "dump", "rc", "client_pass", "http_proxy",
	"no_check_certificate", "allow_https_downgrade",
	// The rules of the filter, which come from filters; filter_rule is the name in the
	// plan, filter is the option of rclone.
	"filter_rule", "filter", "filter_from", "include", "include_from", "exclude",
	"exclude_from", "files_from", "files_from_raw", "files_from0",
	// The retries of the whole operation, which mega-doub repeats by global.retry.
	"retries", "retries_sleep",
	// The external programs.
	"metadata_mapper", "name_transform",
}

// forbiddenPrefixes are the prefixes of the forbidden global options.
var forbiddenPrefixes = []string{"rc_", "metadata_"}

// errUnknownFlag is the error of parseFlag for a name that is no global option.
var errUnknownFlag = errors.New(msgUnknownFlag)

// flagProblems checks the names and the values of flags in the order of the names, one
// problem per key, without the values. An empty value of any name is not set: it is no
// problem, and SplitFlags and the filter skip it.
func flagProblems(flags map[string]string) []config.Problem {
	var problems []config.Problem
	for _, name := range slices.Sorted(maps.Keys(flags)) {
		if flags[name] == "" {
			continue
		}
		msg := ""
		if forbiddenFlag(name) {
			msg = msgManaged
		} else if _, err := parseFlag(name, flags[name]); errors.Is(err, errUnknownFlag) {
			msg = msgUnknownFlag
		} else if err != nil {
			msg = msgFlagValue + rclonex.GlobalOptions()[name].Type
		}
		if msg != "" {
			problems = append(problems, config.Problem{Path: joinKey("flags", name),
				Message: msg})
		}
	}
	return problems
}

// forbiddenFlag reports whether the global option name is forbidden in flags.
func forbiddenFlag(name string) bool {
	if slices.Contains(forbiddenFlags, name) {
		return true
	}
	for _, prefix := range forbiddenPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// parseFlag parses the value s of the global option name of the blocks main and filter as
// configstruct parses the options of rclone, a list from comma separated values. The
// error of a value quotes it.
func parseFlag(name, s string) (any, error) {
	described, ok := rclonex.GlobalOptions()[name]
	if !ok {
		return nil, errUnknownFlag
	}
	info, ok := fs.OptionsRegistry[described.Block]
	if !ok {
		return nil, errUnknownFlag
	}
	opt := info.Options.Get(name)
	if opt == nil {
		return nil, errUnknownFlag
	}
	return configstruct.StringToInterface(opt.Default, s)
}
