// cspell:ignore rsync usermap groupmap chown chmod rwx

// Package rsync is documented in rsync.go.
package rsync

import (
	"os"
	"strconv"
	"strings"
)

// processOwner returns the effective user and group of the process, a variable of the
// package for its tests.
var processOwner = func() (uid, gid int) {
	return os.Geteuid(), os.Getegid()
}

// ownerOptions are the long options of rsync that set the owner of the copy; rsync
// rejects --chown together with --usermap or --groupmap.
var ownerOptions = map[string]bool{"chown": true, "usermap": true, "groupmap": true}

// ownership returns the options after the args of a local target under sudo, so that
// the copy belongs to the user of mega-doub as on an ssh target. Root gets none: it
// reads any copy.
func ownership(args []string, uid, gid int) []string {
	if uid == 0 {
		return nil
	}
	// rsync adds this --chmod to those of the args.
	out := []string{"--chmod=Du+rwx,Fu+r"}
	if !setsOwner(args) {
		out = append(out, "--chown="+strconv.Itoa(uid)+":"+strconv.Itoa(gid))
	}
	return out
}

// setsOwner reports whether the args have --chown, --usermap or --groupmap with the
// value after = or in the next element; the value of another option is not an option.
func setsOwner(args []string) bool {
	for k := 0; k < len(args); k++ {
		_, takesNext, option := checkArg(args[k])
		if strings.HasPrefix(args[k], "--") && ownerOptions[option] {
			return true
		}
		if takesNext {
			k++
		}
	}
	return false
}
