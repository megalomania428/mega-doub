// cspell:ignore mongodump timeseries

// Package mongo is documented in mongo.go.
package mongo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/megalomania428/mega-doub/engine/pkg/source/mongodb"
	"github.com/megalomania428/mega-doub/pkg/dump"
)

const metadataSuffix = ".metadata.json"

// database keeps the file set for pairing, not the contents of the collections.
type database struct {
	ctx   context.Context
	dir   string
	files map[string]bool
}

// A reversible file name can still encode bytes that MongoDB cannot name.
func validName(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// checkDatabase accepts an empty directory: the last collection may have been
// dropped after the source selected the database.
func checkDatabase(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("expected a database directory")
	}
	base := filepath.Base(path)
	if name, ok := dump.ItemName(base); !validName(base) || (ok && !validName(name)) {
		return errors.New("invalid database name")
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	d := database{ctx: ctx, dir: path, files: make(map[string]bool, len(entries))}
	isDump := false
	var export string
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%s: expected a regular file", name)
		}
		d.files[name] = true
		switch {
		case strings.HasSuffix(name, ".bson"):
			isDump = true
		case name == preludeFile || strings.HasSuffix(name, metadataSuffix):
			service, err := d.dumpEntry(name)
			if err != nil {
				return err
			}
			if service {
				isDump = true
			} else if export == "" {
				export = name
			}
		}
	}
	if isDump {
		if export != "" {
			return fmt.Errorf("%s: export file in BSON dump", export)
		}
		return d.checkDump(entries)
	}
	for _, entry := range entries {
		name := entry.Name()
		stem, ok := strings.CutSuffix(name, ".json")
		collection, valid := dump.ItemName(stem)
		if !ok || !valid || !validName(collection) {
			return fmt.Errorf("unexpected export file %q", name)
		}
		if err := d.check(name, checkLines); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// check adds the entry name to errors even when the decoder has no file context.
func (d database) check(name string, decode func(input) error) error {
	if err := read(decode)(d.ctx, filepath.Join(d.dir, name)); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// dumpEntry distinguishes a view-only dump from an export with the same names:
// mongodump writes metadata without the final newline of a nonempty export.
func (d database) dumpEntry(name string) (bool, error) {
	var service bool
	err := d.check(name, func(in input) error {
		size, err := in.file.Seek(0, io.SeekEnd)
		if err != nil || size == 0 {
			return err
		}
		var last [1]byte
		_, err = in.file.ReadAt(last[:], size-1)
		service = last[0] != '\n'
		return err
	})
	return service, err
}

// checkDump accounts for every data file exactly once. A view has only metadata.
func (d database) checkDump(entries []os.DirEntry) error {
	claimed := make(map[string]bool)
	for _, entry := range entries {
		name := entry.Name()
		if err := d.ctx.Err(); err != nil {
			return err
		}
		switch {
		case name == preludeFile:
			if err := d.check(name, checkPrelude); err != nil {
				return err
			}
		case strings.HasSuffix(name, metadataSuffix):
			if err := d.pair(name, claimed); err != nil {
				return err
			}
		case !strings.HasSuffix(name, ".bson"):
			return fmt.Errorf("unexpected dump file %q", name)
		}
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".bson") {
			continue
		}
		if !claimed[name] {
			return fmt.Errorf("%s: data without matching collection metadata", name)
		}
		decode := func(in input) error { return in.bson(false) }
		if err := d.check(name, decode); err != nil {
			return err
		}
	}
	return d.ctx.Err()
}

// pair computes both possible time series stems from the logical name: shortening
// happens after adding the bucket prefix, so stripping it would not be reversible.
func (d database) pair(name string, claimed map[string]bool) error {
	var m metadata
	if err := d.check(name, object(&m)); err != nil {
		return err
	}
	collection := m.name()
	stem := mongodb.FileStem(collection)
	if collection == "" || !validName(collection) || name != stem+metadataSuffix {
		return fmt.Errorf("%s: missing or mismatched collection name", name)
	}
	data := stem + ".bson"
	var typ string
	if raw, ok := m["type"]; ok && json.Unmarshal(raw, &typ) != nil {
		return fmt.Errorf("%s: invalid collection type", name)
	}
	switch typ {
	case "view":
		return nil
	case "timeseries":
		if !d.files[data] {
			data = mongodb.FileStem("system.buckets."+collection) + ".bson"
		}
	}
	if !d.files[data] || claimed[data] {
		return fmt.Errorf("%s: missing or shared data file", name)
	}
	claimed[data] = true
	return nil
}
