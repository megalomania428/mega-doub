// cspell:ignore bwlimit tpslimit

package command

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/model"
)

// rcloneLimits is the pattern of the record of the setup of rclone with the bwlimit 1M
// of the source.
const rcloneLimits = `level=INFO msg="rclone limits" bwlimit=1Mi tpslimit=0 ` +
	`tpslimit_burst=\d+`

// A backup sets rclone up only with an rclone source: a backup of another source writes
// no record rclone limits, a backup of an rclone source writes it with the limits of its
// flags before the collection and copies the files of its path.
func Test_handle_backupRclone(t *testing.T) {
	s := newInitSetup(t)
	s.initialize(t)
	got, _, stderr := execute(t, Deps{}, "backup", "-c", s.write(t))
	if got != model.ExitOK {
		t.Fatalf("cli.Execute() = %v, want %v: %s", got, model.ExitOK, stderr)
	}
	if strings.Contains(stderr, `msg="rclone limits"`) {
		t.Errorf("cli.Execute() stderr = %q, want no record rclone limits", stderr)
	}
	src := filepath.Join(s.dir, "src")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, map[string]string{filepath.Join(src, "a.txt"): "fake-rclone\n"})
	path := s.writeTargets(t, targetLocal("[{type: rclone, id: data, "+
		"remote: {type: local}, path: "+strconv.Quote(src)+", flags: {bwlimit: 1M}}]"))
	got, _, stderr = execute(t, Deps{}, "backup", "-c", path)
	if got != model.ExitOK {
		t.Fatalf("cli.Execute() = %v, want %v: %s", got, model.ExitOK, stderr)
	}
	findRecords(t, storageRecords(stderr), []string{
		rcloneLimits,
		collectionStarted,
		sourceCompleted("local", "data"),
		s.backupRecord(t, 2),
	})
	content, err := os.ReadFile(filepath.Join(s.copyDir, "local", "data", "a.txt"))
	if err != nil || string(content) != "fake-rclone\n" {
		t.Errorf("copy of a.txt = %q, %v, want %q", content, err, "fake-rclone\n")
	}
}
