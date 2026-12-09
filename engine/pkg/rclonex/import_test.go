// cspell:ignore rclonex

package rclonex

import (
	"bytes"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// childEnv makes the test binary the child of TestImport.
const childEnv = "MEGA_DOUB_TEST_RCLONEX_CHILD"

// homeVars are the home and the XDG base directories: the child of TestImport gets an
// empty directory of its own for each of them.
var homeVars = []string{
	"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME",
	"XDG_RUNTIME_DIR",
}

// The import of rclone and both descriptions keep the standard logger and slog.Default
// as they are and write nothing in the home and the XDG base directories but the empty
// directory rclone in XDG_CONFIG_HOME, which the init of rclone makes until the patch of
// rclone removes it. The child runs without --config in its arguments and without
// RCLONE_* in its environment.
func TestImport(t *testing.T) {
	if os.Getenv(childEnv) != "" {
		runImportChild(t)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	env := []string{childEnv + "=1"}
	for _, pair := range os.Environ() {
		name, _, _ := strings.Cut(pair, "=")
		if !strings.HasPrefix(name, "RCLONE_") && !slices.Contains(homeVars, name) {
			env = append(env, pair)
		}
	}
	allowed := map[string]bool{".": true}
	for _, name := range homeVars {
		dir := strings.ToLower(name)
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		env = append(env, name+"="+filepath.Join(root, dir))
		allowed[dir] = true
	}
	allowed[filepath.Join("xdg_config_home", "rclone")] = true
	cmd := exec.Command(exe, "-test.run=^TestImport$", "-test.count=1")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v, output:\n%s", err, out)
	}
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if !entry.IsDir() || !allowed[rel] {
			t.Errorf("the child made %s", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// runImportChild calls both descriptions and checks the loggers in the child.
func runImportChild(t *testing.T) {
	if len(Backends()) == 0 || len(GlobalOptions()) == 0 {
		t.Errorf("descriptions: %d backends, %d global options, want both non-empty",
			len(Backends()), len(GlobalOptions()))
	}
	if got := log.Writer(); got != os.Stderr {
		t.Errorf("log.Writer() = %v, want os.Stderr", got)
	}
	if got := log.Flags(); got != log.LstdFlags {
		t.Errorf("log.Flags() = %v, want log.LstdFlags", got)
	}
	if got := log.Prefix(); got != "" {
		t.Errorf("log.Prefix() = %q, want empty", got)
	}
	if got := fmt.Sprintf("%T", slog.Default().Handler()); got != "*slog.defaultHandler" {
		t.Errorf("slog.Default().Handler() is %s, want *slog.defaultHandler", got)
	}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	log.SetFlags(0)
	slog.Default().Info("probe")
	log.SetOutput(os.Stderr)
	log.SetFlags(log.LstdFlags)
	if got := buf.String(); got != "INFO probe\n" {
		t.Errorf("slog.Default().Info(probe) wrote %q to log, want %q", got, "INFO probe\n")
	}
}
