package guards

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/internal/testsource"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/run"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// needSh skips the test without sh in PATH, and fails it in GitHub Actions.
func needSh(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("sh is not in PATH: %v", err)
		}
		t.Skipf("sh is not in PATH: %v", err)
	}
}

// script writes an executable sh script with body to a new temporary directory and
// returns its path.
func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hook")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// testConfig returns a configuration with the local target db, its hooks and the test
// source data with the hooks of the source.
func testConfig(t *testing.T, target, source *config.Hooks) *config.Config {
	t.Helper()
	src := testsource.Source{Path: "/srv/data",
		SourceBase: config.SourceBase{Type: testsource.Type, ID: "data", Hooks: source}}
	return &config.Config{
		Global: config.Global{Instance: "test", StateDir: t.TempDir()},
		Targets: []config.Target{{
			TargetSettings: config.TargetSettings{Name: "db", Transport: "local",
				Hooks: target},
			Sources: []config.SourceConfig{src},
		}},
	}
}

func TestMarkerDir(t *testing.T) {
	type args struct {
		c *config.Config
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "hooks in the state directory",
			args: args{c: &config.Config{Global: config.Global{StateDir: "/var/lib/x/"}}},
			want: "/var/lib/x/hooks",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MarkerDir(tt.args.c); got != tt.want {
				t.Errorf("MarkerDir() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRecoveryFactory(t *testing.T) {
	type args struct {
		target string
	}
	tests := []struct {
		name    string
		args    args
		want    string
		wantErr error
	}{
		{name: "target of the configuration", args: args{target: "db"}, want: "db"},
		{name: "target without configuration", args: args{target: "gone"},
			wantErr: ErrUnknownTarget},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var built string
			build := func(_ context.Context, s config.TargetSettings) (transport.Transport,
				error) {
				built = s.Name
				return transport.NewLocal(), nil
			}
			f := RecoveryFactory(testConfig(t, nil, nil), build)
			tr, err := f(t.Context(), tt.args.target)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("RecoveryFactory()() error = %v, want %v", err, tt.wantErr)
			}
			if built != tt.want || (tt.wantErr == nil) != (tr != nil) {
				t.Errorf("RecoveryFactory()() built %q and %v, want %q", built, tr, tt.want)
			}
		})
	}
}

func TestWrapper(t *testing.T) {
	needSh(t)
	tests := []struct {
		name string
		// hooks returns the hooks of the target and of the source; out is a file that
		// the hooks may write.
		hooks   func(t *testing.T, out string) (target, source *config.Hooks)
		opts    []Option
		wantErr error
		// wantRelease tells that the work of the target gets a release function.
		wantRelease bool
		// wantWork tells that the works of the target and of the source run.
		wantWork bool
		// wantOut is the content of the file out.
		wantOut string
	}{
		{
			name: "scopes without hooks run directly",
			hooks: func(*testing.T, string) (target, source *config.Hooks) {
				return nil, &config.Hooks{}
			},
			wantWork: true,
		},
		{
			name: "blocked target",
			hooks: func(*testing.T, string) (target, source *config.Hooks) {
				return nil, nil
			},
			opts:    []Option{WithBlocked("db")},
			wantErr: ErrNotRecovered,
		},
		{
			name: "source hook sees the variable of the target",
			hooks: func(t *testing.T, out string) (target, source *config.Hooks) {
				pre := script(t, "echo '::mega-doub::set DB_LSN=fake-lsn'")
				post := script(t, "true")
				use := script(t, `printf '%s %s' "$DB_LSN" "$MEGA_DOUB_SOURCE" > '`+out+"'")
				return &config.Hooks{Pre: &config.Hook{Command: []string{pre}},
						Post: &config.Hook{Command: []string{post}}},
					&config.Hooks{Pre: &config.Hook{Command: []string{use}}}
			},
			wantRelease: true,
			wantWork:    true,
			wantOut:     "fake-lsn data",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out")
			target, source := tt.hooks(t, out)
			c := testConfig(t, target, source)
			wrap := Wrapper(c, tt.opts...)
			tr := transport.NewLocal()
			var released, worked bool
			err := wrap(t.Context(), run.Scope{RunID: "r1", Target: "db", Transport: tr},
				func(ctx context.Context, release func(context.Context) error) error {
					released = release != nil
					scope := run.Scope{RunID: "r1", Target: "db", Source: "data",
						Transport: tr}
					return wrap(ctx, scope, func(context.Context,
						func(context.Context) error) error {
						worked = true
						return nil
					})
				})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Wrapper()() error = %v, want %v", err, tt.wantErr)
			}
			if released != tt.wantRelease || worked != tt.wantWork {
				t.Errorf("Wrapper()() release %v and work %v, want %v and %v", released,
					worked, tt.wantRelease, tt.wantWork)
			}
			got, err := os.ReadFile(out)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if strings.TrimSpace(string(got)) != tt.wantOut {
				t.Errorf("Wrapper()() hooks wrote %q, want %q", got, tt.wantOut)
			}
			entries, err := os.ReadDir(MarkerDir(c))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			for _, e := range entries {
				if !e.IsDir() {
					t.Errorf("Wrapper()() left the marker %s", e.Name())
				}
			}
		})
	}
}
