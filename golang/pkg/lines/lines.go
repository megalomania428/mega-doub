// Package lines splits the output of a program into lines for its records.
package lines

import (
	"bytes"
	"sync"
)

// Writer passes every non-empty line written to it to fn without its end. Both a line
// feed and a carriage return end a line: with progress a program redraws one line with
// carriage returns, so \r\n is one end and the empty line between is not passed. Write
// and Flush may run in different goroutines, such as a transport that still writes and
// a caller that flushes after a timeout; fn runs under the lock of the writer.
type Writer struct {
	fn  func(line string)
	mu  sync.Mutex
	buf []byte
}

// NewWriter returns the writer that passes the lines to fn.
func NewWriter(fn func(line string)) *Writer {
	return &Writer{fn: fn}
}

// Write passes the complete lines of p, the rest waits for the next write or Flush.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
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

// Flush passes the rest without a line end as the last line.
func (w *Writer) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.fn(string(w.buf))
		w.buf = nil
	}
}
