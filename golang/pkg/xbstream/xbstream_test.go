// cspell:ignore mbstream xbstream xtrabackup mariadb percona XBSTCK mysqld efgh

package xbstream

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// le32 and le64 return v in little-endian order.
func le32(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
func le64(v uint64) []byte { return binary.LittleEndian.AppendUint64(nil, v) }

// mkChunk returns a chunk: the common header with the path, then rest as it is.
func mkChunk(flags, typ byte, name string, rest ...[]byte) []byte {
	b := append([]byte("XBSTCK01"), flags, typ)
	b = append(b, le32(uint32(len(name)))...)
	b = append(b, name...)
	for _, r := range rest {
		b = append(b, r...)
	}
	return b
}

// mkData returns a chunk in the layout of P with the right checksum.
func mkData(flags, typ byte, name string, offset uint64, data string) []byte {
	return mkChunk(flags, typ, name, le64(uint64(len(data))), le64(offset),
		le32(crc32.ChecksumIEEE([]byte(data))), []byte(data))
}

// mkP returns a chunk of type P.
func mkP(name string, offset uint64, data string) []byte {
	return mkData(0, 'P', name, offset, data)
}

// mkE returns an end chunk.
func mkE(name string) []byte { return mkChunk(0, 'E', name) }

// mkSparse returns a sparse chunk of Percona with the map pairs {skip, len}.
func mkSparse(name string, offset uint64, pairs [][2]uint32, data string) []byte {
	var m []byte
	for _, p := range pairs {
		m = append(m, le32(p[0])...)
		m = append(m, le32(p[1])...)
	}
	sum := crc32.Update(crc32.ChecksumIEEE(m), crc32.IEEETable, []byte(data))
	return mkChunk(0, 'S', name, le32(uint32(len(pairs))), le64(uint64(len(data))),
		le64(offset), le32(sum), m, []byte(data))
}

// mkSeek returns a seek chunk of MariaDB.
func mkSeek(name string, offset uint64) []byte {
	return mkChunk(0, 'S', name, le64(offset))
}

// mkRename returns a rename chunk of MariaDB.
func mkRename(from, to string) []byte {
	return mkChunk(0, 'R', from, le32(uint32(len(to))), []byte(to))
}

// mkRemove returns a remove chunk of MariaDB.
func mkRemove(name string) []byte { return mkChunk(0, 'D', name) }

// join returns a function that returns the chunks joined.
func join(chunks ...[]byte) func(*testing.T) []byte {
	b := bytes.Join(chunks, nil)
	return func(*testing.T) []byte { return b }
}

// sample returns a function that reads a stream from testdata.
func sample(name string) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
}

// tree returns the regular files under dir: slash path → content.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		got[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// types counts the chunk types of a valid stream that has only P, S of Percona and E.
func types(t *testing.T, b []byte) map[byte]int {
	t.Helper()
	got := map[byte]int{}
	for len(b) > 0 {
		typ := b[9]
		b = b[14+int(binary.LittleEndian.Uint32(b[10:])):]
		switch typ {
		case 'P':
			b = b[20+int(binary.LittleEndian.Uint64(b)):]
		case 'S':
			pairs := int(binary.LittleEndian.Uint32(b))
			b = b[24+8*pairs+int(binary.LittleEndian.Uint64(b[4:])):]
		case 'E':
		default:
			t.Fatalf("chunk type %q", typ)
		}
		got[typ]++
	}
	return got
}

// checkSample checks an unpacked sample: Stats match the files, Verify returns the same
// Stats, the copy has backup-my.cnf, and the sample has sparse chunks when wanted.
func checkSample(name string, f Format, sparse bool) func(*testing.T, string, Stats) {
	return func(t *testing.T, dir string, got Stats) {
		files := tree(t, dir)
		var size int64
		for _, c := range files {
			size += int64(len(c))
		}
		if want := (Stats{Files: int64(len(files)), Bytes: size}); got != want {
			t.Errorf("Unpack() = %+v, files on disk %+v", got, want)
		}
		if !strings.Contains(files["backup-my.cnf"], "[mysqld]") {
			t.Errorf("backup-my.cnf = %q", files["backup-my.cnf"])
		}
		b := sample(name)(t)
		v, err := Verify(context.Background(), bytes.NewReader(b), WithFormat(f))
		if err != nil || v != got {
			t.Errorf("Verify() = %+v, %v; want %+v", v, err, got)
		}
		if n := types(t, b)['S']; (n > 0) != sparse {
			t.Errorf("sparse chunks = %d, want them %v", n, sparse)
		}
	}
}

// cancelReader cancels ctx once at bytes of r are read.
type cancelReader struct {
	r      io.Reader
	at, n  int64
	cancel context.CancelFunc
}

func (c *cancelReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n >= c.at {
		c.cancel()
	}
	return n, err
}

// errFail is the usual error of failReader.
var errFail = errors.New("read failed")

// failReader returns err with the read that reaches at bytes and io.EOF after it, so the
// error comes together with the last bytes.
type failReader struct {
	r     io.Reader
	n, at int64
	err   error
	done  bool
}

func (f *failReader) Read(p []byte) (int, error) {
	if f.done {
		return 0, io.EOF
	}
	n, err := f.r.Read(p[:min(int64(len(p)), f.at-f.n)])
	f.n += int64(n)
	if f.n >= f.at {
		f.done = true
		return n, f.err
	}
	return n, err
}

// eofReader cancels ctx when r reports its end, as a pipe closed on cancel does.
type eofReader struct {
	r      io.Reader
	cancel context.CancelFunc
}

func (e *eofReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if errors.Is(err, io.EOF) {
		e.cancel()
	}
	return n, err
}

// foldingDir is a prepare function of TestUnpack: it skips the test unless the file
// system of dir folds the case of names.
func foldingDir(t *testing.T, dir string) string {
	probe := filepath.Join(dir, "P")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, missing := os.Lstat(filepath.Join(dir, "p"))
	if err := os.Remove(probe); err != nil {
		t.Fatal(err)
	}
	if missing != nil {
		t.Skip("the file system keeps the case of names")
	}
	return dir
}

// linkTo returns a prepare function of TestUnpack: it makes a symbolic link to an empty
// directory in dir and returns the path of the link with suffix.
func linkTo(suffix string) func(*testing.T, string) string {
	return func(t *testing.T, dir string) string {
		link := filepath.Join(dir, "link")
		if err := os.Symlink(t.TempDir(), link); err != nil {
			t.Fatal(err)
		}
		return link + suffix
	}
}

func TestUnpack(t *testing.T) {
	big := strings.Repeat("z", 100<<10)
	head := bytes.Join([][]byte{mkP("a", 0, "0123456789"), mkE("a")}, nil)
	two := bytes.Join([][]byte{mkP("a", 0, "ab"), mkE("a")}, nil)
	type args struct {
		stream   func(*testing.T) []byte
		format   Format                                // 0 means Percona
		opts     func(dir string) []Option             // nil means WithDir and WithFormat
		prepare  func(t *testing.T, dir string) string // returns the directory to use
		cancelAt int64                                 // cancel ctx after this many bytes
		canceled bool                                  // cancel ctx before the call
		failAt   int64                                 // fail the read reaching this byte
		failErr  error                                 // error of failAt, nil: errFail
		atEOF    bool                                  // cancel ctx at the end of r
	}
	tests := []struct {
		name       string
		args       args
		want       Stats
		wantErr    error
		chunk      bool // the error is *ChunkError with wantPath and wantOffset
		wantPath   string
		wantOffset int64
		wantTree   map[string]string // nil: not checked
		anyStats   bool              // Stats are checked by check
		check      func(t *testing.T, dir string, got Stats)
	}{
		{
			name: "interleaved files",
			args: args{stream: join(mkP("a", 0, "ab"), mkP("b/c", 0, "xy"),
				mkP("a", 2, "cd"), mkE("b/c"), mkE("a"))},
			want:     Stats{Files: 2, Bytes: 6},
			wantTree: map[string]string{"a": "abcd", "b/c": "xy"},
			check: func(t *testing.T, dir string, _ Stats) {
				for name, mode := range map[string]fs.FileMode{"a": 0o600, "b": 0o700} {
					info, err := os.Stat(filepath.Join(dir, name))
					if err != nil || info.Mode().Perm() != mode {
						t.Errorf("mode of %s = %v, %v; want %v", name, info, err, mode)
					}
				}
			},
		},
		{
			name:     "empty file",
			args:     args{stream: join(mkE("e"))},
			want:     Stats{Files: 1},
			wantTree: map[string]string{"e": ""},
		},
		{
			name:     "empty stream",
			args:     args{stream: join()},
			wantTree: map[string]string{},
		},
		{
			name:     "dot elements",
			args:     args{stream: join(mkP("./x/./y", 0, "1"), mkE("x//y"))},
			want:     Stats{Files: 1, Bytes: 1},
			wantTree: map[string]string{"x/y": "1"},
		},
		{
			name:     "dot dot",
			args:     args{stream: join(mkP("a/../b", 0, "1"), mkE("a/../b"))},
			wantErr:  errDotDot,
			chunk:    true,
			wantPath: "a/../b",
			wantTree: map[string]string{},
		},
		{
			name:     "absolute path",
			args:     args{stream: join(mkP("/etc/x", 0, "1"))},
			wantErr:  errAbsolute,
			chunk:    true,
			wantPath: "/etc/x",
			wantTree: map[string]string{},
		},
		{
			name:     "NUL byte",
			args:     args{stream: join(mkP("a\x00b", 0, "1"))},
			wantErr:  errNUL,
			chunk:    true,
			wantPath: "a\x00b",
		},
		{
			name:     "path of the directory",
			args:     args{stream: join(mkE("./"))},
			wantErr:  errRootPath,
			chunk:    true,
			wantPath: "./",
		},
		{
			name:    "empty path",
			args:    args{stream: join(mkE(""))},
			wantErr: errEmptyPath,
			chunk:   true,
		},
		{
			name:    "path of 512 bytes",
			args:    args{stream: join(mkE(strings.Repeat("a", 512)))},
			wantErr: errPathLength,
			chunk:   true,
		},
		{
			name: "checksum",
			args: args{stream: join(mkChunk(0, 'P', "a", le64(2), le64(0), le32(1),
				[]byte("ab")))},
			wantErr:  errChecksum,
			chunk:    true,
			wantPath: "a",
		},
		{
			name:    "wrong magic",
			args:    args{stream: join([]byte("XBSTCK02"), mkE("a")[8:])},
			wantErr: errMagic,
			chunk:   true,
		},
		{
			name:    "cut in the header",
			args:    args{stream: join(mkE("a")[:5])},
			wantErr: errTruncated,
			chunk:   true,
		},
		{
			name:     "cut in the data",
			args:     args{stream: join(mkP("a", 0, "abcdef")[:40])},
			wantErr:  errTruncated,
			chunk:    true,
			wantPath: "a",
		},
		{
			name:       "cut after a chunk",
			args:       args{stream: join(two, []byte("XBS"))},
			want:       Stats{Files: 1, Bytes: 2},
			wantErr:    errTruncated,
			chunk:      true,
			wantOffset: int64(len(two)),
		},
		{
			name:     "no end chunk",
			args:     args{stream: join(mkP("a", 0, "ab"))},
			wantErr:  errUnclosed,
			chunk:    true,
			wantPath: "a",
		},
		{
			name:       "no end chunk of a path with dots",
			args:       args{stream: join(mkP("db/a", 0, "ab"), mkP("./db/a", 2, "c"))},
			wantErr:    errUnclosed,
			chunk:      true,
			wantPath:   "./db/a",
			wantOffset: int64(len(mkP("db/a", 0, "ab"))),
		},
		{
			name:     "offset ahead",
			args:     args{stream: join(mkP("a", 2, "cd"))},
			wantErr:  errOrder,
			chunk:    true,
			wantPath: "a",
		},
		{
			name:       "offset with a gap",
			args:       args{stream: join(mkP("a", 0, "ab"), mkP("a", 3, "d"))},
			wantErr:    errOrder,
			chunk:      true,
			wantPath:   "a",
			wantOffset: int64(len(mkP("a", 0, "ab"))),
		},
		{
			name:       "chunk after the end",
			args:       args{stream: join(two, mkP("a", 0, "cd"))},
			want:       Stats{Files: 1, Bytes: 2},
			wantErr:    errClosed,
			chunk:      true,
			wantPath:   "a",
			wantOffset: int64(len(two)),
		},
		{
			name:     "unknown type",
			args:     args{stream: join(mkData(0, 'X', "z", 0, "junk"))},
			wantErr:  errType,
			chunk:    true,
			wantPath: "z",
		},
		{
			name:     "unknown type with the ignorable flag",
			args:     args{stream: join(mkData(1, 'X', "z", 0, "junk"), two)},
			want:     Stats{Files: 1, Bytes: 2},
			wantTree: map[string]string{"a": "ab"},
		},
		{
			name:     "ignorable chunk with a dot dot path",
			args:     args{stream: join(mkData(1, 'X', "../z", 0, "junk"))},
			wantErr:  errDotDot,
			chunk:    true,
			wantPath: "../z",
		},
		{
			name: "ignorable chunk with a wrong sum",
			args: args{stream: join(mkChunk(1, 'X', "z", le64(4), le64(0), le32(0),
				[]byte("junk")))},
			wantErr:  errChecksum,
			chunk:    true,
			wantPath: "z",
		},
		{
			name: "sparse chunk",
			args: args{stream: join(mkSparse("s", 0, [][2]uint32{{0, 4}, {4092, 4}},
				"abcdefgh"), mkE("s"))},
			want: Stats{Files: 1, Bytes: 4100},
			wantTree: map[string]string{
				"s": "abcd" + strings.Repeat("\x00", 4092) + "efgh",
			},
		},
		{
			name: "sparse chunk with a trailing hole",
			args: args{stream: join(mkSparse("s", 0, [][2]uint32{{0, 4}, {12, 0}},
				"abcd"), mkE("s"))},
			want:     Stats{Files: 1, Bytes: 16},
			wantTree: map[string]string{"s": "abcd" + strings.Repeat("\x00", 12)},
		},
		{
			name: "sparse map against the length",
			args: args{stream: join(mkChunk(0, 'S', "s", le32(1), le64(5), le64(0),
				le32(0), le32(0), le32(4), []byte("abcde")))},
			wantErr:  errSparseMap,
			chunk:    true,
			wantPath: "s",
		},
		{
			name:     "empty sparse map",
			args:     args{stream: join(mkSparse("s", 0, nil, ""))},
			wantErr:  errSparseMap,
			chunk:    true,
			wantPath: "s",
		},
		{
			name: "sparse chunk with a wrong sum",
			args: args{stream: join(mkChunk(0, 'S', "s", le32(1), le64(4), le64(0),
				le32(0), le32(0), le32(4), []byte("abcd")))},
			wantErr:  errChecksum,
			chunk:    true,
			wantPath: "s",
		},
		{
			name:     "sparse chunk at a wrong offset",
			args:     args{stream: join(mkSparse("s", 4, [][2]uint32{{0, 4}}, "abcd"))},
			wantErr:  errOrder,
			chunk:    true,
			wantPath: "s",
		},
		{
			name: "sparse map over the limit",
			args: args{stream: join(mkChunk(0, 'S', "s", le32(maxPairs+1), le64(0),
				le64(0), le32(0)))},
			wantErr:  errSparseMap,
			chunk:    true,
			wantPath: "s",
		},
		{
			name:       "rename chunk in Percona",
			args:       args{stream: join(two, mkRename("a", "b"))},
			want:       Stats{Files: 1, Bytes: 2},
			wantErr:    errType,
			chunk:      true,
			wantPath:   "a",
			wantOffset: int64(len(two)),
		},
		{
			name: "seek",
			args: args{stream: join(mkP("a", 0, "abcdef"), mkSeek("a", 2),
				mkP("a", 2, "XY"), mkE("a")), format: MariaDB},
			want:     Stats{Files: 1, Bytes: 6},
			wantTree: map[string]string{"a": "abXYef"},
		},
		{
			name: "empty payload after a seek",
			args: args{stream: join(mkP("a", 0, "ab"), mkSeek("a", 100),
				mkP("a", 100, ""), mkE("a")), format: MariaDB},
			want:     Stats{Files: 1, Bytes: 2},
			wantTree: map[string]string{"a": "ab"},
		},
		{
			name: "rename",
			args: args{stream: join(mkP("a", 0, "x"), mkE("a"), mkRename("a", "d/b")),
				format: MariaDB},
			want:     Stats{Files: 1, Bytes: 1},
			wantTree: map[string]string{"d/b": "x"},
		},
		{
			name: "rename of an open file",
			args: args{stream: join(mkP("a", 0, "x"), mkRename("a", "b")),
				format: MariaDB},
			wantErr:    errOpen,
			chunk:      true,
			wantPath:   "a",
			wantOffset: int64(len(mkP("a", 0, "x"))),
		},
		{
			name: "rename to a dot dot path",
			args: args{stream: join(mkP("a", 0, "x"), mkE("a"), mkRename("a", "../b")),
				format: MariaDB},
			want:       Stats{Files: 1, Bytes: 1},
			wantErr:    errDotDot,
			chunk:      true,
			wantPath:   "a",
			wantOffset: int64(len(mkP("a", 0, "x")) + len(mkE("a"))),
			wantTree:   map[string]string{"a": "x"},
		},
		{
			name:     "rename of an unknown file",
			args:     args{stream: join(mkRename("z", "y")), format: MariaDB},
			wantTree: map[string]string{},
		},
		{
			name: "rename over a file",
			args: args{stream: join(mkP("a", 0, "1"), mkE("a"), mkP("b", 0, "22"),
				mkE("b"), mkRename("a", "b")), format: MariaDB},
			want:     Stats{Files: 1, Bytes: 1},
			wantTree: map[string]string{"b": "1"},
		},
		{
			name: "rename over a file of another case",
			args: args{stream: join(mkP("A", 0, "1"), mkE("A"), mkP("B", 0, "2"),
				mkE("B"), mkRename("A", "b")), format: MariaDB, prepare: foldingDir},
			want:       Stats{Files: 2, Bytes: 2},
			wantErr:    fs.ErrExist,
			chunk:      true,
			wantPath:   "A",
			wantOffset: 2 * int64(len(mkP("A", 0, "1"))+len(mkE("A"))),
			wantTree:   map[string]string{"A": "1", "B": "2"},
		},
		{
			name: "rename to another case of the name",
			args: args{stream: join(mkP("A", 0, "1"), mkE("A"), mkRename("A", "a")),
				format: MariaDB, prepare: foldingDir},
			want:     Stats{Files: 1, Bytes: 1},
			wantTree: map[string]string{"a": "1"},
		},
		{
			name:     "remove a file",
			args:     args{stream: join(two, mkRemove("a")), format: MariaDB},
			wantTree: map[string]string{},
		},
		{
			name: "remove of unknown paths",
			args: args{stream: join(two, mkRemove("z"), mkRemove("db/q*")),
				format: MariaDB},
			want:     Stats{Files: 1, Bytes: 2},
			wantTree: map[string]string{"a": "ab"},
		},
		{
			name: "remove by prefix at the top with a dot",
			args: args{stream: join(two, mkP("b", 0, "1"), mkE("b"), mkRemove("./a*")),
				format: MariaDB},
			want:     Stats{Files: 1, Bytes: 1},
			wantTree: map[string]string{"b": "1"},
		},
		{
			name: "remove by prefix",
			args: args{stream: join(mkP("db/t#P#p0", 0, "0"), mkE("db/t#P#p0"),
				mkP("db/t#P#p1", 0, "1"), mkE("db/t#P#p1"), mkP("db/u", 0, "u"),
				mkE("db/u"), mkRemove("db/t#P#*")), format: MariaDB},
			want:     Stats{Files: 1, Bytes: 1},
			wantTree: map[string]string{"db/u": "u"},
		},
		{
			name: "remove a directory",
			args: args{stream: join(mkP("db/x", 0, "x"), mkE("db/x"), mkRemove("db")),
				format: MariaDB},
			wantTree: map[string]string{},
			check: func(t *testing.T, dir string, _ Stats) {
				_, err := os.Lstat(filepath.Join(dir, "db"))
				if !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("db after remove: %v", err)
				}
			},
		},
		{
			name: "remove an open file",
			args: args{stream: join(mkP("a", 0, "x"), mkRemove("a")),
				format: MariaDB},
			wantErr:    errOpen,
			chunk:      true,
			wantPath:   "a",
			wantOffset: int64(len(mkP("a", 0, "x"))),
		},
		{
			name: "rewrite flag",
			args: args{stream: join(mkP("a", 0, "old!"), mkE("a"),
				mkData(2, 'P', "a", 0, "new"), mkE("a")), format: MariaDB},
			want:     Stats{Files: 1, Bytes: 3},
			wantTree: map[string]string{"a": "new"},
		},
		{
			name: "rewrite flag with another flag",
			args: args{stream: join(two, mkData(3, 'P', "a", 0, "new"), mkE("a")),
				format: MariaDB},
			want:       Stats{Files: 1, Bytes: 2},
			wantErr:    errClosed,
			chunk:      true,
			wantPath:   "a",
			wantOffset: int64(len(two)),
		},
		{
			name: "rewrite flag in Percona",
			args: args{stream: join(two, mkData(2, 'P', "a", 0, "new"),
				mkE("a"))},
			want:       Stats{Files: 1, Bytes: 2},
			wantErr:    errClosed,
			chunk:      true,
			wantPath:   "a",
			wantOffset: int64(len(two)),
		},
		{
			name:       "file under a file",
			args:       args{stream: join(two, mkP("a/b", 0, "1"))},
			want:       Stats{Files: 1, Bytes: 2},
			wantErr:    errParentNotDir,
			chunk:      true,
			wantPath:   "a/b",
			wantOffset: int64(len(two)),
		},
		{
			name: "file over a directory",
			args: args{stream: join(mkP("a/b", 0, "1"), mkE("a/b"),
				mkP("a", 0, "1"))},
			want:       Stats{Files: 1, Bytes: 1},
			wantErr:    errIsDir,
			chunk:      true,
			wantPath:   "a",
			wantOffset: int64(len(mkP("a/b", 0, "1")) + len(mkE("a/b"))),
		},
		{
			name: "directory not empty",
			args: args{stream: join(two), prepare: func(t *testing.T,
				dir string) string {
				if err := os.WriteFile(filepath.Join(dir, "x"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				return dir
			}},
			wantErr: errNotEmpty,
		},
		{
			name:    "directory is a link",
			args:    args{stream: join(two), prepare: linkTo("/")},
			wantErr: errDirLink,
		},
		{
			name:    "directory is a link with a trailing dot",
			args:    args{stream: join(two), prepare: linkTo("/.")},
			wantErr: errDirLink,
		},
		{
			name:    "directory is a link with a dot and a slash",
			args:    args{stream: join(two), prepare: linkTo("/./")},
			wantErr: errDirLink,
		},
		{
			name:    "directory is a link without a suffix",
			args:    args{stream: join(two), prepare: linkTo("")},
			wantErr: errDirLink,
		},
		{
			// The lexical parent dir/dest is not empty, while the system resolves ..
			// after the link and finds the empty target/dest.
			name: "dot dot after a link",
			args: args{stream: join(two), prepare: func(t *testing.T,
				dir string) string {
				target := t.TempDir()
				for _, d := range []string{
					filepath.Join(target, "sub"), filepath.Join(target, "dest"),
					filepath.Join(dir, "dest"),
				} {
					if err := os.Mkdir(d, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				x := filepath.Join(dir, "dest", "x")
				if err := os.WriteFile(x, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(dir, "link")
				if err := os.Symlink(filepath.Join(target, "sub"), link); err != nil {
					t.Fatal(err)
				}
				return link + "/../dest"
			}},
			want:     Stats{Files: 1, Bytes: 2},
			wantTree: map[string]string{"a": "ab"},
		},
		{
			name: "no directory",
			args: args{stream: join(two),
				opts: func(string) []Option { return nil }},
			wantErr: errNoDir,
		},
		{
			name: "no format",
			args: args{stream: join(two), opts: func(dir string) []Option {
				return []Option{WithDir(dir)}
			}},
			wantErr: errNoFormat,
		},
		{
			name: "unknown format",
			args: args{stream: join(two), opts: func(dir string) []Option {
				return []Option{WithDir(dir), WithFormat(3)}
			}},
			wantErr: errBadFormat,
		},
		{
			name:     "canceled before the call",
			args:     args{stream: join(two), canceled: true},
			wantErr:  context.Canceled,
			chunk:    true,
			wantTree: map[string]string{},
		},
		{
			name: "canceled in the data",
			args: args{stream: join(head, mkP("b", 0, big), mkE("b")),
				cancelAt: int64(len(head)) + 36},
			want:       Stats{Files: 1, Bytes: 10},
			wantErr:    context.Canceled,
			chunk:      true,
			wantPath:   "b",
			wantOffset: int64(len(head)),
			wantTree:   map[string]string{"a": "0123456789", "b": ""},
		},
		{
			name:       "read error with the last bytes",
			args:       args{stream: join(two), failAt: int64(len(two))},
			want:       Stats{Files: 1, Bytes: 2},
			wantErr:    errFail,
			chunk:      true,
			wantOffset: int64(len(two)),
			wantTree:   map[string]string{"a": "ab"},
		},
		{
			name:       "canceled at the end of the stream",
			args:       args{stream: join(two), atEOF: true},
			want:       Stats{Files: 1, Bytes: 2},
			wantErr:    context.Canceled,
			chunk:      true,
			wantOffset: int64(len(two)),
			wantTree:   map[string]string{"a": "ab"},
		},
		{
			name:    "canceled in the header",
			args:    args{stream: join(mkE("a")[:5]), atEOF: true},
			wantErr: context.Canceled,
			chunk:   true,
		},
		{
			name:     "canceled in the data of a chunk",
			args:     args{stream: join(mkP("a", 0, "abcdef")[:40]), atEOF: true},
			wantErr:  context.Canceled,
			chunk:    true,
			wantPath: "a",
		},
		{
			name: "unexpected end of the source with the last bytes",
			args: args{stream: join(two), failAt: int64(len(two)),
				failErr: io.ErrUnexpectedEOF},
			want:       Stats{Files: 1, Bytes: 2},
			wantErr:    io.ErrUnexpectedEOF,
			chunk:      true,
			wantOffset: int64(len(two)),
			wantTree:   map[string]string{"a": "ab"},
		},
		{
			name:     "sample of xtrabackup 8.4",
			args:     args{stream: sample("percona-8.4.stream")},
			anyStats: true,
			check:    checkSample("percona-8.4.stream", Percona, true),
		},
		{
			name:     "sample of mariadb-backup 10.11",
			args:     args{stream: sample("mariadb-10.11.stream"), format: MariaDB},
			anyStats: true,
			check:    checkSample("mariadb-10.11.stream", MariaDB, false),
		},
		{
			name:     "sample of mariadb-backup 11.8",
			args:     args{stream: sample("mariadb-11.8.stream"), format: MariaDB},
			anyStats: true,
			check:    checkSample("mariadb-11.8.stream", MariaDB, false),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.args.prepare != nil {
				dir = tt.args.prepare(t, dir)
			}
			opts := []Option{WithDir(dir), WithFormat(cmp.Or(tt.args.format, Percona))}
			if tt.args.opts != nil {
				opts = tt.args.opts(dir)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.args.canceled {
				cancel()
			}
			var r io.Reader = bytes.NewReader(tt.args.stream(t))
			if tt.args.cancelAt > 0 {
				r = &cancelReader{r: r, at: tt.args.cancelAt, cancel: cancel}
			}
			if tt.args.failAt > 0 {
				err := tt.args.failErr
				if err == nil {
					err = errFail
				}
				r = &failReader{r: r, at: tt.args.failAt, err: err}
			}
			if tt.args.atEOF {
				r = &eofReader{r: r, cancel: cancel}
			}
			got, err := Unpack(ctx, r, opts...)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Unpack() error = %v, wantErr %v", err, tt.wantErr)
			}
			var ce *ChunkError
			if isChunk := errors.As(err, &ce); isChunk != tt.chunk {
				t.Fatalf("Unpack() error = %v, *ChunkError %v", err, tt.chunk)
			}
			if tt.chunk && (ce.Path != tt.wantPath || ce.Offset != tt.wantOffset) {
				t.Errorf("ChunkError path %q, offset %d; want %q, %d",
					ce.Path, ce.Offset, tt.wantPath, tt.wantOffset)
			}
			if !tt.anyStats && got != tt.want {
				t.Errorf("Unpack() = %+v, want %+v", got, tt.want)
			}
			if tt.wantTree != nil {
				if files := tree(t, dir); !reflect.DeepEqual(files, tt.wantTree) {
					t.Errorf("files = %q, want %q", files, tt.wantTree)
				}
			}
			if tt.check != nil {
				tt.check(t, dir, got)
			}
		})
	}
}

func TestVerify(t *testing.T) {
	two := bytes.Join([][]byte{mkP("a", 0, "ab"), mkE("a")}, nil)
	type args struct {
		stream []byte
		opts   []Option
	}
	tests := []struct {
		name    string
		args    args
		want    Stats
		wantErr error
	}{
		{
			name: "interleaved files",
			args: args{stream: join(mkP("a", 0, "ab"), mkP("b/c", 0, "xy"),
				mkP("a", 2, "cd"), mkE("b/c"), mkE("a"))(t),
				opts: []Option{WithFormat(Percona)}},
			want: Stats{Files: 2, Bytes: 6},
		},
		{
			name: "sparse chunk",
			args: args{stream: join(mkSparse("s", 0, [][2]uint32{{0, 4}, {4092, 4}},
				"abcdefgh"), mkE("s"))(t), opts: []Option{WithFormat(Percona)}},
			want: Stats{Files: 1, Bytes: 4100},
		},
		{
			name: "rename and remove",
			args: args{stream: join(two, mkRename("a", "b"), mkP("c", 0, "123"),
				mkE("c"), mkRemove("b"))(t), opts: []Option{WithFormat(MariaDB)}},
			want: Stats{Files: 1, Bytes: 3},
		},
		{
			name: "checksum",
			args: args{stream: mkChunk(0, 'P', "a", le64(2), le64(0), le32(1),
				[]byte("ab")),
				opts: []Option{WithFormat(Percona)}},
			wantErr: errChecksum,
		},
		{
			name:    "cut stream",
			args:    args{stream: two[:len(two)-3], opts: []Option{WithFormat(Percona)}},
			want:    Stats{},
			wantErr: errTruncated,
		},
		{
			name:    "no end chunk",
			args:    args{stream: mkP("a", 0, "ab"), opts: []Option{WithFormat(Percona)}},
			wantErr: errUnclosed,
		},
		{
			name:    "dot dot",
			args:    args{stream: mkE("../a"), opts: []Option{WithFormat(MariaDB)}},
			wantErr: errDotDot,
		},
		{
			name: "file under a file",
			args: args{stream: join(two, mkE("a/b"))(t),
				opts: []Option{WithFormat(Percona)}},
			want:    Stats{Files: 1, Bytes: 2},
			wantErr: errParentNotDir,
		},
		{
			name: "directory given",
			args: args{stream: two,
				opts: []Option{WithFormat(Percona), WithDir(t.TempDir())}},
			wantErr: errVerifyDir,
		},
		{
			name: "empty directory given",
			args: args{stream: two,
				opts: []Option{WithFormat(Percona), WithDir("")}},
			wantErr: errVerifyDir,
		},
		{
			name: "sizes over the limit",
			args: args{stream: join(mkSeek("a", 1<<62-1), mkP("a", 1<<62-1, "x"),
				mkE("a"), mkSeek("b", 1<<62-1), mkP("b", 1<<62-1, "x"), mkE("b"))(t),
				opts: []Option{WithFormat(MariaDB)}},
			want:    Stats{Files: 1, Bytes: 1 << 62},
			wantErr: errLength,
		},
		{
			name:    "no format",
			args:    args{stream: two},
			wantErr: errNoFormat,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Verify(context.Background(), bytes.NewReader(tt.args.stream),
				tt.args.opts...)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Verify() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Verify() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestVerify_nilReader(t *testing.T) {
	_, err := Verify(context.Background(), nil, WithFormat(Percona))
	if !errors.Is(err, errNoReader) {
		t.Errorf("Verify() error = %v, want %v", err, errNoReader)
	}
}

func TestWithClosed(t *testing.T) {
	rewritten := bytes.Join([][]byte{mkP("a", 0, "ab"), mkP("./b//c", 0, "x"), mkE("a"),
		mkE("./b//c"), mkRename("a", "d"), mkData(2, 'P', "d", 0, "yz"), mkE("d")}, nil)
	open := bytes.Join([][]byte{mkE("a"), mkP("b", 0, "x")}, nil)
	type args struct {
		stream []byte
	}
	tests := []struct {
		name    string
		args    args
		want    []string
		wantErr error
	}{
		{
			name: "closed and rewritten files",
			args: args{stream: rewritten},
			want: []string{"a", "b/c", "d"},
		},
		{
			name:    "file without its end chunk",
			args:    args{stream: open},
			want:    []string{"a"},
			wantErr: errUnclosed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var verified, unpacked []string
			_, err := Verify(context.Background(), bytes.NewReader(tt.args.stream),
				WithFormat(MariaDB),
				WithClosed(func(name string) { verified = append(verified, name) }))
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("Verify() error = %v, wantErr %v", err, tt.wantErr)
			}
			_, err = Unpack(context.Background(), bytes.NewReader(tt.args.stream),
				WithFormat(MariaDB), WithDir(t.TempDir()),
				WithClosed(func(name string) { unpacked = append(unpacked, name) }))
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("Unpack() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(verified, tt.want) || !reflect.DeepEqual(unpacked, tt.want) {
				t.Errorf("WithClosed() in Verify = %q, in Unpack = %q, want %q", verified,
					unpacked, tt.want)
			}
		})
	}
}

func TestWithRenamed(t *testing.T) {
	type args struct {
		stream []byte
	}
	tests := []struct {
		name    string
		args    args
		want    []string // calls of the functions: R with the paths, D with those removed
		wantErr error
	}{
		{
			name: "known and unknown files",
			args: args{stream: bytes.Join([][]byte{mkE("a"), mkRename("./a", "d//b"),
				mkRename("x", "d/y"), mkRemove("d/y"), mkRemove("d/*")}, nil)},
			want: []string{"R a d/b", "R x d/y", "D d/y", "D d/b d/y"},
		},
		{
			name:    "bad new path",
			args:    args{stream: mkRename("a", "../b")},
			wantErr: errDotDot,
		},
		{
			name:    "bad path to remove",
			args:    args{stream: mkRemove("*")},
			wantErr: errEmptyPath,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			opts := []Option{WithFormat(MariaDB),
				WithRenamed(func(from, to string) { calls = append(calls, "R "+from+" "+to) }),
				WithRemoved(func(match func(name string) bool) {
					call := "D"
					for _, name := range []string{"a", "d/b", "d/y"} {
						if match(name) {
							call += " " + name
						}
					}
					calls = append(calls, call)
				})}
			_, err := Verify(context.Background(), bytes.NewReader(tt.args.stream), opts...)
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("Verify() error = %v, wantErr %v", err, tt.wantErr)
			}
			verified := calls
			calls = nil
			_, err = Unpack(context.Background(), bytes.NewReader(tt.args.stream),
				append(opts, WithDir(t.TempDir()))...)
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("Unpack() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(verified, tt.want) || !reflect.DeepEqual(calls, tt.want) {
				t.Errorf("calls in Verify = %q, in Unpack = %q, want %q", verified, calls,
					tt.want)
			}
		})
	}
}

func TestWithStaleEnd(t *testing.T) {
	rename, data := mkRename("d/a.MAD", "d//b.MAD"), mkP("d/x", 0, "x")
	end, closed := mkE("d/y"), mkE("d/x") // closed ends the file of data
	moved := []string{"d/a.MAD -> d/b.MAD"}
	type args struct {
		chunks [][]byte
	}
	tests := []struct {
		name string
		args args
		want []string // calls of the function
	}{
		{name: "rename and end", args: args{[][]byte{rename, end}}, want: moved},
		{name: "remove between", args: args{[][]byte{rename, mkRemove("d/b.MAD"), end}},
			want: moved},
		{name: "seek between", args: args{[][]byte{rename, mkSeek("d/y", 0), end}},
			want: moved},
		{name: "data between", args: args{[][]byte{rename, data, end, closed}}},
		{name: "empty rewrite between", args: args{[][]byte{mkP("d/w", 0, "w"), mkE("d/w"),
			rename, mkData(flagRewrite, 'P', "d/w", 0, ""), end, mkE("d/w")}}},
		{name: "remove and data between",
			args: args{[][]byte{rename, mkRemove("d/b.MAD"), data, end, closed}}},
		{name: "once for two ends", args: args{[][]byte{rename, end, mkE("d/x")}},
			want: moved},
		{name: "last of two renames",
			args: args{[][]byte{rename, mkRename("d/c.MYD", "d/e.MYD"), end}},
			want: []string{"d/c.MYD -> d/e.MYD"}},
		{name: "end before the rename", args: args{[][]byte{end, rename}}},
		{name: "no rename", args: args{[][]byte{data, end, closed}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := bytes.Join(tt.args.chunks, nil)
			var calls []string
			opts := []Option{WithFormat(MariaDB), WithStaleEnd(func(from, to string) {
				calls = append(calls, from+" -> "+to)
			})}
			if _, err := Verify(context.Background(), bytes.NewReader(b), opts...); err != nil {
				t.Fatalf("Verify() error = %v", err)
			}
			verified := calls
			calls = nil
			if _, err := Unpack(context.Background(), bytes.NewReader(b),
				append(opts, WithDir(t.TempDir()))...); err != nil {
				t.Fatalf("Unpack() error = %v", err)
			}
			if !reflect.DeepEqual(verified, tt.want) || !reflect.DeepEqual(calls, tt.want) {
				t.Errorf("calls in Verify = %q, in Unpack = %q, want %q", verified, calls,
					tt.want)
			}
		})
	}
}

func TestChunkError_Error(t *testing.T) {
	tests := []struct {
		name string
		e    *ChunkError
		want string
	}{
		{
			name: "path and cause",
			e:    &ChunkError{Path: "a b", Offset: 7, Err: errChecksum},
			want: `xbstream chunk "a b" at offset 7: checksum mismatch`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.e.Error(); got != tt.want {
				t.Errorf("ChunkError.Error() = %v, want %v", got, tt.want)
			}
		})
	}
}
