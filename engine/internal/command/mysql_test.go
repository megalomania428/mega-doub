// cspell:ignore binlog ftwrl gtid mariadb mbstream mysqlconn mysqldump mysqlftwrl rsync
// cspell:ignore esac nesac tesac testdata xbstream xtrabackup

package command

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/freezer/mysqlftwrl"
	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/source/files"
	"github.com/megalomania428/mega-doub/pkg/source/mysqldump"
	"github.com/megalomania428/mega-doub/pkg/source/xtrabackup"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// mysqlFreezeFiles returns the source files of the directory /srv/data with the fields
// of hooks.freeze as a flow mapping.
func mysqlFreezeFiles(fields string) string {
	return "{type: files, id: data, paths: ['/srv/./data'], hooks: {freeze: {" + fields +
		"}}}"
}

// fakeMysqlPrograms skips the test without sh, cat, mktemp, rm or one of more in PATH,
// in GitHub Actions the test fails instead. Then it writes the programs, the sh commands
// by their names, into a new directory and returns it.
func fakeMysqlPrograms(t *testing.T, programs map[string]string, more ...string) string {
	t.Helper()
	for _, program := range append([]string{"sh", "cat", "mktemp", "rm"}, more...) {
		if _, err := exec.LookPath(program); err != nil {
			if os.Getenv("GITHUB_ACTIONS") == "true" {
				t.Fatalf("%s is not in PATH: %v", program, err)
			}
			t.Skipf("%s is not in PATH: %v", program, err)
		}
	}
	bin := t.TempDir()
	for name, body := range programs {
		file := filepath.Join(bin, name)
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

func Test_handle_validateMysql(t *testing.T) {
	type args struct {
		// source is the source of the target local as a flow mapping.
		source string
	}
	const (
		runOn   = `targets\[0\]\.sources\[0\]\.run_on`
		arg     = `targets\[0\]\.sources\[0\]\.args\[0\]`
		flavor  = `targets\[0\]\.sources\[0\]\.hooks\.freeze\.flavor`
		noLocal = "local is not supported: the program reads the data directory"
	)
	tests := []struct {
		name string
		args args
		want int
		// problem is the pattern of the path of the only problem, the configuration is
		// valid when it is empty; message is the text of the problem.
		problem, message string
	}{
		{
			name: "mysqldump",
			args: args{source: "{type: mysqldump, id: databases}"},
			want: model.ExitOK,
		},
		{
			name: "mariadb-dump",
			args: args{source: "{type: mariadb-dump, id: databases}"},
			want: model.ExitOK,
		},
		{
			name: "xtrabackup",
			args: args{source: "{type: xtrabackup, id: databases}"},
			want: model.ExitOK,
		},
		{
			name: "mariadb-backup",
			args: args{source: "{type: mariadb-backup, id: databases}"},
			want: model.ExitOK,
		},
		{
			name: "files with freeze mysql-ftwrl of flavor mysql",
			args: args{source: mysqlFreezeFiles("provider: mysql-ftwrl, flavor: mysql")},
			want: model.ExitOK,
		},
		{
			name: "files with freeze mysql-ftwrl of client driver",
			args: args{source: mysqlFreezeFiles("provider: mysql-ftwrl, client: driver")},
			want: model.ExitOK,
		},
		{
			name:    "xtrabackup with run_on local",
			args:    args{source: "{type: xtrabackup, id: databases, run_on: local}"},
			want:    model.ExitConfig,
			problem: runOn,
			message: noLocal,
		},
		{
			name:    "mariadb-backup with run_on local",
			args:    args{source: "{type: mariadb-backup, id: databases, run_on: local}"},
			want:    model.ExitConfig,
			problem: runOn,
			message: noLocal,
		},
		{
			name: "mysqldump with forbidden option",
			args: args{source: "{type: mysqldump, id: databases, " +
				"args: ['--result-file=dump.sql']}"},
			want:    model.ExitConfig,
			problem: arg,
			message: "option --result-file is not allowed",
		},
		{
			name: "mariadb-dump with forbidden option",
			args: args{source: "{type: mariadb-dump, id: databases, " +
				"args: ['--result-file=dump.sql']}"},
			want:    model.ExitConfig,
			problem: arg,
			message: "option --result-file is not allowed",
		},
		{
			name:    "xtrabackup with forbidden option",
			args:    args{source: "{type: xtrabackup, id: databases, args: ['--compress']}"},
			want:    model.ExitConfig,
			problem: arg,
			message: "option --compress is not allowed",
		},
		{
			name: "mariadb-backup with forbidden option",
			args: args{source: "{type: mariadb-backup, id: databases, " +
				"args: ['--compress']}"},
			want:    model.ExitConfig,
			problem: arg,
			message: "option --compress is not allowed",
		},
		{
			name:    "freeze mysql-ftwrl without flavor",
			args:    args{source: mysqlFreezeFiles("provider: mysql-ftwrl")},
			want:    model.ExitConfig,
			problem: flavor,
			message: "is required with client mysql",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			path := s.writeTargets(t, targetLocal("["+tt.args.source+"]"))
			got, stdout, stderr := execute(t, Deps{}, "config", "validate", "-c", path)
			if got != tt.want {
				t.Errorf("cli.Execute() = %v, want %v: %s", got, tt.want, stderr)
			}
			if stdout != "" {
				t.Errorf("cli.Execute() stdout = %q, want none", stdout)
			}
			record := `level=INFO msg="configuration is valid" config=` +
				slogValue(t, path)
			if tt.problem != "" {
				record = `level=ERROR msg="invalid configuration" file=` +
					slogValue(t, path) + ` line=\d+ column=\d+ path=` + tt.problem +
					` error="` + tt.message + `"`
			}
			matchRecords(t, textRecords(stderr), []string{record})
		})
	}
}

func Test_handle_showMysql(t *testing.T) {
	s := newInitSetup(t)
	path := s.writeTargets(t, targetLocal("[{type: mysqldump, id: dump, "+
		"password: 'plain:fake-dump'}, {type: mariadb-dump, id: maria-dump, "+
		"password: 'plain:fake-maria-dump'}, {type: xtrabackup, id: phys, "+
		"password: 'plain:fake-phys'}, {type: mariadb-backup, id: maria-phys, "+
		"password: 'plain:fake-maria-phys'}, "+mysqlFreezeFiles(
		"provider: mysql-ftwrl, flavor: mysql, password: 'plain:fake-freeze'")+"]"))
	got, stdout, stderr := execute(t, Deps{}, "config", "show", "-c", path)
	if got != model.ExitOK {
		t.Fatalf("cli.Execute() = %v, want %v: %s", got, model.ExitOK, stderr)
	}
	if strings.Contains(stdout, "fake-") {
		t.Errorf("cli.Execute() stdout = %q, want no password", stdout)
	}
	if n := strings.Count(stdout, "password: plain:***"); n != 5 {
		t.Errorf("cli.Execute() stdout has %d redacted passwords, want 5: %s", n, stdout)
	}
	// The output loads to the sources with the effective values.
	shown := filepath.Join(t.TempDir(), "show.yaml")
	writeFiles(t, map[string]string{shown: stdout})
	loaded, err := config.Load(shown)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	host, port := mysqlconn.DefaultHost, mysqlconn.DefaultPort
	runOn, client := mysqlconn.RunOnTarget, mysqlconn.ClientMysql
	conn := mysqlconn.Config{Host: &host, Port: &port, Password: "plain:***",
		RunOn: &runOn, Client: &client}
	parallel, globals, mode, unpack := 1, true, xtrabackup.ModeStream, false
	base := func(typ, id string) config.SourceBase {
		return config.SourceBase{Type: typ, ID: id}
	}
	dumpConfig := func(typ, id string) mysqldump.Config {
		return mysqldump.Config{SourceBase: base(typ, id), Config: conn,
			Parallel: &parallel, Globals: &globals, Args: []string{}}
	}
	copyConfig := func(typ, id string) xtrabackup.Config {
		return xtrabackup.Config{SourceBase: base(typ, id), Config: conn, Mode: &mode,
			Unpack: &unpack, Parallel: &parallel, Args: []string{}}
	}
	want := []config.SourceConfig{
		dumpConfig(mysqldump.TypeMySQL, "dump"),
		dumpConfig(mysqldump.TypeMariaDB, "maria-dump"),
		copyConfig(xtrabackup.TypeMySQL, "phys"),
		copyConfig(xtrabackup.TypeMariaDB, "maria-phys"),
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
		t.Fatalf("source data of the output of config show = %#v, want a freeze",
			sources[len(want)])
	}
	flavor, lockWait := mysqlconn.FamilyMySQL, config.Duration(time.Minute)
	wantFreeze := mysqlftwrl.Config{
		FreezerBase:     config.FreezerBase{Provider: mysqlftwrl.Provider},
		Config:          conn,
		Flavor:          &flavor,
		LockWaitTimeout: &lockWait,
	}
	if got := data.Hooks.Freeze.Config; !reflect.DeepEqual(got, wantFreeze) {
		t.Errorf("freeze of the output of config show = %#v, want %#v", got, wantFreeze)
	}
}

func Test_handle_backupMysql(t *testing.T) {
	type args struct {
		// typ is the type of the source, which is also the name of its program.
		typ string
		// client is the program of the family of typ, server its answer to VERSION().
		client, server string
		// version is the output of --version of the program of a physical copy, sample
		// its stream in xbstream/testdata and file the artifact; all empty for a dump.
		version, sample, file string
	}
	const (
		mysqlServer   = "8.4.13"
		mariadbServer = "11.8.10-MariaDB-ubu2404"
	)
	tests := []struct {
		name string
		args args
		want int
	}{
		{
			name: "mysqldump",
			args: args{typ: "mysqldump", client: "mysql", server: mysqlServer},
			want: model.ExitOK,
		},
		{
			name: "mariadb-dump",
			args: args{typ: "mariadb-dump", client: "mariadb", server: mariadbServer},
			want: model.ExitOK,
		},
		{
			name: "xtrabackup",
			args: args{typ: "xtrabackup", client: "mysql", server: mysqlServer,
				version: "xtrabackup version 8.4.0-8 based on MySQL server 8.4.0",
				sample:  "percona-8.4.stream", file: "backup.xbstream"},
			want: model.ExitOK,
		},
		{
			name: "mariadb-backup",
			args: args{typ: "mariadb-backup", client: "mariadb", server: mariadbServer,
				version: "mariadb-backup based on MariaDB server 11.8.10-MariaDB",
				sample:  "mariadb-11.8.stream", file: "backup.mbstream"},
			want: model.ExitOK,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The wrapper of xtrabackup makes its scratch directory under TMPDIR.
			t.Setenv("TMPDIR", t.TempDir())
			client := "for a in \"$@\"; do\n\tcase $a in\n" +
				"\t'--execute=SELECT VERSION() LIMIT 18446744073709551615') printf '%s\\n' " +
				transport.Quote(tt.args.server) + "; exit 0 ;;\n" +
				"\t--execute=*) printf '%s\\n' 61 62; exit 0 ;;\n\tesac\ndone\n" +
				"in=$(cat)\ncase $in in\n*'SHOW GRANTS;'*)\n" +
				// backup@localhost, the row of USER() of the session without user.
				"\techo 6261636B7570406C6F63616C686F7374\n" +
				"\tcase $in in *partial_revokes*) echo 0 ;; esac\n" +
				"\techo 'GRANT SELECT, TRIGGER ON *.* TO `backup`@`%`'; exit 0 ;;\n" +
				"esac\nexit 9\n"
			dump := tt.args.sample == ""
			argsLog := filepath.Join(t.TempDir(), "args")
			// files are the artifacts of the source with their content.
			files := map[string]string{}
			var program, fields string
			if dump {
				program = "for db in \"$@\"; do :; done\n" +
					"echo \"$*\" >> " + transport.Quote(argsLog) + "\n" +
					"printf 'fake-body-%s\\n-- Dump completed\\n' \"$db\"\n"
				fields = ", globals: false"
				for _, name := range []string{"a", "b"} {
					files[name+".sql"] = "fake-body-" + name + "\n-- Dump completed\n"
				}
			} else {
				// The transport runs the program, so the path of the sample is absolute.
				sample, err := filepath.Abs("../../../golang/pkg/xbstream/testdata/" +
					tt.args.sample)
				if err != nil {
					t.Fatalf("filepath.Abs() error = %v", err)
				}
				content, err := os.ReadFile(sample)
				if err != nil {
					t.Fatalf("os.ReadFile() error = %v", err)
				}
				files[tt.args.file] = string(content)
				program = "for a in \"$@\"; do\n\tcase $a in\n\t--version) printf '%s\\n' " +
					transport.Quote(tt.args.version) + " >&2; exit 0 ;;\n\tesac\ndone\n" +
					"cat " + transport.Quote(sample) + " || exit 1\n" +
					"echo 'Acquiring BACKUP LOCKS...' >&2\n" +
					"echo 'completed OK!' >&2\n"
			}
			bin := fakeMysqlPrograms(t, map[string]string{tt.args.client: client,
				tt.args.typ: program})
			s := newInitSetup(t)
			s.initialize(t)
			path := s.writeTargets(t, targetLocal("[{type: "+tt.args.typ+", id: databases, "+
				"bin_dir: "+strconv.Quote(bin)+fields+"}]"))
			got, stdout, stderr := execute(t, Deps{}, "backup", "-c", path)
			if got != tt.want {
				t.Errorf("cli.Execute() = %v, want %v: %s", got, tt.want, stderr)
			}
			if stdout != "" {
				t.Errorf("cli.Execute() stdout = %q, want none", stdout)
			}
			var records []string
			if dump {
				for _, name := range []string{"a", "b"} {
					records = append(records, `level=INFO msg="source item completed" `+
						`target=local source=databases item=`+name+` bytes=\d+ duration_ms=\d+`)
				}
			}
			findRecords(t, storageRecords(stderr), append(records,
				sourceCompleted("local", "databases"), s.backupRecord(t, 1)))
			for name, want := range files {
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
			if !dump {
				return
			}
			calls, err := os.ReadFile(argsLog)
			if err != nil {
				t.Fatalf("os.ReadFile() error = %v", err)
			}
			lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
			if len(lines) != 2 {
				t.Errorf("%s calls = %q, want 2", tt.args.typ, lines)
			}
			for _, line := range lines {
				if !slices.Contains(strings.Fields(line), "--single-transaction") {
					t.Errorf("%s arguments = %q, want --single-transaction among them",
						tt.args.typ, line)
				}
			}
		})
	}
}

func Test_handle_backupMysqlFtwrl(t *testing.T) {
	type args struct {
		// freeze are the fields of hooks.freeze besides bin_dir.
		freeze string
	}
	const gtid = "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5"
	tests := []struct {
		name string
		args args
		want int
	}{
		{
			name: "client mysql",
			args: args{freeze: "provider: mysql-ftwrl, flavor: mysql"},
			want: model.ExitOK,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdinLog := filepath.Join(t.TempDir(), "stdin")
			// The program answers a statement at the query of its marker.
			client := "q=''\nwhile IFS= read -r line; do\n" +
				"\tprintf '%s\\n' \"$line\" >> " + transport.Quote(stdinLog) + "\n" +
				"\tcase $line in\n\t\"SELECT '\"*\"' AS '\"*\"';\")\n" +
				"\t\tm=${line#\"SELECT '\"}\n\t\tm=${m%%\"' AS '\"*}\n\t\tcase $q in\n" +
				"\t\t'SELECT VERSION() LIMIT 18446744073709551615;')\n" +
				"\t\t\tprintf '%s\\n' 'VERSION()' 8.4.13 ;;\n" +
				"\t\t'SHOW BINARY LOG STATUS;')\n" +
				"\t\t\tprintf '%s\\t%s\\t%s\\t%s\\t%s\\n' File Position Binlog_Do_DB " +
				"Binlog_Ignore_DB \\\n\t\t\t\tExecuted_Gtid_Set binlog.000003 157 '' '' " +
				transport.Quote(gtid) + " ;;\n\t\tesac\n" +
				"\t\tprintf '%s\\n%s\\n' \"$m\" \"$m\"\n\t\tq=''\n\t\t;;\n" +
				"\t*) q=$q$line ;;\n\tesac\ndone\n"
			bin := fakeMysqlPrograms(t, map[string]string{"mysql": client}, "rsync")
			data := t.TempDir()
			writeFiles(t, map[string]string{filepath.Join(data, "a.txt"): "fake-data\n"})
			s := newInitSetup(t)
			s.initialize(t)
			path := s.writeTargets(t, targetLocal("[{type: files, id: data, paths: ["+
				strconv.Quote(data+"/./")+"], hooks: {freeze: {"+tt.args.freeze+
				", bin_dir: "+strconv.Quote(bin)+"}}}]"))
			got, stdout, stderr := execute(t, Deps{}, "backup", "-c", path)
			if got != tt.want {
				t.Errorf("cli.Execute() = %v, want %v: %s", got, tt.want, stderr)
			}
			if stdout != "" {
				t.Errorf("cli.Execute() stdout = %q, want none", stdout)
			}
			const fields = ` target=local source=data provider=mysql-ftwrl`
			findRecords(t, storageRecords(stderr), []string{
				`level=INFO msg="freezer frozen"` + fields,
				`level=INFO msg="freezer thawed"` + fields + ` freeze_ms=\d+`,
				s.backupRecord(t, 1),
			})
			sent, err := os.ReadFile(stdinLog)
			if err != nil {
				t.Fatalf("os.ReadFile() error = %v", err)
			}
			rest := strings.Split(string(sent), "\n")
			for _, statement := range []string{"FLUSH TABLES WITH READ LOCK;",
				"SHOW BINARY LOG STATUS;", "UNLOCK TABLES;"} {
				i := slices.Index(rest, statement)
				if i < 0 {
					t.Fatalf("mysql stdin = %q, want %q after the previous statement", sent,
						statement)
				}
				rest = rest[i+1:]
			}
			file := filepath.Join(s.copyDir, "local", "data", "binlog_status.yaml")
			content, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("os.ReadFile() error = %v", err)
			}
			var status map[string]any
			if err := yaml.Load(content, &status); err != nil {
				t.Fatalf("yaml.Load() error = %v", err)
			}
			want := map[string]any{"binlog": "on", "file": "binlog.000003", "position": 157,
				"gtid": gtid}
			if !reflect.DeepEqual(status, want) {
				t.Errorf("%s = %#v, want %#v", file, status, want)
			}
		})
	}
}
