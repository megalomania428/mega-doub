// cspell:ignore doub

package hook

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/transport"
)

const (
	// phaseRenewEnd is the line that a renew call of the tests marks at its end.
	phaseRenewEnd = "renew end"
	// phasePostEnd is the line that a post call of the tests marks at its end.
	phasePostEnd = "post end"
)

// endsGuard returns a guard of freezerScope with the freezer f, the masks of the tests
// of the freezer, post and, with pre, also pre that mark the phase file of f, and opts.
func endsGuard(t *testing.T, log *recordLog, f *phaseFreezer, pre bool,
	opts ...Option) *Guard {
	t.Helper()
	file := phaseFile(f.out)
	base := append(baseOptions(log), WithScope(freezerScope),
		WithTargetMasks(freezerSecret), WithFreezer(f), WithPost(file.hook(t, "")))
	if pre {
		base = append(base, WithPre(file.hook(t, "")))
	}
	g, err := NewGuard(append(base, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// endsOrder returns the records of the freezer, of the window and of the renewal of log
// in their order.
func endsOrder(t *testing.T, log *recordLog) []string {
	t.Helper()
	var order []string
	for _, msg := range messages(t, log) {
		switch msg {
		case "freezer frozen", "freeze window", "freeze window exceeded", "freezer thawed",
			"freezer failed", "lease renewal failed":
			order = append(order, msg)
		}
	}
	return order
}

// waitPost waits for post in the phase file out and reports whether it came.
func waitPost(t *testing.T, out string) bool {
	return waitFor(func() bool { return countLines(t, out, PhasePost) == 1 })
}

// markedPost returns the post hook of the phase file out that marks phasePostEnd after
// a pause, so a caller that does not wait for the end of post is seen.
func markedPost(t *testing.T, out string) Hook {
	t.Helper()
	return phaseFile(out).hook(t, `sleep 0.2; echo '`+phasePostEnd+`' >> "$1"`)
}

// checkEnds checks that the phases of out before the work mark and the end of post are
// want, and that both of them are written once, in any order.
func checkEnds(t *testing.T, out string, want []string) {
	t.Helper()
	var got []string
	for _, line := range readLines(t, out) {
		if line != phaseWork && line != phasePostEnd {
			got = append(got, line)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("phases = %v, want %v", got, want)
	}
	for _, line := range []string{phaseWork, phasePostEnd} {
		if n := countLines(t, out, line); n != 1 {
			t.Errorf("lines %q = %d, want 1", line, n)
		}
	}
}

// closingGoroutines returns the number of goroutines inside the close of a window.
func closingGoroutines() int {
	buf := make([]byte, 1<<16)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	count := 0
	for _, stack := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(stack, "(*window).close(") {
			count++
		}
	}
	return count
}

// slowHandler is a log handler that delays the record with the message msg.
type slowHandler struct {
	slog.Handler
	msg   string
	delay time.Duration
}

// Handle implements slog.Handler.
func (h slowHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.msg {
		time.Sleep(h.delay)
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs implements slog.Handler.
func (h slowHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

// WithGroup implements slog.Handler.
func (h slowHandler) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

// receive waits up to 5 s for phase from entered, skipping the other phases, and
// reports whether it came.
func receive(entered <-chan string, phase string) bool {
	timeout := time.After(5 * time.Second)
	for {
		select {
		case got := <-entered:
			if got == phase {
				return true
			}
		case <-timeout:
			return false
		}
	}
}

// markStub is a callStub whose post calls mark the phase file out at their start.
type markStub struct {
	*callStub
	t   *testing.T
	out string
}

// Run implements transport.Transport.
func (s markStub) Run(ctx context.Context, c transport.Cmd) error {
	if phase, _ := envValue(c.Env, "MEGA_DOUB_PHASE"); phase == PhasePost {
		markLine(s.t, s.out, PhasePost)
	}
	return s.callStub.Run(ctx, c)
}

func TestGuard_Do_freezerExceeded(t *testing.T) {
	requirePrograms(t, "sh")
	const limit = 100 * time.Millisecond
	tests := []struct {
		name       string
		pre        bool
		wantPhases []string
	}{
		{name: "pre, freezer and post", pre: true, wantPhases: []string{PhasePre,
			freezePhase, thawPhase, PhasePost}},
		{name: "freezer and post", wantPhases: []string{freezePhase, thawPhase,
			PhasePost}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			log := newRecordLog()
			g := endsGuard(t, log, &phaseFreezer{t: t, out: out}, tt.pre,
				WithMaxFreeze(limit), WithPost(markedPost(t, out)))
			err := g.Do(context.Background(), func(ctx context.Context,
				_ func(context.Context) error) error {
				// Thaw and post do not wait for the work that ignores the cancellation.
				if !waitPost(t, out) {
					return errors.New("no post in 5 s")
				}
				if ctx.Err() == nil {
					t.Error("work context is not canceled at post")
				}
				markLine(t, out, phaseWork)
				return nil
			})
			// Do returns after the end of post, which the work does not wait for.
			checkEnds(t, out, tt.wantPhases)
			if err == nil || !strings.Contains(err.Error(), "exceeded max_freeze 100ms") {
				t.Errorf("Do() error = %v, want exceeded max_freeze 100ms", err)
			}
			want := []string{"freezer frozen", "freeze window exceeded", "freezer thawed"}
			if order := endsOrder(t, log); !slices.Equal(order, want) {
				t.Errorf("records = %v, want %v", order, want)
			}
		})
	}
}

func TestGuard_Do_freezerRenewFailed(t *testing.T) {
	requirePrograms(t, "sh")
	out := outFile(t)
	log := newRecordLog()
	renew := phaseFile(out).hook(t, "exit 5")
	renew.Every, renew.Timeout = renewInterval, renewTimeout
	g := endsGuard(t, log, &phaseFreezer{t: t, out: out}, true, WithRenew(renew),
		WithPost(markedPost(t, out)))
	err := g.Do(context.Background(), func(ctx context.Context,
		_ func(context.Context) error) error {
		// Thaw and post do not wait for the work that ignores the cancellation.
		if !waitPost(t, out) {
			return errors.New("no post in 5 s")
		}
		if ctx.Err() == nil {
			t.Error("work context is not canceled at post")
		}
		markLine(t, out, phaseWork)
		return nil
	})
	// Do returns after the end of post, which the work does not wait for.
	checkEnds(t, out, []string{PhasePre, freezePhase, PhaseRenew, thawPhase, PhasePost})
	if err == nil || !strings.Contains(err.Error(), "renew hook: ") ||
		!strings.Contains(err.Error(), "exit code 5") {
		t.Errorf("Do() error = %v, want the renew failure", err)
	}
	wantOrder := []string{"freezer frozen", "lease renewal failed", "freeze window",
		"freezer thawed"}
	if order := endsOrder(t, log); !slices.Equal(order, wantOrder) {
		t.Errorf("records = %v, want %v", order, wantOrder)
	}
}

func TestGuard_Do_freezerRenewRunning(t *testing.T) {
	const lag = 100 * time.Millisecond
	out := outFile(t)
	log := newRecordLog()
	// The renew call ends lag after its cancellation and marks its end.
	stub := newCallStub(func(ctx context.Context) error {
		<-ctx.Done()
		time.Sleep(lag)
		markLine(t, out, phaseRenewEnd)
		return ctx.Err()
	})
	hook := Hook{Command: []string{"stub"}}
	// The interval leaves the call far from its timeout when release cancels it.
	renew := Hook{Command: []string{"stub"}, Every: 300 * time.Millisecond,
		Timeout: 270 * time.Millisecond}
	g, err := NewGuard(append(baseOptions(log), WithScope(freezerScope),
		WithTargetTransport(markStub{callStub: stub, t: t, out: out}), WithPre(hook),
		WithRenew(renew), WithPost(hook), WithFreezer(&phaseFreezer{t: t, out: out}))...)
	if err != nil {
		t.Fatal(err)
	}
	err = g.Do(context.Background(), func(ctx context.Context,
		release func(context.Context) error) error {
		select {
		case <-stub.started:
		case <-time.After(5 * time.Second):
			return errors.New("no renew call in 5 s")
		}
		if err := release(ctx); err != nil {
			return err
		}
		markLine(t, out, phaseWork)
		return nil
	})
	if err != nil {
		t.Errorf("Do() error = %v, want nil", err)
	}
	want := []string{freezePhase, phaseRenewEnd, thawPhase, PhasePost, phaseWork}
	if got := readLines(t, out); !slices.Equal(got, want) {
		t.Errorf("phases = %v, want %v", got, want)
	}
	wantOrder := []string{"freezer frozen", "freeze window", "freezer thawed"}
	if order := endsOrder(t, log); !slices.Equal(order, wantOrder) {
		t.Errorf("records = %v, want %v", order, wantOrder)
	}
}

func TestGuard_Do_freezerCancel(t *testing.T) {
	requirePrograms(t, "sh")
	type fields struct {
		thawPause time.Duration
		thawErr   error
	}
	tests := []struct {
		name       string
		fields     fields
		wantIs     error
		wantErr    string
		wantOrder  []string
		wantFailed bool
	}{
		{name: "thaw without a wait",
			wantOrder: []string{"freezer frozen", "freeze window", "freezer thawed"}},
		{name: "thaw cut by the cancellation", fields: fields{thawPause: 2 * time.Second},
			wantErr:   "freezer phase thaw: thaw cut: context canceled",
			wantOrder: []string{"freezer frozen", "freeze window"}},
		{name: "failure of thaw after the cancellation", fields: fields{thawErr: errThaw},
			wantIs: errThaw, wantErr: "freezer phase thaw: thaw failed: " + maskedText,
			wantOrder:  []string{"freezer frozen", "freeze window", "freezer failed"},
			wantFailed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			log := newRecordLog()
			f := &phaseFreezer{t: t, out: out, thawPause: tt.fields.thawPause,
				thawErr: tt.fields.thawErr}
			g := endsGuard(t, log, f, true)
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(),
				doKey{}, true))
			defer cancel()
			start := time.Now()
			err := g.Do(ctx, func(ctx context.Context, _ func(context.Context) error) error {
				cancel()
				// A close of the window on the cancellation would mark thaw before
				// the work.
				time.Sleep(300 * time.Millisecond)
				markLine(t, out, phaseWork)
				return ctx.Err()
			})
			// Thaw releases the source at once under the canceled context of Do.
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Errorf("elapsed %v, want at most 1s", elapsed)
			}
			want := []string{PhasePre, freezePhase, phaseWork, thawPhase, PhasePost}
			if got := readLines(t, out); !slices.Equal(got, want) {
				t.Errorf("phases = %v, want %v", got, want)
			}
			if f.thawLive || f.thawCtx.Value(doKey{}) == nil || f.thawCtx.Err() == nil {
				t.Error("Thaw context: want the canceled context of Do")
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Do() error = %v, want context.Canceled in it", err)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("Do() error = %v, want %v in it", err, tt.wantIs)
			}
			if tt.wantErr != "" && strings.Count(err.Error(), tt.wantErr) != 1 {
				t.Errorf("Do() error = %v, want %q in it once", err, tt.wantErr)
			}
			if tt.wantErr == "" && strings.Contains(err.Error(), "freezer phase") {
				t.Errorf("Do() error = %v, want no error of the freezer", err)
			}
			if err != nil && strings.Contains(err.Error(), freezerSecret) {
				t.Errorf("Do() error = %q, want the secret masked", err)
			}
			if order := endsOrder(t, log); !slices.Equal(order, tt.wantOrder) {
				t.Errorf("records = %v, want %v", order, tt.wantOrder)
			}
			if tt.wantFailed {
				record := log.records(t, "freezer failed")[0]
				checkScope(t, record)
				if record["phase"] != thawPhase {
					t.Errorf("freezer failed record = %v, want the phase thaw", record)
				}
			}
		})
	}
}

func TestGuard_Do_freezerCancelFreeze(t *testing.T) {
	requirePrograms(t, "sh")
	type fields struct {
		freezePause time.Duration
		freezeErr   error
		gate        bool
	}
	tests := []struct {
		name       string
		fields     fields
		wantPhases []string
		wantIs     error
		wantErr    string
		wantOrder  []string
	}{
		{name: "freeze cut by the cancellation",
			fields:     fields{freezePause: 2 * time.Second},
			wantPhases: []string{PhasePre, freezePhase, PhasePost},
			wantIs:     context.Canceled,
			wantErr:    "freezer phase freeze: freeze cut: context canceled"},
		{name: "failure of freeze after the cancellation", fields: fields{
			freezePause: 2 * time.Second, freezeErr: errFreeze},
			wantPhases: []string{PhasePre, freezePhase, PhasePost}, wantIs: errFreeze,
			wantErr:   "freezer phase freeze: freeze failed: " + maskedText,
			wantOrder: []string{"freezer failed"}},
		{name: "freeze that succeeds after the cancellation", fields: fields{gate: true},
			wantPhases: []string{PhasePre, freezePhase, phaseWork, thawPhase, PhasePost},
			wantIs:     context.Canceled,
			wantOrder:  []string{"freezer frozen", "freeze window", "freezer thawed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			log := newRecordLog()
			entered := make(chan string, 2)
			var gate chan struct{}
			if tt.fields.gate {
				gate = make(chan struct{})
			}
			f := &phaseFreezer{t: t, out: out, freezePause: tt.fields.freezePause,
				freezeErr: tt.fields.freezeErr, entered: entered, freezeGate: gate}
			g := endsGuard(t, log, f, true)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			canceled := make(chan struct{})
			go func() {
				defer close(canceled)
				// Without Freeze in 5 s the test fails on the phases.
				if receive(entered, freezePhase) {
					cancel()
				}
				if gate != nil {
					close(gate)
				}
			}()
			err := g.Do(ctx, func(ctx context.Context, _ func(context.Context) error) error {
				markLine(t, out, phaseWork)
				return ctx.Err()
			})
			<-canceled
			if got := readLines(t, out); !slices.Equal(got, tt.wantPhases) {
				t.Errorf("phases = %v, want %v", got, tt.wantPhases)
			}
			if !errors.Is(err, tt.wantIs) {
				t.Errorf("Do() error = %v, want %v in it", err, tt.wantIs)
			}
			if tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr) {
				t.Errorf("Do() error = %v, want %q", err, tt.wantErr)
			}
			if order := endsOrder(t, log); !slices.Equal(order, tt.wantOrder) {
				t.Errorf("records = %v, want %v", order, tt.wantOrder)
			}
		})
	}
}

func TestGuard_Do_freezerProviderCanceled(t *testing.T) {
	requirePrograms(t, "sh")
	errSession := fmt.Errorf("session: %w", context.Canceled)
	type fields struct {
		freezeErr error
		thawErr   error
	}
	tests := []struct {
		name       string
		fields     fields
		wantPhases []string
		wantPhase  string
		wantErr    string
		wantOrder  []string
	}{
		{name: "freeze canceled by the provider", fields: fields{freezeErr: errSession},
			wantPhases: []string{PhasePre, freezePhase, PhasePost}, wantPhase: freezePhase,
			wantErr:   "freezer phase freeze: session: context canceled",
			wantOrder: []string{"freezer failed"}},
		{name: "thaw canceled by the provider", fields: fields{thawErr: errSession},
			wantPhases: []string{PhasePre, freezePhase, phaseWork, thawPhase, PhasePost},
			wantPhase:  thawPhase,
			wantErr:    "freezer phase thaw: session: context canceled",
			wantOrder:  []string{"freezer frozen", "freeze window", "freezer failed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			log := newRecordLog()
			f := &phaseFreezer{t: t, out: out, freezeErr: tt.fields.freezeErr,
				thawErr: tt.fields.thawErr}
			g := endsGuard(t, log, f, true)
			err := g.Do(context.Background(), func(context.Context,
				func(context.Context) error) error {
				markLine(t, out, phaseWork)
				return nil
			})
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("Do() error = %v, want %q", err, tt.wantErr)
			}
			if got := readLines(t, out); !slices.Equal(got, tt.wantPhases) {
				t.Errorf("phases = %v, want %v", got, tt.wantPhases)
			}
			if order := endsOrder(t, log); !slices.Equal(order, tt.wantOrder) {
				t.Fatalf("records = %v, want %v", order, tt.wantOrder)
			}
			record := log.records(t, "freezer failed")[0]
			checkScope(t, record)
			if record["phase"] != tt.wantPhase {
				t.Errorf("freezer failed record = %v, want the phase %s", record,
					tt.wantPhase)
			}
		})
	}
}

func TestGuard_Do_freezerPanic(t *testing.T) {
	requirePrograms(t, "sh")
	type fields struct {
		pre     bool
		thawErr error
	}
	tests := []struct {
		name       string
		fields     fields
		wantPhases []string
		wantOrder  []string
	}{
		{name: "pre, freezer and post", fields: fields{pre: true},
			wantPhases: []string{PhasePre, freezePhase, phaseWork, thawPhase, PhasePost},
			wantOrder:  []string{"freezer frozen", "freeze window", "freezer thawed"}},
		{name: "freezer and post",
			wantPhases: []string{freezePhase, phaseWork, thawPhase, PhasePost},
			wantOrder:  []string{"freezer frozen", "freeze window", "freezer thawed"}},
		{name: "failed thaw", fields: fields{pre: true, thawErr: errThaw},
			wantPhases: []string{PhasePre, freezePhase, phaseWork, thawPhase, PhasePost},
			wantOrder:  []string{"freezer frozen", "freeze window", "freezer failed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			log := newRecordLog()
			g := endsGuard(t, log, &phaseFreezer{t: t, out: out,
				thawErr: tt.fields.thawErr}, tt.fields.pre)
			defer func() {
				if r := recover(); r != "boom" {
					t.Errorf("recover() = %v, want boom", r)
				}
				if got := readLines(t, out); !slices.Equal(got, tt.wantPhases) {
					t.Errorf("phases = %v, want %v", got, tt.wantPhases)
				}
				if order := endsOrder(t, log); !slices.Equal(order, tt.wantOrder) {
					t.Errorf("records = %v, want %v", order, tt.wantOrder)
				}
			}()
			_ = g.Do(context.Background(), func(context.Context,
				func(context.Context) error) error {
				markLine(t, out, phaseWork)
				panic("boom")
			})
			t.Error("Do() returns, want a panic")
		})
	}
}

func TestGuard_Do_freezerReleaseExceeded(t *testing.T) {
	requirePrograms(t, "sh")
	const limit = 200 * time.Millisecond
	tests := []struct {
		name         string
		releaseFirst bool
		thawErr      error
		wantOrder    []string
	}{
		{name: "release, then the limit during thaw", releaseFirst: true,
			wantOrder: []string{"freezer frozen", "freeze window", "freezer thawed"}},
		{name: "limit, then release during thaw", wantOrder: []string{"freezer frozen",
			"freeze window exceeded", "freezer thawed"}},
		{name: "release, then the limit during a failed thaw", releaseFirst: true,
			thawErr: errThaw, wantOrder: []string{"freezer frozen", "freeze window",
				"freezer failed"}},
		{name: "limit, then release during a failed thaw", thawErr: errThaw,
			wantOrder: []string{"freezer frozen", "freeze window exceeded",
				"freezer failed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			log := newRecordLog()
			entered := make(chan string, 2)
			gate := make(chan struct{})
			open := sync.OnceFunc(func() { close(gate) })
			defer open()
			// post ends a while after its mark, so release must wait for its end.
			post := phaseFile(out).hook(t, `sleep 0.05; echo '`+phasePostEnd+`' >> "$1"`)
			g := endsGuard(t, log, &phaseFreezer{t: t, out: out, entered: entered,
				thawGate: gate, thawErr: tt.thawErr}, true, WithMaxFreeze(limit),
				WithPost(post))
			var released error
			var workCanceled, postDone bool
			err := g.Do(context.Background(), func(ctx context.Context,
				release func(context.Context) error) error {
				// The close that holds Thaw at the gate must end before Do returns.
				defer open()
				begin := time.Now()
				done := make(chan error, 1)
				if tt.releaseFirst {
					go func() { done <- release(ctx) }()
					if !receive(entered, thawPhase) {
						return errors.New("no thaw in 5 s")
					}
					// The window opened before begin, so its limit passes while Thaw of
					// release waits at the gate.
					time.Sleep(time.Until(begin.Add(limit * 3 / 2)))
				} else {
					// Thaw of the limit waits at the gate when release comes.
					if !receive(entered, thawPhase) {
						return errors.New("no thaw in 5 s")
					}
					go func() { done <- release(ctx) }()
					// release reaches the close that Thaw of the limit holds: two
					// goroutines are inside the close.
					if !waitFor(func() bool { return closingGoroutines() == 2 }) {
						return errors.New("no release in the close in 5 s")
					}
				}
				select {
				case <-done:
					t.Error("release returns before the end of Thaw")
				default:
				}
				open()
				select {
				case released = <-done:
				case <-time.After(5 * time.Second):
					return errors.New("no end of release in 5 s")
				}
				postDone = countLines(t, out, phasePostEnd) == 1
				workCanceled = ctx.Err() != nil
				markLine(t, out, phaseWork)
				return nil
			})
			want := []string{PhasePre, freezePhase, thawPhase, PhasePost, phasePostEnd,
				phaseWork}
			if got := readLines(t, out); !slices.Equal(got, want) {
				t.Errorf("phases = %v, want %v", got, want)
			}
			if !postDone {
				t.Error("release returns before the end of post")
			}
			if order := endsOrder(t, log); !slices.Equal(order, tt.wantOrder) {
				t.Errorf("records = %v, want %v", order, tt.wantOrder)
			}
			if tt.thawErr != nil {
				// Both ends get the one result of the close: the error of release itself
				// is in the error of Do.
				if !errors.Is(released, tt.thawErr) || !errors.Is(err, released) {
					t.Errorf("release() = %v, Do() error = %v, want %v of release in Do",
						released, err, tt.thawErr)
				}
			} else if released != nil {
				t.Errorf("release() = %v, want nil", released)
			}
			if tt.releaseFirst {
				if (tt.thawErr == nil && err != nil) || workCanceled {
					t.Errorf("Do() error = %v, work canceled %v, want nil and the work "+
						"left alone", err, workCanceled)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "exceeded max_freeze 200ms") ||
				!workCanceled {
				t.Errorf("Do() error = %v, work canceled %v, want the overrun and the "+
					"canceled work", err, workCanceled)
			}
		})
	}
}

func TestGuard_Do_freezerReleaseCancel(t *testing.T) {
	requirePrograms(t, "sh")
	out := outFile(t)
	log := newRecordLog()
	entered := make(chan string, 2)
	gate := make(chan struct{})
	open := sync.OnceFunc(func() { close(gate) })
	defer open()
	f := &phaseFreezer{t: t, out: out, entered: entered, thawGate: gate}
	g := endsGuard(t, log, f, true, WithPost(markedPost(t, out)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	opened := make(chan time.Time, 1)
	err := g.Do(ctx, func(ctx context.Context, release func(context.Context) error) error {
		go func() { done <- release(ctx) }()
		if !receive(entered, thawPhase) {
			open()
			return errors.New("no thaw in 5 s")
		}
		// The work returns without the end of release, while Thaw waits at the gate
		// that only the goroutine below opens.
		cancel()
		go func() {
			time.Sleep(100 * time.Millisecond)
			opened <- time.Now()
			open()
		}()
		markLine(t, out, phaseWork)
		return ctx.Err()
	})
	returned := time.Now()
	want := []string{PhasePre, freezePhase, phaseWork, thawPhase, PhasePost, phasePostEnd}
	if got := readLines(t, out); !slices.Equal(got, want) {
		t.Errorf("phases = %v, want %v", got, want)
	}
	select {
	case openedAt := <-opened:
		if returned.Before(openedAt) {
			t.Error("Do returns before the gate of Thaw opens")
		}
	case <-time.After(5 * time.Second):
		t.Error("the gate did not open in 5 s")
	}
	select {
	case released := <-done:
		if released != nil {
			t.Errorf("release() = %v, want nil", released)
		}
	case <-time.After(5 * time.Second):
		t.Error("no end of release in 5 s")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Do() error = %v, want context.Canceled in it", err)
	}
	wantOrder := []string{"freezer frozen", "freeze window", "freezer thawed"}
	if order := endsOrder(t, log); !slices.Equal(order, wantOrder) {
		t.Errorf("records = %v, want %v", order, wantOrder)
	}
}

func TestGuard_Do_freezerReleaseAfterCancel(t *testing.T) {
	requirePrograms(t, "sh")
	out := outFile(t)
	log := newRecordLog()
	f := &phaseFreezer{t: t, out: out}
	g := endsGuard(t, log, f, true, WithPost(markedPost(t, out)))
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(),
		doKey{}, true))
	defer cancel()
	var released error
	err := g.Do(ctx, func(ctx context.Context, release func(context.Context) error) error {
		cancel()
		released = release(ctx)
		markLine(t, out, phaseWork)
		return ctx.Err()
	})
	if released != nil {
		t.Errorf("release() = %v, want nil", released)
	}
	want := []string{PhasePre, freezePhase, thawPhase, PhasePost, phasePostEnd, phaseWork}
	if got := readLines(t, out); !slices.Equal(got, want) {
		t.Errorf("phases = %v, want %v", got, want)
	}
	if f.thawLive || f.thawCtx.Value(doKey{}) == nil || f.thawCtx.Err() == nil {
		t.Error("Thaw context: want the canceled context of Do")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Do() error = %v, want context.Canceled in it", err)
	}
	wantOrder := []string{"freezer frozen", "freeze window", "freezer thawed"}
	if order := endsOrder(t, log); !slices.Equal(order, wantOrder) {
		t.Errorf("records = %v, want %v", order, wantOrder)
	}
}

func TestGuard_Do_freezerSlowThaw(t *testing.T) {
	requirePrograms(t, "sh")
	const limit, hold = time.Second, 50 * time.Millisecond
	const handlerDelay, thawPause = 150 * time.Millisecond, 2 * time.Second
	log := newRecordLog()
	// The slow record of the window separates the two measures: the length of the
	// record of the window ends before it, the length of the record of Thaw after it.
	log.logger = slog.New(slowHandler{Handler: log.logger.Handler(),
		msg: "freeze window", delay: handlerDelay})
	g := endsGuard(t, log, &phaseFreezer{t: t, out: outFile(t), thawPause: thawPause},
		true, WithMaxFreeze(limit))
	err := g.Do(context.Background(), func(context.Context,
		func(context.Context) error) error {
		time.Sleep(hold)
		return nil
	})
	if err != nil {
		t.Errorf("Do() error = %v, want nil", err)
	}
	want := []string{"freezer frozen", "freeze window", "freezer thawed"}
	if order := endsOrder(t, log); !slices.Equal(order, want) {
		t.Fatalf("records = %v, want %v", order, want)
	}
	window, ok := log.records(t, "freeze window")[0]["freeze_ms"].(float64)
	if !ok || window < float64(hold.Milliseconds()) ||
		window >= float64(limit.Milliseconds()) {
		t.Errorf("freeze window freeze_ms = %v, want from %d to less than %d", window,
			hold.Milliseconds(), limit.Milliseconds())
	}
	thawed, ok := log.records(t, "freezer thawed")[0]["freeze_ms"].(float64)
	if !ok || thawed < window+float64(handlerDelay.Milliseconds()) ||
		thawed >= float64(thawPause.Milliseconds()) {
		t.Errorf("freezer thawed freeze_ms = %v, want from %v to less than %d", thawed,
			window+float64(handlerDelay.Milliseconds()), thawPause.Milliseconds())
	}
}
