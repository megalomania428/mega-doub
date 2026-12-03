// Package transport is documented in transport.go.
package transport

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// stderrLimit bounds the tail of stderr kept in ExitError, in bytes.
const stderrLimit = 2048

// ExitError is the error of a command that ran and exited with a non-zero status.
type ExitError struct {
	Path string   // program as given in Cmd.Path
	Args []string // arguments as given in Cmd.Args
	// Code is the exit status; -1 when a signal ended the program.
	Code int
	// Stderr is the tail of stderr, at most 2 KiB, cut at the start of a UTF-8 rune.
	Stderr string
}

// Error returns "<path> <args>: exit code <code>: <stderr>". The trailing CR and LF
// characters of the stderr tail are cut off, and a tail left empty drops the last part.
func (e *ExitError) Error() string {
	text := commandText(e.Path, e.Args) + ": exit code " + strconv.Itoa(e.Code)
	if tail := strings.TrimRight(e.Stderr, "\r\n"); tail != "" {
		text += ": " + tail
	}
	return text
}

// tailBuffer keeps the last stderrLimit bytes written to it.
type tailBuffer struct {
	buf []byte
	cut bool // older bytes were dropped
}

// Write keeps the end of p and never fails.
func (b *tailBuffer) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - stderrLimit; over > 0 {
		b.buf = b.buf[:copy(b.buf, b.buf[over:])]
		b.cut = true
	}
	return len(p), nil
}

// String returns the tail; after a cut it starts at the first complete UTF-8 rune.
func (b *tailBuffer) String() string {
	tail := b.buf
	if b.cut {
		for i := 0; i < utf8.UTFMax-1 && len(tail) > 0 && !utf8.RuneStart(tail[0]); i++ {
			tail = tail[1:]
		}
	}
	return string(tail)
}
