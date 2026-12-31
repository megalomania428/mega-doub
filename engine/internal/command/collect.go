// cspell:ignore duplicacy fsynclock openssh

// Package command is documented in command.go.
package command

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/engine/pkg/freezer/mongofsync"
	"github.com/megalomania428/mega-doub/engine/pkg/rclonex"
	"github.com/megalomania428/mega-doub/engine/pkg/source/mongodb"
	"github.com/megalomania428/mega-doub/engine/pkg/source/rclone"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/guards"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/run"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// msgCollectionFailed is the record of a collection that the runner refuses to start.
const msgCollectionFailed = "collection failed"

// sshSessions is the default MaxSessions of OpenSSH, the sessions that a server allows
// on one connection.
const sshSessions = 10

// TransportOptions are the settings of a run that the transport of a target gets.
type TransportOptions struct {
	// Resolver is the resolver of the run with the secrets of the configuration in its
	// cache.
	Resolver secret.Resolver
	// Logger is the logger of the command.
	Logger *slog.Logger
	// ControlSessions and DataSessions are the session slots of an ssh target.
	ControlSessions, DataSessions int
}

// TransportFactory returns the transport of the target t of a run with the settings o.
type TransportFactory func(ctx context.Context, t config.TargetSettings,
	o TransportOptions) (transport.Transport, error)

// newTransport is the factory of the product. The ssh transport gets the resolver, the
// logger and the session slots of o and connects at its first command.
func newTransport(_ context.Context, t config.TargetSettings,
	o TransportOptions) (transport.Transport, error) {
	switch t.Transport {
	case transport.KindLocal:
		return transport.NewLocal(), nil
	case transport.KindSSH:
		s, err := transport.NewSSH(transport.WithTarget(t),
			transport.WithResolver(o.Resolver), transport.WithLogger(o.Logger),
			transport.WithControlSessions(o.ControlSessions),
			transport.WithDataSessions(o.DataSessions))
		if err != nil {
			return nil, err
		}
		return s, nil
	}
	return nil, fmt.Errorf("unknown transport %q", t.Transport)
}

// transportOptions gives the ssh target name a service slot per parallel source plus
// one, so that a renew never waits behind a long pre, and the slots that its sources
// hold for their whole run, see heldControl. The rest of the sessions, at least one,
// carries the data.
func (sr storageRun) transportOptions(name string) TransportOptions {
	c := sr.loaded.Config
	ps := c.Global.ParallelSources
	control := ps + 1 + heldControl(c, name, ps)
	return TransportOptions{Resolver: sr.resolver, Logger: sr.logger,
		ControlSessions: control, DataSessions: max(1, sshSessions-control)}
}

// heldControl returns the most service slots that the sources of the ssh target name
// hold at once for their whole run: at most ps of them run together, and each may hold a
// slot of its own and one of its freezer.
func heldControl(c *config.Config, name string, ps int) int {
	var held []int
	for _, t := range c.Targets {
		if t.Name != name {
			continue
		}
		for _, s := range t.Sources {
			n := controlSlots(s)
			if h := s.SourceHooks(); h != nil && h.Freeze != nil {
				n += controlSlots(h.Freeze.Config)
			}
			held = append(held, n)
		}
	}
	slices.Sort(held)
	sum := 0
	for _, n := range held[max(0, len(held)-ps):] {
		sum += n
	}
	return sum
}

// controlSlots returns 1 when cfg, the configuration of a source or of a freezer, holds
// a service slot of an ssh target, and 0 otherwise.
func controlSlots(cfg any) int {
	if h, ok := cfg.(config.ControlHolder); ok && h.HoldsControl() {
		return 1
	}
	return 0
}

// transportFactory returns the factory of the runner: the transport factory of the run,
// newTransport when it is nil, with the settings of transportOptions of the target.
func (sr storageRun) transportFactory() run.TransportFactory {
	factory := sr.newTransport
	if factory == nil {
		factory = newTransport
	}
	return func(ctx context.Context, t config.TargetSettings) (transport.Transport, error) {
		return factory(ctx, t, sr.transportOptions(t.Name))
	}
}

// collection is a backup with targets: prepare recovers the markers of the hooks and
// collects the data of the targets into the copy directory, backup reports a failed
// source or target and a marker left with the exit code 1.
type collection struct {
	sr      storageRun
	markers markers
	failed  bool
}

// prepare runs the steps of backup between the run lock and the session of the backup
// and returns the exit code, 0 lets the backup go on.
func (cl *collection) prepare(ctx context.Context) int {
	sr := cl.sr
	c := sr.loaded.Config
	dir, err := filepath.Abs(c.Global.CopyDir)
	if err != nil {
		return sr.failed(ctx, stepFailure{operation: operationBackup,
			err: fmt.Errorf("prepare copy directory: %w", err)})
	}
	// The recovery of the freezes, the runner and its scan see the copy directory as the
	// preparation and duplicacy do: absolute and cleaned.
	cfg := *c
	cfg.Global.CopyDir = dir
	// One local transport serves the recovery of the freezes and the sources and the
	// freezers of the collection.
	local := transport.NewLocal()
	// mongo-tools is set up once for the process before the recovery of the freezes, in
	// which mongo-fsynclock opens its server with the client of mongo-tools.
	if hasMongo(c) {
		sr.configureMongo(sr.logger)
	}
	// The freezes and then the post hooks of the previous runs go before anything else
	// that may fail here, as Thaw goes before post, so that no source and no target stays
	// frozen.
	if code := cl.markers.recoverFreezes(ctx, &cfg, local); code != model.ExitOK {
		return code
	}
	if code := cl.markers.recoverMarkers(ctx); code != model.ExitOK {
		return code
	}
	if code := sr.leftovers(ctx); code != model.ExitOK {
		return code
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return sr.failed(ctx, stepFailure{operation: operationBackup,
			err: fmt.Errorf("prepare copy directory: %w", err)})
	}
	// The probe freezes no target when the storage fails to open. Its session is closed
	// before the collection, as an idle session may be dropped by the backend.
	opts, err := sr.sessionOptions(ctx)
	if err != nil {
		return sr.failed(ctx, stepFailure{operation: sr.operation, err: err})
	}
	probe, err := openSession(ctx, opts...)
	if err != nil {
		return sr.openFailed(ctx, err)
	}
	probe.Close()
	// The masks of the session stay after Close.
	mask := func(s string) string { return probe.ErrorText(errors.New(s)) }
	// The freezers get the logger of the command without target and source: the wrapper
	// adds both fields itself.
	wrap := guards.Wrapper(&cfg,
		guards.WithOptions(hook.WithLogger(sr.logger), hook.WithRetry(sr.loaded.Retry)),
		guards.WithLogger(sr.logger), guards.WithSecrets(sr.resolver),
		guards.WithLocalTransport(local), guards.WithBlocked(cl.markers.left...),
		guards.WithFrozen(cl.markers.frozen...))
	// rclone is set up once for the process with the limits of all the rclone sources. A
	// failed setup fails only the rclone sources: their rclonex.Open returns its error.
	if hasRclone(c) {
		limits, _ := rclone.ProcessLimits(c)
		_ = rclonex.Configure(rclonex.WithLogger(sr.logger), rclonex.WithLimits(limits))
	}
	summary, err := run.Collect(ctx, run.WithConfig(&cfg),
		run.WithTransportFactory(sr.transportFactory()), run.WithLogger(sr.logger),
		run.WithSecrets(sr.resolver), run.WithRetry(sr.loaded.Retry),
		run.WithBuilder(sr.newSource), run.WithMask(mask), run.WithWrapper(wrap),
		run.WithLocalTransport(local))
	if err != nil {
		sr.logger.Error(msgCollectionFailed, "error", mask(err.Error()))
		return model.ExitConfig
	}
	// After a stop the .part files stay and nothing is backed up.
	if summary.Interrupted() || ctx.Err() != nil {
		return model.ExitInterrupted
	}
	cl.failed = summary.Failed()
	// The removal of the .part files takes those of the sources of this run too.
	return sr.prepareCopy(ctx)
}

// hasRclone reports whether a target of c has a source of the type rclone.
func hasRclone(c *config.Config) bool {
	return slices.ContainsFunc(c.Targets, func(t config.Target) bool {
		return slices.ContainsFunc(t.Sources, func(s config.SourceConfig) bool {
			return s.SourceType() == rclone.Type
		})
	})
}

// hasMongo reports whether a target of c has a source of the type mongodb or a source
// with the freezer provider mongo-fsynclock.
func hasMongo(c *config.Config) bool {
	return slices.ContainsFunc(c.Targets, func(t config.Target) bool {
		return slices.ContainsFunc(t.Sources, func(s config.SourceConfig) bool {
			if s.SourceType() == mongodb.Type {
				return true
			}
			h := s.SourceHooks()
			return h != nil && h.Freeze != nil && h.Freeze.Config != nil &&
				h.Freeze.Config.FreezerProvider() == mongofsync.Provider
		})
	})
}

// backup raises the exit code to 1 by worseCode after a failed source or target or with
// a marker left: the revision holds the copy directory as it is, and the records of the
// collection and of the recovery tell the causes.
func (cl *collection) backup(ctx context.Context, session *dup.Session) int {
	code := cl.sr.backup(ctx, session)
	if cl.failed {
		code = worseCode(code, model.ExitSource)
	}
	return cl.markers.exitCode(code)
}
