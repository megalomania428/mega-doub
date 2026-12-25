// cspell:ignore cctx mongoconn mongodump oplog

// Package mongodb is documented in mongodb.go.
package mongodb

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// closeTimeout limits the disconnection of the client of the source at the end of Run,
// closeCanceled the one after the cancel of Run, which returns soon even if the server
// no longer answers.
const (
	closeTimeout  = 10 * time.Second
	closeCanceled = time.Second
)

// dirForm is the form of the artifact of a database: the directory of its encoded name
// without a suffix.
var dirForm = dump.Form{Dir: true}

var (
	errNoTransport = errors.New("mongodb: the runtime has no transport")
	errUnsupported = errors.New("mongodb: only format bson and format json without " +
		"archive and oplog are supported")
)

// Run dumps every selected database into dst/<name> encoded by dump.FileName or, with
// archive, all into dst/dump.archive; with oplog it dumps the whole server. The run
// ends after timeout with an error that names it.
func (s *Source) Run(ctx context.Context, rt *source.Runtime, dst string) (
	report *source.Report, err error) {
	if rt == nil || rt.Transport == nil {
		return nil, errNoTransport
	}
	start := time.Now()
	if (s.format != formatBSON && s.format != formatJSON) ||
		(s.format == formatJSON && (s.archive || s.oplog)) {
		return nil, errUnsupported
	}
	databaseFilter, err := dump.NewFilter(
		dump.Patterns{Key: keyDatabasesInclude, Values: s.databasesInclude},
		dump.Patterns{Key: keyDatabasesExclude, Values: s.databasesExclude})
	if err != nil {
		return nil, err
	}
	collectionFilter, err := dump.NewFilter(
		dump.Patterns{Key: keyCollectionsInclude, Values: s.collectionsInclude},
		dump.Patterns{Key: keyCollectionsExclude, Values: s.collectionsExclude})
	if err != nil {
		return nil, err
	}
	timeoutErr := fmt.Errorf("timeout %s exceeded", s.timeout)
	runCtx, cancel := context.WithTimeoutCause(ctx, s.timeout, timeoutErr)
	defer cancel()
	defer func() {
		if err != nil && ctx.Err() == nil && errors.Is(context.Cause(runCtx), timeoutErr) {
			err = errors.Join(timeoutErr, err)
		}
	}()
	log := rt.Logger()
	srv, err := s.conn.Open(runCtx, mongoconn.WithTransport(rt.Transport),
		mongoconn.WithSecrets(rt.Secrets), mongoconn.WithLogger(log))
	if err != nil {
		return nil, err
	}
	// The failed disconnection of the client is a warning of the report after a
	// successful run and joins the error otherwise.
	defer closeServer(ctx, srv, &report, &err)
	databases, err := srv.Databases(runCtx)
	if err != nil {
		return nil, err
	}
	// mongodump with oplog fails on a server outside a replica set without saying why.
	if s.oplog {
		if err := checkReplicaSet(runCtx, srv); err != nil {
			return nil, err
		}
	}
	// The databases go through databases_include and databases_exclude; without oplog a
	// selected admin that the server does not list fails, see withAdmin.
	var ls lister = srv
	if !s.oplog {
		databases, ls = withAdmin(databaseFilter, srv, databases)
	}
	selected, skipped := databaseFilter.Select(databases)
	dst = filepath.Clean(dst)
	switch {
	case s.format == formatJSON:
		report, err = runExport(runCtx, srv, ls, log, collectionFilter, dst, selected,
			skipped)
		// The files of the archive and oplog modes go after a run without a failed
		// database, as with bson in directories.
		if err == nil {
			removeFiles(log, report, dst, archiveFile, oplogFile, preludeFile)
		}
	case s.archive:
		report, err = s.runArchive(runCtx, srv, ls, collectionFilter, log, dst, selected,
			skipped)
	case s.oplog:
		report, err = s.runOplog(runCtx, srv, collectionFilter, log, dst, selected,
			skipped)
	default:
		d := dumper{srv: ls, filter: collectionFilter, log: log,
			steps: func(database, out string, p plan) steps {
				md := newInstance(srv, log, database, out, p, s.parallelCollections,
					s.conn.URI != "")
				return instanceSteps(md, newTracker())
			}}
		report, err = d.run(runCtx, dst, selected, skipped)
		// The files of the other modes go after a run without a failed database.
		if err == nil {
			removeFiles(log, report, dst, archiveFile, oplogFile, preludeFile)
		}
	}
	report.Duration = time.Since(start)
	return report, err
}

// dumper dumps databases of srv: steps makes the steps of the instance of a database
// that writes into out.
type dumper struct {
	srv    lister
	filter *dump.Filter
	log    *slog.Logger
	steps  func(database, out string, p plan) steps
}

// run dumps the databases into dst and returns the report; skipped are the items that
// the selection of the databases skipped. It never returns a nil report.
func (d dumper) run(ctx context.Context, dst string, databases []string,
	skipped []source.SkippedItem) (*source.Report, error) {
	// The collections that the first lists skip go to the report as skipped items
	// <database>.<collection>; excludeCollection of mongodump follows the lists taken
	// just before the dumps.
	items, plans, collectionsSkipped := planDatabases(ctx, d.srv, d.filter, databases)
	skipped = append(skipped, collectionsSkipped...)
	// RunItems counts only the file artifacts; work adds the files of the directories.
	var treeFiles atomic.Int64
	var mu sync.Mutex
	var warnings []string
	work := func(ctx context.Context, database string) ([]source.Artifact, error) {
		art, files, warned, err := d.dumpDatabase(ctx, dst, database, plans[database])
		if err != nil {
			return nil, err
		}
		mu.Lock()
		warnings = append(warnings, warned...)
		mu.Unlock()
		treeFiles.Add(files)
		return []source.Artifact{art}, nil
	}
	// A database without a selected collection is a skipped item, and the cleanup
	// removes its directory. No database to dump is the error no items selected
	// without the cleanup. The databases go one by one.
	report, err := dump.RunItems(ctx, dst, items, work, dump.WithForms(dirForm),
		dump.WithLogger(d.log))
	if report == nil {
		report = &source.Report{}
	}
	report.SkippedItems = slices.Concat(skipped, report.SkippedItems)
	report.Files += treeFiles.Load()
	report.Warnings = slices.Concat(report.Warnings, warnings)
	return report, err
}

// lister lists the collections of a database: *mongoconn.Server, a fake in the tests.
type lister interface {
	Collections(ctx context.Context, database string) ([]mongoconn.Collection, error)
}

// adminDatabase holds the users and the roles of the server.
const adminDatabase = "admin"

// errHiddenAdmin fails the database admin that the selection takes but listDatabases
// did not return: every server has it, so the user may not list it.
var errHiddenAdmin = errors.New("listDatabases did not return the database: the " +
	"user needs the action listDatabases, as the role backup has, or " +
	"databases_exclude: [local, config, admin]")

// hiddenLister fails the list of the collections of admin with errHiddenAdmin.
type hiddenLister struct{ lister }

// Collections returns errHiddenAdmin for admin and the list of the lister otherwise.
func (l hiddenLister) Collections(ctx context.Context,
	database string) ([]mongoconn.Collection, error) {
	if database == adminDatabase {
		return nil, errHiddenAdmin
	}
	return l.lister.Collections(ctx, database)
}

// withAdmin returns the databases and the lister of the plans. A user without the
// action listDatabases gets only the databases that it may read, so a selected admin
// missing from databases joins them with hiddenLister, whose plan of admin fails,
// instead of a copy without the users and the roles. Without another selected
// database admin does not join: the run fails with no items selected and keeps the
// copy, as with admin excluded. databases stays unchanged.
func withAdmin(f *dump.Filter, srv lister, databases []string) ([]string, lister) {
	if slices.Contains(databases, adminDatabase) {
		return databases, srv
	}
	if selected, _ := f.Select(databases); len(selected) == 0 {
		return databases, srv
	}
	if selected, _ := f.Select([]string{adminDatabase}); len(selected) == 0 {
		return databases, srv
	}
	return append(slices.Clone(databases), adminDatabase), hiddenLister{lister: srv}
}

// planDatabases lists the collections of every database and returns the databases to
// dump, the plans and the skipped items. A bad name or a failed list is the error of a
// plan; an empty plan is skipped.
func planDatabases(ctx context.Context, srv lister, f *dump.Filter,
	databases []string) ([]string, map[string]plan, []source.SkippedItem) {
	var items []string
	plans := make(map[string]plan, len(databases))
	var skipped []source.SkippedItem
	// The lists only decide which databases have something to dump.
	for _, database := range databases {
		if err := checkName(database); err != nil {
			plans[database] = plan{err: err}
			items = append(items, database)
			continue
		}
		list, err := srv.Collections(ctx, database)
		if err != nil {
			plans[database] = plan{err: err}
			items = append(items, database)
			continue
		}
		p, sk := selectCollections(f, database, list)
		skipped = append(skipped, sk...)
		plans[database] = p
		if len(p.expected) == 0 {
			skipped = append(skipped,
				source.SkippedItem{Name: database, Reason: reasonNoCollections})
			continue
		}
		items = append(items, database)
	}
	// A hidden admin alone would run a copy of no database, see withAdmin: without it
	// the run fails with no items selected and keeps the copy.
	if len(items) == 1 && errors.Is(plans[adminDatabase].err, errHiddenAdmin) {
		delete(plans, adminDatabase)
		items = nil
	}
	return items, plans, skipped
}

// errBadName is the error of a database whose name cannot be one element of a path.
var errBadName = errors.New("the name of the database is not a single path element")

// checkName returns errBadName for a name that is not one element of the path
// <out>/<name> of mongodump: the server gives the names, and ../x would lead the files
// out of the temporary directory.
func checkName(database string) error {
	if database == "" || database == "." || database == ".." ||
		strings.ContainsAny(database, "/\\\x00") {
		return fmt.Errorf("%w: %q", errBadName, database)
	}
	return nil
}

// physical returns the key of the directory of the database in running: the real path
// of dst, where the links are resolved, with the encoded name, so the paths of one
// directory through a link are one key.
func physical(dst, database string) (string, error) {
	path, err := dump.Path(dst, database, dirForm)
	if err != nil {
		return "", err
	}
	return physicalName(dst, filepath.Base(path))
}

// physicalName returns the key of the entry name of dst in running: the path of the
// entry under dst with the links of dst resolved.
func physicalName(dst, name string) (string, error) {
	resolved, err := filepath.EvalSymlinks(dst)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, name), nil
}

// abort removes the temporary directory of w and joins a failed removal to err, which
// stays the first.
func abort(w *dump.Writer, err error) error {
	if removeErr := w.Abort(); removeErr != nil {
		return errors.Join(err, removeErr)
	}
	return err
}

// dumpDatabase dumps the database into its directory in dst and returns the artifact,
// the number of regular files and the warnings; of planned it takes only the error.
func (d dumper) dumpDatabase(ctx context.Context, dst, database string,
	planned plan) (source.Artifact, int64, []string, error) {
	if planned.err != nil {
		return source.Artifact{}, 0, nil, planned.err
	}
	path, err := dump.Path(dst, database, dirForm)
	if err != nil {
		return source.Artifact{}, 0, nil, err
	}
	// While another dump of the directory runs, concurrently or as an instance that did
	// not stop, the database fails. The key is the physical path: a link may lead to it.
	key, err := physical(dst, database)
	if err != nil {
		return source.Artifact{}, 0, nil, err
	}
	if _, ok := running.LoadOrStore(key, struct{}{}); ok {
		return source.Artifact{}, 0, nil, errStillRunning
	}
	left := false
	defer func() {
		if !left {
			running.Delete(key)
		}
	}()
	// The exclusions and the checks follow the collections that exist just before the
	// dump, not those of the start of the run.
	list, err := d.srv.Collections(ctx, database)
	if err != nil {
		return source.Artifact{}, 0, nil, err
	}
	p, _ := selectCollections(d.filter, database, list)
	// A failure before the publication removes the temporary directory and keeps the
	// previous directory, except for an instance that did not stop: its directory stays
	// until the next run of the database.
	w, err := dump.Create(path, dump.WithKind(source.KindTree), dump.WithDir(),
		dump.WithEmpty())
	if err != nil {
		return source.Artifact{}, 0, nil, err
	}
	// mongodump writes into a directory of the temporary directory that is unique to the
	// dump, see flatten.
	out := filepath.Join(w.Part(), rand.Text())
	st := d.steps(database, out, p)
	st.ended = func() { running.Delete(key) }
	if err := st.run(ctx, d.log, database); err != nil {
		if errors.Is(err, errNotStopped) {
			left = true
			return source.Artifact{}, 0, nil, err
		}
		return source.Artifact{}, 0, nil, abort(w, err)
	}
	if err := flatten(w.Part(), out, database); err != nil {
		return source.Artifact{}, 0, nil, abort(w, err)
	}
	res, err := verify(ctx, d.srv, w.Part(), database, p)
	if err != nil {
		return source.Artifact{}, 0, nil, abort(w, err)
	}
	// A failure of Commit after the publication (dump.ErrPublished) fails the database
	// with the new directory in place.
	art, err := w.Commit(ctx)
	if err != nil {
		return source.Artifact{}, 0, nil, err
	}
	return art, res.files, notes(database, res), nil
}

// verify checks the directory dir of the dump of the database against p. An expected
// collection without files that the server still lists fails the database; if all were
// dropped, the directory is published empty.
func verify(ctx context.Context, srv lister, dir, database string, p plan) (checked,
	error) {
	res, err := check(dir, p.expected, p.selected)
	if err == nil {
		err = dropped(ctx, srv, database, res.missing)
	}
	if err == nil {
		// A late worker of an earlier instance may have made a directory since check.
		err = onlyFiles(dir)
	}
	return res, err
}

// notes returns the warnings of the result res of verify for the database.
func notes(database string, res checked) []string {
	var list []string
	if len(res.extras) > 0 {
		list = append(list, fmt.Sprintf("%s: collections that appeared during the "+
			"dump are removed from it: %s", database, strings.Join(res.extras, ", ")))
	}
	if len(res.orphans) > 0 {
		list = append(list, fmt.Sprintf("%s: files without a metadata file are "+
			"removed from the dump: %s", database, strings.Join(res.orphans, ", ")))
	}
	if len(res.missing) > 0 {
		list = append(list, fmt.Sprintf("%s: collections dropped during the dump: %s",
			database, strings.Join(res.missing, ", ")))
	}
	return list
}

// dropped checks that the server no longer lists any of the missing collections of the
// database, which then were dropped during the dump; a collection that it still lists
// has lost its files, which is an error.
func dropped(ctx context.Context, srv lister, database string, missing []string) error {
	if len(missing) == 0 {
		return nil
	}
	list, err := srv.Collections(ctx, database)
	if err != nil {
		return err
	}
	for _, name := range missing {
		if slices.ContainsFunc(list, func(c mongoconn.Collection) bool {
			return c.Name == name
		}) {
			return fmt.Errorf("collection %q has no metadata file", name)
		}
	}
	return nil
}

// closeServer disconnects srv at the end of Run, no longer than closeTimeout, or
// closeCanceled once ctx is canceled, and without the cancellation of ctx. A failed
// disconnection joins *err when it is set and is otherwise a warning of *report.
func closeServer(ctx context.Context, srv *mongoconn.Server, report **source.Report,
	err *error) {
	limit := closeTimeout
	if ctx.Err() != nil {
		limit = closeCanceled
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	cerr := srv.Close(cctx)
	switch {
	case cerr == nil:
	case *err != nil:
		*err = errors.Join(*err, cerr)
	default:
		(*report).Warnings = append((*report).Warnings, cerr.Error())
	}
}
