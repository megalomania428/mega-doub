// cspell:ignore mongoconn mongodump mongoexport mongox oplog

// Package mongodb is documented in mongodb.go.
package mongodb

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/mongodb/mongo-tools/common/options"
	"github.com/mongodb/mongo-tools/common/progress"
	"github.com/mongodb/mongo-tools/mongoexport"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/engine/pkg/mongox"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// toolExport names mongoexport in the records and the errors of the steps of its
// instances; the steps of mongodump leave the name empty.
const toolExport = "mongoexport"

// msgExportNotStopped is the record of an instance of mongoexport that the stop left
// running.
const msgExportNotStopped = "mongoexport did not stop"

// reasonView is the reason of a skipped view with format json: json keeps the
// documents of a collection, and the definition of a view has no place there.
const reasonView = "view: json keeps no definition"

// lastChunk is the step of the read of the last line of a file from its end.
const lastChunk = 64 << 10

// jsonForm is the form of the file of a collection in the directory of its database.
var jsonForm = dump.Form{Suffix: ".json"}

var (
	// errExportNotStopped is the error of a database whose instance of mongoexport did
	// not stop within stopLimit: its temporary directory stays until the next run of
	// the database.
	errExportNotStopped = errors.New(msgExportNotStopped)
	// errExportStopped is the error of a write of an instance after its interrupt: it
	// ends the export of the collection.
	errExportStopped = errors.New("mongoexport interrupted")
	// errNoNewline is the error of a file of a collection that does not end with a line
	// break.
	errNoNewline = errors.New("the file does not end with a line break")
	// errNotExtJSON is the error of a line of a file of a collection that is not a
	// document of canonical extended JSON; the text holds no data of the line.
	errNotExtJSON = errors.New("not a document of canonical extended JSON")
	// errNoFile is the error of a collection without its regular file.
	errNoFile = errors.New("no regular file")
)

// toolName returns the name of the tool of st for its errors.
func (st steps) toolName() string {
	if st.tool == "" {
		return "mongodump"
	}
	return st.tool
}

// notStopped returns the error of an instance of st that did not stop.
func (st steps) notStopped() error {
	if st.tool == toolExport {
		return errExportNotStopped
	}
	return errNotStopped
}

// warnNotStopped writes the record of an instance of st that the stop left running.
func (st steps) warnNotStopped(log *slog.Logger, item string) {
	if st.tool == toolExport {
		log.Warn(msgExportNotStopped, "item", item)
		return
	}
	log.Warn(msgNotStopped, "item", item)
}

// jsonProblems returns the problem of format json with archive or oplog true: json
// writes one file per collection and no oplog. It does not depend on whether archive
// and oplog are supported.
func jsonProblems(archive, oplog *bool) []config.Problem {
	var with []string
	if archive != nil && *archive {
		with = append(with, "archive")
	}
	if oplog != nil && *oplog {
		with = append(with, "oplog")
	}
	if len(with) == 0 {
		return nil
	}
	return []config.Problem{{Path: "format",
		Message: formatJSON + " does not support " + strings.Join(with, " and ")}}
}

// runExport exports the selected databases of srv into dst with format json: a
// database is the directory of its encoded name with the file <collection>.json of
// every selected collection. ls lists the collections, see withAdmin; skipped are the
// items that the selection of the databases skipped. It never returns a nil report.
func runExport(ctx context.Context, srv *mongoconn.Server, ls lister,
	log *slog.Logger, f *dump.Filter, dst string, databases []string,
	skipped []source.SkippedItem) (*source.Report, error) {
	e := exporter{srv: ls, filter: f, log: log,
		steps: func(database, collection string, w io.Writer) steps {
			return exportSteps(srv, log, database, collection, w)
		}}
	return e.run(ctx, dst, databases, skipped)
}

// exporter exports the databases of srv to json: steps makes the steps of the instance
// of one collection that writes into w.
type exporter struct {
	srv    lister
	filter *dump.Filter
	log    *slog.Logger
	steps  func(database, collection string, w io.Writer) steps
}

// withoutViews lists the collections of a database without its views, which json does
// not export; view, when set, gets every view that it leaves out.
type withoutViews struct {
	lister
	view func(database, name string)
}

// Collections returns the list of the lister without the views.
func (l withoutViews) Collections(ctx context.Context,
	database string) ([]mongoconn.Collection, error) {
	list, err := l.lister.Collections(ctx, database)
	if err != nil {
		return nil, err
	}
	kept := make([]mongoconn.Collection, 0, len(list))
	for _, c := range list {
		if c.Type != typeView {
			kept = append(kept, c)
		} else if l.view != nil {
			l.view(database, c.Name)
		}
	}
	return kept, nil
}

// exportReport collects the files and the warnings of the databases of a run.
type exportReport struct {
	mu    sync.Mutex
	files int64
	notes []string
}

// add adds the files and the warnings of a database.
func (r *exportReport) add(files int64, notes []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.files += files
	r.notes = append(r.notes, notes...)
}

// finish completes the report of RunItems, which may be nil, with the skipped items
// that came before the run, the files and the warnings.
func (r *exportReport) finish(report *source.Report,
	before ...[]source.SkippedItem) *source.Report {
	if report == nil {
		report = &source.Report{}
	}
	report.SkippedItems = slices.Concat(append(before, report.SkippedItems)...)
	r.mu.Lock()
	defer r.mu.Unlock()
	report.Files += r.files
	report.Warnings = append(report.Warnings, r.notes...)
	return report
}

// run exports the databases into dst and returns the report; skipped are the items
// that the selection of the databases skipped. It never returns a nil report.
func (e exporter) run(ctx context.Context, dst string, databases []string,
	skipped []source.SkippedItem) (*source.Report, error) {
	// The views of the first lists are skipped items before the filter of the
	// collections; a database of views only has no collection selected. The databases
	// are planned one after another, so views needs no lock.
	var views []source.SkippedItem
	first := withoutViews{lister: e.srv, view: func(database, name string) {
		views = append(views,
			source.SkippedItem{Name: database + "." + name, Reason: reasonView})
	}}
	items, plans, filtered := planDatabases(ctx, first, e.filter, databases)
	var collected exportReport
	work := func(ctx context.Context, database string) ([]source.Artifact, error) {
		art, files, notes, err := e.exportDatabase(ctx, dst, database, plans[database])
		if err != nil {
			return nil, err
		}
		collected.add(files, notes)
		return []source.Artifact{art}, nil
	}
	// The databases go one by one, as with format bson.
	report, err := dump.RunItems(ctx, dst, items, work, dump.WithLogger(e.log),
		dump.WithForms(dirForm))
	return collected.finish(report, skipped, views, filtered), err
}

// jscpd:ignore-start

// exportDatabase exports the selected collections of the database one by one into its
// directory in dst and returns the artifact, the number of the files and the
// warnings; of planned it takes only the error.
func (e exporter) exportDatabase(ctx context.Context, dst, database string,
	planned plan) (source.Artifact, int64, []string, error) {
	if planned.err != nil {
		return source.Artifact{}, 0, nil, planned.err
	}
	path, err := dump.Path(dst, database, dirForm)
	if err != nil {
		return source.Artifact{}, 0, nil, err
	}
	// The key of running is shared with format bson: one directory, one dump at a time.
	key, err := physical(dst, database)
	if err != nil {
		return source.Artifact{}, 0, nil, err
	}
	if _, busy := running.LoadOrStore(key, struct{}{}); busy {
		return source.Artifact{}, 0, nil, errStillRunning
	}
	left := false
	defer func() {
		if !left {
			running.Delete(key)
		}
	}()
	// The collections are those that exist just before the export of the database.
	list, err := withoutViews{lister: e.srv}.Collections(ctx, database)
	if err != nil {
		return source.Artifact{}, 0, nil, err
	}
	p, _ := selectCollections(e.filter, database, list)
	w, err := dump.Create(path, dump.WithKind(source.KindTree), dump.WithDir(),
		dump.WithEmpty())
	if err != nil {
		return source.Artifact{}, 0, nil, err
	}
	var kept, gone []string
	for _, collection := range slices.Sorted(maps.Keys(p.expected)) {
		if err := ctx.Err(); err != nil {
			return source.Artifact{}, 0, nil, abort(w, err)
		}
		vanished, err := e.exportCollection(ctx, w.Part(), database, collection, key)
		if errors.Is(err, errExportNotStopped) {
			// The instance may still write into the temporary directory: it stays.
			left = true
			return source.Artifact{}, 0, nil, err
		}
		if err != nil {
			return source.Artifact{}, 0, nil, abort(w, err)
		}
		if vanished {
			gone = append(gone, collection)
		} else {
			kept = append(kept, collection)
		}
	}
	if err := checkExport(w.Part(), kept); err != nil {
		return source.Artifact{}, 0, nil, abort(w, err)
	}
	if err := onlyFiles(w.Part()); err != nil {
		return source.Artifact{}, 0, nil, abort(w, err)
	}
	// A failure of Commit after the publication (dump.ErrPublished) fails the database
	// with the new directory in place.
	art, err := w.Commit(ctx)
	if err != nil {
		return source.Artifact{}, 0, nil, err
	}
	var notes []string
	if len(gone) > 0 {
		notes = append(notes, database+": collections dropped during the dump: "+
			strings.Join(gone, ", "))
	}
	return art, int64(len(kept)), notes, nil
}

// jscpd:ignore-end

// exportCollection exports the collection into its file in dir; key is the key of the
// database in running, which an instance that did not stop holds until it ends. A
// failed or empty export of a collection that the server no longer lists removes its
// file and reports vanished; any other failure is the error of the collection.
func (e exporter) exportCollection(ctx context.Context, dir, database, collection,
	key string) (vanished bool, err error) {
	path, err := dump.Path(dir, collection, jsonForm)
	if err != nil {
		return false, fmt.Errorf("collection %q: %w", collection, err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false, fmt.Errorf("collection %q: %w", collection, err)
	}
	st := e.steps(database, collection, file)
	st.ended = func() { running.Delete(key) }
	err = st.run(ctx, e.log, database)
	// An instance that did not stop gets a closed file: its next write fails.
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		return e.emptyVanished(ctx, path, database, collection)
	}
	if ctx.Err() == nil && !errors.Is(err, errExportNotStopped) {
		// A collection dropped before its export fails it by AssertExists, one dropped
		// during it fails the cursor: the list of the server tells which.
		listed, listErr := e.listed(ctx, database, collection)
		if listErr == nil && !listed {
			return true, os.Remove(path)
		}
		err = errors.Join(err, listErr)
	}
	return false, fmt.Errorf("collection %q: %w", collection, err)
}

// emptyVanished reports whether the collection, exported without an error into the
// file path, vanished: a collection dropped after the check of AssertExists and before
// its query exports nothing, so an empty file stays only for a listed collection.
func (e exporter) emptyVanished(ctx context.Context, path, database,
	collection string) (bool, error) {
	info, err := os.Stat(path)
	if err == nil && info.Size() == 0 {
		var listed bool
		listed, err = e.listed(ctx, database, collection)
		if err == nil && !listed {
			return true, os.Remove(path)
		}
	}
	if err != nil {
		return false, fmt.Errorf("collection %q: %w", collection, err)
	}
	return false, nil
}

// listed reports whether the server lists the collection in the database.
func (e exporter) listed(ctx context.Context, database,
	collection string) (bool, error) {
	list, err := e.srv.Collections(ctx, database)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(list, func(c mongoconn.Collection) bool {
		return c.Name == collection
	}), nil
}

// exportSteps returns the steps of the instance of mongoexport of the collection that
// writes canonical extended JSON into w, with the options and the masks of srv. The
// tracker replaces the progress bar of mongoexport, so the export writes no records of
// progress.
//
// The cursor of mongoexport reads without a context, so a read of a slow reply ends
// only with its client: the interrupt makes the next write fail and disconnects the
// client at once, or as soon as init has it. The tracker is started from the outset,
// so that the stop interrupts at once, before the export attaches its collection.
func exportSteps(srv *mongoconn.Server, log *slog.Logger, database, collection string,
	w io.Writer) steps {
	t := newTracker()
	t.once.Do(func() { close(t.started) })
	out := &stoppable{w: w}
	h := &hangup{}
	var exp *mongoexport.MongoExport
	var disconnect func()
	return steps{
		tool: toolExport,
		init: func() (func(), error) {
			tool := srv.Tool()
			tool.Namespace = &options.Namespace{DB: database, Collection: collection}
			tool.GravesLog = mongox.NewLogger(log, mongox.WithMasks(srv.Masks()...),
				mongox.WithItem(database))
			// The read preference is that of the client, from Tool.
			created, err := mongoexport.New(mongoexport.Options{ToolOptions: tool,
				OutputFormatOptions: &mongoexport.OutputFormatOptions{
					Type: mongoexport.JSON, JSONFormat: mongoexport.Canonical},
				InputOptions: &mongoexport.InputOptions{AssertExists: true}})
			if err != nil {
				return nil, err
			}
			if bar, ok := created.ProgressManager.(*progress.BarWriter); ok {
				bar.Stop()
			}
			created.ProgressManager = t
			exp = created
			disconnect, err = disconnection(created.SessionProvider, nil)
			if err != nil {
				return nil, err
			}
			h.set(disconnect)
			return disconnect, nil
		},
		dump: func() error {
			// The client goes first under its deadline, so that Close of the provider
			// does not wait for a silent server.
			defer func() {
				disconnect()
				exp.Close()
			}()
			_, err := exp.Export(out)
			return err
		},
		interrupt: func() {
			out.stop()
			h.stop()
		},
		tracker: t,
	}
}

// hangup disconnects a client once at the stop: at once, or when the client is set
// after the stop. Its methods are safe for concurrent use.
type hangup struct {
	mu         sync.Mutex
	disconnect func()
	stopped    bool
}

// set sets the disconnection of the client and calls it when the stop came first.
func (h *hangup) set(disconnect func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.disconnect = disconnect
	if h.stopped {
		go disconnect()
	}
}

// stop calls the disconnection once, if it is set; a repeated call does no harm.
func (h *hangup) stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		return
	}
	h.stopped = true
	if h.disconnect != nil {
		go h.disconnect()
	}
}

// stoppable passes the writes to w until stop.
type stoppable struct {
	w       io.Writer
	stopped atomic.Bool
}

// Write writes p to w, or fails with errExportStopped after stop.
func (s *stoppable) Write(p []byte) (int, error) {
	if s.stopped.Load() {
		return 0, errExportStopped
	}
	return s.w.Write(p)
}

// stop makes the next writes fail; a repeated call does no harm.
func (s *stoppable) stop() { s.stopped.Store(true) }

// checkExport checks the file of every collection in dir, see checkJSONFile.
func checkExport(dir string, collections []string) error {
	for _, collection := range collections {
		path, err := dump.Path(dir, collection, jsonForm)
		if err == nil {
			err = checkJSONFile(path)
		}
		if err != nil {
			return fmt.Errorf("collection %q: %w", collection, err)
		}
	}
	return nil
}

// checkJSONFile checks that path is a regular file that is empty, as for an empty
// collection, or ends with a line break and has the first and the last lines that are
// documents of canonical extended JSON.
func checkJSONFile(path string) error {
	ok, err := regular(path)
	if err != nil {
		return err
	}
	if !ok {
		return errNoFile
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return nil
	}
	// A document may be larger than a buffer of bufio.Scanner: the first line is read
	// whole, the last one from the end.
	first, err := bufio.NewReader(f).ReadBytes('\n')
	if errors.Is(err, io.EOF) {
		return errNoNewline
	}
	if err != nil {
		return err
	}
	if err := parseDocument(first[:len(first)-1], "first"); err != nil {
		return err
	}
	last, err := lastLine(f, info.Size())
	if err != nil {
		return err
	}
	return parseDocument(last, "last")
}

// parseDocument returns errNotExtJSON with which line when line is not a document of
// canonical extended JSON.
func parseDocument(line []byte, which string) error {
	var doc bson.D
	if err := bson.UnmarshalExtJSON(line, true, &doc); err != nil {
		return fmt.Errorf("the %s line: %w", which, errNotExtJSON)
	}
	return nil
}

// lastLine returns the last line of the size bytes of r without its line break, which
// must end r; the line is read from the end in steps of lastChunk.
func lastLine(r io.ReaderAt, size int64) ([]byte, error) {
	end, err := readAt(r, size-1, 1)
	if err != nil {
		return nil, err
	}
	if end[0] != '\n' {
		return nil, errNoNewline
	}
	// The chunks go from the end; they are joined once.
	var chunks [][]byte
	for pos := size - 1; pos > 0; pos -= lastChunk {
		n := min(pos, lastChunk)
		buf, err := readAt(r, pos-n, n)
		if err != nil {
			return nil, err
		}
		i := bytes.LastIndexByte(buf, '\n')
		chunks = append(chunks, buf[i+1:])
		if i >= 0 {
			break
		}
	}
	slices.Reverse(chunks)
	return bytes.Join(chunks, nil), nil
}

// readAt returns the n bytes of r at off; fewer bytes are an error.
func readAt(r io.ReaderAt, off, n int64) ([]byte, error) {
	buf := make([]byte, n)
	got, err := r.ReadAt(buf, off)
	if int64(got) == n {
		return buf, nil
	}
	if err == nil || errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return nil, err
}
