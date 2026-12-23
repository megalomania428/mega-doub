// cspell:ignore dbs dumprestore mongoconn mongodump mongox oplog

// Package mongodb is documented in mongodb.go.
package mongodb

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mongodb/mongo-tools/common/dumprestore"
	"github.com/mongodb/mongo-tools/common/util"
	"github.com/mongodb/mongo-tools/mongodump"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/engine/pkg/mongox"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// The entries of dst of the dumps of the whole server.
const (
	// archiveItem is the item of the archive in the records and its name in dst
	// without the suffix of archiveForm.
	archiveItem = "dump"
	// archiveFile is the archive in dst.
	archiveFile = archiveItem + ".archive"
	// oplogFile is the oplog of a dump into the directories, next to them.
	oplogFile = "oplog.bson"
	// stageName is the final path of the temporary directory of a dump into the
	// directories with oplog; only its part <stageName>.part is ever made.
	stageName = "_mongodump"
)

// reasonWhole is the reason of a skipped database that mongodump never dumps with the
// whole server.
const reasonWhole = "not in a dump of the whole server"

// archiveForm is the form of the archive: the file dump.archive.
var archiveForm = dump.Form{Suffix: ".archive"}

var errNotReplicaSet = errors.New("mongodb: oplog requires a replica set member")

// checkReplicaSet returns errNotReplicaSet when hello of the server names no replica set.
func checkReplicaSet(ctx context.Context, srv *mongoconn.Server) error {
	var hello struct {
		SetName string `bson:"setName"`
	}
	if err := srv.RunAdmin(ctx, bson.D{{Key: "hello", Value: 1}}, &hello); err != nil {
		return err
	}
	if hello.SetName == "" {
		return errNotReplicaSet
	}
	return nil
}

// wholeSkips reports whether mongodump of the whole server skips the collection: as
// toolSkips, but of config it keeps only dumprestore.ConfigCollectionsToKeep
// (shouldSkipSystemNamespace, mongo-tools 100.20.1).
func wholeSkips(database, collection string) bool {
	if database == "config" {
		return !slices.Contains(dumprestore.ConfigCollectionsToKeep, collection)
	}
	return toolSkips(database, collection)
}

// wholePlan narrows the plan p of the database to the dump of the whole server: the
// expected collections that mongodump skips there are skipped items with reasonWhole,
// and the selection leaves them out.
func wholePlan(database string, p plan) (plan, []source.SkippedItem) {
	var skipped []source.SkippedItem
	expected := make(map[string]string, len(p.expected))
	for _, name := range slices.Sorted(maps.Keys(p.expected)) {
		if wholeSkips(database, name) {
			skipped = append(skipped,
				source.SkippedItem{Name: database + "." + name, Reason: reasonWhole})
			continue
		}
		expected[name] = p.expected[name]
	}
	selected := p.selected
	p.expected = expected
	p.selected = func(name string) bool {
		return !wholeSkips(database, name) && selected(name)
	}
	return p, skipped
}

// wholeDatabases splits the selected databases into those that mongodump dumps with the
// whole server and the skipped others: local and the internal databases (GetValidDbs,
// mongo-tools 100.20.1).
func wholeDatabases(databases []string) ([]string, []source.SkippedItem) {
	var dumped []string
	var skipped []source.SkippedItem
	for _, database := range databases {
		if database == "local" ||
			strings.HasPrefix(database, util.MongoDBInternalDBPrefix) {
			skipped = append(skipped,
				source.SkippedItem{Name: database, Reason: reasonWhole})
			continue
		}
		dumped = append(dumped, database)
	}
	return dumped, skipped
}

// planWhole plans the databases of a dump of the whole server as planDatabases does,
// narrowed by wholePlan; a database left without collections is skipped, but its plan
// stays. The skipped databases come first.
func planWhole(ctx context.Context, srv lister, f *dump.Filter, databases []string,
	skipped []source.SkippedItem) ([]string, map[string]plan, []source.SkippedItem) {
	databases, outside := wholeDatabases(databases)
	items, plans, collections := planDatabases(ctx, srv, f, databases)
	kept := items[:0]
	for _, database := range items {
		p := plans[database]
		if p.err == nil {
			var narrowed []source.SkippedItem
			p, narrowed = wholePlan(database, p)
			collections = append(collections, narrowed...)
			if len(p.expected) == 0 {
				collections = append(collections,
					source.SkippedItem{Name: database, Reason: reasonNoCollections})
				plans[database] = p
				continue
			}
			plans[database] = p
		}
		kept = append(kept, database)
	}
	return kept, plans, slices.Concat(skipped, outside, collections)
}

// newWholeInstance returns the MongoDump of the whole server with the masks of srv and
// the item dump in its records: into the directory out or, when out is empty, into the
// archive stream w.
func newWholeInstance(srv *mongoconn.Server, log *slog.Logger, out string, w io.Writer,
	oplog bool, parallel int, withURI bool) *mongodump.MongoDump {
	md := newInstance(srv, log, "", out, plan{}, parallel, withURI)
	md.ToolOptions.GravesLog = mongox.NewLogger(log, mongox.WithMasks(srv.Masks()...),
		mongox.WithItem(archiveItem))
	md.OutputOptions.Oplog = oplog
	if out == "" {
		md.OutputOptions.Archive = "-"
		md.OutputWriter = w
	}
	return md
}

// fileItem returns the item of the record of a removed file of dst: its name without
// the extension.
func fileItem(name string) string {
	return strings.TrimSuffix(name, filepath.Ext(name))
}

// removeFiles removes the regular files names of dst that another mode left, after a
// successful run. Each removal is the record source item removed; a failure is a
// warning of the report. Any other type of entry stays.
func removeFiles(log *slog.Logger, report *source.Report, dst string, names ...string) {
	for _, name := range names {
		path := filepath.Join(dst, name)
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil && !info.Mode().IsRegular() {
			continue
		}
		if err == nil {
			err = os.Remove(path)
		}
		if err != nil {
			report.Warnings = append(report.Warnings, "cleanup: "+err.Error())
			continue
		}
		log.Info("source item removed", "item", fileItem(name), "path", path)
	}
}

// removeTrees removes from dst the directories whose names decode to items, see
// dump.ItemName; the names of parts, links and names with a leading underscore or dot
// stay. A failed removal is a warning of the report.
func removeTrees(log *slog.Logger, report *source.Report, dst string) {
	entries, err := os.ReadDir(dst)
	if err != nil {
		report.Warnings = append(report.Warnings, "cleanup: "+err.Error())
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") ||
			strings.HasSuffix(strings.ToLower(name), ".part") {
			continue
		}
		database, ok := dump.ItemName(name)
		if !ok {
			continue
		}
		path := filepath.Join(dst, name)
		if err := dump.RemoveAll(path); err != nil {
			report.Warnings = append(report.Warnings, "cleanup: "+err.Error())
			continue
		}
		log.Info("source item removed", "item", database, "path", path)
	}
}
