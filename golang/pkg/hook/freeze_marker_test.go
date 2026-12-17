package hook

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// recoverPhase is the line that recoverFreezer marks in the phase file for Recover.
const recoverPhase = "recover"

// recoverFreezer is a phaseFreezer with Recover, which marks recover in the phase file
// and returns recoverErr.
type recoverFreezer struct {
	phaseFreezer
	recoverErr error
}

// Recover implements Recoverer.
func (f *recoverFreezer) Recover(context.Context) error {
	markLine(f.t, f.out, recoverPhase)
	return f.recoverErr
}

// putFreezeMarker writes the freeze marker of the source of freezerScope in dir with
// the provider, written a minute ago by the run earlier-run, and returns its path.
func putFreezeMarker(t *testing.T, dir, provider string) string {
	t.Helper()
	path := freezeMarkerPath(dir, freezerScope.Target, freezerScope.Source)
	content, err := json.Marshal(freezeMarkerData{Version: freezeMarkerVersion,
		Provider: provider, Target: freezerScope.Target, Source: freezerScope.Source,
		Written: time.Now().UTC().Add(-time.Minute), Instance: freezerScope.Instance,
		RunID: "earlier-run"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(content, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// markerExists reports whether the file at path exists.
func markerExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}

func TestGuard_Do_freezeMarker(t *testing.T) {
	tests := []struct {
		name string
		// plain uses a freezer without Recover.
		plain      bool
		freezeErr  error
		thawErr    error
		recoverErr error
		// earlier is the provider of a freeze marker of an earlier run, "" for none.
		earlier string
		// wantPhases are the lines of the phase file.
		wantPhases []string
		// wantInWindow tells that work sees the freeze marker.
		wantInWindow bool
		// wantErr are the parts of the error, none for nil.
		wantErr []string
		// wantMarker tells that the freeze marker stays after Do.
		wantMarker bool
		// wantRecovered and wantFailed are the numbers of the records freezer recovered
		// and freezer recovery failed.
		wantRecovered int
		wantFailed    int
	}{
		{
			name:         "marker in the window, removed after Thaw",
			wantPhases:   []string{freezePhase, phaseWork, thawPhase},
			wantInWindow: true,
		},
		{
			name:         "failed Thaw leaves the marker",
			thawErr:      errThaw,
			wantPhases:   []string{freezePhase, phaseWork, thawPhase},
			wantInWindow: true,
			wantErr:      []string{"freezer phase thaw: thaw failed: ***"},
			wantMarker:   true,
		},
		{
			name:          "marker of an earlier run recovered before Freeze",
			earlier:       "phase",
			wantPhases:    []string{recoverPhase, freezePhase, phaseWork, thawPhase},
			wantInWindow:  true,
			wantRecovered: 1,
		},
		{
			name:       "failed recovery of an earlier marker ends Do",
			earlier:    "phase",
			recoverErr: errors.New("recover failed: " + freezerSecret),
			wantPhases: []string{recoverPhase},
			wantErr:    []string{"freezer phase recovery: recover failed: ***"},
			wantMarker: true,
			wantFailed: 1,
		},
		{
			name:       "earlier marker of another provider",
			earlier:    "other",
			wantPhases: nil,
			wantErr:    []string{"freezer phase recovery: provider other differs from phase"},
			wantMarker: true,
			wantFailed: 1,
		},
		{
			name:          "failed Freeze recovers at once",
			freezeErr:     errFreeze,
			wantPhases:    []string{freezePhase, recoverPhase},
			wantErr:       []string{"freezer phase freeze: freeze failed: ***"},
			wantRecovered: 1,
		},
		{
			name:       "failed Freeze and failed recovery leave the marker",
			freezeErr:  errFreeze,
			recoverErr: errors.New("recover failed: " + freezerSecret),
			wantPhases: []string{freezePhase, recoverPhase},
			wantErr: []string{"freezer phase freeze: freeze failed: ***",
				"freezer phase recovery: recover failed: ***"},
			wantMarker: true,
			wantFailed: 1,
		},
		{
			name:       "freezer without Recover has no marker",
			plain:      true,
			wantPhases: []string{freezePhase, phaseWork, thawPhase},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			out := outFile(t)
			path := freezeMarkerPath(dir, freezerScope.Target, freezerScope.Source)
			if tt.earlier != "" {
				putFreezeMarker(t, dir, tt.earlier)
			}
			pf := phaseFreezer{t: t, out: out, freezeErr: tt.freezeErr,
				thawErr: tt.thawErr}
			var f Freezer = &recoverFreezer{phaseFreezer: pf, recoverErr: tt.recoverErr}
			if tt.plain {
				f = &pf
			}
			log := newRecordLog()
			opts := append(baseOptions(log), WithScope(freezerScope), WithMarkerDir(dir),
				WithFreezer(f), WithTargetMasks(freezerSecret))
			g, err := NewGuard(opts...)
			if err != nil {
				t.Fatalf("NewGuard() error = %v", err)
			}
			inWindow := false
			err = g.Do(t.Context(), func(context.Context, func(context.Context) error) error {
				markLine(t, out, phaseWork)
				inWindow = markerExists(t, path)
				return nil
			})
			if len(tt.wantErr) == 0 && err != nil {
				t.Fatalf("Guard.Do() error = %v", err)
			}
			for _, want := range tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("Guard.Do() error = %v, want %q in it", err, want)
				}
			}
			if err != nil && strings.Contains(err.Error(), freezerSecret) {
				t.Errorf("Guard.Do() error = %v, want the secret masked", err)
			}
			if got := readLines(t, out); !reflect.DeepEqual(got, tt.wantPhases) {
				t.Errorf("Guard.Do() phases %q, want %q", got, tt.wantPhases)
			}
			if inWindow != tt.wantInWindow {
				t.Errorf("Guard.Do() marker in the window %v, want %v", inWindow,
					tt.wantInWindow)
			}
			if got := markerExists(t, path); got != tt.wantMarker {
				t.Errorf("Guard.Do() marker after Do %v, want %v", got, tt.wantMarker)
			}
			if tt.plain {
				if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
					t.Errorf("Guard.Do() directory of the markers %v, %v, want empty",
						entries, err)
				}
			}
			recovered := log.records(t, msgFreezerRecovered)
			if len(recovered) != tt.wantRecovered {
				t.Errorf("Guard.Do() records freezer recovered %v, want %d", recovered,
					tt.wantRecovered)
			}
			for _, r := range recovered {
				age, ok := r["marker_age_ms"].(float64)
				if !ok || r["provider"] != "phase" || r["target"] != freezerScope.Target ||
					r["source"] != freezerScope.Source || age < 0 {
					t.Errorf("Guard.Do() record freezer recovered %v", r)
				}
			}
			failed := log.records(t, msgFreezeRecoveryFailed)
			if len(failed) != tt.wantFailed {
				t.Errorf("Guard.Do() records freezer recovery failed %v, want %d", failed,
					tt.wantFailed)
			}
			// The provider of the record is the provider of the marker.
			wantProvider := "phase"
			if tt.earlier != "" {
				wantProvider = tt.earlier
			}
			for _, r := range failed {
				text, ok := r["error"].(string)
				if !ok || r["provider"] != wantProvider || r["level"] != "ERROR" ||
					strings.Contains(text, freezerSecret) {
					t.Errorf("Guard.Do() record freezer recovery failed %v", r)
				}
			}
		})
	}
}

func TestGuard_Do_freezeMarkerContent(t *testing.T) {
	dir := t.TempDir()
	out := outFile(t)
	path := freezeMarkerPath(dir, freezerScope.Target, freezerScope.Source)
	f := &recoverFreezer{phaseFreezer: phaseFreezer{t: t, out: out}}
	log := newRecordLog()
	opts := append(baseOptions(log), WithScope(freezerScope), WithMarkerDir(dir),
		WithFreezer(f))
	g, err := NewGuard(opts...)
	if err != nil {
		t.Fatalf("NewGuard() error = %v", err)
	}
	before := time.Now().UTC()
	var got *freezeMarkerData
	err = g.Do(t.Context(), func(context.Context, func(context.Context) error) error {
		var readErr error
		got, readErr = readFreezeMarker(path, freezerScope.Target, freezerScope.Source)
		return readErr
	})
	if err != nil {
		t.Fatalf("Guard.Do() error = %v", err)
	}
	if got == nil || got.Provider != "phase" || got.Instance != freezerScope.Instance ||
		got.RunID != freezerScope.RunID || got.Written.Before(before.Add(-time.Second)) {
		t.Errorf("Guard.Do() freeze marker %+v, want phase, %s and %s", got,
			freezerScope.Instance, freezerScope.RunID)
	}
}

// corruptFreezer is a recoverFreezer whose Freeze breaks the freeze marker at path and
// fails, as a lost answer of Freeze with a disk that fails to read the marker.
type corruptFreezer struct {
	recoverFreezer
	path string
}

// Freeze implements Freezer.
func (f *corruptFreezer) Freeze(ctx context.Context) error {
	if err := os.WriteFile(f.path, []byte("{"), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return f.recoverFreezer.Freeze(ctx)
}

func TestGuard_Do_freezeMarkerUnreadableAfterFreeze(t *testing.T) {
	dir := t.TempDir()
	out := outFile(t)
	path := freezeMarkerPath(dir, freezerScope.Target, freezerScope.Source)
	f := &corruptFreezer{recoverFreezer: recoverFreezer{
		phaseFreezer: phaseFreezer{t: t, out: out, freezeErr: errFreeze}}, path: path}
	log := newRecordLog()
	opts := append(baseOptions(log), WithScope(freezerScope), WithMarkerDir(dir),
		WithFreezer(f), WithTargetMasks(freezerSecret))
	g, err := NewGuard(opts...)
	if err != nil {
		t.Fatalf("NewGuard() error = %v", err)
	}
	err = g.Do(t.Context(), func(context.Context, func(context.Context) error) error {
		t.Error("Guard.Do() ran the work after a failed Freeze")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "freezer phase freeze") {
		t.Errorf("Guard.Do() error = %v, want the error of Freeze", err)
	}
	want := []string{freezePhase, recoverPhase}
	if got := readLines(t, out); !reflect.DeepEqual(got, want) {
		t.Errorf("Guard.Do() phases %q, want %q", got, want)
	}
	if markerExists(t, path) {
		t.Error("Guard.Do() kept the freeze marker after a successful Recover")
	}
	if got := log.records(t, msgFreezerRecovered); len(got) != 1 {
		t.Errorf("Guard.Do() records freezer recovered %v, want one", got)
	}
}

func TestRecoverFreezes(t *testing.T) {
	tests := []struct {
		name string
		// prepare fills the directory of the markers; nil leaves it missing.
		prepare func(t *testing.T, dir string)
		// factoryErr fails the factory; plain makes it build a freezer without Recover.
		factoryErr error
		plain      bool
		recoverErr error
		want       []Scope
		// wantPhases are the lines of the phase file.
		wantPhases []string
		// wantCalls is the number of the calls of the factory and of its function.
		wantCalls int
		// wantRecovered is the number of the records freezer recovered; wantFailed is
		// the field error of the record freezer recovery failed, "" for none, and
		// wantProvider its field provider, "" for none.
		wantRecovered int
		wantFailed    string
		wantProvider  string
		// wantErr is a part of the error, "" for nil.
		wantErr string
	}{
		{name: "missing directory"},
		{
			name: "marker recovered and removed",
			prepare: func(t *testing.T, dir string) {
				putFreezeMarker(t, dir, "phase")
			},
			wantPhases:    []string{recoverPhase},
			wantCalls:     1,
			wantRecovered: 1,
		},
		{
			name: "failed Recover leaves the marker",
			prepare: func(t *testing.T, dir string) {
				putFreezeMarker(t, dir, "phase")
			},
			recoverErr: errors.New("recover failed"),
			want: []Scope{{Instance: freezerScope.Instance, RunID: "earlier-run",
				Target: freezerScope.Target, Source: freezerScope.Source}},
			wantPhases:   []string{recoverPhase},
			wantCalls:    1,
			wantFailed:   "recover failed",
			wantProvider: "phase",
		},
		{
			name: "failed factory leaves the marker",
			prepare: func(t *testing.T, dir string) {
				putFreezeMarker(t, dir, "phase")
			},
			factoryErr: errors.New("unknown source"),
			want: []Scope{{Instance: freezerScope.Instance, RunID: "earlier-run",
				Target: freezerScope.Target, Source: freezerScope.Source}},
			wantCalls:    1,
			wantFailed:   "unknown source",
			wantProvider: "phase",
		},
		{
			name: "freezer without Recover leaves the marker",
			prepare: func(t *testing.T, dir string) {
				putFreezeMarker(t, dir, "phase")
			},
			plain: true,
			want: []Scope{{Instance: freezerScope.Instance, RunID: "earlier-run",
				Target: freezerScope.Target, Source: freezerScope.Source}},
			wantCalls:    1,
			wantFailed:   "provider phase can not recover a freeze",
			wantProvider: "phase",
		},
		{
			name: "marker of another provider and a freezer without Recover",
			prepare: func(t *testing.T, dir string) {
				putFreezeMarker(t, dir, "other")
			},
			plain: true,
			want: []Scope{{Instance: freezerScope.Instance, RunID: "earlier-run",
				Target: freezerScope.Target, Source: freezerScope.Source}},
			wantCalls:    1,
			wantFailed:   "provider other differs from phase",
			wantProvider: "other",
		},
		{
			name: "marker of another provider stays",
			prepare: func(t *testing.T, dir string) {
				putFreezeMarker(t, dir, "other")
			},
			want: []Scope{{Instance: freezerScope.Instance, RunID: "earlier-run",
				Target: freezerScope.Target, Source: freezerScope.Source}},
			wantCalls:    1,
			wantFailed:   "provider other differs from phase",
			wantProvider: "other",
		},
		{
			name: "failed Recover masked with the masks of the markers of the hooks",
			prepare: func(t *testing.T, dir string) {
				putFreezeMarker(t, dir, "phase")
				target := testMarker(freezerScope.Target, "", []string{"true"})
				target.Masks = []string{"target-secret"}
				putMarker(t, dir, target)
				source := testMarker(freezerScope.Target, freezerScope.Source,
					[]string{"true"})
				source.Masks = []string{"source-secret"}
				putMarker(t, dir, source)
			},
			recoverErr: errors.New("recover failed: target-secret source-secret"),
			want: []Scope{{Instance: freezerScope.Instance, RunID: "earlier-run",
				Target: freezerScope.Target, Source: freezerScope.Source}},
			wantPhases:   []string{recoverPhase},
			wantCalls:    1,
			wantFailed:   "recover failed: *** ***",
			wantProvider: "phase",
		},
		{
			name: "marker that can not be read stays",
			prepare: func(t *testing.T, dir string) {
				path := putFreezeMarker(t, dir, "phase")
				if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want:       []Scope{{Target: freezerScope.Target, Source: freezerScope.Source}},
			wantFailed: "freeze marker: unexpected end of JSON input",
		},
		{
			name: "markers of the hooks and hidden files are skipped",
			prepare: func(t *testing.T, dir string) {
				target := freezerScope.Target
				putFile(t, dir, filepath.Join(target, freezerScope.Source+markerExt), "{}")
				putFile(t, dir, filepath.Join(target, ".hidden"+freezeMarkerExt), "{}")
				putFile(t, dir, target+freezeMarkerExt, "{}")
			},
		},
		{
			name: "directory that is a file",
			prepare: func(t *testing.T, dir string) {
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
				putFile(t, filepath.Dir(dir), filepath.Base(dir), "x")
			},
			wantErr: "not a directory",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "hooks")
			if tt.prepare != nil {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				tt.prepare(t, dir)
			}
			out := outFile(t)
			calls, closed := 0, 0
			factory := func(_ context.Context, s Scope) (Freezer, func(), error) {
				calls++
				if s.Target != freezerScope.Target || s.Source != freezerScope.Source {
					t.Errorf("factory scope %+v, want the target and the source", s)
				}
				pf := &phaseFreezer{t: t, out: out}
				var f Freezer = &recoverFreezer{phaseFreezer: *pf,
					recoverErr: tt.recoverErr}
				if tt.plain {
					f = pf
				}
				return f, func() { closed++ }, tt.factoryErr
			}
			log := newRecordLog()
			got, err := RecoverFreezes(t.Context(), WithRecoveryDir(dir),
				WithRecoveryFreezerFactory(factory), WithRecoveryLogger(log.logger))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("RecoverFreezes() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("RecoverFreezes() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("RecoverFreezes() = %+v, want %+v", got, tt.want)
			}
			if calls != tt.wantCalls || closed != tt.wantCalls {
				t.Errorf("RecoverFreezes() factory calls %d and closes %d, want %d",
					calls, closed, tt.wantCalls)
			}
			if phases := readLines(t, out); !reflect.DeepEqual(phases, tt.wantPhases) {
				t.Errorf("RecoverFreezes() phases %q, want %q", phases, tt.wantPhases)
			}
			path := freezeMarkerPath(dir, freezerScope.Target, freezerScope.Source)
			if tt.prepare != nil && markerExists(t, path) != (len(tt.want) > 0) {
				t.Errorf("RecoverFreezes() marker kept %v, want %v",
					markerExists(t, path), len(tt.want) > 0)
			}
			recovered := log.records(t, msgFreezerRecovered)
			if len(recovered) != tt.wantRecovered {
				t.Errorf("RecoverFreezes() records freezer recovered %v, want %d",
					recovered, tt.wantRecovered)
			}
			for _, r := range recovered {
				age, ok := r["marker_age_ms"].(float64)
				if !ok || r["provider"] != "phase" || r["target"] != freezerScope.Target ||
					r["source"] != freezerScope.Source || age < 60000 {
					t.Errorf("RecoverFreezes() record freezer recovered %v", r)
				}
			}
			failed := log.records(t, msgFreezeRecoveryFailed)
			switch {
			case tt.wantFailed == "" && len(failed) != 0:
				t.Errorf("RecoverFreezes() records freezer recovery failed %v, want none",
					failed)
			case tt.wantFailed != "" && len(failed) != 1:
				t.Errorf("RecoverFreezes() records freezer recovery failed %v, want one",
					failed)
			case tt.wantFailed != "":
				r := failed[0]
				provider, ok := r["provider"].(string)
				if !ok || r["error"] != tt.wantFailed || provider != tt.wantProvider ||
					r["target"] != freezerScope.Target ||
					r["source"] != freezerScope.Source {
					t.Errorf("RecoverFreezes() record freezer recovery failed %v, want "+
						"%q and %q", r, tt.wantFailed, tt.wantProvider)
				}
			}
		})
	}
}

func TestRecoverFreezes_canceled(t *testing.T) {
	tests := []struct {
		name string
		// err is the error of the factory, which cancels the context first.
		err error
		// wantFailed is the number of the records freezer recovery failed.
		wantFailed int
	}{
		{name: "canceled recovery has no record", err: context.Canceled},
		{name: "other failure after the cancellation has a record",
			err: errors.New("recover failed"), wantFailed: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			putFreezeMarker(t, dir, "phase")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			factory := func(context.Context, Scope) (Freezer, func(), error) {
				cancel()
				return nil, nil, tt.err
			}
			log := newRecordLog()
			got, err := RecoverFreezes(ctx, WithRecoveryDir(dir),
				WithRecoveryFreezerFactory(factory), WithRecoveryLogger(log.logger))
			if !errors.Is(err, context.Canceled) || len(got) != 1 {
				t.Errorf("RecoverFreezes() = %+v, %v, want one scope and the cancellation",
					got, err)
			}
			failed := log.records(t, msgFreezeRecoveryFailed)
			if len(failed) != tt.wantFailed {
				t.Errorf("RecoverFreezes() records freezer recovery failed %v, want %d",
					failed, tt.wantFailed)
			}
		})
	}
}

func TestRecoverFreezes_options(t *testing.T) {
	factory := func(context.Context, Scope) (Freezer, func(), error) {
		return nil, nil, nil
	}
	tests := []struct {
		name    string
		opts    []RecoveryOption
		wantErr string
	}{
		{name: "no directory", opts: []RecoveryOption{WithRecoveryFreezerFactory(factory)},
			wantErr: "marker directory is required"},
		{name: "no factory", opts: []RecoveryOption{WithRecoveryDir(t.TempDir())},
			wantErr: "freezer factory is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := RecoverFreezes(t.Context(), tt.opts...)
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("RecoverFreezes() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}
