// cspell:ignore duplicacy

// Package dup is documented in log.go.
package dup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	duplicacy "duplicacy.invalid/v3/src"
)

// The operations of the reads of the revisions.
const (
	opRevisions = "list revisions"
	opFiles     = "list files"
)

// logIDSnapshotNotExist is the log ID of the Exception of a download of a revision that
// the storage lacks.
const logIDSnapshotNotExist = "SNAPSHOT_NOT_EXIST"

// ErrRevisionNotFound is the error of Session.Files for a revision that the storage
// lacks.
var ErrRevisionNotFound = errors.New("revision is not found")

// Revision is a revision of the snapshot ID of the session.
type Revision struct {
	Number int       // number of the revision
	Time   time.Time // start time of the backup that created the revision
	Tag    string    // tag of the revision; empty without one
	Files  int64     // number of the files of the revision; 0 without the metadata
	Bytes  int64     // total size of the files of the revision; 0 without the metadata
}

// File is an entry of a revision: a file, a directory or a symbolic link.
type File struct {
	Path string      // path relative to the copy directory; a directory ends with /
	Size int64       // size of the entry
	Time time.Time   // modification time of the entry
	Mode fs.FileMode // permissions and type bits, such as fs.ModeDir
}

// revisionNotFoundError is the error of Session.Files for a revision that the storage
// lacks: it is ErrRevisionNotFound and the *Error of SNAPSHOT_NOT_EXIST for errors.Is
// and errors.As.
type revisionNotFoundError struct {
	err      *Error
	revision int
}

func (e *revisionNotFoundError) Error() string {
	return fmt.Sprintf("%s: revision %d is not found", e.err.Op, e.revision)
}

func (e *revisionNotFoundError) Unwrap() []error {
	return []error{ErrRevisionNotFound, e.err}
}

// readAttempts runs f, a read of the storage, as the operation op with the retries of
// the session: every attempt is a new operate; an attempt that fails with a transient
// error is retried as the attempts of Open are, and a permanent error is returned at
// once. A done ctx stops the wait between the attempts and the next attempts. When ctx
// is done before the attempts end, the error wraps op and ctx.Err(), also when f has
// completed or has failed with an error of the storage, which is dropped then as Open
// drops it.
func (s *Session) readAttempts(
	ctx context.Context, op string, f func(*duplicacy.BackupManager) error,
) error {
	err := s.retryAttempts(ctx, attemptRun{operation: op, run: func() error {
		return s.operate(ctx, &work{op: op, c: newCollector(), f: f})
	}})
	if err == nil {
		// A listing that the end of ctx cut short may look complete.
		err = ctx.Err()
	}
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
		// retryAttempts gives the error of a done ctx as it is.
		return fmt.Errorf("%s: %w", op, err)
	}
	return err
}

// Revisions returns the revisions of the snapshot ID of the session in the ascending
// order of their numbers, with the number of the files and their total size from the
// metadata of every snapshot, as the result of Backup has them; a storage without
// revisions gives none. A revision that the listing holds but the storage lacks by its
// download, such as one that a prune of another process has deleted, is left out. The
// read needs no copy directory; the listing creates the directory of the snapshot ID in
// the storage when it is missing, as duplicacy does. Transient errors of the storage are
// retried as the attempts of Open are, and every attempt reads all the revisions again.
// A done ctx stops the read before the next revision with an error that wraps
// ctx.Err(). Revisions, Files, Backup, Prune and Close of a session must not run at the
// same time.
func (s *Session) Revisions(ctx context.Context) ([]Revision, error) {
	id := s.preference.SnapshotID
	var revisions []Revision
	err := s.readAttempts(ctx, opRevisions, func(manager *duplicacy.BackupManager) error {
		revisions = nil
		numbers, err := manager.SnapshotManager.ListSnapshotRevisions(id)
		if err != nil {
			return err
		}
		for _, number := range numbers {
			if err := ctx.Err(); err != nil {
				return err
			}
			var snapshot *duplicacy.Snapshot
			err := s.call(opRevisions, func() {
				snapshot = manager.SnapshotManager.DownloadSnapshot(id, number)
			})
			e, ok := errors.AsType[*Error](err)
			if ok && e.LogID == logIDSnapshotNotExist {
				continue
			}
			if err != nil {
				return err
			}
			revisions = append(revisions, Revision{
				Number: number,
				Time:   time.Unix(snapshot.StartTime, 0),
				Tag:    snapshot.Tag,
				Files:  snapshot.NumberOfFiles,
				Bytes:  snapshot.FileSize,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return revisions, nil
}

// Files returns the entries of the revision of the snapshot ID of the session in the
// order of the snapshot: the files, the directories, whose paths end with /, and the
// symbolic links, with the paths relative to the copy directory. A revision below 1 is
// an error before the storage is read, and a revision that the storage lacks gives
// ErrRevisionNotFound, which is the *Error of SNAPSHOT_NOT_EXIST as well. The read needs
// no copy directory; it downloads the metadata chunks of the revision with a chunk
// operator of its own, which is stopped before Files returns. Transient errors of the
// storage are retried as the attempts of Open are, and every attempt reads the whole
// list again. A done ctx stops the read before the next entry with an error that wraps
// ctx.Err(). Revisions, Files, Backup, Prune and Close of a session must not run at the
// same time. The download of the revision creates the directory of the snapshot ID in
// the storage when it is missing, as duplicacy does.
func (s *Session) Files(ctx context.Context, revision int) ([]File, error) {
	if revision < 1 {
		return nil, fmt.Errorf("%s: revision must be at least 1, got %d", opFiles,
			revision)
	}
	id := s.preference.SnapshotID
	var files []File
	err := s.readAttempts(ctx, opFiles, func(manager *duplicacy.BackupManager) error {
		files = nil
		snapshot := manager.SnapshotManager.DownloadSnapshot(id, revision)
		return s.listFiles(ctx, snapshot, func(f File) { files = append(files, f) })
	})
	e, ok := errors.AsType[*Error](err)
	if ok && e.LogID == logIDSnapshotNotExist && ctx.Err() == nil {
		return nil, &revisionNotFoundError{err: e, revision: revision}
	}
	if err != nil {
		return nil, err
	}
	return files, nil
}

// listFiles passes the entries of snapshot to out. With an operator of one thread, which
// is stopped at the return, it downloads the lengths of the chunks, which the check of
// the entries of a snapshot of version 1 needs, and then the list of the files. A done
// ctx stops the listing with its error. A snapshot without the list of the files is an
// error when its metadata count files or bytes. A list shorter than the count is not:
// duplicacy counts a file that has become empty during the backup and does not list it.
func (s *Session) listFiles(
	ctx context.Context, snapshot *duplicacy.Snapshot, out func(File),
) error {
	// The sequence reader of duplicacy reads the first chunk of the list at once.
	if len(snapshot.FileSequence) == 0 {
		if snapshot.NumberOfFiles > 0 || snapshot.FileSize > 0 {
			return fmt.Errorf("snapshot has %d files of %d bytes and no list of them",
				snapshot.NumberOfFiles, snapshot.FileSize)
		}
		return nil
	}
	operator := duplicacy.CreateChunkOperator(s.config, s.storage, nil, false, false, 1,
		false)
	defer operator.Stop()
	if len(snapshot.LengthSequence) > 0 {
		var content []byte
		for _, hash := range snapshot.LengthSequence {
			if err := ctx.Err(); err != nil {
				return err
			}
			chunk := operator.Download(hash, 0, true)
			content = append(content, chunk.GetBytes()...)
			s.config.PutChunk(chunk)
		}
		if err := snapshot.LoadLengths(content); err != nil {
			return fmt.Errorf("load chunk lengths: %w", err)
		}
	}
	// The listing of a snapshot of version 0 downloads the whole list before the first
	// entry.
	if err := ctx.Err(); err != nil {
		return err
	}
	var ctxErr error
	snapshot.ListRemoteFiles(s.config, operator, func(entry *duplicacy.Entry) bool {
		if ctxErr = ctx.Err(); ctxErr != nil {
			return false
		}
		out(File{
			Path: entry.Path,
			Size: entry.Size,
			Time: time.Unix(entry.Time, 0),
			Mode: fs.FileMode(entry.Mode),
		})
		return true
	})
	return ctxErr
}
