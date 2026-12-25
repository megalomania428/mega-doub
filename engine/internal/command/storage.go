// cspell:ignore duplicacy

// Package command is documented in command.go.
package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/lock"
	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// The msg of the records of a run with the storage.
const (
	msgLockBusy           = "another run is in progress"
	msgLockFailed         = "lock failed"
	msgLockReleaseFailed  = "lock release failed"
	msgOperationFailed    = "storage operation failed"
	msgRevisionNotFound   = "revision not found"
	msgInitialized        = "storage initialized"
	msgAlreadyInitialized = "storage already initialized"
)

// operationInit is the operation of the command init in the record storage operation
// failed.
const operationInit = "init"

// openSession opens the session of a run, a variable of the package for its tests.
var openSession = dup.Open

// withProgress is the option of the bar of backup and restore, a variable of the
// package for its tests.
var withProgress = dup.WithProgress

// storageRun is a run of a command with the storage of the configuration: it takes the
// run lock of global.state_dir, prepares the run, opens the session of duplicacy and
// runs the work of the command with the session. resolver is the resolver of the run
// with the secrets of the configuration in its cache, operation names the opening of the
// session in the record storage operation failed, options follow the options of the
// configuration, such as dup.WithInit, progress is the writer of the bar of backup and
// restore, nil without a bar, and prepare is the step of the command between the lock
// and the opening, nil without one, which returns the exit code: 0 lets the run go on.
type storageRun struct {
	logger    *slog.Logger
	loaded    *config.Loaded
	resolver  secret.Resolver
	operation string
	options   []dup.SessionOption
	progress  io.Writer
	prepare   func(context.Context) int
	// read is a run of a command that reads the storage: it takes no run lock and opens
	// the session without global.copy_dir, which a command that needs it adds to options.
	read bool
	// newTransport, newSource and configureMongo are the transport factory, the source
	// builder and the setup of mongo-tools of backup, see Deps.
	newTransport   TransportFactory
	newSource      source.Builder
	configureMongo func(*slog.Logger)
	// acceptExpensive is the flag --accept-large-expensive-downloads of backup, which
	// lets its checks run the expensive levels, and started is the start of the command
	// backup, the time of the successes of its checks in check.json.
	acceptExpensive bool
	started         time.Time
}

// stepFailure is a failed step of a run with the storage: the operation of the record,
// the error, the open session of the step, nil for the opening of the session, and the
// field check_level of a level of the checks of backup, empty for other steps; the
// secrets of the session are replaced with *** in the text of the error.
type stepFailure struct {
	operation string
	err       error
	session   *dup.Session
	level     string
}

// run runs work with the open session of the storage under the run lock, without it for
// a read run, and returns the code of work. The secrets of the storage come again from
// the cache of the resolver, then acquire takes the lock before the session opens. Then
// prepare runs when it is set, and its code other than 0 ends the run. A
// storage without a config, dup.ErrNotInitialized in the error of the opening, is the
// record of notInitialized with the exit code 3; another failure to open the session is
// reported by failed with the operation of the run. The session is closed and then the
// lock is released on every return after the lock is taken; a failure to release it is
// the warning lock release failed with the fields lock and error and keeps the code.
func (sr storageRun) run(
	ctx context.Context, work func(context.Context, *dup.Session) int,
) int {
	opts, err := sr.sessionOptions(ctx)
	if err != nil {
		return sr.failed(ctx, stepFailure{operation: sr.operation, err: err})
	}
	if !sr.read {
		l, code := sr.acquire()
		if code != model.ExitOK {
			return code
		}
		defer sr.release(l)
	}
	if sr.prepare != nil {
		if code := sr.prepare(ctx); code != model.ExitOK {
			return code
		}
	}
	session, err := openSession(ctx, opts...)
	if err != nil {
		return sr.openFailed(ctx, err)
	}
	defer session.Close()
	return work(ctx, session)
}

// acquire takes the run lock of global.state_dir and returns it with the exit code 0. A
// lock held by another run is the record another run is in progress with the fields lock
// and pid, any other failure to take it is the record lock failed with the fields lock
// and error; both return nil and the exit code 3.
func (sr storageRun) acquire() (*lock.Lock, int) {
	stateDir := sr.loaded.Config.Global.StateDir
	l, err := lock.Acquire(stateDir)
	if err != nil {
		if busy, ok := errors.AsType[*lock.BusyError](err); ok {
			sr.logger.Error(msgLockBusy, "lock", busy.Path, "pid", busy.PID)
		} else {
			sr.logger.Error(msgLockFailed, "lock", lock.Path(stateDir), "error", err.Error())
		}
		return nil, model.ExitStorage
	}
	return l, model.ExitOK
}

// openFailed logs the failure of the open of the session: the record of notInitialized
// for a storage that is not initialized, otherwise the record of the failed operation.
// It returns the exit code.
func (sr storageRun) openFailed(ctx context.Context, err error) int {
	if errors.Is(err, dup.ErrNotInitialized) {
		return sr.notInitialized()
	}
	return sr.failed(ctx, stepFailure{operation: sr.operation, err: err})
}

// sessionOptions returns the options of the session: the directories of global and the
// settings of storage, the password and the keys with their values from the resolver,
// the logger, the retries of global.retry with the overrides from the environment, and
// then the options of the run. The values come from the cache of the resolver, so only a
// done ctx fails them; a key with an empty reference is left out, as config.Refs leaves
// it out.
func (sr storageRun) sessionOptions(ctx context.Context) ([]dup.SessionOption, error) {
	c := sr.loaded.Config
	password, err := sr.resolver.Resolve(ctx, c.Storage.Password)
	if err != nil {
		return nil, fmt.Errorf("resolve storage.password: %w", err)
	}
	keys := make(map[string]string, len(c.Storage.Keys))
	for name, ref := range c.Storage.Keys {
		if ref == "" {
			continue
		}
		value, err := sr.resolver.Resolve(ctx, ref)
		if err != nil {
			return nil, fmt.Errorf("resolve storage.keys.%s: %w", name, err)
		}
		keys[name] = value.Reveal()
	}
	opts := []dup.SessionOption{
		dup.WithStateDir(c.Global.StateDir),
		dup.WithStorageName(c.Storage.Name),
		dup.WithURL(c.Storage.URL),
		dup.WithSnapshotID(c.Storage.SnapshotID),
		dup.WithPassword(password.Reveal()),
		dup.WithKeys(keys),
		dup.WithLogger(sr.logger),
		dup.WithRetry(sr.loaded.Retry),
	}
	if !sr.read {
		opts = append(opts, dup.WithCopyDir(c.Global.CopyDir))
	}
	return append(opts, sr.options...), nil
}

// failed reports the failure f of a step and returns the exit code. An error for which
// errors.Is tells context.Canceled or context.DeadlineExceeded with ctx done gives the
// exit code 4 without a record: timeLimit.run or cli.Execute report the stop. Any other
// error, also one that tells context.DeadlineExceeded while ctx is not done, such as a
// timeout of one attempt, is the record storage operation failed with the fields
// operation, check_level when the step has a level, id, the log ID of duplicacy when
// the error holds a *dup.Error, and error, the full text of the error with the secrets
// replaced with ***, and the exit code 3. An
// error that is dup.ErrRevisionNotFound is the record revision not found with the same
// fields and the exit code 2, and so is the record restore refused for an error that is
// dup.ErrForbiddenDir or dup.ErrDirNotEmpty.
func (sr storageRun) failed(ctx context.Context, f stepFailure) int {
	if ctx.Err() != nil && (errors.Is(f.err, context.Canceled) ||
		errors.Is(f.err, context.DeadlineExceeded)) {
		return model.ExitInterrupted
	}
	text := dup.ErrorText(f.err)
	if f.session != nil {
		text = f.session.ErrorText(f.err)
	}
	attrs := []any{"operation", f.operation}
	if f.level != "" {
		attrs = append(attrs, "check_level", f.level)
	}
	if e, ok := errors.AsType[*dup.Error](f.err); ok {
		attrs = append(attrs, "id", e.LogID)
	}
	attrs = append(attrs, "error", text)
	if errors.Is(f.err, dup.ErrRevisionNotFound) {
		sr.logger.Error(msgRevisionNotFound, attrs...)
		return model.ExitConfig
	}
	if errors.Is(f.err, dup.ErrForbiddenDir) || errors.Is(f.err, dup.ErrDirNotEmpty) {
		sr.logger.Error(msgRestoreRefused, attrs...)
		return model.ExitConfig
	}
	sr.logger.Error(msgOperationFailed, attrs...)
	return model.ExitStorage
}

// release releases the run lock l; a failure is the warning lock release failed.
func (sr storageRun) release(l *lock.Lock) {
	if err := l.Release(); err != nil {
		sr.logger.Warn(msgLockReleaseFailed, "lock",
			lock.Path(sr.loaded.Config.Global.StateDir), "error", err.Error())
	}
}

// initialized is the work of the command init with the open session: the record storage
// initialized when this opening has created the config of the storage, the record
// storage already initialized otherwise, both with the fields instance and storage, the
// URL of the storage without the password of its user information, and the exit code 0.
func (sr storageRun) initialized(_ context.Context, session *dup.Session) int {
	msg := msgAlreadyInitialized
	if session.Created() {
		msg = msgInitialized
	}
	c := sr.loaded.Config
	sr.logger.Info(msg, "instance", c.Global.Instance, "storage",
		config.Redact(c).Storage.URL)
	return model.ExitOK
}
