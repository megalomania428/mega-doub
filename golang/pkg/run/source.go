// Package run is documented in run.go.
package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// errSourceNoWork is the failure of a source wrapper that returned without the work.
var errSourceNoWork = errors.New("the source wrapper did not run the source")

// sourceRun collects one source of a target.
type sourceRun struct {
	t      *targetRun
	index  int
	id     string
	result *SourceResult
	log    *slog.Logger
	src    source.Source
	rt     *source.Runtime
	dst    string
	// report, artifacts and duration are set when the work succeeds.
	report    *source.Report
	artifacts []source.Artifact
	duration  time.Duration
	// skipped are the items that Run reported as skipped. Unlike report they are kept
	// also when Run or the check of its artifacts fails.
	skipped []source.SkippedItem
	// workErr is the error of the work, kept for a wrapper that drops it.
	workErr error
	// entered tells that Run started, whatever the wrappers return afterwards.
	entered bool
}

// newSourceRun prepares the source i of the target.
func newSourceRun(t *targetRun, i int) *sourceRun {
	id := t.target.Sources[i].SourceID()
	return &sourceRun{
		t:      t,
		index:  i,
		id:     id,
		result: &t.result.Sources[i],
		log:    t.log.With(logging.KeySource, id),
	}
}

// run builds the source, creates its directory and runs it inside the source wrapper.
// The source is fixed in the target when run returns.
func (s *sourceRun) run(ctx context.Context) {
	defer s.t.fix(s.index)
	// A target wrapper may pass a context that ignores the end of the collection.
	if ctx.Err() != nil || s.t.c.ctx.Err() != nil {
		s.notStarted()
		return
	}
	c := s.t.c
	src, err := c.build(s.t.target.Sources[s.index])
	if err != nil {
		s.stop(fmt.Errorf("build the source: %w", err))
		return
	}
	s.src = src
	s.dst = filepath.Join(c.cfg.Global.CopyDir, s.t.target.Name, s.id)
	if err = os.MkdirAll(s.dst, 0o700); err != nil {
		s.stop(fmt.Errorf("create the source directory: %w", err))
		return
	}
	s.rt = &source.Runtime{
		Log:            s.log,
		Transport:      s.t.tr,
		Target:         s.t.target.TargetSettings,
		Secrets:        c.secrets,
		Retry:          c.retry,
		StateDir:       c.cfg.Global.StateDir,
		RunID:          c.runID,
		Instance:       c.cfg.Global.Instance,
		LocalTransport: c.local,
	}
	// The directory exists before the wrapper: a wrapper may write into it.
	scope := Scope{
		RunID: c.runID, Target: s.t.target.Name, Source: s.id, Dir: s.dst,
		Transport: s.t.tr,
	}
	err = c.wrap(ctx, scope, s.work)
	if err == nil && s.report == nil {
		err = s.workErr
		if err == nil {
			err = errSourceNoWork
		}
	}
	s.end(ctx, err)
}

// work gives the source a release function that first ends the source window early and
// then fixes the source in the target, runs the source and checks its artifacts.
func (s *sourceRun) work(
	ctx context.Context, release func(ctx context.Context) error,
) error {
	// The collection may end after run checked it, in the builder or a wrapper, while the
	// work context ignores it.
	if err := s.t.c.ctx.Err(); err != nil {
		s.workErr = fmt.Errorf("the collection ended before the source ran: %w", err)
		return s.workErr
	}
	source.SetRelease(s.rt, func(ctx context.Context) error {
		var err error
		if release != nil {
			err = release(ctx)
		}
		s.t.fix(s.index)
		return err
	})
	s.entered = true
	start := time.Now()
	report, err := s.src.Run(ctx, s.rt, s.dst)
	duration := time.Since(start)
	if report != nil {
		s.skipped = report.SkippedItems
	}
	if err != nil {
		s.workErr = err
		return err
	}
	if report == nil {
		report = &source.Report{}
	}
	artifacts, err := s.relArtifacts(report.Artifacts)
	if err != nil {
		s.workErr = err
		return err
	}
	s.report, s.artifacts, s.duration = report, artifacts, duration
	return nil
}

// relArtifacts returns the artifacts with paths relative to copy_dir; a path that is
// not absolute or not inside dst is an error, because an artifact must describe the
// files of its own source directory.
func (s *sourceRun) relArtifacts(list []source.Artifact) ([]source.Artifact, error) {
	var out []source.Artifact
	for _, a := range list {
		rel, err := relPath(s.dst, a.Path)
		if err != nil {
			return nil, err
		}
		a.Path = filepath.Join(s.t.target.Name, s.id, rel)
		out = append(out, a)
	}
	return out, nil
}

// end writes the record of the source outcome and sets its state. A skip that comes
// with the end of ctx, the context of the target work, is a cancellation, not a skip.
func (s *sourceRun) end(ctx context.Context, err error) {
	if s.unfinished() {
		s.result.State = StateInterrupted
		return
	}
	var skip *source.SkipError
	switch {
	case err == nil:
		s.complete()
	case errors.As(err, &skip) && !s.t.c.canceled(err) && !endedBy(ctx, err):
		s.log.Warn("source skipped", "reason", s.t.c.mask(skip.Reason))
		s.result.State = StateSkipped
	default:
		s.stop(err)
	}
}

// stop ends the source with an error that is not a skip: only the wrappers and Run may
// skip, so a skip error from the builder fails the source.
func (s *sourceRun) stop(err error) {
	if s.unfinished() || s.t.c.canceled(err) {
		s.result.State = StateInterrupted
		return
	}
	s.fail(err)
}

// unfinished tells that the collection ended before the source entered Run. The outcome
// then follows from this fact: wrappers and builders may replace the error.
func (s *sourceRun) unfinished() bool {
	return !s.entered && s.t.c.ctx.Err() != nil
}

// complete writes the records of a successful source and fills its result.
func (s *sourceRun) complete() {
	var warnings []string
	for _, w := range s.report.Warnings {
		warnings = append(warnings, s.t.c.mask(w))
	}
	s.log.Info("source completed", "duration_ms", s.duration.Milliseconds(),
		"bytes", s.report.Bytes, "files", s.report.Files, "warnings", len(warnings))
	for _, w := range warnings {
		s.log.Warn("source warning", "text", w)
	}
	s.logSkipped()
	s.result.State = StateOK
	s.result.Bytes = s.report.Bytes
	s.result.Files = s.report.Files
	s.result.Warnings = warnings
	s.result.Artifacts = s.artifacts
}

// fail writes the records of a failed source and sets its state.
func (s *sourceRun) fail(err error) {
	s.logSkipped()
	s.log.Error("source failed", "error", s.t.c.mask(err.Error()))
	s.result.State = StateFailed
}

// logSkipped writes a record for every item that Run reported as skipped.
func (s *sourceRun) logSkipped() {
	for _, item := range s.skipped {
		s.log.Info("source item skipped", "item", s.t.c.mask(item.Name),
			"reason", s.t.c.mask(item.Reason))
	}
}

// notStarted ends a source that did not start because the target work or the collection
// ended. After the collection it is interrupted; otherwise it gets no record and no
// state here: the target outcome gives it one.
func (s *sourceRun) notStarted() {
	defer s.t.fix(s.index)
	if s.t.c.ctx.Err() != nil {
		s.result.State = StateInterrupted
	}
}
