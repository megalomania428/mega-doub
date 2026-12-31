// cspell:ignore rsync askpass

// Package rsync copies the paths of a target into a local directory with the rsync
// program of the system: the command for the local and the ssh targets, the key and the
// askpass program of OpenSSH, the partial directory, the statistics and the reactions
// to the exit codes. The caller passes every value, the package has no configuration.
package rsync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Reaction is the reaction to a non-zero exit code of rsync.
type Reaction string

// The reactions to a non-zero exit code; an exit code without one is an error.
const (
	ReactionOK    Reaction = "ok"
	ReactionWarn  Reaction = "warn"
	ReactionError Reaction = "error"
)

// ErrNoStats is the error of the exit code 0 without the --stats output: rsync has
// copied nothing, or its output has changed, and the size of the copy is unknown.
var ErrNoStats = errors.New("rsync exited with 0 but printed no statistics")

// ErrNoResolver is the error of a run on an ssh target with a key and without the
// resolver of secrets.
var ErrNoResolver = errors.New("rsync: the secret resolver is required for the key")

// Result is the result of a successful run. The statistics are zero when rsync printed
// none, which only an exit code with the reaction ok or warn allows, and the last
// warning says so.
type Result struct {
	// Files is the number of regular files, the reg field of Number of files.
	Files            int64
	TransferredFiles int64
	Bytes            int64
	TransferredBytes int64
	// Warnings are the warnings of the run in the order they came.
	Warnings []string
}

// Option sets a parameter of Run.
type Option func(*options)

// options are the parameters of Run.
type options struct {
	paths         []string
	dst           string
	args          []string
	program       string
	remoteProgram string
	sudo          bool
	exitCodes     map[int]Reaction
	target        config.TargetSettings
	resolver      secret.Resolver
	transport     transport.Transport
	stateDir      string
	partialDir    string
	keyDirPrefix  string
	passphraseVar string
	logger        *slog.Logger
}

// WithPaths sets the absolute paths on the target in the rsync format; /./ marks where
// -R cuts.
func WithPaths(paths ...string) Option {
	return func(o *options) { o.paths = slices.Clone(paths) }
}

// WithDestination sets the local directory of the copy; Run makes a relative one
// absolute against the physical working directory, with the symbolic links resolved.
func WithDestination(dir string) Option {
	return func(o *options) { o.dst = dir }
}

// WithArgs sets the options of rsync of the operator. Run does not check them: the
// caller checks them with CheckArgs beforehand.
func WithArgs(args ...string) Option {
	return func(o *options) { o.args = slices.Clone(args) }
}

// WithProgram sets the local rsync program.
func WithProgram(path string) Option {
	return func(o *options) { o.program = path }
}

// WithRemoteProgram sets the rsync program on an ssh target.
func WithRemoteProgram(path string) Option {
	return func(o *options) { o.remoteProgram = path }
}

// WithSudo runs rsync on the data side under sudo -n; the sudo of the target settings
// does not apply.
func WithSudo(sudo bool) Option {
	return func(o *options) { o.sudo = sudo }
}

// WithExitCodes sets the reactions to the non-zero exit codes of rsync.
func WithExitCodes(codes map[int]Reaction) Option {
	return func(o *options) { o.exitCodes = maps.Clone(codes) }
}

// WithTarget sets the settings of the target: its transport, host, port, user, auth,
// key, key passphrase, known_hosts and connect_timeout.
func WithTarget(target config.TargetSettings) Option {
	return func(o *options) { o.target = target }
}

// WithResolver sets the resolver of the key and its passphrase. Run without it on an
// ssh target with a key returns ErrNoResolver.
func WithResolver(r secret.Resolver) Option {
	return func(o *options) { o.resolver = r }
}

// WithTransport sets the transport of the target: it runs rsync on a local target and
// the remote rsync --version on an ssh target.
func WithTransport(t transport.Transport) Option {
	return func(o *options) { o.transport = t }
}

// WithStateDir sets the state directory: rsync keeps it out of the copy on a local
// target, the key files live in it. Run makes a relative one absolute against the
// physical working directory, as it does with the partial directory.
func WithStateDir(dir string) Option {
	return func(o *options) { o.stateDir = dir }
}

// WithPartialDir sets the --partial-dir of the run, which Run owns: it creates the
// directory with 0700 and removes it with its content after a successful run. The
// directory must lie inside the directory rsync-partial of the state directory, which
// holds only the partial files of rsync, and must not hold the destination or lie
// inside it.
func WithPartialDir(dir string) Option {
	return func(o *options) { o.partialDir = dir }
}

// WithKeyDirPrefix sets the prefix of the temporary directory of the key files, without
// a path separator, an asterisk and NUL.
func WithKeyDirPrefix(prefix string) Option {
	return func(o *options) { o.keyDirPrefix = prefix }
}

// WithPassphraseVar sets the variable of the rsync process that the askpass program
// prints, the passphrase of the key: a variable name of sh with the prefix MEGA_DOUB_,
// which rsync, OpenSSH and the askpass program do not read, so that the value replaces
// none of their variables.
func WithPassphraseVar(name string) Option {
	return func(o *options) { o.passphraseVar = name }
}

// WithLogger sets the logger of the records of rsync; without it they are discarded.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) { o.logger = l }
}

// The sides of the rsync version records.
const (
	sideLocal  = "local"
	sideRemote = "remote"
)

// Run copies the paths of the target into the destination with rsync. The paths, the
// destination, the program, the target with the transport local or ssh, the transport,
// the state and the partial directories are required, the remote program on an ssh
// target; the zero values get no defaults. The resolver and the prefix of the key
// directory are required when Run writes the key, the passphrase variable when the key
// has a passphrase. A missing or wrong option of these is an error before rsync and
// before any change on the disk. The arguments of WithArgs are not checked: the caller
// checks them with CheckArgs. While rsync of a previous run still writes into the copy of
// the source, Run returns *BusyError before rsync.
func Run(ctx context.Context, opts ...Option) (*Result, error) {
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if err := o.validate(); err != nil {
		return nil, err
	}
	// The exclusions and the checks of the directories compare absolute paths.
	wd, err := physicalWorkDir(o.dst, o.stateDir, o.partialDir)
	if err != nil {
		return nil, fmt.Errorf("rsync: %w", err)
	}
	for _, dir := range []*string{&o.dst, &o.stateDir, &o.partialDir} {
		if !filepath.IsAbs(*dir) {
			*dir = filepath.Join(wd, *dir)
		}
	}
	j := &job{o: o, log: o.logger, dst: filepath.Clean(o.dst),
		ssh: o.target.Transport == "ssh", local: o.transport,
		partial: filepath.Clean(o.partialDir)}
	if j.log == nil {
		j.log = slog.New(slog.DiscardHandler)
	}
	if j.ssh {
		local := transport.NewLocal()
		defer func() { _ = local.Close() }()
		j.local = local
	}
	if j.exclude, err = j.excludes(); err != nil {
		return nil, err
	}
	if err := j.checkPartial(); err != nil {
		return nil, err
	}
	if err := j.hold(ctx); err != nil {
		return nil, err
	}
	defer j.release()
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
	return j.result(), nil
}

// physicalWorkDir returns the working directory with the symbolic links resolved, which
// the relative paths of dirs are joined to, as the kernel resolves them; "" when all
// paths are absolute.
func physicalWorkDir(dirs ...string) (string, error) {
	if !slices.ContainsFunc(dirs, func(d string) bool { return !filepath.IsAbs(d) }) {
		return "", nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(wd)
}

// validate checks the required options and the options of the key.
func (o *options) validate() error {
	t := o.target
	key := t.Transport == "ssh" && slices.Contains(t.Auth, "key") && t.Key != ""
	switch {
	case t.Transport != "local" && t.Transport != "ssh":
		return fmt.Errorf("rsync: the transport of the target %q must be local or ssh",
			t.Transport)
	case len(o.paths) == 0:
		return errors.New("rsync: the paths are required")
	case o.dst == "":
		return errors.New("rsync: the destination is required")
	case o.program == "":
		return errors.New("rsync: the program is required")
	case o.target.Transport == "ssh" && o.remoteProgram == "":
		return errors.New("rsync: the remote program is required on an ssh target")
	case o.transport == nil:
		return errors.New("rsync: the transport is required")
	case o.stateDir == "":
		return errors.New("rsync: the state directory is required")
	case o.partialDir == "":
		return errors.New("rsync: the partial directory is required")
	case key && o.resolver == nil:
		return ErrNoResolver
	case key && (o.keyDirPrefix == "" || strings.ContainsAny(o.keyDirPrefix,
		string(os.PathSeparator)+"*\x00")):
		return fmt.Errorf("rsync: the prefix of the key directory %q must be non-empty "+
			"and without a path separator, an asterisk and NUL", o.keyDirPrefix)
	case key && t.KeyPassphrase != "" && !passphraseName(o.passphraseVar):
		return fmt.Errorf("rsync: the passphrase variable %q is not a variable name "+
			"with the prefix %s", o.passphraseVar, passphrasePrefix)
	}
	// The exclusions of the state directory and the copy match absolute paths only.
	for _, p := range o.paths {
		if !strings.HasPrefix(p, "/") {
			return fmt.Errorf("rsync: the path %q must be absolute", p)
		}
	}
	return nil
}
