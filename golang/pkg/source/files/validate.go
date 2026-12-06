// cspell:ignore rsync

// Package files is documented in files.go.
package files

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/rsync"
)

// reactions are the values of exit_codes.
var reactions = []string{string(rsync.ReactionOK), string(rsync.ReactionWarn),
	string(rsync.ReactionError)}

// msgEmpty is the problem of an empty value.
const msgEmpty = "must not be empty"

// Validate checks the fields of the source in the order of the schema, one problem per
// path.
func (c Config) Validate() []config.Problem {
	var problems []config.Problem
	problems = append(problems, validatePaths(c.Paths)...)
	problems = append(problems, validateArgs(c.Args)...)
	if c.Rsync != nil && *c.Rsync == "" {
		problems = append(problems, config.Problem{Path: "rsync", Message: msgEmpty})
	}
	if c.RsyncPath != nil && *c.RsyncPath == "" {
		problems = append(problems, config.Problem{Path: "rsync_path", Message: msgEmpty})
	}
	return append(problems, validateExitCodes(c.ExitCodes)...)
}

// ValidateTarget checks the rule that needs the settings of the target: rsync goes
// through OpenSSH, which has no password of mega-doub.
func (c Config) ValidateTarget(target *config.TargetSettings) []config.Problem {
	if target.Transport != "ssh" || slices.Contains(target.Auth, "agent") ||
		slices.Contains(target.Auth, "key") {
		return nil
	}
	return []config.Problem{{Message: "files over ssh needs auth agent or key"}}
}

// validatePaths checks the list and its elements.
func validatePaths(paths []string) []config.Problem {
	if len(paths) == 0 {
		return []config.Problem{{Path: "paths", Message: msgEmpty}}
	}
	var problems []config.Problem
	for k, p := range paths {
		var msg string
		switch {
		case p == "":
			msg = msgEmpty
		case !strings.HasPrefix(p, "/"):
			msg = "must start with /"
		case strings.ContainsRune(p, 0):
			msg = "must not contain NUL"
		default:
			continue
		}
		problems = append(problems,
			config.Problem{Path: fmt.Sprintf("paths[%d]", k), Message: msg})
	}
	return problems
}

// validateArgs checks the elements of args with rsync.CheckArgs.
func validateArgs(args []string) []config.Problem {
	var problems []config.Problem
	for _, p := range rsync.CheckArgs(args) {
		problems = append(problems,
			config.Problem{Path: fmt.Sprintf("args[%d]", p.Index), Message: p.Message})
	}
	return problems
}

// validateExitCodes checks the keys and the values of exit_codes in the order of the
// keys.
func validateExitCodes(codes map[int]string) []config.Problem {
	var problems []config.Problem
	for _, code := range slices.Sorted(maps.Keys(codes)) {
		var msg string
		switch {
		case code < 1 || code > 255:
			msg = "exit code must be from 1 to 255"
		case !slices.Contains(reactions, codes[code]):
			msg = "must be one of " + strings.Join(reactions, ", ")
		default:
			continue
		}
		problems = append(problems,
			config.Problem{Path: "exit_codes." + strconv.Itoa(code), Message: msg})
	}
	return problems
}
