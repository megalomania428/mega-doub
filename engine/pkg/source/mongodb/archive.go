// cspell:ignore metadatas mongoconn mongodump oplog

// Package mongodb is documented in mongodb.go.
package mongodb

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mongodb/mongo-tools/common/archive"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// oplogCollection is the collection of the namespace of the oplog in an archive, whose
// database is empty.
const oplogCollection = "oplog"

// filterBuffer is the size of each buffer of the filter of the archive: on the writes
// of mongodump, on the reads of the filter and on its writes into the archive.
const filterBuffer = 1 << 20

var (
	// archiveMagic starts an archive of mongodump: archive.MagicNumber in little endian.
	archiveMagic = binary.LittleEndian.AppendUint32(nil, archive.MagicNumber)
	// archiveTerminator ends the prelude and every block of an archive.
	archiveTerminator = []byte{0xff, 0xff, 0xff, 0xff}
)

var (
	errNoMagic = errors.New("the stream of mongodump is not an archive")
	errNoOplog = errors.New("the dump holds no oplog")
)

// runArchive dumps the selected databases into dst/dump.archive with one MongoDump of
// the whole server; the filter cuts its stream to the selection, except with oplog. ls
// lists the collections of the plans, see withAdmin. It never returns a nil report.
func (s *Source) runArchive(ctx context.Context, srv *mongoconn.Server, ls lister,
	f *dump.Filter, log *slog.Logger, dst string, databases []string,
	skipped []source.SkippedItem) (*source.Report, error) {
	// A namespace of a database outside listed appeared during the dump.
	listed := slices.Clone(databases)
	for _, item := range skipped {
		listed = append(listed, item.Name)
	}
	items, plans, skipped := planWhole(ctx, ls, f, databases, skipped)
	if len(items) == 0 {
		return &source.Report{SkippedItems: skipped}, dump.ErrNoItems
	}
	var warnings []string
	var failed error
	work := func(ctx context.Context, _ string) ([]source.Artifact, error) {
		art, warned, err := s.dumpArchive(ctx, srv, log, dst, items, plans, listed)
		if err != nil {
			failed = err
			return nil, err
		}
		warnings = warned
		return []source.Artifact{art}, nil
	}
	report, err := dump.RunItems(ctx, dst, []string{archiveItem}, work,
		dump.WithLogger(log))
	if report == nil {
		report = &source.Report{}
	}
	// The archive is the one item, so the error of the source carries its cause as
	// mongodump gave it, as the dump with oplog into the directories does; a cancel
	// keeps the error of RunItems.
	if err != nil && failed != nil && ctx.Err() == nil {
		err = fmt.Errorf("%w: %w", err, failed)
	}
	report.SkippedItems = slices.Concat(skipped, report.SkippedItems)
	report.Warnings = slices.Concat(report.Warnings, warnings)
	// A successful archive removes the directories and the files of the oplog.
	if err == nil {
		removeTrees(log, report, dst)
		removeFiles(log, report, dst, oplogFile, preludeFile)
	}
	return report, err
}

// dumpArchive writes the archive of items through dump.Writer and returns its artifact
// and the warnings of verifyArchive; a failed plan fails it. listed are the databases
// of the server.
func (s *Source) dumpArchive(ctx context.Context, srv *mongoconn.Server,
	log *slog.Logger, dst string, items []string, plans map[string]plan,
	listed []string) (source.Artifact, []string, error) {
	for _, database := range items {
		if err := plans[database].err; err != nil {
			return source.Artifact{}, nil, fmt.Errorf("%s: %w", database, err)
		}
	}
	path, err := dump.Path(dst, archiveItem, archiveForm)
	if err != nil {
		return source.Artifact{}, nil, err
	}
	// While another dump of the archive runs, as an instance that did not stop, the
	// archive fails, as a database does in dumpDatabase.
	key, err := physicalName(dst, filepath.Base(path))
	if err != nil {
		return source.Artifact{}, nil, err
	}
	if _, ok := running.LoadOrStore(key, struct{}{}); ok {
		return source.Artifact{}, nil, errStillRunning
	}
	left := false
	defer func() {
		if !left {
			running.Delete(key)
		}
	}()
	oplog := s.oplog
	w, err := dump.Create(path, dump.WithKind(source.KindArchive),
		dump.WithHead(archiveMagic), dump.WithCheck("prelude", func(p dump.Probe) error {
			return checkArchive(p.Path, oplog)
		}))
	if err != nil {
		return source.Artifact{}, nil, err
	}
	// With oplog there is no selection, see Validate. The filter notes what it removes
	// from the planned databases and from those that appeared during the dump.
	var out io.Writer = w
	var fw *filterWriter
	removed := make(map[string][]string)
	if !oplog {
		fw = newFilterWriter(w, keepOf(items, plans, listed, removed))
		out = fw
	}
	// One collection at a time: with more, DumpIntents of mongo-tools 100.20.1 returns
	// the first failure while others still dump, and Dump closes the multiplexer under
	// them, which panics the process.
	md := newWholeInstance(srv, log, "", out, oplog, 1, s.conn.URI != "")
	st := instanceSteps(md, newTracker())
	// An instance that did not stop ends the filter and removes the part when it
	// returns, and only then frees the archive for the next run.
	end := endLeft(log, w, key)
	st.ended = func() {
		if fw != nil {
			_ = fw.Close()
		}
		end()
	}
	err = st.run(ctx, log, archiveItem)
	if errors.Is(err, errNotStopped) {
		left = true
		return source.Artifact{}, nil, err
	}
	// The filter ends after mongodump: its error matters only after a successful dump.
	if fw != nil {
		if filterErr := fw.Close(); err == nil && filterErr != nil {
			err = fmt.Errorf("filter of the archive: %w", filterErr)
		}
	}
	var warnings []string
	if err == nil {
		warnings, err = verifyArchive(ctx, srv, w.Part(), items, plans, removed)
	}
	if err != nil {
		return source.Artifact{}, nil, abort(w, err)
	}
	// A failure of Commit after the publication (dump.ErrPublished) fails the archive
	// with the new file in place.
	art, err := w.Commit(ctx)
	if err != nil {
		return source.Artifact{}, nil, err
	}
	return art, warnings, nil
}

// verifyArchive checks the prelude of the archive at path against the plans of items
// as verify checks a directory. Its warnings name the dropped collections and those of
// removed that appeared.
func verifyArchive(ctx context.Context, srv lister, path string, items []string,
	plans map[string]plan, removed map[string][]string) ([]string, error) {
	p, err := readPrelude(path)
	if err != nil {
		return nil, err
	}
	found := make(map[string][]string)
	for _, m := range p.NamespaceMetadatas {
		found[m.Database] = append(found[m.Database],
			strings.TrimPrefix(m.Collection, bucketsPrefix))
	}
	var warnings []string
	// An expected collection without metadata that the server still lists fails the
	// archive.
	for _, database := range items {
		planned := plans[database]
		var res checked
		for _, name := range slices.Sorted(maps.Keys(planned.expected)) {
			if !slices.Contains(found[database], name) {
				res.missing = append(res.missing, name)
			}
		}
		for _, name := range slices.Sorted(slices.Values(removed[database])) {
			if !slices.Contains(planned.excluded, name) {
				res.extras = append(res.extras, name)
			}
		}
		if err := dropped(ctx, srv, database, res.missing); err != nil {
			return nil, fmt.Errorf("%s: %w", database, err)
		}
		warnings = append(warnings, notes(database, res)...)
	}
	for _, database := range slices.Sorted(maps.Keys(plans)) {
		if slices.Contains(items, database) {
			continue
		}
		var res checked
		for _, name := range slices.Sorted(slices.Values(removed[database])) {
			if !slices.Contains(plans[database].excluded, name) {
				res.extras = append(res.extras, name)
			}
		}
		warnings = append(warnings, notes(database, res)...)
	}
	var appeared []string
	for _, database := range slices.Sorted(maps.Keys(removed)) {
		if _, ok := plans[database]; !ok {
			appeared = append(appeared, database)
		}
	}
	if len(appeared) > 0 {
		warnings = append(warnings, noteAppeared+strings.Join(appeared, ", "))
	}
	return warnings, nil
}

// checkArchive reads the prelude of the archive at path and with oplog wants the
// namespace of the oplog there. The data after the prelude are not read: a broken body
// is an error of Dump.
func checkArchive(path string, oplog bool) error {
	p, err := readPrelude(path)
	if err != nil {
		return err
	}
	if oplog && !slices.ContainsFunc(p.NamespaceMetadatas,
		func(m *archive.CollectionMetadata) bool {
			return m.Database == "" && m.Collection == oplogCollection
		}) {
		return errNoOplog
	}
	return nil
}

// readPrelude reads the prelude of the archive at path.
func readPrelude(path string) (*archive.Prelude, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var p archive.Prelude
	if err := p.Read(bufio.NewReader(f)); err != nil {
		return nil, err
	}
	return &p, nil
}

// keepOf returns the choice of the filter: a namespace of items that the plan selects;
// system.buckets.<name> follows <name>. A rejected collection of a planned database or
// of one outside listed goes once to removed.
func keepOf(items []string, plans map[string]plan, listed []string,
	removed map[string][]string) func(database, collection string) bool {
	dumped := make(map[string]plan, len(items))
	for _, database := range items {
		dumped[database] = plans[database]
	}
	return func(database, collection string) bool {
		name := strings.TrimPrefix(collection, bucketsPrefix)
		if p, ok := dumped[database]; ok && p.selected(name) {
			return true
		}
		_, planned := plans[database]
		if (planned || !slices.Contains(listed, database)) &&
			!slices.Contains(removed[database], name) {
			removed[database] = append(removed[database], name)
		}
		return false
	}
}

// filterWriter passes the archive stream to the goroutine of filterArchive through a
// buffer and a pipe; a failure of the goroutine fails the next writes that reach the
// pipe with its error.
type filterWriter struct {
	pw   *io.PipeWriter
	bw   *bufio.Writer
	done chan error
}

// newFilterWriter starts the goroutine of the filter of the stream into out.
func newFilterWriter(out io.Writer,
	keep func(database, collection string) bool) *filterWriter {
	pr, pw := io.Pipe()
	f := &filterWriter{pw: pw, bw: bufio.NewWriterSize(pw, filterBuffer),
		done: make(chan error, 1)}
	go func() {
		err := filterArchive(bufio.NewReaderSize(pr, filterBuffer), out, keep)
		// The writes of mongodump after a failure get its error and stop the dump.
		_ = pr.CloseWithError(err)
		f.done <- err
	}()
	return f
}

// Write passes p to the filter.
func (f *filterWriter) Write(p []byte) (int, error) {
	return f.bw.Write(p)
}

// Close passes the rest of the buffer, ends the stream and returns the error of the
// filter; it is called once. A failed pass of the rest is the error of the filter.
func (f *filterWriter) Close() error {
	_ = f.bw.Flush()
	_ = f.pw.Close()
	return <-f.done
}

// filterArchive copies the archive from in to out without the namespaces that keep
// rejects. The metadata of the prelude go out in the order of their namespaces, see
// comparePrelude. The stream ends after a whole block. out gets the writes through a
// buffer of filterBuffer bytes.
func filterArchive(in io.Reader, dst io.Writer,
	keep func(database, collection string) bool) error {
	out := bufio.NewWriterSize(dst, filterBuffer)
	magic := make([]byte, len(archiveMagic))
	if _, err := io.ReadFull(in, magic); err != nil {
		return fmt.Errorf("start of the archive: %w", err)
	}
	if !bytes.Equal(magic, archiveMagic) {
		return errNoMagic
	}
	if _, err := out.Write(magic); err != nil {
		return err
	}
	parser := &archive.Parser{In: in}
	c := &filterConsumer{out: out, keep: keep, prelude: true}
	if err := parser.ReadBlock(c); err != nil {
		return err
	}
	// mongo-tools writes the metadata in the order of a map, so an unchanged server
	// gives another archive on every run, which the deduplication of the copy pays for.
	slices.SortStableFunc(c.metadata, comparePrelude)
	for _, m := range c.metadata {
		if _, err := out.Write(m.raw); err != nil {
			return err
		}
	}
	c.metadata = nil
	if _, err := out.Write(archiveTerminator); err != nil {
		return err
	}
	c.prelude = false
	for {
		err := parser.ReadBlock(c)
		// ReadBlock returns io.EOF only when the stream ends before a block; its errors
		// of a broken block do not wrap io.EOF.
		if errors.Is(err, io.EOF) {
			return out.Flush()
		}
		if err != nil {
			return err
		}
		if !c.skip {
			if _, err := out.Write(archiveTerminator); err != nil {
				return err
			}
		}
	}
}

// filterConsumer is the archive.ParserConsumer of filterArchive: it passes the header
// and the blocks of the kept namespaces and collects the metadata of the kept
// namespaces of the prelude; filterArchive writes the metadata and the terminators.
type filterConsumer struct {
	out      io.Writer
	keep     func(database, collection string) bool
	prelude  bool
	skip     bool           // the current block belongs to a rejected namespace
	metadata []preludeEntry // metadata of the kept namespaces of the prelude
}

// preludeEntry is the metadata of a namespace of the prelude as BSON.
type preludeEntry struct {
	database, collection string
	raw                  []byte
}

// comparePrelude orders the metadata of the prelude by database, then by collection,
// as bytes.
func comparePrelude(a, b preludeEntry) int {
	if c := strings.Compare(a.database, b.database); c != 0 {
		return c
	}
	return strings.Compare(a.collection, b.collection)
}

// HeaderBSON takes the header of the prelude or of a block.
func (c *filterConsumer) HeaderBSON(b []byte) error {
	if c.prelude {
		_, err := c.out.Write(b)
		return err
	}
	var h archive.NamespaceHeader
	if err := bson.Unmarshal(b, &h); err != nil {
		return err
	}
	c.skip = !c.keep(h.Database, h.Collection)
	if c.skip {
		return nil
	}
	_, err := c.out.Write(b)
	return err
}

// BodyBSON takes the metadata of a namespace in the prelude or a document of a block.
func (c *filterConsumer) BodyBSON(b []byte) error {
	if c.prelude {
		var m archive.CollectionMetadata
		if err := bson.Unmarshal(b, &m); err != nil {
			return err
		}
		if c.keep(m.Database, m.Collection) {
			// b is a buffer of the parser, which its next read reuses.
			c.metadata = append(c.metadata, preludeEntry{database: m.Database,
				collection: m.Collection, raw: bytes.Clone(b)})
		}
		return nil
	}
	if c.skip {
		return nil
	}
	_, err := c.out.Write(b)
	return err
}

// End is not called by ReadBlock.
func (c *filterConsumer) End() error {
	return nil
}
