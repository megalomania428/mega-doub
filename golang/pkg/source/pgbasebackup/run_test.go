// cspell:ignore basebackup pgbasebackup pgconn psql

package pgbasebackup

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// member is one member of a tar stream that a test builds; a name that ends with / is a
// directory, a member with link is a symbolic link to it.
type member struct {
	name string
	body string
	link string
}

// segment is the name of a WAL segment in the streams of the tests.
const segment = "pg_wal/000000010000000000000002"

// fullCopy are the members of a copy with -X fetch, in the order of pg_basebackup 17.
var fullCopy = []member{
	{name: "backup_label", body: "START WAL LOCATION: 0/2000028\n"},
	{name: "base/"},
	{name: "base/1/"},
	{name: "base/1/1259", body: "relation"},
	{name: "global/"},
	{name: "global/pg_control", body: "control"},
	{name: "pg_wal/"},
	{name: segment, body: "wal"},
	{name: "pg_wal/archive_status/"},
	{name: "backup_manifest", body: "{\"PostgreSQL-Backup-Manifest-Version\": 2}\n"},
}

// tarStream returns the tar stream of the members, with the two zero blocks of the end.
func tarStream(t *testing.T, members []member) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range members {
		hdr := &tar.Header{Name: m.name, Mode: 0o600, Size: int64(len(m.body)),
			Typeflag: tar.TypeReg}
		switch {
		case m.link != "":
			hdr.Mode, hdr.Size, hdr.Typeflag, hdr.Linkname = 0o777, 0, tar.TypeSymlink, m.link
		case m.name[len(m.name)-1] == '/':
			hdr.Mode, hdr.Size, hdr.Typeflag = 0o700, 0, tar.TypeDir
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(m.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// without returns the members without those with the names.
func without(members []member, names ...string) []member {
	var out []member
	for _, m := range members {
		if !slices.Contains(names, m.name) {
			out = append(out, m)
		}
	}
	return out
}

// fake is the pair of fake programs psql and pg_basebackup in bin, the bin_dir of the
// source. pg_basebackup writes its arguments, one per line, to the file args, prints
// stderr to its stderr and the file stream to its stdout, and exits with code.
type fake struct {
	bin     string
	args    string // file of the arguments of pg_basebackup
	stream  string // file that pg_basebackup prints
	version string // what psql prints
	stderr  string
	code    int
	sleep   int // seconds that pg_basebackup stays silent after the stream
}

// write writes both programs; the test calls it after it sets the fields.
func (f fake) write(t *testing.T) {
	t.Helper()
	programs := map[string]string{
		"psql": "printf '%s\\n' " + transport.Quote(f.version) + "\n",
		"pg_basebackup": "printf '%s\\n' \"$@\" > " + transport.Quote(f.args) + "\n" +
			"printf '%s' " + transport.Quote(f.stderr) + " >&2\n" +
			"cat " + transport.Quote(f.stream) + "\n" +
			"sleep " + strconv.Itoa(f.sleep) + "\n" +
			"exit " + strconv.Itoa(f.code) + "\n",
	}
	for name, body := range programs {
		file := filepath.Join(f.bin, name)
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// setup writes the fake programs and the stream, and returns the fake and the directory
// that the test uses as bin_dir.
func setup(t *testing.T, stream []byte) fake {
	t.Helper()
	requirePrograms(t, "sh", "cat")
	work := t.TempDir()
	f := fake{bin: t.TempDir(), args: filepath.Join(work, "args"),
		stream: filepath.Join(work, "stream"), version: "170004"}
	if err := os.WriteFile(f.stream, stream, 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// runWith runs the source of c with the fake programs and returns its result and the
// records of its logger.
func runWith(t *testing.T, c Config, f fake, dst string) (
	*source.Report, *logRecorder, error) {
	t.Helper()
	f.write(t)
	c.BinDir = &f.bin
	rec := &logRecorder{}
	rt := &source.Runtime{Log: rec.logger(), Transport: transport.NewLocal()}
	got, err := newSource(c).Run(context.Background(), rt, dst)
	return got, rec, err
}

// readArgs returns the arguments that pg_basebackup got, nil when it did not run.
func readArgs(t *testing.T, f fake) []string {
	t.Helper()
	data, err := os.ReadFile(f.args)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// regular returns the number and the total size of the regular files of the members.
func regular(members []member) (count, size int64) {
	for _, m := range members {
		if m.link == "" && !strings.HasSuffix(m.name, "/") {
			count++
			size += int64(len(m.body))
		}
	}
	return count, size
}

// dotted returns the members with the names that start with ./.
func dotted(members []member) []member {
	out := slices.Clone(members)
	for i := range out {
		out[i].name = "./" + out[i].name
	}
	return out
}

// replace returns the members where the member of the name is the member m.
func replace(members []member, name string, m member) []member {
	out := slices.Clone(members)
	for i := range out {
		if out[i].name == name {
			out[i] = m
		}
	}
	return out
}

// bare are the members of a copy without the directory pg_wal.
var bare = without(fullCopy, "pg_wal/", segment, "pg_wal/archive_status/")

// withPrior writes the previous artifact of the form into dst.
func withPrior(t *testing.T, dst string, unpack bool) {
	t.Helper()
	if unpack {
		if err := os.MkdirAll(filepath.Join(dst, "base"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dst, "base", "old"), "old")
		return
	}
	writeFile(t, filepath.Join(dst, "base.tar"), "old")
}

// writeFile writes a file of the test.
func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// parts returns the names in dir that end with .part.
func parts(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".part") {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestSource_Run(t *testing.T) {
	cut := func(b []byte) []byte { return b[:len(b)-1024] }
	midControl := func(b []byte) []byte {
		return b[:bytes.LastIndex(b, []byte("control"))+3]
	}
	linked := replace(without(fullCopy, segment, "pg_wal/archive_status/"), "pg_wal/",
		member{name: "pg_wal", link: "wal2"})
	linked = slices.Insert(linked, len(linked)-1,
		member{name: "wal2/"}, member{name: "wal2/000000010000000000000002", body: "wal"})
	over := slices.Insert(slices.Clone(fullCopy), 8, member{name: segment, link: "x"})
	linkFirst := slices.Concat(
		without(fullCopy, "pg_wal/", segment, "pg_wal/archive_status/", "backup_manifest"),
		[]member{{name: "pg_wal", link: "wal2"}, {name: segment, body: "wal"},
			{name: "pg_wal/"}, {name: "backup_manifest", body: "m"}})
	extra := func(m ...member) []member {
		return slices.Concat(bare, m)
	}
	tests := []struct {
		name     string
		c        Config
		members  []member
		mutate   func([]byte) []byte
		version  string
		stderr   string
		code     int
		file     string // "" is success, "*" any error, else a part of the error
		dir      string
		fileOnly bool
		argv     []string
		noArgs   bool
	}{
		{name: "full copy", stderr: "line one\nline two\n"},
		{name: "none without pg_wal", members: bare,
			c: Config{WalMethod: ptr("none"), Checkpoint: ptr("spread"),
				Args: []string{"-P", "--label", "my label"}},
			argv: []string{"-D", "-", "-F", "t", "-X", "none", "-c", "spread", "-w", "-P",
				"--label", "my label"}},
		{name: "names with ./", members: dotted(fullCopy)},
		{name: "no label", members: without(fullCopy, "backup_label"),
			file: "check backup_label failed", dir: "check backup_label failed"},
		{name: "no manifest", members: without(fullCopy, "backup_manifest"),
			file: "check backup_manifest failed", dir: "check backup_manifest failed"},
		{name: "no segment", members: without(fullCopy, segment),
			file: "check pg_wal failed", dir: "check pg_wal failed"},
		{name: "label is a directory",
			members: replace(fullCopy, "backup_label", member{name: "backup_label/"}),
			file:    "check backup_label failed", dir: "check backup_label failed"},
		{name: "pg_wal is a link", members: linked,
			file: "check pg_wal failed", dir: "check pg_wal failed"},
		{name: "segment replaced by a link", members: over,
			file: "check pg_wal failed", dir: "*"},
		{name: "link, segment, then directory", members: linkFirst,
			file: "check pg_wal failed", dir: "*"},
		{name: "segment without pg_wal member", members: without(fullCopy, "pg_wal/")},
		{name: "link ././pg_wal then segment", fileOnly: true,
			members: extra(member{name: "././pg_wal", link: "wal2"},
				member{name: segment, body: "wal"}),
			file: "check pg_wal failed"},
		{name: "segment pg_wal/./x", fileOnly: true,
			members: extra(member{name: "pg_wal/./000000010000000000000002", body: "wal"})},
		{name: "segment x/../pg_wal/x", fileOnly: true,
			members: extra(member{name: "x/../" + segment, body: "wal"}),
			file:    "check pg_wal failed"},
		{name: "no end blocks", mutate: cut, file: "missing end-of-archive blocks",
			dir: "*"},
		{name: "cut inside a member", mutate: midControl, file: "unexpected EOF",
			dir: "unexpected EOF"},
		{name: "exit code", mutate: func([]byte) []byte { return nil }, code: 1,
			stderr: "pg_basebackup: error: can only write single tablespace to stdout, " +
				"database has 2\n",
			file: "database has 2", dir: "database has 2"},
		{name: "old server", version: "140013", noArgs: true,
			file: "postgres server version 140013 is not supported: 15 or newer is required",
			dir:  "postgres server version 140013 is not supported: 15 or newer is required"},
	}
	for _, tt := range tests {
		for _, unpack := range []bool{false, true} {
			if unpack && tt.fileOnly {
				continue
			}
			name, want := tt.name+"/file", tt.file
			if unpack {
				name, want = tt.name+"/dir", tt.dir
			}
			t.Run(name, func(t *testing.T) {
				members := tt.members
				if members == nil {
					members = fullCopy
				}
				stream := tarStream(t, members)
				if tt.mutate != nil {
					stream = tt.mutate(stream)
				}
				f := setup(t, stream)
				f.stderr, f.code = tt.stderr, tt.code
				if tt.version != "" {
					f.version = tt.version
				}
				c := tt.c
				c.Unpack = ptr(unpack)
				dst := t.TempDir()
				withPrior(t, dst, unpack)
				got, rec, err := runWith(t, c, f, dst)
				if want != "" {
					checkFailure(t, err, want, tt.code, dst, unpack)
					if tt.noArgs && readArgs(t, f) != nil {
						t.Errorf("pg_basebackup ran, but the version is not supported")
					}
					return
				}
				if err != nil {
					t.Fatalf("Source.Run() error = %v", err)
				}
				checkSuccess(t, got, dst, unpack, stream, members)
				argv := tt.argv
				if argv == nil {
					argv = []string{"-D", "-", "-F", "t", "-X", "fetch", "-c", "fast", "-w"}
				}
				if gotArgs := readArgs(t, f); !slices.Equal(gotArgs, argv) {
					t.Errorf("arguments = %q, want %q", gotArgs, argv)
				}
				checkLog(t, rec, tt.stderr)
			})
		}
	}
}

// checkFailure checks the error of a failed run and that the previous artifact stayed.
func checkFailure(t *testing.T, err error, want string, code int, dst string,
	unpack bool) {
	t.Helper()
	if err == nil {
		t.Fatal("Source.Run() succeeded, want an error")
	}
	if want != "*" && !strings.Contains(err.Error(), want) {
		t.Errorf("Source.Run() error = %q, want it to contain %q", err, want)
	}
	if code != 0 {
		exitErr, ok := err.(*transport.ExitError)
		if !ok {
			t.Fatalf("Source.Run() error is %T, want *transport.ExitError", err)
		}
		var target *transport.ExitError
		if !errors.As(err, &target) || target.Code != code || exitErr.Code != code {
			t.Errorf("exit code of %v, want %d", err, code)
		}
	}
	prior, name := filepath.Join(dst, "base.tar"), "base.tar"
	if unpack {
		prior, name = filepath.Join(dst, "base", "old"), "base/old"
	}
	if data, readErr := os.ReadFile(prior); readErr != nil || string(data) != "old" {
		t.Errorf("previous %s = %q, %v, want old", name, data, readErr)
	}
	if got := parts(t, dst); len(got) != 0 {
		t.Errorf("parts left in dst: %v", got)
	}
}

// checkSuccess checks the artifact and the report of a successful run.
func checkSuccess(t *testing.T, got *source.Report, dst string, unpack bool,
	stream []byte, members []member) {
	t.Helper()
	count, size := regular(members)
	want := source.Artifact{Path: filepath.Join(dst, "base.tar"), Kind: source.KindArchive,
		Bytes: int64(len(stream))}
	files := int64(1)
	if unpack {
		want = source.Artifact{Path: filepath.Join(dst, "base"), Kind: source.KindTree,
			Bytes: size}
		files = count
	}
	if !reflect.DeepEqual(got.Artifacts, []source.Artifact{want}) {
		t.Errorf("Artifacts = %v, want %v", got.Artifacts, want)
	}
	if got.Bytes != want.Bytes || got.Files != files || len(got.Warnings) != 0 {
		t.Errorf("Bytes, Files, Warnings = %d, %d, %v, want %d, %d, none", got.Bytes,
			got.Files, got.Warnings, want.Bytes, files)
	}
	if unpack {
		for name, body := range bodies(members) {
			data, err := os.ReadFile(filepath.Join(dst, "base", filepath.FromSlash(name)))
			if err != nil || string(data) != body {
				t.Errorf("base/%s = %q, %v, want %q", name, data, err, body)
			}
		}
		if _, err := os.Stat(filepath.Join(dst, "base", "old")); err == nil {
			t.Error("the previous base/old is still there")
		}
	} else if data, err := os.ReadFile(want.Path); err != nil || !bytes.Equal(data, stream) {
		t.Errorf("base.tar differs from the stream: %v", err)
	}
	if left := parts(t, dst); len(left) != 0 {
		t.Errorf("parts left in dst: %v", left)
	}
}

// bodies returns the content of the regular files of the members by their clean names;
// a later member of a name replaces an earlier one.
func bodies(members []member) map[string]string {
	out := map[string]string{}
	for _, m := range members {
		if m.link == "" && !strings.HasSuffix(m.name, "/") {
			out[path.Clean(m.name)] = m.body
		}
	}
	return out
}

// checkLog checks the records of the server version and of the stderr lines.
func checkLog(t *testing.T, rec *logRecorder, stderr string) {
	t.Helper()
	servers := rec.records(t, "postgres server")
	if len(servers) != 1 || servers[0]["version"] != float64(170004) {
		t.Errorf("postgres server records = %v, want one with version 170004", servers)
	}
	var lines []any
	for _, r := range rec.records(t, "postgres output") {
		if r["program"] != "pg_basebackup" {
			continue
		}
		if r["stream"] != "stderr" || r["level"] != "INFO" {
			t.Errorf("postgres output record = %v", r)
		}
		lines = append(lines, r["line"])
	}
	var want []any
	for _, l := range strings.Split(strings.TrimSuffix(stderr, "\n"), "\n") {
		if l != "" {
			want = append(want, l)
		}
	}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("stderr lines = %v, want %v", lines, want)
	}
}

func TestSource_Run_local(t *testing.T) {
	tests := []struct {
		name    string
		noLocal bool
		wantErr string
	}{
		{name: "copy through the tunnel"},
		{name: "no local transport", noLocal: true,
			wantErr: "local transport is required for run_on: local"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := shortTempDir(t)
			f := localSetup(t)
			f.probe = filepath.Join(t.TempDir(), "probe")
			putFiles(t, f, localCopy(t, walStream))
			f.write(t)
			dst := t.TempDir()
			writeFile(t, filepath.Join(dst, "base.tar"), "old")
			target := &targetStub{Transport: transport.NewLocal(),
				server: stubServer(t, tmp)}
			rt := &source.Runtime{Transport: target}
			if !tt.noLocal {
				rt.LocalTransport = transport.NewLocal()
			}
			c := Config{Config: pgconn.Config{RunOn: ptr(pgconn.RunOnLocal),
				BinDir: &f.bin, Host: ptr("/run/pg"), Port: ptr(5433)}}
			got, err := newSource(c).Run(context.Background(), rt, dst)
			if target.runs != 0 {
				t.Errorf("programs run on the target = %d, want 0", target.runs)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Source.Run() error = %v, want %q in it", err, tt.wantErr)
				}
				if _, serr := os.Stat(filepath.Join(dst, "base.tar")); serr != nil {
					t.Errorf("base.tar after a failed run: %v, want it kept", serr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			if len(target.recorded()) == 0 {
				t.Error("the tunnel did not dial the target")
			}
			if probe, rdErr := os.ReadFile(f.probe); rdErr != nil ||
				string(probe) != greeting {
				t.Errorf("probe read %q, %v, want %q", probe, rdErr, greeting)
			}
			want := filepath.Join(dst, "basebackup")
			if len(got.Artifacts) != 1 || got.Artifacts[0].Path != want ||
				got.Artifacts[0].Kind != source.KindTree || got.Files != 3 ||
				got.Duration <= 0 || len(got.Warnings) != 0 {
				t.Errorf("report = %+v, want one tree artifact %s with 3 files", got, want)
			}
			for _, name := range []string{"base.tar", "pg_wal.tar", "backup_manifest"} {
				fi, err := os.Lstat(filepath.Join(want, name))
				if err != nil || !fi.Mode().IsRegular() {
					t.Errorf("basebackup/%s: %v, want a regular file", name, err)
				}
			}
			if _, err := os.Lstat(filepath.Join(dst, "base.tar")); !errors.Is(err,
				fs.ErrNotExist) {
				t.Errorf("base.tar of run_on: target after the copy: %v, want it removed",
					err)
			}
		})
	}
}

func TestSource_Run_swap(t *testing.T) {
	stream := tarStream(t, fullCopy)
	f := setup(t, stream)
	dst := t.TempDir()
	file, dir := Config{}, Config{Unpack: ptr(true)}
	exists := func(name string) bool {
		_, err := os.Lstat(filepath.Join(dst, name))
		return err == nil
	}
	removed := func(rec *logRecorder, path string) {
		t.Helper()
		recs := rec.records(t, "source item removed")
		if len(recs) != 1 || recs[0]["item"] != "base" || recs[0]["path"] != path {
			t.Errorf("source item removed records = %v, want one for %s", recs, path)
		}
	}
	if _, rec, err := runWith(t, file, f, dst); err != nil || !exists("base.tar") ||
		len(rec.records(t, "source item removed")) != 0 {
		t.Fatalf("first file run: error = %v, base.tar exists = %v", err, exists("base.tar"))
	}
	_, rec, err := runWith(t, dir, f, dst)
	if err != nil || !exists("base") || exists("base.tar") {
		t.Fatalf("dir run: error = %v, base = %v, base.tar = %v", err, exists("base"),
			exists("base.tar"))
	}
	removed(rec, filepath.Join(dst, "base.tar"))
	_, rec, err = runWith(t, file, f, dst)
	if err != nil || exists("base") || !exists("base.tar") {
		t.Fatalf("second file run: error = %v, base = %v, base.tar = %v", err,
			exists("base"), exists("base.tar"))
	}
	removed(rec, filepath.Join(dst, "base"))
}

func TestSource_Run_failedDirKeepsFile(t *testing.T) {
	f := setup(t, tarStream(t, without(fullCopy, "backup_label")))
	dst := t.TempDir()
	writeFile(t, filepath.Join(dst, "base.tar"), "old")
	_, rec, err := runWith(t, Config{Unpack: ptr(true)}, f, dst)
	if err == nil {
		t.Fatal("Source.Run() succeeded, want an error")
	}
	if data, readErr := os.ReadFile(filepath.Join(dst, "base.tar")); readErr != nil ||
		string(data) != "old" {
		t.Errorf("base.tar = %q, %v, want old", data, readErr)
	}
	if recs := rec.records(t, "source item removed"); len(recs) != 0 {
		t.Errorf("source item removed records = %v, want none", recs)
	}
}

func TestSource_Run_replace(t *testing.T) {
	dst := t.TempDir()
	first := tarStream(t, fullCopy)
	second := tarStream(t, replace(fullCopy, "global/pg_control",
		member{name: "global/pg_control", body: "other control"}))
	for _, stream := range [][]byte{first, second} {
		f := setup(t, stream)
		if _, _, err := runWith(t, Config{}, f, dst); err != nil {
			t.Fatalf("Source.Run() error = %v", err)
		}
		if data, err := os.ReadFile(filepath.Join(dst, "base.tar")); err != nil ||
			!bytes.Equal(data, stream) {
			t.Errorf("base.tar differs from the stream: %v", err)
		}
	}
}

// leftovers are the other form, its part and its previous artifact of a killed run.
type leftovers struct {
	other, part, old string
}

func TestSource_Run_otherFormLeftovers(t *testing.T) {
	tests := []struct {
		name   string
		unpack bool
		left   leftovers
		locked bool // the other form holds a directory without write permission
	}{
		{name: "file run after dir", left: leftovers{"base", "base.part", ".base.old"}},
		{name: "dir run after file", unpack: true,
			left: leftovers{"base.tar", "base.tar.part", ".base.tar.old"}},
		{name: "directory without write permission", locked: true,
			left: leftovers{"base", "base.part", ".base.old"}},
		{name: "file run after local",
			left: leftovers{"basebackup", "basebackup.part", ".basebackup.old"}},
		{name: "dir run after local", unpack: true,
			left: leftovers{"basebackup", "basebackup.part", ".basebackup.old"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.locked && os.Geteuid() == 0 {
				t.Skip("root ignores the permissions of directories")
			}
			f := setup(t, tarStream(t, fullCopy))
			dst := t.TempDir()
			for _, name := range []string{tt.left.other, tt.left.part, tt.left.old} {
				full := filepath.Join(dst, name)
				if strings.HasPrefix(tt.left.other, "base.tar") {
					writeFile(t, full, "left")
					continue
				}
				if err := os.MkdirAll(filepath.Join(full, "sub"), 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(full, "sub", "file"), "left")
				if tt.locked {
					sub := filepath.Join(full, "sub")
					t.Cleanup(func() { _ = os.Chmod(sub, 0o700) })
					if err := os.Chmod(sub, 0o555); err != nil {
						t.Fatal(err)
					}
				}
			}
			got, rec, err := runWith(t, Config{Unpack: ptr(tt.unpack)}, f, dst)
			if err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			if len(got.Warnings) != 0 {
				t.Errorf("Warnings = %v, want none", got.Warnings)
			}
			for _, name := range []string{tt.left.other, tt.left.part, tt.left.old} {
				if _, err := os.Lstat(filepath.Join(dst, name)); err == nil {
					t.Errorf("%s is still in dst", name)
				}
			}
			recs := rec.records(t, "source item removed")
			wantPath := filepath.Join(dst, tt.left.other)
			if len(recs) != 1 || recs[0]["item"] != "base" || recs[0]["path"] != wantPath {
				t.Errorf("source item removed records = %v, want one for %s", recs, wantPath)
			}
		})
	}
}

func TestSource_Run_readErrorStopsProgram(t *testing.T) {
	// The streams end where the reader rejects them, so the program has written all it
	// has when the reader fails and then waits silently.
	garbage := bytes.Repeat([]byte{0xff}, blockSize)
	unsafe := tarStream(t, []member{{name: "../escape", body: "x"}})[:blockSize]
	tests := []struct {
		name   string
		stream []byte
		unpack bool
		want   string
	}{
		{name: "garbage in file mode", stream: garbage, want: "invalid tar header"},
		{name: "garbage in dir mode", stream: garbage, unpack: true,
			want: "invalid tar header"},
		{name: "unsafe name in dir mode", stream: unsafe, unpack: true,
			want: "path has a .. element"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := setup(t, tt.stream)
			f.sleep = 60
			dst := t.TempDir()
			withPrior(t, dst, tt.unpack)
			start := time.Now()
			_, _, err := runWith(t, Config{Unpack: ptr(tt.unpack)}, f, dst)
			if elapsed := time.Since(start); elapsed > 20*time.Second {
				t.Errorf("Source.Run() took %v, want it to stop at once", elapsed)
			}
			checkFailure(t, err, tt.want, 0, dst, tt.unpack)
			for _, bad := range []string{"signal: killed", "context canceled"} {
				if err != nil && strings.Contains(err.Error(), bad) {
					t.Errorf("Source.Run() error = %q, want the cause of the read error", err)
				}
			}
		})
	}
}
