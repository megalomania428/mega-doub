// cspell:ignore mongoconn mongodump mongoexport mongox Progressor

// Package mongodb is documented in mongodb.go.
package mongodb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/mongodb/mongo-tools/common/options"
	"github.com/mongodb/mongo-tools/common/progress"
	"github.com/mongodb/mongo-tools/mongodump"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/engine/pkg/mongox"
)

// The times of the stop of an instance after the end of the context or after a failed
// Dump; variables, so that the tests shorten them.
var (
	// disconnectAfter is how long the stop waits before it disconnects the client of the
	// instance, which breaks the network waits that HandleInterrupt does not reach.
	disconnectAfter = 10 * time.Second
	// stopLimit is how long the stop waits for Dump and the readers of its collections
	// in all; then the instance is left running.
	stopLimit = time.Minute
	// idlePoll is the step of the wait for the readers after Dump returned.
	idlePoll = 10 * time.Millisecond
	// disconnectWait is the deadline of the disconnection of the client: it bounds
	// endSessions on a silent server, then the driver closes the connections in use.
	disconnectWait = time.Second
)

// msgNotStopped is the record of an instance that the stop left running.
const msgNotStopped = "mongodump did not stop"

// errNotStopped is the error of a database whose instance did not stop within
// stopLimit: its temporary directory stays until the next run of the database.
var errNotStopped = errors.New(msgNotStopped)

// errAbandoned is the result of an instance whose init returned after run left it
// running: it is disconnected and does not dump.
var errAbandoned = errors.New("instance abandoned before dump")

// errStillRunning is the error of a database that another dump of the same directory
// still writes: one that runs concurrently or one whose instance did not stop.
var errStillRunning = errors.New("another dump of the database still runs")

// running holds the paths of the databases being dumped, including those whose
// instances did not stop, until they end.
var running sync.Map

// tracker is the ProgressManager of an instance: it counts the collections whose data
// mongodump reads. Its methods are safe for concurrent use.
type tracker struct {
	mu     sync.Mutex
	active int
	once   sync.Once
	// started is closed by the first Attach. Dump makes the notifier of HandleInterrupt
	// before it attaches, so a call of HandleInterrupt after it does not race with Dump.
	started chan struct{}
}

// newTracker returns a tracker without collections.
func newTracker() *tracker {
	return &tracker{started: make(chan struct{})}
}

// Attach counts a collection that mongodump starts to read.
func (t *tracker) Attach(string, progress.Progressor) {
	t.mu.Lock()
	t.active++
	t.mu.Unlock()
	t.once.Do(func() { close(t.started) })
}

// Detach counts a collection that mongodump stopped reading.
func (t *tracker) Detach(string) {
	t.mu.Lock()
	t.active--
	t.mu.Unlock()
}

// idle reports whether mongodump reads no collection.
func (t *tracker) idle() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.active <= 0
}

// steps are the calls of one instance: init returns the function that disconnects the
// client of the instance. instanceSteps makes them of a MongoDump, the tests make their
// own.
type steps struct {
	init      func() (disconnect func(), err error)
	dump      func() error
	interrupt func()
	tracker   *tracker
	// ended, when set, is called after an instance that run left running has returned
	// from dump and reads no collection.
	ended func()
	// tool names the instance in the records and the errors of run, mongoexport for
	// format json; empty is mongodump.
	tool string
}

// newInstance returns the MongoDump of the database with the options and the masks of
// srv, the read preference, out as the output, the collections that p excludes and
// parallel collections at once.
func newInstance(srv *mongoconn.Server, log *slog.Logger, database, out string, p plan,
	parallel int, withURI bool) *mongodump.MongoDump {
	tool := srv.Tool()
	tool.Namespace = &options.Namespace{DB: database}
	tool.GravesLog = mongox.NewLogger(log, mongox.WithMasks(srv.Masks()...),
		mongox.WithItem(database))
	// With uri the empty mode keeps the tags of the read preference of the connection
	// string; without it the mode of the fields applies.
	preference := srv.ReadPreference()
	if withURI {
		preference = ""
	}
	return &mongodump.MongoDump{
		ToolOptions:  tool,
		InputOptions: &mongodump.InputOptions{ReadPreference: preference},
		OutputOptions: &mongodump.OutputOptions{Out: out,
			ExcludedCollections:    slices.Clone(p.excluded),
			NumParallelCollections: parallel},
	}
}

// provider is the part of the session provider of mongodump that init uses.
type provider interface {
	GetSession() (*mongo.Client, error)
	Close()
}

// instanceSteps returns the steps of md with t as its ProgressManager. A failed Init
// closes the session provider; the disconnection of the client is bounded by
// disconnectWait.
func instanceSteps(md *mongodump.MongoDump, t *tracker) steps {
	md.ProgressManager = t
	return steps{
		init: func() (func(), error) {
			err := md.Init()
			var sp provider
			if md.SessionProvider != nil {
				sp = md.SessionProvider
			}
			return disconnection(sp, err)
		},
		dump:      md.Dump,
		interrupt: md.HandleInterrupt,
		tracker:   t,
	}
}

// disconnection returns the function that disconnects the client of sp after Init
// returned initErr; a failed Init closes sp.
func disconnection(sp provider, initErr error) (func(), error) {
	if initErr == nil {
		// Close of the provider holds its lock while it disconnects, and a later
		// GetSession would wait for it: the client is taken once. A second Disconnect
		// after Close is harmless.
		client, err := sp.GetSession()
		if err == nil {
			return func() {
				ctx, cancel := context.WithTimeout(context.Background(), disconnectWait)
				defer cancel()
				_ = client.Disconnect(ctx)
			}, nil
		}
		initErr = err
	}
	if sp != nil {
		sp.Close()
	}
	return nil, initErr
}

// run calls init and then dump of st in a goroutine and waits for them under ctx. The
// error after the end of ctx wraps the error of ctx and that of the instance; a panic
// of init or dump is an error.
func (st steps) run(ctx context.Context, log *slog.Logger, item string) error {
	ready := make(chan func(), 1)
	done := make(chan error, 1)
	abandoned := make(chan struct{})
	go func() {
		defer func() {
			if v := recover(); v != nil {
				done <- fmt.Errorf("%s panicked: %v", st.toolName(), v)
			}
		}()
		disconnect, err := st.init()
		if err != nil {
			done <- err
			return
		}
		select {
		case <-abandoned:
			disconnect()
			done <- errAbandoned
			return
		default:
		}
		ready <- disconnect
		done <- st.dump()
	}()
	var err error
	var limit *time.Timer
	var at time.Time
	returned, expired := true, false
	var pending func()
	select {
	case err = <-done:
		if err == nil {
			return nil
		}
		// Dump returns at the first failed collection while the others go on: the
		// client is disconnected disconnectAfter after this return, if readers remain.
		at = time.Now().Add(disconnectAfter)
		limit = time.NewTimer(stopLimit)
		select {
		case pending = <-ready:
		default:
		}
	case <-ctx.Done():
		// The stop interrupts as soon as the first collection is attached, and
		// disconnects the client disconnectAfter after the end of ctx in its own
		// goroutine, so that a disconnection that hangs does not hold the limit.
		at = time.Now().Add(disconnectAfter)
		limit = time.NewTimer(stopLimit)
		returned, expired, pending, err = st.stop(limit.C, at, ready, done)
	}
	defer limit.Stop()
	if expired || !st.wait(limit.C, at, &pending) {
		// A worker that took the session before Dump closed it may still create an empty
		// file of its next collection after run returned, so a failed database can
		// leave its temporary directory until its next run.
		st.warnNotStopped(log, item)
		// An init that returns after the mark disconnects the client and does not dump;
		// one that returns just before it is disconnected by awaitEnd at once.
		close(abandoned)
		if pending != nil {
			go pending()
		}
		go st.awaitEnd(returned, ready, done)
		// The waits ended stopLimit after the end of ctx or the failed dump.
		if err != nil {
			return fmt.Errorf("%w within %s: %w", st.notStopped(), stopLimit, err)
		}
		return fmt.Errorf("%w within %s", st.notStopped(), stopLimit)
	}
	if ctx.Err() != nil {
		return errors.Join(ctx.Err(), err)
	}
	return err
}

// stop stops the instance after the end of the context: it interrupts and calls the
// disconnection at the time at, until dump returns or limit comes first. It returns
// the disconnection that was given and not called yet.
func (st steps) stop(limit <-chan time.Time, at time.Time, ready <-chan func(),
	done <-chan error) (returned, expired bool, pending func(), err error) {
	later := time.NewTimer(time.Until(at))
	defer later.Stop()
	started := st.tracker.started
	var held func()
	due := false
	take := func() {
		select {
		case disconnect := <-ready:
			ready = nil
			if due {
				go disconnect()
			} else {
				held = disconnect
			}
		default:
		}
	}
	for {
		select {
		case err := <-done:
			take()
			return true, false, held, err
		case disconnect := <-ready:
			ready = nil
			if due {
				go disconnect()
			} else {
				held = disconnect
			}
		case <-started:
			started = nil
			st.interrupt()
		case <-later.C:
			due = true
			if held != nil {
				go held()
				held = nil
			}
		case <-limit:
			// Dump may have returned at the same time: its error must not be lost.
			take()
			select {
			case err := <-done:
				return true, true, held, err
			default:
			}
			return false, true, held, nil
		}
	}
}

// awaitEnd waits for an instance that run left running: for dump, unless it has
// returned, and then until no collection is read; then it calls ended, when set.
func (st steps) awaitEnd(returned bool, ready <-chan func(), done <-chan error) {
	started := st.tracker.started
	for !returned {
		select {
		case disconnect := <-ready:
			ready = nil
			go disconnect()
		case <-started:
			started = nil
			st.interrupt()
		case <-done:
			returned = true
		}
	}
	// The stop has already passed its time: a disconnection that ready still holds or
	// gets later is called at once.
	select {
	case disconnect := <-ready:
		go disconnect()
	default:
	}
	// After dump returned interrupt releases the readers of the other collections,
	// whether a collection was attached or not; a repeated call does no harm.
	st.interrupt()
	for !st.tracker.idle() {
		time.Sleep(idlePoll)
	}
	if st.ended != nil {
		st.ended()
	}
}

// wait calls interrupt after dump returned and waits until no collection is read; it
// reports false when limit comes first.
func (st steps) wait(limit <-chan time.Time, at time.Time, pending *func()) bool {
	st.interrupt()
	var later <-chan time.Time
	if *pending != nil && !st.tracker.idle() {
		// A held disconnection is called once at the time at, or at once if it passed,
		// when readers remain; the running deadline is used, not a new one.
		timer := time.NewTimer(time.Until(at))
		defer timer.Stop()
		later = timer.C
	}
	for !st.tracker.idle() {
		select {
		case <-limit:
			return false
		case <-later:
			later = nil
			go (*pending)()
			*pending = nil
		case <-time.After(idlePoll):
		}
	}
	return true
}
