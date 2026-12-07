// Package transport is documented in transport.go.
package transport

import (
	"errors"
	"strings"
	"unicode"
)

// Errors of CheckUser. They never hold the name.
var (
	errUserEmpty = errors.New("user name is empty")
	errUserDash  = errors.New("user name starts with a dash")
	errUserSpace = errors.New("user name has a space")
	errUserColon = errors.New("user name has a colon")
	errUserNUL   = errors.New("user name has a NUL byte")
)

// CheckUser checks a user name for Cmd.User. The name must not be empty after the trim
// of the spaces, start with a dash or hold a space, a colon or a NUL byte; a space is
// any character for which unicode.IsSpace is true. The name is only checked, never
// trimmed. The error tells the first broken rule in this order and never holds the
// name.
func CheckUser(name string) error {
	switch {
	case strings.TrimSpace(name) == "":
		return errUserEmpty
	case strings.HasPrefix(name, "-"):
		return errUserDash
	case strings.ContainsFunc(name, unicode.IsSpace):
		return errUserSpace
	case strings.ContainsRune(name, ':'):
		return errUserColon
	case strings.ContainsRune(name, 0):
		return errUserNUL
	}
	return nil
}
