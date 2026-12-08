// cspell:ignore pgconn pgdump PGDMP ustar

// Package pgdump is documented in pgdump.go.
package pgdump

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// program is the name of the program of the source.
const program = "pg_dump"

// systemDatabases are the databases that the source never dumps.
var systemDatabases = []string{"template0", "template1"}

// Marks of a complete dump: the line near the end of plain, the start of custom, and
// the first member of tar with the magic and the version of its POSIX ustar header.
var (
	plainMarker = []byte("-- PostgreSQL database dump complete\n")
	customHead  = []byte("PGDMP")
	ustarMagic  = []byte("ustar\x0000")
)

// tocName is the name of the first member of a dump in the format tar.
const tocName = "toc.dat"

// Offsets of the type and of the magic in a tar header and the size of the header block.
const (
	typeOffset  = 156
	magicOffset = 257
	blockSize   = 512
)

var (
	errNoTransport = errors.New("pg_dump: the runtime has no transport")
	errLocal       = errors.New("pg_dump: run_on: local is not supported yet")
	errShortTar    = errors.New("the stream is shorter than a tar header")
	errNotUstar    = errors.New("the first tar header is not ustar")
	errNoToc       = errors.New("the first tar member is not the regular file " + tocName)
	errNotReg      = errors.New("the type of the first tar header is not '0'")
)

// layout is what a format gives the artifact of a database.
type layout struct {
	form   dump.Form
	kind   string
	checks []dump.Option
}

// Forms of the artifacts of the formats; the cleanup knows all three, so a database
// that changes its format loses the artifact of the previous one.
var (
	plainForm  = dump.Form{Suffix: ".sql"}
	customForm = dump.Form{Suffix: ".dump"}
	tarForm    = dump.Form{Suffix: ".tar"}
)

// layoutOf returns the layout of the format and false for an unknown one.
func layoutOf(format string) (layout, bool) {
	switch format {
	case formatPlain:
		return layout{form: plainForm, kind: source.KindSQL,
			checks: []dump.Option{dump.WithTail(plainMarker)}}, true
	case formatCustom:
		return layout{form: customForm, kind: source.KindArchive,
			checks: []dump.Option{dump.WithHead(customHead)}}, true
	case formatTar:
		return layout{form: tarForm, kind: source.KindArchive,
			checks: []dump.Option{dump.WithCheck(formatTar, checkTar)}}, true
	}
	return layout{}, false
}

// Run dumps every selected database into dst/<name>.<suffix of the format>. The artifact
// of a database replaces the previous one only after pg_dump and the checks succeed; then
// the artifacts of the other formats of the database go away. A database that fails
// before the publication keeps its previous artifacts; one that fails in Commit after the
// rename (dump.ErrPublished) already has the new artifact in place of the previous one
// and still counts as failed. A failed database does not stop the others.
func (s *Source) Run(ctx context.Context, rt *source.Runtime, dst string) (
	*source.Report, error) {
	start := time.Now()
	if rt == nil || rt.Transport == nil {
		return nil, errNoTransport
	}
	if e := s.conn.Effective(); *e.RunOn == pgconn.RunOnLocal {
		return nil, errLocal
	}
	lay, ok := layoutOf(s.format)
	if !ok {
		return nil, fmt.Errorf("pg_dump: unknown format %q", s.format)
	}
	filter, err := dump.NewFilter(dump.Patterns{Key: keyInclude, Values: s.include},
		dump.Patterns{Key: keyExclude, Values: s.exclude}, systemDatabases...)
	if err != nil {
		return nil, err
	}
	log := rt.Logger()
	place, err := s.conn.Open(ctx, pgconn.WithTransport(rt.Transport),
		pgconn.WithSecrets(rt.Secrets), pgconn.WithLogger(log))
	if err != nil {
		return nil, err
	}
	// With run_on: target the place has no tunnel, and Close has nothing to fail.
	defer func() { _ = place.Close() }()
	databases, err := place.Client().Databases(ctx)
	if err != nil {
		return nil, err
	}
	work := func(ctx context.Context, database string) ([]source.Artifact, error) {
		return s.dumpDatabase(ctx, place, log, lay, dst, database)
	}
	report, err := dump.RunItems(ctx, dst, databases, work, dump.WithFilter(filter),
		dump.WithForms(plainForm, customForm, tarForm),
		dump.WithParallel(s.parallel), dump.WithLogger(log))
	if report != nil {
		report.Duration = time.Since(start)
	}
	return report, err
}

// argv returns the arguments of pg_dump: the options of mega-doub, then args. The custom
// format is not compressed, and -w keeps the program from waiting for a password.
func (s *Source) argv() []string {
	argv := []string{"--format=" + s.format}
	if s.format == formatCustom {
		argv = append(argv, "--compress=0")
	}
	argv = append(argv, "-w")
	return append(argv, s.args...)
}

// dumpDatabase runs pg_dump for the database into its artifact in dst. The stderr lines
// of the program go to the records postgres output with the field item. A failed write
// stops the program and comes first, then the error of the program as it is; either one
// aborts the artifact, and the next Create removes a part that Abort could not remove.
func (s *Source) dumpDatabase(ctx context.Context, place *pgconn.Place, log *slog.Logger,
	lay layout, dst, database string) ([]source.Artifact, error) {
	file, err := dump.Path(dst, database, lay.form)
	if err != nil {
		return nil, err
	}
	cmd, err := place.Command(ctx, program, pgconn.WithDatabase(database),
		pgconn.WithArgs(s.argv()...))
	if err != nil {
		return nil, err
	}
	w, err := dump.Create(file, append([]dump.Option{dump.WithKind(lay.kind)},
		lay.checks...)...)
	if err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &sink{w: w, cancel: cancel}
	stderr := &lineWriter{fn: func(line string) {
		log.Info("postgres output", "item", database, "program", program,
			"stream", "stderr", "line", line)
	}}
	cmd.Stdout, cmd.Stderr = out, stderr
	err = place.Transport().Run(runCtx, cmd)
	stderr.flush()
	if out.err != nil {
		err = out.err
	}
	if err != nil {
		_ = w.Abort()
		return nil, err
	}
	art, err := w.Commit(ctx)
	if err != nil {
		return nil, err
	}
	return []source.Artifact{art}, nil
}

// checkTar checks the first header of a dump in the format tar: a valid ustar header,
// checksum included, of the regular file toc.dat with the type byte '0'.
func checkTar(p dump.Probe) error {
	if len(p.Head) < blockSize {
		return errShortTar
	}
	block := p.Head[:blockSize]
	if !bytes.Equal(block[magicOffset:magicOffset+len(ustarMagic)], ustarMagic) {
		return errNotUstar
	}
	// archive/tar turns a NUL type into a regular file, so the byte is checked here.
	if block[typeOffset] != tar.TypeReg {
		return errNotReg
	}
	hdr, err := tar.NewReader(bytes.NewReader(block)).Next()
	if err != nil {
		return fmt.Errorf("read tar: %w", err)
	}
	if hdr.Name != tocName {
		return errNoToc
	}
	return nil
}

// sink is the stdout of the program: it passes the stream to w. The first failed write
// stops the run with cancel; the stream after it is dropped, so the program never waits
// for a write.
type sink struct {
	w      *dump.Writer
	cancel context.CancelFunc
	err    error // first failed write, read after the run
}

// Write passes p to w until it fails and never fails itself.
func (s *sink) Write(p []byte) (int, error) {
	if s.err != nil {
		return len(p), nil
	}
	if _, err := s.w.Write(p); err != nil {
		s.err = err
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
