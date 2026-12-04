// cspell:ignore rsync askpass

// Package files is documented in files.go.
package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// The sides of the rsync version records.
const (
	sideLocal  = "local"
	sideRemote = "remote"
)

// errNoTransport is the error of a run without the transport or the state directory
// of the target, which the runner always passes.
var errNoTransport = errors.New("files: the runtime has no transport or state directory")

// errNoStats is the error of the exit code 0 without the --stats output: rsync has copied
// nothing, or its output has changed, and the size of the copy is unknown.
var errNoStats = errors.New("files: rsync exited with 0 but printed no statistics")

// job is one run of a source.
type job struct {
	src *Source
	rt  *source.Runtime
	log *slog.Logger
	// dst is the clean directory of the source in the copy directory.
	dst string
	// ssh is set for a target with the ssh transport.
	ssh bool
	// local runs the local rsync: the transport of a local target, a local transport
	// for an ssh target.
	local transport.Transport
	// partial is the --partial-dir of the source.
	partial string
	// exclude are the --exclude options of a local target.
	exclude []string
	// tmp is the temporary directory of the key files, empty without a key.
	tmp        string
	keyFile    string
	askpass    string
	passphrase string
	stats      stats
	warnings   []string
}

// Run copies the paths of the target into dst with rsync.
func (s *Source) Run(ctx context.Context, rt *source.Runtime, dst string) (
	*source.Report, error) {
	start := time.Now()
	if rt == nil || rt.Transport == nil || rt.StateDir == "" {
		return nil, errNoTransport
	}
	j := &job{src: s, rt: rt, log: rt.Logger(), dst: filepath.Clean(dst),
		ssh: rt.Target.Transport == "ssh", local: rt.Transport}
	if j.ssh {
		local := transport.NewLocal()
		defer func() { _ = local.Close() }()
		j.local = local
	}
	var err error
	if j.exclude, err = j.excludes(); err != nil {
		return nil, err
	}
	if err := j.preparePartial(); err != nil {
		return nil, err
	}
	defer j.cleanup()
	if err := j.prepareKey(ctx); err != nil {
		return nil, err
	}
	j.version(ctx, sideLocal)
	if j.ssh {
		j.version(ctx, sideRemote)
	}
	if err := j.copy(ctx); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(j.partial); err != nil {
		j.warn("remove partial directory: " + err.Error())
	}
	return j.report(time.Since(start)), nil
}

// preparePartial creates the --partial-dir of the source with 0700; it stays after a
// failed run for the next one.
func (j *job) preparePartial() error {
	j.partial = filepath.Join(j.rt.StateDir, "rsync-partial", j.rt.Target.Name, j.src.id)
	if err := os.MkdirAll(j.partial, 0o700); err != nil {
		return fmt.Errorf("create partial directory: %w", err)
	}
	if err := os.Chmod(j.partial, 0o700); err != nil {
		return fmt.Errorf("create partial directory: %w", err)
	}
	return nil
}

// prepareKey writes the key of an ssh target with key in auth into a file 0600 in a
// temporary directory 0700 inside the state directory, and the askpass program when
// the key has a passphrase. cleanup removes the directory.
func (j *job) prepareKey(ctx context.Context) error {
	t := j.rt.Target
	if !j.ssh || !slices.Contains(t.Auth, "key") || t.Key == "" {
		return nil
	}
	key, err := j.resolve(ctx, t.Key)
	if err != nil {
		return fmt.Errorf("resolve key: %w", err)
	}
	dir, err := os.MkdirTemp(j.rt.StateDir, "files-")
	if err != nil {
		return fmt.Errorf("create key directory: %w", err)
	}
	j.tmp = dir
	j.keyFile = filepath.Join(dir, "key")
	// OpenSSH in rsync does not read a key with CRLF, the ssh transport does.
	key = strings.ReplaceAll(key, "\r\n", "\n")
	// A CRLF file with the last line feed cut leaves a carriage return at the end.
	key = strings.TrimSuffix(key, "\r")
	if !strings.HasSuffix(key, "\n") {
		// OpenSSH does not read a private key without the final line feed.
		key += "\n"
	}
	if err := os.WriteFile(j.keyFile, []byte(key), 0o600); err != nil {
		return fmt.Errorf("write key: %w", err)
	}
	if t.KeyPassphrase == "" {
		return nil
	}
	if j.passphrase, err = j.resolve(ctx, t.KeyPassphrase); err != nil {
		return fmt.Errorf("resolve key passphrase: %w", err)
	}
	j.askpass = filepath.Join(dir, "askpass")
	if err := os.WriteFile(j.askpass, []byte(askpassScript), 0o700); err != nil {
		return fmt.Errorf("write askpass program: %w", err)
	}
	return nil
}

// resolve returns the value of the secret reference ref.
func (j *job) resolve(ctx context.Context, ref secret.Ref) (string, error) {
	if j.rt.Secrets == nil {
		return "", errors.New("the runtime has no secret resolver")
	}
	v, err := j.rt.Secrets.Resolve(ctx, ref)
	if err != nil {
		return "", err
	}
	return v.Reveal(), nil
}

// cleanup removes the temporary directory of the key files.
func (j *job) cleanup() {
	if j.tmp == "" {
		return
	}
	if err := os.RemoveAll(j.tmp); err != nil {
		j.log.Warn("remove key directory failed", "error", err.Error())
	}
}

// version records the first line of rsync --version of one side; a failure is a
// warning of the source.
func (j *job) version(ctx context.Context, side string) {
	t, program := j.local, j.src.rsync
	if side == sideRemote {
		t, program = j.rt.Transport, j.src.rsyncPath
	}
	var out bytes.Buffer
	err := t.Run(ctx, transport.Cmd{Path: program, Args: []string{"--version"},
		Control: true, Stdout: &out})
	if err != nil {
		j.warn("rsync version on the " + side + " side: " + err.Error())
		return
	}
	first, _, _ := strings.Cut(out.String(), "\n")
	j.log.Info("rsync version", "side", side, "version", strings.TrimSpace(first))
}

// copy runs rsync and applies exit_codes to its exit code; the exit code 0 needs the
// statistics. After a cancellation the transport returns no exit code, so exit_codes do
// not apply.
func (j *job) copy(ctx context.Context) error {
	cmd := j.command()
	stdout := &lineWriter{fn: j.stdoutLine}
	stderr := &lineWriter{fn: j.stderrLine}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := j.local.Run(ctx, cmd)
	stdout.flush()
	stderr.flush()
	if err == nil {
		if !j.stats.complete() {
			return errNoStats
		}
		return nil
	}
	var exitErr *transport.ExitError
	if !errors.As(err, &exitErr) {
		return err
	}
	switch j.src.exitCodes[exitErr.Code] {
	case reactionOK:
		return nil
	case reactionWarn:
		j.warn(exitWarning(exitErr))
		return nil
	}
	return err
}

// stdoutLine takes the statistics from a line of stdout and records the other lines.
func (j *job) stdoutLine(line string) {
	if line == "" || j.stats.parse(line) {
		return
	}
	j.log.Debug("rsync output", "stream", "stdout", "line", line)
}

// stderrLine records a line of stderr.
func (j *job) stderrLine(line string) {
	if line == "" {
		return
	}
	j.log.Info("rsync output", "stream", "stderr", "line", line)
}

// warn adds a warning of the source.
func (j *job) warn(text string) {
	j.warnings = append(j.warnings, text)
}

// report records the statistics and returns the report of a successful run; only an
// exit code with the reaction ok or warn may come without the statistics.
func (j *job) report(d time.Duration) *source.Report {
	r := &source.Report{Duration: d}
	if j.stats.complete() {
		j.log.Info("rsync stats", "files", j.stats.files,
			"transferred_files", j.stats.transferredFiles, "bytes", j.stats.bytes,
			"transferred_bytes", j.stats.transferredBytes)
		r.Bytes, r.Files = j.stats.bytes, j.stats.files
	} else {
		j.warn("rsync printed no statistics")
	}
	r.Warnings = j.warnings
	r.Artifacts = []source.Artifact{{Path: j.dst, Kind: source.KindTree, Bytes: r.Bytes}}
	return r
}

// exitWarning returns the warning of an exit code with the reaction warn.
func exitWarning(e *transport.ExitError) string {
	text := "rsync exit code " + strconv.Itoa(e.Code)
	if tail := strings.TrimSpace(e.Stderr); tail != "" {
		text += ": " + tail
	}
	return text
}
