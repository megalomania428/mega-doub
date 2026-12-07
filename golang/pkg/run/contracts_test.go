package run

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

func TestCollect_skippedItems(t *testing.T) {
	const secretText = "hunter2"
	mask := WithMask(func(s string) string {
		return strings.ReplaceAll(s, secretText, "***")
	})
	postFails := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
		err := work(ctx, nil)
		if sc.Source != "" {
			return errors.Join(err, errors.New("post failed"))
		}
		return err
	})
	skipAfter := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
		if err := work(ctx, nil); err != nil || sc.Source == "" {
			return err
		}
		return &source.SkipError{Reason: "frozen"}
	})
	report := func(r *source.Report, err error) runFunc {
		return func(context.Context, *source.Runtime, string) (*source.Report, error) {
			return r, err
		}
	}
	items := []source.SkippedItem{
		{Name: "db1", Reason: "not in include"},
		{Name: "db " + secretText, Reason: "matches " + secretText},
	}
	itemRecords := []record{
		{
			"level": "INFO", "msg": "source item skipped", "target": "a", "source": "s",
			"item": "db1", "reason": "not in include",
		},
		{
			"level": "INFO", "msg": "source item skipped", "target": "a", "source": "s",
			"item": "db ***", "reason": "matches ***",
		},
	}
	completed := func(warnings float64) record {
		return record{
			"level": "INFO", "msg": "source completed", "target": "a", "source": "s",
			"duration_ms": "set", "bytes": 0.0, "files": 0.0, "warnings": warnings,
		}
	}
	failed := func(text string) record {
		return record{
			"level": "ERROR", "msg": "source failed", "target": "a", "source": "s",
			"error": text,
		}
	}
	skipped := func(reason string) record {
		return record{
			"level": "WARN", "msg": "source skipped", "target": "a", "source": "s",
			"reason": reason,
		}
	}
	var cancelCollect context.CancelFunc
	cancelAfterRun := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
		if err := work(ctx, nil); err != nil || sc.Source == "" {
			return err
		}
		cancelCollect()
		return context.Canceled
	})
	cancelAndReport := func(
		context.Context, *source.Runtime, string,
	) (*source.Report, error) {
		cancelCollect()
		return &source.Report{SkippedItems: items}, context.Canceled
	}
	tests := []struct {
		name        string
		src         *stubConfig
		opts        []Option
		wantState   State
		wantRecords []record
		wantCounts  counts
	}{
		{
			name: "completed: after the warnings",
			src: stub("s", report(&source.Report{
				Warnings: []string{"slow disk"}, SkippedItems: items,
			}, nil)),
			wantState: StateOK,
			wantRecords: slices.Concat([]record{
				completed(1),
				{
					"level": "WARN", "msg": "source warning", "target": "a", "source": "s",
					"text": "slow disk",
				},
			}, itemRecords),
			wantCounts: counts{sources: 1},
		},
		{
			name: "Run fails: before the failure",
			src: stub("s", report(
				&source.Report{SkippedItems: items}, errors.New("dump failed"),
			)),
			wantState:   StateFailed,
			wantRecords: slices.Concat(itemRecords, []record{failed("dump failed")}),
			wantCounts:  counts{sources: 1, failed: 1},
		},
		{
			name:        "post fails after a successful Run",
			src:         stub("s", report(&source.Report{SkippedItems: items}, nil)),
			opts:        []Option{postFails},
			wantState:   StateFailed,
			wantRecords: slices.Concat(itemRecords, []record{failed("post failed")}),
			wantCounts:  counts{sources: 1, failed: 1},
		},
		{
			name: "skip from Run writes no items",
			src: stub("s", report(
				&source.Report{SkippedItems: items}, &source.SkipError{Reason: "offline"},
			)),
			wantState:   StateSkipped,
			wantRecords: []record{skipped("offline")},
			wantCounts:  counts{sources: 1, skipped: 1},
		},
		{
			name:        "skip after Run writes no items",
			src:         stub("s", report(&source.Report{SkippedItems: items}, nil)),
			opts:        []Option{skipAfter},
			wantState:   StateSkipped,
			wantRecords: []record{skipped("frozen")},
			wantCounts:  counts{sources: 1, skipped: 1},
		},
		{
			name:        "interrupted: Run cancels the collection and returns items",
			src:         stub("s", cancelAndReport),
			wantState:   StateInterrupted,
			wantRecords: nil,
			wantCounts:  counts{sources: 1, interrupted: 1},
		},
		{
			name:        "interrupted: the wrapper cancels the collection after Run",
			src:         stub("s", report(&source.Report{SkippedItems: items}, nil)),
			opts:        []Option{cancelAfterRun},
			wantState:   StateInterrupted,
			wantRecords: nil,
			wantCounts:  counts{sources: 1, interrupted: 1},
		},
		{
			name:        "no skipped items",
			src:         stub("s", nil),
			wantState:   StateOK,
			wantRecords: []record{completed(0)},
			wantCounts:  counts{sources: 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newConfig(t, newTarget("a", tt.src))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cancelCollect = cancel
			var buf bytes.Buffer
			opts := append([]Option{mask}, tt.opts...)
			sum, err := Collect(ctx, append(baseOptions(cfg, &buf), opts...)...)
			if err != nil {
				t.Fatalf("Collect() error = %v", err)
			}
			records := decodeRecords(t, &buf)
			if got := sum.Targets[0].Sources[0].State; got != tt.wantState {
				t.Errorf("State = %q, want %q", got, tt.wantState)
			}
			want := slices.Concat([]record{startedRecord(1)}, tt.wantRecords,
				[]record{completedRecord(tt.wantCounts)})
			if !reflect.DeepEqual(records, want) {
				t.Errorf("records = %v, want %v", records, want)
			}
		})
	}
}

// TestCollect_scopeDir checks Scope.Dir: the source scope gets the absolute dst of Run,
// which exists when the wrapper is called; the target scope gets an empty Dir.
func TestCollect_scopeDir(t *testing.T) {
	tests := []struct {
		name     string
		existing bool
	}{
		{name: "new directory"},
		{name: "existing directory", existing: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				mu      sync.Mutex
				dirs    = map[string]string{} // Dir by scope: "target" or the source id
				statErr error                 // of the source Dir in the wrapper
				gotDst  string
			)
			wrapper := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
				mu.Lock()
				if sc.Source == "" {
					dirs["target"] = sc.Dir
				} else {
					dirs[sc.Source] = sc.Dir
					info, err := os.Stat(sc.Dir)
					if err == nil && !info.IsDir() {
						err = errors.New("not a directory")
					}
					statErr = err
				}
				mu.Unlock()
				return work(ctx, nil)
			})
			src := stub("s", func(_ context.Context, _ *source.Runtime, dst string) (
				*source.Report, error,
			) {
				mu.Lock()
				gotDst = dst
				mu.Unlock()
				return &source.Report{}, nil
			})
			cfg := newConfig(t, newTarget("a", src))
			wantDir := filepath.Join(cfg.Global.CopyDir, "a", "s")
			if tt.existing {
				if err := os.MkdirAll(wantDir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			sum, _ := collect(t, cfg, wrapper)
			if got := sum.Targets[0].Sources[0].State; got != StateOK {
				t.Fatalf("State = %q, want %q", got, StateOK)
			}
			mu.Lock()
			defer mu.Unlock()
			if got, ok := dirs["target"]; !ok || got != "" {
				t.Errorf("target Dir = %q (scope seen: %v), want empty", got, ok)
			}
			if got := dirs["s"]; got != wantDir || got != gotDst || !filepath.IsAbs(got) {
				t.Errorf("source Dir = %q, dst = %q, want %q", got, gotDst, wantDir)
			}
			if statErr != nil {
				t.Errorf("source Dir before the wrapper: %v", statErr)
			}
		})
	}
}

// TestCollect_localTransport checks Runtime.LocalTransport: the transport of the option,
// which the runner does not close, or one default *transport.Local for the whole Collect
// without it.
func TestCollect_localTransport(t *testing.T) {
	tests := []struct {
		name  string
		local *stubTransport // nil means no option
	}{
		{name: "from the option", local: &stubTransport{}},
		{name: "default without the option"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var closed bool
			var opts []Option
			if tt.local != nil {
				tt.local.onClose = func() { closed = true }
				opts = append(opts, WithLocalTransport(tt.local))
			}
			var mu sync.Mutex
			locals := map[string]transport.Transport{}
			targets := map[string]transport.Transport{}
			mk := func(id string) *stubConfig {
				return stub(id, func(_ context.Context, rt *source.Runtime, _ string) (
					*source.Report, error,
				) {
					mu.Lock()
					defer mu.Unlock()
					locals[id], targets[id] = rt.LocalTransport, rt.Transport
					return &source.Report{}, nil
				})
			}
			cfg := newConfig(t,
				newTarget("a", mk("s1"), mk("s2")),
				newTarget("b", mk("s3")),
			)
			sum, _ := collect(t, cfg, opts...)
			for _, tr := range sum.Targets {
				for _, sr := range tr.Sources {
					if sr.State != StateOK {
						t.Fatalf("State of %s = %q, want %q", sr.ID, sr.State, StateOK)
					}
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(locals) != 3 {
				t.Fatalf("sources ran = %d, want 3", len(locals))
			}
			if tt.local != nil {
				for id, got := range locals {
					if got != tt.local {
						t.Errorf("LocalTransport of %s = %v, want the transport of the option", id, got)
					}
				}
				if closed {
					t.Error("the runner closed the transport of the option")
				}
				return
			}
			var first *transport.Local
			for id, got := range locals {
				local, ok := got.(*transport.Local)
				if !ok || local == nil {
					t.Errorf("LocalTransport of %s = %T, want *transport.Local", id, got)
					continue
				}
				if first == nil {
					first = local
				} else if local != first {
					t.Errorf("LocalTransport of %s is another instance than of the other sources", id)
				}
				if got == targets[id] {
					t.Errorf("LocalTransport of %s is the transport of its target", id)
				}
			}
		})
	}
}

// TestCollect_localTransportFromFactory checks that the runner does not close the
// transport of WithLocalTransport when the factory returns it for targets, and that it
// closes the other transports of the targets.
func TestCollect_localTransportFromFactory(t *testing.T) {
	var optionClosed, otherClosed atomic.Int32
	local := &stubTransport{onClose: func() { optionClosed.Add(1) }}
	other := &stubTransport{onClose: func() { otherClosed.Add(1) }}
	factory := WithTransportFactory(func(
		_ context.Context, ts config.TargetSettings,
	) (transport.Transport, error) {
		if ts.Name == "c" {
			return other, nil
		}
		return local, nil
	})
	ok := func(context.Context, *source.Runtime, string) (*source.Report, error) {
		return &source.Report{}, nil
	}
	cfg := newConfig(t,
		newTarget("a", stub("s1", ok)),
		newTarget("b", stub("s2", ok)),
		newTarget("c", stub("s3", ok)),
	)
	sum, _ := collect(t, cfg, WithLocalTransport(local), factory)
	for _, tr := range sum.Targets {
		for _, sr := range tr.Sources {
			if sr.State != StateOK {
				t.Fatalf("State of %s = %q, want %q", sr.ID, sr.State, StateOK)
			}
		}
	}
	if got := optionClosed.Load(); got != 0 {
		t.Errorf("the transport of the option was closed %d times, want 0", got)
	}
	if got := otherClosed.Load(); got != 1 {
		t.Errorf("the transport of the target c was closed %d times, want 1", got)
	}
}

// incomparableTransport is a transport of a type that cannot be compared: it holds a
// slice and a function by value.
type incomparableTransport struct {
	transport.Transport
	tags    []string
	onClose func()
}

func (incomparableTransport) Kind() string {
	return transport.KindLocal
}

func (t incomparableTransport) Close() error {
	t.onClose()
	return nil
}

// dynamicTransport is a transport of a type that looks comparable: the incomparable
// slice is only in the interface field.
type dynamicTransport struct {
	transport.Transport
	tag     any
	onClose *atomic.Int32
}

func (dynamicTransport) Kind() string {
	return transport.KindLocal
}

func (t dynamicTransport) Close() error {
	t.onClose.Add(1)
	return nil
}

// nanTransport is a transport of a comparable type whose value is not equal to itself,
// since it holds a NaN.
type nanTransport struct {
	transport.Transport
	weight  float64
	onClose *atomic.Int32
}

func (nanTransport) Kind() string {
	return transport.KindLocal
}

func (t nanTransport) Close() error {
	t.onClose.Add(1)
	return nil
}

// TestCollect_incomparableTransport checks that Collect refuses the transport of
// WithLocalTransport that cannot be compared or is not equal to itself before any
// source runs, does not panic and does not close the transport. The type is
// incomparable by its fields or only by the dynamic value in an interface field, or it
// is comparable with a NaN field; the factory returns the transport of the same type
// for the targets.
func TestCollect_incomparableTransport(t *testing.T) {
	tests := []struct {
		name string
		// newTransport returns a transport that counts its closes in closed.
		newTransport func(tag string, closed *atomic.Int32) transport.Transport
	}{
		{
			name: "fields",
			newTransport: func(tag string, closed *atomic.Int32) transport.Transport {
				return incomparableTransport{
					tags: []string{tag}, onClose: func() { closed.Add(1) },
				}
			},
		},
		{
			name: "dynamic value",
			newTransport: func(tag string, closed *atomic.Int32) transport.Transport {
				return dynamicTransport{tag: []string{tag}, onClose: closed}
			},
		},
		{
			name: "NaN field",
			newTransport: func(_ string, closed *atomic.Int32) transport.Transport {
				return nanTransport{weight: math.NaN(), onClose: closed}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var closed, started atomic.Int32
			local := tt.newTransport("local", &closed)
			factory := WithTransportFactory(func(
				context.Context, config.TargetSettings,
			) (transport.Transport, error) {
				return tt.newTransport("target", &closed), nil
			})
			run := func(context.Context, *source.Runtime, string) (*source.Report, error) {
				started.Add(1)
				return &source.Report{}, nil
			}
			cfg := newConfig(t, newTarget("a", stub("s1", run)), newTarget("b", stub("s2", run)))
			var buf bytes.Buffer
			opts := append(baseOptions(cfg, &buf), WithLocalTransport(local), factory)
			sum, err := Collect(t.Context(), opts...)
			if !errors.Is(err, errLocalIncomparable) {
				t.Fatalf("Collect() error = %v, want %v", err, errLocalIncomparable)
			}
			if sum != nil {
				t.Errorf("Collect() = %+v, want nil with the error", sum)
			}
			if got := started.Load(); got != 0 {
				t.Errorf("sources started = %d, want 0", got)
			}
			if got := closed.Load(); got != 0 {
				t.Errorf("transports closed = %d, want 0", got)
			}
		})
	}
}
