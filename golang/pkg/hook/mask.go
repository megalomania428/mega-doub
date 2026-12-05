// cspell:ignore duplicacy

// Package hook is documented in hook.go.
package hook

import (
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/megalomania428/mega-doub/pkg/transport"
)

// maskedText replaces a hidden value.
const maskedText = "***"

// tailCut is the shortest tail of stderr that the transport may have cut: ExitError keeps
// at most 2 KiB of it and drops the bytes of a split UTF-8 rune at the start.
const tailCut = 2048 - (utf8.UTFMax - 1)

// maskText replaces every occurrence of a non-empty value of masks in s with ***.
// Occurrences that overlap give one ***, and adjacent ones give one *** each.
//
// The stars of a replacement never match a mask, as the masks of the bridge of the
// duplicacy log.
func maskText(s string, masks []string) string {
	return edges{}.mask(s, masks)
}

// maskTail is maskText for the tail of stderr in ExitError. A tail that may be cut can
// start inside a hidden value, so a start of it that is the end of a mask is hidden too.
//
// Such a tail may lose a few bytes that only look like the end of a mask.
func maskTail(s string, masks []string) string {
	head := 0
	if len(s) >= tailCut {
		for _, m := range masks {
			for n := min(len(m)-1, len(s)); n > head; n-- {
				if strings.HasPrefix(s, m[len(m)-n:]) {
					head = n
					break
				}
			}
		}
	}
	return edges{head: head}.mask(s, masks)
}

// maskEnd is maskText for a line cut at the read limit: a value that crosses the cut
// leaves its start at the end of the line, so an end of it that is the start of a mask
// is hidden too.
func maskEnd(s string, masks []string) string {
	tail := 0
	for _, m := range masks {
		for n := min(len(m)-1, len(s)); n > tail; n-- {
			if strings.HasSuffix(s, m[:n]) {
				tail = n
				break
			}
		}
	}
	return edges{tail: tail}.mask(s, masks)
}

// edges are the numbers of bytes at the start and at the end of a text that are hidden
// with the occurrences of the masks.
type edges struct {
	head int
	tail int
}

// mask is maskText that also hides the edges of s.
func (e edges) mask(s string, masks []string) string {
	// ends[i] is the end of the longest hidden part that starts at the byte i, 0 for none.
	var ends []int
	mark := func(start, end int) {
		if ends == nil {
			ends = make([]int, len(s))
		}
		ends[start] = max(ends[start], end)
	}
	if e.head > 0 {
		mark(0, e.head)
	}
	if e.tail > 0 {
		mark(len(s)-e.tail, len(s))
	}
	for _, m := range masks {
		if m == "" {
			continue
		}
		for i := 0; i+len(m) <= len(s); i++ {
			if strings.HasPrefix(s[i:], m) {
				mark(i, i+len(m))
			}
		}
	}
	if ends == nil {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		end := ends[i]
		if end == 0 {
			b.WriteByte(s[i])
			i++
			continue
		}
		// An occurrence that starts inside the current one extends it.
		for j := i + 1; j < end; j++ {
			end = max(end, ends[j])
		}
		b.WriteString(maskedText)
		i = end
	}
	return b.String()
}

// truncate cuts s to at most limit bytes without splitting a UTF-8 sequence.
func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// dropPartialRune removes an incomplete UTF-8 sequence from the end of s.
func dropPartialRune(s string) string {
	for n := 1; n < utf8.UTFMax && n <= len(s); n++ {
		if utf8.RuneStart(s[len(s)-n]) {
			if utf8.FullRuneInString(s[len(s)-n:]) {
				return s
			}
			return s[:len(s)-n]
		}
	}
	return s
}

// maskedError carries the masked text of an error. It keeps errors.Is for the cause, so
// the error of a context is still recognized, but does not give the cause to errors.As.
type maskedError struct {
	text string
	err  error
}

// Error implements error.
func (e *maskedError) Error() string {
	return e.text
}

// Is reports whether the cause matches target.
func (e *maskedError) Is(target error) bool {
	return errors.Is(e.err, target)
}

// maskError returns err with the masks applied, nil for nil.
//
// The transport returns its *transport.ExitError unwrapped, which becomes a copy with
// the masks applied to the path, the arguments and the tail of stderr (by maskTail).
// Other errors become *maskedError.
func maskError(err error, masks []string) error {
	if err == nil {
		return nil
	}
	exit, ok := err.(*transport.ExitError)
	if !ok {
		return &maskedError{text: maskText(err.Error(), masks), err: err}
	}
	args := make([]string, len(exit.Args))
	for i, arg := range exit.Args {
		args[i] = maskText(arg, masks)
	}
	return &transport.ExitError{Path: maskText(exit.Path, masks), Args: args,
		Code: exit.Code, Stderr: maskTail(exit.Stderr, masks)}
}
