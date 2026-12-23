// cspell:ignore defn oids PGDMP relkind Stmt tableam tableoid tablespace

// Package artifact is documented in artifact.go.
package artifact

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
)

// The custom format of pg_dump, as written to a stream (pg_backup_archiver.c and
// pg_backup_custom.c of PostgreSQL 15 to 18): the header, the table of contents and a
// data block for each entry of the table with data. A stream has neither offsets of the
// blocks nor a mark of its end, so the file is read to its end and the blocks are
// matched with the table.
const (
	customMagic  = "PGDMP"
	customFormat = 1 // archCustom

	// Supported versions of the archive: 1.14 of PostgreSQL 15, 1.15 of 16 and 1.16 of
	// 17 and 18.
	customMajor    = 1
	customMinorMin = 14
	customMinorMax = 16

	// The last algorithm of compression of versions 1.15 and 1.16: none, gzip, lz4 and
	// zstd.
	customCompressionMax = 3

	// Flags of the offset of an entry: the offset of a stream is not set, an entry
	// without data has none.
	offsetNotSet = 1
	offsetSet    = 2
	offsetNoData = 3

	// Types of data blocks.
	blockData  = 1
	blockBlobs = 3
)

// customReader reads the values of the custom format.
type customReader struct {
	ctx     context.Context
	r       *bufio.Reader
	intSize int
	offSize int
}

// octet reads one byte; the end of the file is io.ErrUnexpectedEOF.
func (c *customReader) octet() (byte, error) {
	b, err := c.r.ReadByte()
	if errors.Is(err, io.EOF) {
		return 0, io.ErrUnexpectedEOF
	}
	return b, err
}

// skip reads n bytes.
func (c *customReader) skip(n int64) error {
	m, err := io.CopyN(io.Discard, c.r, n)
	if m < n && (err == nil || errors.Is(err, io.EOF)) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// integer reads an integer: a sign byte and intSize bytes, the least significant first.
func (c *customReader) integer() (int64, error) {
	sign, err := c.octet()
	if err != nil {
		return 0, err
	}
	var v uint64
	for i := range c.intSize {
		b, err := c.octet()
		if err != nil {
			return 0, err
		}
		v |= uint64(b) << (8 * i)
	}
	if v > math.MaxInt64 {
		return 0, fmt.Errorf("integer %d out of range", v)
	}
	if sign != 0 {
		return -int64(v), nil
	}
	return int64(v), nil
}

// str skips a string: its length as an integer and its bytes. A negative length is a
// null string, which str reports.
func (c *customReader) str() (null bool, err error) {
	n, err := c.integer()
	if err != nil {
		return false, err
	}
	if n < 0 {
		return true, nil
	}
	return false, c.skip(n)
}

// strs skips n strings.
func (c *customReader) strs(n int) error {
	for range n {
		if _, err := c.str(); err != nil {
			return err
		}
	}
	return nil
}

// checkCustom reads the dump of pg_dump in the custom format at path to its end: the
// header, the table of contents and the data blocks, and checks that each entry of the
// table with data has exactly one block. An archive version out of 1.14–1.16 gives an
// error that wraps ErrUnsupported after the header.
func checkCustom(ctx context.Context, path string) error {
	return readFile(ctx, path, func(r *reader) error {
		c := &customReader{ctx: ctx, r: bufio.NewReader(r)}
		minor, err := c.header()
		if err != nil {
			return fmt.Errorf("read header: %w", err)
		}
		withData, err := c.toc(minor)
		if err != nil {
			return fmt.Errorf("read table of contents: %w", err)
		}
		return c.blocks(withData)
	})
}

// header reads the header and returns the minor version of the archive.
func (c *customReader) header() (int, error) {
	magic := make([]byte, len(customMagic))
	if _, err := io.ReadFull(c.r, magic); err != nil {
		if errors.Is(err, io.EOF) {
			return 0, errEmpty
		}
		return 0, err
	}
	if string(magic) != customMagic {
		return 0, fmt.Errorf("no signature %s", customMagic)
	}
	var head [6]byte // major, minor, revision, intSize, offSize, format
	for i := range head {
		b, err := c.octet()
		if err != nil {
			return 0, err
		}
		head[i] = b
	}
	// The sizes and the format stand alike in every version, so they are checked before
	// the version.
	if head[3] == 0 || head[3] > 8 {
		return 0, fmt.Errorf("integer size %d", head[3])
	}
	if head[4] == 0 || head[4] > 8 {
		return 0, fmt.Errorf("offset size %d", head[4])
	}
	if head[5] != customFormat {
		return 0, fmt.Errorf("format %d is not custom", head[5])
	}
	major, minor, rev := head[0], head[1], head[2]
	if major != customMajor || minor < customMinorMin || minor > customMinorMax {
		return 0, fmt.Errorf("%w: archive version %d.%d.%d", ErrUnsupported, major, minor,
			rev)
	}
	c.intSize, c.offSize = int(head[3]), int(head[4])
	// The compression: a level as an integer in 1.14, a byte of the algorithm later.
	if minor == 14 {
		if _, err := c.integer(); err != nil {
			return 0, err
		}
	} else {
		alg, err := c.octet()
		if err != nil {
			return 0, err
		}
		if alg > customCompressionMax {
			return 0, fmt.Errorf("compression algorithm %d", alg)
		}
	}
	// The time of the dump as seven integers, then the names of the database, of the
	// version of the server and of the version of pg_dump.
	for range 7 {
		if _, err := c.integer(); err != nil {
			return 0, err
		}
	}
	return int(minor), c.strs(3)
}

// toc reads the table of contents and returns the identifiers of its entries with
// data.
func (c *customReader) toc(minor int) (map[int64]bool, error) {
	n, err := c.integer()
	if err != nil {
		return nil, err
	}
	if n < 0 {
		return nil, fmt.Errorf("entry count %d", n)
	}
	ids := map[int64]bool{}
	withData := map[int64]bool{}
	for i := range n {
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		id, data, err := c.entry(minor)
		if err != nil {
			return nil, fmt.Errorf("entry %d: %w", i+1, err)
		}
		if ids[id] {
			return nil, fmt.Errorf("entry %d: dump id %d again", i+1, id)
		}
		ids[id] = true
		if data {
			withData[id] = true
		}
	}
	return withData, nil
}

// entry reads one entry of the table of contents and returns its identifier and
// whether it has data.
func (c *customReader) entry(minor int) (id int64, data bool, err error) {
	id, err = c.integer()
	if err != nil {
		return 0, false, err
	}
	if id <= 0 {
		return 0, false, fmt.Errorf("dump id %d", id)
	}
	dumper, err := c.integer() // hadDumper
	if err != nil {
		return 0, false, err
	}
	if err := c.strs(4); err != nil { // tableoid, oid, tag, desc
		return 0, false, err
	}
	if _, err := c.integer(); err != nil { // section
		return 0, false, err
	}
	// defn, dropStmt, copyStmt, namespace, tablespace, tableam.
	if err := c.strs(6); err != nil {
		return 0, false, err
	}
	if minor >= 16 {
		if _, err := c.integer(); err != nil { // relkind
			return 0, false, err
		}
	}
	if err := c.strs(2); err != nil { // owner, the obsolete "with oids"
		return 0, false, err
	}
	for { // dependencies up to a null string
		null, err := c.str()
		if err != nil {
			return 0, false, err
		}
		if null {
			break
		}
	}
	flag, err := c.octet()
	if err != nil {
		return 0, false, err
	}
	if err := c.skip(int64(c.offSize)); err != nil {
		return 0, false, err
	}
	switch flag {
	case offsetNotSet, offsetSet:
		data = true
	case offsetNoData:
	default:
		return 0, false, fmt.Errorf("offset flag %d", flag)
	}
	// pg_dump sets both from the data dumper of the entry, and pg_restore reads the data
	// only of an entry with a dumper.
	if data != (dumper != 0) {
		return 0, false, fmt.Errorf("offset flag %d of an entry with dumper flag %d", flag,
			dumper)
	}
	return id, data, nil
}

// blocks reads the data blocks to the end of the file and checks them against withData.
func (c *customReader) blocks(withData map[int64]bool) error {
	seen := map[int64]bool{}
	for {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		t, err := c.r.ReadByte()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		id, err := c.integer()
		if err != nil {
			return fmt.Errorf("read data block: %w", err)
		}
		if !withData[id] || seen[id] {
			return fmt.Errorf("data block of entry %d out of the table of contents", id)
		}
		seen[id] = true
		if err := c.block(t); err != nil {
			return fmt.Errorf("read data block of entry %d: %w", id, err)
		}
	}
	if len(seen) != len(withData) {
		return fmt.Errorf("%d of %d data blocks", len(seen), len(withData))
	}
	return nil
}

// block reads the chunks of a data block of type t: the chunks of the data, or of each
// large object up to the object identifier 0.
func (c *customReader) block(t byte) error {
	switch t {
	case blockData:
		return c.chunks()
	case blockBlobs:
		for {
			oid, err := c.integer()
			if err != nil {
				return err
			}
			if oid == 0 {
				return nil
			}
			if err := c.chunks(); err != nil {
				return err
			}
		}
	}
	return fmt.Errorf("block type %d", t)
}

// chunks reads chunks up to the one of length 0.
func (c *customReader) chunks() error {
	for {
		n, err := c.integer()
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		if n < 0 {
			return fmt.Errorf("chunk length %d", n)
		}
		if err := c.skip(n); err != nil {
			return err
		}
	}
}
