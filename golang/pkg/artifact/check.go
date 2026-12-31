// cspell:ignore dumpall rclone unrestrict

// Package artifact is documented in artifact.go.
package artifact

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// tailSize is how far from the end of a SQL dump its marker is searched, as when the
// dump is written: the key of \unrestrict after the marker of pg_dump fits in it.
const tailSize = 4 << 10

// Markers of complete SQL dumps: the whole comment blocks with the lines before and
// after them.
var (
	plainMarker   = []byte("\n--\n-- PostgreSQL database dump complete\n--\n")
	clusterMarker = []byte("\n--\n-- PostgreSQL database cluster dump complete\n--\n")
)

// unrestrict is the command that pg_dump 17.6 and later writes after the marker.
var unrestrict = []byte("\\unrestrict ")

// tarBlock is the size of a block of a tar archive.
const tarBlock = 512

var (
	errEmpty   = errors.New("empty file")
	errNoEntry = errors.New("empty directory")
	errTarEnd  = errors.New("tar archive without two zero blocks at the end")
)

// reader reads from r while ctx is live and counts the bytes read.
type reader struct {
	ctx     context.Context
	r       io.Reader
	n       int64
	nonZero int64 // offset after the last byte read that is not zero
}

// Read reads from r unless ctx is done.
func (x *reader) Read(p []byte) (int, error) {
	if err := x.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := x.r.Read(p)
	for i := n - 1; i >= 0; i-- {
		if p[i] != 0 {
			x.nonZero = x.n + int64(i) + 1
			break
		}
	}
	x.n += int64(n)
	return n, err
}

// openRegular opens the regular file at path. A symbolic link or another entry in place
// of a dump is no dump, and a link would check a file out of the restored copy.
func openRegular(path string) (*os.File, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %v", fi.Mode().Type())
	}
	return os.Open(path)
}

// readFile calls read with a reader of the regular file at path that stops when ctx is
// done and closes the file.
func readFile(ctx context.Context, path string, read func(r *reader) error) (err error) {
	f, err := openRegular(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	return read(&reader{ctx: ctx, r: f})
}

// checkSize checks that the regular file at path is not empty; other entries pass.
func checkSize(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if fi.Mode().IsRegular() && fi.Size() == 0 {
		return errEmpty
	}
	return nil
}

// checkTree checks that the directory at path has an entry. Partial files of rclone,
// regular files *.part right in the directory, do not count.
func checkTree(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	// Reading a large directory takes long, so a cancel during it is seen.
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".part") {
			return nil
		}
	}
	return errNoEntry
}

// checkPlain checks the marker at the end of a dump of pg_dump in the plain format.
func checkPlain(ctx context.Context, path string) error {
	return checkMarker(ctx, path, plainMarker, onlyEnd)
}

// checkCluster checks the marker at the end of a dump of pg_dumpall.
func checkCluster(ctx context.Context, path string) error {
	return checkMarker(ctx, path, clusterMarker, onlyEnd)
}

// checkMarker checks that the file at path ends with marker within its last tailSize
// bytes and that end accepts what follows the marker. The data is not parsed, so a dump
// cut right after rows of data that repeat the marker block byte for byte passes.
func checkMarker(ctx context.Context, path string, marker []byte,
	end func(rest []byte) bool) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := openRegular(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if fi.Size() == 0 {
		return errEmpty
	}
	n := min(fi.Size(), tailSize)
	tail := make([]byte, n)
	if _, err := f.ReadAt(tail, fi.Size()-n); err != nil {
		return err
	}
	// A dump moved through Windows may end its lines with CRLF.
	tail = bytes.ReplaceAll(tail, []byte("\r\n"), []byte("\n"))
	i := bytes.LastIndex(tail, marker)
	if i < 0 || !end(tail[i+len(marker):]) {
		return fmt.Errorf("no marker %q at the end", bytes.TrimSpace(marker))
	}
	return nil
}

// onlyEnd tells whether rest, what follows the marker, holds only empty lines and one
// line of \unrestrict with its key.
func onlyEnd(rest []byte) bool {
	rest = bytes.TrimLeft(rest, "\n")
	if key, ok := bytes.CutPrefix(rest, unrestrict); ok {
		end := bytes.IndexByte(key, '\n')
		if end <= 0 || !alnum(key[:end]) {
			return false
		}
		rest = bytes.TrimLeft(key[end:], "\n")
	}
	return len(rest) == 0
}

// alnum tells whether b has only ASCII letters and digits, as a key of \unrestrict.
func alnum(b []byte) bool {
	for _, c := range b {
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return true
}

// checkTar reads every header and every entry of the tar archive at path to its end.
// archive/tar ends alike at two zero blocks, at one and at the end of the file, so the
// end is checked from the offsets: at least two blocks after the data of the last
// entry and after the last byte that is not zero, all of them zero. A header that
// archive/tar reads without an entry after it, as of a PAX record, is not zero.
func checkTar(ctx context.Context, path string) error {
	return readFile(ctx, path, readTar)
}

// readTar reads the tar archive from r for checkTar.
func readTar(r *reader) error {
	tr := tar.NewReader(r)
	var end int64 // offset of the block after the data of the last entry
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		// Names are not extracted, so an insecure name is no error here.
		if err != nil && (hdr == nil || !errors.Is(err, tar.ErrInsecurePath)) {
			return fmt.Errorf("read tar header: %w", err)
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return fmt.Errorf("read tar entry %q: %w", hdr.Name, err)
		}
		end = (r.n + tarBlock - 1) / tarBlock * tarBlock
	}
	// archive/tar stops on a zero block, so the bytes read after end are zeros.
	if _, err := io.Copy(zeros{}, r); err != nil {
		return fmt.Errorf("read tar end: %w", err)
	}
	end = max(end, (r.nonZero+tarBlock-1)/tarBlock*tarBlock)
	if r.n-end < 2*tarBlock {
		return errTarEnd
	}
	return nil
}

// zeros accepts only zero bytes.
type zeros struct{}

// Write fails on a byte that is not zero.
func (zeros) Write(p []byte) (int, error) {
	for _, b := range p {
		if b != 0 {
			return 0, errTarEnd
		}
	}
	return len(p), nil
}
