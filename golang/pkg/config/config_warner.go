// Package config is documented in config.go.
package config

import (
	"maps"
	"slices"
)

// WholeWarner returns the warnings of a source type about the whole configuration c,
// such as those that compare the sources of different targets. The paths of the
// warnings are absolute.
type WholeWarner func(c *Config) []Problem

var wholeWarners = map[string]WholeWarner{}

// RegisterWholeWarner adds the warner of the whole configuration of one source type;
// Validate reports its warnings after those of the targets. A repeated type keeps the
// first warner.
func RegisterWholeWarner(sourceType string, w WholeWarner) {
	if _, ok := wholeWarners[sourceType]; ok {
		return
	}
	wholeWarners[sourceType] = w
}

// wholeWarnings adds the warnings of the warners of RegisterWholeWarner in the order of
// the source types at the positions of their paths.
func (v *validator) wholeWarnings() {
	for _, sourceType := range slices.Sorted(maps.Keys(wholeWarners)) {
		v.placedWarnings(v.l.placeProblems("", wholeWarners[sourceType](v.l.Config)))
	}
}
