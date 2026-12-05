// cspell:ignore doub rsync

package command

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/source/files"
)

func Test_handle_validateFiles(t *testing.T) {
	tests := []struct {
		name string
		// source is the source of the target local as a flow mapping.
		source string
		want   int
		// wantRecord returns the pattern of the only record for the configuration path.
		wantRecord func(t *testing.T, path string) string
	}{
		{
			name: "valid",
			source: "{type: files, id: data, paths: ['/srv/./data'], " +
				"args: ['-aHAX', '--exclude', '*.tmp'], exit_codes: {23: warn}}",
			want: model.ExitOK,
			wantRecord: func(t *testing.T, path string) string {
				return `level=INFO msg="configuration is valid" config=` +
					slogValue(t, path)
			},
		},
		{
			name: "forbidden option",
			source: "{type: files, id: data, paths: ['/srv/./data'], " +
				"args: ['-aHAX', '--delay-updates']}",
			want: model.ExitConfig,
			wantRecord: func(t *testing.T, path string) string {
				return `level=ERROR msg="invalid configuration" file=` +
					slogValue(t, path) + ` line=\d+ column=\d+ ` +
					`path=targets\[0\]\.sources\[0\]\.args\[1\] ` +
					`error="option --delay-updates is not allowed"`
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			path := s.writeTargets(t, targetLocal("["+tt.source+"]"))
			got, stdout, stderr := execute(t, Deps{}, "config", "validate", "-c", path)
			if got != tt.want {
				t.Errorf("cli.Execute() = %v, want %v: %s", got, tt.want, stderr)
			}
			if stdout != "" {
				t.Errorf("cli.Execute() stdout = %q, want none", stdout)
			}
			matchRecords(t, textRecords(stderr), []string{tt.wantRecord(t, path)})
		})
	}
}

func Test_handle_showFiles(t *testing.T) {
	s := newInitSetup(t)
	path := s.writeTargets(t, "targets:\n  - name: local\n    transport: local\n"+
		"    sudo: true\n    sources: [{type: files, id: plain, "+
		"paths: [/srv/plain]}, {type: files, id: bare, paths: [/srv/bare], args: [], "+
		"exit_codes: {23: warn}}, {type: files, id: full, paths: [/srv/full], "+
		"args: ['-a', '--exclude', '*.tmp'], rsync: /opt/rsync, "+
		"rsync_path: /opt/remote-rsync, sudo: true, exit_codes: {25: ok}}, "+
		"{type: files, id: second, paths: [/srv/ps], sudo: false, "+
		"exit_codes: {24: error}}]\n")
	got, stdout, stderr := execute(t, Deps{}, "config", "show", "-c", path)
	if got != model.ExitOK {
		t.Fatalf("cli.Execute() = %v, want %v: %s", got, model.ExitOK, stderr)
	}
	// The output loads to the same effective sources: an empty args stays empty and does
	// not turn into the default.
	shown := filepath.Join(t.TempDir(), "show.yaml")
	writeFiles(t, map[string]string{shown: stdout})
	loaded, err := config.Load(shown)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	rsync := "rsync"
	local, remote, sudo, noSudo := "/opt/rsync", "/opt/remote-rsync", true, false
	want := []config.SourceConfig{
		files.Config{SourceBase: config.SourceBase{Type: files.Type, ID: "plain"},
			Paths: []string{"/srv/plain"}, Args: []string{"-aHAX", "--delete"},
			Rsync: &rsync, RsyncPath: &rsync, ExitCodes: map[int]string{24: "warn"}},
		files.Config{SourceBase: config.SourceBase{Type: files.Type, ID: "bare"},
			Paths: []string{"/srv/bare"}, Args: []string{}, Rsync: &rsync,
			RsyncPath: &rsync, ExitCodes: map[int]string{23: "warn", 24: "warn"}},
		files.Config{SourceBase: config.SourceBase{Type: files.Type, ID: "full"},
			Paths: []string{"/srv/full"}, Args: []string{"-a", "--exclude", "*.tmp"},
			Rsync: &local, RsyncPath: &remote, Sudo: &sudo,
			ExitCodes: map[int]string{24: "warn", 25: "ok"}},
		files.Config{SourceBase: config.SourceBase{Type: files.Type, ID: "second"},
			Paths: []string{"/srv/ps"}, Args: []string{"-aHAX", "--delete"},
			Rsync: &rsync, RsyncPath: &rsync, Sudo: &noSudo,
			ExitCodes: map[int]string{24: "error"}},
	}
	if got := loaded.Config.Targets[0].Sources; !reflect.DeepEqual(got, want) {
		t.Errorf("sources of the output of config show = %#v, want %#v", got, want)
	}
}

func Test_handle_backupFiles(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("rsync is not in PATH: %v", err)
		}
		t.Skipf("rsync is not in PATH: %v", err)
	}
	s := newInitSetup(t)
	s.initialize(t)
	// tree is copied through the point /./, plain with its whole path.
	src := filepath.Join(s.dir, "src")
	plain := filepath.Join(s.dir, "plain")
	for _, dir := range []string{filepath.Join(src, "tree"), plain} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFiles(t, map[string]string{
		filepath.Join(src, "tree", "a.txt"): "fake-tree\n",
		filepath.Join(plain, "b.txt"):       "fake-plain\n",
	})
	path := s.writeTargets(t, targetLocal("[{type: files, id: data, paths: ["+
		strconv.Quote(src+"/./tree")+", "+strconv.Quote(plain)+"]}]"))
	got, stdout, stderr := execute(t, Deps{}, "backup", "-c", path)
	if got != model.ExitOK {
		t.Errorf("cli.Execute() = %v, want %v: %s", got, model.ExitOK, stderr)
	}
	if stdout != "" {
		t.Errorf("cli.Execute() stdout = %q, want none", stdout)
	}
	findRecords(t, storageRecords(stderr), []string{
		`level=INFO msg="rsync version" target=local source=data side=local version=.+`,
		`level=INFO msg="rsync stats" target=local source=data files=\d+ ` +
			`transferred_files=\d+ bytes=\d+ transferred_bytes=\d+`,
		sourceCompleted("local", "data"),
		s.backupRecord(t, 1),
	})
	data := filepath.Join(s.copyDir, "local", "data")
	for file, want := range map[string]string{
		filepath.Join(data, "tree", "a.txt"): "fake-tree\n",
		filepath.Join(data, plain, "b.txt"):  "fake-plain\n",
	} {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Errorf("os.ReadFile() error = %v", err)
			continue
		}
		if string(content) != want {
			t.Errorf("%s = %q, want %q", file, content, want)
		}
	}
	exist(t, filepath.Join(s.storage, "snapshots", "init-main", "1"))
}
