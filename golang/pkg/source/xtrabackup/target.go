// cspell:ignore askpass avx esac mariadb mbstream mktemp mysqlconn rsync shellopts
// cspell:ignore xbstream xtrabackup

// Package xtrabackup is documented in xtrabackup.go.
package xtrabackup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/lines"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/rsync"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// KeyDirPrefix is the prefix of the temporary directory of the key files of rsync inside
// the state directory, apart from that of the source files.
const KeyDirPrefix = "xtrabackup-"

// passphraseVar is the variable of the rsync process that the askpass program prints.
var passphraseVar = project.EnvPrefix + "XTRABACKUP_KEY_PASSPHRASE"

// rsyncArgs are the options of rsync of target_dir; --link-dest of the previous
// directory follows them when it exists. The program writes every file anew, so its
// mtime differs on each run, and a changed file may keep its size and mtime: --checksum
// compares the files by their content, and --no-times keeps the mtime from stopping a
// hard link of --link-dest.
var rsyncArgs = []string{"-a", "--no-times", "--checksum", "--delete"}

// holderScript is the sh command on the target that owns the directory of target_dir.
// Its only argument is remote_tmp, so its arguments do not change between the runs and
// one sudoers rule fits it; the name of the directory before the suffix of mktemp comes
// on the first line of stdin. It makes the directory with the mode 0700, prints its path,
// waits for the end of stdin and removes it, then exits with 0, or with 2 when rm fails.
// A signal or the end of the connection of mega-doub ends the wait and removes the
// directory as well; only a SIGKILL of the sh itself or a reboot leaves it. The wait is
// the builtin read, which a signal interrupts, and mktemp ignores the signals, so the
// directory it made is known to the trap. SIGPIPE is ignored: the print of the path to a
// broken connection fails and the trap removes the directory, where the signal would
// end the sh without the trap. It is on one line for a sudoers rule and turns off and
// drops what SHELLOPTS may export first, as the wrappers of mysqlconn.
var holderScript = "set +avx; unset n d s x; trap '' PIPE; " +
	`d=; s=; trap '[ -z "$d" ] || rm -rf -- "$d"' EXIT; trap 's=1' TERM INT HUP; ` +
	`IFS= read -r n || exit 1; case $n in ''|*/*) exit 1;; esac; umask 077; ` +
	`d=$(trap '' TERM INT HUP; exec mktemp -d "$1/$n.XXXXXXXX") || exit 1; ` +
	`[ -z "$s" ] || exit 143; trap 'exit 143' TERM INT HUP; ` +
	`printf '%s\n' "$d" || exit 1; while IFS= read -r x; do :; done; ` +
	`rm -rf -- "$d" || exit 2; d=; exit 0`

// holderName is the form of the name of the directory of target_dir before the suffix
// of mktemp.
var holderName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// holderPathMax is the most bytes of the line of the path that the holder prints.
const holderPathMax = 4096

// holderCloseTimeout bounds the end of the holder after the close of its stdin: rm of a
// large copy takes a while. It is a variable so that the tests can shorten it.
var holderCloseTimeout = 10 * time.Minute

// errHolderHung is the error of a holder that did not end within holderCloseTimeout.
var errHolderHung = errors.New("the holder did not end in time")

// holder is the running holderScript of one run of target_dir.
type holder struct {
	dir    string
	stream io.ReadWriteCloser
	wait   func() error
	cancel context.CancelFunc
	log    *slog.Logger
}

// openHolder starts holderScript on tr as user, none when empty, and returns it with
// the path of its new directory under remoteTmp with the name name. The holder lives on
// a context of its own, which the end of ctx cancels only until the path is read; after
// that only close ends it, so the directory outlives a cancellation until the program
// has stopped. A failed start cancels the holder and awaits its end, whose error joins
// the error unless ctx has ended. The holder carries no data and takes a control session
// of the ssh transport: on a data session it would leave the program none when
// parallel_sources leaves one.
func openHolder(ctx context.Context, tr transport.Transport, user, remoteTmp,
	name string, log *slog.Logger) (*holder, error) {
	life, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, cancel)
	cmd := transport.Cmd{Path: "sh", Args: []string{"-c", holderScript, "sh", remoteTmp},
		User: user, Control: true}
	stream, wait, err := tr.Pipe(life, cmd)
	if err != nil {
		stop()
		cancel()
		return nil, fmt.Errorf("create target directory in %s: %w", remoteTmp, err)
	}
	h := &holder{stream: stream, wait: wait, cancel: cancel, log: log}
	dir, err := h.start(remoteTmp, name)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		cancel()
		if endErr := h.end(); endErr != nil && ctx.Err() == nil {
			err = errors.Join(err, holderError(endErr))
		}
		return nil, fmt.Errorf("create target directory in %s: %w", remoteTmp, err)
	}
	h.dir = dir
	log.Info("target directory created", "path", dir)
	return h, nil
}

// start writes the name to the holder and reads the path that it prints, which must be
// <remoteTmp>/<name>.<suffix of mktemp>.
func (h *holder) start(remoteTmp, name string) (string, error) {
	if _, err := io.WriteString(h.stream, name+"\n"); err != nil {
		return "", fmt.Errorf("write to the holder: %w", err)
	}
	out := bufio.NewScanner(h.stream)
	out.Buffer(make([]byte, 0, 256), holderPathMax)
	if !out.Scan() {
		if err := out.Err(); err != nil {
			return "", fmt.Errorf("read from the holder: %w", err)
		}
		return "", errors.New("the holder ended without a path")
	}
	dir, prefix := out.Text(), remoteTmp+"/"+name+"."
	if !strings.HasPrefix(dir, prefix) || len(dir) == len(prefix) ||
		strings.Contains(dir[len(prefix):], "/") {
		return "", fmt.Errorf("the holder printed the unexpected path %q", dir)
	}
	return dir, nil
}

// end closes the stdin of the holder, so it removes the directory and exits, reads its
// stdout to the end and returns its result within holderCloseTimeout. After that it
// cancels the holder and returns errHolderHung; the holder then ends in the background.
func (h *holder) end() error {
	done := make(chan error, 1)
	go func() {
		_ = h.stream.Close()
		_, _ = io.Copy(io.Discard, h.stream)
		done <- h.wait()
	}()
	limit := time.NewTimer(holderCloseTimeout)
	defer limit.Stop()
	defer h.cancel()
	select {
	case err := <-done:
		return err
	case <-limit.C:
		return errHolderHung
	}
}

// close ends the holder and returns the error of the removal of its directory with the
// path; a removal logs target directory removed.
func (h *holder) close() error {
	if err := h.end(); err != nil {
		return fmt.Errorf("remove target directory %s: %w", h.dir, holderError(err))
	}
	h.log.Info("target directory removed", "path", h.dir)
	return nil
}

// holderError returns err of the holder with its exit code and the tail of its stderr
// instead of its command, which holds the whole script.
func holderError(err error) error {
	var exit *transport.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	if tail := strings.TrimSpace(exit.Stderr); tail != "" {
		return fmt.Errorf("exit code %d: %s", exit.Code, tail)
	}
	return fmt.Errorf("exit code %d", exit.Code)
}

// targetName returns the name of the directory of target_dir before the suffix of
// mktemp: the product, the instance and the run joined with -, which tell the runs and
// the instances apart on a shared target; an empty instance or run is left out.
func targetName(rt *source.Runtime) (string, error) {
	parts := []string{project.Name}
	for _, part := range []string{rt.Instance, rt.RunID} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	name := strings.Join(parts, "-")
	if !holderName.MatchString(name) {
		return "", fmt.Errorf("name of the target directory %q has a character other "+
			"than A-Z, a-z, 0-9, _, . and -", name)
	}
	return name, nil
}

// copyTargetDir copies the server into a new directory under remote_tmp on the target,
// prepares it with prepare and copies it with rsync into a new dst/backup that replaces
// the previous one. The directory on the target goes away at any outcome, a cancellation
// and a panic included; a failed removal fails the source, or interrupts it when the run
// is cancelled, though dst/backup may be new by then.
func (s *Source) copyTargetDir(ctx context.Context, rt *source.Runtime, log *slog.Logger,
	place *mysqlconn.Place, dst string) (report *source.Report, err error) {
	name, err := targetName(rt)
	if err != nil {
		return nil, err
	}
	user := ""
	if s.conn.RunAs != nil {
		user = *s.conn.RunAs
	}
	// remote_tmp may end with a slash, which mktemp keeps in the path that it prints.
	remoteTmp := path.Clean(s.remoteTmp)
	h, err := openHolder(ctx, place.Transport(), user, remoteTmp, name, log)
	if err != nil {
		return nil, err
	}
	defer func() {
		if cerr := h.close(); cerr != nil {
			if ctx.Err() != nil {
				// The runner takes the error of a cancelled run for the cancellation
				// and writes no record of it. A cancellation during the removal
				// leaves err nil: the context error interrupts the source then too.
				log.Error("target directory not removed", "path", h.dir, "error", cerr)
				if !errors.Is(err, ctx.Err()) {
					cerr = errors.Join(cerr, ctx.Err())
				}
			}
			report, err = nil, errors.Join(err, cerr)
		}
	}()
	backup, err := place.Command(ctx, s.program, append(s.connOptions(),
		mysqlconn.WithArgs(s.targetArgv(h.dir)...))...)
	if err != nil {
		return nil, err
	}
	out, err := s.runStep(ctx, log, place, "backup", backup)
	if err != nil {
		return nil, err
	}
	if s.family == mysqlconn.FamilyMariaDB && !out.locked {
		return nil, errNoLocks
	}
	if s.prepare {
		var prepared *output
		if prepared, err = s.runStep(ctx, log, place, "prepare",
			s.prepareCommand(h.dir)); err != nil {
			return nil, err
		}
		out.errors = append(out.errors, prepared.errors...)
	}
	return s.syncTarget(ctx, rt, log, h.dir, dst, out)
}

// targetArgv returns the arguments of the copy into dir after those of the connection:
// the options of mega-doub, then args.
func (s *Source) targetArgv(dir string) []string {
	return append([]string{"--backup", targetDirOption + "=" + dir,
		"--parallel=" + strconv.Itoa(s.parallel)}, s.args...)
}

// prepareCommand returns the command of --prepare of the copy in dir with User run_as:
// it needs no connection, no password and no option file, and an explicit
// --defaults-file of xtrabackup would replace backup-my.cnf of the copy.
func (s *Source) prepareCommand(dir string) transport.Cmd {
	cmd := transport.Cmd{Path: s.program,
		Args: []string{"--prepare", targetDirOption + "=" + dir}}
	if s.conn.BinDir != nil {
		cmd.Path = path.Join(*s.conn.BinDir, s.program)
	}
	if s.conn.RunAs != nil {
		cmd.User = *s.conn.RunAs
	}
	return cmd
}

// runStep runs cmd of the step backup or prepare of the program on the target, passes
// the lines of its output to the records mysql output and returns what its stderr
// reports. A step without completedMark is an error.
func (s *Source) runStep(ctx context.Context, log *slog.Logger, place *mysqlconn.Place,
	step string, cmd transport.Cmd) (*output, error) {
	out := newOutput(mysqlconn.Output(log, slog.LevelInfo, s.program, "stderr"))
	stdout := lines.NewWriter(mysqlconn.Output(log, slog.LevelInfo, s.program, "stdout"))
	stderr := lines.NewWriter(out.line)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := place.Transport().Run(ctx, cmd)
	stdout.Flush()
	stderr.Flush()
	if err != nil {
		return nil, fmt.Errorf("%s --%s: %w", s.program, step, err)
	}
	if !out.completed {
		return nil, fmt.Errorf("%s --%s did not report %s", s.program, step,
			completedMark)
	}
	return out, nil
}

// syncTarget copies dir on the target with rsync into the part of the new dst/backup,
// with --link-dest of the previous dst/backup when it is a directory, and commits it,
// which replaces the previous one; a failed rsync or a renamed table of Aria in the part,
// which out of --backup tells, leaves the previous one as it was. The lines of out with
// errorMark are warnings. After the commit the files of the streams go away.
func (s *Source) syncTarget(ctx context.Context, rt *source.Runtime, log *slog.Logger,
	dir, dst string, out *output) (*source.Report, error) {
	w, err := dump.Create(filepath.Join(dst, dirName), dump.WithKind(source.KindTree),
		dump.WithDir())
	if err != nil {
		return nil, fmt.Errorf("create %s: %w", dirName, err)
	}
	args := slices.Clone(rsyncArgs)
	previous := filepath.Join(dst, dirName)
	if fi, statErr := os.Lstat(previous); statErr == nil && fi.IsDir() {
		args = append(args, "--link-dest="+previous)
	}
	res, err := rsync.Run(ctx, s.rsyncOptions(rt, log, dir, w.Part(), args)...)
	if err == nil && s.family == mysqlconn.FamilyMariaDB {
		err = out.copies.check(w.Part())
	}
	if err != nil {
		_ = w.Abort()
		return nil, err
	}
	art, err := w.Commit(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", dirName, err)
	}
	report := &source.Report{Artifacts: []source.Artifact{art}, Bytes: res.Bytes,
		Files: res.Files}
	for _, line := range out.errors {
		report.Warnings = append(report.Warnings, s.program+": "+line)
	}
	report.Warnings = append(report.Warnings, res.Warnings...)
	for _, other := range []string{dirName + "." + streamMySQL,
		dirName + "." + streamMariaDB} {
		removeLeft(log, report, dst, other)
	}
	return report, nil
}

// rsyncOptions returns the options of rsync.Run of the copy of dir into part with args:
// rsync and the remote rsync from PATH, under sudo with run_as, since the directory then
// belongs to run_as and not to the login of the target. Any non-zero exit code is an
// error. The --partial-dir of the source stays after a failed run for the next one.
func (s *Source) rsyncOptions(rt *source.Runtime, log *slog.Logger, dir, part string,
	args []string) []rsync.Option {
	partial := filepath.Join(rt.StateDir, "rsync-partial", rt.Target.Name, s.id)
	return []rsync.Option{
		rsync.WithPaths(dir + "/./"),
		rsync.WithDestination(part),
		rsync.WithArgs(args...),
		rsync.WithProgram("rsync"),
		rsync.WithRemoteProgram("rsync"),
		rsync.WithSudo(s.conn.RunAs != nil),
		rsync.WithTarget(rt.Target),
		rsync.WithResolver(rt.Secrets),
		rsync.WithTransport(rt.Transport),
		rsync.WithStateDir(rt.StateDir),
		rsync.WithPartialDir(partial),
		rsync.WithKeyDirPrefix(KeyDirPrefix),
		rsync.WithPassphraseVar(passphraseVar),
		rsync.WithLogger(log),
	}
}
