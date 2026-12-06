// cspell:ignore Chtimes EXCL Readdirnames WRONLY tarinsecurepath umask

// Package unpack extracts a tar stream into a directory and writes nothing outside it.
package unpack

import (
	"archive/tar"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// blockSize is the size of a tar block; an archive ends with two zero blocks.
const blockSize = 512

var (
	errNoDir        = errors.New("directory is required")
	errNoReader     = errors.New("reader is required")
	errNotEmpty     = errors.New("not empty")
	errDirLink      = errors.New("directory is a symbolic link")
	errDirChanged   = errors.New("directory changed while opened")
	errNoEnd        = errors.New("missing end-of-archive blocks")
	errEmptyName    = errors.New("empty name")
	errAbsolute     = errors.New("absolute path")
	errDotDot       = errors.New("path has a .. element")
	errRootType     = errors.New("entry of the directory itself is not a directory")
	errType         = errors.New("unsupported entry type")
	errDuplicate    = errors.New("path repeats an earlier entry")
	errExists       = errors.New("path already exists")
	errParentLink   = errors.New("parent is a symbolic link")
	errParentNotDir = errors.New("parent is not a directory")
)

// Stats is the result of Tar: the regular files it wrote and their total size.
type Stats struct {
	Files int64 // regular files written
	Bytes int64 // total size of the regular files written
}

// EntryError is an error of Tar about one entry of the archive.
type EntryError struct {
	Path string // name of the entry as written in the archive
	Err  error  // cause
}

// Error returns the quoted name of the entry and the cause.
func (e *EntryError) Error() string {
	return fmt.Sprintf("tar entry %q: %v", e.Path, e.Err)
}

// Unwrap returns the cause.
func (e *EntryError) Unwrap() error { return e.Err }

// Option configures Tar.
type Option func(*options)

type options struct {
	dir   string
	merge bool
}

// WithDir sets the existing directory to extract into; it is required. The directory
// must not be a symbolic link, a trailing . element does not hide one; a link in the
// path above it is followed.
func WithDir(dir string) Option {
	return func(o *options) { o.dir = dir }
}

// WithMerge allows a directory that is not empty. An existing directory that is not a
// symbolic link takes the entries under it and the mode and time of an entry with its
// path. An existing file or symbolic link at the path of an entry is an error, as is one
// in place of a parent of an entry. An existing directory must be writable by the
// process: its mode from the archive is set at the end, like that of a created
// directory, and until then its current mode applies.
func WithMerge() Option {
	return func(o *options) { o.merge = true }
}

// kind is the type of a path written or found by Tar.
type kind int

const (
	kindDir kind = iota + 1
	kindFile
	kindLink
)

// dirMeta is the mode and time of a directory set at the end of Tar.
type dirMeta struct {
	name  string // name of the last entry of the directory as written in the archive
	mode  fs.FileMode
	mtime time.Time
}

// extractor writes the entries of one call of Tar.
type extractor struct {
	ctx   context.Context
	root  *os.Root
	tr    *tar.Reader        // reader of the archive, set by extract
	seen  map[string]kind    // cleaned path → kind of the paths known to be safe
	meta  map[string]dirMeta // cleaned path → mode and time of a directory entry
	stats Stats
}

// Tar extracts the tar stream r into the directory of WithDir through os.Root of it and
// returns the counts of the regular files it wrote. The directory must be empty unless
// WithMerge is given.
//
// Names are cleaned: a leading ./, empty and . elements are dropped; the entry of the
// directory itself is skipped. Directories, regular files and symbolic links are
// written, missing parents are created with the mode 0777 less umask. A symbolic link is
// created as it is and never followed: an entry under it is an error. An absolute name,
// a .. element, an empty name, other entry types, a repeated path other than a
// directory and a change of type are errors found before the entry writes anything.
// PAX global headers are skipped.
//
// Files and directories get the permission bits of the header masked with 0777 and its
// time, the directories at the end, the deepest first; the owner is not changed. The
// archive must end with two zero blocks; the bytes after them are read to EOF and
// dropped. ctx is checked before each read of r, before each path is created, a missing
// parent included, and before each part of a file is written.
//
// On an error Tar stops at once, leaves what it wrote and returns Stats so far. An error
// found after the header of an entry is read, including that of ctx, is *EntryError. The
// others – of the options, of the directory, and of ctx or of the stream while a header
// or the end of the archive is read or the bytes after it are dropped – carry their
// cause. An error of r kept by Tar is joined to any error that does not contain it.
func Tar(ctx context.Context, r io.Reader, opts ...Option) (Stats, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if o.dir == "" {
		return Stats{}, errNoDir
	}
	if r == nil {
		return Stats{}, errNoReader
	}
	if err := ctx.Err(); err != nil {
		return Stats{}, err
	}
	dir := trimDots(o.dir)
	info, err := os.Lstat(dir)
	if err != nil {
		return Stats{}, fmt.Errorf("open directory %s: %w", o.dir, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return Stats{}, fmt.Errorf("directory %s: %w", o.dir, errDirLink)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Stats{}, fmt.Errorf("open directory %s: %w", o.dir, err)
	}
	defer func() { _ = root.Close() }()
	opened, err := root.Stat(".")
	if err != nil {
		return Stats{}, fmt.Errorf("open directory %s: %w", o.dir, err)
	}
	if !os.SameFile(info, opened) {
		return Stats{}, fmt.Errorf("directory %s: %w", o.dir, errDirChanged)
	}
	if !o.merge {
		if err := checkEmpty(root); err != nil {
			return Stats{}, fmt.Errorf("directory %s: %w", o.dir, err)
		}
	}
	x := &extractor{
		ctx: ctx, root: root, seen: map[string]kind{}, meta: map[string]dirMeta{},
	}
	in := &stream{ctx: ctx, r: r}
	if err := x.extract(in); err != nil {
		return x.stats, in.keep(err)
	}
	if _, err := io.Copy(io.Discard, in); err != nil {
		return x.stats, in.keep(fmt.Errorf("read tar: %w", err))
	}
	return x.stats, x.finish()
}

// trimDots drops trailing separators and . elements without folding ..: the system walks
// a link that is followed by . or a separator, so the last real element is the one to
// check. Nothing left means . or the root.
func trimDots(path string) string {
	sep := string(filepath.Separator)
	for {
		t := strings.TrimRight(path, sep)
		switch {
		case t == "" && path != "":
			return sep
		case t == ".":
			return t
		case strings.HasSuffix(t, sep+"."):
			path = t[:len(t)-1]
		default:
			return t
		}
	}
}

// checkEmpty returns errNotEmpty when the directory of root has an entry.
func checkEmpty(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	names, err := f.Readdirnames(1)
	if len(names) > 0 {
		return errNotEmpty
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// stream counts the bytes read from r, keeps the offset after the last byte that is not
// zero and checks ctx before each read. It keeps the first error of r other than io.EOF
// because archive/tar drops the error that comes with a whole block.
type stream struct {
	ctx     context.Context
	r       io.Reader
	n       int64
	nonZero int64
	err     error
}

// keep returns err joined with the kept error of r unless err has it already, the error
// of ctx included.
func (s *stream) keep(err error) error {
	if s.err == nil || errors.Is(err, s.err) {
		return err
	}
	return errors.Join(err, s.err)
}

// Read returns the error of ctx when it is done and the kept error of r, else reads r.
func (s *stream) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = err
	}
	for i := n - 1; i >= 0; i-- {
		if p[i] != 0 {
			s.nonZero = s.n + int64(i) + 1
			break
		}
	}
	s.n += int64(n)
	return n, err
}

// ctxWriter writes to w unless ctx is done.
type ctxWriter struct {
	ctx context.Context
	w   io.Writer
}

// Write returns the error of ctx when it is done, else writes to w.
func (c ctxWriter) Write(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.w.Write(p)
}

// extract writes the entries of the archive in in and checks its end. archive/tar reads
// exactly the blocks it needs and returns io.EOF after two zero blocks, after one, at
// the end of in and after an extended header cut before its entry alike, so the end is
// checked from the offsets of in: at least two blocks after the data of the last entry,
// all of them zero.
func (x *extractor) extract(in *stream) error {
	x.tr = tar.NewReader(in)
	var end int64 // offset of the block after the data of the last entry
	for {
		hdr, err := x.tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		// With GODEBUG=tarinsecurepath=0 Next returns the header with ErrInsecurePath;
		// entry rejects the same names and names the entry.
		if err != nil && (hdr == nil || !errors.Is(err, tar.ErrInsecurePath)) {
			return fmt.Errorf("read tar: %w", err)
		}
		if err := in.ctx.Err(); err != nil {
			return &EntryError{Path: hdr.Name, Err: err}
		}
		if err := x.entry(hdr); err != nil {
			return &EntryError{Path: hdr.Name, Err: err}
		}
		if _, err := io.Copy(io.Discard, x.tr); err != nil {
			return &EntryError{Path: hdr.Name, Err: err}
		}
		end = (in.n + blockSize - 1) / blockSize * blockSize
	}
	if in.n-end < 2*blockSize || in.nonZero > end {
		return fmt.Errorf("read tar: %w", errNoEnd)
	}
	return nil
}

// entry checks the entry hdr and writes it; a failed check writes nothing.
func (x *extractor) entry(hdr *tar.Header) error {
	if hdr.Typeflag == tar.TypeXGlobalHeader {
		return nil
	}
	parts, err := split(hdr.Name)
	if err != nil {
		return err
	}
	k, err := kindOf(hdr.Typeflag)
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		if k != kindDir {
			return errRootType
		}
		return nil
	}
	missing, err := x.parents(parts[:len(parts)-1])
	if err != nil {
		return err
	}
	name := strings.Join(parts, "/")
	create := len(missing) > 0
	if !create {
		if create, err = x.target(name, k); err != nil {
			return err
		}
	}
	for _, dir := range missing {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		if err := x.root.Mkdir(dir, 0o777); err != nil {
			return err
		}
		x.seen[dir] = kindDir
	}
	switch k {
	case kindDir:
		if create {
			if err := x.ctx.Err(); err != nil {
				return err
			}
			if err := x.root.Mkdir(name, 0o700); err != nil {
				return err
			}
		}
		x.seen[name] = kindDir
		x.meta[name] = dirMeta{name: hdr.Name, mode: perm(hdr.Mode), mtime: hdr.ModTime}
		return nil
	case kindLink:
		if err := x.ctx.Err(); err != nil {
			return err
		}
		if err := x.root.Symlink(hdr.Linkname, name); err != nil {
			return err
		}
		x.seen[name] = kindLink
		return nil
	}
	return x.file(hdr, name)
}

// split cleans the name of an entry into its elements: a leading /, a .. element and an
// empty name are errors, empty and . elements are dropped.
func split(name string) ([]string, error) {
	if name == "" {
		return nil, errEmptyName
	}
	if strings.HasPrefix(name, "/") {
		return nil, errAbsolute
	}
	var parts []string
	for _, part := range strings.Split(name, "/") {
		switch part {
		case "", ".":
			continue
		case "..":
			return nil, errDotDot
		}
		parts = append(parts, part)
	}
	return parts, nil
}

// kindOf returns the kind of a supported entry type.
func kindOf(flag byte) (kind, error) {
	switch flag {
	case tar.TypeDir:
		return kindDir, nil
	case tar.TypeReg:
		return kindFile, nil
	case tar.TypeSymlink:
		return kindLink, nil
	}
	return 0, fmt.Errorf("%w %q", errType, flag)
}

// parents checks the parents of an entry from the top and returns the missing ones to
// create. A parent must be a directory written by this call or an existing directory
// that is not a symbolic link; the parents under a missing one are missing too.
func (x *extractor) parents(parts []string) ([]string, error) {
	var missing []string
	for i := range parts {
		dir := strings.Join(parts[:i+1], "/")
		if len(missing) > 0 {
			missing = append(missing, dir)
			continue
		}
		k, ok := x.seen[dir]
		if !ok {
			var err error
			if k, err = x.existing(dir); err != nil {
				return nil, err
			}
			if k == 0 {
				missing = append(missing, dir)
				continue
			}
		}
		switch k {
		case kindDir:
			x.seen[dir] = kindDir
		case kindLink:
			return nil, errParentLink
		default:
			return nil, errParentNotDir
		}
	}
	return missing, nil
}

// target checks the path of an entry of kind k whose parents exist and reports whether
// the path is to be created: a directory already there is taken as it is.
func (x *extractor) target(name string, k kind) (bool, error) {
	if prev, ok := x.seen[name]; ok {
		if prev != kindDir || k != kindDir {
			return false, errDuplicate
		}
		return false, nil
	}
	prev, err := x.existing(name)
	if err != nil {
		return false, err
	}
	if prev == 0 {
		return true, nil
	}
	if prev != kindDir || k != kindDir {
		return false, errExists
	}
	return false, nil
}

// existing returns the kind of the path on disk without following a final symbolic
// link, 0 when there is nothing. Other types count as files.
func (x *extractor) existing(name string) (kind, error) {
	info, err := x.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return kindLink, nil
	case info.IsDir():
		return kindDir, nil
	}
	return kindFile, nil
}

// file writes a regular file that did not exist and counts it.
func (x *extractor) file(hdr *tar.Header, name string) error {
	if err := x.ctx.Err(); err != nil {
		return err
	}
	f, err := x.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	x.seen[name] = kindFile
	// archive/tar reads the holes of a sparse file without reading r.
	n, err := io.Copy(ctxWriter{ctx: x.ctx, w: f}, x.tr)
	if err == nil {
		err = f.Chmod(perm(hdr.Mode))
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	// Chtimes follows a symbolic link at name; the file there was created by this call.
	if err := x.root.Chtimes(name, hdr.ModTime, hdr.ModTime); err != nil {
		return err
	}
	x.stats.Files++
	x.stats.Bytes += n
	return nil
}

// finish sets the mode and time of the directory entries, the deepest first: a parent
// whose mode drops the search permission would keep its children out of reach.
func (x *extractor) finish() error {
	names := make([]string, 0, len(x.meta))
	for name := range x.meta {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		if c := cmp.Compare(strings.Count(b, "/"), strings.Count(a, "/")); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	for _, name := range names {
		m := x.meta[name]
		if err := x.root.Chmod(name, m.mode); err != nil {
			return &EntryError{Path: m.name, Err: err}
		}
		if err := x.root.Chtimes(name, m.mtime, m.mtime); err != nil {
			return &EntryError{Path: m.name, Err: err}
		}
	}
	return nil
}

// perm returns the permission bits of the mode of a header without setuid, setgid and
// sticky.
func perm(mode int64) fs.FileMode {
	return fs.FileMode(mode) & fs.ModePerm
}
