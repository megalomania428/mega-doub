// cspell:ignore rsync askpass

// Package rsync is documented in rsync.go.
package rsync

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

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/executable"
	"github.com/megalomania428/mega-doub/pkg/lines"
	"github.com/megalomania428/mega-doub/pkg/lock"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// job is one run.
type job struct {
	o   options
	log *slog.Logger
	// dst is the clean destination directory.
	dst string
	// ssh is set for a target with the ssh transport.
	ssh bool
	// local runs the local rsync: the transport of a local target, a local transport
	// for an ssh target.
	local transport.Transport
	// partial is the clean --partial-dir.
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
	// held is the lock of the source, whose file is the stdin of rsync.
	held *lock.Lock
}

// partialRoot is the directory of the partial files in the state directory.
const partialRoot = "rsync-partial"

// checkPartial returns an error when the removal of the --partial-dir after a successful
// run could remove anything but the partial files of rsync: the directory must lie
// inside the directory partialRoot of the state directory, which holds nothing else and
// which rsync keeps out of the copy with the state directory, and must not hold the copy
// or lie inside it. The check compares the absolute paths without the resolution of
// symbolic links.
func (j *job) checkPartial() error {
	partial, err := filepath.Abs(j.partial)
	if err != nil {
		return fmt.Errorf("partial directory: %w", err)
	}
	state, err := filepath.Abs(j.o.stateDir)
	if err != nil {
		return fmt.Errorf("partial directory: %w", err)
	}
	root := filepath.Join(state, partialRoot)
	if partial == root || !within(root, partial) {
		return fmt.Errorf("partial directory %q is not inside %q", j.partial, root)
	}
	dst, err := filepath.Abs(j.dst)
	if err != nil {
		return fmt.Errorf("partial directory: %w", err)
	}
	if within(partial, dst) || within(dst, partial) {
		return fmt.Errorf("partial directory %q overlaps the copy of the source %q",
			j.partial, j.dst)
	}
	return nil
}

// preparePartial creates the --partial-dir with 0700; it stays after a failed run for
// the next one.
func (j *job) preparePartial() error {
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
	t := j.o.target
	if !j.ssh || !slices.Contains(t.Auth, "key") || t.Key == "" {
		return nil
	}
	key, err := j.resolve(ctx, t.Key)
	if err != nil {
		return fmt.Errorf("resolve key: %w", err)
	}
	dir, err := os.MkdirTemp(j.o.stateDir, j.o.keyDirPrefix)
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
	if err := executable.Write(j.askpass, askpassScript(j.o.passphraseVar)); err != nil {
		return fmt.Errorf("write askpass program: %w", err)
	}
	return nil
}

// askpassScript returns the askpass program of OpenSSH that prints the variable name.
func askpassScript(name string) string {
	return "#!/bin/sh\nprintf '%s\\n' \"$" + name + "\"\n"
}

// passphrasePrefix is the prefix of the passphrase variable: the variables of mega-doub,
// which rsync, OpenSSH and the askpass program do not read.
var passphrasePrefix = project.EnvPrefix

// passphraseName reports whether s is the name of a variable of sh with the prefix
// passphrasePrefix.
func passphraseName(s string) bool {
	if !strings.HasPrefix(s, passphrasePrefix) {
		return false
	}
	for i, r := range s {
		letter := r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		if !letter && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return s != ""
}

// resolve returns the value of the secret reference ref.
func (j *job) resolve(ctx context.Context, ref secret.Ref) (string, error) {
	v, err := j.o.resolver.Resolve(ctx, ref)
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
		j.log.Warn(msgKeyDirFailed, "path", j.tmp, "error", err.Error())
	}
}

// version records the first line of rsync --version of one side; a failure is a
// warning of the run.
func (j *job) version(ctx context.Context, side string) {
	t, program := j.local, j.o.program
	if side == sideRemote {
		t, program = j.o.transport, j.o.remoteProgram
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

// copy runs rsync and applies the exit codes to its exit code; the exit code 0 needs
// the statistics. After a cancellation the transport returns no exit code, so the exit
// codes do not apply.
func (j *job) copy(ctx context.Context) error {
	cmd := j.command()
	stdout := lines.NewWriter(j.stdoutLine)
	stderr := lines.NewWriter(j.stderrLine)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = j.held.File(), stdout, stderr
	err := j.local.Run(ctx, cmd)
	stdout.Flush()
	stderr.Flush()
	if err == nil {
		if !j.stats.complete() {
			return ErrNoStats
		}
		return nil
	}
	var exitErr *transport.ExitError
	if !errors.As(err, &exitErr) {
		return err
	}
	switch j.o.exitCodes[exitErr.Code] {
	case ReactionOK:
		return nil
	case ReactionWarn:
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

// warn adds a warning of the run.
func (j *job) warn(text string) {
	j.warnings = append(j.warnings, text)
}

// result records the statistics and returns the result of a successful run; only an
// exit code with the reaction ok or warn may come without the statistics.
func (j *job) result() *Result {
	r := &Result{}
	if j.stats.complete() {
		j.log.Info("rsync stats", "files", j.stats.files,
			"transferred_files", j.stats.transferredFiles, "bytes", j.stats.bytes,
			"transferred_bytes", j.stats.transferredBytes)
		r.Files, r.TransferredFiles = j.stats.files, j.stats.transferredFiles
		r.Bytes, r.TransferredBytes = j.stats.bytes, j.stats.transferredBytes
	} else {
		j.warn("rsync printed no statistics")
	}
	r.Warnings = j.warnings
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
