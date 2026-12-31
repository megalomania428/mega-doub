// Package command is documented in command.go.
package command

import (
	"context"

	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/guards"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// msgRecoveryFailed is the record of a recovery that can not walk the directory of the
// markers; package hook writes it with more fields for one marker.
const msgRecoveryFailed = "marker recovery failed"

// msgFreezeRecoveryFailed is the record of a recovery of the freezes that can not walk
// the directory of the markers; package hook writes it with more fields for one freeze
// marker.
const msgFreezeRecoveryFailed = "freezer recovery failed"

// markers is the recovery of the freeze markers and of the markers of the hooks that the
// earlier runs of backup have left: frozen are the sources whose freeze markers stay
// after it, left the targets whose markers stay.
type markers struct {
	sr     storageRun
	frozen []hook.Scope
	left   []string
}

// recoverFreezes releases the freezes of the freeze markers in the directory of the
// markers with the freezers of the configuration c, whose copy_dir is absolute, and the
// transport local of the host, and returns the exit code as recoverMarkers does, with
// the record freezer recovery failed. It goes before recoverMarkers, as Thaw goes before
// post.
func (m *markers) recoverFreezes(ctx context.Context, c *config.Config,
	local transport.Transport) int {
	sr := m.sr
	factory := guards.FreezerFactory(c, sr.transportFactory(),
		guards.WithLogger(sr.logger), guards.WithSecrets(sr.resolver),
		guards.WithLocalTransport(local))
	frozen, err := hook.RecoverFreezes(ctx, hook.WithRecoveryDir(guards.MarkerDir(c)),
		hook.WithRecoveryFreezerFactory(factory), hook.WithRecoveryLogger(sr.logger))
	m.frozen = frozen
	return m.walkCode(ctx, msgFreezeRecoveryFailed, err)
}

// recoverMarkers runs the post hooks of the markers in the directory of the markers and
// returns the exit code: 0 lets the backup go on, also with markers left, 4 after a stop
// and 3 with the record marker recovery failed when the directory can not be walked.
// The transports come from the factory of the collection, the targets by their names in
// the configuration.
func (m *markers) recoverMarkers(ctx context.Context) int {
	sr := m.sr
	c := sr.loaded.Config
	left, err := hook.Recover(ctx, hook.WithRecoveryDir(guards.MarkerDir(c)),
		hook.WithRecoveryFactory(guards.RecoveryFactory(c, sr.transportFactory())),
		hook.WithRecoveryLogger(sr.logger), hook.WithRecoveryRetry(sr.loaded.Retry))
	m.left = left
	return m.walkCode(ctx, msgRecoveryFailed, err)
}

// walkCode returns the exit code of a recovery that ended with err: 0 without it, 4
// after a stop and 3 with the record msg when the directory can not be walked.
func (m *markers) walkCode(ctx context.Context, msg string, err error) int {
	if err == nil {
		return model.ExitOK
	}
	if ctx.Err() != nil {
		return model.ExitInterrupted
	}
	m.sr.logger.Error(msg, "error", err.Error())
	return model.ExitStorage
}

// exitCode raises the exit code of the backup to 1 by worseCode when a freeze marker or
// a marker is left: a freeze or the post hook of a previous run has not been released.
func (m *markers) exitCode(code int) int {
	if len(m.frozen) > 0 || len(m.left) > 0 {
		return worseCode(code, model.ExitSource)
	}
	return code
}

// prepare is the step of backup without targets: the recovery of the freezes and of
// the markers, the check of the previous rsync with the removal of the key directories,
// see leftovers, then prepareCopy. Without targets no freeze marker can be recovered, so
// every one stays.
func (m *markers) prepare(ctx context.Context) int {
	if code := m.recoverFreezes(ctx, m.sr.loaded.Config, nil); code != model.ExitOK {
		return code
	}
	if code := m.recoverMarkers(ctx); code != model.ExitOK {
		return code
	}
	if code := m.sr.leftovers(ctx); code != model.ExitOK {
		return code
	}
	return m.sr.prepareCopy(ctx)
}

// backup is the backup without targets with the exit code of exitCode.
func (m *markers) backup(ctx context.Context, session *dup.Session) int {
	return m.exitCode(m.sr.backup(ctx, session))
}
