// cspell:ignore basebackup pgbasebackup pgconn

// Package pgbasebackup is documented in pgbasebackup.go.
package pgbasebackup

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
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/unpack"
)

// Names of the program, of the artifacts in the directory of the source and of the
// members of the copy that the checks look for.
const (
	program      = "pg_basebackup"
	fileName     = "base.tar"
	dirName      = "base"
	labelName    = "backup_label"
	manifestName = "backup_manifest"
	walDir       = "pg_wal"
)

// blockSize is the size of a tar block; an archive ends with two zero blocks.
const blockSize = 512

// segmentName matches the name of a WAL segment file.
var segmentName = regexp.MustCompile(`^[0-9A-F]{24}$`)

var (
	errNoTransport = errors.New("pg_basebackup: the runtime has no transport")
	errNoEnd       = errors.New("read tar: missing end-of-archive blocks")
	errNoLabel     = errors.New(labelName + " is missing")
	errNoManifest  = errors.New(manifestName + " is missing")
	errNoSegment   = errors.New(walDir + " holds no WAL segment")
)

// Run takes the copy: with run_on: target into dst/base.tar or, with unpack, into
// dst/base, with run_on: local into the directory dst/basebackup. It checks the version
// of the server first. The artifact replaces the previous one only after the program
// and the checks succeed; then the artifacts of the other forms go away. A failed close
// of the tunnel of run_on: local is a warning of the report after a successful copy and
// joins the error otherwise.
func (s *Source) Run(ctx context.Context, rt *source.Runtime, dst string) (
	report *source.Report, err error) {
	// jscpd:ignore-start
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
	// jscpd:ignore-end
	if _, err = place.Client().Version(ctx); err != nil {
		return nil, err
	}
	dst = filepath.Clean(dst)
	if *s.conn.Effective().RunOn == pgconn.RunOnLocal {
		report, err = s.runLocal(ctx, log, place, dst)
	} else {
		report, err = s.runTarget(ctx, log, place, dst)
	}
	if err != nil {
		return nil, err
	}
	report.Duration = time.Since(start)
	return report, nil
}

// runTarget takes the copy with run_on: target: pg_basebackup of the side of the data
// writes a tar stream, which goes into dst/base.tar or, with unpack, into dst/base.
// After a successful copy the artifact of the other form and the directory basebackup
// of run_on: local go away.
func (s *Source) runTarget(ctx context.Context, log *slog.Logger, place *pgconn.Place,
	dst string) (*source.Report, error) {
	cmd, err := place.Command(ctx, program, pgconn.WithArgs(s.argv()...))
	if err != nil {
		return nil, err
	}
	stderr := &lineWriter{fn: func(line string) {
		log.Info("postgres output", "program", program, "stream", "stderr", "line", line)
	}}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	t, err := s.newTake(runCtx, dst)
	if err != nil {
		return nil, err
	}
	out := &sink{name: t.name, cancel: cancel}
	cmd.Stdout, cmd.Stderr = out, stderr
	art, err := t.run(ctx, runCtx, out, func() error {
		err := place.Transport().Run(runCtx, cmd)
		stderr.flush()
		return err
	})
	if err != nil {
		return nil, err
	}
	report := &source.Report{Artifacts: []source.Artifact{art}, Bytes: art.Bytes,
		Files: t.files}
	removeOther(log, report, dst, t.other)
	removeOther(log, report, dst, localName)
	return report, nil
}

// argv returns the arguments of pg_basebackup: the options of mega-doub, then args. The
// option -w keeps the program from waiting for a password on the terminal.
func (s *Source) argv() []string {
	argv := []string{"-D", "-", "-F", "t", "-X", s.walMethod, "-c", s.checkpoint, "-w"}
	return append(argv, s.args...)
}

// take is the artifact of one run and the reader that fills or checks it from the
// stream of the program.
type take struct {
	name  string // base name of the artifact in dst
	other string // base name of the artifact of the other form
	w     *dump.Writer
	tee   bool                    // the stream goes to w as well as to read
	read  func(r io.Reader) error // reads the stream to its end
	got   members                 // members of the stream, set by read of a file
	files int64                   // regular files of the artifact, set by read
}

// newTake creates the part of the artifact in dst: the file base.tar, whose stream is
// checked on the fly, or with unpack the directory base, which the stream fills.
func (s *Source) newTake(ctx context.Context, dst string) (*take, error) {
	var t *take
	var opts []dump.Option
	if s.unpack {
		t = &take{name: dirName, other: fileName}
		opts = append([]dump.Option{dump.WithKind(source.KindTree), dump.WithDir()},
			s.checks(func(p dump.Probe) (members, error) { return dirMembers(p.Path) })...)
		t.read = func(r io.Reader) error {
			st, err := unpack.Tar(ctx, r, unpack.WithDir(t.w.Part()))
			t.files = st.Files
			return err
		}
	} else {
		t = &take{name: fileName, other: dirName, tee: true, files: 1}
		opts = append([]dump.Option{dump.WithKind(source.KindArchive)},
			s.checks(func(dump.Probe) (members, error) { return t.got, nil })...)
		t.read = func(r io.Reader) error {
			var err error
			t.got, err = scan(r)
			return err
		}
	}
	w, err := dump.Create(filepath.Join(dst, t.name), opts...)
	if err != nil {
		return nil, fmt.Errorf("create %s: %w", t.name, err)
	}
	t.w = w
	return t, nil
}

// run runs the program with runProgram, reads its stream through a pipe and commits
// the artifact. An error that stopped the stream comes first, then that of the program as
// it is, then that of the reader at the end of the stream; any of them aborts the
// artifact, and the next Create removes a part that Abort could not remove. A failed
// reader cancels runCtx at once, and the cancellation of the program it causes does not
// hide the error of the reader. parent is the context that runCtx derives from.
func (t *take) run(parent, runCtx context.Context, out *sink,
	runProgram func() error) (source.Artifact, error) {
	pr, pw := io.Pipe()
	out.ws = []io.Writer{pw}
	if t.tee {
		out.ws = []io.Writer{t.w, pw}
	}
	done := make(chan error, 1)
	go func() {
		err := t.read(pr)
		if err != nil {
			out.cancel()
		}
		_ = pr.CloseWithError(err)
		done <- err
	}()
	runErr := runProgram()
	_ = pw.Close()
	readErr := <-done
	readCut := readErr != nil && errors.Is(runErr, context.Canceled) && parent.Err() == nil
	var err error
	switch {
	case out.err != nil:
		err = out.err
	case runErr != nil && !readCut:
		err = runErr
	case readErr != nil:
		err = fmt.Errorf("%s: %w", t.name, readErr)
	}
	if err != nil {
		_ = t.w.Abort()
		return source.Artifact{}, err
	}
	art, err := t.w.Commit(runCtx)
	if err != nil {
		return source.Artifact{}, fmt.Errorf("%s: %w", t.name, err)
	}
	return art, nil
}

// checks returns the checks of the copy; get gives the members of the artifact.
func (s *Source) checks(get func(dump.Probe) (members, error)) []dump.Option {
	check := func(name string, has func(members) bool, missing error) dump.Option {
		return dump.WithCheck(name, func(p dump.Probe) error {
			m, err := get(p)
			if err != nil {
				return err
			}
			if !has(m) {
				return missing
			}
			return nil
		})
	}
	opts := []dump.Option{
		check(labelName, func(m members) bool { return m.label }, errNoLabel),
		check(manifestName, func(m members) bool { return m.manifest }, errNoManifest),
	}
	// With fetch the copy holds its WAL in base.tar, with stream of run_on: local in
	// pg_wal.tar, which unpack merges into pg_wal; with none it holds no WAL.
	if s.walMethod != walNone {
		opts = append(opts,
			check(walDir, func(m members) bool { return m.hasSegment() }, errNoSegment))
	}
	return opts
}

// removeOther removes the artifact name of the other form in dst after a successful run,
// with the part and the previous artifact that a killed run may have left of it. The
// removal of the artifact itself is logged; a failure of any removal is a warning of the
// report.
func removeOther(log *slog.Logger, report *source.Report, dst, name string) {
	warn := func(path string, err error) {
		report.Warnings = append(report.Warnings, fmt.Sprintf("remove %s: %v", path, err))
	}
	for _, left := range []string{name + ".part", "." + name + ".old"} {
		path := filepath.Join(dst, left)
		if err := removeAll(path); err != nil {
			warn(path, err)
		}
	}
	path := filepath.Join(dst, name)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err := removeAll(path); err != nil {
		warn(path, err)
		return
	}
	log.Info("source item removed", "item", dirName, "path", path)
}

// jscpd:ignore-start

// removeAll removes path like os.RemoveAll. When that fails, it gives the owner the mode
// 0700 on each directory under path, symbolic links not followed, and tries again. It is
// removeAll of pkg/dump.
func removeAll(path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	unlock(path)
	return os.RemoveAll(path)
}

// unlock sets the mode 0700 on the directory name and on the directories under it; it
// skips what it cannot change or list. It is unlock of pkg/dump.
func unlock(name string) {
	info, err := os.Lstat(name)
	if err != nil || !info.IsDir() {
		return
	}
	_ = os.Chmod(name, 0o700)
	if root, err := os.OpenRoot(name); err == nil {
		unlockRoot(root)
		_ = root.Close()
	}
}

// unlockRoot does unlock for the directories under the open directory root. It is
// unlockRoot of pkg/dump.
func unlockRoot(root *os.Root) {
	dir, err := root.Open(".")
	if err != nil {
		return
	}
	entries, _ := dir.ReadDir(-1)
	_ = dir.Close()
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		_ = root.Chmod(e.Name(), 0o700)
		if sub, err := root.OpenRoot(e.Name()); err == nil {
			unlockRoot(sub)
			_ = sub.Close()
		}
	}
}

// jscpd:ignore-end

// members are the members of the copy that the checks need, as extracting the
// members in their order leaves them.
type members struct {
	label    bool            // backup_label at the top is a regular file
	manifest bool            // backup_manifest at the top is a regular file
	walLink  bool            // pg_wal at the top is not a directory
	segments map[string]bool // regular files pg_wal/<WAL segment> in the directory
}

// note notes the member name of the copy of the tar type typ; a later member with the
// same name replaces an earlier one. The name counts in its clean form, as extraction
// places it: ./ and a trailing / do not count; a name with .., which extraction rejects,
// matches nothing. A pg_wal that is not a directory drops the segments, and a segment
// counts only while pg_wal is a directory or not yet a member, as extraction creates it
// then.
func (m *members) note(name string, typ byte) {
	if slices.Contains(strings.Split(name, "/"), "..") {
		return
	}
	name = path.Clean(name)
	dir, file := path.Split(name)
	switch {
	case name == labelName:
		m.label = typ == tar.TypeReg
	case name == manifestName:
		m.manifest = typ == tar.TypeReg
	case name == walDir:
		m.walLink = typ != tar.TypeDir
		if m.walLink {
			m.segments = nil
		}
	case dir == walDir+"/" && segmentName.MatchString(file):
		delete(m.segments, file)
		if typ == tar.TypeReg && !m.walLink {
			if m.segments == nil {
				m.segments = map[string]bool{}
			}
			m.segments[file] = true
		}
	}
}

// hasSegment tells whether pg_wal is a directory with a WAL segment.
func (m members) hasSegment() bool {
	return !m.walLink && len(m.segments) > 0
}

// typeOf returns the tar type of a file of the mode: regular, directory or another.
func typeOf(mode fs.FileMode) byte {
	switch {
	case mode.IsRegular():
		return tar.TypeReg
	case mode.IsDir():
		return tar.TypeDir
	}
	return tar.TypeSymlink
}

// dirMembers returns the members of the unpacked copy in dir without following links.
func dirMembers(dir string) (members, error) {
	var m members
	for _, name := range []string{labelName, manifestName, walDir} {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return m, err
		}
		m.note(name, typeOf(fi.Mode()))
	}
	if m.walLink {
		return m, nil
	}
	entries, err := os.ReadDir(filepath.Join(dir, walDir))
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	for _, e := range entries {
		m.note(walDir+"/"+e.Name(), typeOf(e.Type()))
	}
	return m, nil
}

// scan reads the tar stream r to its end and returns its members. The archive must end
// with two zero blocks after the data of its last member and hold only zero bytes after
// them, as unpack.Tar requires.
func scan(r io.Reader) (members, error) {
	c := &counter{r: r}
	tr := tar.NewReader(c)
	var m members
	var end int64 // offset of the block after the data of the last member
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return m, fmt.Errorf("read tar: %w", err)
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return m, fmt.Errorf("tar entry %q: %w", hdr.Name, err)
		}
		end = (c.n + blockSize - 1) / blockSize * blockSize
		m.note(hdr.Name, hdr.Typeflag)
	}
	if _, err := io.Copy(io.Discard, c); err != nil {
		return m, fmt.Errorf("read tar: %w", err)
	}
	if c.n-end < 2*blockSize || c.nonZero > end {
		return m, errNoEnd
	}
	return m, nil
}

// counter counts the bytes read through it and the offset after the last non-zero one.
type counter struct {
	r       io.Reader
	n       int64
	nonZero int64
}

// Read reads from r and counts.
func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	for i := n - 1; i >= 0; i-- {
		if p[i] != 0 {
			c.nonZero = c.n + int64(i) + 1
			break
		}
	}
	c.n += int64(n)
	return n, err
}

// sink is the stdout of the program: it passes the stream to its writers. The first
// failed write stops the run with cancel; the stream after it is dropped, so the
// program never waits for a write.
type sink struct {
	name   string
	ws     []io.Writer
	cancel context.CancelFunc
	err    error // first failed write, read after the run
}

// Write passes p to the writers until one fails and never fails itself.
func (s *sink) Write(p []byte) (int, error) {
	if s.err != nil {
		return len(p), nil
	}
	for _, w := range s.ws {
		if _, err := w.Write(p); err != nil {
			s.err = fmt.Errorf("%s: %w", s.name, err)
			s.cancel()
			break
		}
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
