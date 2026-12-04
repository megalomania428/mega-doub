// cspell:ignore rsync askpass Kbd userknownhostsfile esac keydir duplicacy
// cspell:ignore identityfile identityagent

package files

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// stubVersion answers rsync --version in the stub programs of rsync.
const stubVersion = `if [ "$1" = --version ]; then
	echo 'rsync  version 0.0.0-stub  protocol version 32'
	exit 0
fi
`

// writeFile writes a file and its parent directories for a test tree.
func writeFile(t *testing.T, f script) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.path, []byte(f.body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// readFile returns the content of a file, empty when it does not exist.
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(data)
}

// exists reports whether path exists.
func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// recordTransport records the commands of Run, the output of the recorded command is
// kept out of the record.
type recordTransport struct {
	transport.Transport
	mu   sync.Mutex
	cmds []transport.Cmd
}

// Run records cmd without its writers and runs it.
func (r *recordTransport) Run(ctx context.Context, cmd transport.Cmd) error {
	rec := cmd
	rec.Stdin, rec.Stdout, rec.Stderr = nil, nil, nil
	r.mu.Lock()
	r.cmds = append(r.cmds, rec)
	r.mu.Unlock()
	return r.Transport.Run(ctx, cmd)
}

// runs returns the recorded commands.
func (r *recordTransport) runs() []transport.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.cmds)
}

func TestSource_Run_copy(t *testing.T) {
	requirePrograms(t, "rsync")
	root := t.TempDir()
	writeFile(t, script{path: filepath.Join(root, "src", "data", "a.txt"), body: "alpha\n"})
	writeFile(t, script{path: filepath.Join(root, "src", "data", "sub", "b.txt"),
		body: "bravo\n"})
	dst := filepath.Join(root, "copy", "t", "s")
	if err := os.MkdirAll(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "state")
	s := newSource(Config{SourceBase: config.SourceBase{Type: Type, ID: "s"},
		Paths: []string{filepath.Join(root, "src") + "/./data"}})
	type run struct {
		change          func()
		wantA           string
		wantB           bool
		wantFiles       int64
		wantBytes       int64
		wantTransferred float64
	}
	tests := []struct {
		name string
		run  run
	}{
		{name: "first", run: run{wantA: "alpha\n", wantB: true, wantFiles: 2, wantBytes: 12,
			wantTransferred: 2}},
		{
			name: "changed and deleted",
			run: run{change: func() {
				writeFile(t, script{path: filepath.Join(root, "src", "data", "a.txt"),
					body: "alpha two\n"})
				if err := os.Remove(filepath.Join(root, "src", "data", "sub",
					"b.txt")); err != nil {
					t.Fatal(err)
				}
			}, wantA: "alpha two\n", wantFiles: 1, wantBytes: 10, wantTransferred: 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.run.change != nil {
				tt.run.change()
			}
			rec := &logRecorder{}
			rt := &source.Runtime{Log: rec.logger(), Transport: transport.NewLocal(),
				Target: config.TargetSettings{Name: "t", Transport: "local"}, StateDir: state}
			got, err := s.Run(context.Background(), rt, dst)
			if err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			if a := readFile(t, filepath.Join(dst, "data", "a.txt")); a != tt.run.wantA {
				t.Errorf("a.txt = %q, want %q", a, tt.run.wantA)
			}
			if b := exists(t, filepath.Join(dst, "data", "sub", "b.txt")); b != tt.run.wantB {
				t.Errorf("b.txt exists = %v, want %v", b, tt.run.wantB)
			}
			want := &source.Report{Bytes: tt.run.wantBytes, Files: tt.run.wantFiles,
				Artifacts: []source.Artifact{{Path: dst, Kind: source.KindTree,
					Bytes: tt.run.wantBytes}}}
			got.Duration = 0
			if !reflect.DeepEqual(got, want) {
				t.Errorf("Source.Run() = %+v, want %+v", got, want)
			}
			if exists(t, filepath.Join(state, "rsync-partial", "t", "s")) {
				t.Error("the partial directory is left after a successful run")
			}
			versions := rec.records(t, "rsync version")
			if len(versions) != 1 || versions[0]["side"] != "local" ||
				!strings.HasPrefix(versions[0]["version"].(string), "rsync") {
				t.Errorf("rsync version records = %v", versions)
			}
			stats := rec.records(t, "rsync stats")
			if len(stats) != 1 || stats[0]["files"] != float64(tt.run.wantFiles) ||
				stats[0]["transferred_files"] != tt.run.wantTransferred ||
				stats[0]["bytes"] != float64(tt.run.wantBytes) {
				t.Errorf("rsync stats records = %v", stats)
			}
		})
	}
}

func TestSource_Run_exitCodes(t *testing.T) {
	requirePrograms(t, "sh", "find")
	type args struct {
		code      string
		exitCodes map[int]string
	}
	tests := []struct {
		name         string
		args         args
		wantCode     int
		wantNoStats  bool
		wantWarnings []string
	}{
		{name: "0 without statistics is an error", args: args{code: "0"}, wantNoStats: true},
		{name: "23 is an error", args: args{code: "23"}, wantCode: 23},
		{
			name: "24 is a warning",
			args: args{code: "24"},
			wantWarnings: []string{"rsync exit code 24: boom",
				"rsync printed no statistics"},
		},
		{name: "1 is an error", args: args{code: "1"}, wantCode: 1},
		{
			name:         "23 is ok by the map",
			args:         args{code: "23", exitCodes: map[int]string{23: "ok"}},
			wantWarnings: []string{"rsync printed no statistics"},
		},
		{
			name: "24 is a warning with a map without 24",
			args: args{code: "24", exitCodes: map[int]string{23: "ok"}},
			wantWarnings: []string{"rsync exit code 24: boom",
				"rsync printed no statistics"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			out := filepath.Join(root, "partial-at-run")
			stub := script{path: filepath.Join(root, "rsync"), body: stubVersion +
				`for a; do case $a in --partial-dir=*) d=${a#--partial-dir=};; esac; done
find "$d" -prune -perm 700 > ` + transport.Quote(out) + `
echo boom >&2
exit ` + tt.args.code + "\n"}.write(t)
			state := filepath.Join(root, "state")
			s := newSource(Config{SourceBase: config.SourceBase{Type: Type, ID: "s"},
				Paths: []string{"/etc"}, Rsync: ptr(stub), ExitCodes: tt.args.exitCodes})
			rec := &logRecorder{}
			rt := &source.Runtime{Log: rec.logger(), Transport: transport.NewLocal(),
				Target: config.TargetSettings{Name: "t", Transport: "local"}, StateDir: state}
			got, err := s.Run(context.Background(), rt, filepath.Join(root, "dst"))
			if readFile(t, out) == "" {
				t.Error("the partial directory is not 0700 during the run")
			}
			partial := exists(t, filepath.Join(state, "rsync-partial", "t", "s"))
			if tt.wantNoStats {
				if !errors.Is(err, errNoStats) {
					t.Fatalf("Source.Run() error = %v, want errNoStats", err)
				}
				if !partial {
					t.Error("the partial directory is removed after a failed run")
				}
				return
			}
			if tt.wantCode != 0 {
				var exitErr *transport.ExitError
				if !errors.As(err, &exitErr) || exitErr.Code != tt.wantCode {
					t.Fatalf("Source.Run() error = %v, want exit code %d", err, tt.wantCode)
				}
				if !partial {
					t.Error("the partial directory is removed after a failed run")
				}
				return
			}
			if err != nil {
				t.Fatalf("Source.Run() error = %v", err)
			}
			if !reflect.DeepEqual(got.Warnings, tt.wantWarnings) {
				t.Errorf("Report.Warnings = %q, want %q", got.Warnings, tt.wantWarnings)
			}
			if partial {
				t.Error("the partial directory is left after a successful run")
			}
			versions := rec.records(t, "rsync version")
			if len(versions) != 1 ||
				versions[0]["version"] != "rsync  version 0.0.0-stub  protocol version 32" {
				t.Errorf("rsync version records = %v", versions)
			}
		})
	}
}

func TestSource_Run_cancel(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	root := t.TempDir()
	started := filepath.Join(root, "started")
	stub := script{path: filepath.Join(root, "rsync"), body: stubVersion +
		`trap 'exit 20' TERM
: > ` + transport.Quote(started) + `
sleep 30 &
wait
`}.write(t)
	state := filepath.Join(root, "state")
	s := newSource(Config{SourceBase: config.SourceBase{Type: Type, ID: "s"},
		Paths: []string{"/etc"}, Rsync: ptr(stub), ExitCodes: map[int]string{20: "ok"}})
	rt := &source.Runtime{Transport: transport.NewLocal(),
		Target: config.TargetSettings{Name: "t", Transport: "local"}, StateDir: state}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		defer cancel()
		for range 500 {
			if _, err := os.Stat(started); err == nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	_, err := s.Run(ctx, rt, filepath.Join(root, "dst"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Source.Run() error = %v, want context.Canceled", err)
	}
	var exitErr *transport.ExitError
	if errors.As(err, &exitErr) {
		t.Errorf("Source.Run() error has exit code %d after the cancellation", exitErr.Code)
	}
	if !exists(t, filepath.Join(state, "rsync-partial", "t", "s")) {
		t.Error("the partial directory is removed after a cancelled run")
	}
}

func TestSource_Run_ssh(t *testing.T) {
	requirePrograms(t, "sh", "find", "rsync", "ssh")
	realSSH, err := exec.LookPath("ssh")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	out := filepath.Join(root, "out")
	state := filepath.Join(root, "state 100%")
	knownHosts := filepath.Join(root, `kh it's "q" 50%`, "known_hosts")
	for _, dir := range []string{bin, out} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script{path: filepath.Join(bin, "ssh"), body: "out=" + transport.Quote(out) +
		"\nstate=" + transport.Quote(state) + `
printf '%s\n' "$@" > "$out/argv"
if [ -n "$SSH_ASKPASS" ]; then
	"$SSH_ASKPASS" 'Enter passphrase' > "$out/askpass"
fi
printf '%s\n' "$SSH_ASKPASS_REQUIRE" > "$out/require"
find "$state" -name key -perm 600 -exec cp {} "$out/key" \;
find "$state" -name 'files-*' -type d -perm 700 > "$out/keydir"
exit 255
`}.write(t)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	realRsync, err := exec.LookPath("rsync")
	if err != nil {
		t.Fatal(err)
	}
	s := newSource(Config{SourceBase: config.SourceBase{Type: Type, ID: "etc"},
		Paths: []string{"/etc/./my dir", "/var/www/"}, RsyncPath: ptr(realRsync)})
	rec := &logRecorder{}
	control := &recordTransport{Transport: transport.NewLocal()}
	rt := &source.Runtime{Log: rec.logger(), Transport: control,
		Secrets: secret.New(secret.VaultOptions{}), StateDir: state,
		Target: config.TargetSettings{Name: "web", Transport: "ssh", Host: "2001:db8::1",
			Port: 2222, User: "bob", Auth: []string{"key"}, Sudo: true,
			Key: "plain:fake-key-content", KeyPassphrase: "plain:pass phrase $x 'q'",
			KnownHosts: knownHosts, ConnectTimeout: config.Duration(1500 * time.Millisecond)}}
	if _, err := s.Run(context.Background(), rt, filepath.Join(root, "dst")); err == nil {
		t.Fatal("Source.Run() error = nil, want the error of the stub ssh")
	}
	argv := readFile(t, filepath.Join(out, "argv"))
	lines := strings.Split(strings.TrimSuffix(argv, "\n"), "\n")
	khValue := `UserKnownHostsFile="` + root + `/kh it's \"q\" 50%%/known_hosts"`
	want := []string{"-F", "/dev/null", "-o", "PreferredAuthentications=publickey",
		"-o", "PasswordAuthentication=no", "-o", "KbdInteractiveAuthentication=no",
		"-o", "StrictHostKeyChecking=yes", "-o", khValue,
		"-o", "GlobalKnownHostsFile=/dev/null", "-o", "ConnectTimeout=2",
		"-o", "ServerAliveInterval=30", "-o", "IdentityAgent=none", "-o", "",
		"-o", "IdentitiesOnly=yes", "-p", "2222", "-l", "bob", "2001:db8::1",
		"sudo -n " + transport.Quote(realRsync)}
	if len(lines) < len(want) {
		t.Fatalf("argv of ssh = %q, want it to start with %q", lines, want)
	}
	identity := lines[21]
	lines[21] = ""
	if !reflect.DeepEqual(lines[:len(want)], want) {
		t.Errorf("argv of ssh = %q, want it to start with %q", lines, want)
	}
	keyPrefix := `IdentityFile="` + root + `/state 100%%/files-`
	if !strings.HasPrefix(identity, keyPrefix) || !strings.HasSuffix(identity, `/key"`) {
		t.Errorf("IdentityFile option = %q, want %q…/key\"", identity, keyPrefix)
	}
	if strings.Contains(argv, "fake-key-content") || strings.Contains(argv, "pass phrase") {
		t.Errorf("argv of ssh has a secret: %q", argv)
	}
	if got := readFile(t, filepath.Join(out, "askpass")); got != "pass phrase $x 'q'\n" {
		t.Errorf("askpass printed %q", got)
	}
	if got := readFile(t, filepath.Join(out, "require")); got != "force\n" {
		t.Errorf("SSH_ASKPASS_REQUIRE = %q, want force", got)
	}
	if got := readFile(t, filepath.Join(out, "key")); got != "fake-key-content\n" {
		t.Errorf("key file during the run = %q, want the key of the resolver", got)
	}
	if readFile(t, filepath.Join(out, "keydir")) == "" {
		t.Error("the key directory is not 0700 during the run")
	}
	if left, err := filepath.Glob(filepath.Join(state, "files-*")); err != nil ||
		len(left) != 0 {
		t.Errorf("key directories after the run = %q, %v", left, err)
	}
	if !exists(t, filepath.Join(state, "rsync-partial", "web", "etc")) {
		t.Error("the partial directory is removed after a failed run")
	}
	versions := rec.records(t, "rsync version")
	if len(versions) != 2 || versions[0]["side"] != "local" ||
		versions[1]["side"] != "remote" {
		t.Errorf("rsync version records = %v", versions)
	}
	// Only the version of the remote side goes through the transport of the target, as
	// a service command, without sudo; the local version and the copy run locally.
	wantControl := []transport.Cmd{{Path: realRsync, Args: []string{"--version"},
		Control: true}}
	if got := control.runs(); !reflect.DeepEqual(got, wantControl) {
		t.Errorf("commands through the transport of the target = %+v, want %+v", got,
			wantControl)
	}
	// OpenSSH reads the value as a line of ssh_config: %% is one percent sign.
	g, err := exec.Command(realSSH, "-G", "-F", "/dev/null", "-o", khValue,
		"127.0.0.1").Output()
	if err != nil {
		t.Fatalf("ssh -G: %v", err)
	}
	if !strings.Contains(string(g), "\nuserknownhostsfile "+knownHosts+"\n") {
		t.Errorf("ssh -G does not show the known_hosts path %q:\n%s", knownHosts, g)
	}
}

// entries returns the sorted paths below dir relative to it.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != dir {
			rel, relErr := filepath.Rel(dir, path)
			out = append(out, rel)
			return relErr
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSource_Run_excludes(t *testing.T) {
	requirePrograms(t, "rsync")
	// state and copy are the names of the directories inside the source directory.
	type args struct {
		path  func(src string) string
		state string
		copy  string
		// args are the options of rsync, nil for the default.
		args []string
	}
	plain := func(src string) string { return src }
	tests := []struct {
		name string
		args args
		// root is the directory in the copy that holds the data of the source.
		root func(src, dst string) string
	}{
		{
			name: "absolute path",
			args: args{path: plain, state: "state", copy: "copy"},
			root: func(src, dst string) string { return filepath.Join(dst, src) },
		},
		{
			name: "cut before the source",
			args: args{path: func(src string) string {
				return filepath.Dir(src) + "/./" + filepath.Base(src)
			}, state: "state", copy: "copy"},
			root: func(src, dst string) string {
				return filepath.Join(dst, filepath.Base(src))
			},
		},
		{
			name: "cut after the source",
			args: args{path: func(src string) string { return src + "/./" },
				state: "state", copy: "copy"},
			root: func(_, dst string) string { return dst },
		},
		{
			name: "brackets in the name of the state directory",
			args: args{path: func(src string) string { return src + "/./" },
				state: "st[a]te", copy: "co*py"},
			root: func(_, dst string) string { return dst },
		},
		{
			name: "brackets and a cut before the source",
			args: args{path: func(src string) string {
				return filepath.Dir(src) + "/./" + filepath.Base(src)
			}, state: "[st]ate?", copy: "copy"},
			root: func(src, dst string) string {
				return filepath.Join(dst, filepath.Base(src))
			},
		},
		{
			name: "include of everything in the args",
			args: args{path: plain, state: "state", copy: "copy",
				args: []string{"-aHAX", "--delete", "--include=/***"}},
			root: func(src, dst string) string { return filepath.Join(dst, src) },
		},
		{
			name: "include of everything in the args with a cut after the source",
			args: args{path: func(src string) string { return src + "/./" },
				state: "state", copy: "copy",
				args: []string{"-aHAX", "--delete", "--include=/***"}},
			root: func(_, dst string) string { return dst },
		},
		{
			name: "include of any name in the args with a cut before the source",
			args: args{path: func(src string) string {
				return filepath.Dir(src) + "/./" + filepath.Base(src)
			}, state: "state", copy: "copy",
				args: []string{"-aHAX", "--delete", "--include=*"}},
			root: func(src, dst string) string {
				return filepath.Join(dst, filepath.Base(src))
			},
		},
		{
			name: "include of the directories before and after a filter",
			args: args{path: plain, state: "state", copy: "copy",
				args: []string{"-aHAX", "--delete", "--include=state/", "--include=copy/",
					"--filter=- *.tmp", "--include=/***"}},
			root: func(src, dst string) string { return filepath.Join(dst, src) },
		},
		{
			name: "include of the directories",
			args: args{path: func(src string) string { return src + "/./" },
				state: "state", copy: "copy",
				args: []string{"-aHAX", "--include=state/", "--include=copy/"}},
			root: func(_, dst string) string { return dst },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := t.TempDir()
			src := filepath.Join(base, "src")
			state := filepath.Join(src, tt.args.state)
			dst := filepath.Join(src, tt.args.copy)
			writeFile(t, script{path: filepath.Join(src, "data", "a.txt"), body: "alpha\n"})
			writeFile(t, script{path: filepath.Join(src, "data", "sub", "b.txt"),
				body: "bravo\n"})
			// The files that the target puts into the state directory during a run.
			for _, name := range []string{"lock", "duplicacy/cache", "files-1/key"} {
				writeFile(t, script{path: filepath.Join(state, name), body: "secret\n"})
			}
			if err := os.MkdirAll(dst, 0o700); err != nil {
				t.Fatal(err)
			}
			s := newSource(Config{SourceBase: config.SourceBase{Type: Type, ID: "s"},
				Paths: []string{tt.args.path(src)}, Args: tt.args.args})
			for run := 1; run <= 2; run++ {
				rt := &source.Runtime{Transport: transport.NewLocal(), StateDir: state,
					Target: config.TargetSettings{Name: "t", Transport: "local"}}
				if _, err := s.Run(context.Background(), rt, dst); err != nil {
					t.Fatalf("Source.Run() #%d error = %v", run, err)
				}
				// The directory of the source holds its data only: the state directory
				// and the copy are not there, not even as empty directories.
				root := tt.root(src, dst)
				want := []string{"data", "data/a.txt", "data/sub", "data/sub/b.txt"}
				if got := entries(t, root); !reflect.DeepEqual(got, want) {
					t.Errorf("run %d: copy has %q, want %q", run, got, want)
				}
				if a := readFile(t, filepath.Join(root, "data", "a.txt")); a != "alpha\n" {
					t.Errorf("run %d: a.txt = %q, want alpha", run, a)
				}
			}
		})
	}
	// The rules that clear the filters would remove the exclusions of mega-doub, the
	// configuration with them does not pass the validation.
	for _, args := range [][]string{{"-aHAX", "--delete", "--filter=!"},
		{"-aHAX", "--delete", "-f!"}, {"-aHAX", "--delete", "--filter=clear"},
		{"--include=state/", "--include=copy/", "--filter", "!"}} {
		c := Config{SourceBase: config.SourceBase{Type: Type, ID: "s"},
			Paths: []string{"/etc"}, Args: args}
		t.Run("rejected "+strings.Join(args, " "), func(t *testing.T) {
			if got := c.Validate(); len(got) != 1 || !strings.HasPrefix(got[0].Path, "args[") ||
				!strings.Contains(got[0].Message, "clears the exclusions") {
				t.Errorf("Config.Validate() = %v, want one problem of the clearing rule", got)
			}
		})
	}
}

// tree is a directory tree for a test: the directories and files below its root, then
// the links (a link and its target), where $B in a path is the root and $BB is the root
// without the leading slash.
type tree struct {
	dirs, files []string
	links       [][2]string
}

// build creates the tree below base and returns the replacer of the placeholders.
func (tr tree) build(t *testing.T, base string) *strings.Replacer {
	t.Helper()
	subst := strings.NewReplacer("$BB", strings.TrimPrefix(base, "/"), "$B", base)
	for _, d := range tr.dirs {
		if err := os.MkdirAll(filepath.Join(base, subst.Replace(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range tr.files {
		writeFile(t, script{path: filepath.Join(base, subst.Replace(f)), body: "x\n"})
	}
	for _, l := range tr.links {
		link := filepath.Join(base, subst.Replace(l[0]))
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(l[1], link); err != nil {
			t.Fatal(err)
		}
	}
	return subst
}

func TestSource_Run_excludesLinks(t *testing.T) {
	requirePrograms(t, "rsync")
	type args struct {
		tree  tree
		paths []string
		state string
		dst   string
	}
	// The files of the state directory that the target puts there during a run.
	stateFiles := func(dir string) []string {
		return []string{dir + "/lock", dir + "/duplicacy/cache", dir + "/files-1/key"}
	}
	tests := []struct {
		name string
		args args
		// root is the directory in the copy that holds the data of the source.
		root string
		want []string
	}{
		{
			name: "link to the state directory",
			args: args{tree: tree{files: append(stateFiles("src/backup-state"),
				"src/data/a.txt"), links: [][2]string{{"src/state", "backup-state"}}},
				paths: []string{"$B/src/./"}, state: "$B/src/state", dst: "$B/c"},
			want: []string{"data", "data/a.txt", "state"},
		},
		{
			name: "link to the state directory, path without a cut",
			args: args{tree: tree{files: append(stateFiles("src/backup-state"),
				"src/data/a.txt"), links: [][2]string{{"src/state", "backup-state"}}},
				paths: []string{"$B/src"}, state: "$B/src/state", dst: "$B/c"},
			root: "$BB/src", want: []string{"data", "data/a.txt", "state"},
		},
		{
			name: "link to the copy",
			args: args{tree: tree{dirs: []string{"src/real-copy"},
				files: []string{"src/data/a.txt"},
				links: [][2]string{{"src/copy", "real-copy"}}},
				paths: []string{"$B/src/./"}, state: "$B/s", dst: "$B/src/copy"},
			want: []string{"copy", "data", "data/a.txt"},
		},
		{
			name: "link in a parent component of the state directory",
			args: args{tree: tree{files: append(stateFiles("data/lib/state"),
				"data/lib/x.txt", "data/other/b.txt"),
				links: [][2]string{{"var/lib", "../data/lib"}}},
				paths: []string{"$B/data/./"}, state: "$B/var/lib/state", dst: "$B/c"},
			want: []string{"lib", "lib/x.txt", "other", "other/b.txt"},
		},
		{
			name: "link in a parent component of the state directory, path without a cut",
			args: args{tree: tree{files: append(stateFiles("data/lib/state"),
				"data/lib/x.txt", "data/other/b.txt"),
				links: [][2]string{{"var/lib", "../data/lib"}}},
				paths: []string{"$B/data"}, state: "$B/var/lib/state", dst: "$B/c"},
			root: "$BB/data",
			want: []string{"lib", "lib/x.txt", "other", "other/b.txt"},
		},
		{
			name: "link in a parent component of the state directory, cut before",
			args: args{tree: tree{files: append(stateFiles("data/lib/state"),
				"data/lib/x.txt"), links: [][2]string{{"var/lib", "../data/lib"}}},
				paths: []string{"$B/./data"}, state: "$B/var/lib/state", dst: "$B/c"},
			root: "data", want: []string{"lib", "lib/x.txt"},
		},
		{
			name: "link in a parent component of the path",
			args: args{tree: tree{files: append(stateFiles("real/sub/state"),
				"real/sub/data/a.txt"), links: [][2]string{{"link", "real"}}},
				paths: []string{"$B/link/sub"}, state: "$B/real/sub/state", dst: "$B/c"},
			root: "$BB/link/sub", want: []string{"data", "data/a.txt"},
		},
		{
			name: "link in a parent component of the path, cut before the source",
			args: args{tree: tree{files: append(stateFiles("real/sub/state"),
				"real/sub/data/a.txt"), links: [][2]string{{"link", "real"}}},
				paths: []string{"$B/link/./sub"}, state: "$B/real/sub/state",
				dst: "$B/c"},
			root: "sub", want: []string{"data", "data/a.txt"},
		},
		{
			name: "link in a parent component of the path, cut after the source",
			args: args{tree: tree{files: append(stateFiles("real/sub/state"),
				"real/sub/data/a.txt"), links: [][2]string{{"link", "real"}}},
				paths: []string{"$B/link/sub/./"}, state: "$B/real/sub/state",
				dst: "$B/c"},
			want: []string{"data", "data/a.txt"},
		},
		{
			name: "link in a parent component of the copy",
			args: args{tree: tree{dirs: []string{"src/t"},
				files: []string{"src/data/a.txt"}, links: [][2]string{{"copy", "src"}}},
				paths: []string{"$B/src/./"}, state: "$B/s", dst: "$B/copy/t/s"},
			want: []string{"data", "data/a.txt", "t"},
		},
		{
			name: "second path has no directory of the same name",
			args: args{tree: tree{files: append(stateFiles("a/state"), "a/d.txt",
				"b/e.txt")}, paths: []string{"$B/a/./", "$B/b/./"}, state: "$B/a/state",
				dst: "$B/c"},
			want: []string{"d.txt", "e.txt"},
		},
		{
			name: "two paths lead to the same state directory",
			args: args{tree: tree{files: append(stateFiles("a/state"), "a/d.txt"),
				links: [][2]string{{"c", "a"}}}, paths: []string{"$B/a/./", "$B/c/./"},
				state: "$B/a/state", dst: "$B/o"},
			want: []string{"d.txt"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			subst := tt.args.tree.build(t, base)
			state, dst := subst.Replace(tt.args.state), subst.Replace(tt.args.dst)
			if err := os.MkdirAll(dst, 0o700); err != nil {
				t.Fatal(err)
			}
			var paths []string
			for _, p := range tt.args.paths {
				paths = append(paths, subst.Replace(p))
			}
			s := newSource(Config{SourceBase: config.SourceBase{Type: Type, ID: "s"},
				Paths: paths})
			realDst, err := filepath.EvalSymlinks(dst)
			if err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(realDst, subst.Replace(tt.root))
			for run := 1; run <= 2; run++ {
				rt := &source.Runtime{Transport: transport.NewLocal(), StateDir: state,
					Target: config.TargetSettings{Name: "t", Transport: "local"}}
				if _, err := s.Run(context.Background(), rt, dst); err != nil {
					t.Fatalf("Source.Run() #%d error = %v", run, err)
				}
				if got := entries(t, root); !reflect.DeepEqual(got, tt.want) {
					t.Errorf("run %d: copy has %q, want %q", run, got, tt.want)
				}
			}
		})
	}
}

func TestSource_Run_pathInsideDirectory(t *testing.T) {
	requirePrograms(t, "sh")
	// The fields are paths below the temporary directory of the test.
	type args struct {
		path string
		// more are the other paths of the source.
		more []string
		tree tree
		// denied are the directories, with $B, that the process may not search.
		denied []string
	}
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{
			name:    "the state directory",
			args:    args{path: "state/main"},
			wantErr: "state directory",
		},
		{
			name:    "inside the state directory with a cut",
			args:    args{path: "state/./main/duplicacy"},
			wantErr: "state directory",
		},
		{
			name:    "the copy",
			args:    args{path: "copy/t/s/"},
			wantErr: "copy of the source",
		},
		{
			name:    "inside the copy",
			args:    args{path: "copy/t/s/x"},
			wantErr: "copy of the source",
		},
		{
			name: "inside the state directory through a link",
			args: args{path: "$B/alias/x", tree: tree{dirs: []string{"state/main/x"},
				links: [][2]string{{"alias", "state/main"}}}},
			wantErr: "state directory",
		},
		{
			name: "the state directory through a link in a parent component",
			args: args{path: "$B/up/main", tree: tree{dirs: []string{"state/main"},
				links: [][2]string{{"up", "state"}}}},
			wantErr: "state directory",
		},
		{
			name: "the copy through a link",
			args: args{path: "$B/via/s", tree: tree{dirs: []string{"copy/t/s"},
				links: [][2]string{{"via", "copy/t"}}}},
			wantErr: "copy of the source",
		},
		{
			name: "same name of the state directory under a cut of another path",
			args: args{path: "$B/state/./", more: []string{"$B/other/./"},
				tree: tree{dirs: []string{"state/main", "other/main"}}},
			wantErr: "state directory",
		},
		{
			name: "same name of the copy under a cut of another path",
			args: args{path: "$B/copy/t/./", more: []string{"$B/other/./"},
				tree: tree{dirs: []string{"copy/t/s", "other/s"}}},
			wantErr: "copy of the source",
		},
		{
			name: "a link to a directory with data under the name of the state directory",
			args: args{path: "$B/state/./", more: []string{"$B/other/./"},
				tree: tree{dirs: []string{"state/main", "ext"},
					links: [][2]string{{"other/main", "../ext"}}}},
			wantErr: "state directory",
		},
		{
			name: "a link with a missing target under the name of the state directory",
			args: args{path: "$B/state/./", more: []string{"$B/other/./"},
				tree: tree{dirs: []string{"state/main"},
					links: [][2]string{{"other/main", "nowhere"}}}},
			wantErr: "state directory",
		},
		{
			name: "a file under the name of the state directory",
			args: args{path: "$B/state/./", more: []string{"$B/other/./"},
				tree: tree{dirs: []string{"state/main", "other"},
					files: []string{"other/main"}}},
			wantErr: "state directory",
		},
		{
			name: "a link to a directory with data under the name of the copy",
			args: args{path: "$B/copy/t/./", more: []string{"$B/other/./"},
				tree: tree{dirs: []string{"copy/t/s", "ext"},
					links: [][2]string{{"other/s", "../ext"}}}},
			wantErr: "copy of the source",
		},
		{
			name: "a link with a missing target under the name of the copy",
			args: args{path: "$B/copy/t/./", more: []string{"$B/other/./"},
				tree: tree{dirs: []string{"copy/t/s"},
					links: [][2]string{{"other/s", "nowhere"}}}},
			wantErr: "copy of the source",
		},
		{
			name: "a file under the name of the copy",
			args: args{path: "$B/copy/t/./", more: []string{"$B/other/./"},
				tree: tree{dirs: []string{"copy/t/s", "other"},
					files: []string{"other/s"}}},
			wantErr: "copy of the source",
		},
		{
			name: "the same name under a cut of a path that the process cannot search",
			args: args{path: "$B/state/./", more: []string{"$B/other/./"},
				tree:   tree{dirs: []string{"state/main", "other"}},
				denied: []string{"$B/other"}},
			wantErr: "cannot check whether the exclusion of the state directory",
		},
		{
			name: "the same name under a cut of a path that the process cannot read",
			args: args{path: "$B/copy/t/./", more: []string{"$B/other/./"},
				tree:   tree{dirs: []string{"copy/t/s", "other/x"}},
				denied: []string{"$B/other"}},
			wantErr: "cannot check whether the exclusion of the copy of the source",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			subst := tt.args.tree.build(t, root)
			if len(tt.args.denied) > 0 && os.Geteuid() == 0 {
				t.Skip("the permissions do not apply to root")
			}
			for _, d := range tt.args.denied {
				dir := subst.Replace(d)
				if err := os.Chmod(dir, 0); err != nil {
					t.Fatal(err)
				}
				// Runs before the removal of the temporary directory.
				t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
			}
			marker := filepath.Join(root, "called")
			stub := script{path: filepath.Join(root, "rsync"),
				body: stubVersion + ": > " + transport.Quote(marker) + "\nexit 0\n"}.write(t)
			path := root + "/" + tt.args.path
			if strings.HasPrefix(tt.args.path, "$B") {
				path = subst.Replace(tt.args.path)
			}
			paths := []string{path}
			for _, m := range tt.args.more {
				paths = append(paths, subst.Replace(m))
			}
			s := newSource(Config{SourceBase: config.SourceBase{Type: Type, ID: "s"},
				Paths: paths, Rsync: ptr(stub)})
			rt := &source.Runtime{Transport: transport.NewLocal(),
				Target:   config.TargetSettings{Name: "t", Transport: "local"},
				StateDir: filepath.Join(root, "state", "main")}
			_, err = s.Run(context.Background(), rt, filepath.Join(root, "copy", "t", "s"))
			for _, p := range paths {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) ||
					!strings.Contains(err.Error(), strconv.Quote(p)) {
					t.Fatalf("Source.Run() error = %v, want %q and the path %q", err,
						tt.wantErr, p)
				}
			}
			if exists(t, marker) {
				t.Error("rsync is started")
			}
		})
	}
}

func TestSource_Run_sshIdentity(t *testing.T) {
	requirePrograms(t, "sh", "rsync", "ssh")
	realSSH, err := exec.LookPath("ssh")
	if err != nil {
		t.Fatal(err)
	}
	type args struct {
		auth []string
		key  string
	}
	tests := []struct {
		name string
		args args
		// wantIdentity is the only identityfile of ssh -G, a prefix for a key file.
		wantIdentity string
		wantKeyFile  bool
		wantAgent    bool
	}{
		{name: "agent", args: args{auth: []string{"agent"}}, wantIdentity: "none",
			wantAgent: true},
		{name: "agent without a key in the target", args: args{auth: []string{"agent"},
			key: "plain:unused"}, wantIdentity: "none", wantAgent: true},
		{name: "key", args: args{auth: []string{"key"}, key: "plain:k"}, wantKeyFile: true},
		{name: "key without the value", args: args{auth: []string{"key"}},
			wantIdentity: "none"},
		{name: "agent and key", args: args{auth: []string{"agent", "key"}, key: "plain:k"},
			wantKeyFile: true, wantAgent: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			bin := filepath.Join(root, "bin")
			out := filepath.Join(root, "argv")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			script{path: filepath.Join(bin, "ssh"), body: "printf '%s\\n' \"$@\" > " +
				transport.Quote(out) + "\nexit 255\n"}.write(t)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			state := filepath.Join(root, "state")
			s := newSource(Config{SourceBase: config.SourceBase{Type: Type, ID: "s"},
				Paths: []string{"/etc"}})
			rt := &source.Runtime{Transport: transport.NewLocal(),
				Secrets:  secret.New(secret.VaultOptions{}),
				StateDir: state,
				Target: config.TargetSettings{Name: "t", Transport: "ssh", Host: "127.0.0.1",
					Port: 22, User: "bob", Auth: tt.args.auth, Key: secret.Ref(tt.args.key),
					KnownHosts:     filepath.Join(root, "known_hosts"),
					ConnectTimeout: config.Duration(time.Second)}}
			if _, err := s.Run(context.Background(), rt, filepath.Join(root, "dst")); err == nil {
				t.Fatal("Source.Run() error = nil, want the error of the stub ssh")
			}
			lines := strings.Split(strings.TrimSuffix(readFile(t, out), "\n"), "\n")
			user := slices.Index(lines, "-l")
			if user < 0 || user+2 >= len(lines) {
				t.Fatalf("argv of ssh = %q, want the options and the host", lines)
			}
			opts := append(slices.Clone(lines[:user+2]), "-G", "-F", "/dev/null")
			g, err := exec.Command(realSSH, append(opts, lines[user+2])...).Output()
			if err != nil {
				t.Fatalf("ssh -G %q: %v", opts, err)
			}
			var identities []string
			agentOff := false
			for _, line := range strings.Split(string(g), "\n") {
				if rest, ok := strings.CutPrefix(line, "identityfile "); ok {
					identities = append(identities, rest)
				}
				agentOff = agentOff || line == "identityagent none"
			}
			if agentOff == tt.wantAgent {
				t.Errorf("IdentityAgent=none is set = %v, the agent is wanted = %v",
					agentOff, tt.wantAgent)
			}
			if len(identities) != 1 {
				t.Fatalf("identityfile lines = %q, want one\n%s", identities, g)
			}
			if tt.wantKeyFile {
				if !strings.HasPrefix(identities[0], filepath.Join(state, "files-")) ||
					!strings.HasSuffix(identities[0], "/key") {
					t.Errorf("identityfile = %q, want the key file in %q", identities[0],
						state)
				}
			} else if identities[0] != tt.wantIdentity {
				t.Errorf("identityfile = %q, want %q", identities[0], tt.wantIdentity)
			}
		})
	}
}

func Test_job_prepareKey(t *testing.T) {
	requirePrograms(t, "sh")
	type args struct {
		key        string
		passphrase string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "line feeds", args: args{key: "a\nb\n"}, want: "a\nb\n"},
		{name: "no final line feed", args: args{key: "a\nb"}, want: "a\nb\n"},
		{name: "crlf", args: args{key: "a\r\nb\r\n"}, want: "a\nb\n"},
		{name: "crlf without the final one", args: args{key: "a\r\nb"}, want: "a\nb\n"},
		{name: "mixed", args: args{key: "a\nb\r\nc\r\n\r\n"}, want: "a\nb\nc\n\n"},
		{name: "lone carriage return is kept", args: args{key: "a\rb\n"},
			want: "a\rb\n"},
		{name: "crlf with a passphrase", args: args{key: "a\r\nb\r\n", passphrase: "p"},
			want: "a\nb\n"},
		{name: "crlf with the last line feed cut", args: args{key: "a\r\nb\r"},
			want: "a\nb\n"},
		{name: "lf with a carriage return at the end", args: args{key: "a\nb\r"},
			want: "a\nb\n"},
		{name: "crlf with the last line feed cut and a passphrase",
			args: args{key: "a\r\nb\r", passphrase: "p"}, want: "a\nb\n"},
		{name: "lf with a carriage return at the end and a passphrase",
			args: args{key: "a\nb\r", passphrase: "p"}, want: "a\nb\n"},
		{name: "only the last carriage return goes", args: args{key: "a\rb\r"},
			want: "a\rb\n"},
		{name: "carriage return after the last crlf", args: args{key: "a\r\n\r"},
			want: "a\n"},
		{name: "carriage return only", args: args{key: "\r"}, want: "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := t.TempDir()
			j := &job{
				src: newSource(Config{Paths: []string{"/etc"}}),
				rt: &source.Runtime{StateDir: state, Secrets: secret.New(secret.VaultOptions{}),
					Target: config.TargetSettings{Name: "t", Transport: "ssh", Auth: []string{"key"},
						Key: secret.Ref("plain:" + tt.args.key)}},
				ssh: true,
			}
			if tt.args.passphrase != "" {
				j.rt.Target.KeyPassphrase = secret.Ref("plain:" + tt.args.passphrase)
			}
			if err := j.prepareKey(context.Background()); err != nil {
				t.Fatalf("job.prepareKey() error = %v", err)
			}
			defer j.cleanup()
			if got := readFile(t, j.keyFile); got != tt.want {
				t.Errorf("key file = %q, want %q", got, tt.want)
			}
		})
	}
}
