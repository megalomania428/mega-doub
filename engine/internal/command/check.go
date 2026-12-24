// cspell:ignore doub

// Package command is documented in command.go.
package command

import (
	"context"
	"errors"
	"slices"

	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/internal/cli"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/model"
)

const (
	operationCheck  = "check"
	operationRepair = "repair"
)

type checkRequest struct {
	cli.Repair
	operation string
}

func requestedCheck(inv cli.Invocation) checkRequest {
	switch inv.Command {
	case operationCheck:
		return checkRequest{Repair: cli.Repair{Check: inv.Check}, operation: inv.Command}
	case operationRepair:
		return checkRequest{Repair: inv.Repair, operation: inv.Command}
	}
	return checkRequest{}
}

// The session rejects these combinations too, but opening it would already access
// the storage and require the secrets, even for an invalid invocation.
func (r checkRequest) problem() string {
	switch {
	case r.All && r.ID != "":
		return "--all cannot be used with --id"
	case (r.Stats || r.Tabular) && (len(r.Revisions) > 0 || r.ID != ""):
		return "--stats and --tabular cannot be used with --revision or --id"
	case r.Resurrect && r.Files:
		return "--resurrect cannot be used with --files"
	case r.Rewrite && !r.Files && !r.Chunks:
		return "--rewrite requires --files or --chunks"
	}
	return ""
}

func (r checkRequest) threads(c *config.Config) int {
	if r.ThreadsSet {
		return r.Threads
	}
	return c.Check.Threads
}

// The statistics cover all IDs even without --all. Leave the implicit ID out of
// the options of the session: an explicit ID would conflict with the statistics.
func (r checkRequest) selection(c *config.Config) []any {
	if r.All || r.Stats || r.Tabular {
		return []any{"all", true}
	}
	id := r.ID
	if id == "" {
		id = c.Storage.SnapshotID
	}
	return []any{"all", false, "snapshot_id", id}
}

func (r checkRequest) attrs(c *config.Config) []any {
	// Match the selection of the session without changing the caller's slice. An
	// empty array in JSON means all revisions, not a missing value.
	revisions := append([]int{}, r.Revisions...)
	slices.Sort(revisions)
	attrs := append(r.selection(c), "revisions", slices.Compact(revisions),
		"files", r.Files, "chunks", r.Chunks, "fossils", r.Fossils || r.Resurrect,
		"stats", r.Stats, "tabular", r.Tabular, "persist", r.Persist,
		"threads", r.threads(c))
	if r.operation == operationRepair {
		attrs = append(attrs, "resurrect", r.Resurrect, "rewrite", r.Rewrite)
	}
	return attrs
}

func (r checkRequest) level() string {
	switch {
	case r.Files:
		return "files"
	case r.Chunks:
		return "chunks"
	}
	return "presence"
}

func (r checkRequest) counts(result *dup.CheckResult) []any {
	return []any{"check_level", r.level(), "revisions", result.Revisions,
		"missing_chunks", result.MissingChunks,
		"corrupted_chunks", result.CorruptedChunks,
		"empty_chunks", result.EmptyChunks, "corrupted_files", result.CorruptedFiles,
		"duration_ms", result.Duration.Milliseconds()}
}

func (sr storageRun) check(ctx context.Context, r checkRequest) int {
	c := sr.loaded.Config
	if err := r.checkPaths(c); err != nil {
		return sr.failed(ctx, stepFailure{operation: r.operation, err: err})
	}
	threads := r.threads(c)
	sr.operation = operationOpen
	sr.read = r.operation == operationCheck
	sr.options = []dup.SessionOption{dup.WithThreads(max(c.Storage.Threads, threads))}
	return sr.run(ctx, func(ctx context.Context, session *dup.Session) int {
		opts := []dup.CheckOption{
			dup.WithCheckRevisions(r.Revisions...), dup.WithAllIDs(r.All),
			dup.WithCheckID(r.ID), dup.WithFiles(r.Files), dup.WithChunks(r.Chunks),
			dup.WithFossils(r.Fossils), dup.WithStats(r.Stats),
			dup.WithTabular(r.Tabular), dup.WithCheckPersist(r.Persist),
			dup.WithCheckThreads(threads),
		}
		work := session.Check
		if r.operation == operationRepair {
			work = session.Repair
			opts = append(opts, dup.WithResurrect(r.Resurrect),
				dup.WithRewrite(r.Rewrite))
			attrs := []any{"instance", c.Global.Instance,
				"storage", config.Redact(c).Storage.URL}
			attrs = append(attrs, r.selection(c)...)
			sr.logger.Warn("repair may modify storage", append(attrs,
				"resurrect", r.Resurrect, "rewrite", r.Rewrite)...)
		}
		result, err := work(ctx, opts...)
		if err != nil && !errors.Is(err, dup.ErrCheckFailed) {
			return sr.failed(ctx, stepFailure{operation: r.operation, session: session,
				err: err})
		}
		switch {
		case err != nil:
			msg := "check failed"
			attrs := r.counts(result)
			if r.operation == operationRepair {
				msg = "repair failed"
				attrs = append(attrs, "resurrected", result.Resurrected,
					"rewritten", result.Rewritten)
			}
			sr.logger.Error(msg, append(attrs, "error", session.ErrorText(err))...)
		case r.operation == operationRepair:
			sr.logger.Info("repair completed", "resurrected", result.Resurrected,
				"rewritten", result.Rewritten,
				"duration_ms", result.Duration.Milliseconds())
		default:
			sr.logger.Info("check completed", r.counts(result)...)
		}
		if ctx.Err() != nil {
			return model.ExitInterrupted
		}
		if err != nil {
			return model.ExitVerify
		}
		return model.ExitOK
	})
}
