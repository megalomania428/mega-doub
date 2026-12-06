package config

import (
	"errors"
	"testing"

	"go.yaml.in/yaml/v4"
)

// errFreezerStub is the error of the decoders of the tests of the freezer registry.
var errFreezerStub = errors.New("freezer stub")

// decodeFreezerStub is a FreezerDecoder that decodes nothing.
func decodeFreezerStub(*yaml.Node, ...yaml.Option) (FreezerConfig, error) {
	return nil, errFreezerStub
}

func TestRegisterFreezer(t *testing.T) {
	type args struct {
		provider string
		dec      FreezerDecoder
	}
	type fields struct {
		registered string
	}
	tests := []struct {
		name      string
		fields    fields
		args      args
		wantPanic string
	}{
		{name: "new", args: args{provider: "test-freezer", dec: decodeFreezerStub}},
		{name: "duplicate", fields: fields{registered: "test-duplicate"},
			args:      args{provider: "test-duplicate", dec: decodeFreezerStub},
			wantPanic: `config: freezer provider "test-duplicate" is already registered`},
		{name: "nil decoder", args: args{provider: "test-nil"},
			wantPanic: `config: nil decoder for freezer provider "test-nil"`},
		{name: "empty name", args: args{dec: decodeFreezerStub},
			wantPanic: "config: empty freezer provider"},
	}
	t.Cleanup(func() {
		delete(freezerDecoders, "test-freezer")
		delete(freezerDecoders, "test-duplicate")
	})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.fields.registered != "" {
				RegisterFreezer(tt.fields.registered, decodeFreezerStub)
			}
			before := len(freezerDecoders)
			defer func() {
				r := recover()
				if tt.wantPanic == "" && r != nil || tt.wantPanic != "" && r != tt.wantPanic {
					t.Errorf("RegisterFreezer() panic = %v, want %q", r, tt.wantPanic)
				}
				want := before
				if tt.wantPanic == "" {
					want++
				}
				if len(freezerDecoders) != want {
					t.Errorf("freezerDecoders has %d entries, want %d", len(freezerDecoders),
						want)
				}
			}()
			RegisterFreezer(tt.args.provider, tt.args.dec)
			if _, ok := freezerDecoders[tt.args.provider]; !ok {
				t.Errorf("freezer provider %q is not registered", tt.args.provider)
			}
		})
	}
}

func TestFreezerDecoderFor(t *testing.T) {
	type args struct {
		provider string
	}
	RegisterFreezer("test-lookup", decodeFreezerStub)
	t.Cleanup(func() {
		delete(freezerDecoders, "test-lookup")
	})
	tests := []struct {
		name   string
		args   args
		wantOK bool
	}{
		{name: "registered", args: args{provider: "test-lookup"}, wantOK: true},
		{name: "unknown", args: args{provider: "test-unknown"}},
		{name: "empty", args: args{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := FreezerDecoderFor(tt.args.provider)
			if ok != tt.wantOK {
				t.Fatalf("FreezerDecoderFor() ok = %v, want %v", ok, tt.wantOK)
			}
			if !tt.wantOK {
				if got != nil {
					t.Errorf("FreezerDecoderFor() decoder is not nil")
				}
				return
			}
			if _, err := got(nil); !errors.Is(err, errFreezerStub) {
				t.Errorf("decoder error = %v, want %v", err, errFreezerStub)
			}
		})
	}
}
