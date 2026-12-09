// cspell:ignore basebackup doub dumpall esac pgbackup PGDATABASE PGDMP PGPASSWORD
// cspell:ignore psql rsync testfreezer

package command

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/internal/testfreezer"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/freezer/pgbackup"
	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source/files"
	"github.com/megalomania428/mega-doub/pkg/source/pgbasebackup"
	"github.com/megalomania428/mega-doub/pkg/source/pgdump"
	"github.com/megalomania428/mega-doub/pkg/source/pgdumpall"
)

// freezeFiles is the source files of the directory /srv/data with the freezer provider
// pg-backup as a flow mapping.
const freezeFiles = "{type: files, id: data, paths: ['/srv/./data'], " +
	"hooks: {freeze: {provider: pg-backup}}}"

func Test_handle_validatePostgres(t *testing.T) {
	validRecord := func(t *testing.T, path string) string {
		return `level=INFO msg="configuration is valid" config=` + slogValue(t, path)
	}
	invalidRecord := func(problem, message string) func(*testing.T, string) string {
		return func(t *testing.T, path string) string {
			return `level=ERROR msg="invalid configuration" file=` + slogValue(t, path) +
				` line=\d+ column=\d+ path=` + problem + ` error="` + message + `"`
		}
	}
	tests := []struct {
		name string
		// source is the source of the target local as a flow mapping.
		source string
		// hooks are the hooks of the target local as a flow mapping, none when empty.
		hooks string
		want  int
		// wantRecord returns the pattern of the only record for the configuration path.
		wantRecord func(t *testing.T, path string) string
	}{
		{
			name:       "pg_dump",
			source:     "{type: pg_dump, id: databases}",
			want:       model.ExitOK,
			wantRecord: validRecord,
		},
		{
			name:       "pg_dumpall",
			source:     "{type: pg_dumpall, id: cluster}",
			want:       model.ExitOK,
			wantRecord: validRecord,
		},
		{
			name:       "pg_basebackup",
			source:     "{type: pg_basebackup, id: base}",
			want:       model.ExitOK,
			wantRecord: validRecord,
		},
		{
			name:       "files with freeze pg-backup",
			source:     freezeFiles,
			want:       model.ExitOK,
			wantRecord: validRecord,
		},
		{
			name:   "pg_dump with forbidden option",
			source: "{type: pg_dump, id: databases, args: ['--format=plain']}",
			want:   model.ExitConfig,
			wantRecord: invalidRecord(`targets\[0\]\.sources\[0\]\.args\[0\]`,
				"option --format is not allowed"),
		},
		{
			name:   "freeze in the hooks of the target",
			source: "{type: files, id: data, paths: ['/srv/./data']}",
			hooks:  "{freeze: {provider: pg-backup}}",
			want:   model.ExitConfig,
			wantRecord: invalidRecord(`targets\[0\]\.hooks\.freeze`,
				"freeze is only allowed in source hooks"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			targets := targetLocal("[" + tt.source + "]")
			if tt.hooks != "" {
				targets = strings.Replace(targets, "    sources:",
					"    hooks: "+tt.hooks+"\n    sources:", 1)
			}
			path := s.writeTargets(t, targets)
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

func Test_handle_showPostgres(t *testing.T) {
	s := newInitSetup(t)
	path := s.writeTargets(t, targetLocal("[{type: pg_dump, id: dump, "+
		"password: 'plain:fake-dump'}, {type: pg_dumpall, id: all, "+
		"password: 'plain:fake-dumpall'}, {type: pg_basebackup, id: base, "+
		"password: 'plain:fake-base'}, {type: files, id: data, paths: ['/srv/./data'], "+
		"hooks: {freeze: {provider: pg-backup, password: 'plain:fake-freeze'}}}]"))
	got, stdout, stderr := execute(t, Deps{}, "config", "show", "-c", path)
	if got != model.ExitOK {
		t.Fatalf("cli.Execute() = %v, want %v: %s", got, model.ExitOK, stderr)
	}
	if strings.Contains(stdout, "fake-") {
		t.Errorf("cli.Execute() stdout = %q, want no password", stdout)
	}
	if n := strings.Count(stdout, "password: plain:***"); n != 4 {
		t.Errorf("cli.Execute() stdout has %d redacted passwords, want 4: %s", n, stdout)
	}
	// The output loads to the sources with the effective values.
	shown := filepath.Join(t.TempDir(), "show.yaml")
	writeFiles(t, map[string]string{shown: stdout})
	loaded, err := config.Load(shown)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	host, port, runOn, client := pgconn.DefaultHost, pgconn.DefaultPort,
		pgconn.RunOnTarget, pgconn.ClientPsql
	conn := pgconn.Config{Host: &host, Port: &port, Password: "plain:***",
		RunOn: &runOn, Client: &client}
	parallel, format, unpack, globals := 1, "custom", false, true
	walMethod, checkpoint, waitForArchive := "fetch", "fast", true
	want := []config.SourceConfig{
		pgdump.Config{SourceBase: config.SourceBase{Type: pgdump.Type, ID: "dump"},
			Config: conn, Parallel: &parallel, Format: &format, Unpack: &unpack,
			Globals: &globals, Args: []string{}},
		pgdumpall.Config{SourceBase: config.SourceBase{Type: pgdumpall.Type, ID: "all"},
			Config: conn, Args: []string{}},
		pgbasebackup.Config{SourceBase: config.SourceBase{Type: pgbasebackup.Type,
			ID: "base"}, Config: conn, WalMethod: &walMethod, Checkpoint: &checkpoint,
			Unpack: &unpack, Args: []string{}},
	}
	sources := loaded.Config.Targets[0].Sources
	if len(sources) != len(want)+1 {
		t.Fatalf("sources of the output of config show = %#v, want %d", sources,
			len(want)+1)
	}
	if got := sources[:len(want)]; !reflect.DeepEqual(got, want) {
		t.Errorf("sources of the output of config show = %#v, want %#v", got, want)
	}
	data, ok := sources[len(want)].(files.Config)
	if !ok || data.Hooks == nil || data.Hooks.Freeze == nil {
		t.Fatalf("source data of the output of config show = %#v, want a freeze", sources[3])
	}
	wantFreeze := pgbackup.Config{
		FreezerBase:    config.FreezerBase{Provider: pgbackup.Provider},
		Config:         conn,
		WaitForArchive: &waitForArchive,
		Checkpoint:     &checkpoint,
	}
	if got := data.Hooks.Freeze.Config; !reflect.DeepEqual(got, wantFreeze) {
		t.Errorf("freeze of the output of config show = %#v, want %#v", got, wantFreeze)
	}
}

func Test_handle_backupPgDump(t *testing.T) {
	for _, program := range []string{"sh", "printf"} {
		if _, err := exec.LookPath(program); err != nil {
			if os.Getenv("GITHUB_ACTIONS") == "true" {
				t.Fatalf("%s is not in PATH: %v", program, err)
			}
			t.Skipf("%s is not in PATH: %v", program, err)
		}
	}
	bin := t.TempDir()
	argsLog := filepath.Join(t.TempDir(), "pg_dump.args")
	programs := map[string]string{
		"psql": "last=''\nfor arg in \"$@\"; do last=\"$arg\"; done\n" +
			"if [ \"$last\" = 'SHOW server_version_num' ]; then\n" +
			"\tprintf '%s\\n' 170004\n\texit 0\nfi\nprintf 'a\\000b\\000'\n",
		"pg_dump": "echo \"$*\" >> '" + argsLog + "'\n" +
			"printf 'PGDMP'\nprintf 'fake-body-%s\\n' \"$PGDATABASE\"\n",
	}
	for name, body := range programs {
		file := filepath.Join(bin, name)
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s := newInitSetup(t)
	s.initialize(t)
	path := s.writeTargets(t, targetLocal("[{type: pg_dump, id: databases, "+
		"bin_dir: "+strconv.Quote(bin)+", globals: false}]"))
	got, stdout, stderr := execute(t, Deps{}, "backup", "-c", path)
	if got != model.ExitOK {
		t.Errorf("cli.Execute() = %v, want %v: %s", got, model.ExitOK, stderr)
	}
	if stdout != "" {
		t.Errorf("cli.Execute() stdout = %q, want none", stdout)
	}
	item := func(name string) string {
		return `level=INFO msg="source item completed" target=local source=databases ` +
			`item=` + name + ` bytes=\d+ duration_ms=\d+`
	}
	findRecords(t, storageRecords(stderr), []string{item("a"), item("b"),
		sourceCompleted("local", "databases"), s.backupRecord(t, 1)})
	calls, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatalf("os.ReadFile() error = %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if len(lines) != 2 {
		t.Errorf("pg_dump calls = %q, want 2", lines)
	}
	for _, line := range lines {
		args := strings.Fields(line)
		for _, want := range []string{"--format=custom", "--compress=0", "-w"} {
			if !slices.Contains(args, want) {
				t.Errorf("pg_dump arguments = %q, want %s among them", line, want)
			}
		}
	}
	for name, want := range map[string]string{"a.dump": "PGDMPfake-body-a\n",
		"b.dump": "PGDMPfake-body-b\n"} {
		file := filepath.Join(s.copyDir, "local", "databases", name)
		content, err := os.ReadFile(file)
		if err != nil {
			t.Errorf("os.ReadFile() error = %v", err)
			continue
		}
		if string(content) != want {
			t.Errorf("%s = %q, want %q", file, content, want)
		}
	}
}

func Test_handle_backupPgBackup(t *testing.T) {
	for _, program := range []string{"sh", "rsync"} {
		if _, err := exec.LookPath(program); err != nil {
			if os.Getenv("GITHUB_ACTIONS") == "true" {
				t.Fatalf("%s is not in PATH: %v", program, err)
			}
			t.Skipf("%s is not in PATH: %v", program, err)
		}
	}
	const label = "START WAL LOCATION: 0/2000028 (file 000000010000000000000002)\n" +
		"LABEL: fake-label\n"
	answer := base64.StdEncoding.EncodeToString([]byte(label)) + "|"
	tests := []struct {
		name string
		// begin is the code of the fake psql before its loop.
		begin string
		// fields are more fields of hooks.freeze.
		fields string
	}{
		{
			name: "password",
			begin: "[ \"$PGPASSWORD\" = fake-secret ] || " +
				"{ echo 'PGPASSWORD is not fake-secret' >&2; exit 1; }\n",
			fields: ", password: 'plain:fake-secret'",
		},
		{
			name:   "run_on local",
			fields: ", run_on: local",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin := t.TempDir()
			psql := tt.begin + "q=''\nwhile IFS= read -r line; do\n" +
				"  case \"$line\" in\n  '\\echo '*)\n" +
				"    case \"$q\" in\n" +
				"    *'SHOW server_version_num;'*) echo 170004 ;;\n" +
				"    *'pg_backup_start('*) echo 0/2000028 ;;\n" +
				"    *'pg_backup_stop('*) echo '" + answer + "' ;;\n    esac\n" +
				"    printf '%s\\n' \"${line#'\\echo '}\"\n    q=''\n    ;;\n" +
				"  *)\n    q=\"$q$line\n\"\n    ;;\n  esac\ndone\n"
			if err := os.WriteFile(filepath.Join(bin, "psql"),
				[]byte("#!/bin/sh\n"+psql), 0o700); err != nil {
				t.Fatal(err)
			}
			data := t.TempDir()
			writeFiles(t, map[string]string{filepath.Join(data, "a.txt"): "fake-data\n"})
			s := newInitSetup(t)
			s.initialize(t)
			path := s.writeTargets(t, targetLocal("[{type: files, id: data, paths: ["+
				strconv.Quote(data+"/./")+"], hooks: {freeze: {provider: pg-backup, "+
				"bin_dir: "+strconv.Quote(bin)+tt.fields+"}}}]"))
			got, stdout, stderr := execute(t, Deps{}, "backup", "-c", path)
			if got != model.ExitOK {
				t.Errorf("cli.Execute() = %v, want %v: %s", got, model.ExitOK, stderr)
			}
			if stdout != "" {
				t.Errorf("cli.Execute() stdout = %q, want none", stdout)
			}
			file := filepath.Join(s.copyDir, "local", "data", "backup_label")
			content, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("os.ReadFile() error = %v", err)
			}
			if string(content) != label {
				t.Errorf("%s = %q, want %q", file, content, label)
			}
		})
	}
}

func Test_handle_backupFreeze(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("rsync is not in PATH: %v", err)
		}
		t.Skipf("rsync is not in PATH: %v", err)
	}
	testfreezer.Register()
	s := newInitSetup(t)
	s.initialize(t)
	data := t.TempDir()
	writeFiles(t, map[string]string{filepath.Join(data, "a.txt"): "fake-data\n"})
	journal := filepath.Join(s.copyDir, "local", "data", testfreezer.JournalName)
	rsync := filepath.Join(t.TempDir(), "rsync")
	body := "#!/bin/sh\nj='" + journal + "'\n" +
		"if [ \"$1\" != --version ]; then echo 'work start' >> \"$j\"; fi\n" +
		"rsync \"$@\"\nrc=$?\n" +
		"if [ \"$1\" != --version ]; then echo 'work end' >> \"$j\"; fi\nexit $rc\n"
	if err := os.WriteFile(rsync, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	hook := func(event string) string {
		return "{command: [sh, -c, " + strconv.Quote("echo "+event+` >>"$0"`) + ", " +
			strconv.Quote(journal) + "]}"
	}
	path := s.writeTargets(t, targetLocal("[{type: files, id: data, paths: ["+
		strconv.Quote(data)+"], rsync: "+strconv.Quote(rsync)+", args: ['-aHAX', "+
		"'--delete', '--exclude', "+testfreezer.JournalName+"], hooks: {pre: "+
		hook("pre")+", post: "+hook("post")+", freeze: {provider: test}}}]"))
	got, stdout, stderr := execute(t, Deps{}, "backup", "-c", path)
	if got != model.ExitOK {
		t.Errorf("cli.Execute() = %v, want %v: %s", got, model.ExitOK, stderr)
	}
	if stdout != "" {
		t.Errorf("cli.Execute() stdout = %q, want none", stdout)
	}
	lines, err := testfreezer.ReadJournal(filepath.Dir(journal))
	if err != nil {
		t.Fatalf("testfreezer.ReadJournal() error = %v", err)
	}
	want := []string{"pre", "freeze ok", "work start", "work end", "thaw ok", "post"}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("journal = %q, want %q", lines, want)
	}
}
