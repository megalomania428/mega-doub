// cspell:ignore dbsource mariadb mbstream mysqlconn xbstream xtrabackup

// Package xtrabackup is documented in xtrabackup.go.
package xtrabackup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/lines"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/source/dbsource"
	"github.com/megalomania428/mega-doub/pkg/transport"
	"github.com/megalomania428/mega-doub/pkg/xbstream"
)

// dirName is the directory of unpack and of target_dir and the base name of the files
// of the streams, backup.xbstream of xtrabackup and backup.mbstream of mariadb-backup.
const dirName = "backup"

// completedMark ends the line of stderr of both programs that reports a complete copy.
const completedMark = "completed OK!"

// errorMark is in a line of stderr that reports an error: xtrabackup writes such lines
// and still completes the copy when a query that the copy does not need fails.
const errorMark = "[ERROR]"

// targetDirOption is the option of the directory of the copy: xtrabackup creates it even
// for a stream and leaves it empty, and the wrapper of mysqlconn gives it a scratch
// directory then; target_dir gives both programs the directory on the target.
const targetDirOption = "--target-dir"

// versionTextMax is the most bytes of the output of --version in the error without a
// version.
const versionTextMax = 200

// programVersions find the version of the program of a family in the output of its
// --version: "xtrabackup version 8.4.0-8 based on MySQL server 8.4.0" and
// "mariadb-backup based on MariaDB server 11.8.10-MariaDB".
var programVersions = map[mysqlconn.Family]*regexp.Regexp{
	mysqlconn.FamilyMySQL: regexp.MustCompile(
		`\bxtrabackup version ([0-9]+)\.([0-9]+)\.([0-9]+)`),
	mysqlconn.FamilyMariaDB: regexp.MustCompile(
		`\bbased on MariaDB server ([0-9]+)\.([0-9]+)\.([0-9]+)-MariaDB`),
}

// Run copies the server into dst/backup.xbstream or dst/backup.mbstream by the type or,
// with unpack, into the directory dst/backup; with target_dir copyTargetDir copies it
// into the directory dst/backup through a directory on the target. It checks the server
// and the series of the program first. The artifact replaces the previous one only after
// the program reports a complete copy and the stream or rsync checks out; then the
// artifacts of the other forms and types go away. A failed close of the place is a
// warning of the report after a successful copy and joins the error otherwise.
func (s *Source) Run(ctx context.Context, rt *source.Runtime, dst string) (
	report *source.Report, err error) {
	start := time.Now()
	if s.mode != ModeStream && s.mode != ModeTargetDir {
		return nil, fmt.Errorf("%s: mode %s is not supported", s.program, s.mode)
	}
	if s.mode == ModeTargetDir && rt != nil && rt.StateDir == "" {
		return nil, errors.New(s.program + ": the runtime has no state directory")
	}
	errNoTransport := errors.New(s.program + ": the runtime has no transport")
	place, log, err := dbsource.Open(ctx, rt, errNoTransport, s.conn.Opener(s.family),
		s.checkVersion)
	if err != nil {
		return nil, err
	}
	defer dbsource.Close(place, &report, &err)
	if s.mode == ModeTargetDir {
		report, err = s.copyTargetDir(ctx, rt, log, place, filepath.Clean(dst))
	} else {
		report, err = s.copyStream(ctx, log, place, filepath.Clean(dst))
	}
	if err != nil {
		return nil, err
	}
	report.Duration = time.Since(start)
	return report, nil
}

// connOptions returns the options of the connection of the program: the option file of
// a password in a file that it can open more than once and, for xtrabackup, the address
// without --protocol and no login paths, which would win over the password.
func (s *Source) connOptions() []mysqlconn.Option {
	opts := []mysqlconn.Option{mysqlconn.WithSeekableDefaults()}
	if s.family == mysqlconn.FamilyMySQL {
		opts = append(opts, mysqlconn.WithoutProtocol(), mysqlconn.WithoutLoginPaths())
	}
	return opts
}

// checkVersion checks the server with Client.Version and then that the series
// major.minor of the program in the output of its --version equals that of the server.
// The lines of the output go to the records mysql output at the level info, as those of
// the copy.
func (s *Source) checkVersion(ctx context.Context, place *mysqlconn.Place) error {
	server, err := place.Client().Version(ctx)
	if err != nil {
		return err
	}
	cmd, err := place.Command(ctx, s.program,
		append(s.connOptions(), mysqlconn.WithArgs("--version"))...)
	if err != nil {
		return err
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := place.Transport().Run(ctx, cmd)
	for _, out := range []struct {
		stream string
		buf    *bytes.Buffer
	}{{"stdout", &stdout}, {"stderr", &stderr}} {
		w := lines.NewWriter(mysqlconn.Output(place.Logger(), slog.LevelInfo, s.program,
			out.stream))
		_, _ = w.Write(out.buf.Bytes())
		w.Flush()
	}
	if runErr != nil {
		return runErr
	}
	text := stdout.String() + "\n" + stderr.String()
	m := programVersions[s.family].FindStringSubmatch(text)
	if m == nil {
		return fmt.Errorf("no version of %s in output of %s --version: %q", s.program,
			s.program, clip(strings.TrimSpace(text)))
	}
	major, majorErr := strconv.Atoi(m[1])
	minor, minorErr := strconv.Atoi(m[2])
	if err := errors.Join(majorErr, minorErr); err != nil {
		return fmt.Errorf("version of %s: %w", s.program, err)
	}
	if major != server.Major || minor != server.Minor {
		return fmt.Errorf("%s version %s.%s.%s does not match %s server version %s: "+
			"the same series %d.%d is required", s.program, m[1], m[2], m[3],
			server.Family, server, server.Major, server.Minor)
	}
	return nil
}

// clip returns at most versionTextMax bytes of text, cut at the start of a UTF-8 rune.
func clip(text string) string {
	if len(text) <= versionTextMax {
		return text
	}
	end := versionTextMax
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end]
}

// argv returns the arguments of the program after those of the connection: the options
// of mega-doub, then args. The wrapper adds --target-dir of xtrabackup after them.
func (s *Source) argv() []string {
	return append([]string{"--backup", "--stream=" + s.stream,
		"--parallel=" + strconv.Itoa(s.parallel)}, s.args...)
}

// fileName returns the base name of the file of the stream of the type.
func (s *Source) fileName() string {
	return dirName + "." + s.stream
}

// copyStream runs the program into the artifact in dst and, after its commit, removes
// the artifacts of the other forms and types.
func (s *Source) copyStream(ctx context.Context, log *slog.Logger,
	place *mysqlconn.Place, dst string) (*source.Report, error) {
	opts := append(s.connOptions(), mysqlconn.WithArgs(s.argv()...))
	if s.family == mysqlconn.FamilyMySQL {
		opts = append(opts, mysqlconn.WithScratchDir(targetDirOption))
	}
	cmd, err := place.Command(ctx, s.program, opts...)
	if err != nil {
		return nil, err
	}
	name, kind := s.fileName(), []dump.Option{dump.WithKind(source.KindStream)}
	if s.unpack {
		name, kind = dirName, []dump.Option{dump.WithKind(source.KindTree), dump.WithDir()}
	}
	w, err := dump.Create(filepath.Join(dst, name), kind...)
	if err != nil {
		return nil, fmt.Errorf("create %s: %w", name, err)
	}
	out := newOutput(mysqlconn.Output(log, slog.LevelInfo, s.program, "stderr"))
	stats, err := s.pipeStream(ctx, place, cmd, w, name, out)
	if err != nil {
		_ = w.Abort()
		return nil, err
	}
	art, err := w.Commit(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	files := int64(1)
	if s.unpack {
		files = stats.Files
	}
	report := &source.Report{Artifacts: []source.Artifact{art}, Bytes: art.Bytes,
		Files: files}
	for _, line := range out.errors {
		report.Warnings = append(report.Warnings, s.program+": "+line)
	}
	for _, other := range []string{dirName + "." + streamMySQL,
		dirName + "." + streamMariaDB, dirName} {
		if other != name {
			removeLeft(log, report, dst, other)
		}
	}
	return report, nil
}

// pipeStream runs cmd with its stdout through a pipe into the reader of the stream:
// Unpack into the part of w, or Verify while the stream goes into w as well. It returns
// the Stats of the reader. A failed write of the stream or a failed reader stops the
// program at once.
//
// The error of a write comes first, then that of the program unless the failed reader
// stopped it, then that of the reader, then no completedMark, then, of MariaDB, no
// lockMark, a renamed table of Aria and, without unpack, a stream mbstream -x rejects.
func (s *Source) pipeStream(ctx context.Context, place *mysqlconn.Place,
	cmd transport.Cmd, w *dump.Writer, name string, out *output) (xbstream.Stats, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	targets := []io.Writer{pw}
	if !s.unpack {
		targets = []io.Writer{w, pw}
	}
	stdout := dump.NewSink(cancel, name, targets...)
	type result struct {
		stats xbstream.Stats
		err   error
	}
	read := make(chan result, 1)
	renames := ariaRenames{}
	opts := []xbstream.Option{xbstream.WithFormat(s.format),
		xbstream.WithRenamed(renames.rename), xbstream.WithRemoved(renames.remove)}
	var stale staleEnd
	go func() {
		var r result
		if s.unpack {
			r.stats, r.err = xbstream.Unpack(runCtx, pr,
				append(opts, xbstream.WithDir(w.Part()))...)
		} else {
			r.stats, r.err = xbstream.Verify(runCtx, pr,
				append(opts, xbstream.WithStaleEnd(stale.note))...)
		}
		if r.err != nil {
			cancel()
		}
		_ = pr.CloseWithError(r.err)
		read <- r
	}()
	stderr := lines.NewWriter(out.line)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	runErr := place.Transport().Run(runCtx, cmd)
	stderr.Flush()
	_ = pw.Close()
	r := <-read
	stopped := r.err != nil && errors.Is(runErr, context.Canceled) && ctx.Err() == nil
	switch {
	case stdout.Err() != nil:
		return r.stats, stdout.Err()
	case runErr != nil && !stopped:
		return r.stats, runErr
	case r.err != nil:
		return r.stats, fmt.Errorf("%s: %w", name, r.err)
	case !out.completed:
		return r.stats, fmt.Errorf("%s did not report %s", s.program, completedMark)
	case s.family == mysqlconn.FamilyMariaDB && !out.locked:
		return r.stats, errNoLocks
	}
	if err := renames.err(); err != nil {
		return r.stats, err
	}
	return r.stats, stale.err()
}

// staleEnd holds the paths of the first rename that xbstream.WithStaleEnd reports:
// mbstream -x stops there.
type staleEnd struct{ from, to string }

// note keeps the paths of the first call.
func (e *staleEnd) note(from, to string) {
	if e.from == "" {
		e.from, e.to = from, to
	}
}

// err returns the error of the noted rename, nil without one.
func (e *staleEnd) err() error {
	if e.from == "" {
		return nil
	}
	return fmt.Errorf("%s: mbstream -x cannot unpack the stream, which ends a file after "+
		"the rename %s -> %s with no data between; unpack: true reads it", TypeMariaDB,
		e.from, e.to)
}

// output passes the lines of stderr of the program to the records mysql output and
// notes completedMark, lockMark, the copies of the files of tables and the lines with
// errorMark. The writer of lines calls line under its lock, and the fields are read
// after the run.
type output struct {
	record    func(line string)
	completed bool
	locked    bool
	copies    tableCopies
	errors    []string
}

// newOutput returns the output that passes the lines to record.
func newOutput(record func(line string)) *output {
	return &output{record: record, copies: tableCopies{defs: map[string]int{},
		data: map[string]int{}, defLast: map[string]bool{}}}
}

// line records one line of stderr and notes what it reports.
func (o *output) line(line string) {
	o.record(line)
	if strings.HasSuffix(strings.TrimRight(line, " \t"), completedMark) {
		o.completed = true
	}
	o.locked = o.locked || strings.Contains(line, lockMark)
	o.copies.line(line)
	if strings.Contains(line, errorMark) {
		o.errors = append(o.errors, line)
	}
}

// removeLeft removes the artifact name of another form or type in dst after a successful
// copy, with the part and the previous directory that a killed run may have left of it.
// The removal of the artifact itself is logged with the item backup; a failed removal is
// a warning of the report.
func removeLeft(log *slog.Logger, report *source.Report, dst, name string) {
	artifact := filepath.Join(dst, name)
	for _, path := range []string{artifact + ".part", filepath.Join(dst, "."+name+".old"),
		artifact} {
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := dump.RemoveAll(path); err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("remove %s: %v", path, err))
			continue
		}
		if path == artifact {
			log.Info("source item removed", "item", dirName, "path", path)
		}
	}
}
