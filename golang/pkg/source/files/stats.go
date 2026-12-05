// cspell:ignore rsync

// Package files is documented in files.go.
package files

import (
	"bytes"
	"strconv"
	"strings"
)

// The lines of rsync --stats --no-human-readable that the source takes.
const (
	prefixFiles            = "Number of files: "
	prefixTransferredFiles = "Number of regular files transferred: "
	prefixBytes            = "Total file size: "
	prefixTransferredBytes = "Total transferred file size: "
)

// The bits of stats.seen, one per line.
const (
	seenFiles = 1 << iota
	seenTransferredFiles
	seenBytes
	seenTransferredBytes
	seenAll = seenFiles | seenTransferredFiles | seenBytes | seenTransferredBytes
)

// stats is the statistics of one rsync run.
type stats struct {
	// files is the number of regular files, the reg field of Number of files.
	files            int64
	transferredFiles int64
	bytes            int64
	transferredBytes int64
	seen             int
}

// parse takes the value of a statistics line and reports whether the line is one. A
// number with separators, the output without --no-human-readable, is not taken.
func (s *stats) parse(line string) bool {
	switch {
	case strings.HasPrefix(line, prefixFiles):
		return s.parseFiles(strings.TrimPrefix(line, prefixFiles))
	case strings.HasPrefix(line, prefixTransferredFiles):
		return s.take(&s.transferredFiles, strings.TrimPrefix(line, prefixTransferredFiles))
	case strings.HasPrefix(line, prefixBytes):
		return s.take(&s.bytes, bytesValue(strings.TrimPrefix(line, prefixBytes)))
	case strings.HasPrefix(line, prefixTransferredBytes):
		return s.take(&s.transferredBytes,
			bytesValue(strings.TrimPrefix(line, prefixTransferredBytes)))
	}
	return false
}

// parseFiles takes the line "N (reg: R, dir: D, …)": the kinds in parentheses are the
// present ones only, so the number of regular files is 0 without reg.
func (s *stats) parseFiles(rest string) bool {
	total, kinds, _ := strings.Cut(rest, " ")
	if _, err := strconv.ParseInt(total, 10, 64); err != nil {
		return false
	}
	var reg int64
	if _, after, ok := strings.Cut(kinds, "reg: "); ok {
		digits, _, _ := strings.Cut(strings.TrimRight(after, ")"), ",")
		n, err := strconv.ParseInt(digits, 10, 64)
		if err != nil {
			return false
		}
		reg = n
	}
	s.files = reg
	s.seen |= seenFiles
	return true
}

// take stores the number text into field, one of the fields of the statistics lines,
// and marks the line as seen.
func (s *stats) take(field *int64, text string) bool {
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return false
	}
	*field = n
	switch field {
	case &s.transferredFiles:
		s.seen |= seenTransferredFiles
	case &s.bytes:
		s.seen |= seenBytes
	case &s.transferredBytes:
		s.seen |= seenTransferredBytes
	}
	return true
}

// bytesValue returns the number of a size line without its unit.
func bytesValue(text string) string {
	return strings.TrimSuffix(text, " bytes")
}

// complete reports whether every statistics line was taken.
func (s *stats) complete() bool {
	return s.seen == seenAll
}

// lineWriter passes every non-empty line written to it to fn without its end. Both a
// line feed and a carriage return end a line: with --progress rsync redraws one line
// with carriage returns, so \r\n is one end and the empty line between is not passed.
type lineWriter struct {
	fn  func(line string)
	buf []byte
}

// Write passes the complete lines of p, the rest waits for the next write or flush.
func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexAny(w.buf, "\r\n")
		if i < 0 {
			break
		}
		if i > 0 {
			w.fn(string(w.buf[:i]))
		}
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

// flush passes the rest without a line end as the last line.
func (w *lineWriter) flush() {
	if len(w.buf) > 0 {
		w.fn(string(w.buf))
		w.buf = nil
	}
}
