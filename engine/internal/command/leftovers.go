// cspell:ignore rsync

// Package command is documented in command.go.
package command

import (
	"context"

	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/rsync"
	"github.com/megalomania428/mega-doub/pkg/source/files"
	"github.com/megalomania428/mega-doub/pkg/source/xtrabackup"
)

// The records of the rsync of the previous runs.
const (
	msgRsyncBusy        = "rsync of a previous run is still running"
	msgRsyncCheckFailed = "check of the previous rsync failed"
)

// leftovers refuses the backup with the exit code 3 while rsync of a killed run still
// writes into the copy directory, with a record of each source, or when that can not be
// checked. Otherwise it removes the key directories that the killed runs have left and
// returns 0. It goes after the recovery, which must not wait for rsync, and before
// anything of this run is frozen.
func (sr storageRun) leftovers(ctx context.Context) int {
	stateDir := sr.loaded.Config.Global.StateDir
	busy, err := rsync.Leftovers(ctx, stateDir)
	for _, b := range busy {
		sr.logger.Error(msgRsyncBusy, "target", b.Target, "source", b.Source,
			"lock", b.Lock, "run_pid", b.RunPID, "rsync_pids", b.PIDs)
	}
	if err != nil {
		sr.logger.Error(msgRsyncCheckFailed, "error", err.Error())
	}
	if err != nil || len(busy) > 0 {
		return model.ExitStorage
	}
	rsync.RemoveKeyDirs(sr.logger, stateDir, files.KeyDirPrefix, xtrabackup.KeyDirPrefix)
	return model.ExitOK
}
