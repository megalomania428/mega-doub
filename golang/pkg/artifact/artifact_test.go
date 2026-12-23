package artifact

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// writeFile writes data to a new file in a temporary directory and returns its path.
func writeFile(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "artifact")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// panics tells whether fn panics.
func panics(fn func()) (ok bool) {
	defer func() { ok = recover() != nil }()
	fn()
	return false
}

func TestRegister(t *testing.T) {
	errTest := errors.New("test check")
	check := func(context.Context, string) error { return errTest }
	type args struct {
		kind string
		c    Check
	}
	tests := []struct {
		name      string
		args      args
		wantPanic bool
	}{
		{name: "new kind", args: args{kind: "test-kind", c: check}},
		{name: "empty kind", args: args{kind: "", c: check}, wantPanic: true},
		{name: "nil check", args: args{kind: "test-nil", c: nil}, wantPanic: true},
		{name: "built-in kind", args: args{kind: KindTar, c: check}, wantPanic: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Cleanup(func() {
				mu.Lock()
				defer mu.Unlock()
				if !tt.wantPanic {
					delete(checks, tt.args.kind)
				}
			})
			if got := panics(func() { Register(tt.args.kind, tt.args.c) }); got != tt.wantPanic {
				t.Fatalf("Register() panic = %v, want %v", got, tt.wantPanic)
			}
			if tt.wantPanic {
				return
			}
			if err := Verify(context.Background(), tt.args.kind, ""); !errors.Is(err, errTest) {
				t.Errorf("Verify() error = %v, want %v", err, errTest)
			}
			if !panics(func() { Register(tt.args.kind, tt.args.c) }) {
				t.Errorf("second Register() did not panic")
			}
		})
	}
}

func TestRegisterLayout(t *testing.T) {
	layout := func(rel string, _ bool) (string, string) { return rel, "test-kind" }
	type args struct {
		sourceType string
		l          Layout
	}
	tests := []struct {
		name      string
		args      args
		wantPanic bool
	}{
		{name: "new type", args: args{sourceType: "test-type", l: layout}},
		{name: "empty type", args: args{sourceType: "", l: layout}, wantPanic: true},
		{name: "nil layout", args: args{sourceType: "test-nil", l: nil}, wantPanic: true},
		{name: "built-in type", args: args{sourceType: "pg_dump", l: layout}, wantPanic: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Cleanup(func() {
				mu.Lock()
				defer mu.Unlock()
				if !tt.wantPanic {
					delete(layouts, tt.args.sourceType)
				}
			})
			got := panics(func() { RegisterLayout(tt.args.sourceType, tt.args.l) })
			if got != tt.wantPanic {
				t.Fatalf("RegisterLayout() panic = %v, want %v", got, tt.wantPanic)
			}
			if tt.wantPanic {
				return
			}
			types := func(string, string) string { return tt.args.sourceType }
			arts := Artifacts([]File{{Path: "t/s/f", Size: 1}}, types)
			if len(arts) != 1 || arts[0].Kind != "test-kind" || arts[0].Path != "t/s/f" {
				t.Errorf("Artifacts() = %+v, want one test-kind artifact t/s/f", arts)
			}
		})
	}
}

func TestVerify(t *testing.T) {
	type args struct {
		kind string
		path string
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "unregistered kind, data",
			args: args{kind: "test-none", path: writeFile(t, []byte("x"))},
		},
		{
			name:    "unregistered kind, empty file",
			args:    args{kind: "test-none", path: writeFile(t, nil)},
			wantErr: true,
		},
		{name: "unknown, data", args: args{kind: KindUnknown, path: writeFile(t, []byte("x"))}},
		{
			name:    "unknown, empty file",
			args:    args{kind: KindUnknown, path: writeFile(t, nil)},
			wantErr: true,
		},
		{name: "unknown, directory", args: args{kind: KindUnknown, path: t.TempDir()}},
		{
			name:    "unknown, missing file",
			args:    args{kind: KindUnknown, path: filepath.Join(t.TempDir(), "missing")},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Verify(context.Background(), tt.args.kind, tt.args.path)
			if (err != nil) != tt.wantErr {
				t.Errorf("Verify() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
