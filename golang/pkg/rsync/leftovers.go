// cspell:ignore rsync

// Package rsync is documented in rsync.go.
package rsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/megalomania428/mega-doub/pkg/lock"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// lockRoot is the directory of the locks of the sources in the state directory. The lock
// of a source lies below it at the path of its --partial-dir below partialRoot.
const lockRoot = "rsync-lock"

// msgKeyDirFailed is the record of a directory of the key files that stays.
const msgKeyDirFailed = "remove key directory failed"

// psTimeout bounds the search of the processes, which only adds to the error.
const psTimeout = 10 * time.Second

// BusyError is the error of a source whose lock is held: rsync of a previous run still
// writes into its copy.
type BusyError struct {
	Target, Source string
	Lock           string // path of the lock file
	// RunPID is the process ID of the run that started rsync, usually gone; 0 when the
	// lock file holds no number.
	RunPID int
	// PIDs are the processes of rsync that ps shows, none when it shows nothing.
	PIDs []int
}

// Error names the source, the lock and the processes.
func (e *BusyError) Error() string {
	return fmt.Sprintf("rsync of a previous run still writes into the copy of %s/%s: "+
		"rsync pids %v, run pid %d, lock %s", e.Target, e.Source, e.PIDs, e.RunPID, e.Lock)
}

// locks takes the locks of the sources of one state directory. The functions are fields
// for the tests.
type locks struct {
	stateDir string // absolute
	acquire  func(dir string) (*lock.Lock, error)
	ps       func(ctx context.Context) []byte
}

// newLocks returns the locks of the absolute state directory.
func newLocks(stateDir string) locks {
	return locks{stateDir: stateDir, acquire: lock.Acquire, ps: listProcesses}
}

// take locks the source with the path name below partialRoot. A held lock gives
// *BusyError; any other failure, as of a file system without flock, is an error too: the
// source is never taken for a free one.
func (l locks) take(ctx context.Context, name string) (*lock.Lock, error) {
	held, err := l.acquire(filepath.Join(l.stateDir, lockRoot, name))
	if err == nil {
		return held, nil
	}
	var busy *lock.BusyError
	if !errors.As(err, &busy) {
		return nil, fmt.Errorf("lock of the source %s: %w", name, err)
	}
	partial := filepath.Join(l.stateDir, partialRoot, name)
	return nil, &BusyError{Target: filepath.Dir(name), Source: filepath.Base(name),
		Lock: busy.Path, RunPID: busy.PID, PIDs: findPartial(l.ps(ctx), partial)}
}

// busy tries the locks of all the sources in the state directory, also of those that are
// no longer in the configuration, and returns the held ones. The error joins the locks
// that could not be tried. A directory of the locks may be a symbolic link: take follows
// it too.
func (l locks) busy(ctx context.Context) ([]*BusyError, error) {
	names, err := lockNames(filepath.Join(l.stateDir, lockRoot))
	failed := []error{err}
	var held []*BusyError
	for _, name := range names {
		free, err := l.take(ctx, name)
		var busy *BusyError
		switch {
		case errors.As(err, &busy):
			held = append(held, busy)
		case err != nil:
			failed = append(failed, err)
		default:
			if err := free.Release(); err != nil {
				failed = append(failed, fmt.Errorf("lock of the source %s: %w", name, err))
			}
		}
	}
	return held, errors.Join(failed...)
}

// lockNames returns the names <target>/<source> of the directories below root, none when
// root does not exist. Plain files are left out. The error joins the directories that
// could not be read.
func lockNames(root string) ([]string, error) {
	targets, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	failed := []error{err}
	var names []string
	for _, target := range targets {
		if target.Type().IsRegular() {
			continue
		}
		sources, err := os.ReadDir(filepath.Join(root, target.Name()))
		failed = append(failed, err)
		for _, source := range sources {
			if !source.Type().IsRegular() {
				names = append(names, filepath.Join(target.Name(), source.Name()))
			}
		}
	}
	return names, errors.Join(failed...)
}

// hold locks the source of the job until release. rsync gets the file of the lock as its
// stdin and so keeps the lock when this process is killed.
func (j *job) hold(ctx context.Context) error {
	name, err := filepath.Rel(filepath.Join(j.o.stateDir, partialRoot), j.partial)
	if err != nil {
		return fmt.Errorf("rsync: %w", err)
	}
	j.held, err = newLocks(j.o.stateDir).take(ctx, name)
	return err
}

// release drops the lock of the source; rsync that still runs keeps it.
func (j *job) release() {
	if err := j.held.Release(); err != nil {
		j.log.Warn("lock release failed", "lock", j.held.File().Name(), "error", err.Error())
	}
}

// listProcesses returns the output of ps, a line with the process ID and the arguments
// for every process; empty when ps fails.
func listProcesses(ctx context.Context) []byte {
	ctx, cancel := context.WithTimeout(ctx, psTimeout)
	defer cancel()
	local := transport.NewLocal()
	defer func() { _ = local.Close() }()
	var out bytes.Buffer
	// Each -o has one column: POSIX takes the text after = for the header.
	err := local.Run(ctx, transport.Cmd{Path: "ps", Control: true, Stdout: &out,
		Args: []string{"-A", "-ww", "-o", "pid=", "-o", "args="}})
	if err != nil {
		return nil
	}
	return out.Bytes()
}

// findPartial returns the processes in the output of listProcesses with the option
// --partial-dir of the directory partial, an empty list when there are none: the record
// of a busy source then shows [] also in JSON.
func findPartial(ps []byte, partial string) []int {
	option := " --partial-dir=" + partial + " "
	pids := []int{}
	for line := range strings.Lines(string(ps)) {
		first, args, _ := strings.Cut(strings.TrimSpace(line), " ")
		pid, err := strconv.Atoi(first)
		if err == nil && strings.Contains(" "+args+" ", option) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// Leftovers returns the sources whose rsync of a previous run still runs, by the locks
// in the state directory. An error means that a lock could not be checked, so the copy
// must not be written either. The caller holds the run lock of the state directory.
func Leftovers(ctx context.Context, stateDir string) ([]*BusyError, error) {
	dir, err := absolute(stateDir)
	if err != nil {
		return nil, err
	}
	return newLocks(dir).busy(ctx)
}

// absolute returns the path against the physical working directory, as Run does.
func absolute(dir string) (string, error) {
	wd, err := physicalWorkDir(dir)
	if err != nil {
		return "", fmt.Errorf("rsync: %w", err)
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(wd, dir)
	}
	return filepath.Clean(dir), nil
}

// RemoveKeyDirs removes the directories of the key files that the killed runs have left
// in the state directory: the names are one of the prefixes and digits, as
// os.MkdirTemp makes them. It records every removal and every failure, which does not
// stop the rest. The caller holds the run lock and has no rsync running.
func RemoveKeyDirs(log *slog.Logger, stateDir string, prefixes ...string) {
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		log.Warn(msgKeyDirFailed, "path", stateDir, "error", err.Error())
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !keyDirName(e.Name(), prefixes) {
			continue
		}
		path := filepath.Join(stateDir, e.Name())
		if err := os.RemoveAll(path); err != nil {
			log.Warn(msgKeyDirFailed, "path", path, "error", err.Error())
			continue
		}
		log.Info("key directory removed", "path", path)
	}
}

// keyDirName reports whether name is one of the prefixes followed by digits only.
func keyDirName(name string, prefixes []string) bool {
	for _, prefix := range prefixes {
		digits, ok := strings.CutPrefix(name, prefix)
		if ok && digits != "" && strings.Trim(digits, "0123456789") == "" {
			return true
		}
	}
	return false
}
