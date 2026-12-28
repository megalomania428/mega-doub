// cspell:ignore binlog dumpall ftwrl mariadb mbstream rclone xtrabackup

// Package artifact checks restored artifacts of sources: it maps the files of a revision
// to artifacts by the type of their source and checks each artifact by its kind.
package artifact

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// Kinds of artifacts known to the package. Other packages register more.
const (
	KindTree    = "tree"       // a directory with at least one entry
	KindPlain   = "pg-plain"   // pg_dump in the plain format
	KindCluster = "pg-cluster" // pg_dumpall and the globals of pg_dump
	KindCustom  = "pg-custom"  // pg_dump in the custom format
	KindTar     = "tar"        // a tar archive
	KindUnknown = "unknown"    // a file of no known kind, only its size is checked

	KindMySQLPlain    = "mysql-plain"    // mysqldump and mariadb-dump
	KindMySQLGlobals  = "mysql-globals"  // the globals of mysqldump and mariadb-dump
	KindMySQLXbstream = "mysql-xbstream" // the stream of xtrabackup
	KindMySQLMbstream = "mysql-mbstream" // the stream of mariadb-backup
	KindMySQLBackup   = "mysql-backup"   // the directory of xtrabackup and mariadb-backup
	KindMySQLBinlog   = "mysql-binlog"   // the file of the freezer mysql-ftwrl
)

// ErrUnsupported is wrapped by the error of a check that cannot read the version of the
// format of an artifact; the artifact is not proven damaged.
var ErrUnsupported = errors.New("unsupported format version")

// Check checks the artifact at path, a file or a directory, and only reads it.
type Check func(ctx context.Context, path string) error

// Layout maps rel, the path of an entry inside the directory of a source with "/" as
// the separator and "" for the directory itself, to the path of its artifact relative
// to the same directory and the kind of the artifact. dir tells whether the entry is a
// directory. An empty kind means that the layout does not know the entry.
type Layout func(rel string, dir bool) (root, kind string)

// mu guards checks and layouts: other packages register at the start of a command,
// while tests may build commands in parallel.
var mu sync.RWMutex

// checks maps a kind to its check.
var checks = map[string]Check{
	KindTree:    checkTree,
	KindPlain:   checkPlain,
	KindCluster: checkCluster,
	KindCustom:  checkCustom,
	KindTar:     checkTar,
	KindUnknown: checkSize,

	KindMySQLPlain:    checkMySQLDump,
	KindMySQLGlobals:  checkMySQLDump,
	KindMySQLXbstream: checkXbstream,
	KindMySQLMbstream: checkMbstream,
	KindMySQLBackup:   checkBackup,
	KindMySQLBinlog:   checkBinlog,
}

// layouts maps a source type to the layout of its directory.
var layouts = map[string]Layout{
	"files":         treeLayout,
	"rclone":        treeLayout,
	"pg_dump":       pgDumpLayout,
	"pg_dumpall":    pgDumpAllLayout,
	"pg_basebackup": pgBaseBackupLayout,

	"mysqldump":      mysqlDumpLayout,
	"mariadb-dump":   mysqlDumpLayout,
	"xtrabackup":     mysqlBackupLayout,
	"mariadb-backup": mysqlBackupLayout,
}

// Register adds the check of one kind. It panics on an empty kind, on a nil check and on
// a duplicate kind, the built-in kinds included.
func Register(kind string, c Check) {
	if kind == "" {
		panic("artifact: empty kind")
	}
	if c == nil {
		panic(fmt.Sprintf("artifact: nil check for kind %q", kind))
	}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := checks[kind]; ok {
		panic(fmt.Sprintf("artifact: kind %q is already registered", kind))
	}
	checks[kind] = c
}

// RegisterLayout adds the layout of one source type. It panics on an empty type, on a
// nil layout and on a duplicate type, the built-in types included.
func RegisterLayout(sourceType string, l Layout) {
	if sourceType == "" {
		panic("artifact: empty source type")
	}
	if l == nil {
		panic(fmt.Sprintf("artifact: nil layout for source type %q", sourceType))
	}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := layouts[sourceType]; ok {
		panic(fmt.Sprintf("artifact: source type %q is already registered", sourceType))
	}
	layouts[sourceType] = l
}

// Verify checks the artifact of kind at path with the check of the kind. A kind
// without a check is checked as KindUnknown.
func Verify(ctx context.Context, kind, path string) error {
	mu.RLock()
	c, ok := checks[kind]
	mu.RUnlock()
	if !ok {
		c = checkSize
	}
	return c(ctx, path)
}

// layoutOf returns the layout of sourceType, nil for a type without one.
func layoutOf(sourceType string) Layout {
	mu.RLock()
	defer mu.RUnlock()
	return layouts[sourceType]
}
