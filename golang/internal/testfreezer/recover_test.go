// cspell:ignore testfreezer

package testfreezer

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
)

// buildTest builds the freezer of cfg in dir and fails the test on an error.
func buildTest(t *testing.T, cfg Config, dir string) hook.Freezer {
	t.Helper()
	cfg.FreezerBase = config.FreezerBase{Provider: Provider}
	f, err := build(hook.WithFreezerConfig(cfg), hook.WithFreezerDir(dir),
		hook.WithFreezerLabel("fake-label"))
	if err != nil {
		t.Fatalf("build() error = %v", err)
	}
	return f
}

// stateExists reports whether the file of the freeze is in dir.
func stateExists(t *testing.T, dir string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, StateName))
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}

func Test_recoverable(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		// thaw runs Thaw after Freeze in the first freezer.
		thaw bool
		// wantRecoverer tells that the freezer is a hook.Recoverer.
		wantRecoverer bool
		// wantState tells that the file of the freeze stays after the first freezer.
		wantState bool
		// wantErr tells that Recover of the second freezer fails.
		wantErr     bool
		wantJournal []string
		// wantAfter tells that the file of the freeze stays after Recover.
		wantAfter bool
	}{
		{
			name: "freezer without recoverable", cfg: Config{},
			wantJournal: []string{"freeze ok"},
		},
		{
			name: "freeze left to another freezer", cfg: Config{Recoverable: true},
			wantRecoverer: true, wantState: true,
			wantJournal: []string{"freeze ok", "recover ok"},
		},
		{
			name: "thawed freeze", cfg: Config{Recoverable: true}, thaw: true,
			wantRecoverer: true,
			wantJournal:   []string{"freeze ok", "thaw ok", "recover idle"},
		},
		{
			name: "failed recover", cfg: Config{Recoverable: true, FailRecover: true},
			wantRecoverer: true, wantState: true, wantErr: true,
			wantJournal: []string{"freeze ok", "recover failed"}, wantAfter: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			first := buildTest(t, tt.cfg, dir)
			if err := first.Freeze(t.Context()); err != nil {
				t.Fatalf("Freeze() error = %v", err)
			}
			if tt.thaw {
				if err := first.Thaw(t.Context()); err != nil {
					t.Fatalf("Thaw() error = %v", err)
				}
			}
			if got := stateExists(t, dir); got != tt.wantState {
				t.Errorf("file of the freeze %v, want %v", got, tt.wantState)
			}
			r, ok := buildTest(t, tt.cfg, dir).(hook.Recoverer)
			if ok != tt.wantRecoverer {
				t.Fatalf("build() is a hook.Recoverer %v, want %v", ok, tt.wantRecoverer)
			}
			if ok {
				err := r.Recover(t.Context())
				if (err != nil) != tt.wantErr || (err != nil && !errors.Is(err, errRecover)) {
					t.Errorf("Recover() error = %v, want an error %v", err, tt.wantErr)
				}
			}
			if got := stateExists(t, dir); got != tt.wantAfter {
				t.Errorf("file of the freeze after Recover %v, want %v", got, tt.wantAfter)
			}
			lines, err := ReadJournal(dir)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(lines, tt.wantJournal) {
				t.Errorf("journal %q, want %q", lines, tt.wantJournal)
			}
		})
	}
}
