// cspell:ignore mbstream xbstream xtrabackup mariadb percona XBSTCK EXCL WRONLY

// Package xbstream reads the xbstream format of xtrabackup and mariadb-backup: Unpack
// writes the files of a stream into a directory, Verify only checks the stream.
package xbstream

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"slices"
	"strings"
)

const (
	magic = "XBSTCK01"
	// maxPath is the length of a path that the readers of both programs reject.
	maxPath = 512
	// maxPairs limits the sparse map that is read into memory.
	maxPairs = 1 << 20
	// bufSize is the part of the data of a chunk that is read and written at once.
	bufSize = 32 << 10
)

const (
	flagIgnorable = 0x01 // a chunk of an unknown type may be skipped
	flagRewrite   = 0x02 // MariaDB: the payload starts a closed file anew
)

const (
	typePayload = 'P'
	typeS       = 'S' // Percona: data with holes; MariaDB: a seek
	typeRename  = 'R'
	typeRemove  = 'D'
	typeEnd     = 'E'
)

// Format is the dialect of a stream: the chunk type S has a different layout in each, and
// nothing in the stream tells them apart.
type Format int

const (
	// Percona is the stream of xtrabackup: the chunk types P, S with a sparse map and E.
	Percona Format = iota + 1
	// MariaDB is the stream of mariadb-backup: the chunk types P, S that seeks, R, D and
	// E, and the rewrite flag.
	MariaDB
)

var (
	errNoDir        = errors.New("directory is required")
	errNoFormat     = errors.New("format is required")
	errBadFormat    = errors.New("unknown format")
	errNoReader     = errors.New("reader is required")
	errVerifyDir    = errors.New("directory is not used by Verify")
	errDirLink      = errors.New("directory is a symbolic link")
	errNotDir       = errors.New("not a directory")
	errDirChanged   = errors.New("directory changed while opened")
	errNotEmpty     = errors.New("not empty")
	errTruncated    = errors.New("unexpected end of stream")
	errMagic        = errors.New("wrong chunk magic")
	errType         = errors.New("unknown chunk type")
	errPathLength   = errors.New("path is too long")
	errEmptyPath    = errors.New("empty path")
	errNUL          = errors.New("path has a NUL byte")
	errAbsolute     = errors.New("absolute path")
	errDotDot       = errors.New("path has a .. element")
	errRootPath     = errors.New("path names the directory itself")
	errLength       = errors.New("chunk length is too large")
	errSparseMap    = errors.New("invalid sparse map")
	errChecksum     = errors.New("checksum mismatch")
	errOrder        = errors.New("out-of-order chunk")
	errClosed       = errors.New("path repeats a closed file")
	errOpen         = errors.New("file is open")
	errUnclosed     = errors.New("file has no end chunk")
	errParentNotDir = errors.New("parent is not a directory")
	errIsDir        = errors.New("path is a directory")
	errRenameDir    = errors.New("rename of a directory")
)

// Stats is the result of Unpack and Verify: the files closed by their end chunk that are
// still there, and the sum of their sizes.
type Stats struct {
	Files int64 // files that ended and were not removed or replaced
	Bytes int64 // total size of these files, holes included
}

// ChunkError is an error of Unpack or Verify about one chunk of the stream.
type ChunkError struct {
	// Path is the path of the chunk as written in the stream, empty when the error comes
	// before the path is read; for a file without its end chunk, that of its last chunk.
	Path string
	// Offset is the offset of the chunk in the stream; for a file without its end chunk,
	// that of its last chunk.
	Offset int64
	Err    error // cause
}

// Error returns the quoted path, the offset of the chunk and the cause.
func (e *ChunkError) Error() string {
	return fmt.Sprintf("xbstream chunk %q at offset %d: %v", e.Path, e.Offset, e.Err)
}

// Unwrap returns the cause.
func (e *ChunkError) Unwrap() error { return e.Err }

// Option configures Unpack and Verify.
type Option func(*options)

type options struct {
	dir     string
	dirSet  bool // WithDir was given, even with an empty name
	format  Format
	closed  func(name string)
	renamed func(from, to string)
	removed func(match func(name string) bool)
	stale   func(from, to string)
}

// WithDir sets the existing empty directory Unpack writes into; Unpack requires it and
// Verify rejects it. The directory must not be a symbolic link; a link in the path above
// it is followed.
func WithDir(dir string) Option {
	return func(o *options) { o.dir, o.dirSet = dir, true }
}

// WithFormat sets the dialect of the stream; it is required.
func WithFormat(f Format) Option {
	return func(o *options) { o.format = f }
}

// WithClosed sets a function that Unpack and Verify call at the end chunk of each file
// with its path without empty and . elements. A later chunk of MariaDB may still rename,
// remove or rewrite the file; a file written anew is reported again.
func WithClosed(fn func(name string)) Option {
	return func(o *options) { o.closed = fn }
}

// WithRenamed sets a function that Unpack and Verify call at each rename chunk of
// MariaDB before the rename, with the paths without empty and . elements. It is called
// for a file that the stream does not know as well, which the rename skips.
func WithRenamed(fn func(from, to string)) Option {
	return func(o *options) { o.renamed = fn }
}

// WithRemoved sets a function that Unpack and Verify call at each remove chunk of
// MariaDB before the removal. Its argument match reports whether the chunk removes the
// path name, without empty and . elements; the stream need not know the path.
func WithRemoved(fn func(match func(name string) bool)) Option {
	return func(o *options) { o.removed = fn }
}

// WithStaleEnd sets a function called with the paths of a rename chunk of MariaDB at the
// first end chunk after it with no chunk of data between them. mbstream -x checks the sum
// of that end against the new path and fails.
func WithStaleEnd(fn func(from, to string)) Option {
	return func(o *options) { o.stale = fn }
}

// collect applies opts to empty options.
func collect(opts []Option) options {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// validate checks the format and the reader.
func (o options) validate(r io.Reader) error {
	switch {
	case o.format == 0:
		return errNoFormat
	case o.format != Percona && o.format != MariaDB:
		return errBadFormat
	case r == nil:
		return errNoReader
	}
	return nil
}

// Unpack writes the files of the stream r into the directory of WithDir through os.Root
// of it and returns Stats of the files that ended.
//
// A path loses empty and . elements; an empty path, a NUL byte, a leading /, a ..
// element, a path of the directory itself and a path of 512 bytes or more are errors.
// Missing parents are created with the mode 0700, files with 0600: the stream has no
// modes. A file in place of a parent and a directory in place of a file are errors.
//
// The first chunk of a path creates its file and its end chunk closes it. The offset of
// each chunk of data must continue the file; MariaDB moves it only by a seek chunk. A
// chunk of a closed path is an error, except P of MariaDB with the rewrite flag, which
// truncates the file and starts it anew. R and D of MariaDB rename and remove closed
// files; a path the stream does not know is skipped, as mbstream does. A chunk of an
// unknown type is an error unless it has the ignorable flag: then its path is checked, it
// is read in the layout of P, its sum is checked and it is dropped.
//
// The checksum of each chunk of data is checked; a file without its end chunk at the end
// of the stream is an error, an empty stream is not. ctx is checked before each read of
// r and before each write; a Read of r that blocks is not interrupted, the caller closes
// r for that. The error of ctx is *ChunkError at the chunk being read. On an error
// Unpack stops at once, closes the open files, leaves what it wrote and returns Stats
// so far. An error of a chunk is *ChunkError; those of the options and of the directory
// carry their cause.
func Unpack(ctx context.Context, r io.Reader, opts ...Option) (Stats, error) {
	o := collect(opts)
	if o.dir == "" {
		return Stats{}, errNoDir
	}
	if err := o.validate(r); err != nil {
		return Stats{}, err
	}
	root, err := openRoot(o.dir)
	if err != nil {
		return Stats{}, err
	}
	defer func() { _ = root.Close() }()
	x := newReader(ctx, r, o.format, root)
	x.closed, x.renamed, x.removed, x.stale = o.closed, o.renamed, o.removed, o.stale
	err = x.run()
	return x.stats, err
}

// Verify reads the stream r like Unpack and writes nothing: it checks the chunks, their
// sums, the paths and the order, and that each file ends. It returns the Stats Unpack
// would return.
func Verify(ctx context.Context, r io.Reader, opts ...Option) (Stats, error) {
	o := collect(opts)
	if o.dirSet {
		return Stats{}, errVerifyDir
	}
	if err := o.validate(r); err != nil {
		return Stats{}, err
	}
	x := newReader(ctx, r, o.format, nil)
	x.closed, x.renamed, x.removed, x.stale = o.closed, o.renamed, o.removed, o.stale
	err := x.run()
	return x.stats, err
}

// openRoot opens the empty directory dir that is not a symbolic link. Trailing
// separators and . elements would make Lstat follow a link, so trimDir drops them; ..
// elements stay for the system, which resolves them after the links before them.
func openRoot(dir string) (*os.Root, error) {
	name := trimDir(dir)
	before, err := os.Lstat(name)
	if err != nil {
		return nil, fmt.Errorf("directory %s: %w", dir, err)
	}
	switch {
	case before.Mode()&fs.ModeSymlink != 0:
		return nil, fmt.Errorf("directory %s: %w", dir, errDirLink)
	case !before.IsDir():
		return nil, fmt.Errorf("directory %s: %w", dir, errNotDir)
	}
	root, err := os.OpenRoot(name)
	if err != nil {
		return nil, fmt.Errorf("directory %s: %w", dir, err)
	}
	if err := checkRoot(root, before); err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("directory %s: %w", dir, err)
	}
	return root, nil
}

// trimDir drops the trailing separators and . elements of dir, so "a/./" becomes "a".
// The root stays "/", and an empty dir becomes "/" too.
func trimDir(dir string) string {
	name := dir
	for {
		name = strings.TrimRight(name, "/")
		cut, ok := strings.CutSuffix(name, "/.")
		if !ok {
			break
		}
		name = cut
	}
	if name == "" {
		return "/"
	}
	return name
}

// checkRoot returns an error unless root is the directory found by Lstat and is empty.
func checkRoot(root *os.Root, before fs.FileInfo) error {
	after, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(before, after) {
		return errDirChanged
	}
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	entries, err := d.ReadDir(1)
	if len(entries) > 0 {
		return errNotEmpty
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// stream counts the bytes read from r and checks ctx before each read. The first error
// of r other than io.EOF is kept: io.ReadFull drops it when it comes with the last bytes.
type stream struct {
	ctx context.Context
	r   io.Reader
	n   int64
	err error
}

// Read returns the error of ctx when it is done, then the kept error, else reads r.
func (s *stream) Read(p []byte) (int, error) {
	// jscpd:ignore-start
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.r.Read(p)
	s.n += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = err
	}
	// jscpd:ignore-end
	return n, err
}

// file is the state of one path of the stream.
type file struct {
	name string   // cleaned path
	f    *os.File // file of Unpack while it is open, nil in Verify
	open bool     // between the first chunk of the file and its end chunk
	pos  int64    // offset the next chunk of data must have
	size int64    // end of the furthest data: the size of the file
	last int64    // stream offset of the last chunk of the file
	raw  string   // path of the last chunk of the file as written in the stream
}

// advance moves the position of the file to end, the end of the data just written.
func (f *file) advance(end int64) {
	f.pos = end
	f.size = max(f.size, end)
}

// header is the common part of a chunk.
type header struct {
	offset int64 // stream offset of the chunk
	flags  byte
	typ    byte
	path   string // path as written in the stream
}

// reader reads the chunks of one call of Unpack or Verify.
type reader struct {
	ctx    context.Context
	in     *stream
	format Format
	root   *os.Root            // directory of Unpack, nil in Verify
	files  map[string]*file    // cleaned path → file, closed files included
	dirs   map[string]struct{} // cleaned paths of the parents of the files
	order  []*file             // files in the order of their first chunk
	buf    []byte
	stats  Stats
	closed func(name string) // function of WithClosed, nil without it
	// functions of WithRenamed and WithRemoved, nil without them
	renamed func(from, to string)
	removed func(match func(name string) bool)
	stale   func(from, to string) // function of WithStaleEnd, nil without it
	// moved holds the paths of the last rename chunk until a chunk of data or a call of
	// stale.
	moved [2]string
}

// newReader returns a reader of r; a nil root makes it write nothing.
func newReader(ctx context.Context, r io.Reader, format Format, root *os.Root) *reader {
	return &reader{
		ctx: ctx, in: &stream{ctx: ctx, r: r}, format: format, root: root,
		files: map[string]*file{}, dirs: map[string]struct{}{},
		buf: make([]byte, bufSize),
	}
}

// run reads the stream and, on an error, closes the open files as they are.
func (x *reader) run() error {
	err := x.chunks()
	if err != nil {
		for _, f := range x.order {
			if f.f != nil {
				_ = f.f.Close()
				f.f = nil
			}
		}
	}
	return err
}

// chunks reads the chunks to the end of the stream and checks that every file ended.
func (x *reader) chunks() error {
	for {
		h, err := x.header()
		if errors.Is(err, io.EOF) {
			// A reader closed on cancel, as a pipe is, ends the stream early.
			if err := x.ctx.Err(); err != nil {
				return &ChunkError{Path: h.path, Offset: h.offset, Err: err}
			}
			break
		}
		if err != nil {
			return &ChunkError{Path: h.path, Offset: h.offset, Err: err}
		}
		if err := x.chunk(h); err != nil {
			return &ChunkError{Path: h.path, Offset: h.offset, Err: err}
		}
	}
	for _, f := range x.order {
		if f.open {
			return &ChunkError{Path: f.raw, Offset: f.last, Err: errUnclosed}
		}
	}
	return nil
}

// header reads the common part of the next chunk. io.EOF means that the stream ended
// before it, which is the normal end of a stream.
func (x *reader) header() (header, error) {
	h := header{offset: x.in.n}
	var fixed [14]byte
	n, err := io.ReadFull(x.in, fixed[:])
	if n == 0 && errors.Is(err, io.EOF) {
		return h, io.EOF
	}
	if err != nil {
		return h, x.readErr(err)
	}
	if string(fixed[:8]) != magic {
		return h, errMagic
	}
	h.flags, h.typ = fixed[8], fixed[9]
	size := binary.LittleEndian.Uint32(fixed[10:])
	if size >= maxPath {
		return h, fmt.Errorf("%w: %d bytes", errPathLength, size)
	}
	name := make([]byte, size)
	if err := x.read(name); err != nil {
		return h, err
	}
	h.path = string(name)
	return h, nil
}

// read fills p from the stream.
func (x *reader) read(p []byte) error {
	_, err := io.ReadFull(x.in, p)
	return x.readErr(err)
}

// readErr turns the end of the stream inside a chunk into errTruncated. The kept error of
// the source goes first, then the error of ctx: a reader closed on cancel, as a pipe is,
// ends the stream early.
func (x *reader) readErr(err error) error {
	if err == nil {
		return nil
	}
	if x.in.err != nil {
		return x.in.err
	}
	if err := x.ctx.Err(); err != nil {
		return err
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errTruncated
	}
	return err
}

// chunk reads the rest of the chunk h by its type and the format.
func (x *reader) chunk(h header) error {
	mariadb := x.format == MariaDB
	switch {
	case h.typ == typePayload:
		return x.payload(h)
	case h.typ == typeEnd:
		return x.end(h)
	case h.typ == typeS && !mariadb:
		return x.sparse(h)
	case h.typ == typeS:
		return x.seek(h)
	case h.typ == typeRename && mariadb:
		return x.rename(h)
	case h.typ == typeRemove && mariadb:
		return x.remove(h)
	case h.flags&flagIgnorable != 0:
		return x.skip(h)
	}
	return fmt.Errorf("%w %q", errType, h.typ)
}

// dataHead reads the length, the offset and the checksum of a chunk in the layout of P.
func (x *reader) dataHead() (int64, int64, uint32, error) {
	var b [20]byte
	if err := x.read(b[:]); err != nil {
		return 0, 0, 0, err
	}
	length, offset := binary.LittleEndian.Uint64(b[0:]), binary.LittleEndian.Uint64(b[8:])
	if length > math.MaxInt64 || offset > math.MaxInt64-length {
		return 0, 0, 0, fmt.Errorf("%w: offset %d, length %d", errLength, offset, length)
	}
	return int64(length), int64(offset), binary.LittleEndian.Uint32(b[16:]), nil
}

// payload writes the data of a chunk of type P at its offset.
func (x *reader) payload(h header) error {
	length, offset, sum, err := x.dataHead()
	if err != nil {
		return err
	}
	x.moved = [2]string{}
	f, err := x.target(h)
	if err != nil {
		return err
	}
	if offset != f.pos {
		return fmt.Errorf("%w: offset %d, expected %d", errOrder, offset, f.pos)
	}
	crc := crc32.NewIEEE()
	if err := x.data(f, offset, length, crc); err != nil {
		return err
	}
	if err := checksum(sum, crc); err != nil {
		return err
	}
	if length == 0 {
		// An empty write moves nothing and does not extend the file.
		return nil
	}
	f.advance(offset + length)
	return nil
}

// skip reads a chunk of an unknown type with the ignorable flag in the layout of P, as
// the programs do, checks its path and its sum and drops it.
func (x *reader) skip(h header) error {
	length, _, sum, err := x.dataHead()
	if err != nil {
		return err
	}
	if _, err := clean(h.path); err != nil {
		return err
	}
	crc := crc32.NewIEEE()
	if err := x.data(nil, 0, length, crc); err != nil {
		return err
	}
	return checksum(sum, crc)
}

// data reads length bytes of the data of a chunk into crc and, in Unpack, writes them to
// f at offset. ctx is checked by each read and again before each write.
func (x *reader) data(f *file, offset, length int64, crc hash.Hash32) error {
	for length > 0 {
		part := x.buf[:min(length, int64(len(x.buf)))]
		if err := x.read(part); err != nil {
			return err
		}
		if err := x.ctx.Err(); err != nil {
			return err
		}
		_, _ = crc.Write(part)
		if f != nil && f.f != nil {
			if _, err := f.f.WriteAt(part, offset); err != nil {
				return err
			}
		}
		offset += int64(len(part))
		length -= int64(len(part))
	}
	return nil
}

// checksum compares the sum of the stream with the computed one.
func checksum(want uint32, crc hash.Hash32) error {
	if got := crc.Sum32(); got != want {
		return fmt.Errorf("%w: stream %#x, computed %#x", errChecksum, want, got)
	}
	return nil
}

// sparse writes a sparse chunk of Percona: each pair of the map skips a hole and then
// takes the next part of the data. The sum covers the map and then the data.
func (x *reader) sparse(h header) error {
	var b [24]byte
	if err := x.read(b[:]); err != nil {
		return err
	}
	pairs := binary.LittleEndian.Uint32(b[0:])
	length, start := binary.LittleEndian.Uint64(b[4:]), binary.LittleEndian.Uint64(b[12:])
	sum := binary.LittleEndian.Uint32(b[20:])
	if pairs == 0 || pairs > maxPairs {
		return fmt.Errorf("%w: %d pairs", errSparseMap, pairs)
	}
	if start > math.MaxInt64 {
		return fmt.Errorf("%w: offset %d", errLength, start)
	}
	raw := make([]byte, 8*int(pairs))
	if err := x.read(raw); err != nil {
		return err
	}
	crc := crc32.NewIEEE()
	_, _ = crc.Write(raw)
	dense, end := uint64(0), start
	for i := 0; i < len(raw); i += 8 {
		n := uint64(binary.LittleEndian.Uint32(raw[i+4:]))
		dense += n
		end += uint64(binary.LittleEndian.Uint32(raw[i:])) + n
	}
	if dense != length {
		return fmt.Errorf("%w: data of %d bytes, map of %d", errSparseMap, length, dense)
	}
	if end > math.MaxInt64 {
		return fmt.Errorf("%w: offset %d, end %d", errLength, start, end)
	}
	f, err := x.target(h)
	if err != nil {
		return err
	}
	pos := int64(start)
	if pos != f.pos {
		return fmt.Errorf("%w: offset %d, expected %d", errOrder, pos, f.pos)
	}
	for i := 0; i < len(raw); i += 8 {
		pos += int64(binary.LittleEndian.Uint32(raw[i:]))
		n := int64(binary.LittleEndian.Uint32(raw[i+4:]))
		if err := x.data(f, pos, n, crc); err != nil {
			return err
		}
		pos += n
	}
	if err := checksum(sum, crc); err != nil {
		return err
	}
	f.advance(pos)
	return nil
}

// seek moves the position of a file of MariaDB: the next chunk of data starts there. A
// seek of a new path creates its file, as P does.
func (x *reader) seek(h header) error {
	var b [8]byte
	if err := x.read(b[:]); err != nil {
		return err
	}
	offset := binary.LittleEndian.Uint64(b[:])
	if offset > math.MaxInt64 {
		return fmt.Errorf("%w: offset %d", errLength, offset)
	}
	f, err := x.target(h)
	if err != nil {
		return err
	}
	f.pos = int64(offset)
	return nil
}

// end closes a file at its end chunk; a file without chunks of data is empty. The size
// is set because a trailing hole of a sparse chunk writes nothing.
func (x *reader) end(h header) error {
	if x.stale != nil && x.moved != [2]string{} {
		x.stale(x.moved[0], x.moved[1])
		x.moved = [2]string{}
	}
	f, err := x.target(h)
	if err != nil {
		return err
	}
	if f.size > math.MaxInt64-x.stats.Bytes {
		return fmt.Errorf("%w: files of more than %d bytes", errLength,
			int64(math.MaxInt64))
	}
	if f.f != nil {
		err := f.f.Truncate(f.size)
		if cerr := f.f.Close(); err == nil {
			err = cerr
		}
		f.f = nil
		if err != nil {
			return err
		}
	}
	f.open = false
	x.stats.Files++
	x.stats.Bytes += f.size
	if x.closed != nil {
		x.closed(f.name)
	}
	return nil
}

// target returns the open file of a chunk of P, S or E. The first chunk of a path
// creates the file; after its end chunk only P of MariaDB with the rewrite flag starts
// it anew.
func (x *reader) target(h header) (*file, error) {
	name, err := clean(h.path)
	if err != nil {
		return nil, err
	}
	f, known := x.files[name]
	if known && f.open {
		f.last, f.raw = h.offset, h.path
		return f, nil
	}
	// mbstream truncates only for the flags equal to the rewrite flag.
	rewrite := x.format == MariaDB && h.typ == typePayload && h.flags == flagRewrite
	if known && !rewrite {
		return nil, errClosed
	}
	if !known {
		if err := x.place(name); err != nil {
			return nil, err
		}
		f = &file{name: name}
	}
	if x.root != nil {
		flag := os.O_WRONLY | os.O_CREATE | os.O_EXCL
		if known {
			flag = os.O_WRONLY | os.O_TRUNC
		}
		if f.f, err = x.root.OpenFile(name, flag, 0o600); err != nil {
			return nil, err
		}
	}
	if known {
		x.stats.Files--
		x.stats.Bytes -= f.size
	} else {
		x.files[name] = f
		x.order = append(x.order, f)
	}
	f.open, f.pos, f.size, f.last, f.raw = true, 0, 0, h.offset, h.path
	return f, nil
}

// clean checks a path of the stream and drops its empty and . elements.
func clean(p string) (string, error) {
	switch {
	case p == "":
		return "", errEmptyPath
	case strings.Contains(p, "\x00"):
		return "", errNUL
	case strings.HasPrefix(p, "/"):
		return "", errAbsolute
	}
	elems := strings.Split(p, "/")
	kept := elems[:0]
	for _, e := range elems {
		if e == ".." {
			return "", errDotDot
		}
		if e != "" && e != "." {
			kept = append(kept, e)
		}
	}
	if len(kept) == 0 {
		return "", errRootPath
	}
	return strings.Join(kept, "/"), nil
}

// place checks that a new file at name fits the known tree – no file in place of a
// parent and no directory at name – and creates the missing parents in Unpack.
func (x *reader) place(name string) error {
	if _, ok := x.dirs[name]; ok {
		return errIsDir
	}
	dir := path.Dir(name)
	for d := dir; d != "."; d = path.Dir(d) {
		if _, ok := x.files[d]; ok {
			return errParentNotDir
		}
	}
	if dir != "." && x.root != nil {
		if err := x.root.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	for d := dir; d != "."; d = path.Dir(d) {
		x.dirs[d] = struct{}{}
	}
	return nil
}

// free returns an error unless the new path to of a rename of from is free on the disk. A
// file system that folds case can hold another file of the stream there, while from
// itself there is a change of the case only.
func (x *reader) free(from, to string) error {
	info, err := x.root.Lstat(to)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if old, err := x.root.Lstat(from); err == nil && os.SameFile(old, info) {
		return nil
	}
	return fs.ErrExist
}

// rename moves a closed file of MariaDB to the new path after the header of the chunk.
// A file the stream does not know is skipped, as mbstream does; a closed file at the new
// path is replaced.
func (x *reader) rename(h header) error {
	var b [4]byte
	if err := x.read(b[:]); err != nil {
		return err
	}
	size := binary.LittleEndian.Uint32(b[:])
	if size >= maxPath {
		return fmt.Errorf("%w: new path of %d bytes", errPathLength, size)
	}
	raw := make([]byte, size)
	if err := x.read(raw); err != nil {
		return err
	}
	from, err := clean(h.path)
	if err != nil {
		return err
	}
	to, err := clean(string(raw))
	if err != nil {
		return fmt.Errorf("new path %q: %w", raw, err)
	}
	if x.renamed != nil {
		x.renamed(from, to)
	}
	x.moved = [2]string{from, to}
	if _, ok := x.dirs[from]; ok {
		return errRenameDir
	}
	src, ok := x.files[from]
	if !ok {
		return nil
	}
	if src.open {
		return errOpen
	}
	if from == to {
		return nil
	}
	dst, replace := x.files[to]
	if replace && dst.open {
		return fmt.Errorf("new path %q: %w", to, errOpen)
	}
	if err := x.place(to); err != nil {
		return fmt.Errorf("new path %q: %w", to, err)
	}
	if !replace && x.root != nil {
		if err := x.free(from, to); err != nil {
			return fmt.Errorf("new path %q: %w", to, err)
		}
	}
	if x.root != nil {
		if err := x.root.Rename(from, to); err != nil {
			return err
		}
	}
	if replace {
		x.stats.Files--
		x.stats.Bytes -= dst.size
	}
	delete(x.files, from)
	src.name = to
	x.files[to] = src
	return nil
}

// selection is the set of paths of a remove chunk.
type selection struct {
	path   string // cleaned path, or the start of the paths for a trailing *
	prefix bool
}

// has reports whether name is in the selection: the path and everything under it, or
// every path that starts with the prefix.
func (s selection) has(name string) bool {
	if s.prefix {
		return strings.HasPrefix(name, s.path)
	}
	return name == s.path || strings.HasPrefix(name, s.path+"/")
}

// selectRemoved returns the selection of the path of a remove chunk. A trailing * takes
// every path in its directory whose name starts with the rest of the last element. A *
// with no directory and no name before it is an error: the programs remove only files
// and prefixes of a table, never the whole copy.
func selectRemoved(raw string) (selection, error) {
	rest, prefix := strings.CutSuffix(raw, "*")
	if !prefix {
		name, err := clean(raw)
		return selection{path: name}, err
	}
	if rest == "" {
		return selection{}, errEmptyPath
	}
	dir, base := path.Split(rest)
	if strings.Contains(base, "\x00") {
		return selection{}, errNUL
	}
	name := base
	if dir != "" {
		// A directory of only . elements is the top: "./a*" selects like "a*".
		d, err := clean(dir)
		switch {
		case errors.Is(err, errRootPath):
		case err != nil:
			return selection{}, err
		case base == "":
			name = d + "/"
		default:
			name = d + "/" + base
		}
	}
	if name == "" {
		return selection{}, errEmptyPath
	}
	return selection{path: name, prefix: true}, nil
}

// remove deletes the closed files of MariaDB in the selection of the chunk and the
// directories in it. Paths the stream does not know are skipped, as mbstream does.
func (x *reader) remove(h header) error {
	sel, err := selectRemoved(h.path)
	if err != nil {
		return err
	}
	if x.removed != nil {
		x.removed(sel.has)
	}
	var files, dirs []string
	for name := range x.files {
		if sel.has(name) {
			files = append(files, name)
		}
	}
	slices.Sort(files)
	for _, name := range files {
		if x.files[name].open {
			return fmt.Errorf("%q: %w", name, errOpen)
		}
	}
	for name := range x.dirs {
		if sel.has(name) {
			dirs = append(dirs, name)
		}
	}
	// A directory is removed after its files and its subdirectories, the deepest first.
	// jscpd:ignore-start
	slices.SortFunc(dirs, func(a, b string) int {
		if c := cmp.Compare(strings.Count(b, "/"), strings.Count(a, "/")); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	// jscpd:ignore-end
	for _, name := range files {
		if x.root != nil {
			if err := x.root.Remove(name); err != nil {
				return err
			}
		}
		x.stats.Files--
		x.stats.Bytes -= x.files[name].size
		delete(x.files, name)
	}
	for _, name := range dirs {
		if x.root != nil {
			if err := x.root.Remove(name); err != nil {
				return err
			}
		}
		delete(x.dirs, name)
	}
	return nil
}
