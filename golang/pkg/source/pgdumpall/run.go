// cspell:ignore dumpall pgconn pgdumpall pgsource unrestrict

// Package pgdumpall is documented in pgdumpall.go.
package pgdumpall

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/lines"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/source/pgsource"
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
	place, log, err := pgsource.Open(ctx, s.conn, rt, errNoTransport, pgsource.WithVersion(),
		pgsource.WithClientCheck(program))
	if err != nil {
		return nil, err
	}
	defer pgsource.Close(place, &report, &err)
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
	out := dump.NewSink(cancel, fileName, w)
	stderr := lines.NewWriter(pgconn.Output(log, slog.LevelInfo, program, "stderr"))
	cmd.Stdout, cmd.Stderr = out, stderr
	runErr := place.Transport().Run(runCtx, cmd)
	stderr.Flush()
	switch {
	case out.Err() != nil:
		err = out.Err()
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
