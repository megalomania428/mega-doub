package hook

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// stubResolver is a secret.Resolver that resolves nothing.
type stubResolver struct{}

// Resolve implements secret.Resolver.
func (stubResolver) Resolve(context.Context, secret.Ref) (secret.Value, error) {
	return secret.Value{}, errStub
}

// stubTransport is a transport that differs from another one by id.
type stubTransport struct {
	transport.Transport
	id string
}

// stubFreezerConfig is a configuration of a freezer provider without own fields.
type stubFreezerConfig struct {
	config.FreezerBase
}

// Validate implements config.FreezerConfig.
func (stubFreezerConfig) Validate() []config.Problem {
	return nil
}

// stubFreezer is a Freezer that keeps the parameters it was built with.
type stubFreezer struct {
	params FreezerParams
}

// Name implements Freezer.
func (stubFreezer) Name() string {
	return "stub"
}

// Freeze implements Freezer.
func (stubFreezer) Freeze(context.Context) error {
	return nil
}

// Thaw implements Freezer.
func (stubFreezer) Thaw(context.Context) error {
	return nil
}

func TestRegister(t *testing.T) {
	type args struct {
		name string
		b    FreezerBuilder
	}
	type fields struct {
		registered string
	}
	build := func(...FreezerOption) (Freezer, error) { return nil, errStub }
	tests := []struct {
		name      string
		fields    fields
		args      args
		wantPanic string
	}{
		{name: "new", args: args{name: "test-freezer", b: build}},
		{name: "duplicate", fields: fields{registered: "test-duplicate"},
			args:      args{name: "test-duplicate", b: build},
			wantPanic: `hook: freezer "test-duplicate" is already registered`},
		{name: "nil builder", args: args{name: "test-nil"},
			wantPanic: `hook: nil builder for freezer "test-nil"`},
		{name: "empty name", args: args{b: build}, wantPanic: "hook: empty freezer name"},
	}
	t.Cleanup(func() {
		delete(freezers, "test-freezer")
		delete(freezers, "test-duplicate")
	})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.fields.registered != "" {
				Register(tt.fields.registered, build)
			}
			before := len(freezers)
			defer func() {
				r := recover()
				if tt.wantPanic == "" && r != nil || tt.wantPanic != "" && r != tt.wantPanic {
					t.Errorf("Register() panic = %v, want %q", r, tt.wantPanic)
				}
				want := before
				if tt.wantPanic == "" {
					want++
				}
				if len(freezers) != want {
					t.Errorf("freezers = %v, want %d of them", freezers, want)
				}
			}()
			Register(tt.args.name, tt.args.b)
			if _, ok := freezers[tt.args.name]; !ok {
				t.Errorf("freezer %q is not registered", tt.args.name)
			}
		})
	}
}

func TestNewFreezerParams(t *testing.T) {
	type args struct {
		opts []FreezerOption
	}
	tr := stubTransport{id: "target"}
	local := stubTransport{id: "local"}
	logger := slog.New(slog.DiscardHandler)
	cfg := stubFreezerConfig{FreezerBase: config.FreezerBase{Provider: "stub"}}
	tests := []struct {
		name string
		args args
		want FreezerParams
	}{
		{name: "empty"},
		{name: "both", args: args{opts: []FreezerOption{WithFreezerTransport(tr), nil,
			WithFreezerResolver(stubResolver{})}},
			want: FreezerParams{Transport: tr, Resolver: stubResolver{}}},
		{name: "all", args: args{opts: []FreezerOption{WithFreezerTransport(tr),
			WithFreezerLocalTransport(local), WithFreezerResolver(stubResolver{}),
			WithFreezerConfig(cfg), WithFreezerDir("/var/copy/db/pg"),
			WithFreezerLogger(logger), WithFreezerLabel("mega-doub-main-run")}},
			want: FreezerParams{Transport: tr, LocalTransport: local,
				Resolver: stubResolver{}, Config: cfg, Dir: "/var/copy/db/pg",
				Logger: logger, Label: "mega-doub-main-run"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewFreezerParams(tt.args.opts...); got != tt.want {
				t.Errorf("NewFreezerParams() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildFreezer(t *testing.T) {
	type args struct {
		name string
		opts []FreezerOption
	}
	Register("test-build", func(opts ...FreezerOption) (Freezer, error) {
		return stubFreezer{params: NewFreezerParams(opts...)}, nil
	})
	Register("test-failing", func(...FreezerOption) (Freezer, error) {
		return nil, errStub
	})
	t.Cleanup(func() {
		delete(freezers, "test-build")
		delete(freezers, "test-failing")
	})
	cfg := stubFreezerConfig{FreezerBase: config.FreezerBase{Provider: "test-build"}}
	tests := []struct {
		name       string
		args       args
		wantParams FreezerParams
		wantErr    error
		wantText   string
		// wantSame requires the error itself, without a wrapper.
		wantSame bool
	}{
		{name: "known", args: args{name: "test-build", opts: []FreezerOption{
			WithFreezerConfig(cfg), WithFreezerDir("/var/copy/db/pg"),
			WithFreezerLabel("mega-doub-main-run")}},
			wantParams: FreezerParams{Config: cfg, Dir: "/var/copy/db/pg",
				Label: "mega-doub-main-run"}},
		{name: "unknown", args: args{name: "test-unknown"}, wantErr: ErrUnknownFreezer,
			wantText: `unknown freezer provider "test-unknown"`},
		{name: "builder error", args: args{name: "test-failing"}, wantErr: errStub,
			wantText: errStub.Error(), wantSame: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := BuildFreezer(tt.args.name, tt.args.opts...)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("BuildFreezer() error = %v, want %v", err, tt.wantErr)
				}
				if err.Error() != tt.wantText {
					t.Errorf("BuildFreezer() error = %q, want %q", err, tt.wantText)
				}
				if tt.wantSame && err != tt.wantErr {
					t.Errorf("BuildFreezer() error = %#v, want the same %#v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("BuildFreezer() error = %v", err)
			}
			stub, ok := got.(stubFreezer)
			if !ok {
				t.Fatalf("BuildFreezer() = %T, want stubFreezer", got)
			}
			if stub.params != tt.wantParams {
				t.Errorf("BuildFreezer() params = %v, want %v", stub.params, tt.wantParams)
			}
		})
	}
}
