// cspell:ignore doub

package config_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
)

// own is a problem or a warning of one path: the position and a fragment of the
// message.
type own struct {
	path         string
	line, column int
	msg          string
}

// validateOwn loads content, validates it and returns the problems and the warnings
// whose paths start with one of prefixes.
func validateOwn(t *testing.T, content string, prefixes ...string) ([]config.Problem,
	[]config.Problem) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "main.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	result := config.Validate(loaded)
	keep := func(all []config.Problem) []config.Problem {
		var kept []config.Problem
		for _, p := range all {
			for _, prefix := range prefixes {
				if strings.HasPrefix(p.Path, prefix) {
					kept = append(kept, p)
					break
				}
			}
		}
		return kept
	}
	return keep(result.Problems), keep(result.Warnings)
}

// compareOwn compares got with want by path, position and a fragment of the message.
func compareOwn(t *testing.T, kind string, got []config.Problem, want []own) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("Validate() %s = %v, want %v", kind, got, want)
	}
	for i, w := range want {
		p := got[i]
		if p.Path != w.path || p.Line != w.line || p.Column != w.column ||
			!strings.Contains(p.Message, w.msg) {
			t.Errorf("Validate() %s %d = %v, want %d:%d: %s: …%s…", kind, i, p, w.line,
				w.column, w.path, w.msg)
		}
	}
}

func TestValidate_check(t *testing.T) {
	// The warnings of the expensive levels name the flag of backup that allows them.
	const (
		chunk = "checking the chunks downloads the chunks that are not verified yet, " +
			"a full pass downloads each chunk of the checked revisions and backup " +
			"makes it only with --accept-large-expensive-downloads"
		file = "checking the files downloads and restores each file of the new " +
			"revision, backup runs it only with --accept-large-expensive-downloads"
		whole = "a test restore of the whole revision downloads all of it, backup runs " +
			"it only with --accept-large-expensive-downloads"
	)
	tests := []struct {
		name     string
		lines    string
		want     []own
		warnings []own
	}{
		{name: "defaults", lines: "  every: 168h\n"},
		{
			name:  "threads and max revisions",
			lines: "  threads: 0\n  chunks_max_revisions: 0\n",
			want: []own{{"check.threads", 3, 12, "must be at least 1"},
				{"check.chunks_max_revisions", 4, 25, "must be at least 1"}},
		},
		{
			name:  "negative threads with check disabled",
			lines: "  enabled: false\n  threads: -1\n",
			want:  []own{{"check.threads", 4, 12, "must be at least 1"}},
		},
		{
			name: "periods of enabled levels",
			lines: "  test_restore: true\n  test_restore_every: 0s\n  chunks: true\n" +
				"  chunks_every: 0s\n  files: true\n  files_every: -1h\n",
			want: []own{
				{"check.test_restore_every", 4, 23,
					"must be greater than zero when check and test_restore are enabled"},
				{"check.chunks_every", 6, 17,
					"must be greater than zero when check and chunks are enabled"},
				{"check.files_every", 8, 16, "must not be negative"},
			},
			warnings: []own{{"check.chunks", 5, 11, chunk}, {"check.files", 7, 10, file}},
		},
		{
			name:  "periods of disabled levels",
			lines: "  test_restore_every: 0s\n  chunks_every: 0s\n  files_every: -1h\n",
		},
		{
			name: "levels with check disabled",
			lines: "  enabled: false\n  test_restore: true\n  test_restore_bytes: 0\n" +
				"  chunks: true\n  files: true\n  files_every: 0s\n",
		},
		{
			// The inherited zero is reported at check.every only.
			name:     "inherited zero period",
			lines:    "  every: 0s\n  test_restore: true\n  chunks: true\n",
			want:     []own{{"check.every", 3, 10, "must be greater than zero when check is"}},
			warnings: []own{{"check.chunks", 5, 11, chunk}},
		},
		{
			name:  "zero size budget",
			lines: "  test_restore: true\n  test_restore_bytes: 0\n",
			want: []own{{"check.test_restore_bytes", 4, 23,
				"must be greater than zero when check and test_restore are enabled"}},
		},
		{
			name:  "zero share budget",
			lines: "  test_restore: true\n  test_restore_bytes: 0%\n",
			want: []own{{"check.test_restore_bytes", 4, 23,
				"must be greater than zero when check and test_restore are enabled"}},
		},
		{
			name:  "share above 100%",
			lines: "  test_restore: true\n  test_restore_bytes: 100.01%\n",
			want:  []own{{"check.test_restore_bytes", 4, 23, "must not exceed 100%"}},
		},
		{name: "whole share", lines: "  test_restore: true\n  test_restore_bytes: 100%\n"},
		{name: "small share", lines: "  test_restore: true\n  test_restore_bytes: 0.01%\n"},
		{
			name:     "whole revision",
			lines:    "  test_restore: true\n  test_restore_bytes: -1\n",
			warnings: []own{{"check.test_restore_bytes", 4, 23, whole}},
		},
		{
			name:  "budget of a disabled test restore",
			lines: "  test_restore_bytes: 0\n  test_restore_every: 0s\n",
		},
		{name: "whole revision with test restore off", lines: "  test_restore_bytes: -1\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems, warnings := validateOwn(t, "---\ncheck:\n"+tt.lines, "check")
			compareOwn(t, "problems", problems, tt.want)
			compareOwn(t, "warnings", warnings, tt.warnings)
		})
	}
}

func TestValidate_restoreDir(t *testing.T) {
	// document returns a configuration with the storage url at 3:8 and the global
	// section from the line 6, restore_dir at 9:16 when it is set.
	document := func(url, copyDir, restoreDir string) string {
		content := "---\nstorage:\n  url: " + url + "\n  snapshot_id: main\n" +
			"  password: env:PASSWORD\nglobal:\n  copy_dir: " + copyDir +
			"\n  state_dir: /srv/state\n"
		if restoreDir != "" {
			content += "  restore_dir: " + restoreDir + "\n"
		}
		return content
	}
	tests := []struct {
		name                     string
		url, copyDir, restoreDir string
		want                     []own
	}{
		{name: "default", url: "/data/storage", copyDir: "/srv/copy"},
		{name: "relative", url: "/data/storage", copyDir: "/srv/copy",
			restoreDir: "srv/restore",
			want:       []own{{"global.restore_dir", 9, 16, `"srv/restore" must be an absolute`}}},
		{name: "empty", url: "/data/storage", copyDir: "/srv/copy", restoreDir: "''",
			want: []own{{"global.restore_dir", 9, 16, "must be an absolute path"}}},
		{name: "equal to the copy directory", url: "/data/storage", copyDir: "/srv/copy",
			restoreDir: "/srv/copy/",
			want:       []own{{"global.restore_dir", 9, 16, "must differ from global.copy_dir"}}},
		{name: "inside the copy directory", url: "/data/storage", copyDir: "/srv/copy",
			restoreDir: "/srv/copy/restore",
			want: []own{{"global.restore_dir", 9, 16,
				"must not be inside global.copy_dir"}}},
		{name: "inside the state directory after cleaning", url: "/data/storage",
			copyDir: "/srv/copy", restoreDir: "/srv/other/../state/restore",
			want: []own{{"global.restore_dir", 9, 16,
				"must not be inside global.state_dir"}}},
		{name: "holding both directories", url: "/data/storage", copyDir: "/srv/copy",
			restoreDir: "/srv",
			want: []own{{"global.restore_dir", 9, 16, "must not hold global.copy_dir"},
				{"global.restore_dir", 9, 16, "must not hold global.state_dir"}}},
		{name: "next to the directories", url: "/data/storage", copyDir: "/srv/copy",
			restoreDir: "/srv/copy2"},
		{name: "inside a relative copy directory", url: "/data/storage", copyDir: "srv/copy",
			restoreDir: "/srv/copy/restore"},
		{name: "storage inside the restore directory", url: "/data/restore/storage",
			copyDir: "/srv/copy", restoreDir: "/data/restore",
			want: []own{{"storage.url", 3, 8, "must not be inside global.restore_dir"}}},
		{name: "storage holding the restore directory", url: "flat:///data",
			copyDir: "/srv/copy", restoreDir: "/data/restore",
			want: []own{{"storage.url", 3, 8, "must not hold global.restore_dir"}}},
		{name: "storage equal to the restore directory", url: "samba:///data/restore",
			copyDir: "/srv/copy", restoreDir: "/data/restore/",
			want: []own{{"storage.url", 3, 8, "must differ from global.restore_dir"}}},
		{name: "network storage inside the restore directory",
			url:     "sftp://u@h.example.invalid/data/restore/storage",
			copyDir: "/srv/copy", restoreDir: "/data/restore"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems, _ := validateOwn(t, document(tt.url, tt.copyDir, tt.restoreDir),
				"global.restore_dir", "storage.url")
			compareOwn(t, "problems", problems, tt.want)
		})
	}
}

func TestShow_check(t *testing.T) {
	const storage = "---\nstorage:\n  url: /srv/backup\n  snapshot_id: main\n" +
		"  password: env:PASSWORD\n"
	tests := []struct {
		name    string
		content string
		// restoreDir is the line of global.restore_dir, check is the section check up to
		// its last line.
		restoreDir, check string
	}{
		{
			name:       "defaults",
			content:    storage,
			restoreDir: "  restore_dir: /var/lib/mega-doub/restore/main\n",
			check: "\ncheck:\n  enabled: true\n  every: 168h0m0s\n  threads: 4\n" +
				"  fail_run: false\n  after_backup: true\n  all_revisions: true\n" +
				"  test_restore: false\n  test_restore_bytes: 256M\n" +
				"  test_restore_every: 168h0m0s\n  chunks: false\n" +
				"  chunks_every: 168h0m0s\n  chunks_max_revisions: 7\n  files: false\n" +
				"  files_every: 168h0m0s\n",
		},
		{
			name: "explicit values",
			content: storage + "global:\n  instance: other\n  restore_dir: /srv/restore\n" +
				"check:\n  enabled: true\n  every: 24h\n  threads: 2\n  fail_run: true\n" +
				"  after_backup: false\n  all_revisions: false\n  test_restore: true\n" +
				"  test_restore_bytes: 0.5%\n  test_restore_every: 72h\n" +
				"  chunks_max_revisions: 3\n  files_every: 1h\n",
			restoreDir: "  restore_dir: /srv/restore\n",
			check: "\ncheck:\n  enabled: true\n  every: 24h0m0s\n  threads: 2\n" +
				"  fail_run: true\n  after_backup: false\n  all_revisions: false\n" +
				"  test_restore: true\n  test_restore_bytes: 0.5%\n" +
				"  test_restore_every: 72h0m0s\n  chunks: false\n" +
				"  chunks_every: 24h0m0s\n  chunks_max_revisions: 3\n  files: false\n" +
				"  files_every: 1h0m0s\n",
		},
		{
			name: "whole revision and computed directory of the instance",
			content: storage + "global:\n  instance: other\n" +
				"check:\n  enabled: false\n  test_restore_bytes: -1\n",
			restoreDir: "  restore_dir: /var/lib/mega-doub/restore/other\n",
			check: "\ncheck:\n  enabled: false\n  every: 168h0m0s\n  threads: 4\n" +
				"  fail_run: false\n  after_backup: true\n  all_revisions: true\n" +
				"  test_restore: false\n  test_restore_bytes: '-1'\n" +
				"  test_restore_every: 168h0m0s\n  chunks: false\n" +
				"  chunks_every: 168h0m0s\n  chunks_max_revisions: 7\n  files: false\n" +
				"  files_every: 168h0m0s\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "in.yaml")
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, want := show(t, path)
			for _, part := range []string{tt.restoreDir, tt.check} {
				if !bytes.Contains(want, []byte(part)) {
					t.Errorf("Show() = %s, want a part %q", want, part)
				}
			}
			// The output loads with the same values and is shown the same way again.
			file := filepath.Join(t.TempDir(), "show.yaml")
			if err := os.WriteFile(file, want, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, got := show(t, file); !bytes.Equal(got, want) {
				t.Errorf("Show() of the output = %s, want %s", got, want)
			}
		})
	}
}
