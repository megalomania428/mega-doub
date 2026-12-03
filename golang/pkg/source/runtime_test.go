package source

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
)

func TestRuntime_Release(t *testing.T) {
	errRelease := errors.New("thaw failed")
	tests := []struct {
		name      string
		rt        func(calls *int) *Runtime
		wantErr   error
		wantCalls int
	}{
		{
			name: "without function",
			rt:   func(*int) *Runtime { return &Runtime{} },
		},
		{
			name: "nil runtime",
			rt:   func(*int) *Runtime { return nil },
		},
		{
			name: "function runs once",
			rt: func(calls *int) *Runtime {
				rt := &Runtime{}
				SetRelease(rt, func(context.Context) error {
					*calls++
					return nil
				})
				return rt
			},
			wantCalls: 1,
		},
		{
			name: "error of the first call is repeated",
			rt: func(calls *int) *Runtime {
				rt := &Runtime{}
				SetRelease(rt, func(context.Context) error {
					*calls++
					return errRelease
				})
				return rt
			},
			wantErr:   errRelease,
			wantCalls: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls int
			rt := tt.rt(&calls)
			for i := range 2 {
				err := rt.Release(context.Background())
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("call %d: Release() = %v, want %v", i+1, err, tt.wantErr)
				}
			}
			if calls != tt.wantCalls {
				t.Errorf("the function ran %d times, want %d", calls, tt.wantCalls)
			}
		})
	}
}

// TestRuntime_Release_copy checks that a copy of the runtime shares the release state.
func TestRuntime_Release_copy(t *testing.T) {
	var calls int
	rt := &Runtime{RunID: "run"}
	SetRelease(rt, func(context.Context) error {
		calls++
		return nil
	})
	clone := *rt
	if err := clone.Release(context.Background()); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	if err := rt.Release(context.Background()); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	if calls != 1 {
		t.Errorf("the function ran %d times, want 1", calls)
	}
}

func TestRuntime_Logger(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tests := []struct {
		name string
		rt   *Runtime
		want *slog.Logger // nil means a logger that discards the records
	}{
		{name: "set", rt: &Runtime{Log: logger}, want: logger},
		{name: "nil logger", rt: &Runtime{}},
		{name: "nil runtime"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.rt.Logger()
			if got == nil {
				t.Fatal("Runtime.Logger() = nil")
			}
			if tt.want != nil {
				if got != tt.want {
					t.Error("Runtime.Logger() is not the set logger")
				}
				return
			}
			if got.Enabled(context.Background(), slog.LevelError) {
				t.Error("Runtime.Logger() keeps records, want slog.DiscardHandler")
			}
		})
	}
}
