// cspell:ignore mongoconn mongodump

package mongodb

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
)

// errList is the error of a scripted list that is nil.
var errList = errors.New("the list failed")

// scripted is a lister whose answer to the n-th call for a database is the n-th list
// of its script, the last one after that; a nil list is the error errList. A database
// without a script has no list: errNoList.
type scripted struct {
	mu    sync.Mutex
	lists map[string][][]mongoconn.Collection
	calls map[string]int
}

func newScripted(lists map[string][][]mongoconn.Collection) *scripted {
	return &scripted{lists: lists, calls: map[string]int{}}
}

func (s *scripted) Collections(_ context.Context,
	database string) ([]mongoconn.Collection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	script, ok := s.lists[database]
	if !ok {
		return nil, errNoList
	}
	n := min(s.calls[database], len(script)-1)
	s.calls[database]++
	if script[n] == nil {
		return nil, errList
	}
	return script[n], nil
}

// writeDump writes the files of the collections of the database as mongodump writes
// them into out/<database>: the map is the types by the names of the collections. It
// returns the error, as it runs in a goroutine.
func writeDump(out, database string, collections map[string]string) error {
	files := map[string]string{"prelude.json": `{"ServerVersion":"8.0.4"}`}
	for name, typ := range collections {
		files[fileStem(name)+metadataSuffix] = meta(name, typ)
		if typ != typeView {
			files[fileStem(name)+bsonSuffix] = "data"
		}
	}
	for name, data := range files {
		path := filepath.Join(out, database, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// okSteps returns steps whose dump writes the collections into out/<database>.
func okSteps(database, out string, collections map[string]string) steps {
	return steps{
		init: func() (func(), error) { return func() {}, nil },
		dump: func() error {
			return writeDump(out, database, collections)
		},
		interrupt: func() {},
		tracker:   newTracker(),
	}
}

// recorded keeps what the dumper asked its steps for: the plans by database.
type recorded struct {
	mu    sync.Mutex
	plans map[string]plan
}

func (r *recorded) put(database string, p plan) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.plans[database] = p
}

// newDumper returns a dumper over the lister whose steps are made by mk after the plan
// is recorded.
func newDumper(t *testing.T, l lister, exclude []string, rec *recorded,
	mk func(database, out string, p plan) steps) dumper {
	t.Helper()
	return dumper{srv: l, filter: filter(t, nil, exclude),
		log: slog.New(&records{}), steps: func(database, out string, p plan) steps {
			rec.put(database, p)
			return mk(database, out, p)
		}}
}

func TestCheckName(t *testing.T) {
	good := []string{"app", "a..b", ".hidden", "..x", "x..", "a b", "it_dump_1",
		"\u00e9", "a:b", "a$b"}
	bad := []string{"", ".", "..", "a/b", "../x", "../../x", "/abs", `a\b`, `..\x`,
		"a\x00b", "\x00"}
	for _, name := range good {
		if err := checkName(name); err != nil {
			t.Errorf("checkName(%q) error = %v, want none", name, err)
		}
	}
	for _, name := range bad {
		if err := checkName(name); !errors.Is(err, errBadName) {
			t.Errorf("checkName(%q) error = %v, want %v", name, err, errBadName)
		}
	}
}

func TestPlanDatabases_badNames(t *testing.T) {
	// A name that is not a path element is not listed: the lister has no list for it,
	// and the plan holds errBadName, not errNoList.
	lister := fakeLister{"app": appList}
	names := []string{"app", "..", "a/b", `a\b`, "a\x00b", "../../x", ""}
	items, plans, _ := planDatabases(context.Background(), lister,
		filter(t, nil, nil), names)
	if !reflect.DeepEqual(items, names) {
		t.Errorf("planDatabases() items = %q, want %q", items, names)
	}
	if plans["app"].err != nil {
		t.Errorf("plan of app error = %v, want none", plans["app"].err)
	}
	for _, name := range names[1:] {
		if err := plans[name].err; !errors.Is(err, errBadName) ||
			errors.Is(err, errNoList) {
			t.Errorf("plan of %q error = %v, want %v", name, err, errBadName)
		}
	}
}

func TestDumper_run_badNames(t *testing.T) {
	base := t.TempDir()
	dst := filepath.Join(base, "dst")
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	databases := []string{"..", "a/b", `a\b`, "a\x00b", "../../x", "app", "."}
	lists := map[string][][]mongoconn.Collection{
		"app": {{{Name: "items", Type: "collection"}}}}
	for _, name := range databases {
		lists[name] = [][]mongoconn.Collection{{{Name: "items", Type: "collection"}}}
	}
	rec := &recorded{plans: map[string]plan{}}
	d := newDumper(t, newScripted(lists), nil, rec,
		func(database, out string, _ plan) steps {
			if database != "app" {
				t.Errorf("the instance of %q is made, want only app", database)
			}
			return okSteps(database, out, map[string]string{"items": "collection"})
		})
	report, err := d.run(context.Background(), dst, databases, nil)
	if err == nil || !strings.Contains(err.Error(), "6 items failed") {
		t.Errorf("run() error = %v, want six failed items", err)
	}
	if len(report.Artifacts) != 1 || filepath.Base(report.Artifacts[0].Path) != "app" {
		t.Errorf("artifacts = %v, want only app", report.Artifacts)
	}
	if got := names(t, dst); !reflect.DeepEqual(got, []string{"app"}) {
		t.Errorf("entries of dst = %v, want [app]", got)
	}
	if got := names(t, base); !reflect.DeepEqual(got, []string{"dst"}) {
		t.Errorf("entries beside dst = %v, want [dst]: a file left the directory", got)
	}
	if files := names(t, filepath.Join(dst, "app")); !slices.Contains(files,
		"items.bson") {
		t.Errorf("files of app = %v, want the dump of app", files)
	}
}

func TestDumper_run_freshList(t *testing.T) {
	first := []mongoconn.Collection{{Name: "items", Type: "collection"},
		{Name: "tmp_a", Type: "collection"}, {Name: "gone", Type: "collection"}}
	second := []mongoconn.Collection{{Name: "items", Type: "collection"},
		{Name: "tmp_a", Type: "collection"}, {Name: "tmp_new", Type: "collection"},
		{Name: "later", Type: "collection"}}
	dst := t.TempDir()
	rec := &recorded{plans: map[string]plan{}}
	d := newDumper(t, newScripted(map[string][][]mongoconn.Collection{
		"app": {first, second}}), []string{"tmp_.*"}, rec,
		func(database, out string, _ plan) steps {
			return okSteps(database, out, map[string]string{"items": "collection",
				"later": "collection"})
		})
	report, err := d.run(context.Background(), dst, []string{"app"}, nil)
	if err != nil {
		t.Fatalf("run() error = %v", err)
	}
	p := rec.plans["app"]
	if want := []string{"tmp_a", "tmp_new"}; !slices.Equal(p.excluded, want) {
		t.Errorf("excluded = %v, want %v: the list of the start is used", p.excluded,
			want)
	}
	wantExpected := map[string]string{"items": "collection", "later": "collection"}
	if !reflect.DeepEqual(p.expected, wantExpected) {
		t.Errorf("expected = %v, want %v", p.expected, wantExpected)
	}
	if p.selected == nil || p.selected("tmp_x") || !p.selected("other") {
		t.Errorf("the selection of the plan does not follow the filter")
	}
	if len(report.Warnings) != 0 {
		t.Errorf("warnings = %v, want none: gone was dropped before the dump",
			report.Warnings)
	}
	want := []string{"items.bson", "items.metadata.json", "later.bson",
		"later.metadata.json", "prelude.json"}
	if got := names(t, filepath.Join(dst, "app")); !slices.Equal(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}
}

func TestDumper_run_freshListFails(t *testing.T) {
	dst := t.TempDir()
	rec := &recorded{plans: map[string]plan{}}
	first := []mongoconn.Collection{{Name: "items", Type: "collection"}}
	d := newDumper(t, newScripted(map[string][][]mongoconn.Collection{
		"app": {first, nil}, "ok": {first}}), nil, rec,
		func(database, out string, _ plan) steps {
			if database == "app" {
				t.Error("an instance is made for a database whose list failed")
			}
			return okSteps(database, out, map[string]string{"items": "collection"})
		})
	report, err := d.run(context.Background(), dst, []string{"app", "ok"}, nil)
	if err == nil || !strings.Contains(err.Error(), "1 items failed: app") {
		t.Errorf("run() error = %v, want the failure of app", err)
	}
	if got := names(t, dst); !reflect.DeepEqual(got, []string{"ok"}) {
		t.Errorf("entries of dst = %v, want [ok] without a part of app", got)
	}
	if len(report.Artifacts) != 1 {
		t.Errorf("artifacts = %v, want ok only", report.Artifacts)
	}
}

func TestDumper_dumpDatabase_noCollectionsLeft(t *testing.T) {
	dst := t.TempDir()
	rec := &recorded{plans: map[string]plan{}}
	d := newDumper(t, newScripted(map[string][][]mongoconn.Collection{
		"app": {{{Name: "items", Type: "collection"}}, {}}}), nil, rec,
		func(database, out string, _ plan) steps {
			return okSteps(database, out, nil)
		})
	report, err := d.run(context.Background(), dst, []string{"app"}, nil)
	if err != nil {
		t.Fatalf("run() error = %v", err)
	}
	if len(report.Artifacts) != 1 {
		t.Fatalf("artifacts = %v, want the empty directory", report.Artifacts)
	}
	if got := names(t, filepath.Join(dst, "app")); !reflect.DeepEqual(got,
		[]string{"prelude.json"}) {
		t.Errorf("files = %v, want the prelude only", got)
	}
}

func TestDumper_dumpDatabase_linkedDst(t *testing.T) {
	base := t.TempDir()
	target, link := filepath.Join(base, "target"), filepath.Join(base, "link")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)
	var calls int
	var mu sync.Mutex
	rec := &recorded{plans: map[string]plan{}}
	list := []mongoconn.Collection{{Name: "items", Type: "collection"}}
	d := newDumper(t, newScripted(map[string][][]mongoconn.Collection{"app": {list}}),
		nil, rec, func(database, out string, _ plan) steps {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			st := okSteps(database, out, map[string]string{"items": "collection"})
			if n > 1 {
				st.dump = func() error {
					t.Error("the second dump of the directory starts")
					return errors.New("second dump")
				}
				return st
			}
			st.dump = func() error {
				if err := writeDump(out, database, map[string]string{
					"items": "collection"}); err != nil {
					return err
				}
				close(started)
				<-release
				return nil
			}
			return st
		})
	ctx := context.Background()
	done := make(chan error, 1)
	go func() {
		_, _, _, err := d.dumpDatabase(ctx, target, "app", plan{})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the first dump does not start")
	}
	_, _, _, err := d.dumpDatabase(ctx, link, "app", plan{})
	if !errors.Is(err, errStillRunning) {
		t.Errorf("dumpDatabase() through the link error = %v, want %v", err,
			errStillRunning)
	}
	part := filepath.Join(target, "app.part")
	if got := names(t, part); len(got) != 1 {
		t.Errorf("entries of the part of the first dump = %v, want its directory", got)
	}
	free()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the first dumpDatabase() error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the first dump does not end")
	}
	if got := names(t, filepath.Join(target, "app")); !slices.Contains(got, "items.bson") {
		t.Errorf("files of the first dump = %v, want items.bson", got)
	}
}

func TestDumper_dumpDatabase_noDst(t *testing.T) {
	list := []mongoconn.Collection{{Name: "items", Type: "collection"}}
	rec := &recorded{plans: map[string]plan{}}
	d := newDumper(t, newScripted(map[string][][]mongoconn.Collection{"app": {list}}),
		nil, rec, func(database, out string, _ plan) steps {
			t.Error("an instance is made for a directory that does not exist")
			return okSteps(database, out, nil)
		})
	missing := filepath.Join(t.TempDir(), "missing")
	_, _, _, err := d.dumpDatabase(context.Background(), missing, "app", plan{})
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dumpDatabase() error = %v, want %v", err, os.ErrNotExist)
	}
}

func TestDumper_dumpDatabase_abortFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes the files whatever the mode of the directory is")
	}
	dst := t.TempDir()
	errDump := errors.New("error writing data")
	list := []mongoconn.Collection{{Name: "items", Type: "collection"}}
	rec := &recorded{plans: map[string]plan{}}
	d := newDumper(t, newScripted(map[string][][]mongoconn.Collection{"app": {list}}),
		nil, rec, func(database, out string, _ plan) steps {
			st := okSteps(database, out, nil)
			st.dump = func() error {
				// The part cannot be removed from a directory that cannot be changed.
				if err := os.Chmod(dst, 0o500); err != nil {
					t.Error(err)
				}
				return errDump
			}
			return st
		})
	t.Cleanup(func() { _ = os.Chmod(dst, 0o700) })
	_, _, _, err := d.dumpDatabase(context.Background(), dst, "app", plan{})
	if !errors.Is(err, errDump) {
		t.Fatalf("dumpDatabase() error = %v, want %v", err, errDump)
	}
	if !strings.HasPrefix(err.Error(), errDump.Error()) ||
		!strings.Contains(err.Error(), "remove part") {
		t.Errorf("dumpDatabase() error = %q, want the error of the dump first and the"+
			" failed removal after it", err)
	}
	if _, statErr := os.Stat(filepath.Join(dst, "app.part")); statErr != nil {
		t.Errorf("the part after the failed removal: %v, want it in place", statErr)
	}
}

func TestDumper_dumpDatabase_abortSucceeds(t *testing.T) {
	dst := t.TempDir()
	errDump := errors.New("error writing data")
	list := []mongoconn.Collection{{Name: "items", Type: "collection"}}
	rec := &recorded{plans: map[string]plan{}}
	d := newDumper(t, newScripted(map[string][][]mongoconn.Collection{"app": {list}}),
		nil, rec, func(database, out string, _ plan) steps {
			st := okSteps(database, out, nil)
			st.dump = func() error { return errDump }
			return st
		})
	_, _, _, err := d.dumpDatabase(context.Background(), dst, "app", plan{})
	if err != errDump {
		t.Errorf("dumpDatabase() error = %v, want exactly %v", err, errDump)
	}
	if got := names(t, dst); len(got) != 0 {
		t.Errorf("entries of dst = %v, want none", got)
	}
}

// fakeProvider is a session provider whose GetSession waits for a lock after its first
// call, as it does while Close of the real one waits for the server.
type fakeProvider struct {
	client   *mongo.Client
	mu       sync.Mutex
	sessions int
	closed   int
	lock     chan struct{}
}

func (p *fakeProvider) GetSession() (*mongo.Client, error) {
	p.mu.Lock()
	p.sessions++
	n := p.sessions
	p.mu.Unlock()
	if n > 1 {
		<-p.lock
	}
	return p.client, nil
}

func (p *fakeProvider) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed++
}

func TestDisconnection(t *testing.T) {
	client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:1"))
	if err != nil {
		t.Fatal(err)
	}
	sp := &fakeProvider{client: client, lock: make(chan struct{})}
	t.Cleanup(func() { close(sp.lock) })
	disconnect, err := disconnection(sp, nil)
	if err != nil {
		t.Fatalf("disconnection() error = %v", err)
	}
	ended := make(chan struct{})
	go func() {
		disconnect()
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the disconnection waits for the lock of the provider")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ping(ctx, nil); !errors.Is(err, mongo.ErrClientDisconnected) {
		t.Errorf("Ping() after the disconnection error = %v, want %v", err,
			mongo.ErrClientDisconnected)
	}
	// Close of the provider disconnects the client too; a second Disconnect is harmless.
	if err := client.Disconnect(ctx); err != nil && !errors.Is(err,
		mongo.ErrClientDisconnected) {
		t.Errorf("repeated Disconnect() error = %v", err)
	}
	disconnect()
	if sp.sessions != 1 || sp.closed != 0 {
		t.Errorf("sessions %d, closes %d, want 1 and 0", sp.sessions, sp.closed)
	}
}

func TestDisconnection_failedInit(t *testing.T) {
	errInit := errors.New("init failed")
	sp := &fakeProvider{lock: make(chan struct{})}
	close(sp.lock)
	disconnect, err := disconnection(sp, errInit)
	if !errors.Is(err, errInit) || disconnect != nil || sp.closed != 1 ||
		sp.sessions != 0 {
		t.Errorf("disconnection() = %v, %v; closes %d, sessions %d, want %v, nil, 1 and 0",
			disconnect != nil, err, sp.closed, sp.sessions, errInit)
	}
	if disconnect, err = disconnection(nil, errInit); !errors.Is(err, errInit) ||
		disconnect != nil {
		t.Errorf("disconnection() without a provider = %v, %v", disconnect != nil, err)
	}
}
