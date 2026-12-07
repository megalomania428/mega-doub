// cspell:ignore doub

package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// phaseWork is the line that the work of the tests of the freezer marks in the phase
// file.
const phaseWork = "work"

// freezerSecret is the secret in the errors of the freezer of the tests; the guards of
// the tests mask it.
const freezerSecret = "hidden-token-value"

// preSecret is the secret that only pre declares, by the command mask.
const preSecret = "pre-declared-secret"

var (
	errFreeze    = errors.New("freeze failed: " + freezerSecret)
	errThaw      = errors.New("thaw failed: " + freezerSecret)
	errFreezePre = errors.New("freeze failed: " + preSecret)
	errThawPre   = errors.New("thaw failed: " + preSecret)
)

// freezerScope is the scope of a source for the tests of the freezer.
var freezerScope = Scope{Instance: testScope.Instance, RunID: testScope.RunID,
	Target: testScope.Target, Source: "test-source"}

// doKey is the key of the value that the tests of the freezer put into the context of
// Do.
type doKey struct{}

// phaseFreezer is a Freezer that marks its calls in the phase file of the hooks of a
// test, so one file shows the order of all calls. It keeps the context of each call;
// before the mark a call waits at its gate and pauses, the end of ctx cuts the pause.
type phaseFreezer struct {
	t           *testing.T
	out         string
	freezeErr   error
	thawErr     error
	freezePause time.Duration
	thawPause   time.Duration
	freezeCtx   context.Context
	thawCtx     context.Context
	freezeLive  bool
	thawLive    bool

	// entered gets the phase of a call at its start; freezeGate and thawGate hold Freeze
	// and Thaw after it until they close. Nil channels are not used.
	entered    chan<- string
	freezeGate <-chan struct{}
	thawGate   <-chan struct{}
}

// fromDo reports whether ctx, live at its call, carries the value of doKey and is
// canceled now. The test calls it before and after the cancellation of the context of
// Do: canceled says whether ctx must be canceled.
func fromDo(ctx context.Context, live, canceled bool) bool {
	return live && ctx.Value(doKey{}) != nil && (ctx.Err() != nil) == canceled
}

// Name implements Freezer.
func (*phaseFreezer) Name() string {
	return "phase"
}

// Freeze implements Freezer.
func (f *phaseFreezer) Freeze(ctx context.Context) error {
	f.freezeCtx, f.freezeLive = ctx, ctx.Err() == nil
	return f.step(ctx, freezePhase, f.freezeGate, f.freezePause, f.freezeErr)
}

// Thaw implements Freezer.
func (f *phaseFreezer) Thaw(ctx context.Context) error {
	f.thawCtx, f.thawLive = ctx, ctx.Err() == nil
	return f.step(ctx, thawPhase, f.thawGate, f.thawPause, f.thawErr)
}

// step sends phase to entered, waits for gate and the pause, marks phase and returns err
// or, without it, the end of ctx that cut the pause, wrapped as a provider would wrap
// it. A pause of zero does not look at ctx.
func (f *phaseFreezer) step(ctx context.Context, phase string, gate <-chan struct{},
	pause time.Duration, err error) error {
	if f.entered != nil {
		f.entered <- phase
	}
	if gate != nil {
		<-gate
	}
	var cut error
	if pause > 0 {
		timer := time.NewTimer(pause)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			cut = ctx.Err()
		}
	}
	markLine(f.t, f.out, phase)
	if err != nil {
		return err
	}
	if cut != nil {
		return fmt.Errorf("%s cut: %w", phase, cut)
	}
	return nil
}

// markLine appends line to the file at path.
func markLine(t *testing.T, path, line string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Error(err)
		return
	}
	_, err = file.WriteString(line + "\n")
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Error(err)
	}
}

// messages returns the messages of the records of log in their order.
func messages(t *testing.T, log *recordLog) []string {
	t.Helper()
	var msgs []string
	for _, line := range strings.Split(strings.TrimSuffix(log.text(), "\n"), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("record %q: %v", line, err)
		}
		msgs = append(msgs, fmt.Sprint(record["msg"]))
	}
	return msgs
}

// closeOrder returns the records of the freezer and of the window of log in their
// order.
func closeOrder(t *testing.T, log *recordLog) []string {
	t.Helper()
	var order []string
	for _, msg := range messages(t, log) {
		switch msg {
		case "freezer frozen", "freeze window", "freezer thawed", "freezer failed":
			order = append(order, msg)
		}
	}
	return order
}

// checkScope reports a record of the freezer without the target and the source of
// freezerScope or of the provider phase.
func checkScope(t *testing.T, record map[string]any) {
	t.Helper()
	if record["target"] != freezerScope.Target || record["source"] != freezerScope.Source ||
		record["provider"] != "phase" {
		t.Errorf("record = %v, want target %q, source %q and provider phase", record,
			freezerScope.Target, freezerScope.Source)
	}
}

func TestGuard_Do_freezer(t *testing.T) {
	requirePrograms(t, "sh")
	type fields struct {
		pre            bool
		preBody        string
		post           bool
		postBody       string
		freezer        bool
		freezeErr      error
		thawErr        error
		readOnlyMarker bool
		preMask        bool
		renew          *Hook
	}
	type args struct {
		workErr error
	}
	tests := []struct {
		name       string
		fields     fields
		args       args
		wantPhases []string
		wantIs     []error
		wantSkip   string
		wantErr    []string
		wantText   string
		wantExit   int
		wantFrozen int
		wantThawed int
		wantFailed []string
		wantWindow int
	}{
		{name: "pre, freezer and post", fields: fields{pre: true, post: true, freezer: true},
			wantPhases: []string{PhasePre, freezePhase, phaseWork, thawPhase, PhasePost},
			wantFrozen: 1, wantThawed: 1, wantWindow: 1},
		{name: "pre and post, nil freezer", fields: fields{pre: true, post: true},
			wantPhases: []string{PhasePre, phaseWork, PhasePost}, wantWindow: 1},
		{name: "freezer only", fields: fields{freezer: true},
			wantPhases: []string{freezePhase, phaseWork, thawPhase}, wantFrozen: 1,
			wantThawed: 1, wantWindow: 1},
		{name: "freezer and post", fields: fields{post: true, freezer: true},
			wantPhases: []string{freezePhase, phaseWork, thawPhase, PhasePost},
			wantFrozen: 1, wantThawed: 1, wantWindow: 1},
		{name: "skip from pre", fields: fields{pre: true,
			preBody: "echo '::mega-doub::skip maintenance window'", post: true,
			freezer: true}, wantPhases: []string{PhasePre, PhasePost},
			wantSkip: "maintenance window"},
		{name: "failed pre", fields: fields{pre: true, preBody: "exit 3", post: true,
			freezer: true}, wantPhases: []string{PhasePre, PhasePost},
			wantErr: []string{"pre hook: ", "exit code 3"}},
		{name: "renew-every without a renew hook", fields: fields{pre: true,
			preBody: "echo '::mega-doub::renew-every 1m'", post: true, freezer: true},
			wantPhases: []string{PhasePre, PhasePost},
			wantErr:    []string{"without a renew hook"}},
		{name: "renew hook without an interval", fields: fields{pre: true, post: true,
			freezer: true, renew: &Hook{Command: []string{"true"}, RunOn: RunOnLocal}},
			wantPhases: []string{PhasePre, PhasePost},
			wantErr:    []string{"renew hook without an interval"}},
		{name: "renew timeout not less than the interval", fields: fields{pre: true,
			preBody: "echo '::mega-doub::renew-every 1m'", post: true, freezer: true,
			renew: &Hook{Command: []string{"true"}, RunOn: RunOnLocal,
				Timeout: 2 * time.Minute}},
			wantPhases: []string{PhasePre, PhasePost},
			wantErr:    []string{"is not less than the interval"}},
		{name: "failed update of the marker", fields: fields{pre: true, post: true,
			freezer: true, readOnlyMarker: true}, wantPhases: []string{PhasePre, PhasePost},
			wantErr: []string{"marker: "}},
		{name: "failed freeze", fields: fields{pre: true, post: true, freezer: true,
			freezeErr: errFreeze}, wantPhases: []string{PhasePre, freezePhase, PhasePost},
			wantIs:     []error{errFreeze},
			wantText:   "freezer phase freeze: freeze failed: " + maskedText,
			wantFailed: []string{freezePhase}},
		{name: "failed freeze, secret of pre", fields: fields{pre: true,
			preMask: true, post: true, freezer: true, freezeErr: errFreezePre},
			wantPhases: []string{PhasePre, freezePhase, PhasePost},
			wantIs:     []error{errFreezePre},
			wantText:   "freezer phase freeze: freeze failed: " + maskedText,
			wantFailed: []string{freezePhase}},
		{name: "failed thaw", fields: fields{pre: true, post: true, freezer: true,
			thawErr: errThaw},
			wantPhases: []string{PhasePre, freezePhase, phaseWork, thawPhase, PhasePost},
			wantIs:     []error{errThaw},
			wantText:   "freezer phase thaw: thaw failed: " + maskedText,
			wantFrozen: 1, wantFailed: []string{thawPhase}, wantWindow: 1},
		{name: "failed thaw, secret of pre", fields: fields{pre: true, preMask: true,
			post: true, freezer: true, thawErr: errThawPre},
			wantPhases: []string{PhasePre, freezePhase, phaseWork, thawPhase, PhasePost},
			wantIs:     []error{errThawPre},
			wantText:   "freezer phase thaw: thaw failed: " + maskedText,
			wantFrozen: 1, wantFailed: []string{thawPhase}, wantWindow: 1},
		{name: "failed thaw and post", fields: fields{pre: true, post: true,
			postBody: "exit 4", freezer: true, thawErr: errThaw},
			wantPhases: []string{PhasePre, freezePhase, phaseWork, thawPhase, PhasePost},
			wantIs:     []error{errThaw},
			wantErr:    []string{"freezer phase thaw: ", "post hook: ", "exit code 4"},
			wantExit:   4, wantFrozen: 1, wantFailed: []string{thawPhase}, wantWindow: 1},
		{name: "failed thaw and error of work", fields: fields{pre: true, post: true,
			freezer: true, thawErr: errThaw}, args: args{workErr: errWork},
			wantPhases: []string{PhasePre, freezePhase, phaseWork, thawPhase, PhasePost},
			wantIs:     []error{errWork, errThaw}, wantErr: []string{"freezer phase thaw: "},
			wantFrozen: 1, wantFailed: []string{thawPhase}, wantWindow: 1},
		{name: "failed thaw and skip of work", fields: fields{pre: true, post: true,
			freezer: true, thawErr: errThaw},
			args:       args{workErr: &source.SkipError{Reason: "empty"}},
			wantPhases: []string{PhasePre, freezePhase, phaseWork, thawPhase, PhasePost},
			wantIs:     []error{errThaw},
			wantErr:    []string{"skipped: empty", "freezer phase thaw: "},
			wantFrozen: 1, wantFailed: []string{thawPhase}, wantWindow: 1},
		{name: "skip of work", fields: fields{post: true, freezer: true},
			args:       args{workErr: &source.SkipError{Reason: "empty"}},
			wantPhases: []string{freezePhase, phaseWork, thawPhase, PhasePost},
			wantSkip:   "empty", wantFrozen: 1, wantThawed: 1, wantWindow: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			f := phaseFile(out)
			log := newRecordLog()
			opts := append(baseOptions(log), WithScope(freezerScope), WithFreezer(nil))
			preBody, postBody := tt.fields.preBody, tt.fields.postBody
			// Only the masks that pre declares hide preSecret.
			if tt.fields.preMask {
				preBody = "echo '::mega-doub::mask " + preSecret + "'"
			} else {
				opts = append(opts, WithTargetMasks(freezerSecret))
			}
			var markDirArgs []string
			if tt.fields.readOnlyMarker {
				requirePrograms(t, "chmod")
				if os.Geteuid() == 0 {
					t.Skip("root writes to a directory without the write permission")
				}
				// Pre sets a variable, which the marker keeps, and takes the write
				// permission from the directory of the marker, so the update of the
				// marker after pre fails; post gives the permission back.
				dir := filepath.Join(t.TempDir(), "hooks")
				// The marker of a source lies in the directory of its target.
				markDir := filepath.Join(dir, freezerScope.Target)
				t.Cleanup(func() {
					if err := os.Chmod(markDir, 0o700); err != nil &&
						!errors.Is(err, os.ErrNotExist) {
						t.Error(err)
					}
				})
				preBody = "chmod 500 \"$2\"\necho '::mega-doub::set A=1'"
				postBody = "chmod 700 \"$2\""
				markDirArgs = []string{markDir}
				opts = append(opts, WithMarkerDir(dir))
			}
			if tt.fields.pre {
				pre := f.hook(t, preBody)
				pre.Command = append(pre.Command, markDirArgs...)
				opts = append(opts, WithPre(pre))
			}
			if tt.fields.post {
				post := f.hook(t, postBody)
				post.Command = append(post.Command, markDirArgs...)
				opts = append(opts, WithPost(post))
			}
			if tt.fields.renew != nil {
				opts = append(opts, WithRenew(*tt.fields.renew))
			}
			freezer := &phaseFreezer{t: t, out: out, freezeErr: tt.fields.freezeErr,
				thawErr: tt.fields.thawErr}
			if tt.fields.freezer {
				opts = append(opts, WithFreezer(freezer))
			}
			g, err := NewGuard(opts...)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(),
				doKey{}, true))
			defer cancel()
			err = g.Do(ctx, func(context.Context, func(context.Context) error) error {
				markLine(t, out, phaseWork)
				return tt.args.workErr
			})
			got := readLines(t, out)
			if !slices.Equal(got, tt.wantPhases) {
				t.Errorf("phases = %v, want %v", got, tt.wantPhases)
			}
			// Freeze and Thaw run under the context of Do: their contexts are live
			// until its cancellation and canceled by it.
			for _, canceled := range []bool{false, true} {
				if canceled {
					cancel()
				}
				if slices.Contains(got, freezePhase) && !fromDo(freezer.freezeCtx,
					freezer.freezeLive, canceled) {
					t.Errorf("Freeze context, Do canceled %v: want the one of Do", canceled)
				}
				if slices.Contains(got, thawPhase) && !fromDo(freezer.thawCtx,
					freezer.thawLive, canceled) {
					t.Errorf("Thaw context, Do canceled %v: want the one of Do", canceled)
				}
			}
			var skip *source.SkipError
			if isSkip := errors.As(err, &skip); isSkip != (tt.wantSkip != "") {
				t.Errorf("Do() error = %v, skip = %v, want skip %q", err, isSkip, tt.wantSkip)
			} else if isSkip && skip.Reason != tt.wantSkip {
				t.Errorf("skip reason = %q, want %q", skip.Reason, tt.wantSkip)
			}
			for _, target := range tt.wantIs {
				if !errors.Is(err, target) {
					t.Errorf("Do() error = %v, want %v in it", err, target)
				}
			}
			if len(tt.wantIs) == 0 && tt.wantSkip == "" && len(tt.wantErr) == 0 && err != nil {
				t.Errorf("Do() error = %v, want nil", err)
			}
			for _, part := range tt.wantErr {
				if err == nil || strings.Count(err.Error(), part) != 1 {
					t.Errorf("Do() error = %v, want %q in it once", err, part)
				}
			}
			for _, secret := range []string{freezerSecret, preSecret} {
				if err != nil && strings.Contains(err.Error(), secret) {
					t.Errorf("Do() error = %q, want the secret %q masked", err, secret)
				}
			}
			if tt.wantText != "" && (err == nil || err.Error() != tt.wantText) {
				t.Errorf("Do() error = %v, want %q", err, tt.wantText)
			}
			if tt.wantExit != 0 {
				var exit *transport.ExitError
				if !errors.As(err, &exit) || exit.Code != tt.wantExit {
					t.Errorf("Do() error = %v, want exit code %d in it", err, tt.wantExit)
				}
			}
			frozen := log.records(t, "freezer frozen")
			if len(frozen) != tt.wantFrozen {
				t.Errorf("freezer frozen records = %d, want %d", len(frozen), tt.wantFrozen)
			}
			thawed := log.records(t, "freezer thawed")
			if len(thawed) != tt.wantThawed {
				t.Errorf("freezer thawed records = %d, want %d", len(thawed), tt.wantThawed)
			}
			var failed []string
			for _, record := range log.records(t, "freezer failed") {
				failed = append(failed, fmt.Sprint(record["phase"]))
				checkScope(t, record)
				want := fmt.Sprint(record["phase"]) + " failed: " + maskedText
				if record["level"] != "ERROR" || record["error"] != want {
					t.Errorf("freezer failed record = %v, want an error record with the "+
						"error %q", record, want)
				}
			}
			for _, record := range append(frozen, thawed...) {
				checkScope(t, record)
			}
			if !slices.Equal(failed, tt.wantFailed) {
				t.Errorf("freezer failed phases = %v, want %v", failed, tt.wantFailed)
			}
			if got := len(log.records(t, "freeze window")); got != tt.wantWindow {
				t.Errorf("freeze window records = %d, want %d", got, tt.wantWindow)
			}
		})
	}
}

func TestGuard_Do_freezerRelease(t *testing.T) {
	requirePrograms(t, "sh")
	type fields struct {
		bare     bool
		postBody string
		thawErr  error
	}
	tests := []struct {
		name     string
		fields   fields
		wantIs   error
		wantErr  []string
		wantExit int
	}{
		{name: "release runs thaw and post"},
		{name: "release runs thaw without pre and post", fields: fields{bare: true}},
		{name: "repeated release of failed thaw without pre and post", fields: fields{
			bare: true, thawErr: errThaw}, wantIs: errThaw,
			wantErr: []string{"freezer phase thaw: "}},
		{name: "repeated release of failed thaw", fields: fields{thawErr: errThaw},
			wantIs: errThaw, wantErr: []string{"freezer phase thaw: "}},
		{name: "repeated release of failed thaw and post", fields: fields{
			postBody: "exit 4", thawErr: errThaw}, wantIs: errThaw,
			wantErr:  []string{"freezer phase thaw: ", "post hook: ", "exit code 4"},
			wantExit: 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			f := phaseFile(out)
			log := newRecordLog()
			opts := append(baseOptions(log), WithScope(freezerScope),
				WithTargetMasks(freezerSecret),
				WithFreezer(&phaseFreezer{t: t, out: out, thawErr: tt.fields.thawErr}))
			released := []string{freezePhase, phaseWork, thawPhase}
			if !tt.fields.bare {
				opts = append(opts, WithPre(f.hook(t, "")),
					WithPost(f.hook(t, tt.fields.postBody)))
				released = []string{PhasePre, freezePhase, phaseWork, thawPhase, PhasePost}
			}
			g, err := NewGuard(opts...)
			if err != nil {
				t.Fatal(err)
			}
			err = g.Do(context.Background(), func(ctx context.Context,
				release func(context.Context) error) error {
				markLine(t, out, phaseWork)
				first := release(ctx)
				if got := readLines(t, out); !slices.Equal(got, released) {
					t.Errorf("phases after release = %v, want %v", got, released)
				}
				second := release(ctx)
				if first != second || (first == nil) != (tt.wantIs == nil) {
					t.Errorf("release() = %v, then %v, want one result", first, second)
				}
				if tt.wantIs != nil && !errors.Is(first, tt.wantIs) {
					t.Errorf("release() = %v, want %v in it", first, tt.wantIs)
				}
				for _, part := range tt.wantErr {
					if first == nil || strings.Count(first.Error(), part) != 1 {
						t.Errorf("release() = %v, want %q in it once", first, part)
					}
				}
				if tt.wantExit != 0 {
					var exit *transport.ExitError
					if !errors.As(first, &exit) || exit.Code != tt.wantExit {
						t.Errorf("release() = %v, want exit code %d in it", first,
							tt.wantExit)
					}
				}
				markLine(t, out, phaseWork)
				return first
			})
			want := append(slices.Clone(released), phaseWork)
			if got := readLines(t, out); !slices.Equal(got, want) {
				t.Errorf("phases = %v, want %v", got, want)
			}
			wantOrder := []string{"freezer frozen", "freeze window", "freezer thawed"}
			if tt.fields.thawErr != nil {
				wantOrder[2] = "freezer failed"
			}
			if order := closeOrder(t, log); !slices.Equal(order, wantOrder) {
				t.Errorf("records = %v, want %v", order, wantOrder)
			}
			if tt.wantIs == nil {
				if err != nil {
					t.Errorf("Do() error = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tt.wantIs) {
				t.Errorf("Do() error = %v, want %v in it", err, tt.wantIs)
			}
			for _, part := range tt.wantErr {
				if err == nil || strings.Count(err.Error(), part) != 1 {
					t.Errorf("Do() error = %v, want %q in it once", err, part)
				}
			}
			if tt.wantExit != 0 {
				var exit *transport.ExitError
				if !errors.As(err, &exit) || exit.Code != tt.wantExit {
					t.Errorf("Do() error = %v, want exit code %d in it", err, tt.wantExit)
				}
			}
		})
	}
}

func TestGuard_Do_freezerReleaseResult(t *testing.T) {
	requirePrograms(t, "sh")
	type fields struct {
		freezer  bool
		thawErr  error
		postBody string
	}
	tests := []struct {
		name     string
		fields   fields
		wantIs   error
		wantErr  []string
		wantExit int
	}{
		{name: "failed thaw", fields: fields{freezer: true, thawErr: errThaw},
			wantIs: errThaw, wantErr: []string{"freezer phase thaw: "}},
		{name: "failed post without a freezer", fields: fields{postBody: "exit 4"},
			wantErr: []string{"post hook: ", "exit code 4"}, wantExit: 4},
		{name: "failed thaw and post", fields: fields{freezer: true, thawErr: errThaw,
			postBody: "exit 4"}, wantIs: errThaw,
			wantErr:  []string{"freezer phase thaw: ", "post hook: ", "exit code 4"},
			wantExit: 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			f := phaseFile(out)
			opts := append(baseOptions(newRecordLog()), WithScope(freezerScope),
				WithTargetMasks(freezerSecret), WithPre(f.hook(t, "")),
				WithPost(f.hook(t, tt.fields.postBody)))
			if tt.fields.freezer {
				opts = append(opts, WithFreezer(&phaseFreezer{t: t, out: out,
					thawErr: tt.fields.thawErr}))
			}
			g, err := NewGuard(opts...)
			if err != nil {
				t.Fatal(err)
			}
			var released error
			err = g.Do(context.Background(), func(ctx context.Context,
				release func(context.Context) error) error {
				released = release(ctx)
				return nil
			})
			if released == nil {
				t.Fatal("release() error = nil, want the failure of the close")
			}
			if err != released {
				t.Errorf("Do() error = %v, want the result of release %v itself", err,
					released)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("Do() error = %v, want %v in it", err, tt.wantIs)
			}
			for _, part := range tt.wantErr {
				if err == nil || strings.Count(err.Error(), part) != 1 {
					t.Errorf("Do() error = %v, want %q in it once", err, part)
				}
			}
			var exit *transport.ExitError
			if tt.wantExit != 0 && (!errors.As(err, &exit) || exit.Code != tt.wantExit) {
				t.Errorf("Do() error = %v, want exit code %d in it", err, tt.wantExit)
			}
		})
	}
}

func TestGuard_Do_freezerRecords(t *testing.T) {
	const (
		pause       = 50 * time.Millisecond
		slowFreezer = 6 * time.Second
		// maxFreezeMs is the largest freeze_ms that the tests take, as in
		// TestGuard_Do_window.
		maxFreezeMs = 5000
	)
	type args struct {
		pause       time.Duration
		freezePause time.Duration
		thawPause   time.Duration
	}
	tests := []struct {
		name string
		args args
	}{
		{name: "work of a pause", args: args{pause: pause}},
		{name: "slow freeze and thaw are not counted", args: args{pause: pause,
			freezePause: slowFreezer, thawPause: slowFreezer}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := newRecordLog()
			g, err := NewGuard(append(baseOptions(log), WithScope(freezerScope),
				WithFreezer(&phaseFreezer{t: t, out: outFile(t),
					freezePause: tt.args.freezePause, thawPause: tt.args.thawPause}))...)
			if err != nil {
				t.Fatal(err)
			}
			err = g.Do(context.Background(), func(context.Context,
				func(context.Context) error) error {
				time.Sleep(tt.args.pause)
				return nil
			})
			if err != nil {
				t.Fatalf("Do() error = %v, want nil", err)
			}
			order := closeOrder(t, log)
			wantOrder := []string{"freezer frozen", "freeze window", "freezer thawed"}
			if !slices.Equal(order, wantOrder) {
				t.Fatalf("records = %v, want %v", order, wantOrder)
			}
			frozen := log.records(t, "freezer frozen")[0]
			if frozen["level"] != "INFO" {
				t.Errorf("freezer frozen record = %v, want info", frozen)
			}
			checkScope(t, frozen)
			thawed := log.records(t, "freezer thawed")[0]
			if thawed["level"] != "INFO" {
				t.Errorf("freezer thawed record = %v, want info", thawed)
			}
			checkScope(t, thawed)
			ms, ok := thawed["freeze_ms"].(float64)
			if !ok || ms != math.Trunc(ms) || ms < float64(tt.args.pause.Milliseconds()) ||
				ms > maxFreezeMs {
				t.Errorf("freeze_ms = %v, want a whole number from %d to %d",
					thawed["freeze_ms"], tt.args.pause.Milliseconds(), maxFreezeMs)
			}
		})
	}
}

func TestNewGuard_freezer(t *testing.T) {
	type args struct {
		scope   Scope
		freezer Freezer
	}
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{name: "source", args: args{scope: freezerScope, freezer: &phaseFreezer{}}},
		{name: "target", args: args{scope: testScope, freezer: &phaseFreezer{}},
			wantErr: "freezer: source of the scope is required"},
		{name: "target, nil freezer", args: args{scope: testScope}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewGuard(append(baseOptions(newRecordLog()), WithScope(tt.args.scope),
				WithFreezer(tt.args.freezer))...)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("NewGuard() error = %v, want nil", err)
				}
				return
			}
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("NewGuard() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}
