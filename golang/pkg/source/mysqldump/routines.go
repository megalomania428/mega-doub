// cspell:ignore mysqlconn mysqldump

// Package mysqldump is documented in mysqldump.go.
package mysqldump

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

// Options of the programs that dump the objects which they leave out without an error
// when the account may not see them.
const (
	routinesName = "routines"
	triggersName = "triggers"
)

// objectCheck returns the check that the account sees every routine and trigger of a
// database, as the program is silent about the others. A failed query of the grants fails
// every database. The objects turned off by args are not checked.
//
// own are the arguments of the program that make it log in as the checked user.
func (s *Source) objectCheck(ctx context.Context,
	place *mysqlconn.Place) (check func(database string) error, own []string) {
	opts := optionsOf(s.program)
	routines, triggers := !routinesOff(s.args, opts), !triggersOff(s.args, opts)
	if !routines && !triggers {
		return func(string) error { return nil }, nil
	}
	access, accessErr := place.RoutineAccess(ctx)
	if user := access.User(); user != "" {
		own = []string{"--user=" + user}
	}
	return func(database string) error {
		if accessErr != nil {
			return accessErr
		}
		var missing []string
		if routines {
			missing = appendMissing(missing, access.Check(database), routinesName)
		}
		if triggers {
			missing = appendMissing(missing, access.CheckTriggers(database), triggersName)
		}
		if len(missing) == 0 {
			return nil
		}
		return errors.New(strings.Join(missing, "; "))
	}, own
}

// appendMissing appends the text of err, unless it is nil, with the way to leave the
// objects of the option out on purpose.
func appendMissing(missing []string, err error, option string) []string {
	if err == nil {
		return missing
	}
	return append(missing, err.Error()+", or leave the "+option+" out with --skip-"+option+
		" in args")
}

// routinesOff is optionOff for the routines, which have the short option R too.
func routinesOff(args []string, opts dump.Options) bool {
	return optionOff(args, opts, routinesName, "R")
}

// triggersOff is optionOff for the triggers, which have no short option.
func triggersOff(args []string, opts dump.Options) bool {
	return optionOff(args, opts, triggersName, "")
}

// optionOff tells whether args turn the option off by --skip-, --disable- or a value 0,
// off or false and no later element may turn it on again. The check of the privileges
// stays on with any other form. A form in the place of the value of an option turns
// nothing off.
func optionOff(args []string, opts dump.Options, option, short string) bool {
	forms := []string{"--skip-" + option, "--disable-" + option, "--" + option + "=0",
		"--" + option + "=off", "--" + option + "=false"}
	off := false
	for i, arg := range args {
		if !namesOption(arg, opts, option, short) {
			continue
		}
		// The args before a value end with an option without its value, a problem.
		value := len(dump.CheckArgs("args", args[:i], opts)) > 0
		off = !value && slices.Contains(forms, arg)
	}
	return off
}

// namesOption tells whether the element may be the option: a long one whose last word is
// the option or its beginning, as MariaDB takes abbreviations, or a group of short ones
// with short, empty for none, before the value of one of them.
func namesOption(arg string, opts dump.Options, option, short string) bool {
	if long, ok := strings.CutPrefix(arg, "--"); ok {
		name, _, _ := strings.Cut(strings.ToLower(long), "=")
		word := name[strings.LastIndexAny(name, "-_.")+1:]
		return word != "" && strings.HasPrefix(option, word)
	}
	group, ok := strings.CutPrefix(arg, "-")
	if !ok || short == "" {
		return false
	}
	for _, r := range group {
		if strings.ContainsRune(short, r) {
			return true
		}
		if strings.ContainsRune(opts.ShortWithArg, r) {
			break
		}
	}
	return false
}
