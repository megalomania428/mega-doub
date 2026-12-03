package hook

import (
	"context"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// stubResolver is a secret.Resolver that resolves nothing.
type stubResolver struct{}

// Resolve implements secret.Resolver.
func (stubResolver) Resolve(context.Context, secret.Ref) (secret.Value, error) {
	return secret.Value{}, errStub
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
	tr := transport.NewLocal()
	tests := []struct {
		name string
		args args
		want FreezerParams
	}{
		{name: "empty"},
		{name: "both", args: args{opts: []FreezerOption{WithFreezerTransport(tr), nil,
			WithFreezerResolver(stubResolver{})}},
			want: FreezerParams{Transport: tr, Resolver: stubResolver{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewFreezerParams(tt.args.opts...); got != tt.want {
				t.Errorf("NewFreezerParams() = %v, want %v", got, tt.want)
			}
		})
	}
}
