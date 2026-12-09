// cspell:ignore rclonex

package rclonex

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rclone/rclone/fs"
)

// childEnv makes the test binary the child of the test that its value names.
const childEnv = "MEGA_DOUB_TEST_RCLONEX_CHILD"

// homeVars are the home, the XDG base and the Windows application data directories: a
// child gets an empty directory of its own for each of them.
var homeVars = []string{
	"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME",
	"XDG_RUNTIME_DIR", "APPDATA", "LOCALAPPDATA",
}

// runChild runs the test binary as the child of the test with the name and returns its
// combined output. The child gets the directory root/<lower case name> for each of
// homeVars, which runChild makes, the extra variables and no other RCLONE_* in its
// environment and no --config in its arguments. The test fails unless the output of the
// child has the line of the pass of this very test: the exit code 0 alone is not enough.
func runChild(t *testing.T, name, root string, extra ...string) []byte {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := []string{childEnv + "=" + name}
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		if !strings.HasPrefix(key, "RCLONE_") && !slices.Contains(homeVars, key) {
			env = append(env, pair)
		}
	}
	for _, key := range homeVars {
		dir := filepath.Join(root, strings.ToLower(key))
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		env = append(env, key+"="+dir)
	}
	env = append(env, extra...)
	cmd := exec.Command(exe, "-test.run=^"+name+"$", "-test.count=1", "-test.v")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v, output:\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("--- PASS: "+name+" (")) {
		t.Fatalf("the child did not pass %s, output:\n%s", name, out)
	}
	return out
}

// The import of rclone and both descriptions keep the standard logger and slog.Default
// as they are and write nothing in the home and the XDG base directories. The child runs
// without --config in its arguments and without RCLONE_* in its environment, when the
// init of upstream rclone makes the directory rclone in XDG_CONFIG_HOME and the init of
// the module rclone.invalid does not.
func TestImport(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runImportChild(t)
		return
	}
	root := t.TempDir()
	runChild(t, t.Name(), root)
	allowed := map[string]bool{".": true}
	for _, name := range homeVars {
		allowed[strings.ToLower(name)] = true
	}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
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

// An invalid RCLONE_TRANSFERS at the start of the process does not end it: the init of
// the module rclone.invalid logs the error and keeps the defaults of the block main.
func TestImportInvalidEnvironment(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runInvalidEnvironmentChild(t)
		return
	}
	out := runChild(t, t.Name(), t.TempDir(), "RCLONE_TRANSFERS=abc")
	if want := `Failed to load "main" default values`; !bytes.Contains(out, []byte(want)) {
		t.Errorf("the output of the child lacks %q:\n%s", want, out)
	}
}

// runInvalidEnvironmentChild checks in the child that transfers has its default.
func runInvalidEnvironmentChild(t *testing.T) {
	opt, ok := GlobalOptions()["transfers"]
	if !ok {
		t.Fatal("GlobalOptions() has no transfers")
	}
	want, err := strconv.Atoi(opt.Default)
	if err != nil {
		t.Fatalf("the default of transfers %q: %v", opt.Default, err)
	}
	if got := fs.GetConfig(context.Background()).Transfers; got != want {
		t.Errorf("transfers = %d, want the default %d", got, want)
	}
}
