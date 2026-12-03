// Package transport is documented in transport.go.
package transport

import "strings"

// Quote escapes one argument for POSIX sh: the argument goes into single quotes, and each
// single quote inside it closes the quoting, comes escaped by a backslash and opens the
// quoting again. The empty string gives two single quotes.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// CommandLine builds a sh command line from the program and its arguments, each of them
// escaped by Quote.
func CommandLine(path string, args ...string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, Quote(path))
	for _, arg := range args {
		parts = append(parts, Quote(arg))
	}
	return strings.Join(parts, " ")
}
