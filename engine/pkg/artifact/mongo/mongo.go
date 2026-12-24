// cspell:ignore bufferless mongodump oplog

// Package mongo checks restored MongoDB artifacts without contacting a server.
package mongo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/mongodb/mongo-tools/common/db"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/megalomania428/mega-doub/engine/pkg/source/mongodb"
	"github.com/megalomania428/mega-doub/pkg/artifact"
	"github.com/megalomania428/mega-doub/pkg/dump"
)

// Both directory formats have the same unit of restoration: one complete database.
const (
	kindDatabase = "mongo-database"
	kindArchive  = "mongo-archive"
	kindOplog    = "mongo-oplog"
	kindPrelude  = "mongo-prelude"
	preludeFile  = "prelude.json"
)

var once sync.Once

// Register installs the MongoDB checks and layout once, even across commands.
func Register() {
	once.Do(func() {
		artifact.Register(kindDatabase, checkDatabase)
		artifact.Register(kindArchive, read(checkArchive))
		artifact.Register(kindOplog, read(checkOplog))
		artifact.Register(kindPrelude, read(checkPrelude))
		artifact.RegisterLayout(mongodb.Type, layout)
	})
}

// layout cannot infer a directory's format from a single entry: a JSON collection
// named prelude has the same file name as the prelude of a mongodump directory.
func layout(rel string, dir bool) (root, kind string) {
	base, _, nested := strings.Cut(rel, "/")
	if dir || nested {
		if _, ok := dump.ItemName(base); ok {
			return base, kindDatabase
		}
		return "", ""
	}
	switch rel {
	case "dump.archive":
		return rel, kindArchive
	case "oplog.bson":
		return rel, kindOplog
	case preludeFile:
		return rel, kindPrelude
	}
	return "", ""
}

// input checks the context even inside library calls that read several blocks.
type input struct {
	ctx     context.Context
	file    *os.File
	readErr error
}

func (in *input) Read(p []byte) (int, error) {
	if err := in.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := in.file.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		in.readErr = err
	}
	return n, err
}

// read rejects links and special files before opening them. Some library errors
// lose their causes, so cancellation is also checked after decoding.
func read(decode func(input) error) artifact.Check {
	return func(ctx context.Context, path string) (err error) {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("expected a regular file")
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, f.Close()) }()
		err = decode(input{ctx: ctx, file: f})
		return errors.Join(ctx.Err(), err)
	}
}

// checkOplog checks the standalone stream, which has no collection metadata.
func checkOplog(in input) error {
	return in.bson(true)
}

// bson decodes one document at a time. A whole empty stream is valid, including
// when no operation was recorded during the dump.
func (in *input) bson(oplog bool) error {
	source := db.NewBufferlessBSONSource(io.NopCloser(in))
	if oplog {
		// mongorestore allows an extra 16 KiB for the operation envelope.
		source.SetMaxBSONSize(db.MaxBSONSize + 16*1024)
	}
	for n := 1; ; n++ {
		raw := source.LoadNext()
		if raw == nil {
			if in.readErr != nil {
				return fmt.Errorf("read BSON document %d: %w", n, in.readErr)
			}
			if source.Err() != nil {
				return fmt.Errorf("cannot read BSON document %d", n)
			}
			return nil
		}
		if err := document(raw); err != nil {
			return fmt.Errorf("document %d: %w", n, err)
		}
	}
}

// document checks the framing as well as nested values. Decoder diagnostics may
// contain values from the backup and must not reach the report.
func document(raw bson.Raw) error {
	var doc bson.D
	if raw.Validate() != nil || bson.Unmarshal(raw, &doc) != nil {
		return errors.New("invalid BSON document")
	}
	return nil
}
