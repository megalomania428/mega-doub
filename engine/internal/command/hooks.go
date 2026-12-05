// Package command is documented in command.go.
package command

import (
	"context"

	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/pkg/guards"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/model"
)

// msgRecoveryFailed is the record of a recovery that can not walk the directory of the
// markers; package hook writes it with more fields for one marker.
const msgRecoveryFailed = "marker recovery failed"

// markers is the recovery of the markers of the hooks that the earlier runs of backup
// have left: left are the targets whose markers stay after it.
type markers struct {
	sr   storageRun
	left []string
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
	if err != nil {
		if ctx.Err() != nil {
			return model.ExitInterrupted
		}
		sr.logger.Error(msgRecoveryFailed, "error", err.Error())
		return model.ExitStorage
	}
	m.left = left
	return model.ExitOK
}

// exitCode turns the exit code 0 of the backup into 1 when a marker is left: the post
// hook of a previous run has not run yet.
func (m *markers) exitCode(code int) int {
	if code == model.ExitOK && len(m.left) > 0 {
		return model.ExitSource
	}
	return code
}

// prepare is the step of backup without targets: the recovery, then prepareCopy.
func (m *markers) prepare(ctx context.Context) int {
	if code := m.recoverMarkers(ctx); code != model.ExitOK {
		return code
	}
	return m.sr.prepareCopy(ctx)
}

// backup is the backup without targets with the exit code of exitCode.
func (m *markers) backup(ctx context.Context, session *dup.Session) int {
	return m.exitCode(m.sr.backup(ctx, session))
}
