// cspell:ignore doub

package hook

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// renewInterval is the interval of renewal of the tests; renewTimeout is less than it.
const (
	renewInterval = 100 * time.Millisecond
	renewTimeout  = 80 * time.Millisecond
)

// unsetEnv removes the variables from the environment of the process for the test, so
// that a hook that reads a short name does not get a value of the caller.
func unsetEnv(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		// Setenv registers the restoration of the old value.
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

// waitFor calls cond every 10 ms until it is true or 5 s pass and reports the result.
func waitFor(cond func() bool) bool {
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

// countLines returns the number of the lines of the file at path that equal line.
func countLines(t *testing.T, path, line string) int {
	t.Helper()
	n := 0
	for _, got := range readLines(t, path) {
		if got == line {
			n++
		}
	}
	return n
}

// waitRenews returns a work that waits for count renew calls in the phase file out.
func waitRenews(t *testing.T, out string, count int) Work {
	return func(context.Context, func(context.Context) error) error {
		if !waitFor(func() bool { return countLines(t, out, PhaseRenew) >= count }) {
			return fmt.Errorf("fewer than %d renew calls in 5 s", count)
		}
		return nil
	}
}

// checkRenewPhases reports the phases that are not pre, at least least renew and post.
func checkRenewPhases(t *testing.T, got []string, least int) {
	t.Helper()
	ok := len(got) >= least+2 && got[0] == PhasePre && got[len(got)-1] == PhasePost
	if ok {
		for _, phase := range got[1 : len(got)-1] {
			ok = ok && phase == PhaseRenew
		}
	}
	if !ok {
		t.Errorf("phases = %v, want pre, at least %d renew and post", got, least)
	}
}

func TestGuard_Do_renewInterval(t *testing.T) {
	requirePrograms(t, "sh")
	type args struct {
		preBody string
		renew   bool
		every   time.Duration
		timeout time.Duration
	}
	tests := []struct {
		name       string
		args       args
		wantRenew  bool
		wantSkip   bool
		wantErr    string
		wantPhases []string
	}{
		{name: "renew-every of pre", args: args{
			preBody: "echo '::mega-doub::renew-every 100ms'", renew: true,
			timeout: renewTimeout}, wantRenew: true},
		{name: "every of renew", args: args{renew: true, every: renewInterval,
			timeout: renewTimeout}, wantRenew: true},
		{name: "renew-every of pre over every", args: args{
			preBody: "echo '::mega-doub::renew-every 100ms'", renew: true, every: time.Hour,
			timeout: renewTimeout}, wantRenew: true},
		{name: "no interval", args: args{renew: true},
			wantErr:    "pre hook: renew hook without an interval",
			wantPhases: []string{PhasePre, PhasePost}},
		{name: "renew-every without renew", args: args{
			preBody: "echo '::mega-doub::renew-every 1m'"},
			wantErr:    "pre hook: renew-every 1m0s without a renew hook",
			wantPhases: []string{PhasePre, PhasePost}},
		{name: "default timeout of every", args: args{renew: true, every: time.Minute},
			wantErr:    "pre hook: renew timeout 1m0s is not less than the interval 1m0s",
			wantPhases: []string{PhasePre, PhasePost}},
		{name: "timeout over renew-every", args: args{
			preBody: "echo '::mega-doub::renew-every 50ms'", renew: true,
			timeout: renewTimeout},
			wantErr:    "pre hook: renew timeout 80ms is not less than the interval 50ms",
			wantPhases: []string{PhasePre, PhasePost}},
		{name: "skip before the interval", args: args{preBody: `
echo '::mega-doub::renew-every 1m'
echo '::mega-doub::skip later'`},
			wantSkip: true, wantPhases: []string{PhasePre, PhasePost}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			opts := []Option{WithPre(phaseFile(out).hook(t, tt.args.preBody)),
				WithPost(phaseFile(out).hook(t, ""))}
			if tt.args.renew {
				renew := phaseFile(out).hook(t, "")
				renew.Every, renew.Timeout = tt.args.every, tt.args.timeout
				opts = append(opts, WithRenew(renew))
			}
			g, err := NewGuard(append(baseOptions(newRecordLog()), opts...)...)
			if err != nil {
				t.Fatal(err)
			}
			worked := false
			err = g.Do(context.Background(), func(ctx context.Context,
				release func(context.Context) error) error {
				worked = true
				return waitRenews(t, out, 2)(ctx, release)
			})
			var skip *source.SkipError
			switch {
			case tt.wantSkip:
				if !errors.As(err, &skip) || skip.Reason != "later" {
					t.Errorf("Do() error = %v, want the skip later", err)
				}
			case tt.wantErr != "":
				if err == nil || err.Error() != tt.wantErr {
					t.Errorf("Do() error = %v, want %q", err, tt.wantErr)
				}
			case err != nil:
				t.Errorf("Do() error = %v, want nil", err)
			}
			if worked != tt.wantRenew {
				t.Errorf("work called = %v, want %v", worked, tt.wantRenew)
			}
			got := readLines(t, out)
			if tt.wantRenew {
				checkRenewPhases(t, got, 2)
				return
			}
			if !slices.Equal(got, tt.wantPhases) {
				t.Errorf("phases = %v, want %v", got, tt.wantPhases)
			}
		})
	}
}

func TestGuard_Do_renewCount(t *testing.T) {
	requirePrograms(t, "sh")
	out := outFile(t)
	renew := phaseFile(out).hook(t, "")
	renew.Every, renew.Timeout = renewInterval, renewTimeout
	log := newRecordLog()
	g, err := NewGuard(append(baseOptions(log), WithPre(phaseFile(out).hook(t, "")),
		WithRenew(renew), WithPost(phaseFile(out).hook(t, "")))...)
	if err != nil {
		t.Fatal(err)
	}
	err = g.Do(context.Background(), func(context.Context,
		func(context.Context) error) error {
		time.Sleep(time.Second)
		return nil
	})
	if err != nil {
		t.Fatalf("Do() error = %v, want nil", err)
	}
	got := readLines(t, out)
	checkRenewPhases(t, got, 3)
	records := log.records(t, "freeze window")
	if len(records) != 1 {
		t.Fatalf("freeze window records = %v, want one", records)
	}
	// The calls lie on the grid of the interval inside the window.
	limit := int(records[0]["freeze_ms"].(float64))/int(renewInterval.Milliseconds()) + 1
	if renews := len(got) - 2; renews > limit {
		t.Errorf("renew calls = %d, want at most %d", renews, limit)
	}
}

func TestGuard_Do_renewSet(t *testing.T) {
	requirePrograms(t, "sh")
	unsetEnv(t, "N")
	out := outFile(t)
	counter := outFile(t)
	const record = `printf '%s %s\n' "$MEGA_DOUB_PHASE" "$N" >> "$1"`
	local := func(body string) Hook {
		return Hook{Command: []string{script(t, record+"\n"+body), out, counter},
			RunOn: RunOnLocal}
	}
	renew := local(`n=$(($(cat "$2" 2>/dev/null || echo 0) + 1))
echo "$n" > "$2"
echo "::mega-doub::set N=$n"`)
	renew.Every, renew.Timeout = renewInterval, renewTimeout
	g, err := NewGuard(append(baseOptions(newRecordLog()), WithPre(local("")),
		WithRenew(renew), WithPost(local("")))...)
	if err != nil {
		t.Fatal(err)
	}
	err = g.Do(context.Background(), func(context.Context,
		func(context.Context) error) error {
		if !waitFor(func() bool { return len(readLines(t, out)) >= 3 }) {
			return errors.New("fewer than 2 renew calls in 5 s")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Do() error = %v, want nil", err)
	}
	got := readLines(t, out)
	for i := range got {
		got[i] = strings.TrimSpace(got[i])
	}
	renews := len(got) - 2
	// The close of the window may cancel the last call, which then sets nothing.
	n := g.Vars()["N"]
	if renews < 2 || n != setValue(renews) && n != setValue(renews-1) {
		t.Fatalf("calls = %q and N = %q, want at least 2 renew calls that set N", got, n)
	}
	want := []string{PhasePre}
	for i := range renews {
		want = append(want, strings.TrimSpace(PhaseRenew+" "+setValue(i)))
	}
	want = append(want, PhasePost+" "+n)
	if !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

// setValue returns the value of N after n renew calls, empty for none.
func setValue(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprint(n)
}

func TestGuard_Do_renewFailClosed(t *testing.T) {
	requirePrograms(t, "sh")
	type args struct {
		skip bool
	}
	tests := []struct {
		name    string
		args    args
		wantErr error
	}{
		{name: "post before the end of work", wantErr: errWork},
		{name: "skip of work after the failure", args: args{skip: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			renew := phaseFile(out).hook(t, "exit 5")
			renew.Every, renew.Timeout = renewInterval, renewTimeout
			log := newRecordLog()
			g, err := NewGuard(append(baseOptions(log),
				WithPre(phaseFile(out).hook(t, "")), WithRenew(renew),
				WithPost(phaseFile(out).hook(t, "")))...)
			if err != nil {
				t.Fatal(err)
			}
			err = g.Do(context.Background(), func(ctx context.Context,
				_ func(context.Context) error) error {
				// Post does not wait for the work that ignores the cancellation.
				if !waitFor(func() bool { return countLines(t, out, PhasePost) == 1 }) {
					return errors.New("no post in 5 s")
				}
				if ctx.Err() == nil {
					t.Error("work context is not canceled at post")
				}
				if tt.args.skip {
					return &source.SkipError{Reason: "empty"}
				}
				return errWork
			})
			if err == nil || !strings.Contains(err.Error(), "renew hook: ") ||
				!strings.Contains(err.Error(), "exit code 5") {
				t.Errorf("Do() error = %v, want the renew failure", err)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("Do() error = %v, want %v in it", err, tt.wantErr)
			}
			var skip *source.SkipError
			if errors.As(err, &skip) {
				t.Errorf("Do() error = %v matches a skip", err)
			}
			if got := readLines(t, out); !slices.Equal(got,
				[]string{PhasePre, PhaseRenew, PhasePost}) {
				t.Errorf("phases = %v, want pre, renew and post", got)
			}
			records := log.records(t, "lease renewal failed")
			if len(records) != 1 || records[0]["level"] != "ERROR" ||
				records[0]["target"] != testScope.Target ||
				!strings.Contains(fmt.Sprint(records[0]["error"]), "exit code 5") {
				t.Errorf("lease renewal failed records = %v, want one error", records)
			}
			if got := log.records(t, "freeze window"); len(got) != 1 {
				t.Errorf("freeze window records = %v, want one", got)
			}
			if got := log.records(t, "freeze window exceeded"); len(got) != 0 {
				t.Errorf("freeze window exceeded records = %v, want none", got)
			}
		})
	}
}

// callStub is a transport that runs no program and keeps the start of each call by the
// phase and the end of pre. A renew call runs behave; the other phases succeed.
type callStub struct {
	sshStub
	behave  func(ctx context.Context) error
	started chan struct{}
	once    sync.Once

	mu     sync.Mutex
	starts map[string][]time.Time
	preEnd time.Time
}

// newCallStub returns a stub whose renew calls run behave.
func newCallStub(behave func(ctx context.Context) error) *callStub {
	return &callStub{behave: behave, started: make(chan struct{}),
		starts: map[string][]time.Time{}}
}

// Kind implements transport.Transport.
func (s *callStub) Kind() string {
	return transport.KindLocal
}

// Run implements transport.Transport.
func (s *callStub) Run(ctx context.Context, c transport.Cmd) error {
	phase, _ := envValue(c.Env, "MEGA_DOUB_PHASE")
	s.mu.Lock()
	s.starts[phase] = append(s.starts[phase], time.Now())
	s.mu.Unlock()
	switch phase {
	case PhasePre:
		s.mu.Lock()
		s.preEnd = time.Now()
		s.mu.Unlock()
	case PhaseRenew:
		s.once.Do(func() { close(s.started) })
		return s.behave(ctx)
	}
	return nil
}

// calls returns the starts of the calls of the phase and the end of pre.
func (s *callStub) calls(phase string) (starts []time.Time, preEnd time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.starts[phase]), s.preEnd
}

// count returns the number of the calls of the phase.
func (s *callStub) count(phase string) int {
	starts, _ := s.calls(phase)
	return len(starts)
}

// stubGuard returns a guard whose hooks all run by stub; renew has the interval every
// and a timeout less than it.
func stubGuard(t *testing.T, log *recordLog, stub *callStub, every time.Duration,
	opts ...Option) *Guard {
	t.Helper()
	hook := Hook{Command: []string{"stub"}}
	renew := Hook{Command: []string{"stub"}, Every: every, Timeout: every * 9 / 10}
	opts = append(append(baseOptions(log), WithTargetTransport(stub), WithPre(hook),
		WithRenew(renew), WithPost(hook)), opts...)
	g, err := NewGuard(opts...)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestGuard_Do_renewRetriesFit(t *testing.T) {
	// An attempt takes 60 ms and fails; the call has 300 ms and a timeout of 200 ms.
	stub := newCallStub(func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(60 * time.Millisecond):
			return &transport.ExitError{Path: "stub", Code: 1}
		}
	})
	renew := Hook{Command: []string{"stub"}, Every: 300 * time.Millisecond,
		Timeout: 200 * time.Millisecond, Retries: 1000}
	log := newRecordLog()
	r := fastRetry()
	r.MaxRetriesTime = 10 * time.Second
	hook := Hook{Command: []string{"stub"}}
	g, err := NewGuard(append(baseOptions(log), WithRetry(r), WithTargetTransport(stub),
		WithPre(hook), WithRenew(renew), WithPost(hook))...)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = g.Do(context.Background(), func(ctx context.Context,
		_ func(context.Context) error) error {
		select {
		case <-ctx.Done():
		case <-time.After(15 * time.Second):
		}
		return nil
	})
	// Without the bound of the interval the retries would last the budget of 10 s.
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("Do() took %s, want the retries within the interval", elapsed)
	}
	if err == nil || !strings.Contains(err.Error(), "exit code 1") {
		t.Errorf("Do() error = %v, want the renew failure", err)
	}
	var levels []string
	for _, rec := range log.records(t, "hook failed") {
		if rec["phase"] == PhaseRenew {
			levels = append(levels, rec["level"].(string))
		}
	}
	if len(levels) < 2 || levels[len(levels)-1] != "ERROR" ||
		slices.Contains(levels[:len(levels)-1], "ERROR") {
		t.Errorf("levels of renew hook failed = %v, want warnings and one last error",
			levels)
	}
	// An attempt starts only when its timeout fits in the rest of the call: at most
	// 100 ms after the first one, and 40 ms are left for the scheduler.
	starts, _ := stub.calls(PhaseRenew)
	for i, at := range starts {
		if at.Sub(starts[0]) > 140*time.Millisecond {
			t.Errorf("attempt %d started %v after the first, want within 140 ms: %v",
				i, at.Sub(starts[0]), starts)
		}
	}
	if len(starts) < 2 {
		t.Errorf("attempts = %d, want retries", len(starts))
	}
}

func TestGuard_Do_renewGrid(t *testing.T) {
	const every = 200 * time.Millisecond
	// A call lasts 150 ms: a moment of the grid never passes during the wait of the next.
	stub := newCallStub(func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
			return nil
		}
	})
	g := stubGuard(t, newRecordLog(), stub, every)
	err := g.Do(context.Background(), func(context.Context,
		func(context.Context) error) error {
		if !waitFor(func() bool { return stub.count(PhaseRenew) >= 4 }) {
			return errors.New("fewer than 4 renew calls in 5 s")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Do() error = %v, want nil", err)
	}
	starts, preEnd := stub.calls(PhaseRenew)
	for i, at := range starts {
		offset := at.Sub(preEnd)
		// The first call is one interval after pre, not at once.
		if i == 0 && offset < every-10*time.Millisecond {
			t.Errorf("first call %v after pre, want one interval of %v", offset, every)
		}
		// A call lies near a moment of the grid, not one interval after the previous
		// call ended; the late start of a timer may take half of an interval.
		if offset%every > every/2 {
			t.Errorf("call %d at %v after pre is off the grid of %v", i, offset, every)
		}
	}
}

func TestGuard_Do_renewIgnoresCancel(t *testing.T) {
	// Calls end at once, so that several of them follow the cancellation.
	stub := newCallStub(func(context.Context) error { return nil })
	g := stubGuard(t, newRecordLog(), stub, renewInterval)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := g.Do(ctx, func(context.Context, func(context.Context) error) error {
		if !waitFor(func() bool { return stub.count(PhaseRenew) >= 1 }) {
			return errors.New("no renew call in 5 s")
		}
		cancel()
		// The work still runs, so the lease must go on.
		before := stub.count(PhaseRenew)
		if !waitFor(func() bool { return stub.count(PhaseRenew) >= before+2 }) {
			return errors.New("no renew calls after the cancellation of Do in 5 s")
		}
		return nil
	})
	if err != nil {
		t.Errorf("Do() error = %v, want nil", err)
	}
	if got := stub.count(PhasePost); got != 1 {
		t.Errorf("post calls = %d, want 1", got)
	}
}

func TestGuard_Do_renewForeignCanceled(t *testing.T) {
	// The transport fails with context.Canceled while the context of the call lives.
	stub := newCallStub(func(context.Context) error {
		return fmt.Errorf("stub: %w", context.Canceled)
	})
	log := newRecordLog()
	g := stubGuard(t, log, stub, renewInterval)
	err := g.Do(context.Background(), func(ctx context.Context,
		_ func(context.Context) error) error {
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			return errors.New("work is not canceled in 5 s")
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "renew hook: ") ||
		!errors.Is(err, context.Canceled) {
		t.Errorf("Do() error = %v, want the renew failure", err)
	}
	if records := log.records(t, "lease renewal failed"); len(records) != 1 ||
		records[0]["level"] != "ERROR" {
		t.Errorf("lease renewal failed records = %v, want one error", records)
	}
	if got := stub.count(PhasePost); got != 1 {
		t.Errorf("post calls = %d, want 1", got)
	}
}

// lagStub returns the behavior of a renew call that waits for its cancellation and
// returns lag after it.
func lagStub(lag time.Duration) *callStub {
	return newCallStub(func(ctx context.Context) error {
		<-ctx.Done()
		time.Sleep(lag)
		return ctx.Err()
	})
}

func TestGuard_Do_renewCloseExceeds(t *testing.T) {
	type args struct {
		lag     time.Duration
		release bool
	}
	tests := []struct {
		name         string
		args         args
		wantExceeded bool
	}{
		{name: "release, renew returns after the limit", args: args{
			lag: 400 * time.Millisecond, release: true}, wantExceeded: true},
		{name: "end of work, renew returns after the limit", args: args{
			lag: 400 * time.Millisecond}, wantExceeded: true},
		{name: "release, renew returns at once", args: args{release: true}},
		{name: "end of work, renew returns at once"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := lagStub(tt.args.lag)
			log := newRecordLog()
			// The renew call starts at 100 ms and the window closes before the limit.
			g := stubGuard(t, log, stub, renewInterval,
				WithMaxFreeze(300*time.Millisecond))
			err := g.Do(context.Background(), func(ctx context.Context,
				release func(context.Context) error) error {
				select {
				case <-stub.started:
				case <-time.After(10 * time.Second):
					return errors.New("no renew call in 10 s")
				}
				if tt.args.release {
					return release(ctx)
				}
				return nil
			})
			exceeded := log.records(t, "freeze window exceeded")
			normal := log.records(t, "freeze window")
			if !tt.wantExceeded {
				if err != nil || len(exceeded) != 0 || len(normal) != 1 {
					t.Errorf("Do() = %v, exceeded %v, normal %v, want nil, none, one",
						err, exceeded, normal)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "exceeded max_freeze 300ms") {
				t.Errorf("Do() error = %v, want the overrun", err)
			}
			if len(exceeded) != 1 || len(normal) != 0 {
				t.Fatalf("exceeded %v, normal %v, want one, none", exceeded, normal)
			}
			if ms, _ := exceeded[0]["freeze_ms"].(float64); ms < 300 {
				t.Errorf("freeze_ms = %v, want at least 300", ms)
			}
			if got := stub.count(PhasePost); got != 1 {
				t.Errorf("post calls = %d, want 1", got)
			}
		})
	}
}

// orderStub is a transport that runs no program and keeps the start and the end of each
// call by the phase. A renew call ends 100 ms after the cancellation of its context.
type orderStub struct {
	sshStub
	renewing chan struct{}
	once     sync.Once

	mu     sync.Mutex
	events []string
}

// Kind implements transport.Transport.
func (s *orderStub) Kind() string {
	return transport.KindLocal
}

// Run implements transport.Transport.
func (s *orderStub) Run(ctx context.Context, c transport.Cmd) error {
	phase, _ := envValue(c.Env, "MEGA_DOUB_PHASE")
	s.add("start " + phase)
	if phase == PhaseRenew {
		s.once.Do(func() { close(s.renewing) })
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond)
		s.add("end " + phase)
		return ctx.Err()
	}
	s.add("end " + phase)
	return nil
}

// add keeps one event.
func (s *orderStub) add(event string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

func TestGuard_Do_renewClose(t *testing.T) {
	type args struct {
		release bool
	}
	tests := []struct {
		name string
		args args
	}{
		{name: "release during renew", args: args{release: true}},
		{name: "end of work during renew"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := &orderStub{renewing: make(chan struct{})}
			hook := Hook{Command: []string{"stub"}}
			// The call waits for the cancellation, which comes long before its timeout.
			renew := Hook{Command: []string{"stub"}, Every: time.Second,
				Timeout: 900 * time.Millisecond}
			log := newRecordLog()
			g, err := NewGuard(append(baseOptions(log), WithTargetTransport(stub),
				WithPre(hook), WithRenew(renew), WithPost(hook))...)
			if err != nil {
				t.Fatal(err)
			}
			err = g.Do(context.Background(), func(ctx context.Context,
				release func(context.Context) error) error {
				select {
				case <-stub.renewing:
				case <-time.After(10 * time.Second):
					return errors.New("no renew call in 10 s")
				}
				if tt.args.release {
					return release(ctx)
				}
				return nil
			})
			if err != nil {
				t.Errorf("Do() error = %v, want nil", err)
			}
			want := []string{"start pre", "end pre", "start renew", "end renew",
				"start post", "end post"}
			stub.mu.Lock()
			got := slices.Clone(stub.events)
			stub.mu.Unlock()
			if !slices.Equal(got, want) {
				t.Errorf("events = %q, want %q", got, want)
			}
			for _, msg := range []string{"hook failed", "lease renewal failed"} {
				if records := log.records(t, msg); len(records) != 0 {
					t.Errorf("%s records = %v, want none", msg, records)
				}
			}
		})
	}
}

func Test_window_renew(t *testing.T) {
	requirePrograms(t, "sh")
	out := outFile(t)
	renew := phaseFile(out).hook(t, "")
	renew.Every, renew.Timeout = 10*time.Second, renewTimeout
	g, err := NewGuard(append(baseOptions(newRecordLog()),
		WithPre(phaseFile(out).hook(t, "")), WithRenew(renew))...)
	if err != nil {
		t.Fatal(err)
	}
	// The loop starts one and a half intervals after the end of pre, as after a slow
	// update of the marker; the first moment is due, the next one is 5 s away.
	w := &window{guard: g, ctx: context.Background(), frozen: true,
		start: time.Now().Add(-15 * time.Second), every: 10 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	begin := time.Now()
	go func() {
		done <- w.renew(ctx)
	}()
	called := waitFor(func() bool { return countLines(t, out, PhaseRenew) == 1 })
	elapsed := time.Since(begin)
	cancel()
	if err := <-done; err != nil {
		t.Errorf("renew() = %v, want nil", err)
	}
	if !called || elapsed > 2500*time.Millisecond {
		t.Errorf("first renew call after %v (called %v), want at once", elapsed, called)
	}
}

func Test_window_run(t *testing.T) {
	requirePrograms(t, "sh")
	out := outFile(t)
	renew := phaseFile(out).hook(t, "")
	renew.Every, renew.Timeout = renewInterval, renewTimeout
	log := newRecordLog()
	g, err := NewGuard(append(baseOptions(log), WithPre(phaseFile(out).hook(t, "")),
		WithRenew(renew), WithPost(phaseFile(out).hook(t, "")),
		WithMaxFreeze(time.Second))...)
	if err != nil {
		t.Fatal(err)
	}
	// The update of the marker after pre outlasted max_freeze.
	w := &window{guard: g, ctx: context.Background(), frozen: true,
		start: time.Now().Add(-2 * time.Second), every: renewInterval}
	worked := false
	err = w.run(func(context.Context, func(context.Context) error) error {
		worked = true
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "exceeded max_freeze 1s") {
		t.Errorf("run() error = %v, want the overrun", err)
	}
	if worked {
		t.Error("work runs after the window is used up")
	}
	if got := readLines(t, out); !slices.Equal(got, []string{PhasePost}) {
		t.Errorf("phases = %v, want only post", got)
	}
	if got := log.records(t, "freeze window exceeded"); len(got) != 1 {
		t.Errorf("freeze window exceeded records = %v, want one", got)
	}
}

func TestGuard_limit(t *testing.T) {
	type args struct {
		maxFreeze time.Duration
		renew     bool
	}
	tests := []struct {
		name string
		args args
		want time.Duration
	}{
		{name: "zero without renew", want: 0},
		{name: "zero with renew", args: args{renew: true}, want: time.Hour},
		{name: "negative with renew", args: args{maxFreeze: -1, renew: true}, want: 0},
		{name: "positive with renew", args: args{maxFreeze: time.Second, renew: true},
			want: time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local := Hook{Command: []string{"true"}, RunOn: RunOnLocal}
			opts := []Option{WithScope(testScope), WithPre(local),
				WithMaxFreeze(tt.args.maxFreeze)}
			if tt.args.renew {
				opts = append(opts, WithRenew(local))
			}
			g, err := NewGuard(opts...)
			if err != nil {
				t.Fatal(err)
			}
			if got := g.limit(); got != tt.want {
				t.Errorf("limit() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGuard_Do_renewAttemptDeadline(t *testing.T) {
	const (
		every   = 400 * time.Millisecond
		timeout = 300 * time.Millisecond
		// delay makes the second attempt start 350 ms after the first one, when only
		// 50 ms of the call are left but the check before the record said 400 ms.
		delay = 350 * time.Millisecond
		slack = 120 * time.Millisecond
	)
	var (
		mu   sync.Mutex
		ends []time.Time
	)
	var calls atomic.Int32
	stub := newCallStub(func(ctx context.Context) error {
		if calls.Add(1) == 1 {
			return &transport.ExitError{Path: "stub", Code: 1}
		}
		<-ctx.Done()
		mu.Lock()
		ends = append(ends, time.Now())
		mu.Unlock()
		return ctx.Err()
	})
	log := newRecordLog()
	// The slow handler of the log delays the start of the next attempt after the check
	// of the deadline.
	var timedOut atomic.Bool
	handler := gateHandler{Handler: log.logger.Handler(), msg: "hook failed",
		wait: delay, timedOut: &timedOut}
	r := fastRetry()
	r.MaxRetriesTime = 10 * time.Second
	hook := Hook{Command: []string{"stub"}}
	renew := Hook{Command: []string{"stub"}, Every: every, Timeout: timeout, Retries: 5}
	g, err := NewGuard(WithScope(testScope), WithLogger(slog.New(handler)),
		WithRetry(r), WithTargetTransport(stub), WithPre(hook), WithRenew(renew),
		WithPost(hook))
	if err != nil {
		t.Fatal(err)
	}
	err = g.Do(context.Background(), func(ctx context.Context,
		_ func(context.Context) error) error {
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			t.Error("work is not canceled in 5 s")
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "renew hook: ") {
		t.Errorf("Do() error = %v, want the renew failure", err)
	}
	// The end of the call by its deadline is a failure, not a cancellation.
	if records := log.records(t, "lease renewal failed"); len(records) != 1 {
		t.Errorf("lease renewal failed records = %v, want one", records)
	}
	starts, _ := stub.calls(PhaseRenew)
	if len(starts) < 2 {
		t.Fatalf("renew attempts = %d, want a retry", len(starts))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ends) == 0 {
		t.Fatal("no attempt waited for its context")
	}
	for _, end := range ends {
		if end.Sub(starts[0]) > every+slack {
			t.Errorf("attempt ended %v after the call start, want within %v", end.Sub(
				starts[0]), every+slack)
		}
	}
}

// releaseStub is a transport whose renew call sets the variable B and returns success
// only after its context ends, as a call that the close of the window finds at its end.
type releaseStub struct {
	sshStub
	started chan struct{}
	once    sync.Once
}

// Run implements transport.Transport.
func (s *releaseStub) Run(ctx context.Context, c transport.Cmd) error {
	if phase, _ := envValue(c.Env, "MEGA_DOUB_PHASE"); phase != PhaseRenew {
		return nil
	}
	if _, err := io.WriteString(c.Stdout, s.line(c)); err != nil {
		return err
	}
	s.once.Do(func() { close(s.started) })
	<-ctx.Done()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ctx.Err()
	}
	return nil
}

// line returns the output of the renew call c, which is its first argument.
func (s *releaseStub) line(c transport.Cmd) string {
	if len(c.Args) > 0 {
		return c.Args[0] + "\n"
	}
	return ""
}

func TestGuard_Do_renewRewriteAtClose(t *testing.T) {
	const (
		closeRelease = "release"
		closeWork    = "end of work"
		closeLimit   = "max_freeze"
	)
	type args struct {
		line    string
		closeBy string
	}
	tests := []struct {
		name string
		args args
		// wantRewrite tells that the rewrite of the marker fails and fails the renewal.
		wantRewrite bool
	}{
		{name: "release, new variable", args: args{line: "::mega-doub::set B=2",
			closeBy: closeRelease}, wantRewrite: true},
		{name: "release, new mask", args: args{line: "::mega-doub::mask hidden-3",
			closeBy: closeRelease}, wantRewrite: true},
		{name: "release, same content", args: args{line: "::mega-doub::warn same",
			closeBy: closeRelease}},
		{name: "end of work, new variable", args: args{line: "::mega-doub::set B=2",
			closeBy: closeWork}, wantRewrite: true},
		{name: "end of work, new mask", args: args{line: "::mega-doub::mask hidden-3",
			closeBy: closeWork}, wantRewrite: true},
		{name: "end of work, same content", args: args{line: "::mega-doub::warn same",
			closeBy: closeWork}},
		{name: "max_freeze, new variable", args: args{line: "::mega-doub::set B=2",
			closeBy: closeLimit}, wantRewrite: true},
		{name: "max_freeze, new mask", args: args{line: "::mega-doub::mask hidden-3",
			closeBy: closeLimit}, wantRewrite: true},
		{name: "max_freeze, same content", args: args{line: "::mega-doub::warn same",
			closeBy: closeLimit}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := &releaseStub{started: make(chan struct{})}
			dir := filepath.Join(t.TempDir(), "hooks")
			path := markerPath(dir, testScope.Target, "")
			log := newRecordLog()
			hook := Hook{Command: []string{"stub"}}
			every, limit := 200*time.Millisecond, time.Duration(0)
			if tt.args.closeBy == closeLimit {
				// The limit comes after the start of the first call and before its
				// timeout, which would fail the call by itself.
				every, limit = 400*time.Millisecond, 600*time.Millisecond
			}
			renew := Hook{Command: []string{"stub", tt.args.line}, Every: every,
				Timeout: every - 10*time.Millisecond}
			opts := append(baseOptions(log), WithMarkerDir(dir),
				WithTargetTransport(stub), WithPre(hook), WithRenew(renew),
				WithPost(hook))
			if tt.args.closeBy == closeLimit {
				opts = append(opts, WithMaxFreeze(limit))
			}
			g, err := NewGuard(opts...)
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
				// A directory in place of the marker fails the rewrite, but not the
				// removal of the marker by post.
				if err := os.Remove(path); err != nil {
					return err
				}
				if err := os.Mkdir(path, 0o700); err != nil {
					return err
				}
				switch tt.args.closeBy {
				case closeRelease:
					return release(ctx)
				case closeLimit:
					select {
					case <-ctx.Done():
					case <-time.After(5 * time.Second):
						return errors.New("work is not canceled in 5 s")
					}
				}
				return nil
			})
			records := log.records(t, "lease renewal failed")
			exceeded := strings.Contains(fmt.Sprint(err), "exceeded max_freeze")
			if tt.args.closeBy == closeLimit != exceeded {
				t.Errorf("Do() error = %v, want the overrun only for max_freeze", err)
			}
			if tt.wantRewrite {
				if err == nil || !strings.Contains(err.Error(), "marker: ") {
					t.Errorf("Do() error = %v, want the failure of the marker", err)
				}
				if len(records) != 1 {
					t.Errorf("lease renewal failed records = %v, want one", records)
				}
			} else if len(records) != 0 || err != nil && !exceeded {
				t.Errorf("Do() error = %v, records %v, want no failure", err, records)
			}
		})
	}
}

// failureStub is a transport whose renew call fails with the foreign error
// context.Canceled although its context lives.
type failureStub struct {
	sshStub
}

// Run implements transport.Transport.
func (failureStub) Run(_ context.Context, c transport.Cmd) error {
	if phase, _ := envValue(c.Env, "MEGA_DOUB_PHASE"); phase == PhaseRenew {
		return fmt.Errorf("stub: %w", context.Canceled)
	}
	return nil
}

// closeHandler runs closeWindow in a goroutine when it gets the record of the last
// failed attempt of renew and holds the record for a time, so that the close of the
// window cancels the renewal before the record is written.
type closeHandler struct {
	slog.Handler
	closeWindow func()
	hold        time.Duration
	once        *sync.Once
}

// Handle implements slog.Handler.
func (h closeHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "hook failed" && r.Level == slog.LevelError {
		h.once.Do(func() {
			go h.closeWindow()
			time.Sleep(h.hold)
		})
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs implements slog.Handler.
func (h closeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

// WithGroup implements slog.Handler.
func (h closeHandler) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

func TestGuard_Do_renewCanceledAfterFailure(t *testing.T) {
	type args struct {
		// release closes the window by release; otherwise the work ends.
		release bool
	}
	tests := []struct {
		name string
		args args
	}{
		{name: "release after the failure", args: args{release: true}},
		{name: "end of work after the failure"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := newRecordLog()
			closing := make(chan struct{})
			var closeOnce sync.Once
			var releaseFn func(context.Context) error
			var releaseMu sync.Mutex
			handler := closeHandler{Handler: log.logger.Handler(),
				hold: 300 * time.Millisecond, once: &sync.Once{}}
			// The work asks for the close when the record of the failure is about to
			// be written; the hold gives the close time to cancel the renewal.
			handler.closeWindow = func() {
				closeOnce.Do(func() { close(closing) })
				releaseMu.Lock()
				fn := releaseFn
				releaseMu.Unlock()
				if tt.args.release && fn != nil {
					_ = fn(context.Background())
				}
			}
			hook := Hook{Command: []string{"stub"}}
			renew := Hook{Command: []string{"stub"}, Every: renewInterval,
				Timeout: renewTimeout}
			g, err := NewGuard(append(baseOptions(log), WithLogger(slog.New(handler)),
				WithTargetTransport(failureStub{}), WithPre(hook), WithRenew(renew),
				WithPost(hook))...)
			if err != nil {
				t.Fatal(err)
			}
			err = g.Do(context.Background(), func(_ context.Context,
				release func(context.Context) error) error {
				releaseMu.Lock()
				releaseFn = release
				releaseMu.Unlock()
				select {
				case <-closing:
				case <-time.After(5 * time.Second):
					return errors.New("no failure of renew in 5 s")
				}
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), "renew hook: ") {
				t.Errorf("Do() error = %v, want the renew failure", err)
			}
			if records := log.records(t, "lease renewal failed"); len(records) != 1 ||
				records[0]["level"] != "ERROR" {
				t.Errorf("lease renewal failed records = %v, want one error", records)
			}
			if records := log.records(t, "hook failed"); len(records) != 1 {
				t.Errorf("hook failed records = %v, want one", records)
			}
		})
	}
}

func TestGuard_Do_renewLimitWhileClosing(t *testing.T) {
	const (
		limit = 300 * time.Millisecond
		lag   = 600 * time.Millisecond
	)
	type args struct {
		// release closes the window early, in a goroutine, as the work waits for its
		// own cancellation.
		release bool
		// workAfter keeps the work running after the release until it ends.
		workAfter time.Duration
		lag       time.Duration
	}
	tests := []struct {
		name         string
		args         args
		wantExceeded bool
	}{
		{name: "release, renew returns after the limit", args: args{release: true,
			lag: lag}, wantExceeded: true},
		{name: "limit by the timer, renew returns after the limit", args: args{lag: lag},
			wantExceeded: true},
		{name: "release, post ends before the limit", args: args{release: true,
			workAfter: limit + 200*time.Millisecond}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := lagStub(tt.args.lag)
			log := newRecordLog()
			g := stubGuard(t, log, stub, renewInterval, WithMaxFreeze(limit))
			var begin time.Time
			var canceledAt time.Duration
			err := g.Do(context.Background(), func(ctx context.Context,
				release func(context.Context) error) error {
				begin = time.Now()
				select {
				case <-stub.started:
				case <-time.After(10 * time.Second):
					return errors.New("no renew call in 10 s")
				}
				if tt.args.release {
					go func() { _ = release(ctx) }()
				}
				if tt.args.workAfter > 0 {
					// Post has ended long before the limit: the work must not be
					// canceled by it.
					time.Sleep(tt.args.workAfter)
					if ctx.Err() != nil {
						return fmt.Errorf("work is canceled: %w", ctx.Err())
					}
					return nil
				}
				select {
				case <-ctx.Done():
					canceledAt = time.Since(begin)
				case <-time.After(5 * time.Second):
					return errors.New("work is not canceled in 5 s")
				}
				return nil
			})
			exceeded := log.records(t, "freeze window exceeded")
			if !tt.wantExceeded {
				if err != nil || len(exceeded) != 0 {
					t.Errorf("Do() = %v, exceeded %v, want nil and none", err, exceeded)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "exceeded max_freeze 300ms") {
				t.Errorf("Do() error = %v, want the overrun", err)
			}
			// The renew call returns at about 100 ms + lag: the work does not wait
			// for it after the limit.
			if canceledAt < limit-20*time.Millisecond ||
				canceledAt > limit+250*time.Millisecond {
				t.Errorf("work canceled after %v, want soon after %v", canceledAt, limit)
			}
			if len(exceeded) != 1 {
				t.Fatalf("exceeded records = %v, want one", exceeded)
			}
			// The length counts up to the start of post, which waits for renew.
			if ms, _ := exceeded[0]["freeze_ms"].(float64); ms < float64((renewInterval +
				tt.args.lag - 50*time.Millisecond).Milliseconds()) {
				t.Errorf("freeze_ms = %v, want the time up to post", ms)
			}
			if got := stub.count(PhasePost); got != 1 {
				t.Errorf("post calls = %d, want 1", got)
			}
		})
	}
}

func TestGuard_Do_renewLimitAfterWorkEnd(t *testing.T) {
	const limit = 300 * time.Millisecond
	tests := []struct {
		name         string
		lag          time.Duration
		wantExceeded bool
	}{
		{name: "renew returns after the limit", lag: 600 * time.Millisecond,
			wantExceeded: true},
		{name: "renew returns at once"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := lagStub(tt.lag)
			log := newRecordLog()
			g := stubGuard(t, log, stub, renewInterval, WithMaxFreeze(limit))
			var begin time.Time
			// A goroutine of the work outlives the return of the work and keeps using
			// its context.
			canceled := make(chan time.Duration, 1)
			err := g.Do(context.Background(), func(ctx context.Context,
				_ func(context.Context) error) error {
				begin = time.Now()
				select {
				case <-stub.started:
				case <-time.After(10 * time.Second):
					return errors.New("no renew call in 10 s")
				}
				go func() {
					<-ctx.Done()
					canceled <- time.Since(begin)
				}()
				return nil
			})
			exceeded := log.records(t, "freeze window exceeded")
			if !tt.wantExceeded {
				if err != nil || len(exceeded) != 0 {
					t.Errorf("Do() = %v, exceeded %v, want nil and none", err, exceeded)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "exceeded max_freeze 300ms") {
				t.Errorf("Do() error = %v, want the overrun", err)
			}
			// The renew call returns at about 100 ms + lag, long after the limit: the
			// context of the work must not wait for it.
			select {
			case at := <-canceled:
				if at < limit-20*time.Millisecond || at > limit+250*time.Millisecond {
					t.Errorf("work canceled after %v, want soon after %v", at, limit)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("work is not canceled in 5 s")
			}
			if len(exceeded) != 1 {
				t.Fatalf("exceeded records = %v, want one", exceeded)
			}
			if ms, _ := exceeded[0]["freeze_ms"].(float64); ms < limit.Seconds()*1000 {
				t.Errorf("freeze_ms = %v, want at least %v", ms, limit.Milliseconds())
			}
			if got := stub.count(PhasePost); got != 1 {
				t.Errorf("post calls = %d, want 1", got)
			}
		})
	}
}

// holdHandler holds the record with the message msg for hold, once, as a slow handler
// of the log does while the window is closing.
type holdHandler struct {
	slog.Handler
	msgs []string
	hold time.Duration
	once *sync.Once
}

// Handle implements slog.Handler.
func (h holdHandler) Handle(ctx context.Context, r slog.Record) error {
	if slices.Contains(h.msgs, r.Message) {
		h.once.Do(func() { time.Sleep(h.hold) })
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs implements slog.Handler.
func (h holdHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

// WithGroup implements slog.Handler.
func (h holdHandler) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

func TestGuard_Do_closeDecidesOnce(t *testing.T) {
	const (
		limit = 300 * time.Millisecond
		// hold keeps the record of the close of the window past the limit.
		hold = 500 * time.Millisecond
	)
	type args struct {
		// lag is the time a renew call takes to end after its cancellation, zero
		// without renewal.
		lag time.Duration
	}
	tests := []struct {
		name         string
		args         args
		wantExceeded bool
	}{
		{name: "release before the limit, the record is held past it"},
		{name: "limit during the wait for renew, the record is held",
			args: args{lag: 400 * time.Millisecond}, wantExceeded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := newCallStub(func(ctx context.Context) error {
				<-ctx.Done()
				time.Sleep(tt.args.lag)
				return ctx.Err()
			})
			log := newRecordLog()
			handler := holdHandler{Handler: log.logger.Handler(), hold: hold,
				msgs: []string{"freeze window", "freeze window exceeded"},
				once: &sync.Once{}}
			every := time.Hour
			if tt.args.lag > 0 {
				every = renewInterval
			}
			g := stubGuard(t, log, stub, every, WithMaxFreeze(limit),
				WithLogger(slog.New(handler)))
			var begin time.Time
			var canceledAt time.Duration
			var canceled bool
			err := g.Do(context.Background(), func(ctx context.Context,
				release func(context.Context) error) error {
				begin = time.Now()
				if tt.args.lag > 0 {
					select {
					case <-stub.started:
					case <-time.After(10 * time.Second):
						return errors.New("no renew call in 10 s")
					}
				}
				go func() { _ = release(ctx) }()
				// The release is before the limit; wait past the limit and the hold.
				select {
				case <-ctx.Done():
					canceled, canceledAt = true, time.Since(begin)
				case <-time.After(limit + hold):
				}
				return nil
			})
			exceeded := log.records(t, "freeze window exceeded")
			normal := log.records(t, "freeze window")
			if got := stub.count(PhasePost); got != 1 {
				t.Errorf("post calls = %d, want 1", got)
			}
			if !tt.wantExceeded {
				if canceled {
					t.Errorf("work canceled after %v, want it left alone: the limit "+
						"came after the close was decided", canceledAt)
				}
				if err != nil || len(exceeded) != 0 || len(normal) != 1 {
					t.Errorf("Do() = %v, exceeded %v, normal %v, want nil, none, one",
						err, exceeded, normal)
				}
				return
			}
			if !canceled {
				t.Error("work is not canceled, want the cancellation at the limit")
			}
			if err == nil || !strings.Contains(err.Error(), "exceeded max_freeze 300ms") {
				t.Errorf("Do() error = %v, want the overrun", err)
			}
			if len(exceeded) != 1 || len(normal) != 0 {
				t.Fatalf("exceeded %v, normal %v, want one, none", exceeded, normal)
			}
			if ms, _ := exceeded[0]["freeze_ms"].(float64); ms < 300 {
				t.Errorf("freeze_ms = %v, want at least 300", ms)
			}
		})
	}
}
