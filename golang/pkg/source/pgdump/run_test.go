// cspell:ignore cret dumpall esac pgconn PGDATABASE pgdg pgdump PGDM PGDMP PGHOST
// cspell:ignore PGPASSWORD PGPORT psql unrestrict

package pgdump

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// testPassword is the password that the resolver of the tests gives to passRef.
const (
	testPassword = "s3cret pass=word"
	passRef      = secret.Ref("test:pw")
)

// mapResolver resolves the test references from the map.
type mapResolver map[secret.Ref]string

func (m mapResolver) Resolve(_ context.Context, ref secret.Ref) (secret.Value, error) {
	value, ok := m[ref]
	if !ok {
		return secret.Value{}, errors.New("unknown reference")
	}
	return secret.NewValue(value), nil
}

// outcome is what the fake pg_dump does for one database: it prints stderr to its
// stderr and stdout to its stdout, runs the shell commands of tail and exits with code.
type outcome struct {
	stdout []byte
	stderr string
	tail   string
	code   int
}

// debian17 is what pg_dump 17 of Debian prints for --version.
const debian17 = "pg_dump (PostgreSQL) 17.11 (Debian 17.11-1.pgdg13+1)"

// fake is the set of fake programs psql, pg_dump and pg_dumpall in bin, the bin_dir of
// the source. psql prints server for SHOW server_version_num and else the databases.
// pg_dump prints client for --version and exits. Otherwise pg_dump and pg_dumpall first
// append their name, PGHOST, PGPORT and whether the socket of PGHOST and PGPORT exists,
// separated by the byte 0x1f, as one line to the file env and, with probe set, run the
// probe into the file <probe>-<name> and exit with 9 when it fails. Then they append
// PGDATABASE, PGPASSWORD and their arguments, separated by the byte 0x1f, as one line:
// pg_dump to the file calls, pg_dumpall to the file globalsCalls. pg_dump acts by the
// outcome of its database, another database exits with 99; pg_dumpall acts by globals,
// or prints globalsDump and exits with 0 when it is nil. With barrier, pg_dump first
// marks its start by a file in work and waits up to ten seconds for the start of a
// second one, so only runs at the same time pass; else it exits 98.
type fake struct {
	bin          string
	work         string
	calls        string
	globalsCalls string
	env          string
	databases    []string
	psqlCode     int
	server       string
	client       string
	outcomes     map[string]outcome
	globals      *outcome
	probe        string
	barrier      bool
}

// newFake returns a fake with new directories, the server 17 and the client 17; the test
// sets its fields and calls write. PGPASSWORD and PGDATABASE of the test process are
// emptied, so only the source can give a password or a database.
func newFake(t *testing.T) *fake {
	t.Helper()
	requirePrograms(t, "sh", "cat")
	t.Setenv("PGPASSWORD", "")
	t.Setenv("PGDATABASE", "")
	work := t.TempDir()
	return &fake{bin: t.TempDir(), work: work, calls: filepath.Join(work, "calls"),
		globalsCalls: filepath.Join(work, "globals-calls"), env: filepath.Join(work, "env"),
		server: "170004", client: debian17, outcomes: map[string]outcome{}}
}

// write writes the programs and the outputs of pg_dump and pg_dumpall.
func (f *fake) write(t *testing.T) {
	t.Helper()
	list := ":"
	if len(f.databases) > 0 {
		quoted := make([]string, len(f.databases))
		for i, name := range f.databases {
			quoted[i] = transport.Quote(name)
		}
		list = `printf '%s\000' ` + strings.Join(quoted, " ")
	}
	psql := "last=''\nfor arg in \"$@\"; do last=\"$arg\"; done\n" +
		"if [ \"$last\" = 'SHOW server_version_num' ]; then printf '%s\\n' " +
		transport.Quote(f.server) + "; exit 0; fi\n" +
		list + "\nexit " + strconv.Itoa(f.psqlCode) + "\n"
	var cases strings.Builder
	names := make([]string, 0, len(f.outcomes))
	for name := range f.outcomes {
		names = append(names, name)
	}
	slices.Sort(names)
	for i, name := range names {
		o := f.outcomes[name]
		out := filepath.Join(f.work, "out-"+strconv.Itoa(i))
		if err := os.WriteFile(out, o.stdout, 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&cases, "%s)\n\tprintf '%%s' %s >&2\n\tcat %s\n\t%s\n\texit %d\n\t;;\n",
			transport.Quote(name), transport.Quote(o.stderr), transport.Quote(out), o.tail,
			o.code)
	}
	globals := outcome{stdout: []byte(globalsDump)}
	if f.globals != nil {
		globals = *f.globals
	}
	globalsOut := filepath.Join(f.work, "out-globals")
	if err := os.WriteFile(globalsOut, globals.stdout, 0o600); err != nil {
		t.Fatal(err)
	}
	callLine := "line=$(printf '%s\\037' \"${PGDATABASE-}\" \"${PGPASSWORD-}\" \"$@\")\n"
	pgDump := "if [ \"$1\" = --version ]; then\n\tprintf '%s\\n' " +
		transport.Quote(f.client) + "\n\texit 0\nfi\n" + f.prologue(t, "pg_dump") +
		callLine + "printf '%s\\n' \"$line\" >> " + transport.Quote(f.calls) + "\n" +
		f.barrierScript() + "case \"$PGDATABASE\" in\n" + cases.String() +
		"*)\n\texit 99\n\t;;\nesac\n"
	pgDumpall := f.prologue(t, "pg_dumpall") + callLine +
		"printf '%s\\n' \"$line\" >> " + transport.Quote(f.globalsCalls) + "\n" +
		"printf '%s' " + transport.Quote(globals.stderr) + " >&2\n" +
		"cat " + transport.Quote(globalsOut) + "\n" + globals.tail + "\nexit " +
		strconv.Itoa(globals.code) + "\n"
	programs := map[string]string{"psql": psql, "pg_dump": pgDump, "pg_dumpall": pgDumpall}
	for name, body := range programs {
		file := filepath.Join(f.bin, name)
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// prologue returns the first commands of pg_dump and pg_dumpall after --version: they
// append the line of the program name to the file env and, with probe set, run the
// probe into the file <probe>-<name> and exit with 9 when it fails.
func (f *fake) prologue(t *testing.T, name string) string {
	t.Helper()
	s := "socket=none\n" +
		"if [ -S \"$PGHOST/.s.PGSQL.$PGPORT\" ]; then socket=socket; fi\n" +
		"where=$(printf '%s\\037' " + name + " \"$PGHOST\" \"$PGPORT\" \"$socket\")\n" +
		"printf '%s\\n' \"$where\" >> " + transport.Quote(f.env) + "\n"
	if f.probe == "" {
		return s
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return s + probeEnv + "=" + transport.Quote(f.probe+"-"+name) + " " +
		transport.Quote(exe) + " || exit 9\n"
}

// barrierScript returns the commands of pg_dump that wait for another start, or nothing
// without barrier.
func (f *fake) barrierScript() string {
	if !f.barrier {
		return ""
	}
	dir := transport.Quote(f.work)
	return ": > " + dir + "/start-\"$PGDATABASE\"\n" +
		"i=0\nwhile [ \"$i\" -lt 100 ]; do\n" +
		"\tn=0\n\tfor s in " + dir + "/start-*; do\n" +
		"\t\tif [ -e \"$s\" ]; then n=$((n + 1)); fi\n\tdone\n" +
		"\tif [ \"$n\" -ge 2 ]; then break; fi\n" +
		"\tsleep 0.1\n\ti=$((i + 1))\ndone\n" +
		"if [ \"$n\" -lt 2 ]; then exit 98; fi\n"
}

// call is one run of the fake pg_dump.
type call struct {
	database string
	password string
	args     []string
}

// readCalls returns the runs of pg_dump sorted by the database, nil when it did not run.
func readCalls(t *testing.T, f *fake) []call {
	t.Helper()
	return parseCalls(t, f.calls)
}

// readGlobalsCalls returns the runs of pg_dumpall, nil when it did not run.
func readGlobalsCalls(t *testing.T, f *fake) []call {
	t.Helper()
	return parseCalls(t, f.globalsCalls)
}

// parseCalls returns the runs that a fake program wrote to file sorted by the database,
// nil when the file does not exist.
func parseCalls(t *testing.T, file string) []call {
	t.Helper()
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls []call
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		fields := strings.Split(strings.TrimSuffix(line, "\x1f"), "\x1f")
		calls = append(calls, call{database: fields[0], password: fields[1],
			args: fields[2:]})
	}
	slices.SortFunc(calls, func(a, b call) int {
		return strings.Compare(a.database, b.database)
	})
	return calls
}

// runWith runs the source of c with the fake programs in dst and returns its result and
// the records of its logger.
func runWith(t *testing.T, c Config, f *fake, dst string) (
	*source.Report, *logRecorder, error) {
	t.Helper()
	f.write(t)
	c.BinDir = &f.bin
	rec := &logRecorder{}
	rt := &source.Runtime{Log: rec.logger(), Transport: transport.NewLocal(),
		Secrets: mapResolver{passRef: testPassword}}
	got, err := newSource(c).Run(context.Background(), rt, dst)
	return got, rec, err
}

// plainDump returns a dump in the format plain of pg_dump 17.6 and later, with the
// marker before \unrestrict.
func plainDump(name string) []byte {
	return []byte("--\n-- PostgreSQL database dump\n--\n\n\\restrict k1\n\n" +
		"CREATE TABLE " + name + " (x int);\n\n--\n" +
		"-- PostgreSQL database dump complete\n--\n\n\\unrestrict k1\n\n")
}

// globalsDump is what the fake pg_dumpall prints by default: the roles of a cluster as
// pg_dumpall 17.6 and later print them, with the marker before \unrestrict.
const globalsDump = "--\n-- PostgreSQL database cluster dump\n--\n\n\\restrict k2\n\n" +
	"CREATE ROLE app;\n\n--\n-- PostgreSQL database cluster dump complete\n--\n\n" +
	"\\unrestrict k2\n\n"

// customDump returns a dump in the format custom.
func customDump(name string) []byte {
	return append([]byte("PGDMP\x01\x10\x00\x04\x08\x01\x00"), []byte(name)...)
}

// tarDump returns a dump in the format tar whose members have the names.
func tarDump(t *testing.T, names ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range names {
		body := []byte("PGDMP " + name)
		hdr := &tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)),
			Typeflag: tar.TypeReg, ModTime: time.Unix(1_700_000_000, 0),
			Uname: "postgres", Gname: "postgres", Format: tar.FormatUSTAR}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// writeFile writes the file of a test with the content.
func writeFile(t *testing.T, file, content string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// readFile returns the content of the file, "<absent>" when it does not exist.
func readFile(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return "<absent>"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// entries returns the sorted names in dir.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(list))
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

// artifact returns the artifact of the file name in dst with the content.
func artifact(dst, name, kind string, content []byte) source.Artifact {
	return source.Artifact{Path: filepath.Join(dst, name), Kind: kind,
		Bytes: int64(len(content))}
}

func TestSource_Run(t *testing.T) {
	alpha := customDump("alpha")
	space := customDump("my db=1")
	plain := plainDump("alpha")
	tarAlpha := tarDump(t, "toc.dat", "3424.dat", "restore.sql")
	tests := []struct {
		name      string
		c         Config
		databases []string
		outcomes  map[string]outcome
		want      func(dst string) []source.Artifact
		wantFiles map[string][]byte
		wantCalls []call
		wantSkip  []source.SkippedItem
		barrier   bool
	}{
		{
			name:      "custom by default",
			databases: []string{"alpha", "template1"},
			outcomes:  map[string]outcome{"alpha": {stdout: alpha}},
			want: func(dst string) []source.Artifact {
				return []source.Artifact{artifact(dst, "alpha.dump", source.KindArchive, alpha)}
			},
			wantFiles: map[string][]byte{"alpha.dump": alpha},
			wantCalls: []call{{database: "alpha",
				args: []string{"--format=custom", "--compress=0", "-w"}}},
			wantSkip: []source.SkippedItem{{Name: "template1", Reason: dump.ReasonSystem}},
		},
		{
			name:      "plain with args",
			c:         Config{Format: ptr("plain"), Args: []string{"--no-owner", "-n", "public"}},
			databases: []string{"alpha"},
			outcomes:  map[string]outcome{"alpha": {stdout: plain}},
			want: func(dst string) []source.Artifact {
				return []source.Artifact{artifact(dst, "alpha.sql", source.KindSQL, plain)}
			},
			wantFiles: map[string][]byte{"alpha.sql": plain},
			wantCalls: []call{{database: "alpha",
				args: []string{"--format=plain", "-w", "--no-owner", "-n", "public"}}},
		},
		{
			name:      "tar",
			c:         Config{Format: ptr("tar")},
			databases: []string{"alpha"},
			outcomes:  map[string]outcome{"alpha": {stdout: tarAlpha}},
			want: func(dst string) []source.Artifact {
				return []source.Artifact{artifact(dst, "alpha.tar", source.KindArchive, tarAlpha)}
			},
			wantFiles: map[string][]byte{"alpha.tar": tarAlpha},
			wantCalls: []call{{database: "alpha", args: []string{"--format=tar", "-w"}}},
		},
		{
			name:      "name with = and space, password in the environment",
			c:         Config{Config: pgconn.Config{Password: passRef}},
			databases: []string{"my db=1"},
			outcomes:  map[string]outcome{"my db=1": {stdout: space}},
			want: func(dst string) []source.Artifact {
				return []source.Artifact{
					artifact(dst, "my%20db%3D1.dump", source.KindArchive, space)}
			},
			wantFiles: map[string][]byte{"my%20db%3D1.dump": space},
			wantCalls: []call{{database: "my db=1", password: testPassword,
				args: []string{"--format=custom", "--compress=0", "-w"}}},
		},
		{
			name: "filter and parallel",
			c: Config{DatabasesInclude: []string{"app.*"},
				DatabasesExclude: []string{"app_tmp"}, Parallel: ptr(2)},
			barrier:   true,
			databases: []string{"app1", "app2", "app_tmp", "other", "template0"},
			outcomes: map[string]outcome{"app1": {stdout: alpha},
				"app2": {stdout: alpha}},
			want: func(dst string) []source.Artifact {
				return []source.Artifact{artifact(dst, "app1.dump", source.KindArchive, alpha),
					artifact(dst, "app2.dump", source.KindArchive, alpha)}
			},
			wantFiles: map[string][]byte{"app1.dump": alpha, "app2.dump": alpha},
			wantCalls: []call{
				{database: "app1", args: []string{"--format=custom", "--compress=0", "-w"}},
				{database: "app2", args: []string{"--format=custom", "--compress=0", "-w"}},
			},
			wantSkip: []source.SkippedItem{
				{Name: "app_tmp", Reason: "matched by databases_exclude"},
				{Name: "other", Reason: "not matched by databases_include"},
				{Name: "template0", Reason: dump.ReasonSystem},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.databases, f.outcomes, f.barrier = tt.databases, tt.outcomes, tt.barrier
			dst := t.TempDir()
			got, _, err := runWith(t, tt.c, f, dst)
			if err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			want := append([]source.Artifact{artifact(dst, "_globals.sql", source.KindSQL,
				[]byte(globalsDump))}, tt.want(dst)...)
			if !reflect.DeepEqual(got.Artifacts, want) {
				t.Errorf("Report.Artifacts = %#v, want %#v", got.Artifacts, want)
			}
			if !reflect.DeepEqual(got.SkippedItems, tt.wantSkip) {
				t.Errorf("Report.SkippedItems = %#v, want %#v", got.SkippedItems, tt.wantSkip)
			}
			wantFiles := map[string][]byte{"_globals.sql": []byte(globalsDump)}
			for name, content := range tt.wantFiles {
				wantFiles[name] = content
			}
			var size int64
			for name, content := range wantFiles {
				size += int64(len(content))
				if got := readFile(t, filepath.Join(dst, name)); got != string(content) {
					t.Errorf("file %s = %q, want %q", name, got, content)
				}
			}
			if got.Bytes != size || got.Files != int64(len(wantFiles)) {
				t.Errorf("Report.Bytes, Files = %d, %d, want %d, %d", got.Bytes, got.Files,
					size, len(wantFiles))
			}
			if n := len(entries(t, dst)); n != len(wantFiles) {
				t.Errorf("dst holds %v, want only %d artifacts", entries(t, dst), len(wantFiles))
			}
			calls := readCalls(t, f)
			if !reflect.DeepEqual(calls, tt.wantCalls) {
				t.Errorf("pg_dump runs = %#v, want %#v", calls, tt.wantCalls)
			}
			for _, c := range calls {
				for _, arg := range c.args {
					if strings.Contains(arg, testPassword) {
						t.Errorf("argument %q holds the password", arg)
					}
				}
			}
		})
	}
}

func TestSource_Run_failedDatabase(t *testing.T) {
	alpha := customDump("alpha")
	f := newFake(t)
	f.databases = []string{"alpha", "beta", "gamma", "template1"}
	f.outcomes = map[string]outcome{
		"alpha": {stdout: alpha},
		"beta":  {stdout: []byte("PGDMP partial"), stderr: "pg_dump: error: boom\n", code: 3},
		"gamma": {stdout: alpha},
	}
	dst := t.TempDir()
	writeFile(t, filepath.Join(dst, "beta.dump"), "old")
	got, rec, err := runWith(t, Config{Globals: ptr(false)}, f, dst)
	if err == nil || err.Error() != "1 items failed: beta" {
		t.Fatalf("Source.Run() error = %v, want 1 items failed: beta", err)
	}
	if got == nil || len(got.Artifacts) != 2 {
		t.Fatalf("Source.Run() report = %#v, want the artifacts of alpha and gamma", got)
	}
	wantSkip := []source.SkippedItem{{Name: "template1", Reason: dump.ReasonSystem}}
	if !reflect.DeepEqual(got.SkippedItems, wantSkip) {
		t.Errorf("Report.SkippedItems = %#v, want %#v", got.SkippedItems, wantSkip)
	}
	for name, want := range map[string]string{"alpha.dump": string(alpha),
		"beta.dump": "old", "gamma.dump": string(alpha)} {
		if got := readFile(t, filepath.Join(dst, name)); got != want {
			t.Errorf("file %s = %q, want %q", name, got, want)
		}
	}
	if names := entries(t, dst); !reflect.DeepEqual(names,
		[]string{"alpha.dump", "beta.dump", "gamma.dump"}) {
		t.Errorf("dst holds %v, want no part", names)
	}
	failed := rec.records(t, "source item failed")
	if len(failed) != 1 || failed[0]["item"] != "beta" ||
		!strings.Contains(fmt.Sprint(failed[0]["error"]), "exit code 3") {
		t.Errorf("records source item failed = %v, want beta with exit code 3", failed)
	}
	var output []map[string]any
	for _, r := range rec.records(t, "postgres output") {
		if r["program"] == "pg_dump" {
			output = append(output, r)
		}
	}
	if len(output) != 1 || output[0]["item"] != "beta" || output[0]["stream"] != "stderr" ||
		output[0]["line"] != "pg_dump: error: boom" || output[0]["level"] != "INFO" {
		t.Errorf("records postgres output = %v, want the line of beta", output)
	}
}

func TestSource_Run_checks(t *testing.T) {
	plain := plainDump("alpha")
	tests := []struct {
		name      string
		format    string
		stdout    []byte
		file      string
		wantCheck string
	}{
		{name: "plain without the marker", format: "plain",
			stdout: plain[:len(plain)-40], file: "alpha.sql", wantCheck: "check tail failed"},
		{name: "plain empty", format: "plain", stdout: nil, file: "alpha.sql",
			wantCheck: "check empty failed"},
		{name: "custom without PGDMP", format: "custom", stdout: []byte("PGDM"),
			file: "alpha.dump", wantCheck: "check head failed"},
		{name: "tar without toc.dat first", format: "tar",
			stdout: tarDump(t, "restore.sql", "toc.dat"), file: "alpha.tar",
			wantCheck: "check tar failed"},
		{name: "tar shorter than a header", format: "tar", stdout: []byte("toc.dat"),
			file: "alpha.tar", wantCheck: "check tar failed"},
		{name: "tar with the GNU magic", format: "tar",
			stdout: withHeader(tarDump(t, "toc.dat"), tarMagicOffset, "ustar  \x00"),
			file:   "alpha.tar", wantCheck: "check tar failed"},
		{name: "tar with another version", format: "tar",
			stdout: withHeader(tarDump(t, "toc.dat"), tarMagicOffset, "ustar\x0001"),
			file:   "alpha.tar", wantCheck: "check tar failed"},
		{name: "tar with a broken checksum", format: "tar",
			stdout: brokenChecksum(tarDump(t, "toc.dat")), file: "alpha.tar",
			wantCheck: "check tar failed"},
		{name: "tar of a directory type", format: "tar",
			stdout: withHeader(tarDump(t, "toc.dat"), tarTypeOffset, "5"),
			file:   "alpha.tar", wantCheck: "check tar failed"},
		{name: "tar with the NUL type", format: "tar",
			stdout: withHeader(tarDump(t, "toc.dat"), tarTypeOffset, "\x00"),
			file:   "alpha.tar", wantCheck: "check tar failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.databases = []string{"alpha"}
			f.outcomes = map[string]outcome{"alpha": {stdout: tt.stdout}}
			dst := t.TempDir()
			writeFile(t, filepath.Join(dst, tt.file), "old")
			_, rec, err := runWith(t, Config{Format: ptr(tt.format), Globals: ptr(false)}, f,
				dst)
			if err == nil || err.Error() != "1 items failed: alpha" {
				t.Fatalf("Source.Run() error = %v, want 1 items failed: alpha", err)
			}
			if got := readFile(t, filepath.Join(dst, tt.file)); got != "old" {
				t.Errorf("file %s = %q, want the previous artifact", tt.file, got)
			}
			if names := entries(t, dst); !reflect.DeepEqual(names, []string{tt.file}) {
				t.Errorf("dst holds %v, want only %s", names, tt.file)
			}
			failed := rec.records(t, "source item failed")
			if len(failed) != 1 || failed[0]["error"] != tt.wantCheck {
				t.Errorf("records source item failed = %v, want %q", failed, tt.wantCheck)
			}
		})
	}
}

// Offsets in the first header of a tar stream: the type, the magic with the version,
// and the user name.
const (
	tarTypeOffset  = 156
	tarMagicOffset = 257
	tarUnameOffset = 265
)

// withHeader returns the tar stream whose first header holds the bytes of data at the
// offset with the checksum recomputed, so the changed property is the only wrong one.
func withHeader(stream []byte, offset int, data string) []byte {
	out := bytes.Clone(stream)
	copy(out[offset:], data)
	copy(out[148:156], "        ")
	sum := 0
	for _, b := range out[:512] {
		sum += int(b)
	}
	copy(out[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return out
}

// brokenChecksum returns the tar stream with a changed byte of the user name of its
// first header and the stored checksum as before, so only the checksum is wrong.
func brokenChecksum(stream []byte) []byte {
	out := bytes.Clone(stream)
	out[tarUnameOffset] = 'q'
	return out
}

func TestSource_Run_otherFormatRemoved(t *testing.T) {
	alpha := customDump("alpha")
	f := newFake(t)
	f.databases = []string{"alpha"}
	f.outcomes = map[string]outcome{"alpha": {stdout: alpha}}
	dst := t.TempDir()
	writeFile(t, filepath.Join(dst, "alpha.sql"), "old plain")
	writeFile(t, filepath.Join(dst, "_own.sql"), "kept")
	if _, _, err := runWith(t, Config{Globals: ptr(false)}, f, dst); err != nil {
		t.Fatalf("Source.Run() error = %v", err)
	}
	if names := entries(t, dst); !reflect.DeepEqual(names,
		[]string{"_own.sql", "alpha.dump"}) {
		t.Errorf("dst holds %v, want _own.sql and alpha.dump", names)
	}
}

func TestSource_Run_errors(t *testing.T) {
	tests := []struct {
		name      string
		c         Config
		databases []string
		psqlCode  int
		wantErr   error
		wantText  string
		wantSkip  []source.SkippedItem
		wantRoles bool // pg_dumpall ran once and wrote _globals.sql
	}{
		{name: "unpack without tar", c: Config{Unpack: ptr(true)},
			databases: []string{"alpha"},
			wantText:  "pg_dump: unpack is allowed only with format tar"},
		{name: "no database selected", c: Config{DatabasesExclude: []string{"alpha"}},
			databases: []string{"alpha", "template1"}, wantErr: dump.ErrNoItems,
			wantSkip: []source.SkippedItem{
				{Name: "alpha", Reason: "matched by databases_exclude"},
				{Name: "template1", Reason: dump.ReasonSystem},
			}, wantRoles: true},
		{name: "failed list of databases", databases: []string{"alpha"}, psqlCode: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.databases, f.psqlCode = tt.databases, tt.psqlCode
			dst := t.TempDir()
			writeFile(t, filepath.Join(dst, "alpha.dump"), "old")
			got, _, err := runWith(t, tt.c, f, dst)
			switch {
			case err == nil:
				t.Fatal("Source.Run() error = nil")
			case tt.wantErr != nil && !errors.Is(err, tt.wantErr):
				t.Errorf("Source.Run() error = %v, want %v", err, tt.wantErr)
			case tt.wantText != "" && err.Error() != tt.wantText:
				t.Errorf("Source.Run() error = %v, want %s", err, tt.wantText)
			}
			if tt.wantSkip != nil &&
				(got == nil || !reflect.DeepEqual(got.SkippedItems, tt.wantSkip)) {
				t.Errorf("Source.Run() report = %#v, want skipped %#v", got, tt.wantSkip)
			}
			if calls := readCalls(t, f); calls != nil {
				t.Errorf("pg_dump runs = %#v, want none", calls)
			}
			if got := readFile(t, filepath.Join(dst, "alpha.dump")); got != "old" {
				t.Errorf("file alpha.dump = %q, want the previous artifact", got)
			}
			wantFile, wantCalls := "<absent>", []call(nil)
			if tt.wantRoles {
				wantFile, wantCalls = globalsDump, []call{{args: globalsArgs}}
			}
			if calls := readGlobalsCalls(t, f); !reflect.DeepEqual(calls, wantCalls) {
				t.Errorf("pg_dumpall runs = %#v, want %#v", calls, wantCalls)
			}
			if got := readFile(t, filepath.Join(dst, "_globals.sql")); got != wantFile {
				t.Errorf("file _globals.sql = %q, want %q", got, wantFile)
			}
		})
	}
}

func TestSource_Run_noTransport(t *testing.T) {
	got, err := newSource(Config{}).Run(context.Background(), &source.Runtime{},
		t.TempDir())
	if got != nil || !errors.Is(err, errNoTransport) {
		t.Errorf("Source.Run() = %v, %v, want nil, %v", got, err, errNoTransport)
	}
}

func TestSource_argv(t *testing.T) {
	tests := []struct {
		name string
		c    Config
		want []string
	}{
		{name: "custom", c: Config{Args: []string{"-v"}},
			want: []string{"--format=custom", "--compress=0", "-w", "-v"}},
		{name: "plain", c: Config{Format: ptr("plain")},
			want: []string{"--format=plain", "-w"}},
		{name: "tar", c: Config{Format: ptr("tar"), Args: []string{"--compress", "0"}},
			want: []string{"--format=tar", "-w", "--compress", "0"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := newSource(tt.c).argv(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Source.argv() = %q, want %q", got, tt.want)
			}
		})
	}
}
