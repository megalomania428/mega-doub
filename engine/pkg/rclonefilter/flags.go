// cspell:ignore configmap configstruct

// Package rclonefilter is documented in rclonefilter.go.
package rclonefilter

import (
	"fmt"
	"maps"
	"slices"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/configstruct"
	"github.com/rclone/rclone/fs/filter"
)

// filterFlags are the options of the block filter that WithFlags takes. The others set
// the rules or delete_excluded, which come from the arguments of New.
var filterFlags = []string{"exclude_if_present", "hash_filter", "ignore_case", "max_age",
	"max_size", "min_age", "min_size"}

// WithFlags sets the options of the block filter of rclone by name over the defaults of
// the filter. An empty value is not set; New fails for any other name that is no filter
// option and for a value rclone cannot parse.
func WithFlags(flags map[string]string) Option {
	return func(o *options) { o.flags = maps.Clone(flags) }
}

// SplitFlags divides the global options of rclone by name into those of the block main
// and of the block filter. A key with an empty value is not set and goes into neither
// map; a name of neither block is an error.
func SplitFlags(flags map[string]string) (map[string]string, map[string]string, error) {
	main, filtering := map[string]string{}, map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(flags)) {
		if flags[name] == "" {
			continue
		}
		switch {
		case filter.OptionsInfo.Get(name) != nil:
			filtering[name] = flags[name]
		case fs.ConfigOptionsInfo.Get(name) != nil:
			main[name] = flags[name]
		default:
			return nil, nil, fmt.Errorf("unknown rclone flag %q", name)
		}
	}
	return main, filtering, nil
}

// apply sets the flags and delete_excluded of the options o on the options of the filter.
func (o options) apply(opts *filter.Options) error {
	set := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(o.flags)) {
		if o.flags[name] == "" {
			continue
		}
		if !slices.Contains(filterFlags, name) {
			return fmt.Errorf("rclone flag %q is no filter option that the filter takes", name)
		}
		set[name] = o.flags[name]
	}
	if err := configstruct.Set(configmap.Simple(set), opts); err != nil {
		return err
	}
	opts.DeleteExcluded = o.deleteExcluded
	return nil
}
