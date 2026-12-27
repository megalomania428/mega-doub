// cspell:ignore backuped esac ibdata mariadb mysqlconn nolint rsync stdout xtrabackup

package xtrabackup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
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

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Values of the runtime of the tests of target_dir, which name the temporary directory.
const (
	targetInstance = "main"
	targetRunID    = "20261227T101500Z-89abcdef"
)

// Contents of the files of the copy of the fake program of target_dir.
const (
	targetData     = "data\n"
	targetBackuped = "backup_type = full-backuped\n"
	targetPrepared = "backup_type = full-prepared\n"
)

// targetSteps is the behavior of the fake program of target_dir. Each call writes its
// arguments ended with NUL to work/<step>.args and touches work/<step>.started; --backup
// then writes ibdata1 and xtrabackup_checkpoints into the directory of --target-dir and
// runs backupTail, --prepare writes the prepared checkpoints. The step prints its stderr
// and exits with its code.
type targetSteps struct {
	backupStderr  string
	backupTail    string
	backupCode    int
	prepareStderr string
	prepareCode   int
}

// newSteps returns the steps of a complete copy and preparation of the fake f.
func newSteps(f *fake) targetSteps {
	return targetSteps{backupStderr: f.stderr, prepareStderr: f.stderr}
}

// writeTarget replaces the program of f, which f.write wrote, with the fake program of
// target_dir of the steps p.
func writeTarget(t *testing.T, f *fake, p targetSteps) {
	t.Helper()
	w := transport.Quote(f.work)
	program := "for a in \"$@\"; do\n\tcase $a in\n\t--version) printf '%s\\n' " +
		transport.Quote(f.version) + " >&2; exit 0 ;;\n\tesac\ndone\n" +
		"step=; d=\nfor a in \"$@\"; do\n\tcase $a in\n\t--backup) step=backup ;;\n" +
		"\t--prepare) step=prepare ;;\n\t--target-dir=*) d=${a#--target-dir=} ;;\n" +
		"\tesac\ndone\n" +
		"printf '%s\\0' \"$@\" > " + w + "/$step.args\n: > " + w + "/$step.started\n" +
		"if [ \"$step\" = backup ]; then\n" +
		"\tprintf '%s' " + transport.Quote(targetData) + " > \"$d/ibdata1\"\n" +
		"\tprintf '%s' " + transport.Quote(targetBackuped) +
		" > \"$d/xtrabackup_checkpoints\"\n" + p.backupTail + "\n" +
		"\tprintf '%s' " + transport.Quote(p.backupStderr) + " >&2\n" +
		"\texit " + strconv.Itoa(p.backupCode) + "\nfi\n" +
		"printf '%s' " + transport.Quote(targetPrepared) +
		" > \"$d/xtrabackup_checkpoints\"\n" +
		"printf '%s' " + transport.Quote(p.prepareStderr) + " >&2\n" +
		"exit " + strconv.Itoa(p.prepareCode) + "\n"
	//nolint:gosec // the fake program must be executable
	if err := os.WriteFile(filepath.Join(f.bin, f.typ), []byte("#!/bin/sh\n"+program),
		0o700); err != nil {
		t.Fatal(err)
	}
}

// setupTarget writes the fake programs of f with the steps p and returns the source of c
// with mode target_dir and remote_tmp remote and its runtime: the local target with a new
// state directory.
func setupTarget(t *testing.T, c Config, f *fake, p targetSteps, remote string) (*Source,
	*source.Runtime) {
	t.Helper()
	f.write(t)
	writeTarget(t, f, p)
	c.Type, c.BinDir, c.Mode, c.RemoteTmp = f.typ, &f.bin, ptr(ModeTargetDir), &remote
	rt := &source.Runtime{Transport: transport.NewLocal(),
		Target:  config.TargetSettings{Name: "t", Transport: "local"},
		Secrets: mapResolver{passRef: testPassword}, StateDir: t.TempDir(),
		Instance: targetInstance, RunID: targetRunID}
	return newSource(c), rt
}

// runTarget runs the source of setupTarget in dst with ctx.
func runTarget(ctx context.Context, t *testing.T, c Config, f *fake, p targetSteps,
	remote, dst string) (*source.Report, error) {
	t.Helper()
	s, rt := setupTarget(t, c, f, p, remote)
	return s.Run(ctx, rt, dst)
}

// requireTarget skips or fails the test without the programs of target_dir.
func requireTarget(t *testing.T) {
	t.Helper()
	requirePrograms(t, "rsync", "mktemp", "rm")
}

// previousCopy makes dst/backup with the file stale and dst/backup.xbstream, the
// artifacts of an earlier run, and returns dst.
func previousCopy(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	if err := os.Mkdir(filepath.Join(dst, dirName), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{filepath.Join(dirName, "stale"): "old\n",
		dirName + "." + streamMySQL: "old stream\n"} {
		if err := os.WriteFile(filepath.Join(dst, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

// stepArgs returns the arguments of the step of the fake program of target_dir, nil
// without the step.
func stepArgs(t *testing.T, f *fake, step string) []string {
	t.Helper()
	data := readFile(t, filepath.Join(f.work, step+".args"))
	if data == "<absent>" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(data, "\x00"), "\x00")
}

// recordTransport is a transport that records the commands of Run and Pipe and runs
// them on its Transport without User and Sudo, so a test sees run_as without sudo.
type recordTransport struct {
	transport.Transport
	mu    sync.Mutex
	runs  []transport.Cmd
	pipes []transport.Cmd
}

func (r *recordTransport) Run(ctx context.Context, cmd transport.Cmd) error {
	r.mu.Lock()
	r.runs = append(r.runs, cmd)
	r.mu.Unlock()
	cmd.User, cmd.Sudo = "", false
	return r.Transport.Run(ctx, cmd)
}

func (r *recordTransport) Pipe(ctx context.Context,
	cmd transport.Cmd) (io.ReadWriteCloser, func() error, error) {
	r.mu.Lock()
	r.pipes = append(r.pipes, cmd)
	r.mu.Unlock()
	cmd.User, cmd.Sudo = "", false
	return r.Transport.Pipe(ctx, cmd)
}

// commands returns the recorded commands of Run and Pipe.
func (r *recordTransport) commands() (runs, pipes []transport.Cmd) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.runs), slices.Clone(r.pipes)
}

// cancelTarget runs s with rt in dst, cancels it once the file ready exists and returns
// the result of Run.
func cancelTarget(t *testing.T, s *Source, rt *source.Runtime, dst, ready string) (
	*source.Report, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		report *source.Report
		err    error
	}
	done := make(chan result, 1)
	go func() {
		report, err := s.Run(ctx, rt, dst)
		done <- result{report, err}
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not appear within 10s", ready)
		}
	}
	cancel()
	var r result
	select {
	case r = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Run() did not return within 20s after the cancellation")
	}
	return r.report, r.err
}

// writableOnCleanup makes the directories under roots writable at the cleanup of t, so
// that t.TempDir can remove a directory with the mode 0500.
func writableOnCleanup(t *testing.T, roots ...string) {
	t.Helper()
	t.Cleanup(func() {
		for _, root := range roots {
			_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
				if err == nil && d.IsDir() {
					_ = os.Chmod(path, 0o700)
				}
				return nil
			})
		}
	})
}

func TestSource_Run_targetDir(t *testing.T) {
	requireTarget(t)
	for _, typ := range []string{TypeMySQL, TypeMariaDB} {
		for _, prepare := range []bool{false, true} {
			t.Run(typ+" prepare "+strconv.FormatBool(prepare), func(t *testing.T) {
				f := newFake(t, typ)
				remote, dst := t.TempDir(), previousCopy(t)
				report, err := runTarget(context.Background(), t,
					Config{Prepare: ptr(prepare)}, f, newSteps(f), remote, dst)
				if err != nil {
					t.Fatalf("Run() error = %v", err)
				}
				dir := filepath.Join(dst, dirName)
				if len(report.Artifacts) != 1 || report.Artifacts[0].Path != dir ||
					report.Artifacts[0].Kind != source.KindTree || report.Files == 0 ||
					report.Bytes == 0 || len(report.Warnings) != 0 {
					t.Errorf("Run() = %+v, want one tree %s with files, bytes and no "+
						"warnings", report, dir)
				}
				want := targetBackuped
				if prepare {
					want = targetPrepared
				}
				got := []string{readFile(t, filepath.Join(dir, "ibdata1")),
					readFile(t, filepath.Join(dir, "xtrabackup_checkpoints")),
					readFile(t, filepath.Join(dir, "stale"))}
				if !reflect.DeepEqual(got, []string{targetData, want, "<absent>"}) {
					t.Errorf("ibdata1, checkpoints, stale = %q, want %q, %q, <absent>",
						got, targetData, want)
				}
				if names := entries(t, dst); !reflect.DeepEqual(names, []string{dirName}) {
					t.Errorf("dst holds %q, want %s only", names, dirName)
				}
				if names := entries(t, remote); len(names) != 0 {
					t.Errorf("remote_tmp holds %q, want nothing", names)
				}
				prefix := targetDirOption + "=" + filepath.Join(remote,
					project.Name+"-"+targetInstance+"-"+targetRunID) + "."
				args := stepArgs(t, f, "backup")
				if len(args) < 3 || args[len(args)-3] != "--backup" ||
					!strings.HasPrefix(args[len(args)-2], prefix) ||
					args[len(args)-1] != "--parallel=1" {
					t.Fatalf("--backup args = %q, want them to end with --backup "+
						"%s<suffix> --parallel=1", args, prefix)
				}
				var wantPrepare []string
				if prepare {
					wantPrepare = []string{"--prepare", args[len(args)-2]}
				}
				if got := stepArgs(t, f, "prepare"); !reflect.DeepEqual(got, wantPrepare) {
					t.Errorf("--prepare args = %q, want %q", got, wantPrepare)
				}
			})
		}
	}
}

func TestSource_Run_targetDirErrors(t *testing.T) {
	requireTarget(t)
	if os.Geteuid() == 0 {
		t.Skip("root reads a file with the mode 000")
	}
	// unreadable makes --backup leave a file that rsync cannot read.
	const unreadable = `: > "$d/secret"; chmod 000 "$d/secret"`
	tests := []struct {
		name    string
		prepare bool
		steps   func(p *targetSteps)
		remote  func(remote string) string
		want    string
	}{
		{name: "backup fails", want: "xtrabackup --backup: ",
			steps: func(p *targetSteps) { p.backupCode = 1 }},
		{name: "backup without completed", want: "--backup did not report completed OK!",
			steps: func(p *targetSteps) { p.backupStderr = "" }},
		{name: "prepare fails", prepare: true, want: "xtrabackup --prepare: ",
			steps: func(p *targetSteps) { p.prepareCode = 1 }},
		{name: "prepare without completed", prepare: true, want: "--prepare did not report",
			steps: func(p *targetSteps) { p.prepareStderr = "" }},
		{name: "rsync fails", want: "rsync",
			steps: func(p *targetSteps) { p.backupTail = unreadable }},
		{name: "no remote_tmp", want: "create target directory in ",
			remote: func(remote string) string { return filepath.Join(remote, "absent") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t, TypeMySQL)
			p := newSteps(f)
			if tt.steps != nil {
				tt.steps(&p)
			}
			remote, dst := t.TempDir(), previousCopy(t)
			dir := remote
			if tt.remote != nil {
				dir = tt.remote(remote)
			}
			report, err := runTarget(context.Background(), t,
				Config{Prepare: ptr(tt.prepare)}, f, p, dir, dst)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Run() = %+v, %v, want an error with %q", report, err, tt.want)
			}
			if got := readFile(t, filepath.Join(dst, dirName, "stale")); got != "old\n" {
				t.Errorf("previous backup/stale = %q, want it intact", got)
			}
			want := []string{dirName, dirName + "." + streamMySQL}
			if names := entries(t, dst); !reflect.DeepEqual(names, want) {
				t.Errorf("dst holds %q, want %q", names, want)
			}
			if names := entries(t, remote); len(names) != 0 {
				t.Errorf("remote_tmp holds %q, want nothing", names)
			}
		})
	}
}

func TestSource_Run_targetDirTrailingSlash(t *testing.T) {
	requireTarget(t)
	f := newFake(t, TypeMySQL)
	remote, dst := t.TempDir(), previousCopy(t)
	report, err := runTarget(context.Background(), t, Config{}, f, newSteps(f),
		remote+"/", dst)
	if err != nil {
		t.Fatalf("Run() with remote_tmp %s/ error = %v", remote, err)
	}
	if got := readFile(t, filepath.Join(dst, dirName, "ibdata1")); got != targetData {
		t.Errorf("backup/ibdata1 = %q, want %q; report %+v", got, targetData, report)
	}
	if names := entries(t, remote); len(names) != 0 {
		t.Errorf("remote_tmp holds %q, want nothing", names)
	}
}

func TestSource_Run_targetDirCancel(t *testing.T) {
	requireTarget(t)
	f := newFake(t, TypeMariaDB)
	p := newSteps(f)
	p.backupTail = "sleep 30"
	remote, dst := t.TempDir(), previousCopy(t)
	s, rt := setupTarget(t, Config{}, f, p, remote)
	report, err := cancelTarget(t, s, rt, dst, filepath.Join(f.work, "backup.started"))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Run() = %+v, %v, want context.Canceled", report, err)
	}
	if got := readFile(t, filepath.Join(dst, dirName, "stale")); got != "old\n" {
		t.Errorf("previous backup/stale = %q, want it intact", got)
	}
	if names := entries(t, remote); len(names) != 0 {
		t.Errorf("remote_tmp holds %q, want nothing", names)
	}
}

func TestSource_Run_targetDirRemoveFails(t *testing.T) {
	requireTarget(t)
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a directory with the mode 0500")
	}
	f := newFake(t, TypeMySQL)
	p := newSteps(f)
	p.backupTail = `mkdir "$d/keep" && : > "$d/keep/f" && chmod 500 "$d/keep"`
	remote, dst := t.TempDir(), previousCopy(t)
	// The directory keep with the mode 0500 is in remote_tmp and, after rsync, in
	// dst/backup.
	writableOnCleanup(t, remote, dst)
	report, err := runTarget(context.Background(), t, Config{}, f, p, remote, dst)
	if err == nil || !strings.Contains(err.Error(), "remove target directory "+remote) ||
		report != nil {
		t.Fatalf("Run() = %+v, %v, want no report and the error of the removal", report,
			err)
	}
	if got := readFile(t, filepath.Join(dst, dirName, "ibdata1")); got != targetData {
		t.Errorf("backup/ibdata1 = %q, want the new copy %q", got, targetData)
	}
}

func TestSource_Run_targetDirCancelRemoveFails(t *testing.T) {
	requireTarget(t)
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a directory with the mode 0500")
	}
	f := newFake(t, TypeMySQL)
	p := newSteps(f)
	kept := filepath.Join(f.work, "kept")
	p.backupTail = `mkdir "$d/keep" && : > "$d/keep/f" && chmod 500 "$d/keep" && : > ` +
		transport.Quote(kept) + "; sleep 30"
	remote, dst := t.TempDir(), previousCopy(t)
	writableOnCleanup(t, remote)
	s, rt := setupTarget(t, Config{}, f, p, remote)
	var records bytes.Buffer
	rt.Log = slog.New(slog.NewTextHandler(&records, nil))
	report, err := cancelTarget(t, s, rt, dst, kept)
	if !errors.Is(err, context.Canceled) ||
		!strings.Contains(err.Error(), "remove target directory "+remote) {
		t.Errorf("Run() = %+v, %v, want context.Canceled and the error of the removal",
			report, err)
	}
	if got := records.String(); !strings.Contains(got, "target directory not removed") ||
		!strings.Contains(got, remote) {
		t.Errorf("records = %q, want target directory not removed with %s", got, remote)
	}
}

// endOnClose is a transport whose Pipe streams call end and then close, so the run ends
// while the holder removes its directory after a complete copy.
type endOnClose struct {
	transport.Transport
	end func()
}

func (e endOnClose) Pipe(ctx context.Context,
	cmd transport.Cmd) (io.ReadWriteCloser, func() error, error) {
	stream, wait, err := e.Transport.Pipe(ctx, cmd)
	if err != nil {
		return nil, nil, err
	}
	return closeHook{ReadWriteCloser: stream, before: e.end}, wait, nil
}

// closeHook calls before and then closes its stream.
type closeHook struct {
	io.ReadWriteCloser
	before func()
}

func (h closeHook) Close() error {
	h.before()
	return h.ReadWriteCloser.Close()
}

// expiringContext is a context whose deadline passes when expire is called, as
// global.timeout ends the collection with DeadlineExceeded.
type expiringContext struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func newExpiringContext() *expiringContext {
	return &expiringContext{Context: context.Background(), done: make(chan struct{})}
}

func (c *expiringContext) Done() <-chan struct{} { return c.done }

func (c *expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (c *expiringContext) expire() { c.once.Do(func() { close(c.done) }) }

func TestSource_Run_targetDirEndDuringRemoval(t *testing.T) {
	requireTarget(t)
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a directory with the mode 0500")
	}
	for _, tc := range []struct {
		name string
		ends func() (context.Context, func())
		want error
	}{
		{name: "cancellation", want: context.Canceled,
			ends: func() (context.Context, func()) {
				return context.WithCancel(context.Background())
			}},
		{name: "timeout", want: context.DeadlineExceeded,
			ends: func() (context.Context, func()) {
				ctx := newExpiringContext()
				return ctx, ctx.expire
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t, TypeMySQL)
			p := newSteps(f)
			p.backupTail = `mkdir "$d/keep" && : > "$d/keep/f" && chmod 500 "$d/keep"`
			remote, dst := t.TempDir(), previousCopy(t)
			writableOnCleanup(t, remote, dst)
			s, rt := setupTarget(t, Config{}, f, p, remote)
			var records bytes.Buffer
			rt.Log = slog.New(slog.NewTextHandler(&records, nil))
			ctx, end := tc.ends()
			defer end()
			rt.Transport = endOnClose{Transport: rt.Transport, end: end}
			report, err := s.Run(ctx, rt, dst)
			if !errors.Is(err, tc.want) || report != nil ||
				!strings.Contains(err.Error(), "remove target directory "+remote) {
				t.Errorf("Run() = %+v, %v, want no report, %v and the error of the "+
					"removal", report, err, tc.want)
			}
			data := readFile(t, filepath.Join(dst, dirName, "ibdata1"))
			if data != targetData {
				t.Errorf("backup/ibdata1 = %q, want the new copy %q", data, targetData)
			}
			if got := records.String(); !strings.Contains(got,
				"target directory not removed") || !strings.Contains(got, remote) {
				t.Errorf("records = %q, want target directory not removed with %s", got,
					remote)
			}
		})
	}
}

func TestSource_Run_targetDirLinks(t *testing.T) {
	requireTarget(t)
	requirePrograms(t, "touch", "chmod")
	f := newFake(t, TypeMySQL)
	p := newSteps(f)
	// The new checkpoints get the size and the mtime of the previous ones, so only their
	// content tells them apart; the new ibdata1 has the content of the previous one and a
	// new mtime. All the files have the mode 0600.
	p.backupTail = `touch -d @1600000000 "$d/xtrabackup_checkpoints" && ` +
		`chmod 600 "$d/ibdata1" "$d/xtrabackup_checkpoints"`
	remote, dst := t.TempDir(), previousCopy(t)
	dir := filepath.Join(dst, dirName)
	old := time.Unix(1600000000, 0)
	previous := map[string]os.FileInfo{}
	for name, data := range map[string]string{"ibdata1": targetData,
		"xtrabackup_checkpoints": targetPrepared} {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, old, old); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		previous[name] = fi
	}
	if _, err := runTarget(context.Background(), t, Config{}, f, p, remote,
		dst); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	for name, want := range map[string]struct {
		data   string
		linked bool
	}{"ibdata1": {targetData, true}, "xtrabackup_checkpoints": {targetBackuped, false}} {
		file := filepath.Join(dir, name)
		fi, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		got, linked := readFile(t, file), os.SameFile(fi, previous[name])
		if got != want.data || linked != want.linked {
			t.Errorf("backup/%s = %q, a link of the previous one %t, want %q, %t", name,
				got, linked, want.data, want.linked)
		}
	}
}

func TestSource_Run_targetDirRunAs(t *testing.T) {
	requireTarget(t)
	for _, runAs := range []string{"", "mysql"} {
		t.Run("run_as "+runAs, func(t *testing.T) {
			f := newFake(t, TypeMySQL)
			c := Config{Prepare: ptr(true)}
			if runAs != "" {
				c.RunAs = &runAs
			}
			remote, dst := t.TempDir(), previousCopy(t)
			s, rt := setupTarget(t, c, f, newSteps(f), remote)
			tr := &recordTransport{Transport: rt.Transport}
			rt.Transport = tr
			if _, err := s.Run(context.Background(), rt, dst); err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			runs, pipes := tr.commands()
			if len(pipes) != 1 || !pipes[0].Control || pipes[0].User != runAs {
				t.Errorf("Pipe() commands = %+v, want one holder with Control and "+
					"User %q", pipes, runAs)
			}
			var steps, transfers int
			for _, cmd := range runs {
				switch {
				case slices.Contains(cmd.Args, "--backup") ||
					slices.Contains(cmd.Args, "--prepare"):
					steps++
					if cmd.User != runAs {
						t.Errorf("step %q %q has User %q, want %q", cmd.Path, cmd.Args,
							cmd.User, runAs)
					}
				case slices.Contains(cmd.Args, "--stats"):
					transfers++
					if cmd.Sudo != (runAs != "") || cmd.User != "" {
						t.Errorf("rsync %q has Sudo %t and User %q, want %t and none",
							cmd.Args, cmd.Sudo, cmd.User, runAs != "")
					}
				}
			}
			if steps != 2 || transfers != 1 {
				t.Errorf("Run() commands = %+v, want --backup, --prepare and one rsync",
					runs)
			}
		})
	}
}

func TestHolderScript_closedStdout(t *testing.T) {
	requireTarget(t)
	requirePrograms(t, "sh")
	remote := t.TempDir()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	// The connection breaks before the holder prints the path.
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // the holder script of the package
	cmd := exec.Command("sh", "-c", holderScript, "sh", remote)
	cmd.Stdin, cmd.Stdout = strings.NewReader("name\n"), w
	if err := cmd.Run(); err == nil {
		t.Error("the holder without its stdout exited with 0, want an error")
	}
	if names := entries(t, remote); len(names) != 0 {
		t.Errorf("remote_tmp holds %q, want nothing", names)
	}
}

func TestConfig_HoldsControl(t *testing.T) {
	tests := []struct {
		name string
		mode *string
		want bool
	}{
		{name: "default", want: false},
		{name: "stream", mode: ptr(ModeStream), want: false},
		{name: "target_dir", mode: ptr(ModeTargetDir), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var c config.SourceConfig = Config{Mode: tt.mode}
			h, ok := c.(config.ControlHolder)
			if !ok {
				t.Fatal("Config does not implement config.ControlHolder")
			}
			if got := h.HoldsControl(); got != tt.want {
				t.Errorf("HoldsControl() = %v, want %v", got, tt.want)
			}
		})
	}
}

// keyDirTransport is a transport that, at the remote rsync --version of target_dir,
// records the directory of the key of rsync in state: its path and mode and the mode and
// the content of its key.
type keyDirTransport struct {
	transport.Transport
	state            string
	dir              string
	dirMode, keyMode os.FileMode
	key              string
}

func (k *keyDirTransport) Run(ctx context.Context, cmd transport.Cmd) error {
	if cmd.Control && cmd.Path == "rsync" && slices.Equal(cmd.Args, []string{"--version"}) {
		if err := k.record(); err != nil {
			return err
		}
	}
	return k.Transport.Run(ctx, cmd)
}

// record finds the directory of the key in state by the prefix of the source type.
func (k *keyDirTransport) record() error {
	list, err := os.ReadDir(k.state)
	if err != nil {
		return err
	}
	for _, entry := range list {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "xtrabackup-") {
			continue
		}
		k.dir = filepath.Join(k.state, entry.Name())
		dir, err := os.Stat(k.dir)
		if err != nil {
			return err
		}
		key, err := os.Stat(filepath.Join(k.dir, "key"))
		if err != nil {
			return err
		}
		data, err := os.ReadFile(filepath.Join(k.dir, "key"))
		if err != nil {
			return err
		}
		k.dirMode, k.keyMode, k.key = dir.Mode().Perm(), key.Mode().Perm(), string(data)
	}
	return nil
}

func TestSource_Run_targetDirKeyDir(t *testing.T) {
	requirePrograms(t, "sh", "mktemp", "rm")
	bin := t.TempDir()
	argv := filepath.Join(t.TempDir(), "argv")
	// The fake rsync prints its version, or writes its arguments and one file into the
	// destination, its last argument, and prints the statistics of that file.
	body := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 'rsync fake'; exit 0; fi\n" +
		"printf '%s\\n' \"$@\" > " + transport.Quote(argv) + "\n" +
		"for dst do :; done\nprintf x > \"$dst/fake\"\n" +
		"printf '%s\\n' 'Number of files: 1 (reg: 1)' " +
		"'Number of regular files transferred: 1' 'Total file size: 1 bytes' " +
		"'Total transferred file size: 1 bytes'\n"
	if err := os.WriteFile(filepath.Join(bin, "rsync"), []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	const keyRef = secret.Ref("test:key")
	for _, typ := range []string{TypeMySQL, TypeMariaDB} {
		t.Run(typ, func(t *testing.T) {
			f := newFake(t, typ)
			s, rt := setupTarget(t, Config{}, f, newSteps(f), t.TempDir())
			k := &keyDirTransport{Transport: rt.Transport, state: rt.StateDir}
			rt.Transport = k
			rt.Secrets = mapResolver{passRef: testPassword, keyRef: "fake-key"}
			rt.Target = config.TargetSettings{Name: "t", Transport: "ssh",
				Host: "test.invalid", Port: 22, User: "test", Auth: []string{"key"},
				Key: keyRef, KnownHosts: "/unused",
				ConnectTimeout: config.Duration(time.Second)}
			if _, err := s.Run(context.Background(), rt, t.TempDir()); err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if k.dir == "" {
				t.Fatal("no directory xtrabackup-* of the key in the state directory at rsync")
			}
			if k.dirMode != 0o700 || k.keyMode != 0o600 || k.key != "fake-key\n" {
				t.Errorf("key directory %o, key %o %q, want 700, 600 %q", k.dirMode,
					k.keyMode, k.key, "fake-key\n")
			}
			if args := readFile(t, argv); !strings.Contains(args, k.dir+"/key") {
				t.Errorf("rsync arguments %q do not name %s/key", args, k.dir)
			}
			if _, err := os.Stat(k.dir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("key directory %s after Run: %v, want removed", k.dir, err)
			}
		})
	}
}
