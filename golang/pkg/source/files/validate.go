// cspell:ignore rsync dparam msgs2stderr contimeout dest dparam groupmap iconv outbuf
// cspell:ignore sockopts usermap chown bwlimit

// Package files is documented in files.go.
package files

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/config"
)

// The reactions to a non-zero exit code of rsync, the values of exit_codes.
const (
	reactionOK    = "ok"
	reactionWarn  = "warn"
	reactionError = "error"
)

var reactions = []string{reactionOK, reactionWarn, reactionError}

// shortWithArg are the short options of rsync 3.5.0 that take an argument: the rest of
// the group, or the next element at the end of the group.
const shortWithArg = "BefMT@"

// forbiddenShort are the short options that mega-doub manages or that break the
// collection.
const forbiddenShort = "eMRnThqV"

// longWithArg are the long options of rsync 3.5.0 that take an argument, after = or as
// the next element. Besides rsync --help the binary takes the hidden names --log-format,
// --time-limit, --config and --dparam.
var longWithArg = map[string]bool{
	"address": true, "backup-dir": true, "block-size": true, "bwlimit": true,
	"cc": true, "checksum-choice": true, "checksum-seed": true, "chmod": true,
	"chown": true, "compare-dest": true, "compress-choice": true,
	"compress-level": true, "compress-threads": true, "config": true,
	"confine-root": true, "contimeout": true, "copy-as": true, "copy-dest": true,
	"debug": true, "dparam": true, "early-input": true, "exclude": true,
	"exclude-from": true, "files-from": true, "filter": true, "groupmap": true,
	"iconv": true, "include": true, "include-from": true, "info": true,
	"link-dest": true, "log-file": true, "log-file-format": true, "log-format": true,
	"max-alloc": true, "max-delete": true, "max-size": true, "min-size": true,
	"modify-window": true, "only-write-batch": true, "out-format": true,
	"outbuf": true, "partial-dir": true, "password-file": true, "port": true,
	"protocol": true, "read-batch": true, "remote-option": true, "rsh": true,
	"rsync-path": true, "skip-compress": true, "sockopts": true, "stderr": true,
	"stop-after": true, "stop-at": true, "suffix": true, "temp-dir": true,
	"time-limit": true, "timeout": true, "usermap": true, "write-batch": true,
	"zc": true, "zl": true, "zt": true,
}

// forbiddenLong are the long options that mega-doub manages or that break the
// collection, with the old names rsync still takes; rsync takes no abbreviations.
var forbiddenLong = map[string]bool{
	"rsh": true, "rsync-path": true, "server": true, "sender": true,
	"remote-option": true, "daemon": true, "config": true, "dparam": true,
	"relative": true, "no-relative": true, "no-R": true, "files-from": true,
	"list-only": true, "dry-run": true, "remove-source-files": true,
	"remove-sent-files": true, "write-batch": true, "only-write-batch": true,
	"read-batch": true, "partial-dir": true, "temp-dir": true, "inplace": true,
	"append": true, "append-verify": true, "delay-updates": true, "stats": true,
	"info": true, "human-readable": true, "no-human-readable": true, "no-h": true,
	"quiet": true, "stderr": true, "msgs2stderr": true, "help": true, "version": true,
	"detach": true, "no-detach": true, "write-devices": true,
}

// msgEmpty is the problem of an empty value.
const msgEmpty = "must not be empty"

// msgDebugHelp is the problem of the word help in the value of --debug: rsync prints
// the help of the flags and exits with 0 without the copy.
const msgDebugHelp = "help is not allowed in the value of --debug"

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

// validateArgs checks the elements of args. The value of an option with an argument is
// not checked, except for the words that break the copy; an element that is neither an
// option nor such a value is an operand.
func validateArgs(args []string) []config.Problem {
	var problems []config.Problem
	for k := 0; k < len(args); k++ {
		msg, takesNext, option := checkArg(args[k])
		if msg == "" && takesNext && k == len(args)-1 {
			// Without the value rsync takes the first option mega-doub adds after args.
			msg = "must be followed by the value of the option"
		}
		if msg != "" {
			problems = append(problems,
				config.Problem{Path: fmt.Sprintf("args[%d]", k), Message: msg})
		}
		if takesNext {
			k++
			if k < len(args) {
				if msg = checkValue(option, args[k]); msg != "" {
					problems = append(problems,
						config.Problem{Path: fmt.Sprintf("args[%d]", k), Message: msg})
				}
			}
		}
	}
	return problems
}

// checkArg returns the problem of one element of args, empty when there is none, whether
// the element takes the next one as its value, and the long name of the option that has
// the value, empty without one. An unknown long option takes no argument. The value
// inside the element is checked here, the next element by checkValue.
func checkArg(arg string) (msg string, takesNext bool, option string) {
	switch {
	case arg == "":
		return msgEmpty, false, ""
	case arg == "--":
		return `"--" is not allowed`, false, ""
	case strings.HasPrefix(arg, "--"):
		name, value, hasValue := strings.Cut(arg[2:], "=")
		if forbiddenLong[name] {
			msg = "option --" + name + " is not allowed"
		} else if hasValue {
			msg = checkValue(name, value)
		}
		return msg, longWithArg[name] && !hasValue, name
	case len(arg) > 1 && arg[0] == '-':
		group := arg[1:]
		for i, r := range group {
			if msg == "" && strings.ContainsRune(forbiddenShort, r) {
				msg = "option -" + string(r) + " is not allowed"
			}
			if strings.ContainsRune(shortWithArg, r) {
				// The rest of the group is the value, at the end the next element is.
				if r == 'f' {
					option = "filter"
				}
				if msg == "" && i < len(group)-1 {
					msg = checkValue(option, group[i+1:])
				}
				return msg, i == len(group)-1, option
			}
		}
		return msg, false, ""
	}
	return "must be an option or the value of an option", false, ""
}

// checkValue returns the problem of the value of an option: the word help of --debug,
// and a rule that clears the filters, which would remove the exclusions of mega-doub
// that stand before the args.
func checkValue(option, value string) string {
	switch {
	case option == "debug" && hasHelpWord(value):
		return msgDebugHelp
	case clearsFilters(option, value):
		return fmt.Sprintf("filter rule %q is not allowed: it clears the exclusions of "+
			"mega-doub", value)
	}
	return ""
}

// clearsFilters reports whether rsync 3.5.0 takes the value of the option as the rule
// that clears the list of filters: ! or clear, in --filter also with a comma after it,
// as is, as a space around the rule or any other modifier makes rsync fail. The old
// syntax of --exclude and --include has only the plain !.
func clearsFilters(option, value string) bool {
	switch option {
	case "filter":
		return slices.Contains([]string{"!", "!,", "clear", "clear,"}, value)
	case "exclude", "include":
		return value == "!"
	}
	return false
}

// hasHelpWord reports whether a value of --debug has the word help in any case among
// its words separated by commas; a word may end with the digits of a level.
func hasHelpWord(value string) bool {
	for word := range strings.SplitSeq(value, ",") {
		if strings.EqualFold(strings.TrimRight(word, "0123456789"), "help") {
			return true
		}
	}
	return false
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
