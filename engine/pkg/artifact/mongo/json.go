// cspell:ignore mongoexport mongodump

// Package mongo is documented in mongo.go.
package mongo

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	"github.com/mongodb/mongo-tools/common/db"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Escaping and Extended JSON wrappers can make a line much larger than BSON.
// Bound a broken export with missing newlines independently of the file size.
const maxJSON = 8 * db.MaxBSONSize

// Struct decoding matches keys without regard to case. A different spelling
// must not identify the collection, even when the value happens to match.
type metadata map[string]json.RawMessage

func (m metadata) name() string {
	var name string
	if json.Unmarshal(m["collectionName"], &name) != nil {
		return ""
	}
	return name
}

// object reads a single metadata object, not a series of export records.
func object(dst any) func(input) error {
	return func(in input) error {
		data, err := io.ReadAll(io.LimitReader(&in, maxJSON+1))
		if err != nil {
			return err
		}
		if len(data) > maxJSON || !utf8.Valid(data) || json.Unmarshal(data, dst) != nil {
			return errors.New("invalid JSON metadata")
		}
		return nil
	}
}

// checkPrelude follows mongorestore: a library dump can have an empty tool version.
func checkPrelude(in input) error {
	var p struct {
		ServerVersion string
		ToolVersion   string
	}
	if err := object(&p)(in); err != nil {
		return err
	}
	_, err := serverVersion(p.ServerVersion)
	return err
}

// checkLines also checks the entire JSON text: the driver decodes only one value
// and does not guarantee that the rest of the line is empty.
func checkLines(in input) error {
	r := bufio.NewReader(&in)
	for n := 1; ; n++ {
		if err := in.ctx.Err(); err != nil {
			return err
		}
		line, err := nextLine(r)
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read JSON line %d: %w", n, err)
		}
		var doc bson.D
		if !utf8.Valid(line) || !json.Valid(line) || bytes.TrimSpace(line)[0] != '{' ||
			bson.UnmarshalExtJSON(line, true, &doc) != nil {
			return fmt.Errorf("invalid Extended JSON on line %d", n)
		}
	}
}

// nextLine requires the final LF written by mongoexport, even on the last record.
func nextLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > maxJSON {
			return nil, errors.New("JSON line too long")
		}
		line = append(line, part...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}
