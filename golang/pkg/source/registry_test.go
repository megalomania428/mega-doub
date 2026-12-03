package source

import (
	"context"
	"errors"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
)

// testConfig is a source configuration of any type for the registry tests.
type testConfig struct {
	config.SourceBase
}

func (testConfig) Validate() []config.Problem {
	return nil
}

// testSource is the source the test builders make.
type testSource struct {
	id string
}

func (s testSource) ID() string {
	return s.id
}

func (testSource) Run(context.Context, *Runtime, string) (*Report, error) {
	return &Report{}, nil
}

// register adds a builder for the test and removes it afterwards.
func register(t *testing.T, sourceType string, b Builder) {
	t.Helper()
	Register(sourceType, b)
	t.Cleanup(func() { delete(builders, sourceType) })
}

func TestRegister(t *testing.T) {
	build := func(cfg config.SourceConfig) (Source, error) {
		return testSource{id: cfg.SourceID()}, nil
	}
	tests := []struct {
		name      string
		builder   Builder
		duplicate bool
		wantPanic string
	}{
		{name: "new type", builder: build},
		{
			name:      "duplicate type",
			builder:   build,
			duplicate: true,
			wantPanic: `source: source type "registry-test" is already registered`,
		},
		{
			name:      "nil builder",
			wantPanic: `source: nil builder for source type "registry-test"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.duplicate {
				register(t, "registry-test", build)
			}
			defer func() {
				got, _ := recover().(string)
				if got != tt.wantPanic {
					t.Errorf("Register() panic = %q, want %q", got, tt.wantPanic)
				}
			}()
			register(t, "registry-test", tt.builder)
		})
	}
}

func TestBuild(t *testing.T) {
	errBuilder := errors.New("broken configuration")
	register(t, "build-test", func(cfg config.SourceConfig) (Source, error) {
		return testSource{id: cfg.SourceID()}, nil
	})
	register(t, "build-test-error", func(config.SourceConfig) (Source, error) {
		return nil, errBuilder
	})
	tests := []struct {
		name    string
		cfg     config.SourceConfig
		wantID  string
		wantErr error
		wantMsg string
	}{
		{
			name:   "registered type",
			cfg:    testConfig{config.SourceBase{Type: "build-test", ID: "etc"}},
			wantID: "etc",
		},
		{
			name:    "unknown type",
			cfg:     testConfig{config.SourceBase{Type: "build-test-missing", ID: "etc"}},
			wantErr: ErrUnknownType,
			wantMsg: `unknown source type "build-test-missing"`,
		},
		{
			name:    "builder error",
			cfg:     testConfig{config.SourceBase{Type: "build-test-error", ID: "etc"}},
			wantErr: errBuilder,
		},
		{name: "nil configuration", wantErr: errNoConfig},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Build(tt.cfg)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Build() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantMsg != "" && err.Error() != tt.wantMsg {
				t.Errorf("Build() error = %q, want %q", err, tt.wantMsg)
			}
			if tt.wantErr != nil {
				return
			}
			if got == nil || got.ID() != tt.wantID {
				t.Errorf("Build() = %v, want ID %q", got, tt.wantID)
			}
		})
	}
}

func TestSkipError_Error(t *testing.T) {
	tests := []struct {
		name   string
		reason string
		want   string
	}{
		{name: "reason", reason: "maintenance", want: "skipped: maintenance"},
		{name: "empty", want: "skipped"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := &SkipError{Reason: tt.reason}
			if got := e.Error(); got != tt.want {
				t.Errorf("SkipError.Error() = %q, want %q", got, tt.want)
			}
		})
	}
}
