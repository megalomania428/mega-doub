// cspell:ignore dumpall pgconn pgdump PGDMP tablespaces ustar

// Package pgdump is documented in pgdump.go.
package pgdump

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
	"github.com/megalomania428/mega-doub/pkg/unpack"
)

// Names of the programs of the source.
const (
	program        = "pg_dump"
	globalsProgram = "pg_dumpall"
)

// Names of the item of the roles and the tablespaces of the cluster and of its file in
// the directory of the source: the leading underscore is never the start of a file name
// of a database, and the cleanup of the databases leaves such names alone.
const (
	globalsItem = "_globals"
	globalsFile = globalsItem + ".sql"
)

// systemDatabases are the databases that the source never dumps.
var systemDatabases = []string{"template0", "template1"}

// Marks of a complete dump: the line near the end of plain, the start of custom, the
// first member of tar with the magic and the version of its POSIX ustar header, and the
// line near the end of the output of pg_dumpall, which may be followed by \unrestrict.
var (
	plainMarker   = []byte("-- PostgreSQL database dump complete\n")
	customHead    = []byte("PGDMP")
	ustarMagic    = []byte("ustar\x0000")
	globalsMarker = []byte("-- PostgreSQL database cluster dump complete\n")
)

// tocName is the name of the first member of a dump in the format tar and of the file
// that pg_restore reads first in the unpacked directory.
const tocName = "toc.dat"

// Offsets of the type and of the magic in a tar header and the size of the header block.
const (
	typeOffset  = 156
	magicOffset = 257
	blockSize   = 512
)

var (
	errNoTransport = errors.New("pg_dump: the runtime has no transport")
	errUnpack      = errors.New("pg_dump: unpack is allowed only with format tar")
	errShortTar    = errors.New("the stream is shorter than a tar header")
	errNotUstar    = errors.New("the first tar header is not ustar")
	errNoToc       = errors.New("the first tar member is not the regular file " + tocName)
	errNotReg      = errors.New("the type of the first tar header is not '0'")
	errTocNotReg   = errors.New(tocName + " is not a regular file")
)

// layout is what a format gives the artifact of a database.
type layout struct {
	form   dump.Form
	kind   string
	checks []dump.Option
}

// Forms of the artifacts of the formats and of the unpacked tar; the cleanup knows all
// four, so a database that changes its format or unpack loses the artifact of the
// previous one. The suffix .dir keeps the directory of a database apart from the files
// of the others: no other suffix ends with it.
var (
	plainForm  = dump.Form{Suffix: ".sql"}
	customForm = dump.Form{Suffix: ".dump"}
	tarForm    = dump.Form{Suffix: ".tar"}
	dirForm    = dump.Form{Suffix: ".dir", Dir: true}
)

// layoutOf returns the layout of the format, of the unpacked tar with unpacked, and
// false for an unknown format.
func layoutOf(format string, unpacked bool) (layout, bool) {
	switch format {
	case formatPlain:
		return layout{form: plainForm, kind: source.KindSQL,
			checks: []dump.Option{dump.WithTail(plainMarker)}}, true
	case formatCustom:
		return layout{form: customForm, kind: source.KindArchive,
			checks: []dump.Option{dump.WithHead(customHead)}}, true
	case formatTar:
		if unpacked {
			checks := []dump.Option{dump.WithDir(), dump.WithCheck(tocName, checkToc)}
			return layout{form: dirForm, kind: source.KindTree, checks: checks}, true
		}
		return layout{form: tarForm, kind: source.KindArchive,
			checks: []dump.Option{dump.WithCheck(formatTar, checkTar)}}, true
	}
	return layout{}, false
}

// jscpd:ignore-start

// Run dumps the roles and the tablespaces of the cluster into dst/_globals.sql, unless
// globals is off, and then every selected database into dst/<name>.<suffix of the
// format> or, with unpack, into the directory dst/<name>.dir. With run_on: local it
// first checks that pg_dump is not older than the server.
//
// An artifact replaces the previous one only after its program and its checks succeed;
// then the artifacts of the other forms of the database go away. A database that fails
// before the publication keeps its previous artifacts; one that fails in Commit after
// the rename (dump.ErrPublished) already has the new artifact in place of the previous
// one and still counts as failed. A failed database or a failed _globals does not stop
// the others; the error of _globals comes first in the error of the source.
//
// Report.Files counts the file artifacts and the regular files of the directories. A
// failed close of the tunnel of run_on: local is a warning of the report after a
// successful run and joins the error otherwise.
func (s *Source) Run(ctx context.Context, rt *source.Runtime, dst string) (
	report *source.Report, err error) {
	start := time.Now()
	if rt == nil || rt.Transport == nil {
		return nil, errNoTransport
	}
	// jscpd:ignore-end
	if s.unpack && s.format != formatTar {
		return nil, errUnpack
	}
	lay, ok := layoutOf(s.format, s.unpack)
	if !ok {
		return nil, fmt.Errorf("pg_dump: unknown format %q", s.format)
	}
	filter, err := dump.NewFilter(dump.Patterns{Key: keyInclude, Values: s.include},
		dump.Patterns{Key: keyExclude, Values: s.exclude}, systemDatabases...)
	if err != nil {
		return nil, err
	}
	// jscpd:ignore-start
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
	if *s.conn.Effective().RunOn == pgconn.RunOnLocal {
		if err = place.CheckClientVersion(ctx, program); err != nil {
			return nil, err
		}
	}
	// jscpd:ignore-end
	databases, err := place.Client().Databases(ctx)
	if err != nil {
		return nil, err
	}
	dst = filepath.Clean(dst)
	globals := s.runGlobals(ctx, place, log, dst)
	// RunItems counts only the file artifacts; work adds the files of the directories.
	var treeFiles atomic.Int64
	work := func(ctx context.Context, database string) ([]source.Artifact, error) {
		art, files, err := s.dumpDatabase(ctx, place, log, lay, dst, database)
		if err != nil {
			return nil, err
		}
		treeFiles.Add(files)
		return []source.Artifact{art}, nil
	}
	report, err = dump.RunItems(ctx, dst, databases, work, dump.WithFilter(filter),
		dump.WithForms(plainForm, customForm, tarForm, dirForm),
		dump.WithParallel(s.parallel), dump.WithLogger(log))
	if report == nil {
		report = &source.Report{}
	}
	if globals.art != nil {
		first := []source.Artifact{*globals.art}
		report.Artifacts = slices.Concat(first, report.Artifacts)
		report.Bytes += globals.art.Bytes
		report.Files++
	}
	report.Files += treeFiles.Load()
	report.Warnings = slices.Concat(globals.warnings, report.Warnings)
	report.Duration = time.Since(start)
	if globals.err != nil {
		err = errors.Join(fmt.Errorf("%s: %w", globalsItem, globals.err), err)
	}
	return report, err
}

// globalsResult is the outcome of the item _globals for the report of Run.
type globalsResult struct {
	art      *source.Artifact // the artifact of a successful dump
	err      error            // the failure of the dump, not one from the cancellation
	warnings []string         // failed removals with globals off
}

// runGlobals dumps the roles and the tablespaces of the cluster into dst/_globals.sql
// and writes the record source item completed or source item failed of the item
// _globals, as RunItems does for a database. A failure from the cancellation of ctx
// writes no record and is not kept: RunItems returns the error of ctx. With globals off
// it removes instead what a previous run left of the file.
func (s *Source) runGlobals(ctx context.Context, place *pgconn.Place, log *slog.Logger,
	dst string) globalsResult {
	file := filepath.Join(dst, globalsFile)
	if !s.globals {
		return globalsResult{warnings: removeGlobals(ctx, log, file)}
	}
	start := time.Now()
	art, err := dumpGlobals(ctx, place, log, file)
	switch {
	case err == nil:
		log.Info("source item completed", "item", globalsItem, "bytes", art.Bytes,
			"duration_ms", time.Since(start).Milliseconds())
		return globalsResult{art: &art}
	case interrupted(ctx, err):
		return globalsResult{}
	}
	log.Error("source item failed", "item", globalsItem, "error", err.Error())
	return globalsResult{err: err}
}

// dumpGlobals runs pg_dumpall --globals-only -w into file; args are of pg_dump and do
// not go to it. The run is that of runFile with the item _globals.
func dumpGlobals(ctx context.Context, place *pgconn.Place, log *slog.Logger,
	file string) (source.Artifact, error) {
	cmd, err := place.Command(ctx, globalsProgram,
		pgconn.WithArgs("--globals-only", "-w"))
	if err != nil {
		return source.Artifact{}, err
	}
	w, err := dump.Create(file, dump.WithKind(source.KindSQL),
		dump.WithTail(globalsMarker))
	if err != nil {
		return source.Artifact{}, err
	}
	return runFile(ctx, place, log, cmd, w, globalsProgram, globalsItem)
}

// removeFile removes a file of removeGlobals; the tests replace it.
var removeFile = os.Remove

// removeGlobals removes file and its part, which a run with globals on left, as long as
// ctx is not canceled: ctx is checked before each removal, as a slow storage may take
// long for one. The removal of file writes the record source item removed; a missing
// file is no error, and another failure is returned as a warning of the report.
func removeGlobals(ctx context.Context, log *slog.Logger, file string) []string {
	var warnings []string
	for _, path := range []string{file + ".part", file} {
		if ctx.Err() != nil {
			break
		}
		err := removeFile(path)
		switch {
		case err == nil:
			if path == file {
				log.Info("source item removed", "item", globalsItem, "path", path)
			}
		case !errors.Is(err, fs.ErrNotExist):
			warnings = append(warnings, fmt.Sprintf("remove %s: %v", path, err))
		}
	}
	return warnings
}

// interrupted tells whether err comes from the cancellation of ctx, as RunItems decides
// it for a database.
func interrupted(ctx context.Context, err error) bool {
	return ctx.Err() != nil &&
		(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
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

// dumpDatabase runs pg_dump for the database into its artifact in dst: a file through
// runFile or, for the unpacked tar, a directory through runTree. It returns the regular
// files of a directory artifact and 0 for a file one.
func (s *Source) dumpDatabase(ctx context.Context, place *pgconn.Place, log *slog.Logger,
	lay layout, dst, database string) (source.Artifact, int64, error) {
	path, err := dump.Path(dst, database, lay.form)
	if err != nil {
		return source.Artifact{}, 0, err
	}
	cmd, err := place.Command(ctx, program, pgconn.WithDatabase(database),
		pgconn.WithArgs(s.argv()...))
	if err != nil {
		return source.Artifact{}, 0, err
	}
	w, err := dump.Create(path, append([]dump.Option{dump.WithKind(lay.kind)},
		lay.checks...)...)
	if err != nil {
		return source.Artifact{}, 0, err
	}
	if lay.form.Dir {
		return runTree(ctx, place, log, cmd, w, database)
	}
	art, err := runFile(ctx, place, log, cmd, w, program, database)
	return art, 0, err
}

// runFile runs cmd of the program name with its stdout into the file artifact w and
// commits it. The stderr lines of the program go to the records postgres output with the
// fields program and item. A failed write stops the program and comes first, then the
// error of the program as it is; either one aborts the artifact, and the next Create
// removes a part that Abort could not remove.
func runFile(ctx context.Context, place *pgconn.Place, log *slog.Logger,
	cmd transport.Cmd, w *dump.Writer, name, item string) (source.Artifact, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &sink{w: w, cancel: cancel}
	stderr := stderrLines(log, name, item)
	cmd.Stdout, cmd.Stderr = out, stderr
	err := place.Transport().Run(runCtx, cmd)
	stderr.flush()
	if out.err != nil {
		err = out.err
	}
	if err != nil {
		_ = w.Abort()
		return source.Artifact{}, err
	}
	return w.Commit(ctx)
}

// runTree runs cmd of pg_dump with its stdout through a pipe into unpack.Tar, which
// fills the part of the directory artifact w, and commits w; it returns the regular
// files that unpack.Tar wrote. A failed unpack.Tar closes the pipe with its error and
// stops the program at once. The error joins, in this order, that of unpack.Tar, that
// of a write of the stream unless the pipe only returned the error of unpack.Tar and
// that of the program as it is unless it is only the stop by the failed unpack.Tar;
// any of them aborts the artifact. The stderr lines go as in runFile.
func runTree(ctx context.Context, place *pgconn.Place, log *slog.Logger,
	cmd transport.Cmd, w *dump.Writer, item string) (source.Artifact, int64, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	var st unpack.Stats
	done := make(chan error, 1)
	go func() {
		var err error
		st, err = unpack.Tar(runCtx, pr, unpack.WithDir(w.Part()))
		if err != nil {
			cancel()
		}
		_ = pr.CloseWithError(err)
		done <- err
	}()
	out := &sink{w: pw, cancel: cancel}
	stderr := stderrLines(log, program, item)
	cmd.Stdout, cmd.Stderr = out, stderr
	runErr := place.Transport().Run(runCtx, cmd)
	stderr.flush()
	_ = pw.Close()
	unpackErr := <-done
	stopped := unpackErr != nil && errors.Is(runErr, context.Canceled) && ctx.Err() == nil
	writeErr := out.err
	if unpackErr != nil && errors.Is(writeErr, unpackErr) {
		writeErr = nil // the pipe returned the error of unpack.Tar
	}
	var errs []error
	if unpackErr != nil {
		errs = append(errs, fmt.Errorf("unpack: %w", unpackErr))
	}
	if writeErr != nil {
		errs = append(errs, writeErr)
	}
	if runErr != nil && !stopped {
		errs = append(errs, runErr)
	}
	if err := errors.Join(errs...); err != nil {
		_ = w.Abort()
		return source.Artifact{}, 0, err
	}
	art, err := w.Commit(ctx)
	if err != nil {
		return source.Artifact{}, 0, err
	}
	return art, st.Files, nil
}

// stderrLines returns the writer of the stderr of the program name run for item: every
// line goes to the record postgres output at the level info.
func stderrLines(log *slog.Logger, name, item string) *lineWriter {
	return &lineWriter{fn: func(line string) {
		log.Info("postgres output", "item", item, "program", name, "stream", "stderr",
			"line", line)
	}}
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

// checkToc checks that the unpacked dump in the part p.Path holds the regular file
// toc.dat; a symbolic link does not count.
func checkToc(p dump.Probe) error {
	info, err := os.Lstat(filepath.Join(p.Path, tocName))
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errTocNotReg
	}
	return nil
}

// sink is the stdout of the program: it passes the stream to w. The first failed write
// stops the run with cancel; the stream after it is dropped, so the program never waits
// for a write.
type sink struct {
	w      io.Writer
	cancel context.CancelFunc
	err    error // first failed write, read after the run
}

// jscpd:ignore-start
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
