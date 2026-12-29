// cspell:ignore mysqlconn mysqldump

// Package mysqldump is documented in mysqldump.go.
package mysqldump

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

// routinesName is the option of the programs that dumps the routines.
const routinesName = "routines"

// routinesOffArgs are the forms of the args that leave the routines out on purpose. The
// check of the privileges stays on with any other form.
var routinesOffArgs = []string{"--skip-routines", "--disable-routines", "--routines=0",
	"--routines=off", "--routines=false"}

// routineCheck returns the check that the account sees every routine of a database, as
// the program is silent about the others. A failed query of the grants fails every
// database. With the routines turned off by args it checks nothing.
//
// own are the arguments of the program that make it log in as the checked user.
func (s *Source) routineCheck(ctx context.Context,
	place *mysqlconn.Place) (check func(database string) error, own []string) {
	if routinesOff(s.args, optionsOf(s.program)) {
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
		if err := access.Check(database); err != nil {
			return fmt.Errorf("%w, or leave the routines out with --skip-routines in args",
				err)
		}
		return nil
	}, own
}

// routinesOff tells whether args turn the routines off by one of routinesOffArgs and no
// later element may turn them on again. A form in the place of the value of an option
// turns nothing off.
func routinesOff(args []string, opts dump.Options) bool {
	off := false
	for i, arg := range args {
		if !namesRoutines(arg, opts) {
			continue
		}
		// The args before a value end with an option without its value, a problem.
		value := len(dump.CheckArgs("args", args[:i], opts)) > 0
		off = !value && slices.Contains(routinesOffArgs, arg)
	}
	return off
}

// namesRoutines tells whether the element may be an option about the routines: a long one
// whose last word is routines or its beginning, as MariaDB takes abbreviations, or a
// group of short ones with R before the value of one of them.
func namesRoutines(arg string, opts dump.Options) bool {
	if long, ok := strings.CutPrefix(arg, "--"); ok {
		name, _, _ := strings.Cut(strings.ToLower(long), "=")
		word := name[strings.LastIndexAny(name, "-_.")+1:]
		return word != "" && strings.HasPrefix(routinesName, word)
	}
	group, ok := strings.CutPrefix(arg, "-")
	if !ok {
		return false
	}
	for _, r := range group {
		if r == 'R' {
			return true
		}
		if strings.ContainsRune(opts.ShortWithArg, r) {
			break
		}
	}
	return false
}
