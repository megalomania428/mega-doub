// cspell:ignore testfreezer

package command

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/megalomania428/mega-doub/internal/testfreezer"
	"github.com/megalomania428/mega-doub/pkg/model"
)

// freezeMarker returns the content of a freeze marker of the provider test for the
// source of the target local.
func freezeMarker(source string) string {
	return `{"version":1,"provider":"test","target":"local","source":"` + source +
		`","written":"2026-01-02T03:04:05Z","instance":"init","run_id":"fake-run"}` + "\n"
}

func Test_handle_backupFreezeRecovery(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("rsync is not in PATH: %v", err)
		}
		t.Skipf("rsync is not in PATH: %v", err)
	}
	testfreezer.Register()
	tests := []struct {
		name string
		// failRecover fails Recover of the provider test.
		failRecover bool
		// markerSource is the source of the freeze marker.
		markerSource string
		// noTargets runs the backup without the section targets.
		noTargets bool
		want      int
		// wantRecords are the patterns of some records in their order.
		wantRecords []string
		// wantJournal is the journal of the provider in the directory of data.
		wantJournal []string
		// wantMarker tells that the freeze marker stays.
		wantMarker bool
	}{
		{
			name:         "freeze of a killed run recovered before the collection",
			markerSource: "data",
			want:         model.ExitOK,
			wantRecords: []string{
				`level=INFO msg="freezer recovered" target=local source=data ` +
					`provider=test marker_age_ms=\d+`,
				collectionStarted, sourceCompleted("local", "data")},
			wantJournal: []string{"recover ok", "freeze ok", "thaw ok"},
		},
		{
			name:         "failed recovery fails the source",
			failRecover:  true,
			markerSource: "data",
			want:         model.ExitSource,
			wantRecords: []string{
				`level=ERROR msg="freezer recovery failed" target=local source=data ` +
					`provider=test error=.+`,
				collectionStarted,
				`level=ERROR msg="source failed" target=local source=data .*error=` +
					`"freeze of a previous run is not recovered"`},
			wantJournal: []string{"recover failed"},
			wantMarker:  true,
		},
		{
			name:         "freeze marker of a source that the configuration does not have",
			markerSource: "gone",
			want:         model.ExitSource,
			wantRecords: []string{
				`level=ERROR msg="freezer recovery failed" target=local source=gone ` +
					`provider=test error="unknown source"`,
				collectionStarted, sourceCompleted("local", "data")},
			wantJournal: []string{"freeze ok", "thaw ok"},
			wantMarker:  true,
		},
		{
			name:         "freeze marker without targets",
			markerSource: "data",
			noTargets:    true,
			want:         model.ExitSource,
			wantRecords: []string{
				`level=ERROR msg="freezer recovery failed" target=local source=data ` +
					`provider=test error="unknown target"`},
			wantMarker: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			s.initialize(t)
			data := t.TempDir()
			writeFiles(t, map[string]string{filepath.Join(data, "a.txt"): "fake-data\n"})
			dst := filepath.Join(s.copyDir, "local", "data")
			marker := filepath.Join(s.stateDir, "hooks", "local",
				tt.markerSource+".freeze")
			for _, dir := range []string{filepath.Dir(marker), dst} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			writeFiles(t, map[string]string{
				marker: freezeMarker(tt.markerSource),
				filepath.Join(dst, testfreezer.StateName): "fake-label",
			})
			freeze := "{provider: test, recoverable: true, fail_recover: " +
				strconv.FormatBool(tt.failRecover) + "}"
			targets := targetLocal("[{type: files, id: data, paths: [" +
				strconv.Quote(data) + "], args: ['-aHAX', '--delete', '--exclude', " +
				testfreezer.JournalName + ", '--exclude', " + testfreezer.StateName +
				"], hooks: {freeze: " + freeze + "}}]")
			if tt.noTargets {
				targets = ""
			}
			path := s.writeTargets(t, targets)
			got, stdout, stderr := execute(t, Deps{}, "backup", "-c", path)
			if got != tt.want {
				t.Errorf("cli.Execute() = %v, want %v: %s", got, tt.want, stderr)
			}
			if stdout != "" {
				t.Errorf("cli.Execute() stdout = %q, want none", stdout)
			}
			findRecords(t, storageRecords(stderr), tt.wantRecords)
			lines, err := testfreezer.ReadJournal(dst)
			if err != nil {
				t.Fatalf("testfreezer.ReadJournal() error = %v", err)
			}
			if !reflect.DeepEqual(lines, tt.wantJournal) {
				t.Errorf("journal = %q, want %q", lines, tt.wantJournal)
			}
			_, err = os.Stat(marker)
			if exists := err == nil; exists != tt.wantMarker {
				t.Errorf("freeze marker exists %v, want %v: %v", exists, tt.wantMarker, err)
			}
		})
	}
}
