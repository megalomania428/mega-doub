// cspell:ignore mongodump nosec

// Package mongodb is documented in mongodb.go.
package mongodb

import (
	"crypto/sha1" // #nosec G505 -- mongodump names // DevSkim: ignore DS126858
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Suffixes of the files of a collection that mongodump writes.
const (
	bsonSuffix     = ".bson"
	metadataSuffix = ".metadata.json"
)

// preludeFile is the file of a database dump of mongodump without a collection.
const preludeFile = "prelude.json"

// bucketsPrefix starts the name of the collection of the buckets of a time series, whose
// data mongodump writes before MongoDB 8.3.
const bucketsPrefix = "system.buckets."

// Lengths of the file names of mongodump: a longer escaped name keeps its first bytes,
// the delimiter %24 and the digest of the whole name.
const (
	maxStem   = 238
	stemBytes = 208
)

var errNoDump = errors.New("the temporary directory of the database holds other " +
	"files than the dump")

// FileStem returns the escaped and possibly shortened collection name of mongodump.
func FileStem(collection string) string {
	return fileStem(collection)
}

// fileStem returns the file name of a collection without a suffix as mongodump makes
// it (outputPath, mongo-tools 100.20.1): the escaped name; beyond maxStem bytes, its
// start, %24 and the base64 SHA-1 of the name.
func fileStem(collection string) string {
	escaped := url.QueryEscape(collection)
	if len(escaped) <= maxStem {
		return escaped
	}
	// #nosec G401 -- the digest of the file names of mongodump, no security.
	sum := sha1.Sum([]byte(collection)) // DevSkim: ignore DS126858
	return escaped[:stemBytes] + "%24" + base64.RawURLEncoding.EncodeToString(sum[:])
}

// flatten moves the files of the database that mongodump wrote into <out>/<database>
// up into part, so part is the directory of the database, and removes the emptied
// directories.
func flatten(part, out, database string) error {
	// A worker of an earlier instance that still creates a file creates it in its own
	// directory, which fails flatten, and does not truncate a file of this dump.
	ok, err := holds(part, filepath.Base(out))
	if err != nil || !ok {
		return err
	}
	// mongodump writes no directory when every collection was dropped before it listed
	// them: part and out hold nothing then, and check finds the collections missing.
	ok, err = holds(out, database)
	if err == nil && ok {
		err = moveUp(filepath.Join(out, database), part)
	}
	if err != nil {
		return err
	}
	return os.Remove(out)
}

// holds reports whether dir holds the directory name; it returns false when dir is
// empty and errNoDump when dir holds anything else.
func holds(dir, name string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		return false, err
	}
	if len(entries) != 1 || entries[0].Name() != name || !entries[0].IsDir() {
		return false, errNoDump
	}
	return true, nil
}

// moveUp moves the entries of sub into dir and removes the emptied sub.
func moveUp(sub, dir string) error {
	files, err := os.ReadDir(sub)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := os.Rename(filepath.Join(sub, f.Name()),
			filepath.Join(dir, f.Name())); err != nil {
			return err
		}
	}
	return os.Remove(sub)
}

// metadata is the part of a file *.metadata.json that the checks read.
type metadata struct {
	CollectionName string `json:"collectionName"`
	Type           string `json:"type"`
}

// readMetadata parses every *.metadata.json of dir and returns them by the name of the
// collection with their stems. A file that is not JSON or has no collectionName, or two
// files of one collection, are errors.
func readMetadata(dir string) (map[string]string, map[string]metadata, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	stems := map[string]string{}
	all := map[string]metadata{}
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(name, metadataSuffix) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, nil, err
		}
		var m metadata
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, nil, fmt.Errorf("%s is not valid JSON: %w", name, err)
		}
		if m.CollectionName == "" {
			return nil, nil, fmt.Errorf("%s has no collectionName", name)
		}
		if _, ok := stems[m.CollectionName]; ok {
			return nil, nil, fmt.Errorf("%s repeats the collection %q", name,
				m.CollectionName)
		}
		stems[m.CollectionName] = strings.TrimSuffix(name, metadataSuffix)
		all[m.CollectionName] = m
	}
	return stems, all, nil
}

// lstat is os.Lstat; the tests replace it.
var lstat = os.Lstat

// regular reports whether path is a regular file; a failure other than a missing file
// is an error.
func regular(path string) (bool, error) {
	info, err := lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

// dataNames returns the names of the files with the data of the collection of the type
// that mongodump can write: <stem>.bson and, for a time series, the file of its buckets;
// a view has none.
func dataNames(collection, typ string) []string {
	if typ == typeView {
		return nil
	}
	names := []string{fileStem(collection) + bsonSuffix}
	if typ == typeTimeseries {
		names = append(names, fileStem(bucketsPrefix+collection)+bsonSuffix)
	}
	return names
}

// dataFiles returns the names of dataNames that exist in dir as regular files.
func dataFiles(dir, collection, typ string) ([]string, error) {
	var found []string
	for _, name := range dataNames(collection, typ) {
		ok, err := regular(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if ok {
			found = append(found, name)
		}
	}
	return found, nil
}

// checked is the result of check.
type checked struct {
	// extras are the collections outside the selection that appeared after the list of
	// the source: their files are removed.
	extras []string
	// missing are the expected collections without a metadata file: dropped after the
	// list, or lost.
	missing []string
	// orphans are the removed files that belong to no metadata file: mongodump writes
	// no metadata of a collection dropped during the dump.
	orphans []string
	// files is the number of the regular files that stay in the directory.
	files int64
}

// check checks the directory dir of a dump against expected, the collections of the
// list by name with their types. A collection outside the list stays if selected is
// true for it, any other is an extra and is removed.
func check(dir string, expected map[string]string, selected func(string) bool) (
	checked, error) {
	if err := onlyFiles(dir); err != nil {
		return checked{}, err
	}
	// Every *.metadata.json must be JSON with collectionName.
	stems, all, err := readMetadata(dir)
	if err != nil {
		return checked{}, err
	}
	var res checked
	for _, name := range slices.Sorted(maps.Keys(expected)) {
		typ := expected[name]
		// An expected collection without its *.metadata.json at the stem of mongodump is
		// missing.
		if stems[name] != fileStem(name) {
			res.missing = append(res.missing, name)
			continue
		}
		// A view needs nothing else, a time series needs <stem>.bson or the file of its
		// buckets, any other type <stem>.bson, which may be empty.
		if typ == typeView {
			continue
		}
		found, err := dataFiles(dir, name, typ)
		if err != nil {
			return checked{}, err
		}
		if len(found) == 0 {
			return checked{}, fmt.Errorf("collection %q has no data file", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(stems)) {
		if _, ok := expected[name]; ok || selected(name) {
			continue
		}
		res.extras = append(res.extras, name)
		remove, err := dataFiles(dir, name, all[name].Type)
		if err != nil {
			return checked{}, err
		}
		for _, file := range append(remove, stems[name]+metadataSuffix) {
			if err := os.Remove(filepath.Join(dir, file)); err != nil {
				return checked{}, err
			}
		}
		delete(stems, name)
	}
	// An entry that is not a regular file is an error, see onlyFiles.
	res.orphans, err = removeOrphans(dir, stems, all)
	if err != nil {
		return checked{}, err
	}
	res.files, err = countFiles(dir)
	return res, err
}

// removeOrphans removes the files of dir other than prelude.json and the files of the
// collections of stems, and returns their names.
func removeOrphans(dir string, stems map[string]string, all map[string]metadata) (
	[]string, error) {
	known := map[string]bool{preludeFile: true}
	// The data files are known by name: a failed look at the disk must not remove one.
	for name, stem := range stems {
		known[stem+metadataSuffix] = true
		for _, file := range dataNames(name, all[name].Type) {
			known[file] = true
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var orphans []string
	for _, e := range entries {
		if known[e.Name()] {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return nil, err
		}
		orphans = append(orphans, e.Name())
	}
	return orphans, nil
}

// onlyFiles returns errNoDump when dir holds an entry that is not a regular file: the
// directory of a late worker of an earlier instance (see flatten) must not be
// published.
func onlyFiles(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			return fmt.Errorf("%w: %s", errNoDump, e.Name())
		}
	}
	return nil
}

// countFiles returns the number of the regular files of dir.
func countFiles(dir string) (int64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var n int64
	for _, e := range entries {
		if e.Type().IsRegular() {
			n++
		}
	}
	return n, nil
}
