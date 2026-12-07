// cspell:ignore getopt

// Package dump is documented in dump.go.
package dump

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/megalomania428/mega-doub/pkg/config"
)

// Options are the tables of the options of a program in the style of getopt; the type of
// the source sets them for its program.
type Options struct {
	// ShortWithArg are the letters of the short options with an argument, ForbiddenShort
	// are the letters of the short options that the args must not hold.
	ShortWithArg, ForbiddenShort string

	// LongWithArg and ForbiddenLong are the names of the long options without the dashes.
	LongWithArg, ForbiddenLong []string
}

// CheckArgs checks the args of the operator by the tables in the order of the elements;
// a problem has the path <key>[<index>]. The value of an option with an argument, after
// = or in the next element, is not checked; an element that is neither an option nor a
// value is an operand.
//
// A long option is taken by its exact name first, as getopt_long takes it. A name out of
// the tables that is a proper prefix of a name in them is an abbreviation, which
// getopt_long would expand past the forbidden options. Other long options take no
// argument.
func CheckArgs(key string, args []string, opts Options) []config.Problem {
	var problems []config.Problem
	for k := 0; k < len(args); k++ {
		msg, takesNext := opts.checkArg(args[k])
		if msg == "" && takesNext && k == len(args)-1 {
			// Without the value the program takes the first option that mega-doub adds.
			msg = "must be followed by the value of the option"
		}
		if msg != "" {
			problems = append(problems, config.Problem{
				Path: fmt.Sprintf("%s[%d]", key, k), Message: msg})
		}
		if takesNext {
			k++
		}
	}
	return problems
}

// checkArg returns the problem of one element of the args, empty when there is none, and
// whether the element takes the next one as its value.
func (o Options) checkArg(arg string) (msg string, takesNext bool) {
	switch {
	case arg == "":
		return "must not be empty", false
	case arg == "--":
		return `"--" is not allowed`, false
	case strings.HasPrefix(arg, "--"):
		name, _, hasValue := strings.Cut(arg[2:], "=")
		if name == "" {
			return "option without a name", false
		}
		withArg := slices.Contains(o.LongWithArg, name)
		forbidden := slices.Contains(o.ForbiddenLong, name)
		switch {
		case forbidden:
			msg = "option --" + name + " is not allowed"
		case !withArg &&
			(prefixOf(o.LongWithArg, name) || prefixOf(o.ForbiddenLong, name)):
			msg = "option --" + name + " is an abbreviation of a long option"
			// getopt_long would take the next element as the value of the option.
			withArg = prefixOf(o.LongWithArg, name)
		}
		return msg, withArg && !hasValue
	case len(arg) > 1 && arg[0] == '-':
		group := arg[1:]
		for i, r := range group {
			if msg == "" && strings.ContainsRune(o.ForbiddenShort, r) {
				msg = "option -" + string(r) + " is not allowed"
			}
			if strings.ContainsRune(o.ShortWithArg, r) {
				// The rest of the group is the value, at the end the next element is.
				return msg, i+utf8.RuneLen(r) == len(group)
			}
		}
		return msg, false
	}
	return "must be an option or the value of an option", false
}

// prefixOf tells whether name is a proper prefix of one of the names.
func prefixOf(names []string, name string) bool {
	return name != "" && slices.ContainsFunc(names, func(n string) bool {
		return len(n) > len(name) && strings.HasPrefix(n, name)
	})
}
