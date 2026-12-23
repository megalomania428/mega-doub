// cspell:ignore mongoconn mongodump oplog

// Package mongodb is documented in mongodb.go.
package mongodb

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// runOplog dumps the whole server with its oplog into the directories of the databases
// in dst with one MongoDump; skips are the databases that the selection skipped. It
// never returns a nil report.
func (s *Source) runOplog(ctx context.Context, srv *mongoconn.Server, f *dump.Filter,
	log *slog.Logger, dst string, databases []string, skips []source.SkippedItem) (
	*source.Report, error) {
	items, plans, skips := planWhole(ctx, srv, f, databases, skips)
	if len(items) == 0 {
		return &source.Report{SkippedItems: skips}, dump.ErrNoItems
	}
	report, err := s.dumpOplog(ctx, srv, log, dst, items, plans)
	report.SkippedItems = slices.Concat(skips, report.SkippedItems)
	return report, err
}

// dumpOplog dumps the whole server with the oplog into a directory of the temporary
// directory dst/_mongodump.part, then publishes it by publishOplog and removes the
// temporary directory. It never returns a nil report.
func (s *Source) dumpOplog(ctx context.Context, srv *mongoconn.Server, log *slog.Logger,
	dst string, items []string, plans map[string]plan) (*source.Report, error) {
	// While another dump with oplog into dst runs, as an instance that did not stop,
	// the run fails, as a database does in dumpDatabase.
	key, err := physicalName(dst, stageName)
	if err != nil {
		return &source.Report{}, err
	}
	if _, ok := running.LoadOrStore(key, struct{}{}); ok {
		return &source.Report{}, errStillRunning
	}
	left := false
	defer func() {
		if !left {
			running.Delete(key)
		}
	}()
	// The writer is never committed: its part is only the temporary directory.
	stage, err := dump.Create(filepath.Join(dst, stageName),
		dump.WithKind(source.KindTree), dump.WithDir(), dump.WithEmpty())
	if err != nil {
		return &source.Report{}, err
	}
	// mongodump writes into a directory of the temporary directory that is unique to the
	// dump, as in dumpDatabase.
	out := filepath.Join(stage.Part(), rand.Text())
	md := newWholeInstance(srv, log, out, nil, true, s.parallelCollections,
		s.conn.URI != "")
	st := instanceSteps(md, newTracker())
	st.ended = endLeft(log, stage, key)
	if err := st.run(ctx, log, archiveItem); err != nil {
		if errors.Is(err, errNotStopped) {
			left = true
			return &source.Report{}, err
		}
		return &source.Report{}, abort(stage, err)
	}
	report, err := publishOplog(ctx, srv, log, dst, out, items, plans)
	if abortErr := stage.Abort(); abortErr != nil {
		report.Warnings = append(report.Warnings, "cleanup: "+abortErr.Error())
	}
	return report, err
}

// endLeft returns the end of an instance that run left running: when it returns, the
// part w with its dump goes, and only then the key is free. No report waits for the
// end, so a failed removal is an error record of log.
func endLeft(log *slog.Logger, w aborter, key string) func() {
	return func() {
		if err := w.Abort(); err != nil {
			log.Error(msgLeftPart, "error", err)
		}
		running.Delete(key)
	}
}

// aborter removes a part: *dump.Writer, a fake in the tests.
type aborter interface {
	Abort() error
}

// msgLeftPart is the record of a part that stays after an instance that did not stop.
const msgLeftPart = "the part of the instance that did not stop stays"

// noteAppeared starts the warning that names the databases that appeared during the
// dump.
const noteAppeared = "databases that appeared during the dump are removed from it: "

// publishOplog publishes the dump in out into dst: the directories of items, then
// oplog.bson and prelude.json; dump.archive goes. A failed replacement leaves dst
// partly new. It never returns a nil report.
func publishOplog(ctx context.Context, srv lister, log *slog.Logger, dst, out string,
	items []string, plans map[string]plan) (*source.Report, error) {
	if ok, err := regular(filepath.Join(out, oplogFile)); err != nil || !ok {
		return &source.Report{}, errors.Join(errNoOplog, err)
	}
	appeared, err := unplanned(out, items)
	if err != nil {
		return &source.Report{}, err
	}
	writers := make(map[string]*dump.Writer, len(items))
	var releases []func()
	// The parts that no commit took go away also after a success, when there is none;
	// then the keys of the databases are free.
	defer func() {
		for _, w := range writers {
			_ = w.Abort()
		}
		for _, release := range releases {
			release()
		}
	}()
	files := make(map[string]int64, len(items))
	var warnings []string
	// Each database moves to its own part in dst and is checked there as in
	// dumpDatabase; a failure removes the parts and keeps dst as it was.
	for _, database := range items {
		release, err := claim(dst, database)
		if err != nil {
			return &source.Report{}, fmt.Errorf("%s: %w", database, err)
		}
		releases = append(releases, release)
		w, res, err := prepare(ctx, srv, dst, out, database, plans[database])
		if w != nil {
			writers[database] = w
		}
		if err != nil {
			return &source.Report{}, fmt.Errorf("%s: %w", database, err)
		}
		files[database] = res.files
		warnings = append(warnings, notes(database, res)...)
	}
	if len(appeared) > 0 {
		warnings = append(warnings, noteAppeared+strings.Join(appeared, ", "))
	}
	var treeFiles int64
	work := func(ctx context.Context, database string) ([]source.Artifact, error) {
		// A failure of Commit after the publication (dump.ErrPublished) fails the
		// database with the new directory in place.
		art, err := writers[database].Commit(ctx)
		if err != nil {
			return nil, err
		}
		treeFiles += files[database]
		return []source.Artifact{art}, nil
	}
	// RunItems replaces the directories one by one and removes the directories of the
	// other databases.
	report, err := dump.RunItems(ctx, dst, items, work, dump.WithForms(dirForm),
		dump.WithLogger(log))
	if report == nil {
		report = &source.Report{}
	}
	report.Files += treeFiles
	report.Warnings = slices.Concat(report.Warnings, warnings)
	if err != nil {
		return report, err
	}
	for _, name := range []string{oplogFile, preludeFile} {
		art, err := place(ctx, filepath.Join(out, name), filepath.Join(dst, name))
		if err != nil {
			return report, err
		}
		if art.Path != "" {
			report.Artifacts = append(report.Artifacts, art)
			report.Bytes += art.Bytes
			report.Files++
		}
	}
	removeFiles(log, report, dst, archiveFile)
	return report, nil
}

// unplanned returns the databases of the dump in out outside items, which appeared or
// got their first collections during the dump. Besides them out may hold only
// oplog.bson and prelude.json.
func unplanned(out string, items []string) ([]string, error) {
	entries, err := os.ReadDir(out)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		switch {
		case e.Type().IsRegular() && (name == oplogFile || name == preludeFile):
		case !e.IsDir():
			return nil, fmt.Errorf("%w: %s", errNoDump, name)
		default:
			if !slices.Contains(items, name) {
				names = append(names, name)
			}
		}
	}
	return names, nil
}

// prepare moves the files of out/<database> to the part of a new directory of the
// database in dst and checks them there. It returns the writer, if it was made, also
// with an error.
func prepare(ctx context.Context, srv lister, dst, out, database string, p plan) (
	*dump.Writer, checked, error) {
	if p.err != nil {
		return nil, checked{}, p.err
	}
	path, err := dump.Path(dst, database, dirForm)
	if err != nil {
		return nil, checked{}, err
	}
	w, err := dump.Create(path, dump.WithKind(source.KindTree), dump.WithDir(),
		dump.WithEmpty())
	if err != nil {
		return nil, checked{}, err
	}
	// mongodump writes no directory of a database whose collections were all dropped
	// before it listed them: the part stays empty, and verify finds them missing.
	sub := filepath.Join(out, database)
	switch _, err := os.Lstat(sub); {
	case err == nil:
		if err := moveUp(sub, w.Part()); err != nil {
			return w, checked{}, err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return w, checked{}, err
	}
	res, err := verify(ctx, srv, w.Part(), database, p)
	return w, res, err
}

// claim takes the key of the directory of the database in dst until the returned
// release, as dumpDatabase does: an instance that did not stop still writes the part
// there. A taken key is errStillRunning.
func claim(dst, database string) (func(), error) {
	key, err := physical(dst, database)
	if err != nil {
		return nil, err
	}
	if _, ok := running.LoadOrStore(key, struct{}{}); ok {
		return nil, errStillRunning
	}
	return func() { running.Delete(key) }, nil
}

// syncFile makes the data of the file durable; a variable, so that the tests act during
// it.
var syncFile = (*os.File).Sync

// place moves the regular file src to dst with the mode 0600 after its sync and syncs
// the directory; it returns the artifact of dst, empty without src. A context done
// before the rename fails it and keeps dst.
func place(ctx context.Context, src, dst string) (source.Artifact, error) {
	ok, err := regular(src)
	if err != nil || !ok {
		return source.Artifact{}, err
	}
	f, err := os.Open(src)
	if err != nil {
		return source.Artifact{}, err
	}
	info, err := f.Stat()
	// mongodump creates the file with the mode 0666 under the umask.
	if err == nil {
		err = f.Chmod(0o600)
	}
	if err == nil {
		err = syncFile(f)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = os.Rename(src, dst)
	}
	if err == nil {
		err = syncDir(filepath.Dir(dst))
	}
	if err != nil {
		return source.Artifact{}, err
	}
	return source.Artifact{Path: dst, Kind: source.KindStream, Bytes: info.Size()}, nil
}

// syncDir makes the entries of the directory dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
