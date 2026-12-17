package guards

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/run"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// countingTransport is a transport that counts the calls of Close; nothing calls its
// other methods.
type countingTransport struct {
	transport.Transport
	closed int
}

// Close implements transport.Transport.
func (tr *countingTransport) Close() error {
	tr.closed++
	return nil
}

func TestFreezerFactory(t *testing.T) {
	registerProbes()
	res := &probeResolver{name: "secrets"}
	local := &probeTransport{name: "local"}
	tests := []struct {
		name  string
		scope hook.Scope
		// noFreeze leaves hooks.freeze out of the source.
		noFreeze bool
		buildErr error
		wantErr  error
	}{
		{name: "freezer of the source",
			scope: hook.Scope{Instance: "old", RunID: "r0", Target: "db", Source: "data"}},
		{name: "target without configuration",
			scope: hook.Scope{Target: "gone", Source: "data"}, wantErr: ErrUnknownTarget},
		{name: "source without configuration",
			scope: hook.Scope{Target: "db", Source: "gone"}, wantErr: ErrUnknownSource},
		{name: "source without freeze", noFreeze: true,
			scope: hook.Scope{Target: "db", Source: "data"}, wantErr: ErrNoFreeze},
		{name: "failed transport",
			scope:    hook.Scope{Target: "db", Source: "data"},
			buildErr: errors.New("no transport"), wantErr: errors.New("no transport")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var params hook.FreezerParams
			fc := probeConfig{FreezerBase: config.FreezerBase{Provider: probeProvider},
				sink: &params}
			hooks := &config.Hooks{Freeze: &config.Freeze{Config: fc}}
			if tt.noFreeze {
				hooks = nil
			}
			c := testConfig(t, nil, hooks)
			c.Global.CopyDir = t.TempDir()
			tr := &countingTransport{}
			build := func(context.Context, config.TargetSettings) (transport.Transport,
				error) {
				if tt.buildErr != nil {
					return nil, tt.buildErr
				}
				return tr, nil
			}
			factory := FreezerFactory(c, build, WithSecrets(res), WithLocalTransport(local),
				WithLogger(slog.New(slog.DiscardHandler)))
			f, closeFreezer, err := factory(t.Context(), tt.scope)
			if tt.wantErr != nil {
				if err == nil || (!errors.Is(err, tt.wantErr) &&
					err.Error() != tt.wantErr.Error()) || f != nil {
					t.Fatalf("FreezerFactory()() = %v, %v, want error %v", f, err,
						tt.wantErr)
				}
				if tr.closed != 0 {
					t.Errorf("FreezerFactory()() closed the transport %d times, want 0",
						tr.closed)
				}
				return
			}
			if err != nil || f == nil || closeFreezer == nil {
				t.Fatalf("FreezerFactory()() = %v, %v, want a freezer", f, err)
			}
			wantDir := filepath.Join(c.Global.CopyDir, "db", "data")
			if params.Config != fc || params.Dir != wantDir || params.Transport != tr ||
				params.Label != "mega-doub-old-r0" || params.Resolver != res ||
				params.LocalTransport != local || params.Logger == nil {
				t.Errorf("FreezerFactory()() parameters %+v, want the configuration, %s, "+
					"the transport of the target, mega-doub-old-r0 and the options",
					params, wantDir)
			}
			if tr.closed != 0 {
				t.Errorf("FreezerFactory()() closed the transport before the function")
			}
			closeFreezer()
			if tr.closed != 1 {
				t.Errorf("FreezerFactory()() function closed the transport %d times, "+
					"want 1", tr.closed)
			}
		})
	}
}

func TestWrapper_frozen(t *testing.T) {
	tests := []struct {
		name     string
		source   string
		wantErr  error
		wantWork bool
	}{
		{name: "frozen source fails", source: "data", wantErr: ErrFreezeNotRecovered},
		{name: "other source works", source: "other", wantWork: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := testConfig(t, nil, nil)
			wrap := Wrapper(c, WithFrozen(hook.Scope{Target: "db", Source: "data"}))
			worked := false
			scope := run.Scope{RunID: "r1", Target: "db", Source: tt.source,
				Dir: t.TempDir(), Transport: transport.NewLocal()}
			err := wrap(t.Context(), scope,
				func(context.Context, func(context.Context) error) error {
					worked = true
					return nil
				})
			if !errors.Is(err, tt.wantErr) || worked != tt.wantWork {
				t.Errorf("Wrapper()() error = %v and work %v, want %v and %v", err, worked,
					tt.wantErr, tt.wantWork)
			}
		})
	}
}
