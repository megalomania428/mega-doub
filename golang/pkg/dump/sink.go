// Package dump is documented in dump.go.
package dump

import (
	"context"
	"fmt"
	"io"
)

// Sink is the stdout of a program that passes its stream to writers, such as an
// artifact of Create and a pipe. The first failed write stops the run with cancel; the
// stream after it is dropped, so the program never waits for a write. Err returns that
// write after the run.
type Sink struct {
	name   string
	ws     []io.Writer
	cancel context.CancelFunc
	err    error // first failed write, read after the run
}

// NewSink returns the sink that passes the stream to ws in their order; cancel stops the
// run. A non-empty name prefixes the error of a failed write as "<name>: <error>".
func NewSink(cancel context.CancelFunc, name string, ws ...io.Writer) *Sink {
	return &Sink{name: name, ws: ws, cancel: cancel}
}

// Write passes p to the writers until one fails and never fails itself.
func (s *Sink) Write(p []byte) (int, error) {
	if s.err != nil {
		return len(p), nil
	}
	for _, w := range s.ws {
		if _, err := w.Write(p); err != nil {
			s.err = err
			if s.name != "" {
				s.err = fmt.Errorf("%s: %w", s.name, err)
			}
			s.cancel()
			break
		}
	}
	return len(p), nil
}

// Err returns the first failed write, nil while no write failed.
func (s *Sink) Err() error {
	return s.err
}
