// cspell:ignore relkind testkey

package artifact

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sample returns the path of the sample name in testdata.
func sample(name string) string {
	return filepath.Join("testdata", name)
}

// readSample returns the content of the sample name in testdata.
func readSample(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(sample(name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// patched returns a copy of data with b at offset i.
func patched(data []byte, i int, b byte) []byte {
	out := bytes.Clone(data)
	out[i] = b
	return out
}

// treeWith makes a directory with entries of the given names, a name ending with "/"
// is a directory, a name ending with "@" is a dangling symbolic link without the "@",
// and returns its path.
func treeWith(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		p := filepath.Join(dir, n)
		var err error
		switch {
		case strings.HasSuffix(n, "/"):
			err = os.Mkdir(p, 0o700)
		case strings.HasSuffix(n, "@"):
			err = os.Symlink("missing", strings.TrimSuffix(p, "@"))
		default:
			err = os.WriteFile(p, []byte("x"), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// linkTo returns the path of a symbolic link to the sample name.
func linkTo(t *testing.T, name string) string {
	t.Helper()
	target, err := filepath.Abs(sample(name))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), name)
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	return p
}

// tarOf returns a tar archive with one file of the given name as archive/tar writes it:
// the entry and two zero blocks.
func tarOf(t *testing.T, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// customOf returns a custom archive of version 1.16 with entries of the given dump
// identifiers, with an empty data block for each of them if data is set.
func customOf(data bool, ids ...int64) []byte {
	return customWith(data, data, ids...)
}

// customWith returns customOf(data, ids...) with the flag of the data dumper of each
// entry set to dumper.
func customWith(dumper, data bool, ids ...int64) []byte {
	var b bytes.Buffer
	integer := func(v int64) {
		sign := byte(0)
		if v < 0 {
			sign, v = 1, -v
		}
		b.WriteByte(sign)
		for i := range 4 {
			b.WriteByte(byte(v >> (8 * i)))
		}
	}
	str := func(s string) {
		integer(int64(len(s)))
		b.WriteString(s)
	}
	b.WriteString(customMagic)
	b.Write([]byte{customMajor, customMinorMax, 0, 4, 8, customFormat, 0})
	for range 7 {
		integer(0)
	}
	for range 3 {
		str("x")
	}
	integer(int64(len(ids)))
	for _, id := range ids {
		integer(id)
		if dumper {
			integer(1) // hadDumper
		} else {
			integer(0) // hadDumper
		}
		for range 4 {
			str("x")
		}
		integer(0) // section
		for range 6 {
			str("")
		}
		integer(0) // relkind
		for range 2 {
			str("")
		}
		integer(-1) // no dependencies
		if data {
			b.WriteByte(offsetNotSet)
		} else {
			b.WriteByte(offsetNoData)
		}
		b.Write(make([]byte, 8))
	}
	for _, id := range ids {
		if data {
			b.WriteByte(blockData)
			integer(id)
			integer(0) // the last chunk
		}
	}
	return b.Bytes()
}

// cancelAfter is a context that is canceled after n calls of Err.
type cancelAfter struct {
	context.Context
	n int
}

// Err reports the cancel after n calls.
func (c *cancelAfter) Err() error {
	if c.n == 0 {
		return context.Canceled
	}
	c.n--
	return nil
}

func TestVerify_samples(t *testing.T) {
	pg18 := readSample(t, "pg18.dump")
	newer := patched(pg18, 6, customMinorMax+1)
	// A dump cut after rows of data with the text of the marker block.
	rowMarker := []byte("COPY public.notes (body) FROM stdin;\n" +
		"--\n-- PostgreSQL database dump complete\n--\n" +
		"second note\n")
	unrestricted := []byte("SET x = 1;\n\n--\n-- PostgreSQL database dump complete\n--\n\n" +
		"\\unrestrict testkey\n\n")
	// crlf returns b with the lines ended by CRLF, also when b has them so already, as
	// after a checkout with core.autocrlf.
	crlf := func(b []byte) []byte {
		lf := bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
		return bytes.ReplaceAll(lf, []byte("\n"), []byte("\r\n"))
	}
	tarData := readSample(t, "dump.tar")
	small := tarOf(t, "f")
	// An archive cut after the PAX record of a long name, before the header of the file.
	paxCut := tarOf(t, strings.Repeat("a", 101))[:2*tarBlock]
	type args struct {
		kind string
		path string
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
		wantIs  error
	}{
		{name: "custom 15", args: args{kind: KindCustom, path: sample("pg15.dump")}},
		{
			name:    "custom 15 cut in data",
			args:    args{kind: KindCustom, path: sample("pg15-cut-data.dump")},
			wantErr: true,
		},
		{
			name:    "custom 15 cut at a block",
			args:    args{kind: KindCustom, path: sample("pg15-cut-block.dump")},
			wantErr: true,
		},
		{name: "custom 16", args: args{kind: KindCustom, path: sample("pg16.dump")}},
		{
			name:    "custom 16 cut in data",
			args:    args{kind: KindCustom, path: sample("pg16-cut-data.dump")},
			wantErr: true,
		},
		{
			name:    "custom 16 cut at a block",
			args:    args{kind: KindCustom, path: sample("pg16-cut-block.dump")},
			wantErr: true,
		},
		{name: "custom 18", args: args{kind: KindCustom, path: sample("pg18.dump")}},
		{
			name:    "custom 18 cut in data",
			args:    args{kind: KindCustom, path: sample("pg18-cut-data.dump")},
			wantErr: true,
		},
		{
			name:    "custom 18 cut at a block",
			args:    args{kind: KindCustom, path: sample("pg18-cut-block.dump")},
			wantErr: true,
		},
		{
			name:    "custom of a newer version",
			args:    args{kind: KindCustom, path: writeFile(t, newer)},
			wantErr: true,
			wantIs:  ErrUnsupported,
		},
		{
			name:    "custom of a newer version with a wrong integer size",
			args:    args{kind: KindCustom, path: writeFile(t, patched(newer, 8, 0))},
			wantErr: true,
		},
		{
			name: "custom without data",
			args: args{kind: KindCustom, path: writeFile(t, customOf(false, 1, 2))},
		},
		{
			name: "custom with empty data blocks",
			args: args{kind: KindCustom, path: writeFile(t, customOf(true, 1, 2))},
		},
		{
			name:    "custom with an unknown compression",
			args:    args{kind: KindCustom, path: writeFile(t, patched(pg18, 11, 255))},
			wantErr: true,
		},
		{
			name: "custom with data of an entry without a dumper",
			args: args{
				kind: KindCustom,
				path: writeFile(t, customWith(false, true, 1)),
			},
			wantErr: true,
		},
		{
			name: "custom without data of an entry with a dumper",
			args: args{
				kind: KindCustom,
				path: writeFile(t, customWith(true, false, 1)),
			},
			wantErr: true,
		},
		{
			name:    "custom as a symbolic link",
			args:    args{kind: KindCustom, path: linkTo(t, "pg18.dump")},
			wantErr: true,
		},
		{
			name:    "plain as a symbolic link",
			args:    args{kind: KindPlain, path: linkTo(t, "plain.sql")},
			wantErr: true,
		},
		{
			name:    "tar as a symbolic link",
			args:    args{kind: KindTar, path: linkTo(t, "dump.tar")},
			wantErr: true,
		},
		{
			name:    "custom with a repeated dump id",
			args:    args{kind: KindCustom, path: writeFile(t, customOf(false, 1, 1))},
			wantErr: true,
		},
		{
			name:    "custom of another format",
			args:    args{kind: KindCustom, path: writeFile(t, patched(pg18, 10, 3))},
			wantErr: true,
		},
		{
			name:    "custom without signature",
			args:    args{kind: KindCustom, path: sample("dump.tar")},
			wantErr: true,
		},
		{
			name:    "custom empty",
			args:    args{kind: KindCustom, path: writeFile(t, nil)},
			wantErr: true,
			wantIs:  errEmpty,
		},
		{
			name:    "custom header only",
			args:    args{kind: KindCustom, path: writeFile(t, pg18[:12])},
			wantErr: true,
		},
		{name: "plain", args: args{kind: KindPlain, path: sample("plain.sql")}},
		{
			name:    "plain cut",
			args:    args{kind: KindPlain, path: sample("plain-cut.sql")},
			wantErr: true,
		},
		{
			name:    "plain cut at a row with the text of the marker",
			args:    args{kind: KindPlain, path: writeFile(t, rowMarker)},
			wantErr: true,
		},
		{
			name: "plain with \\unrestrict after the marker",
			args: args{kind: KindPlain, path: writeFile(t, unrestricted)},
		},
		{
			name: "plain with CRLF",
			args: args{kind: KindPlain, path: writeFile(t, crlf(unrestricted))},
		},
		{
			name:    "plain with CRLF cut at a row with the text of the marker",
			args:    args{kind: KindPlain, path: writeFile(t, crlf(rowMarker))},
			wantErr: true,
		},
		{
			name: "plain with a command after \\unrestrict",
			args: args{kind: KindPlain, path: writeFile(t,
				append(bytes.Clone(unrestricted), "SET x = 2;\n"...))},
			wantErr: true,
		},
		{
			name:    "plain empty",
			args:    args{kind: KindPlain, path: writeFile(t, nil)},
			wantErr: true,
			wantIs:  errEmpty,
		},
		{name: "cluster", args: args{kind: KindCluster, path: sample("cluster.sql")}},
		{
			name: "cluster with CRLF",
			args: args{
				kind: KindCluster,
				path: writeFile(t, crlf(readSample(t, "cluster.sql"))),
			},
		},
		{
			name: "cluster cut with CRLF",
			args: args{
				kind: KindCluster,
				path: writeFile(t, crlf(readSample(t, "cluster-cut.sql"))),
			},
			wantErr: true,
		},
		{
			name:    "cluster cut",
			args:    args{kind: KindCluster, path: sample("cluster-cut.sql")},
			wantErr: true,
		},
		{
			name:    "cluster marker in a plain dump",
			args:    args{kind: KindCluster, path: sample("plain.sql")},
			wantErr: true,
		},
		{name: "tar", args: args{kind: KindTar, path: sample("dump.tar")}},
		{
			name:    "tar cut",
			args:    args{kind: KindTar, path: sample("dump-cut.tar")},
			wantErr: true,
		},
		{
			name:    "tar without end blocks",
			args:    args{kind: KindTar, path: sample("dump-no-end.tar")},
			wantErr: true,
			wantIs:  errTarEnd,
		},
		{
			name:    "tar with one end block",
			args:    args{kind: KindTar, path: writeFile(t, small[:len(small)-tarBlock])},
			wantErr: true,
			wantIs:  errTarEnd,
		},
		{
			name:    "tar with data after the end",
			args:    args{kind: KindTar, path: writeFile(t, append(bytes.Clone(tarData), 'x'))},
			wantErr: true,
			wantIs:  errTarEnd,
		},
		{
			name: "tar written by archive/tar",
			args: args{kind: KindTar, path: writeFile(t, small)},
		},
		{
			name:    "tar cut after a PAX record",
			args:    args{kind: KindTar, path: writeFile(t, paxCut)},
			wantErr: true,
			wantIs:  errTarEnd,
		},
		{
			name:    "tar empty",
			args:    args{kind: KindTar, path: writeFile(t, nil)},
			wantErr: true,
			wantIs:  errTarEnd,
		},
		{name: "tree", args: args{kind: KindTree, path: sample("tree")}},
		{name: "tree with a directory", args: args{kind: KindTree, path: treeWith(t, "sub/")}},
		{
			name: "tree with a partial directory",
			args: args{kind: KindTree, path: treeWith(t, "a.part/")},
		},
		{
			name: "tree with a partial symbolic link",
			args: args{kind: KindTree, path: treeWith(t, "a.part@")},
		},
		{
			name:    "tree empty",
			args:    args{kind: KindTree, path: t.TempDir()},
			wantErr: true,
			wantIs:  errNoEntry,
		},
		{
			name:    "tree of partial files",
			args:    args{kind: KindTree, path: treeWith(t, "a.part")},
			wantErr: true,
			wantIs:  errNoEntry,
		},
		{
			name:    "tree of a file",
			args:    args{kind: KindTree, path: sample("plain.sql")},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Verify(context.Background(), tt.args.kind, tt.args.path)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Verify() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("Verify() error = %v, want %v", err, tt.wantIs)
			}
			if tt.wantIs == nil && errors.Is(err, ErrUnsupported) {
				t.Errorf("Verify() error = %v, want no %v", err, ErrUnsupported)
			}
		})
	}
}

func TestVerify_canceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, kind := range []string{KindCustom, KindTar} {
		t.Run(kind, func(t *testing.T) {
			path := sample("pg18.dump")
			if kind == KindTar {
				path = sample("dump.tar")
			}
			if err := Verify(ctx, kind, path); !errors.Is(err, context.Canceled) {
				t.Errorf("Verify() error = %v, want %v", err, context.Canceled)
			}
		})
	}
}

func Test_checkTree_canceled(t *testing.T) {
	// The context is canceled while the directory is read.
	ctx := &cancelAfter{Context: context.Background(), n: 1}
	if err := checkTree(ctx, sample("tree")); !errors.Is(err, context.Canceled) {
		t.Errorf("checkTree() error = %v, want %v", err, context.Canceled)
	}
}

func Test_customReader_canceled(t *testing.T) {
	tests := []struct {
		name string
		at   string
	}{
		{name: "between entries", at: "toc"},
		{name: "between blocks", at: "blocks"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The archive is read from memory and the context is canceled after the first
			// entry or block, so only the checks between them see the cancel.
			c := &customReader{
				ctx: context.Background(),
				r:   bufio.NewReader(bytes.NewReader(customOf(true, 1, 2))),
			}
			minor, err := c.header()
			if err != nil {
				t.Fatal(err)
			}
			if tt.at == "toc" {
				c.ctx = &cancelAfter{Context: context.Background(), n: 1}
			}
			withData, err := c.toc(minor)
			if tt.at == "toc" {
				if !errors.Is(err, context.Canceled) {
					t.Errorf("toc() error = %v, want %v", err, context.Canceled)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			c.ctx = &cancelAfter{Context: context.Background(), n: 1}
			if err := c.blocks(withData); !errors.Is(err, context.Canceled) {
				t.Errorf("blocks() error = %v, want %v", err, context.Canceled)
			}
		})
	}
}
