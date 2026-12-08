// cspell:ignore dumpall pgconn pgdumpall unrestrict

// Package pgdumpall is documented in pgdumpall.go.
package pgdumpall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// Names of the program and of the artifact in the directory of the source.
const (
	program  = "pg_dumpall"
	fileName = "cluster.sql"
)

// marker is the line near the end of a complete dump. Since 15.14, 16.10 and 17.6 the
// line \unrestrict comes before it, so it lies in the kept tail of the stream, not
// always in its last line.
var marker = []byte("-- PostgreSQL database cluster dump complete\n")

var errNoTransport = errors.New("pg_dumpall: the runtime has no transport")

// Run dumps the cluster into dst/cluster.sql. It checks the version of the server
// first and, with run_on: local, that pg_dumpall is not older than the server. The
// artifact replaces the previous one only after the program and the check of the marker
// succeed. A failed close of the tunnel of run_on: local is a warning of the report
// after a successful dump and joins the error otherwise.
func (s *Source) Run(ctx context.Context, rt *source.Runtime, dst string) (
	report *source.Report, err error) {
	start := time.Now()
	if rt == nil || rt.Transport == nil {
		return nil, errNoTransport
	}
	log := rt.Logger()
	place, err := s.conn.Open(ctx, pgconn.WithTransport(rt.Transport),
		pgconn.WithLocalTransport(rt.LocalTransport), pgconn.WithSecrets(rt.Secrets),
		pgconn.WithLogger(log))
	if err != nil {
		return nil, err
	}
	defer func() {
		cerr := place.Close()
		switch {
		case cerr == nil:
		case err != nil:
			err = errors.Join(err, fmt.Errorf("close tunnel: %w", cerr))
		default:
			report.Warnings = append(report.Warnings, "close tunnel: "+cerr.Error())
		}
	}()
	if _, err = place.Client().Version(ctx); err != nil {
		return nil, err
	}
	if *s.conn.Effective().RunOn == pgconn.RunOnLocal {
		if err = place.CheckClientVersion(ctx, program); err != nil {
			return nil, err
		}
	}
	cmd, err := place.Command(ctx, program, pgconn.WithArgs(s.argv()...))
	if err != nil {
		return nil, err
	}
	w, err := dump.Create(filepath.Join(filepath.Clean(dst), fileName),
		dump.WithKind(source.KindSQL), dump.WithTail(marker))
	if err != nil {
		return nil, fmt.Errorf("create %s: %w", fileName, err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &sink{w: w, cancel: cancel}
	stderr := &lineWriter{fn: func(line string) {
		log.Info("postgres output", "program", program, "stream", "stderr", "line", line)
	}}
	cmd.Stdout, cmd.Stderr = out, stderr
	runErr := place.Transport().Run(runCtx, cmd)
	stderr.flush()
	switch {
	case out.err != nil:
		err = out.err
	case runErr != nil:
		err = runErr
	}
	if err != nil {
		if abortErr := w.Abort(); abortErr != nil {
			log.Warn("remove partial artifact", "artifact", w.Part(), "error", abortErr)
		}
		return nil, err
	}
	art, err := w.Commit(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", fileName, err)
	}
	return &source.Report{Artifacts: []source.Artifact{art}, Bytes: art.Bytes, Files: 1,
		Duration: time.Since(start)}, nil
}

// argv returns the arguments of pg_dumpall: -w, then args. The option -w keeps the
// program from waiting for a password on the terminal.
func (s *Source) argv() []string {
	return append([]string{"-w"}, s.args...)
}

// sink is the stdout of the program: it passes the stream to the artifact. The first
// failed write stops the run with cancel; the stream after it is dropped, so the
// program never waits for a write.
type sink struct {
	w      *dump.Writer
	cancel context.CancelFunc
	err    error // first failed write, read after the run
}

// Write passes p to the artifact until a write fails and never fails itself.
func (s *sink) Write(p []byte) (int, error) {
	if s.err != nil {
		return len(p), nil
	}
	if _, err := s.w.Write(p); err != nil {
		s.err = fmt.Errorf("%s: %w", fileName, err)
		s.cancel()
	}
	return len(p), nil
}

// jscpd:ignore-start

// lineWriter passes every non-empty line written to it to fn without its end; a line
// feed and a carriage return both end a line. It is the lineWriter of pkg/pgconn.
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

// jscpd:ignore-end
