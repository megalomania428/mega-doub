// cspell:ignore mongodump

package mongodb

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// shortTimes shortens the times of the stop for the test.
func shortTimes(t *testing.T) {
	t.Helper()
	after, limit := disconnectAfter, stopLimit
	disconnectAfter, stopLimit = 200*time.Millisecond, time.Second
	t.Cleanup(func() { disconnectAfter, stopLimit = after, limit })
}

// fakeInstance is an instance of the tests: dump attaches one collection and blocks
// until interrupt or disconnect releases it, as they are set by the case.
type fakeInstance struct {
	tracker      *tracker
	attach       bool          // dump attaches a collection before it blocks
	onInterrupt  bool          // interrupt releases dump
	onDisconnect bool          // the disconnection releases dump
	never        bool          // nothing releases dump until the end of the test
	hang         chan struct{} // when set, the disconnection blocks until it closes
	initGate     chan struct{} // when set, init blocks until it closes
	release      chan struct{}
	end          chan struct{} // closed at the end of the test
	once         sync.Once
	interrupts   atomic.Int32
	disconnects  atomic.Int32
	err          error // the error of dump after the release
}

func newFake(t *testing.T) *fakeInstance {
	t.Helper()
	f := &fakeInstance{tracker: newTracker(), release: make(chan struct{}),
		end: make(chan struct{}), err: errors.New("received termination signal")}
	t.Cleanup(func() { close(f.end) })
	return f
}

func (f *fakeInstance) free() { f.once.Do(func() { close(f.release) }) }

func (f *fakeInstance) steps() steps {
	return steps{
		init: func() (func(), error) {
			if f.initGate != nil {
				<-f.initGate
			}
			return func() {
				f.disconnects.Add(1)
				if f.onDisconnect {
					f.free()
				}
				if f.hang != nil {
					<-f.hang
				}
			}, nil
		},
		dump: func() error {
			if f.attach {
				f.tracker.Attach("db.c", nil)
				defer f.tracker.Detach("db.c")
			}
			if f.never {
				<-f.end
				return f.err
			}
			<-f.release
			return f.err
		},
		interrupt: func() {
			f.interrupts.Add(1)
			if f.onInterrupt {
				f.free()
			}
		},
		tracker: f.tracker,
	}
}

// records is a handler that keeps the messages of the records.
type records struct {
	mu   sync.Mutex
	msgs []string
}

func (r *records) Enabled(context.Context, slog.Level) bool { return true }

func (r *records) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, rec.Message)
	return nil
}

func (r *records) WithAttrs([]slog.Attr) slog.Handler { return r }

func (r *records) WithGroup(string) slog.Handler { return r }

func (r *records) has(msg string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.msgs {
		if m == msg {
			return true
		}
	}
	return false
}

func TestSteps_run_success(t *testing.T) {
	f := newFake(t)
	f.err = nil
	f.free()
	if err := f.steps().run(context.Background(), slog.New(&records{}), "db"); err != nil {
		t.Errorf("run() error = %v", err)
	}
	if f.interrupts.Load() != 0 || f.disconnects.Load() != 0 {
		t.Errorf("interrupts %d, disconnects %d, want none", f.interrupts.Load(),
			f.disconnects.Load())
	}
}

func TestSteps_run_initFails(t *testing.T) {
	errInit := errors.New("init failed")
	st := steps{init: func() (func(), error) { return nil, errInit },
		dump:      func() error { t.Error("dump after a failed init"); return nil },
		interrupt: func() {}, tracker: newTracker()}
	if err := st.run(context.Background(), slog.New(&records{}), "db"); !errors.Is(err,
		errInit) {
		t.Errorf("run() error = %v, want %v", err, errInit)
	}
}

func TestSteps_run_panic(t *testing.T) {
	st := steps{init: func() (func(), error) { return func() {}, nil },
		dump: func() error { panic("boom") }, interrupt: func() {}, tracker: newTracker()}
	err := st.run(context.Background(), slog.New(&records{}), "db")
	if err == nil || !strings.Contains(err.Error(), "mongodump panicked: boom") {
		t.Errorf("run() error = %v, want the panic", err)
	}
}

func TestSteps_run_cancel(t *testing.T) {
	shortTimes(t)
	tests := []struct {
		name            string
		attach          bool
		onInterrupt     bool
		onDisconnect    bool
		wantDisconnects bool
	}{
		{name: "interrupt after the attach", attach: true, onInterrupt: true},
		{name: "disconnect before the attach", onDisconnect: true, wantDisconnects: true},
		{name: "disconnect when interrupt does not help", attach: true,
			onDisconnect: true, wantDisconnects: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.attach, f.onInterrupt, f.onDisconnect = tt.attach, tt.onInterrupt,
				tt.onDisconnect
			ctx, cancel := context.WithCancel(context.Background())
			if tt.attach {
				go func() {
					<-f.tracker.started
					cancel()
				}()
			} else {
				cancel()
			}
			defer cancel()
			err := f.steps().run(ctx, slog.New(&records{}), "db")
			if !errors.Is(err, context.Canceled) || !errors.Is(err, f.err) {
				t.Errorf("run() error = %v, want the cancel and the error of dump", err)
			}
			if tt.attach && f.interrupts.Load() == 0 {
				t.Error("no interrupt after the attach")
			}
			if got := f.disconnects.Load() > 0; got != tt.wantDisconnects {
				t.Errorf("disconnects = %d, want them %v", f.disconnects.Load(),
					tt.wantDisconnects)
			}
			if !f.tracker.idle() {
				t.Error("a collection is read after run")
			}
		})
	}
}

func TestSteps_run_notStopped(t *testing.T) {
	shortTimes(t)
	for _, hang := range []bool{false, true} {
		t.Run(map[bool]string{false: "dump hangs", true: "disconnect hangs"}[hang],
			func(t *testing.T) {
				f := newFake(t)
				f.attach, f.never = true, true
				if hang {
					f.hang = make(chan struct{})
					defer close(f.hang)
				}
				ctx, cancel := context.WithCancel(context.Background())
				go func() {
					<-f.tracker.started
					cancel()
				}()
				rec := &records{}
				start := time.Now()
				err := f.steps().run(ctx, slog.New(rec), "db")
				if !errors.Is(err, errNotStopped) || errors.Is(err, context.Canceled) {
					t.Errorf("run() error = %v, want %v without the cancel", err,
						errNotStopped)
				}
				if elapsed := time.Since(start); elapsed > 5*time.Second {
					t.Errorf("run() took %v", elapsed)
				}
				if !rec.has(msgNotStopped) {
					t.Errorf("records %v, want %q", rec.msgs, msgNotStopped)
				}
				if f.disconnects.Load() == 0 {
					t.Error("no disconnection before the limit")
				}
			})
	}
}

func TestSteps_run_endedAfterLimit(t *testing.T) {
	shortTimes(t)
	f := newFake(t)
	f.attach = true
	ended := make(chan struct{})
	st := f.steps()
	st.ended = func() { close(ended) }
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-f.tracker.started
		cancel()
	}()
	if err := st.run(ctx, slog.New(&records{}), "db"); !errors.Is(err, errNotStopped) {
		t.Fatalf("run() error = %v, want %v", err, errNotStopped)
	}
	select {
	case <-ended:
		t.Fatal("ended before dump returned")
	default:
	}
	f.free()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Error("no ended after dump returned")
	}
}

func TestSteps_run_lateInitDisconnected(t *testing.T) {
	shortTimes(t)
	f := newFake(t)
	f.initGate = make(chan struct{})
	f.onDisconnect = true
	ended := make(chan struct{})
	st := f.steps()
	st.ended = func() { close(ended) }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := st.run(ctx, slog.New(&records{}), "db"); !errors.Is(err, errNotStopped) {
		t.Fatalf("run() error = %v, want %v", err, errNotStopped)
	}
	close(f.initGate)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the dump of an init after the limit is not stopped")
	}
	if n := f.disconnects.Load(); n != 1 {
		t.Errorf("disconnections = %d, want 1", n)
	}
}

func TestSteps_run_failedWaitsReaders(t *testing.T) {
	shortTimes(t)
	tr := newTracker()
	reading := make(chan struct{})
	finished := make(chan struct{})
	errDump := errors.New("error writing data")
	st := steps{
		init: func() (func(), error) { return func() {}, nil },
		dump: func() error {
			tr.Attach("db.other", nil)
			go func() {
				<-reading
				time.Sleep(50 * time.Millisecond)
				close(finished)
				tr.Detach("db.other")
			}()
			return errDump
		},
		interrupt: func() {
			select {
			case <-reading:
			default:
				close(reading)
			}
		},
		tracker: tr,
	}
	err := st.run(context.Background(), slog.New(&records{}), "db")
	if !errors.Is(err, errDump) {
		t.Errorf("run() error = %v, want %v", err, errDump)
	}
	select {
	case <-finished:
	default:
		t.Error("run() returned before the reader of the other collection stopped")
	}
}

func TestSteps_run_lateInitDoesNotDump(t *testing.T) {
	shortTimes(t)
	f := newFake(t)
	f.initGate = make(chan struct{})
	var dumps atomic.Int32
	ended := make(chan struct{})
	st := f.steps()
	dump := st.dump
	st.dump = func() error {
		dumps.Add(1)
		return dump()
	}
	st.ended = func() { close(ended) }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := st.run(ctx, slog.New(&records{}), "db"); !errors.Is(err, errNotStopped) {
		t.Fatalf("run() error = %v, want %v", err, errNotStopped)
	}
	close(f.initGate)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("no ended after the late init")
	}
	if n := dumps.Load(); n != 0 {
		t.Errorf("dump calls = %d, want none", n)
	}
	if n := f.disconnects.Load(); n != 1 {
		t.Errorf("disconnections = %d, want 1", n)
	}
}

func TestSteps_awaitEnd_interruptsAfterDump(t *testing.T) {
	tests := []struct {
		name     string
		attached bool
	}{
		{name: "dump returned before the attach was seen"},
		{name: "attach seen", attached: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTracker()
			if tt.attached {
				tr.Attach("db.other", nil)
			} else {
				tr.mu.Lock()
				tr.active++
				tr.mu.Unlock()
			}
			var interrupts atomic.Int32
			ended := make(chan struct{})
			st := steps{
				interrupt: func() {
					interrupts.Add(1)
					tr.Detach("db.other")
				},
				tracker: tr,
				ended:   func() { close(ended) },
			}
			done := make(chan error, 1)
			done <- errors.New("error writing data")
			go st.awaitEnd(false, make(chan func(), 1), done)
			select {
			case <-ended:
			case <-time.After(5 * time.Second):
				t.Fatal("the reader of the abandoned instance is not released")
			}
			if interrupts.Load() == 0 {
				t.Error("no interrupt after dump returned")
			}
		})
	}
}

func TestSteps_run_failedHungReader(t *testing.T) {
	shortTimes(t)
	// The disconnection is due at disconnectAfter, the limit comes at stopLimit: a
	// slow machine has the time in between.
	disconnectAfter, stopLimit = 250*time.Millisecond, 2*time.Second
	f := newFake(t)
	errDump := errors.New("no space left on device")
	tr := f.tracker
	var returnedAt atomic.Int64
	var disconnectedAt atomic.Int64
	st := f.steps()
	st.init = func() (func(), error) {
		return func() {
			f.disconnects.Add(1)
			disconnectedAt.CompareAndSwap(0, time.Now().UnixNano())
		}, nil
	}
	st.dump = func() error {
		tr.Attach("db.other", nil)
		returnedAt.Store(time.Now().UnixNano())
		return errDump
	}
	t.Cleanup(func() { tr.Detach("db.other") })
	rec := &records{}
	start := time.Now()
	err := st.run(context.Background(), slog.New(rec), "db")
	if !errors.Is(err, errNotStopped) || !errors.Is(err, errDump) {
		t.Errorf("run() error = %v, want %v and %v", err, errNotStopped, errDump)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("run() took %v", elapsed)
	}
	if !rec.has(msgNotStopped) {
		t.Errorf("records %v, want %q", rec.msgs, msgNotStopped)
	}
	for deadline := time.Now().Add(5 * time.Second); f.disconnects.Load() == 0 &&
		time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if n := f.disconnects.Load(); n != 1 {
		t.Fatalf("disconnections = %d, want 1", n)
	}
	got := time.Duration(disconnectedAt.Load() - returnedAt.Load())
	if got < disconnectAfter-20*time.Millisecond ||
		got > disconnectAfter+900*time.Millisecond {
		t.Errorf("disconnected %v after the return of dump, want about %v (limit %v)",
			got, disconnectAfter, stopLimit)
	}
}

func TestSteps_run_cancelFailedDumpBeforeDisconnect(t *testing.T) {
	shortTimes(t)
	// A disconnection that restarts its time at the failure comes at 1.6 disconnectAfter
	// after the cancel, so the bound of 700 ms keeps it apart from the right one.
	disconnectAfter, stopLimit = 1500*time.Millisecond, 4*time.Second
	f := newFake(t)
	errDump := errors.New("error writing data")
	tr := f.tracker
	var canceledAt, disconnectedAt atomic.Int64
	failDump := make(chan struct{})
	st := f.steps()
	st.init = func() (func(), error) {
		return func() {
			f.disconnects.Add(1)
			disconnectedAt.CompareAndSwap(0, time.Now().UnixNano())
		}, nil
	}
	st.dump = func() error {
		tr.Attach("db.other", nil)
		<-failDump
		return errDump
	}
	t.Cleanup(func() { tr.Detach("db.other") })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-tr.started
		canceledAt.Store(time.Now().UnixNano())
		cancel()
		time.Sleep(disconnectAfter * 3 / 5)
		close(failDump)
	}()
	err := st.run(ctx, slog.New(&records{}), "db")
	if !errors.Is(err, errNotStopped) || !errors.Is(err, errDump) {
		t.Errorf("run() error = %v, want %v and %v", err, errNotStopped, errDump)
	}
	for deadline := time.Now().Add(5 * time.Second); f.disconnects.Load() == 0 &&
		time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if n := f.disconnects.Load(); n != 1 {
		t.Fatalf("disconnections = %d, want 1", n)
	}
	got := time.Duration(disconnectedAt.Load() - canceledAt.Load())
	if got < disconnectAfter-20*time.Millisecond ||
		got > disconnectAfter+700*time.Millisecond {
		t.Errorf("disconnected %v after the cancel, want about %v", got, disconnectAfter)
	}
}

func TestSteps_stop_dumpErrorAtLimit(t *testing.T) {
	shortTimes(t)
	errDump := errors.New("error writing data")
	st := steps{interrupt: func() {}, tracker: newTracker()}
	for i := 0; i < 500; i++ {
		limit := make(chan time.Time, 1)
		limit <- time.Now()
		done := make(chan error, 1)
		done <- errDump
		returned, _, _, err := st.stop(limit, time.Now().Add(time.Hour),
			make(chan func()), done)
		if !returned || !errors.Is(err, errDump) {
			t.Fatalf("round %d: stop() = %v, %v, want the returned dump with %v", i,
				returned, err, errDump)
		}
	}
}

func TestSteps_stop_disconnectAtLimit(t *testing.T) {
	shortTimes(t)
	st := steps{interrupt: func() {}, tracker: newTracker()}
	for i := 0; i < 500; i++ {
		limit := make(chan time.Time, 1)
		limit <- time.Now()
		ready := make(chan func(), 1)
		ready <- func() {}
		returned, expired, pending, _ := st.stop(limit, time.Now().Add(time.Hour),
			ready, make(chan error))
		if returned || !expired || pending == nil {
			t.Fatalf("round %d: stop() = %v, %v, %v, want the limit with the held "+
				"disconnection", i, returned, expired, pending != nil)
		}
	}
}
