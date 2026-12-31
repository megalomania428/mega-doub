// cspell:ignore mariadb

// Package xtrabackup is documented in xtrabackup.go.
package xtrabackup

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The extensions of the data and of the indexes of a table of Aria and of the definition
// of a table of any engine.
const (
	ariaData  = ".MAD"
	ariaIndex = ".MAI"
	tableDef  = ".frm"
)

// partitionMark separates the name of a table from that of its partition in the names of
// their files.
const partitionMark = "#P#"

// The start of a binary definition of a table: its magic, the place of the code of the
// engine and that of the engine of the partitions, and the codes. They are the same in
// MariaDB 10.11, 11.4 and 11.8.
const (
	defMagic      = "\xfe\x01"
	defEngine     = 3
	defPartEngine = 61
	enginePart    = 20
	engineAria    = 42
)

// lockMark is in stderr of mariadb-backup before the locks of the copy, without which DDL
// damages it. The line of a taken lock is missing before MariaDB 10.11.14, 11.4.8 and
// 11.8.3, and a failed lock ends the program.
const lockMark = "Acquiring BACKUP LOCKS..."

// Errors of a copy of MariaDB whose renamed tables cannot be told.
var (
	errNoLocks = errors.New(`no "` + lockMark + `" in the output of ` + TypeMariaDB +
		": without the locks of the copy, as with no-lock in an option file, DDL during " +
		"the copy damages it")
	errNoCopyLines = errors.New("renamed tables of Aria cannot be checked: the output of " +
		TypeMariaDB + " has no line of a copied " + tableDef + " file")
)

// copiedFile finds the table and the extension in the text of mariadb-backup about a file
// that it copies into a directory. The first copy of the data of Aria has another text.
// The names of files have no spaces: the server encodes them.
var copiedFile = regexp.MustCompile(`Copying \./(\S+)(\.frm|\.MAD) to `)

// errRenamed returns the error of the renamed tables of Aria, nil without them: the
// program renames the copied files, or finds none, and loses the rows that the server
// had not written to them yet.
func errRenamed(tables []string) error {
	if len(tables) == 0 {
		return nil
	}
	return fmt.Errorf("%s: tables of Aria were renamed during the copy, which may lack "+
		"their rows: %s", TypeMariaDB, strings.Join(tables, ", "))
}

// ariaRenames collects the tables of Aria that a stream renames: from the path of a file
// to the names of its table from the first to the current one.
type ariaRenames map[string][]string

// rename notes the rename of a file; only those of Aria count.
func (a ariaRenames) rename(from, to string) {
	ext := path.Ext(from)
	if ext != ariaData && ext != ariaIndex {
		return
	}
	names, known := a[from]
	if !known {
		names = []string{strings.TrimSuffix(from, ext)}
	}
	names = append(names, strings.TrimSuffix(to, ext))
	delete(a, from)
	a[to] = names
}

// remove forgets the files of the tables whose definition matches: a table dropped after
// its rename has no rows to lose. A change of the engine removes the data only.
func (a ariaRenames) remove(match func(name string) bool) {
	maps.DeleteFunc(a, func(name string, _ []string) bool {
		return match(strings.TrimSuffix(name, path.Ext(name)) + tableDef)
	})
}

// err returns errRenamed of the tables, each with all its names.
func (a ariaRenames) err() error {
	var tables []string
	for _, names := range a {
		tables = append(tables, strings.Join(names, " -> "))
	}
	slices.Sort(tables)
	return errRenamed(slices.Compact(tables))
}

// tableCopies counts by the path of a table the texts of copiedFile about its definition
// and about its data of Aria in the output of mariadb-backup, and whether the definition
// came last.
type tableCopies struct {
	defs    map[string]int
	data    map[string]int
	defLast map[string]bool
}

// line notes the files in a line of the output.
func (c *tableCopies) line(line string) {
	for _, m := range copiedFile.FindAllStringSubmatch(line, -1) {
		table := path.Clean(m[1])
		c.defLast[table] = m[2] == tableDef
		if c.defLast[table] {
			c.defs[table]++
		} else {
			c.data[table]++
		}
	}
}

// check returns errRenamed of the renamed tables of Aria of the copy in root, or
// errNoCopyLines for a copy with definitions and an output without their copies.
func (c *tableCopies) check(root string) error {
	files := map[string][]string{}
	err := filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		table, ext := splitTable(filepath.ToSlash(rel))
		files[table] = append(files[table], ext)
		return nil
	})
	if err != nil {
		return err
	}
	var renamed []string
	for table, exts := range files {
		if !slices.Contains(exts, tableDef) {
			continue
		}
		if len(c.defs) == 0 {
			return errNoCopyLines
		}
		if c.defs[table] < 2 {
			continue
		}
		want, err := ariaDataExt(filepath.Join(root, filepath.FromSlash(table)+tableDef))
		if err != nil {
			return err
		}
		// The first definition is of the copy of all files. A later copy of a table prints
		// its data too, in the order of the directory, a rename does not. An unclear order
		// is an error: rows lost in silence are worse than a needless failure.
		alone := c.defLast[table] && c.defs[table] > c.data[table]+1
		// After a rename before the first copy the program finds no data.
		if want != "" && !slices.Contains(exts, want) || want == ariaData && alone {
			renamed = append(renamed, table)
		}
	}
	slices.Sort(renamed)
	return errRenamed(renamed)
}

// splitTable splits the path of a file of a table into the path of the table and the
// extension, which starts with partitionMark for a file of a partition. The server
// encodes a dot and a number sign in the name of a table.
func splitTable(file string) (string, string) {
	dir, base := path.Split(file)
	ext := path.Ext(base)
	name, _, ok := strings.Cut(strings.TrimSuffix(base, ext), partitionMark)
	if ok {
		ext = partitionMark + ext
	}
	return dir + name, ext
}

// ariaDataExt returns the extension by splitTable of the data that the table with the
// definition in the file must have, "" for a table of another engine and for a view.
func ariaDataExt(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, defPartEngine+1)
	_, err = io.ReadFull(f, head)
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "", nil
	case err != nil:
		return "", err
	case !bytes.HasPrefix(head, []byte(defMagic)):
		return "", nil
	case head[defEngine] == engineAria:
		return ariaData, nil
	case head[defEngine] == enginePart && head[defPartEngine] == engineAria:
		return partitionMark + ariaData, nil
	}
	return "", nil
}
