// cspell:ignore cctx fsynclock mongoconn mongofsync rctx

// Package mongofsync is documented in mongofsync.go.
package mongofsync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// releaseTimeout limits fsyncUnlock and the disconnection of Thaw and of the release
// after a failed Freeze, which run without the cancellation of their context: the lock
// is released whatever the context is.
const releaseTimeout = time.Minute

// recoverTimeout limits Recover, which runs without the cancellation of its context as
// well: an interrupted Freeze leaves a waiting fsyncLock, and fsyncUnlock waits for it,
// up to 90 seconds of forBackup.
const recoverTimeout = 2 * time.Minute

// Codes of the replies of the server.
const (
	// codeIllegalOperation is the code of fsyncUnlock on a server without the lock.
	codeIllegalOperation = 20
	// codeUnauthorized is the code of a command that the role of the user does not allow.
	codeUnauthorized = 13
	// codeLockTimeout is the code of fsyncLock with forBackup that did not get the
	// lock in time.
	codeLockTimeout = 24
)

// The commands of the provider. fsyncLock goes with forBackup: the server then gives up
// waiting for the lock after 90 seconds and leaves no lock, while a plain fsyncLock
// takes it whenever the writes end, even after the client is gone.
var (
	lockCommand = bson.D{{Key: "fsync", Value: 1}, {Key: "lock", Value: true},
		{Key: "forBackup", Value: true}}
	unlockCommand  = bson.D{{Key: "fsyncUnlock", Value: 1}}
	currentCommand = bson.D{{Key: "currentOp", Value: 1}, {Key: "$ownOps", Value: true}}
)

// minVersion is the oldest version of the server that honors forBackup: 7.0.0 and 7.0.1
// ignore it, and fsyncLock waits there without the limit of 90 seconds.
var minVersion = [3]int{7, 0, 2}

// versionPattern takes major.minor.patch from the start of a version, ignoring a suffix
// such as -rc0.
var versionPattern = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)`)

// errReleased is the error of Thaw when the lock was gone before it: the window was not
// protected.
var errReleased = errors.New("fsync lock was released before thaw")

// commandCode returns the code of the reply of the server in an error of a command; the
// tests replace it.
var commandCode = mongoconn.CommandCode

// checkVersion returns an error when version is older than minVersion or is not a
// version.
func checkVersion(version string) error {
	m := versionPattern.FindStringSubmatch(version)
	if m == nil {
		return fmt.Errorf("cannot read the version %q of the mongo server", version)
	}
	for i, want := range minVersion {
		got, err := strconv.Atoi(m[i+1])
		if err != nil {
			return fmt.Errorf("cannot read the version %q of the mongo server: %w",
				version, err)
		}
		if got > want {
			return nil
		}
		if got < want {
			return fmt.Errorf("mongo server version %s is not supported: "+
				"mongo-fsynclock needs 7.0.2 or newer", version)
		}
	}
	return nil
}

// server is what the freezer uses of mongoconn.Server; the tests replace it.
type server interface {
	Version(ctx context.Context) (string, error)
	RunAdmin(ctx context.Context, cmd bson.D, out any) error
	Close(ctx context.Context) error
}

// opener opens the server of the fields.
type opener func(ctx context.Context) (server, error)

// serverOpener returns the opener of the fields c through the transport of the target.
// A server whose resolved connection string names more than one server is closed and
// is an error.
func serverOpener(c mongoconn.Config, target transport.Transport, res secret.Resolver,
	log *slog.Logger) opener {
	return func(ctx context.Context) (server, error) {
		srv, err := c.Open(ctx, mongoconn.WithTransport(target),
			mongoconn.WithSecrets(res), mongoconn.WithLogger(log))
		if err != nil {
			return nil, err
		}
		if connProblem(srv.Tool().ConnString) != "" {
			closeServer(ctx, srv)
			return nil, errNotOneServer
		}
		return srv, nil
	}
}

// lockReply is the part of the reply of fsyncLock that the provider reads.
type lockReply struct {
	LockCount int64 `bson:"lockCount"`
}

// currentReply is the part of the reply of currentOp that the provider reads: the
// server sets fsyncLock while its count of fsyncLock is above zero.
type currentReply struct {
	FsyncLock bool `bson:"fsyncLock"`
}

// freezer is the provider of a configuration. The mutex is held for a whole call.
type freezer struct {
	// open opens the server; the tests replace it.
	open opener

	mu sync.Mutex
	// frozen is set by a successful Freeze, which leaves its server in srv.
	frozen bool
	srv    server
	// thawed is set by the first Thaw after a successful Freeze, thawErr is its result.
	thawed  bool
	thawErr error
	// unknown tells that a lock of the freezer may be on the server without the
	// freezer knowing it: a new freezer stands for an earlier process, a fsyncLock
	// that was not answered or was answered with an error other than LockTimeout and
	// Unauthorized may have left one, and so may a fsyncUnlock whose reply did not
	// come. Recover acts only then.
	unknown bool
	// lostLock is set when no reply to fsyncLock of the freezer came: the request may
	// still reach the server after a look at currentOp, so a server that shows no lock
	// does not make the outcome known. A new freezer has it unset.
	lostLock bool
}

// newFreezer returns a freezer of open that does not know the state of the server.
func newFreezer(open opener) *freezer {
	return &freezer{open: open, unknown: true}
}

// Name implements hook.Freezer.
func (f *freezer) Name() string {
	return Provider
}

// Freeze opens the server, checks that its version is 7.0.2 or newer, which honors
// forBackup, and takes fsyncLock with forBackup unless ctx has ended. The
// lock must be the only one: with lockCount above 1 another client holds the server
// locked too, and Freeze releases its own and fails. Freeze then checks with currentOp
// that the server is locked. An error after fsyncLock releases the lock that Freeze
// took. A repeated Freeze without Thaw releases the earlier lock first. The guard
// recovers a lock left by an earlier process before Freeze, so Freeze starts knowing
// that no lock of its own is on the server.
func (f *freezer) Freeze(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.frozen && !f.thawed {
		f.thawed = true
		if err := f.thaw(ctx); err != nil {
			f.frozen = false
			return fmt.Errorf("release the earlier freeze: %w", err)
		}
	}
	f.frozen, f.srv, f.thawed, f.thawErr = false, nil, false, nil
	f.unknown, f.lostLock = false, false
	srv, err := f.open(ctx)
	if err != nil {
		return err
	}
	version, err := srv.Version(ctx)
	if err == nil {
		err = checkVersion(version)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		closeServer(ctx, srv)
		return err
	}
	var reply lockReply
	f.unknown = true
	if err := srv.RunAdmin(ctx, lockCommand, &reply); err != nil {
		code, answered := commandCode(err)
		f.unknown = !answered || (code != codeLockTimeout && code != codeUnauthorized)
		f.lostLock = !answered
		closeServer(ctx, srv)
		if answered && code == codeLockTimeout {
			return fmt.Errorf("mongo server lock timed out: %w", err)
		}
		return fmt.Errorf("take fsyncLock: %w", err)
	}
	f.unknown, f.lostLock = false, false
	if reply.LockCount != 1 {
		return f.abort(ctx, srv, fmt.Errorf(
			"mongo server is already locked: lockCount %d after fsyncLock",
			reply.LockCount))
	}
	var current currentReply
	if err := srv.RunAdmin(ctx, currentCommand, &current); err != nil {
		return f.abort(ctx, srv, fmt.Errorf("check fsyncLock: %w", err))
	}
	if !current.FsyncLock {
		return f.abort(ctx, srv, errors.New(
			"check fsyncLock: the server is not locked after fsyncLock"))
	}
	f.frozen, f.srv = true, srv
	return nil
}

// abort releases the lock that Freeze took on srv, closes srv and returns cause with
// the error of the release.
func (f *freezer) abort(ctx context.Context, srv server, cause error) error {
	rctx, cancel := releaseContext(ctx)
	defer cancel()
	err := f.unlock(rctx, srv)
	closeServer(rctx, srv)
	if err != nil && !f.unknown {
		// The server had no lock left, so nothing of Freeze stays.
		err = nil
	}
	if err != nil {
		return errors.Join(cause, fmt.Errorf("release fsyncLock: %w", err))
	}
	return cause
}

// Thaw releases the lock of Freeze with fsyncUnlock and closes the server. It does
// nothing after a failed Freeze or without a Freeze, and a repeated Thaw returns the
// result of the first one. fsyncUnlock runs without the cancellation of ctx, no longer
// than releaseTimeout. A server without the lock is an error: the window was not
// protected.
func (f *freezer) Thaw(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.frozen {
		return nil
	}
	if !f.thawed {
		f.thawed, f.thawErr = true, f.thaw(ctx)
	}
	return f.thawErr
}

// thaw releases the lock of Freeze and closes its server.
func (f *freezer) thaw(ctx context.Context) error {
	srv := f.srv
	f.srv = nil
	rctx, cancel := releaseContext(ctx)
	defer cancel()
	err := f.unlock(rctx, srv)
	closeServer(rctx, srv)
	if err == nil {
		return nil
	}
	if code, answered := commandCode(err); answered && code == codeIllegalOperation {
		return errReleased
	}
	return fmt.Errorf("release fsyncLock: %w", err)
}

// unlock sends fsyncUnlock to srv. A reply that the server has no lock is the error of
// the server with known state; any other failure leaves the state unknown.
func (f *freezer) unlock(ctx context.Context, srv server) error {
	var reply lockReply
	err := srv.RunAdmin(ctx, unlockCommand, &reply)
	code, answered := commandCode(err)
	f.unknown = err != nil && (!answered || code != codeIllegalOperation)
	return err
}

// Recover releases a lock that the freezer may have left: only when the freezer does not
// know the state of the server, after a lost reply or as a new freezer of an earlier
// process. It opens the server and, when currentOp shows the lock, sends one
// fsyncUnlock; a reply that the server has no lock, as after a waiting fsyncLock that
// timed out, is no error. A lock of a successful Freeze before Thaw is never released.
// Recover runs without the cancellation of ctx, no longer than recoverTimeout, so an
// interrupted run still releases the lock.
func (f *freezer) Recover(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.unknown {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recoverTimeout)
	defer cancel()
	srv, err := f.open(ctx)
	if err != nil {
		return err
	}
	defer closeServer(ctx, srv)
	var current currentReply
	if err := srv.RunAdmin(ctx, currentCommand, &current); err != nil {
		return fmt.Errorf("check fsyncLock: %w", err)
	}
	if !current.FsyncLock && f.lostLock {
		return errors.New("the reply to fsyncLock was lost and the lock is not visible: " +
			"the request may still reach the server")
	}
	f.lostLock = false
	if current.FsyncLock {
		if err := f.unlock(ctx, srv); err != nil && f.unknown {
			return fmt.Errorf("release fsyncLock: %w", err)
		}
	}
	f.unknown = false
	return nil
}

// releaseContext returns the context of a release: ctx without its cancellation, no
// longer than releaseTimeout.
func releaseContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
}

// closeServer closes srv without the cancellation of ctx, no longer than
// releaseTimeout. The lock lives on the server, not in the connection, so an error of
// the disconnection changes nothing for it and is dropped.
func closeServer(ctx context.Context, srv server) {
	cctx, cancel := releaseContext(ctx)
	defer cancel()
	_ = srv.Close(cctx)
}
