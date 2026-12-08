// cspell:ignore basebackup pgbasebackup pgconn tablespaces

// Package pgbasebackup is documented in pgbasebackup.go.
package pgbasebackup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/unpack"
)

// Names of run_on: local: the directory of the copy in the directory of the source and
// the archive of WAL that pg_basebackup writes into it with -X stream.
const (
	localName = "basebackup"
	walTar    = "pg_wal.tar"
)

// spaceTar matches the name of the archive <oid>.tar of an extra tablespace.
var spaceTar = regexp.MustCompile(`^[0-9]+\.tar$`)

// runLocal takes the copy with run_on: local. It checks first that pg_basebackup of the
// host of mega-doub is not older than the server; then the program writes its archives
// through the tunnel of place into the part of the directory dst/basebackup, and with
// unpack they become the data directory base in it. The directory replaces the previous
// one only after the program and the checks succeed; then the artifacts base.tar and
// base of run_on: target go away.
func (s *Source) runLocal(ctx context.Context, log *slog.Logger, place *pgconn.Place,
	dst string) (*source.Report, error) {
	if err := place.CheckClientVersion(ctx, program); err != nil {
		return nil, err
	}
	opts := []dump.Option{dump.WithKind(source.KindTree), dump.WithDir()}
	if s.unpack {
		opts = append(opts, s.checks(func(p dump.Probe) (members, error) {
			return dirMembers(filepath.Join(p.Path, dirName))
		})...)
	} else {
		opts = append(opts, s.archiveChecks()...)
	}
	w, err := dump.Create(filepath.Join(dst, localName), opts...)
	if err != nil {
		return nil, fmt.Errorf("create %s: %w", localName, err)
	}
	files, err := s.takeLocal(ctx, log, place, w.Part())
	if err != nil {
		_ = w.Abort()
		return nil, err
	}
	art, err := w.Commit(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", localName, err)
	}
	report := &source.Report{Artifacts: []source.Artifact{art}, Bytes: art.Bytes,
		Files: files}
	removeOther(log, report, dst, fileName)
	removeOther(log, report, dst, dirName)
	return report, nil
}

// localArgv returns the arguments of pg_basebackup with run_on: local: the archives go
// into the directory part, then args. The option -w keeps the program from waiting for
// a password on the terminal.
func (s *Source) localArgv(part string) []string {
	argv := []string{"-D", part, "-F", "t", "-X", s.walMethod, "-c", s.checkpoint, "-w"}
	return append(argv, s.args...)
}

// takeLocal runs pg_basebackup into the empty directory part and, with unpack, unpacks
// its archives there. It returns the number of regular files of the copy. An error of
// the program comes as it is.
func (s *Source) takeLocal(ctx context.Context, log *slog.Logger, place *pgconn.Place,
	part string) (int64, error) {
	cmd, err := place.Command(ctx, program, pgconn.WithArgs(s.localArgv(part)...))
	if err != nil {
		return 0, err
	}
	stdout := &lineWriter{fn: func(line string) {
		log.Debug("postgres output", "program", program, "stream", "stdout", "line", line)
	}}
	stderr := &lineWriter{fn: func(line string) {
		log.Info("postgres output", "program", program, "stream", "stderr", "line", line)
	}}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = place.Transport().Run(ctx, cmd)
	stdout.flush()
	stderr.flush()
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(part)
	if err != nil {
		return 0, err
	}
	if !s.unpack {
		return regularFiles(entries), nil
	}
	if oids := tablespaces(entries); len(oids) > 0 {
		return 0, fmt.Errorf("unpack is not supported with tablespaces: %s",
			strings.Join(oids, ", "))
	}
	return unpackLocal(ctx, part)
}

// regularFiles returns the number of regular files among the entries.
func regularFiles(entries []fs.DirEntry) int64 {
	var n int64
	for _, e := range entries {
		if e.Type().IsRegular() {
			n++
		}
	}
	return n
}

// tablespaces returns the oids of the archives of extra tablespaces among the entries,
// in their order.
func tablespaces(entries []fs.DirEntry) []string {
	var oids []string
	for _, e := range entries {
		if spaceTar.MatchString(e.Name()) {
			oids = append(oids, strings.TrimSuffix(e.Name(), ".tar"))
		}
	}
	return oids
}

// unpackLocal unpacks base.tar of the directory part into part/base and pg_wal.tar, when
// it is there, into part/base/pg_wal, which already holds the directories of base.tar.
// Then it moves backup_manifest into part/base and removes the archives. It returns the
// number of regular files in part/base.
func unpackLocal(ctx context.Context, part string) (int64, error) {
	base := filepath.Join(part, dirName)
	if err := os.Mkdir(base, 0o700); err != nil {
		return 0, err
	}
	files, err := unpackFile(ctx, filepath.Join(part, fileName), unpack.WithDir(base))
	if err != nil {
		return 0, err
	}
	walFiles, err := unpackFile(ctx, filepath.Join(part, walTar),
		unpack.WithDir(filepath.Join(base, walDir)), unpack.WithMerge())
	if err != nil {
		return 0, err
	}
	files += walFiles
	err = os.Rename(filepath.Join(part, manifestName), filepath.Join(base, manifestName))
	switch {
	case err == nil:
		files++
	case !errors.Is(err, fs.ErrNotExist):
		return 0, err
	}
	for _, name := range []string{fileName, walTar} {
		err := os.Remove(filepath.Join(part, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
	}
	return files, nil
}

// unpackFile unpacks the archive file with the options and returns the number of the
// regular files it wrote; a missing archive writes nothing, and the checks of the copy
// find what is missing.
func unpackFile(ctx context.Context, file string, opts ...unpack.Option) (int64, error) {
	f, err := os.Open(file)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	st, err := unpack.Tar(ctx, f, opts...)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", filepath.Base(file), err)
	}
	return st.Files, nil
}

// archiveChecks returns the checks of the copy of run_on: local without unpack: base.tar,
// backup_manifest and, with -X stream, pg_wal.tar are regular files in it.
func (s *Source) archiveChecks() []dump.Option {
	names := []string{fileName, manifestName}
	if s.walMethod == walStream {
		names = append(names, walTar)
	}
	opts := make([]dump.Option, 0, len(names))
	for _, name := range names {
		opts = append(opts, dump.WithCheck(name, func(p dump.Probe) error {
			fi, err := os.Lstat(filepath.Join(p.Path, name))
			if errors.Is(err, fs.ErrNotExist) || (err == nil && !fi.Mode().IsRegular()) {
				return fmt.Errorf("%s is missing", name)
			}
			return err
		}))
	}
	return opts
}
