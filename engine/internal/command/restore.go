// Package command is documented in command.go.
package command

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/internal/cli"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/model"
)

// operationRestore is the command restore and its operation in the records storage
// operation failed, revision not found and restore refused.
const operationRestore = "restore"

// The msg of the records of restore.
const (
	msgRestoreCompleted = "restore completed"
	msgRestoreFailed    = "restore failed"
	msgRestoreRefused   = "restore refused"
)

// restoreRequest is the invocation of restore with its effective directory and threads.
type restoreRequest struct {
	cli.Restore
	// dir is the absolute directory of the restore: --dir taken from the working
	// directory, or <global.restore_dir>/<revision> without it.
	dir string
	// threads is --threads, or storage.threads without it.
	threads int
}

// requestedRestore returns the request of restore of inv with the configuration c. The
// error is a relative --dir without the working directory; the request then keeps it
// relative.
func requestedRestore(inv cli.Invocation, c *config.Config) (restoreRequest, error) {
	r := restoreRequest{Restore: inv.Restore, dir: inv.Restore.Dir,
		threads: c.Storage.Threads}
	if r.ThreadsSet {
		r.threads = r.Threads
	}
	if r.dir == "" {
		r.dir = filepath.Join(c.Global.RestoreDir, strconv.Itoa(r.Revision))
		return r, nil
	}
	abs, err := filepath.Abs(r.dir)
	if err != nil {
		return r, fmt.Errorf("resolve --dir %q: %w", r.dir, err)
	}
	r.dir = abs
	return r, nil
}

// attrs returns the fields of restore in the record command.
func (r restoreRequest) attrs() []any {
	// An empty array in JSON means no patterns, not a missing value.
	patterns := append([]string{}, r.Patterns...)
	return []any{"revision", r.Revision, "dir", r.dir, "overwrite", r.Overwrite,
		"delete", r.Delete, "ignore_owner", r.IgnoreOwner, "hash", r.Hash,
		"persist", r.Persist, "threads", r.threads, "patterns", patterns}
}

// counts returns the fields of the records restore completed and restore failed.
func (r restoreRequest) counts(result *dup.RestoreResult) []any {
	return []any{"revision", r.Revision, "dir", r.dir, "files", result.Files,
		"bytes", result.Bytes, "failed_files", result.Failed,
		"duration_ms", result.Duration.Milliseconds()}
}

// restore runs the command restore with the storage without the run lock: the revision
// of r goes to r.dir with the bar of backup. The session opens with global.copy_dir,
// which guards the restore, and with enough threads for r.threads. Success is the
// record restore completed with the exit code 0; files that the restore has not
// restored are the record restore failed with the same fields and error, and the exit
// code 6. A forbidden directory and a directory with an entry without --overwrite are
// the record restore refused, a revision that the storage lacks is the record revision
// not found, both with the exit code 2; any other failure is reported by failed. A
// cancellation after the result gives the exit code 4.
func (sr storageRun) restore(ctx context.Context, r restoreRequest) int {
	c := sr.loaded.Config
	sr.operation = operationOpen
	sr.read = true
	sr.options = []dup.SessionOption{dup.WithCopyDir(c.Global.CopyDir),
		dup.WithThreads(max(c.Storage.Threads, r.threads))}
	if sr.progress != nil {
		sr.options = append(sr.options, withProgress(sr.progress, c.Global.Progress...))
	}
	return sr.run(ctx, func(ctx context.Context, session *dup.Session) int {
		result, err := session.Restore(ctx, r.Revision, r.dir,
			dup.WithPatterns(r.Patterns...), dup.WithOverwrite(r.Overwrite),
			dup.WithDelete(r.Delete), dup.WithIgnoreOwner(r.IgnoreOwner),
			dup.WithHash(r.Hash), dup.WithPersist(r.Persist),
			dup.WithRestoreThreads(r.threads))
		if err != nil && !errors.Is(err, dup.ErrFilesNotRestored) {
			return sr.failed(ctx, stepFailure{operation: operationRestore,
				session: session, err: err})
		}
		attrs := r.counts(result)
		if err != nil {
			sr.logger.Error(msgRestoreFailed,
				append(attrs, "error", session.ErrorText(err))...)
		} else {
			sr.logger.Info(msgRestoreCompleted, attrs...)
		}
		switch {
		case ctx.Err() != nil:
			return model.ExitInterrupted
		case err != nil:
			return model.ExitVerify
		}
		return model.ExitOK
	})
}
