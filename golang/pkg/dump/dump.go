// cspell:ignore EXCL WRONLY umask rerr

// Package dump writes an artifact of a source atomically: a file or a directory is made
// under the name <path>.part and takes its final path only after its checks pass.
package dump

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/megalomania428/mega-doub/pkg/source"
)

// defaultSize is the default length of the kept head and tail of a stream.
const defaultSize = 4 << 10

// Suffixes of the temporary names next to the final path.
const (
	partSuffix = ".part"
	oldSuffix  = ".old"
)

// Names of the built-in checks in CheckError.
const (
	CheckEmpty = "empty"
	CheckHead  = "head"
	CheckTail  = "tail"
)

// ErrPublished marks an error of Commit after the artifact took its final path: the
// artifact is in place, and Commit returns it with the error.
var ErrPublished = errors.New("artifact published")

var (
	errNotAbs    = errors.New("path is not absolute")
	errNotClean  = errors.New("path is not clean")
	errReserved  = errors.New("name is reserved for temporary names")
	errNoKind    = errors.New("kind is required")
	errSize      = errors.New("head and tail sizes must be positive")
	errLongHead  = errors.New("head is longer than its size")
	errLongTail  = errors.New("tail marker is longer than its size")
	errDirStream = errors.New("head and tail options need a file artifact")
	errNoCheck   = errors.New("check needs a name and a function")
	errDirWrite  = errors.New("directory artifact takes no writes")
	errClosed    = errors.New("artifact already committed or aborted")
	errAborted   = errors.New("artifact aborted")
	errFinalDir  = errors.New("final path is a directory")
	errEmpty     = errors.New("no data")
	errNoHead    = errors.New("stream does not start with the head")
	errNoTail    = errors.New("tail does not hold the marker")
)

// rename renames a path. Internal tests replace it to fail a step of a replacement.
var rename = os.Rename

// syncFile makes the data of an open file or directory durable. Internal tests replace it
// to fail a sync.
var syncFile = (*os.File).Sync

// syncAll flushes all file systems when an entry of a directory artifact cannot be opened
// for its own sync. Internal tests replace it to see the call.
//
// On darwin and freebsd sync(2) may return before the flush ends: there it does not
// guarantee the durability of such entries.
var syncAll = func() { syscall.Sync() }

// CheckError is a failed check of Commit. Its text names the check and never holds data
// of the artifact.
type CheckError struct {
	Check string // CheckEmpty, CheckHead, CheckTail or the name given to WithCheck
	Err   error  // cause
}

// Error returns the name of the check.
func (e *CheckError) Error() string { return "check " + e.Check + " failed" }

// Unwrap returns the cause.
func (e *CheckError) Unwrap() error { return e.Err }

// Probe is what a check of WithCheck sees. Path is valid only during the check, which
// must not change, keep or publish it.
type Probe struct {
	Path  string // the <path>.part file or directory
	Head  []byte // first bytes of the stream up to the head size; empty for a directory
	Tail  []byte // last bytes of the stream up to the tail size; empty for a directory
	Bytes int64  // bytes of the stream or, for a directory, of its regular files
}

// Option configures Create.
type Option func(*options)

// check is a check of WithCheck.
type check struct {
	name string
	fn   func(Probe) error
}

type options struct {
	kind     string
	dir      bool
	empty    bool
	stream   bool // a head or tail option was given
	head     []byte
	headSize int
	tail     []byte
	tailSize int
	checks   []check
}

// WithKind sets the kind of the artifact, such as source.KindSQL; it is required.
func WithKind(kind string) Option {
	return func(o *options) { o.kind = kind }
}

// WithDir makes a directory artifact: Create makes the empty directory <path>.part with
// the mode 0700, and the caller fills it. The head and tail options and their sizes,
// even with an empty value, are errors with it.
func WithDir() Option {
	return func(o *options) { o.dir = true }
}

// WithEmpty allows an empty stream or a directory without entries.
func WithEmpty() Option {
	return func(o *options) { o.empty = true }
}

// WithHead makes Commit check that the stream starts with prefix; an empty prefix checks
// nothing.
func WithHead(prefix []byte) Option {
	return func(o *options) { o.head, o.stream = bytes.Clone(prefix), true }
}

// WithHeadSize sets the length of the kept head of the stream; it is 4 KiB by default.
func WithHeadSize(n int) Option {
	return func(o *options) { o.headSize, o.stream = n, true }
}

// WithTail makes Commit check that the kept tail of the stream holds marker whole; an
// empty marker checks nothing.
func WithTail(marker []byte) Option {
	return func(o *options) { o.tail, o.stream = bytes.Clone(marker), true }
}

// WithTailSize sets the length of the kept tail of the stream; it is 4 KiB by default.
func WithTailSize(n int) Option {
	return func(o *options) { o.tailSize, o.stream = n, true }
}

// WithCheck adds a check named name. A failure of fn fails Commit with a *CheckError
// that carries the name and the error of fn.
//
// fn does not call methods of the same Writer, or it waits for it forever.
func WithCheck(name string, fn func(Probe) error) Option {
	return func(o *options) { o.checks = append(o.checks, check{name: name, fn: fn}) }
}

// validate reports the first wrong option.
func (o *options) validate() error {
	switch {
	case o.kind == "":
		return errNoKind
	case o.dir && o.stream:
		return errDirStream
	case o.headSize <= 0 || o.tailSize <= 0:
		return errSize
	case len(o.head) > o.headSize:
		return errLongHead
	case len(o.tail) > o.tailSize:
		return errLongTail
	}
	for _, c := range o.checks {
		if c.name == "" || c.fn == nil {
			return errNoCheck
		}
	}
	return nil
}

// state is the stage of a Writer.
type state int

const (
	stateOpen state = iota
	stateCommitted
	stateAborted
)

// Writer is one artifact being written. Its methods are safe for concurrent use, but one
// writer is expected to fill one artifact.
type Writer struct {
	mu    sync.Mutex
	opts  options
	path  string   // final path
	part  string   // path + partSuffix
	file  *os.File // open part of a file artifact until Commit or Abort
	head  []byte
	tail  []byte
	bytes int64
	err   error // first error of a write to the file
	state state
	art   source.Artifact // result of the first Commit
	cerr  error           // error of the first Commit
}

// Create starts the artifact with the final path path, a clean absolute path in an
// existing directory: path must equal filepath.Clean(path), so a path with .., ., // or a
// trailing slash is an error.
//
// A base name that ends with .part or starts with a dot and ends with .old, without
// regard to case and to trailing dots and spaces, is reserved for the temporary names and
// is an error.
//
// A base name of dots and spaces only is an error too.
//
// Create first settles a replacement of a directory that stopped between its moves, see
// Commit, then removes <path>.part of any type, a symbolic link itself, and makes a new
// one.
//
// The new part is the file with the mode 0600 or, with WithDir, the empty directory with
// the mode 0700; the mode is set again after creation, so umask does not change it. A
// failure after the part appeared removes it.
//
// Every removal of a part or of a previous directory in this package that fails gives
// the directories in the tree the mode 0700 and tries again, so a tree with directories
// that cannot be listed or changed goes away.
func Create(path string, opts ...Option) (*Writer, error) {
	o := options{headSize: defaultSize, tailSize: defaultSize}
	for _, opt := range opts {
		opt(&o)
	}
	if err := o.validate(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) {
		return nil, errNotAbs
	}
	if path != filepath.Clean(path) {
		return nil, errNotClean
	}
	if reserved(filepath.Base(path)) {
		return nil, errReserved
	}
	if err := restore(path); err != nil {
		return nil, fmt.Errorf("restore previous artifact: %w", err)
	}
	w := &Writer{
		opts: o,
		path: path,
		part: path + partSuffix,
		head: make([]byte, 0, o.headSize),
		tail: make([]byte, 0, o.tailSize),
	}
	if err := removeAll(w.part); err != nil {
		return nil, fmt.Errorf("remove previous part: %w", err)
	}
	if err := w.create(); err != nil {
		if w.file != nil {
			_ = w.file.Close()
		}
		_ = removeAll(w.part)
		return nil, fmt.Errorf("create part: %w", err)
	}
	return w, nil
}

// reserved tells whether name is a base name of the temporary names, without regard to
// case and to trailing dots and spaces, which a file system may drop. A name of dots and
// spaces only is reserved too.
func reserved(name string) bool {
	if name == string(filepath.Separator) {
		return true
	}
	name = strings.TrimRight(name, ". ")
	return name == "" || hasSuffixFold(name, partSuffix) ||
		(strings.HasPrefix(name, ".") && hasSuffixFold(name, oldSuffix))
}

// hasSuffixFold tells whether name ends with suffix without regard to case.
func hasSuffixFold(name, suffix string) bool {
	return len(name) >= len(suffix) &&
		strings.EqualFold(name[len(name)-len(suffix):], suffix)
}

// oldPath returns the temporary name of the previous directory at path.
func oldPath(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+oldSuffix)
}

// create makes the part of w.
func (w *Writer) create() error {
	if w.opts.dir {
		if err := os.Mkdir(w.part, 0o700); err != nil {
			return err
		}
		return os.Chmod(w.part, 0o700)
	}
	f, err := os.OpenFile(w.part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	w.file = f
	return f.Chmod(0o600)
}

// restore settles a replacement of a directory that stopped between its moves.
//
// Without an entry at path the previous artifact under the temporary name goes back to
// path; with one the temporary name is a leftover and is removed.
func restore(path string) error {
	old := oldPath(path)
	if _, err := os.Lstat(old); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	_, err := os.Lstat(path)
	if err == nil {
		return removeAll(old)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := rename(old, path); err != nil {
		return err
	}
	return syncPath(filepath.Dir(path))
}

// Part returns the path of the <path>.part file or directory; the caller fills a
// directory artifact there.
func (w *Writer) Part() string { return w.part }

// Write writes p to the part of a file artifact, counts its bytes and keeps the head and
// the tail of the stream. A failed write fails Commit. A directory artifact, a committed
// one and an aborted one take no writes.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.state != stateOpen:
		return 0, errClosed
	case w.opts.dir:
		return 0, errDirWrite
	case w.err != nil:
		return 0, w.err
	}
	n, err := w.file.Write(p)
	w.keep(p[:n])
	if err != nil {
		w.err = err
	}
	return n, err
}

// keep counts the written bytes p and keeps the head and the tail of the stream.
func (w *Writer) keep(p []byte) {
	w.bytes += int64(len(p))
	if n := min(w.opts.headSize-len(w.head), len(p)); n > 0 {
		w.head = append(w.head, p[:n]...)
	}
	size := w.opts.tailSize
	if len(p) >= size {
		w.tail = append(w.tail[:0], p[len(p)-size:]...)
		return
	}
	if drop := len(w.tail) + len(p) - size; drop > 0 {
		w.tail = append(w.tail[:0], w.tail[drop:]...)
	}
	w.tail = append(w.tail, p...)
}

// Commit checks the artifact, makes it durable and moves it to its final path: the checks
// come first, then the sync of the file or of the regular files and directories, the
// deepest first, then the move.
//
// A directory is walked before the checks, without following symbolic links; its Bytes
// is the total size of its regular files.
//
// An entry that the process may not open is left to one sync of all file systems after
// the other syncs. On darwin and freebsd that does not guarantee durability: sync(2)
// may return before the flush ends.
//
// The walk is an error when a directory cannot be listed or the size of a regular file
// cannot be got. Links, empty directories and directories with links only are no error
// without the search permission.
//
// ctx is checked before the work, before each entry of the walk, before each sync and
// before the move; a cancellation after the last check does not stop the move.
//
// The checks run in this order: empty, head, tail, then those of WithCheck in their
// order; the first failure is a *CheckError. A stream without bytes and a directory
// without entries are empty.
//
// Each check of WithCheck gets its own copy of Head and Tail.
//
// A failed check skips the sync, and a failed sync is no *CheckError. Any error before
// the move removes the part; the entry at the final path stays.
//
// An error after the move matches ErrPublished and comes with the artifact.
//
// A file replaces the file or symbolic link at the final path; a directory there is an
// error.
//
// A directory replaces any entry at the final path: the previous one goes to the
// temporary name .<name>.old next to it, the new one takes the final path, and the
// parent is synced.
//
// Then the previous one is removed and the parent is synced again.
//
// A failed first sync or removal there leaves the previous one under the temporary name;
// the next Create or Commit of another Writer of this path removes it.
//
// When the second move fails and the previous one cannot go back, the error names the
// temporary name, and the next Create or Commit of another Writer of this path brings it
// back.
//
// A repeated Commit returns the result of the first one; Commit after Abort is an error.
func (w *Writer) Commit(ctx context.Context) (source.Artifact, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch w.state {
	case stateAborted:
		return source.Artifact{}, errAborted
	case stateCommitted:
		return w.art, w.cerr
	}
	w.state = stateCommitted
	w.art, w.cerr = w.commit(ctx)
	return w.art, w.cerr
}

// commit does the work of Commit.
func (w *Writer) commit(ctx context.Context) (source.Artifact, error) {
	st, err := w.stage(ctx)
	if err == nil {
		err = w.check(st.probe, st.empty)
	}
	if err == nil {
		err = w.flush(ctx, st)
	}
	if err == nil {
		if err = restore(w.path); err != nil {
			err = fmt.Errorf("restore previous artifact: %w", err)
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return source.Artifact{}, w.fail(err)
	}
	published, err := w.publish()
	if !published {
		return source.Artifact{}, w.fail(err)
	}
	art := source.Artifact{Path: w.path, Kind: w.opts.kind, Bytes: st.probe.Bytes}
	if err != nil {
		return art, fmt.Errorf("%w: %w", ErrPublished, err)
	}
	return art, nil
}

// staged is the part before its checks: what they see, whether the artifact is empty and
// what is left to sync.
type staged struct {
	probe Probe
	empty bool
	files []string // regular files of a directory part
	dirs  []string // directories of a directory part, a parent before its entries
}

// stage collects what the checks need. It syncs nothing.
func (w *Writer) stage(ctx context.Context) (staged, error) {
	if err := ctx.Err(); err != nil {
		return staged{}, err
	}
	if w.opts.dir {
		return w.walk(ctx)
	}
	if w.err != nil {
		return staged{}, fmt.Errorf("write: %w", w.err)
	}
	probe := Probe{
		Path:  w.part,
		Head:  bytes.Clone(w.head),
		Tail:  bytes.Clone(w.tail),
		Bytes: w.bytes,
	}
	return staged{probe: probe, empty: w.bytes == 0}, nil
}

// walk counts the entries and the size of the regular files of the directory part and
// lists the regular files and the directories to sync.
func (w *Writer) walk(ctx context.Context) (staged, error) {
	st := staged{}
	var entries, size int64
	err := filepath.WalkDir(w.part, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name != w.part {
			entries++
		}
		switch {
		case d.IsDir():
			st.dirs = append(st.dirs, name)
			return nil
		case !d.Type().IsRegular():
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		size += info.Size()
		st.files = append(st.files, name)
		return nil
	})
	if err != nil {
		return staged{}, fmt.Errorf("walk directory: %w", err)
	}
	st.probe = Probe{Path: w.part, Bytes: size}
	st.empty = entries == 0
	return st, nil
}

// flush makes the staged part durable. A file part is synced and closed; the regular
// files of a directory part are synced, then its directories, the deepest first.
func (w *Writer) flush(ctx context.Context, st staged) error {
	if !w.opts.dir {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := syncFile(w.file); err != nil {
			return fmt.Errorf("sync: %w", err)
		}
		f := w.file
		w.file = nil
		if err := f.Close(); err != nil {
			return fmt.Errorf("close: %w", err)
		}
		return nil
	}
	fallback := false
	names := st.files
	// The walk lists a directory before its entries, so the reverse order syncs the
	// entries of a directory before it.
	for i := len(st.dirs) - 1; i >= 0; i-- {
		names = append(names, st.dirs[i])
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("sync directory: %w", err)
		}
		if err := syncEntry(name, &fallback); err != nil {
			return fmt.Errorf("sync directory: %w", err)
		}
	}
	if fallback {
		syncAll()
	}
	return nil
}

// syncEntry syncs the entry name of a directory part. An entry that the process may not
// open sets fallback instead; an error of the sync itself is returned.
func syncEntry(name string, fallback *bool) error {
	f, err := os.Open(name)
	if errors.Is(err, fs.ErrPermission) {
		*fallback = true
		return nil
	}
	if err != nil {
		return err
	}
	return syncClose(f)
}

// syncPath makes the file or directory name durable.
func syncPath(name string) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	return syncClose(f)
}

// syncClose syncs and closes f.
func syncClose(f *os.File) error {
	err := syncFile(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// removeAll removes path like os.RemoveAll. When that fails, it gives the owner the mode
// 0700 on each directory under path, symbolic links not followed, and tries again.
//
// A tree from an archive may hold directories that cannot be listed or changed.
func removeAll(path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	unlock(path)
	return os.RemoveAll(path)
}

// RemoveAll removes path as Writer removes a part or a previous artifact: like
// os.RemoveAll and, when that fails, again after it gives the owner the mode 0700 on
// each directory under path, symbolic links not followed.
func RemoveAll(path string) error {
	return removeAll(path)
}

// Unlock gives the owner the mode 0700 on the directory name and on the directories
// under it, symbolic links not followed; it skips what it cannot change or list.
func Unlock(name string) {
	unlock(name)
}

// unlock sets the mode 0700 on the directory name and on the directories under it; it
// skips what it cannot change or list. It works from open directories by entry names,
// so a path longer than PATH_MAX is no obstacle.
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

// unlockRoot does unlock for the directories under the open directory root.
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

// check runs the checks of the artifact in the order of Commit.
func (w *Writer) check(p Probe, empty bool) error {
	o := &w.opts
	switch {
	case empty && !o.empty:
		return &CheckError{Check: CheckEmpty, Err: errEmpty}
	case o.head != nil && !bytes.HasPrefix(p.Head, o.head):
		return &CheckError{Check: CheckHead, Err: errNoHead}
	case o.tail != nil && !bytes.Contains(p.Tail, o.tail):
		return &CheckError{Check: CheckTail, Err: errNoTail}
	}
	for _, c := range o.checks {
		own := p
		own.Head, own.Tail = bytes.Clone(p.Head), bytes.Clone(p.Tail)
		if err := c.fn(own); err != nil {
			return &CheckError{Check: c.name, Err: err}
		}
	}
	return nil
}

// publish moves the part to the final path and tells whether the artifact took it. An
// error with true comes after the move.
func (w *Writer) publish() (bool, error) {
	dir := filepath.Dir(w.path)
	info, err := os.Lstat(w.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	exists := err == nil
	if !w.opts.dir || !exists {
		if exists && info.IsDir() {
			return false, errFinalDir
		}
		if err := rename(w.part, w.path); err != nil {
			return false, err
		}
		return true, syncPath(dir)
	}
	old := oldPath(w.path)
	if err := rename(w.path, old); err != nil {
		return false, fmt.Errorf("move previous artifact: %w", err)
	}
	if err := rename(w.part, w.path); err != nil {
		if rerr := rename(old, w.path); rerr != nil {
			return false, fmt.Errorf("previous artifact kept at %s: %w", old,
				errors.Join(err, rerr))
		}
		return false, err
	}
	if err := syncPath(dir); err != nil {
		return true, err
	}
	if err := removeAll(old); err != nil {
		return true, fmt.Errorf("remove previous artifact: %w", err)
	}
	return true, syncPath(dir)
}

// fail removes the part after the error err of Commit and returns err with an error of
// the removal.
func (w *Writer) fail(err error) error {
	if rerr := w.discard(); rerr != nil {
		return errors.Join(err, fmt.Errorf("remove part: %w", rerr))
	}
	return err
}

// discard closes the file of the part, if it is open, and removes the part.
func (w *Writer) discard() error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	return removeAll(w.part)
}

// Abort removes the part; the entry at the final path stays. Abort after Commit and a
// repeated Abort do nothing and return nil.
func (w *Writer) Abort() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state != stateOpen {
		return nil
	}
	w.state = stateAborted
	if err := w.discard(); err != nil {
		return fmt.Errorf("remove part: %w", err)
	}
	return nil
}
