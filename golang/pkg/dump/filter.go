// Package dump is documented in dump.go.
package dump

import (
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"slices"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// ReasonSystem is the reason of a skipped item that the source excludes always.
const ReasonSystem = "system item"

// Patterns are the regular expressions of Go in a field of the configuration of a source.
type Patterns struct {
	// Key is the key of the field, such as databases_include: the source sets it.
	Key    string
	Values []string
}

// CheckPatterns returns a problem with the path <key>[<index>] for every expression that
// does not compile. The message leaves the expression out.
func CheckPatterns(p Patterns) []config.Problem {
	var problems []config.Problem
	for i, expr := range p.Values {
		if _, err := compile(expr); err != nil {
			problems = append(problems, config.Problem{
				Path: fmt.Sprintf("%s[%d]", p.Key, i), Message: patternMessage(err)})
		}
	}
	return problems
}

// Filter selects the items of a source. An expression matches the whole name of an item.
type Filter struct {
	include, exclude       []*regexp.Regexp
	includeKey, excludeKey string
	always                 []string
}

// NewFilter compiles the expressions of include and exclude. always are the items that
// the source excludes always, such as its system databases.
func NewFilter(include, exclude Patterns, always ...string) (*Filter, error) {
	f := &Filter{includeKey: include.Key, excludeKey: exclude.Key,
		always: slices.Clone(always)}
	var err error
	if f.include, err = compileAll(include); err != nil {
		return nil, err
	}
	if f.exclude, err = compileAll(exclude); err != nil {
		return nil, err
	}
	return f, nil
}

// Select splits items into the selected ones and the skipped ones, both in the order of
// items. An item excluded always is skipped; with a non-empty include an item must match
// one of its expressions; a match of exclude skips the item. The reason of a skipped item
// names the field, not the expression.
func (f *Filter) Select(items []string) (
	selected []string, skipped []source.SkippedItem,
) {
	for _, item := range items {
		if reason := f.reason(item); reason != "" {
			skipped = append(skipped, source.SkippedItem{Name: item, Reason: reason})
		} else {
			selected = append(selected, item)
		}
	}
	return selected, skipped
}

// reason returns why the filter skips the item, empty for a selected item.
func (f *Filter) reason(item string) string {
	switch {
	case slices.Contains(f.always, item):
		return ReasonSystem
	case len(f.include) > 0 && !matchAny(f.include, item):
		return "not matched by " + f.includeKey
	case matchAny(f.exclude, item):
		return "matched by " + f.excludeKey
	}
	return ""
}

// matchAny tells whether one of the expressions matches the item.
func matchAny(exprs []*regexp.Regexp, item string) bool {
	return slices.ContainsFunc(exprs, func(re *regexp.Regexp) bool {
		return re.MatchString(item)
	})
}

// compileAll compiles the expressions of p; the error has the path of the wrong one.
func compileAll(p Patterns) ([]*regexp.Regexp, error) {
	exprs := make([]*regexp.Regexp, 0, len(p.Values))
	for i, expr := range p.Values {
		re, err := compile(expr)
		if err != nil {
			return nil, fmt.Errorf("%s[%d]: %s", p.Key, i, patternMessage(err))
		}
		exprs = append(exprs, re)
	}
	return exprs, nil
}

// compile compiles expr for a match of the whole name. The group takes the parsed
// expression, not its text: the text a)(b would close the group, and \Q would quote it.
func compile(expr string) (*regexp.Regexp, error) {
	re, err := syntax.Parse(expr, syntax.Perl)
	if err != nil {
		return nil, err
	}
	return regexp.Compile("^(?:" + re.String() + ")$")
}

// patternMessage returns the message of the error of compile without the expression,
// which the error text of regexp holds.
func patternMessage(err error) string {
	const msg = "must be a regular expression of Go"
	var serr *syntax.Error
	if errors.As(err, &serr) {
		return msg + ": " + string(serr.Code)
	}
	return msg
}
