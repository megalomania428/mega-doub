// cspell:ignore mongodump mongoexport mongox

package mongox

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
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/topology"
)

// childEnv makes the test binary the child of the test that its value names.
const childEnv = "MEGA_DOUB_TEST_MONGOX_CHILD"

// homeVars are the home, the XDG base and the Windows application data directories: a
// child gets an empty directory of its own for each of them.
var homeVars = []string{
	"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME",
	"XDG_RUNTIME_DIR", "APPDATA", "LOCALAPPDATA",
}

// childCommand returns the command that runs the test binary as the child of the test
// with the name. The child gets the directory root/<lower case name> for each of
// homeVars, which childCommand makes.
func childCommand(t *testing.T, name, root string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := []string{childEnv + "=" + name}
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		if key != childEnv && !slices.Contains(homeVars, key) {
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
	cmd := exec.Command(exe, "-test.run=^"+name+"$", "-test.count=1", "-test.v")
	cmd.Env = env
	return cmd
}

// runChild runs the child of childCommand. The test fails unless the output of the
// child has the line of the pass of this very test: the exit code 0 alone is not
// enough.
func runChild(t *testing.T, name, root string) {
	t.Helper()
	out, err := childCommand(t, name, root).CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v, output:\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("--- PASS: "+name+" (")) {
		t.Fatalf("the child did not pass %s, output:\n%s", name, out)
	}
}

// checkHomes fails the test if root, the root of childCommand, has anything but the
// empty directories of homeVars.
func checkHomes(t *testing.T, root string) {
	t.Helper()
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

// The import of mongodump, mongoexport and the driver keeps the standard logger and
// slog.Default as they are, writes nothing in the home and the XDG base directories and
// runs the init of common/db, which lowers the minimum wire version of the driver.
func TestImport(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runImportChild(t)
		return
	}
	root := t.TempDir()
	runChild(t, t.Name(), root)
	checkHomes(t, root)
}

// runImportChild checks the loggers and the effect of the init of common/db in the child.
func runImportChild(t *testing.T) {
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
	if slog.Default().Enabled(context.Background(), slog.LevelDebug) {
		t.Error("slog.Default() takes debug records, want info as the lowest level")
	}
	if got := topology.SupportedWireVersions.Min; got != 8 {
		t.Errorf("topology.SupportedWireVersions.Min = %d, want 8", got)
	}
	if got := topology.MinSupportedMongoDBVersion; got != "4.2" {
		t.Errorf("topology.MinSupportedMongoDBVersion = %q, want 4.2", got)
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
