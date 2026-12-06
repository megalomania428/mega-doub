// cspell:ignore Atim drwx drwxr Linkname numblocks realsize Typeflag tarinsecurepath

package unpack

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// skipOrFail skips the test; in GitHub Actions the test fails instead.
func skipOrFail(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}

// requirePrograms skips the test when a program is not in PATH; in GitHub Actions the
// test fails instead.
func requirePrograms(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			skipOrFail(t, fmt.Sprintf("%s is not in PATH: %v", name, err))
		}
	}
}

// mtime is the time of the entries of the test archives.
var mtime = time.Unix(1700000000, 0)

// longName is a name longer than the 100 bytes of a ustar name.
var longName = "a/" + strings.Repeat("x", 120) + ".txt"

// item is an entry of a test archive.
type item struct {
	hdr  tar.Header
	body string
}

func dirItem(name string, mode int64) item {
	return item{hdr: tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: mode}}
}

func fileItem(name, body string, mode int64) item {
	hdr := tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: mode}
	return item{hdr: hdr, body: body}
}

func linkItem(name, target string) item {
	return item{hdr: tar.Header{
		Typeflag: tar.TypeSymlink, Name: name, Linkname: target, Mode: 0o777,
	}}
}

func typeItem(name string, flag byte) item {
	return item{hdr: tar.Header{Typeflag: flag, Name: name, Linkname: "f", Mode: 0o644}}
}

// build writes the items as a tar stream that ends with the given number of zero blocks
// followed by tail.
func build(t *testing.T, items []item, zeros int, tail string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, it := range items {
		hdr := it.hdr
		if hdr.Typeflag == tar.TypeReg {
			hdr.Size = int64(len(it.body))
		}
		if hdr.ModTime.IsZero() && hdr.Typeflag != tar.TypeXGlobalHeader {
			hdr.ModTime = mtime
		}
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatalf("write header %q: %v", hdr.Name, err)
		}
		if _, err := io.WriteString(tw, it.body); err != nil {
			t.Fatalf("write body %q: %v", hdr.Name, err)
		}
	}
	if err := tw.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	buf.Write(make([]byte, zeros*blockSize))
	buf.WriteString(tail)
	return buf.Bytes()
}

// archive returns a stream of build with two zero blocks and no tail.
func archive(items ...item) func(t *testing.T) []byte {
	return func(t *testing.T) []byte { return build(t, items, 2, "") }
}

// sized returns a stream of one file f of size bytes that ends with zeros zero blocks,
// cut to the first cut bytes when cut is positive.
func sized(size, zeros, cut int) func(t *testing.T) []byte {
	return func(t *testing.T) []byte {
		items := []item{fileItem("f", strings.Repeat("d", size), 0o644)}
		data := build(t, items, zeros, "")
		if cut > 0 {
			data = data[:cut]
		}
		return data
	}
}

// mkdir creates the directory path with the mode 0700.
func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

// writeFile writes the file path with the mode 0600 before a call.
func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// gnuTar returns the archive of a small tree written by tar from PATH: it starts with
// the entry ./ and is padded to 10240 bytes.
func gnuTar(t *testing.T) []byte {
	t.Helper()
	requirePrograms(t, "tar")
	src := t.TempDir()
	dir := filepath.Join(src, "s")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("gnu"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "f"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("tar", "-C", src, "-cf", "-", ".").Output()
	if err != nil {
		t.Fatalf("tar: %v", err)
	}
	return out
}

// tree describes each path under dir: the mode and the body of a file, the mode of a
// directory, the target of a symbolic link.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	got := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			got[rel] = "link " + target
		case info.IsDir():
			got[rel] = info.Mode().String()
		default:
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			got[rel] = info.Mode().String() + " " + string(body)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return got
}

// outside lists the paths under base except the subtree dst with their mode and size.
func outside(t *testing.T, base, dst string) []string {
	t.Helper()
	var got []string
	err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dst {
			return filepath.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		got = append(got, fmt.Sprintf("%s %v %d", path, info.Mode(), info.Size()))
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", base, err)
	}
	return got
}

// atimeOf returns the access time of info when the platform has it in Sys.
func atimeOf(info fs.FileInfo) (time.Time, bool) {
	st := reflect.Indirect(reflect.ValueOf(info.Sys()))
	if st.Kind() != reflect.Struct {
		return time.Time{}, false
	}
	for _, field := range []string{"Atim", "Atimespec"} {
		if ts := st.FieldByName(field); ts.IsValid() {
			sec, nsec := ts.FieldByName("Sec"), ts.FieldByName("Nsec")
			return time.Unix(sec.Int(), nsec.Int()), true
		}
	}
	return time.Time{}, false
}

// checkTimes fails when a path under dst does not have the modification and the access
// time mtime. Reading a file or a directory changes its access time, so call it before
// the test reads the tree.
func checkTimes(t *testing.T, dst string, names ...string) {
	t.Helper()
	for _, name := range names {
		info, err := os.Lstat(filepath.Join(dst, name))
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(mtime) {
			t.Errorf("modification time of %s = %v, want %v", name, info.ModTime(), mtime)
		}
		if at, ok := atimeOf(info); ok && !at.Equal(mtime) {
			t.Errorf("access time of %s = %v, want %v", name, at, mtime)
		}
	}
}

// cancelReader cancels a context on the read with the number at and then reads r.
type cancelReader struct {
	r      io.Reader
	at     int
	reads  int
	cancel context.CancelFunc
}

func (c *cancelReader) Read(p []byte) (int, error) {
	c.reads++
	if c.reads == c.at {
		c.cancel()
	}
	return c.r.Read(p)
}

// markReader cancels a context on the read that returns mark.
type markReader struct {
	r      io.Reader
	mark   string
	cancel context.CancelFunc
}

func (m *markReader) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	if bytes.Contains(p[:n], []byte(m.mark)) {
		m.cancel()
	}
	return n, err
}

// errReader returns err together with the last byte it reads before the offset at and
// then goes on with data; it counts the reads after the error and calls cancel, when
// set, in the read that returns it.
type errReader struct {
	data   []byte
	at     int
	err    error
	cancel context.CancelFunc
	pos    int
	done   bool
	after  int
}

func (e *errReader) Read(p []byte) (int, error) {
	if e.done {
		e.after++
	}
	if e.pos >= len(e.data) {
		return 0, io.EOF
	}
	end := min(e.pos+len(p), len(e.data))
	if !e.done && e.pos < e.at {
		end = min(end, e.at)
	}
	n := copy(p, e.data[e.pos:end])
	e.pos += n
	if !e.done && e.pos >= e.at {
		e.done = true
		if e.cancel != nil {
			e.cancel()
		}
		return n, e.err
	}
	return n, nil
}

// sizeCtx is done once the file path has size bytes.
type sizeCtx struct {
	context.Context
	path string
	size int64
}

func (c sizeCtx) Err() error {
	if info, err := os.Stat(c.path); err == nil && info.Size() >= c.size {
		return context.Canceled
	}
	return nil
}

// snapCtx is done from the call number from on. On the first such call it takes the
// tree of dir.
type snapCtx struct {
	context.Context
	t     *testing.T
	dir   string
	from  int
	calls int
	snap  map[string]string
}

func (c *snapCtx) Err() error {
	c.calls++
	if c.calls < c.from {
		return nil
	}
	if c.snap == nil {
		c.snap = tree(c.t, c.dir)
	}
	return context.Canceled
}

// seg is a part of a sparse file with data.
type seg struct {
	off  int64
	data string
}

// sparseFile is the file f of the size size with the data parts segs.
type sparseFile struct {
	size int64
	segs []seg
	v01  bool // map in PAX records, else in the data of the entry (version 1.0)
}

// paxRecord returns the record key=value of a PAX extended header.
func paxRecord(key, value string) string {
	rest := " " + key + "=" + value + "\n"
	size := len(rest) + len(strconv.Itoa(len(rest)))
	if len(strconv.Itoa(size)) != len(strconv.Itoa(len(rest))) {
		size++
	}
	return strconv.Itoa(size) + rest
}

// archive returns the stream with the file as a PAX sparse file: archive/tar reads the
// holes as zeros without reading the stream.
func (f sparseFile) archive(t *testing.T) []byte {
	t.Helper()
	var spans []string
	var body strings.Builder
	for _, s := range f.segs {
		spans = append(spans, strconv.FormatInt(s.off, 10), strconv.Itoa(len(s.data)))
	}
	recs := paxRecord("GNU.sparse.name", "f") +
		paxRecord("GNU.sparse.realsize", strconv.FormatInt(f.size, 10))
	if f.v01 {
		recs += paxRecord("GNU.sparse.major", "0") + paxRecord("GNU.sparse.minor", "1") +
			paxRecord("GNU.sparse.numblocks", strconv.Itoa(len(f.segs))) +
			paxRecord("GNU.sparse.map", strings.Join(spans, ","))
	} else {
		recs += paxRecord("GNU.sparse.major", "1") + paxRecord("GNU.sparse.minor", "0")
		sm := strconv.Itoa(len(f.segs)) + "\n" + strings.Join(spans, "\n") + "\n"
		body.WriteString(sm)
		body.Write(make([]byte, (blockSize-len(sm)%blockSize)%blockSize))
	}
	for _, s := range f.segs {
		body.WriteString(s.data)
	}
	items := []item{
		fileItem("pax", recs, 0o644),
		fileItem("GNUSparseFile.0/f", body.String(), 0o644),
	}
	data := build(t, items, 2, "")
	// archive/tar does not write extended headers: retype the first entry.
	data[156] = tar.TypeXHeader
	copy(data[148:156], "        ")
	sum := 0
	for _, b := range data[:blockSize] {
		sum += int(b)
	}
	copy(data[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return data
}

// rest is what a test expects of the bytes of the stream that Tar has not read.
type rest int

const (
	restNone      rest = iota // all bytes are read
	restUntouched             // no byte is read
	restSome                  // some bytes are left
	restAny                   // not checked: the error is that of the end of the stream
)

// umaskDir stands in wantTree for the mode of a directory that Tar creates itself: the
// mode of a directory that the test creates with os.Mkdir and the mode 0777.
const umaskDir = "<0777 less umask>"

func TestTar(t *testing.T) {
	type args struct {
		stream func(t *testing.T) []byte
		// opts follow WithDir of the directory dst under the temporary directory base.
		opts []Option
		// prepare fills dst before the call; base/outside has only the directory ref.
		prepare func(t *testing.T, dst string)
		// cancelAt cancels the context on this read of the stream; -1 before the call.
		cancelAt int
		// godebug is the value of GODEBUG during the call when it is not empty.
		godebug string
	}
	tests := []struct {
		name     string
		args     args
		want     Stats
		wantErr  error
		wantPath string
		wantTree map[string]string // the whole tree of dst after the call
		rest     rest
		times    []string // paths of dst with the time mtime, checked before the tree
		check    func(t *testing.T, dst string)
	}{
		{
			name: "files, directories and links",
			args: args{stream: archive(
				dirItem("a/", 0o2750),
				fileItem("a/f.txt", "data", 0o4640),
				dirItem("a/empty/", 0o1700),
				linkItem("a/l", "f.txt"),
				fileItem(longName, "long", 0o600),
				dirItem("каталог/", 0o755),
				fileItem("каталог/данные.txt", "текст", 0o644),
			)},
			want: Stats{
				Files: 3, Bytes: int64(len("data") + len("long") + len("текст")),
			},
			wantTree: map[string]string{
				"a":                  "drwxr-x---",
				"a/f.txt":            "-rw-r----- data",
				"a/empty":            "drwx------",
				"a/l":                "link f.txt",
				longName:             "-rw------- long",
				"каталог":            "drwxr-xr-x",
				"каталог/данные.txt": "-rw-r--r-- текст",
			},
			times: []string{"a", "a/f.txt", "a/empty", "каталог"},
		},
		{
			name: "PAX global header is skipped",
			args: args{stream: archive(
				item{hdr: tar.Header{
					Typeflag:   tar.TypeXGlobalHeader,
					Name:       "pax_global_header",
					PAXRecords: map[string]string{"comment": "global"},
				}},
				fileItem("f", "x", 0o644),
			)},
			want:     Stats{Files: 1, Bytes: 1},
			wantTree: map[string]string{"f": "-rw-r--r-- x"},
		},
		{
			name: "entry of the directory itself is skipped and names are cleaned",
			args: args{stream: archive(
				dirItem("./", 0o755),
				dirItem("./b/", 0o750),
				fileItem("./b//c", "c", 0o644),
				fileItem("b/./d", "d", 0o644),
			)},
			want: Stats{Files: 2, Bytes: 2},
			wantTree: map[string]string{
				"b": "drwxr-x---", "b/c": "-rw-r--r-- c", "b/d": "-rw-r--r-- d",
			},
			check: func(t *testing.T, dst string) {
				info, err := os.Lstat(dst)
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != 0o700 {
					t.Errorf("mode of the directory = %v, want 0700", info.Mode().Perm())
				}
				if info.ModTime().Equal(mtime) {
					t.Errorf("time of the directory is the time %v of the archive", mtime)
				}
			},
		},
		{
			name: "missing parents are created",
			args: args{stream: archive(fileItem("x/y/f", "f", 0o600))},
			want: Stats{Files: 1, Bytes: 1},
			wantTree: map[string]string{
				"x": umaskDir, "x/y": umaskDir, "x/y/f": "-rw------- f",
			},
		},
		{
			name: "late directory entry sets its mode and time",
			args: args{stream: archive(
				fileItem("p/f", "f", 0o600), dirItem("p/", 0o750),
			)},
			want: Stats{Files: 1, Bytes: 1},
			wantTree: map[string]string{
				"p": "drwxr-x---", "p/f": "-rw------- f",
			},
			times: []string{"p"},
		},
		{
			name:     "repeated directory takes the last header",
			args:     args{stream: archive(dirItem("r/", 0o700), dirItem("r/", 0o755))},
			wantTree: map[string]string{"r": "drwxr-xr-x"},
		},
		{
			name: "bytes after the end are read and dropped",
			args: args{stream: func(t *testing.T) []byte {
				return build(t, []item{fileItem("f", "x", 0o644)}, 2,
					strings.Repeat("garbage", 1000))
			}},
			want:     Stats{Files: 1, Bytes: 1},
			wantTree: map[string]string{"f": "-rw-r--r-- x"},
		},
		{
			name: "archive of GNU tar",
			args: args{stream: gnuTar},
			want: Stats{Files: 1, Bytes: 3},
			wantTree: map[string]string{
				"s": "drwxr-x---", "s/f": "-rw-r----- gnu",
			},
		},
		{
			name:     "no zero blocks at the end",
			args:     args{stream: sized(1, 0, 0)},
			want:     Stats{Files: 1, Bytes: 1},
			wantErr:  errNoEnd,
			wantTree: map[string]string{"f": "-rw-r--r-- d"},
			rest:     restAny,
		},
		{
			name:     "one zero block at the end",
			args:     args{stream: sized(1, 1, 0)},
			want:     Stats{Files: 1, Bytes: 1},
			wantErr:  errNoEnd,
			wantTree: map[string]string{"f": "-rw-r--r-- d"},
			rest:     restAny,
		},
		{
			name:     "stream cut in the data",
			args:     args{stream: sized(100, 2, blockSize+3)},
			wantErr:  io.ErrUnexpectedEOF,
			wantTree: map[string]string{"f": "-rw------- ddd"},
			rest:     restAny,
		},
		{
			name:     "stream cut in the padding",
			args:     args{stream: sized(10, 2, blockSize+100)},
			want:     Stats{Files: 1, Bytes: 10},
			wantErr:  errNoEnd,
			wantTree: map[string]string{"f": "-rw-r--r-- dddddddddd"},
			rest:     restAny,
		},
		{
			name: "stream cut after an extended header",
			args: args{stream: func(t *testing.T) []byte {
				items := []item{fileItem("f", "x", 0o644), fileItem(longName, "y", 0o644)}
				data := build(t, items, 2, "")
				// f takes two blocks, the PAX header of longName with its records
				// two more.
				return data[:4*blockSize]
			}},
			want:     Stats{Files: 1, Bytes: 1},
			wantErr:  errNoEnd,
			wantTree: map[string]string{"f": "-rw-r--r-- x"},
			rest:     restAny,
		},
		{
			name:     "absolute path",
			args:     args{stream: archive(fileItem("/abs", "x", 0o644))},
			wantErr:  errAbsolute,
			wantTree: map[string]string{},
			rest:     restSome,
		},
		{
			name: "absolute path with tarinsecurepath=0",
			args: args{
				stream:  archive(fileItem("/abs", "x", 0o644)),
				godebug: "tarinsecurepath=0",
			},
			wantErr:  errAbsolute,
			wantPath: "/abs",
			wantTree: map[string]string{},
			rest:     restSome,
		},
		{
			name: "dot-dot element with tarinsecurepath=0",
			args: args{
				stream:  archive(fileItem("../x", "x", 0o644)),
				godebug: "tarinsecurepath=0",
			},
			wantErr:  errDotDot,
			wantPath: "../x",
			wantTree: map[string]string{},
			rest:     restSome,
		},
		{
			name:     "dot-dot element",
			args:     args{stream: archive(fileItem("a/../../x", "x", 0o644))},
			wantErr:  errDotDot,
			wantTree: map[string]string{},
			rest:     restSome,
		},
		{
			name:     "empty name",
			args:     args{stream: archive(fileItem("", "x", 0o644))},
			wantErr:  errEmptyName,
			wantTree: map[string]string{},
			rest:     restSome,
		},
		{
			name:     "entry of the directory itself as a file",
			args:     args{stream: archive(fileItem(".", "", 0o644))},
			wantErr:  errRootType,
			wantTree: map[string]string{},
			rest:     restSome,
		},
		{
			name: "hard link",
			args: args{stream: archive(
				fileItem("f", "x", 0o644), typeItem("h", tar.TypeLink),
			)},
			want:     Stats{Files: 1, Bytes: 1},
			wantErr:  errType,
			wantTree: map[string]string{"f": "-rw-r--r-- x"},
			rest:     restSome,
		},
		{
			name:     "character device",
			args:     args{stream: archive(typeItem("c", tar.TypeChar))},
			wantErr:  errType,
			wantTree: map[string]string{},
			rest:     restSome,
		},
		{
			name:     "FIFO",
			args:     args{stream: archive(typeItem("p", tar.TypeFifo))},
			wantErr:  errType,
			wantTree: map[string]string{},
			rest:     restSome,
		},
		{
			name: "repeated file",
			args: args{stream: archive(
				fileItem("f", "x", 0o644), fileItem("f", "y", 0o644),
			)},
			want:     Stats{Files: 1, Bytes: 1},
			wantErr:  errDuplicate,
			wantTree: map[string]string{"f": "-rw-r--r-- x"},
			rest:     restSome,
		},
		{
			name: "file and then a directory with its path",
			args: args{stream: archive(
				fileItem("f", "x", 0o644), dirItem("f/", 0o755),
			)},
			want:     Stats{Files: 1, Bytes: 1},
			wantErr:  errDuplicate,
			wantTree: map[string]string{"f": "-rw-r--r-- x"},
			rest:     restSome,
		},
		{
			name: "symbolic link and then a file with its path",
			args: args{stream: archive(
				linkItem("l", "x"), fileItem("l", "y", 0o644),
			)},
			wantErr:  errDuplicate,
			wantTree: map[string]string{"l": "link x"},
			rest:     restSome,
		},
		{
			name: "file under a symbolic link to outside",
			args: args{stream: archive(
				linkItem("out", "../outside"), fileItem("out/f", "x", 0o644),
			)},
			wantErr:  errParentLink,
			wantTree: map[string]string{"out": "link ../outside"},
			rest:     restSome,
		},
		{
			name: "file under a symbolic link to a directory inside",
			args: args{stream: archive(
				dirItem("d/", 0o700), linkItem("l", "d"), fileItem("l/f", "x", 0o644),
			)},
			wantErr:  errParentLink,
			wantTree: map[string]string{"d": "drwx------", "l": "link d"},
			rest:     restSome,
		},
		{
			name: "file under a file",
			args: args{stream: archive(
				fileItem("f", "x", 0o644), fileItem("f/g", "y", 0o644),
			)},
			want:     Stats{Files: 1, Bytes: 1},
			wantErr:  errParentNotDir,
			wantTree: map[string]string{"f": "-rw-r--r-- x"},
			rest:     restSome,
		},
		{
			name: "directory is not empty",
			args: args{
				stream: archive(fileItem("f", "x", 0o644)),
				prepare: func(t *testing.T, dst string) {
					writeFile(t, filepath.Join(dst, "old"), "")
				},
			},
			wantErr:  errNotEmpty,
			wantTree: map[string]string{"old": "-rw------- "},
			rest:     restUntouched,
		},
		{
			name: "merge into an existing directory",
			args: args{
				stream: archive(dirItem("sub/", 0o750), fileItem("sub/new", "n", 0o640)),
				opts:   []Option{WithMerge()},
				prepare: func(t *testing.T, dst string) {
					sub := filepath.Join(dst, "sub")
					if err := os.Mkdir(sub, 0o700); err != nil {
						t.Fatal(err)
					}
					writeFile(t, filepath.Join(sub, "old"), "old")
				},
			},
			want: Stats{Files: 1, Bytes: 1},
			wantTree: map[string]string{
				"sub":     "drwxr-x---",
				"sub/old": "-rw------- old",
				"sub/new": "-rw-r----- n",
			},
			times: []string{"sub"},
		},
		{
			name: "merge over an existing file",
			args: args{
				stream: archive(fileItem("f", "x", 0o644)),
				opts:   []Option{WithMerge()},
				prepare: func(t *testing.T, dst string) {
					writeFile(t, filepath.Join(dst, "f"), "old")
				},
			},
			wantErr:  errExists,
			wantTree: map[string]string{"f": "-rw------- old"},
			rest:     restSome,
		},
		{
			name: "merge, directory over an existing file",
			args: args{
				stream: archive(dirItem("f/", 0o755)),
				opts:   []Option{WithMerge()},
				prepare: func(t *testing.T, dst string) {
					writeFile(t, filepath.Join(dst, "f"), "")
				},
			},
			wantErr:  errExists,
			wantTree: map[string]string{"f": "-rw------- "},
			rest:     restSome,
		},
		{
			name: "merge, file under an existing file",
			args: args{
				stream: archive(fileItem("f/x", "x", 0o644)),
				opts:   []Option{WithMerge()},
				prepare: func(t *testing.T, dst string) {
					writeFile(t, filepath.Join(dst, "f"), "")
				},
			},
			wantErr:  errParentNotDir,
			wantTree: map[string]string{"f": "-rw------- "},
			rest:     restSome,
		},
		{
			name: "merge, file under an existing symbolic link",
			args: args{
				stream: archive(fileItem("ln/x", "x", 0o644)),
				opts:   []Option{WithMerge()},
				prepare: func(t *testing.T, dst string) {
					if err := os.Mkdir(filepath.Join(dst, "sub"), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink("sub", filepath.Join(dst, "ln")); err != nil {
						t.Fatal(err)
					}
				},
			},
			wantErr:  errParentLink,
			wantTree: map[string]string{"sub": "drwx------", "ln": "link sub"},
			rest:     restSome,
		},
		{
			name:     "context canceled before the call",
			args:     args{stream: archive(fileItem("f", "x", 0o644)), cancelAt: -1},
			wantErr:  context.Canceled,
			wantTree: map[string]string{},
			rest:     restUntouched,
		},
		{
			name:     "context canceled after a header is read",
			args:     args{stream: archive(dirItem("d/", 0o755)), cancelAt: 1},
			wantErr:  context.Canceled,
			wantTree: map[string]string{},
			rest:     restSome,
		},
		{
			name:     "context canceled while a file is copied",
			args:     args{stream: sized(1<<20, 2, 0), cancelAt: 2},
			wantErr:  context.Canceled,
			wantTree: map[string]string{"f": "-rw------- "},
			rest:     restSome,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := t.TempDir()
			dst := filepath.Join(base, "dst")
			for _, dir := range []string{dst, filepath.Join(base, "outside")} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if tt.args.prepare != nil {
				tt.args.prepare(t, dst)
			}
			if tt.args.godebug != "" {
				t.Setenv("GODEBUG", tt.args.godebug)
			}
			ref := filepath.Join(base, "outside", "ref")
			if err := os.Mkdir(ref, 0o777); err != nil {
				t.Fatal(err)
			}
			refInfo, err := os.Lstat(ref)
			if err != nil {
				t.Fatal(err)
			}
			before := outside(t, base, dst)
			data := bytes.NewReader(tt.args.stream(t))
			total := data.Len()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var r io.Reader = data
			switch {
			case tt.args.cancelAt < 0:
				cancel()
			case tt.args.cancelAt > 0:
				r = &cancelReader{r: data, at: tt.args.cancelAt, cancel: cancel}
			}
			opts := append([]Option{WithDir(dst)}, tt.args.opts...)
			got, err := Tar(ctx, r, opts...)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Tar() error = %v, want %v", err, tt.wantErr)
				}
				if tt.wantPath != "" {
					var ee *EntryError
					if !errors.As(err, &ee) {
						t.Fatalf("Tar() error = %v, want *EntryError", err)
					}
					if ee.Path != tt.wantPath {
						t.Fatalf("EntryError.Path = %q, want %q", ee.Path, tt.wantPath)
					}
				}
			} else if err != nil {
				t.Fatalf("Tar() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("Tar() = %+v, want %+v", got, tt.want)
			}
			switch left := data.Len(); {
			case tt.rest == restNone && left != 0:
				t.Errorf("%d bytes of the stream are not read", left)
			case tt.rest == restUntouched && left != total:
				t.Errorf("%d bytes of the stream are read", total-left)
			case tt.rest == restSome && left == 0:
				t.Error("the stream is read to the end after the error")
			}
			if after := outside(t, base, dst); !slices.Equal(after, before) {
				t.Errorf("paths outside the directory = %v, want %v", after, before)
			}
			checkTimes(t, dst, tt.times...)
			wantTree := maps.Clone(tt.wantTree)
			for name, mode := range wantTree {
				if mode == umaskDir {
					wantTree[name] = refInfo.Mode().String()
				}
			}
			if got := tree(t, dst); !maps.Equal(got, wantTree) {
				t.Errorf("tree = %v, want %v", got, wantTree)
			}
			if tt.check != nil {
				tt.check(t, dst)
			}
		})
	}
}

func TestTar_options(t *testing.T) {
	tests := []struct {
		name    string
		r       io.Reader
		opts    []Option
		wantErr error
	}{
		{name: "no directory", r: strings.NewReader(""), wantErr: errNoDir},
		{name: "no reader", opts: []Option{WithDir(t.TempDir())}, wantErr: errNoReader},
		{
			name:    "missing directory",
			r:       strings.NewReader(""),
			opts:    []Option{WithDir(filepath.Join(t.TempDir(), "missing"))},
			wantErr: fs.ErrNotExist,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Tar(context.Background(), tt.r, tt.opts...)
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("Tar() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestEntryError_Error(t *testing.T) {
	err := &EntryError{Path: "a\nb", Err: errType}
	if got, want := err.Error(), `tar entry "a\nb": unsupported entry type`; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if !errors.Is(err, errType) {
		t.Error("errors.Is(err, errType) = false")
	}
}

func TestTar_dirLink(t *testing.T) {
	tests := []struct {
		name string
		// setup prepares base/real, the target of the link base/link.
		setup func(t *testing.T, base string)
		slash bool // WithDir gets the link with a trailing separator
		opts  []Option
	}{
		{
			name: "link to an empty directory",
			setup: func(t *testing.T, base string) {
				mkdir(t, filepath.Join(base, "real"))
			},
		},
		{
			name: "link to an empty directory, merge",
			setup: func(t *testing.T, base string) {
				mkdir(t, filepath.Join(base, "real"))
			},
			opts: []Option{WithMerge()},
		},
		{
			name: "link to a directory that is not empty",
			setup: func(t *testing.T, base string) {
				mkdir(t, filepath.Join(base, "real"))
				writeFile(t, filepath.Join(base, "real", "old"), "old")
			},
		},
		{
			name: "link to a directory that is not empty, merge",
			setup: func(t *testing.T, base string) {
				mkdir(t, filepath.Join(base, "real"))
				writeFile(t, filepath.Join(base, "real", "old"), "old")
			},
			opts: []Option{WithMerge()},
		},
		{
			name: "link with a trailing separator",
			setup: func(t *testing.T, base string) {
				mkdir(t, filepath.Join(base, "real"))
			},
			slash: true,
		},
		{name: "link to nothing", opts: []Option{WithMerge()}},
		{
			name: "link to a file",
			setup: func(t *testing.T, base string) {
				writeFile(t, filepath.Join(base, "real"), "old")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := t.TempDir()
			if tt.setup != nil {
				tt.setup(t, base)
			}
			link := filepath.Join(base, "link")
			if err := os.Symlink("real", link); err != nil {
				t.Fatal(err)
			}
			if tt.slash {
				link += string(filepath.Separator)
			}
			before := outside(t, base, "")
			data := bytes.NewReader(archive(
				dirItem("sub/", 0o755), fileItem("sub/f", "x", 0o644),
			)(t))
			opts := append([]Option{WithDir(link)}, tt.opts...)
			got, err := Tar(context.Background(), data, opts...)
			if !errors.Is(err, errDirLink) {
				t.Errorf("Tar() error = %v, want %v", err, errDirLink)
			}
			if got != (Stats{}) {
				t.Errorf("Tar() = %+v, want no files", got)
			}
			if int64(data.Len()) != data.Size() {
				t.Errorf("%d bytes of the stream are read", data.Size()-int64(data.Len()))
			}
			if after := outside(t, base, ""); !slices.Equal(after, before) {
				t.Errorf("paths = %v, want %v", after, before)
			}
		})
	}
}

func TestTar_dirLinkInPath(t *testing.T) {
	base := t.TempDir()
	mkdir(t, filepath.Join(base, "real"))
	mkdir(t, filepath.Join(base, "real", "dst"))
	if err := os.Symlink("real", filepath.Join(base, "via")); err != nil {
		t.Fatal(err)
	}
	data := archive(fileItem("f", "x", 0o644))(t)
	dir := filepath.Join(base, "via", "dst")
	got, err := Tar(context.Background(), bytes.NewReader(data), WithDir(dir))
	if err != nil {
		t.Fatalf("Tar() error = %v", err)
	}
	if want := (Stats{Files: 1, Bytes: 1}); got != want {
		t.Errorf("Tar() = %+v, want %+v", got, want)
	}
	want := map[string]string{"f": "-rw-r--r-- x"}
	if got := tree(t, filepath.Join(base, "real", "dst")); !maps.Equal(got, want) {
		t.Errorf("tree = %v, want %v", got, want)
	}
}

// A first call may leave a link in place of a directory of a second call.
func TestTar_dirLinkLeftByTar(t *testing.T) {
	base := t.TempDir()
	dst := filepath.Join(base, "dst")
	mkdir(t, dst)
	mkdir(t, filepath.Join(base, "outside"))
	ctx := context.Background()
	first := archive(linkItem("pg_wal", "../outside"))(t)
	if _, err := Tar(ctx, bytes.NewReader(first), WithDir(dst)); err != nil {
		t.Fatalf("first Tar() error = %v", err)
	}
	second := archive(fileItem("000000010000000000000001", "wal", 0o600))(t)
	opts := []Option{WithDir(filepath.Join(dst, "pg_wal")), WithMerge()}
	if _, err := Tar(ctx, bytes.NewReader(second), opts...); !errors.Is(err, errDirLink) {
		t.Errorf("second Tar() error = %v, want %v", err, errDirLink)
	}
	if got := tree(t, filepath.Join(base, "outside")); len(got) != 0 {
		t.Errorf("tree of the target of the link = %v, want empty", got)
	}
}

func TestTar_sparseCancel(t *testing.T) {
	const hole = 64 << 20
	tests := []struct {
		name string
		file sparseFile
		size int64  // the context is done once the file has this size when positive
		mark string // the context is done when the stream returns this text
	}{
		{
			name: "data and a hole, canceled at the data, version 1.0",
			file: sparseFile{size: hole, segs: []seg{{0, "MARK-0123456789"}}},
			mark: "MARK-0123456789",
		},
		{
			name: "data and a hole, canceled at the data, version 0.1",
			file: sparseFile{size: hole, segs: []seg{{0, "MARK-0123456789"}}, v01: true},
			mark: "MARK-0123456789",
		},
		{
			name: "a hole and data, canceled in the hole",
			file: sparseFile{size: hole, segs: []seg{{hole - 4, "data"}}},
			size: 64 << 10,
		},
		{
			name: "a hole and data, canceled in the hole, version 0.1",
			file: sparseFile{size: hole, segs: []seg{{hole - 4, "data"}}, v01: true},
			size: 64 << 10,
		},
		{
			name: "data, a hole and data, canceled in the hole",
			file: sparseFile{
				size: hole, segs: []seg{{0, "head"}, {hole - 4, "tail"}},
			},
			size: 64 << 10,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dst := t.TempDir()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var r io.Reader = bytes.NewReader(tt.file.archive(t))
			c := ctx
			if tt.mark != "" {
				r = &markReader{r: r, mark: tt.mark, cancel: cancel}
			}
			if tt.size > 0 {
				c = sizeCtx{Context: ctx, path: filepath.Join(dst, "f"), size: tt.size}
			}
			got, err := Tar(c, r, WithDir(dst))
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Tar() error = %v, want %v", err, context.Canceled)
			}
			var ee *EntryError
			if !errors.As(err, &ee) || ee.Path != "f" {
				t.Errorf("Tar() error = %v, want *EntryError of f", err)
			}
			if got != (Stats{}) {
				t.Errorf("Tar() = %+v, want no files", got)
			}
			info, err := os.Lstat(filepath.Join(dst, "f"))
			if err != nil {
				t.Fatal(err)
			}
			if info.Size() > 1<<20 {
				t.Errorf("size of the file = %d, want at most %d", info.Size(), 1<<20)
			}
		})
	}
}

func TestTar_readError(t *testing.T) {
	boom := errors.New("boom")
	body := strings.Repeat("d", 600)
	data := build(t, []item{fileItem("f", body, 0o644)}, 2, "")
	// The file takes the blocks 0 to 2, the zero blocks the blocks 3 and 4.
	withTail := build(t, []item{fileItem("f", body, 0o644)}, 2, "garbage")
	// The checksum of the header is at the bytes 148 to 155.
	badHeader := slices.Clone(data)
	badHeader[148] = 'z'
	two := build(t, []item{fileItem("f", body, 0o644), fileItem("g", "g", 0o644)}, 2, "")
	badSecond := slices.Clone(two)
	badSecond[3*blockSize+148] = 'z'
	rejected := build(t, []item{fileItem("/abs", "x", 0o644)}, 2, "")
	oneZero := build(t, []item{fileItem("f", body, 0o644)}, 1, "")
	tests := []struct {
		name  string
		data  []byte
		at    int
		entry bool // the error is *EntryError of the entry that is rejected
	}{
		{name: "with the first byte", data: data, at: 1},
		{name: "with the header of a rejected entry", data: rejected, at: blockSize,
			entry: true},
		{name: "with the only zero block", data: oneZero, at: len(oneZero)},
		{name: "with the header", data: data, at: blockSize},
		{name: "in the data", data: data, at: blockSize + 100},
		{name: "with the first block of the data", data: data, at: 2 * blockSize},
		{name: "with the padding", data: data, at: 3 * blockSize},
		{name: "with the first zero block", data: data, at: 4 * blockSize},
		{name: "with the last byte", data: data, at: len(data)},
		{name: "with the corrupted header", data: badHeader, at: blockSize},
		{name: "with the corrupted second header", data: badSecond, at: 4 * blockSize},
		{name: "in the bytes after the end", data: withTail, at: len(data) + 3},
		{name: "with the last byte of the bytes after the end", data: withTail,
			at: len(withTail)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &errReader{data: tt.data, at: tt.at, err: boom}
			dst := t.TempDir()
			_, err := Tar(context.Background(), r, WithDir(dst))
			if !errors.Is(err, boom) {
				t.Errorf("Tar() error = %v, want %v", err, boom)
			}
			var ee *EntryError
			if tt.entry && (!errors.As(err, &ee) || !errors.Is(err, errAbsolute)) {
				t.Errorf("Tar() error = %v, want *EntryError of %v", err, errAbsolute)
			}
			if r.after != 0 {
				t.Errorf("%d reads after the error, want none", r.after)
			}
		})
	}
}

// An error of r that comes with a whole block is kept when ctx is done in the same read.
func TestTar_readErrorCanceled(t *testing.T) {
	boom := errors.New("boom")
	body := strings.Repeat("d", 600)
	file := build(t, []item{fileItem("f", body, 0o644)}, 2, "")
	rejected := build(t, []item{fileItem("/abs", "x", 0o644)}, 2, "")
	tests := []struct {
		name  string
		data  []byte
		at    int
		entry bool // the error is *EntryError
	}{
		{name: "with the header of a file", data: file, at: blockSize, entry: true},
		{name: "with the header of a rejected entry", data: rejected, at: blockSize,
			entry: true},
		{name: "in the data", data: file, at: 2 * blockSize, entry: true},
		{name: "with the first zero block", data: file, at: 4 * blockSize},
		{name: "with the last byte", data: file, at: len(file)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r := &errReader{data: tt.data, at: tt.at, err: boom, cancel: cancel}
			_, err := Tar(ctx, r, WithDir(t.TempDir()))
			if !errors.Is(err, boom) {
				t.Errorf("Tar() error = %v, want %v", err, boom)
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Tar() error = %v, want %v", err, context.Canceled)
			}
			var ee *EntryError
			if got := errors.As(err, &ee); got != tt.entry {
				t.Errorf("Tar() error = %v, *EntryError is %t, want %t", err, got,
					tt.entry)
			}
			if r.after != 0 {
				t.Errorf("%d reads after the error, want none", r.after)
			}
		})
	}
}

// A cancellation with no error of r is returned as it is, with nothing joined to it.
func TestTar_canceledAlone(t *testing.T) {
	body := strings.Repeat("d", 600)
	data := build(t, []item{fileItem("f", body, 0o644)}, 2, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &cancelReader{r: bytes.NewReader(data), at: 1, cancel: cancel}
	_, err := Tar(ctx, r, WithDir(t.TempDir()))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Tar() error = %v, want %v", err, context.Canceled)
	}
	if _, ok := err.(interface{ Unwrap() []error }); ok {
		t.Errorf("Tar() error = %v, want an error that joins nothing", err)
	}
}

// Whatever the call of Err that reports the cancellation, nothing is created after it.
func TestTar_cancelObserved(t *testing.T) {
	big := strings.Repeat("b", 100<<10)
	stream := archive(
		dirItem("d/", 0o750),
		fileItem("d/f", "data", 0o640),
		linkItem("l", "d"),
		fileItem("x/y/z", "z", 0o600),
		fileItem("big", big, 0o600),
		dirItem("m/", 0o700),
		fileItem("m/n", "n", 0o600),
		dirItem("empty/", 0o700),
	)
	for from := 1; ; from++ {
		dst := t.TempDir()
		mkdir(t, filepath.Join(dst, "m"))
		ctx := &snapCtx{Context: context.Background(), t: t, dir: dst, from: from}
		_, err := Tar(ctx, bytes.NewReader(stream(t)), WithDir(dst), WithMerge())
		if ctx.snap == nil {
			if err != nil {
				t.Fatalf("Tar() error = %v with the context never done", err)
			}
			return
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("done from the call %d: Tar() error = %v, want %v",
				from, err, context.Canceled)
		}
		if got := tree(t, dst); !maps.Equal(got, ctx.snap) {
			t.Fatalf("done from the call %d: tree = %v, at the call %v",
				from, got, ctx.snap)
		}
	}
}

// countCtx is done once the directory dir has at least limit entries under it.
type countCtx struct {
	context.Context
	t     *testing.T
	dir   string
	limit int
}

func (c countCtx) Err() error {
	if len(tree(c.t, c.dir)) >= c.limit {
		return context.Canceled
	}
	return nil
}

// A cancellation that arrives while a path is created stops the creation of the next.
func TestTar_cancelBetweenCreations(t *testing.T) {
	tests := []struct {
		name  string
		items []item
	}{
		{name: "missing parents", items: []item{fileItem("a/b/c/f", "x", 0o644)}},
		{
			name:  "missing parents of a directory",
			items: []item{dirItem("a/b/c/", 0o755), dirItem("d/", 0o755)},
		},
		{
			name:  "missing parents of a link",
			items: []item{linkItem("a/b/l", "x"), linkItem("m", "y")},
		},
		{
			name: "mixed",
			items: []item{
				fileItem("x/y/z", "z", 0o644), dirItem("d/e/", 0o755),
				linkItem("d/l", "x"),
				fileItem("big", strings.Repeat("b", 100<<10), 0o644),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := archive(tt.items...)(t)
			for limit := 1; ; limit++ {
				dst := t.TempDir()
				bg := context.Background()
				ctx := countCtx{Context: bg, t: t, dir: dst, limit: limit}
				_, err := Tar(ctx, bytes.NewReader(data), WithDir(dst))
				got := len(tree(t, dst))
				if err == nil {
					if got >= limit {
						t.Fatalf("limit %d: Tar() succeeded with %d paths", limit, got)
					}
					return
				}
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("limit %d: Tar() error = %v, want %v",
						limit, err, context.Canceled)
				}
				if got != limit {
					t.Fatalf("limit %d: %d paths after Tar, want %d", limit, got, limit)
				}
			}
		})
	}
}

// WithDir is the path the system opens, with .. after a link as well.
func TestTar_dirPathResolution(t *testing.T) {
	tests := []struct {
		name string
		// dir returns WithDir given base, the empty directory with the link l inside.
		dir     func(base string) string
		prepare func(t *testing.T, base string)
		// wantIn is the directory where f must appear when Tar succeeds.
		wantIn  func(base string) string
		wantErr error
	}{
		{
			name: "link then .. to a final link",
			dir:  func(base string) string { return base + "/l/../pg_wal" },
			prepare: func(t *testing.T, base string) {
				mkdir(t, filepath.Join(base, "pg_wal"))
			},
			wantErr: errDirLink,
		},
		{
			name:    "link then .. to a final link, cleaned path is absent",
			dir:     func(base string) string { return base + "/l/../pg_wal" },
			wantErr: errDirLink,
		},
		{
			name:    "link with a trailing separator",
			dir:     func(base string) string { return base + "/l/" },
			wantErr: errDirLink,
		},
		{
			name:    "link with several trailing separators",
			dir:     func(base string) string { return base + "/l///" },
			wantErr: errDirLink,
		},
		{
			name:    "link after a . element",
			dir:     func(base string) string { return base + "/./l" },
			wantErr: errDirLink,
		},
		{
			name:    "link with a . element",
			dir:     func(base string) string { return base + "/l/." },
			wantErr: errDirLink,
		},
		{
			name:    "link with a . element and a separator",
			dir:     func(base string) string { return base + "/l/./" },
			wantErr: errDirLink,
		},
		{
			name:    "link with several . elements",
			dir:     func(base string) string { return base + "/l/./." },
			wantErr: errDirLink,
		},
		{
			name:    "final link behind . elements",
			dir:     func(base string) string { return base + "/../out/pg_wal/././/." },
			wantErr: errDirLink,
		},
		{
			name:   "cleaned path does not exist",
			dir:    func(base string) string { return base + "/l/../real" },
			wantIn: func(b string) string { return filepath.Join(b, "out", "real") },
		},
		{
			name:   "link then ..",
			dir:    func(base string) string { return base + "/l/.." },
			wantIn: func(base string) string { return filepath.Join(base, "out") },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// base/dst is the lexical parent of the path; base/out is the real one.
			base := t.TempDir()
			mkdir(t, filepath.Join(base, "dst"))
			mkdir(t, filepath.Join(base, "out"))
			mkdir(t, filepath.Join(base, "out", "sub"))
			mkdir(t, filepath.Join(base, "out", "real"))
			mkdir(t, filepath.Join(base, "target"))
			walLink := filepath.Join(base, "out", "pg_wal")
			if err := os.Symlink("../target", walLink); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(base, "dst", "l")
			if err := os.Symlink("../out/sub", link); err != nil {
				t.Fatal(err)
			}
			if tt.prepare != nil {
				tt.prepare(t, filepath.Join(base, "dst"))
			}
			dst := filepath.Join(base, "dst")
			before := outside(t, base, "")
			data := bytes.NewReader(archive(fileItem("f", "x", 0o644))(t))
			opts := []Option{WithDir(tt.dir(dst)), WithMerge()}
			_, err := Tar(context.Background(), data, opts...)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("Tar() error = %v, want %v", err, tt.wantErr)
				}
				if after := outside(t, base, ""); !slices.Equal(after, before) {
					t.Errorf("paths = %v, want %v", after, before)
				}
				return
			}
			if err != nil {
				t.Fatalf("Tar() error = %v", err)
			}
			in := tt.wantIn(base)
			got, err := os.ReadFile(filepath.Join(in, "f"))
			if err != nil || string(got) != "x" {
				t.Errorf("file in %s = %q, %v, want %q", in, got, err, "x")
			}
			_, err = os.Lstat(filepath.Join(dst, "f"))
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("file in the lexical directory: %v", err)
			}
		})
	}
}

func TestTar_dirDot(t *testing.T) {
	dst := t.TempDir()
	t.Chdir(dst)
	for _, dir := range []string{".", "./", "././", "./."} {
		data := archive(fileItem("f", "x", 0o644))(t)
		_, err := Tar(context.Background(), bytes.NewReader(data),
			WithDir(dir), WithMerge())
		if err != nil {
			t.Fatalf("Tar(WithDir(%q)) error = %v", dir, err)
		}
		if got := tree(t, dst); len(got) != 1 {
			t.Errorf("WithDir(%q): tree = %v, want one file", dir, got)
		}
		if err := os.Remove(filepath.Join(dst, "f")); err != nil {
			t.Fatal(err)
		}
	}
}
