// cspell:ignore rsync askpass

// Package files is documented in files.go.
package files

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/rsync"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// passphraseVar is the variable of the rsync process that the askpass program prints.
var passphraseVar = project.EnvPrefix + "FILES_KEY_PASSPHRASE"

// keyDirPrefix is the prefix of the temporary directory of the key files inside the
// state directory.
const keyDirPrefix = "files-"

// errNoTransport is the error of a run without the transport or the state directory
// of the target, which the runner always passes.
var errNoTransport = errors.New("files: the runtime has no transport or state directory")

// errNoStats is the error of the exit code 0 without the --stats output: rsync has copied
// nothing, or its output has changed, and the size of the copy is unknown.
var errNoStats = errors.New("files: rsync exited with 0 but printed no statistics")

// errNoResolver is the error of a run on a target with a key and without the secret
// resolver of the runtime.
var errNoResolver = errors.New("resolve key: the runtime has no secret resolver")

// Run copies the paths of the target into dst with rsync.
func (s *Source) Run(ctx context.Context, rt *source.Runtime, dst string) (
	*source.Report, error) {
	start := time.Now()
	if rt == nil || rt.Transport == nil || rt.StateDir == "" {
		return nil, errNoTransport
	}
	dst = filepath.Clean(dst)
	res, err := rsync.Run(ctx, s.options(rt, dst)...)
	if errors.Is(err, rsync.ErrNoStats) {
		return nil, errNoStats
	}
	if errors.Is(err, rsync.ErrNoResolver) {
		return nil, errNoResolver
	}
	if err != nil {
		return nil, err
	}
	return &source.Report{Bytes: res.Bytes, Files: res.Files, Warnings: res.Warnings,
		Duration: time.Since(start),
		Artifacts: []source.Artifact{{Path: dst, Kind: source.KindTree,
			Bytes: res.Bytes}}}, nil
}

// options returns the options of rsync.Run for a run into dst. The --partial-dir of the
// source stays after a failed run for the next one.
func (s *Source) options(rt *source.Runtime, dst string) []rsync.Option {
	codes := make(map[int]rsync.Reaction, len(s.exitCodes))
	for code, reaction := range s.exitCodes {
		codes[code] = rsync.Reaction(reaction)
	}
	partial := filepath.Join(rt.StateDir, "rsync-partial", rt.Target.Name, s.id)
	return []rsync.Option{
		rsync.WithPaths(s.paths...),
		rsync.WithDestination(dst),
		rsync.WithArgs(s.args...),
		rsync.WithProgram(s.rsync),
		rsync.WithRemoteProgram(s.rsyncPath),
		rsync.WithSudo(s.sudoOn(rt.Target)),
		rsync.WithExitCodes(codes),
		rsync.WithTarget(rt.Target),
		rsync.WithResolver(rt.Secrets),
		rsync.WithTransport(rt.Transport),
		rsync.WithStateDir(rt.StateDir),
		rsync.WithPartialDir(partial),
		rsync.WithKeyDirPrefix(keyDirPrefix),
		rsync.WithPassphraseVar(passphraseVar),
		rsync.WithLogger(rt.Logger()),
	}
}

// sudoOn returns whether rsync runs on the data side of the target under sudo.
func (s *Source) sudoOn(target config.TargetSettings) bool {
	if s.sudo != nil {
		return *s.sudo
	}
	return target.Sudo
}
