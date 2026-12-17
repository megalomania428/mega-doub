// Package hook is documented in hook.go.
package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/megalomania428/mega-doub/pkg/logging"
)

// freezeMarkerVersion is the version of the content of a freeze marker.
const freezeMarkerVersion = 1

// freezeMarkerExt ends the name of a freeze marker file. It is not markerExt, so Recover
// neither reads a freeze marker nor rejects it.
const freezeMarkerExt = ".freeze"

// recoveryPhase is the phase of a failed Recover of the freezer in its error.
const recoveryPhase = "recovery"

// Records of the recovery of a freeze.
const (
	msgFreezerRecovered     = "freezer recovered"
	msgFreezeRecoveryFailed = "freezer recovery failed"
)

// freezeMarkerData is the content of a freeze marker: the provider whose freeze of the
// source may stay and the run that wrote the marker.
type freezeMarkerData struct {
	Version  int       `json:"version"`
	Provider string    `json:"provider"`
	Target   string    `json:"target"`
	Source   string    `json:"source"`
	Written  time.Time `json:"written"`
	Instance string    `json:"instance"`
	RunID    string    `json:"run_id"`
}

// freezeMarkerPath returns the path of the freeze marker of the source of the target in
// dir.
func freezeMarkerPath(dir, target, source string) string {
	return filepath.Join(dir, target, source+freezeMarkerExt)
}

// freezeMarkerOf returns the path of the freeze marker of a guard with o: with the
// directory of the markers and a freezer that is a Recoverer, empty otherwise.
func freezeMarkerOf(o options) (string, error) {
	if _, ok := o.freezer.(Recoverer); !ok || o.markerDir == "" {
		return "", nil
	}
	if err := checkMarkerName("target", o.scope.Target); err != nil {
		return "", err
	}
	if err := checkMarkerName("source", o.scope.Source); err != nil {
		return "", err
	}
	return freezeMarkerPath(o.markerDir, o.scope.Target, o.scope.Source), nil
}

// readFreezeMarker reads the freeze marker at path of the source of the target, as
// readMarker reads a marker; a marker of another target or source is an error.
func readFreezeMarker(path, target, source string) (*freezeMarkerData, error) {
	data, err := readMarkerAs[freezeMarkerData](path, freezeMarkerVersion)
	if err != nil {
		return nil, fmt.Errorf("freeze marker: %w", err)
	}
	if data.Target != target || data.Source != source {
		return nil, errors.New(
			"freeze marker: target or source of the marker does not match its path")
	}
	return data, nil
}

// freezeMasks returns masks and the masks of the markers of the hooks of the target and
// of the source of s in dir without empty ones: the values that the guards hid when the
// freeze was taken. A marker that is missing or can not be read adds nothing.
func freezeMasks(masks []string, dir string, s Scope) []string {
	masks = slices.Clone(masks)
	for _, path := range []string{markerPath(dir, s.Target, ""),
		markerPath(dir, s.Target, s.Source)} {
		if data, err := readMarker(path); err == nil {
			masks = append(masks, data.Masks...)
		}
	}
	return slices.DeleteFunc(masks, func(m string) bool {
		return m == ""
	})
}

// releaseFreeze runs Recover of f for the freeze marker data at path and removes the
// marker; success writes freezer recovered with logger. f must be of the provider of the
// marker and a Recoverer.
func releaseFreeze(ctx context.Context, f Freezer, path string, data *freezeMarkerData,
	logger *slog.Logger) error {
	if data.Provider != f.Name() {
		return fmt.Errorf("provider %s differs from %s", data.Provider, f.Name())
	}
	r, ok := f.(Recoverer)
	if !ok {
		return fmt.Errorf("provider %s can not recover a freeze", f.Name())
	}
	if err := r.Recover(ctx); err != nil {
		return err
	}
	if err := removeFile(path); err != nil {
		return fmt.Errorf("freeze marker: %w", err)
	}
	age := max(time.Since(data.Written), 0)
	logger.Info(msgFreezerRecovered, "provider", f.Name(), "marker_age_ms",
		age.Milliseconds())
	return nil
}

// recoverLeftFreeze runs Recover of the freezer of g for a freeze marker that an earlier
// run left; without the marker it does nothing.
func (g *Guard) recoverLeftFreeze(ctx context.Context) error {
	if g.freezeMarker == "" {
		return nil
	}
	if _, err := os.Lstat(g.freezeMarker); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return g.recoverFreeze(ctx)
}

// recoverFreeze runs Recover of the freezer of g for the freeze marker that an earlier
// run left and removes the marker. A marker that can not be read fails as Recover does.
func (g *Guard) recoverFreeze(ctx context.Context) error {
	s := g.opts.scope
	data, err := readFreezeMarker(g.freezeMarker, s.Target, s.Source)
	if err != nil {
		return g.recoveryFailed(ctx, "", err)
	}
	return g.releaseMarker(ctx, data)
}

// recoverFailedFreeze runs Recover of the freezer of g after its failed Freeze and
// removes the freeze marker. The marker is the one that writeFreezeMarker wrote in this
// Do, so it is not read again: a marker that can not be read does not skip Recover.
func (g *Guard) recoverFailedFreeze(ctx context.Context) error {
	s := g.opts.scope
	return g.releaseMarker(ctx, &freezeMarkerData{Version: freezeMarkerVersion,
		Provider: g.opts.freezer.Name(), Target: s.Target, Source: s.Source,
		Written: g.freezeWritten, Instance: s.Instance, RunID: s.RunID})
}

// releaseMarker releases the freeze of the freeze marker data of g with its freezer.
func (g *Guard) releaseMarker(ctx context.Context, data *freezeMarkerData) error {
	err := releaseFreeze(ctx, g.opts.freezer, g.freezeMarker, data, g.logger)
	if err == nil {
		return nil
	}
	return g.recoveryFailed(ctx, data.Provider, err)
}

// recoveryFailed returns the masked error err of the recovery of the freeze marker of g
// in the phase recovery and writes freezer recovery failed with the provider of the
// marker, empty when it can not be read, unless ctx is canceled and err is
// context.Canceled. The marker stays.
func (g *Guard) recoveryFailed(ctx context.Context, provider string, err error) error {
	masked := maskError(err, freezeMasks(g.Masks(), g.opts.markerDir, g.opts.scope))
	if ctx.Err() == nil || !errors.Is(err, context.Canceled) {
		g.logger.Error(msgFreezeRecoveryFailed, "provider", provider, "error",
			masked.Error())
	}
	return &freezerError{name: g.opts.freezer.Name(), phase: recoveryPhase, err: masked}
}

// writeFreezeMarker writes the freeze marker of g, if there is one, before Freeze. An
// existing marker is an error and stays as it is.
func (g *Guard) writeFreezeMarker() error {
	if g.freezeMarker == "" {
		return nil
	}
	s := g.opts.scope
	g.freezeWritten = time.Now().UTC()
	content, err := json.Marshal(freezeMarkerData{Version: freezeMarkerVersion,
		Provider: g.opts.freezer.Name(), Target: s.Target, Source: s.Source,
		Written: g.freezeWritten, Instance: s.Instance, RunID: s.RunID})
	if err != nil {
		return fmt.Errorf("freeze marker: %w", err)
	}
	if err := checkSourceDir(g.freezeMarker, s.Source); err != nil {
		return err
	}
	if err := writeMarker(g.freezeMarker, append(content, '\n'), false); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("freeze marker %s: freeze of a previous run is not recovered",
				g.freezeMarker)
		}
		return fmt.Errorf("freeze marker: %w", err)
	}
	return nil
}

// removeFreezeMarker removes the freeze marker of g, if there is one.
func (g *Guard) removeFreezeMarker() error {
	if g.freezeMarker == "" {
		return nil
	}
	if err := removeFile(g.freezeMarker); err != nil {
		return fmt.Errorf("freeze marker: %w", err)
	}
	return nil
}

// FreezerFactory returns the freezer of the source of the scope s of a freeze marker,
// built with the current configuration of the source, and a function that closes what
// the freezer was built with, nil when there is nothing to close. s holds the instance
// and the run id of the run that wrote the marker.
type FreezerFactory func(ctx context.Context, s Scope) (Freezer, func(), error)

// WithRecoveryFreezerFactory sets the factory of the freezers of RecoverFreezes; it is
// required there.
func WithRecoveryFreezerFactory(f FreezerFactory) RecoveryOption {
	return func(o *recoveryOptions) {
		o.freezer = f
	}
}

// freezeEntry is a candidate freeze marker found in the directory of the markers.
type freezeEntry struct {
	path   string
	target string
	source string
	// err rejects an entry that is not a regular file.
	err error
}

// RecoverFreezes releases the freezes that the freeze markers of the earlier runs keep
// in the directory of the markers, one marker after another in the order of the names of
// the targets and then of the sources. A freeze marker is <dir>/<target>/<source>.freeze;
// other entries and names that start with a dot are skipped.
//
// The factory builds the freezer of the source, which must be a Recoverer of the
// provider of the marker. Its Recover and the removal of the marker write freezer
// recovered. A marker that can not be read, a failure of the factory, a freezer of
// another provider or without Recover and a failed Recover write freezer recovery failed
// and leave the marker.
//
// The result is the scopes of the markers that stay: the target and the source of the
// path and, when the marker can be read, its instance and run id. The error is the
// cancellation of ctx, which stops the walk, a directory that can not be read or a
// missing required option; a missing directory has no markers. The directory, the
// logger and the masks come from the options of Recover; its factory of the transports
// and its retries are not used. The errors are masked also with the masks of the markers
// of the hooks of the target and of the source, which Recover has not removed yet.
func RecoverFreezes(ctx context.Context, opts ...RecoveryOption) ([]Scope, error) {
	o, err := newRecoveryOptions(opts)
	if err != nil {
		return nil, err
	}
	if o.freezer == nil {
		return nil, errors.New("freezer factory is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("freeze recovery: %w", err)
	}
	entries, err := findFreezeMarkers(o.dir)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("freeze recovery: %w", ctxErr)
	}
	if err != nil {
		return nil, fmt.Errorf("freeze recovery: %w", err)
	}
	var left []Scope
	for _, e := range entries {
		s, done := recoverFreezeEntry(ctx, o, e)
		if !done {
			left = append(left, s)
		}
		if err := ctx.Err(); err != nil {
			return left, fmt.Errorf("freeze recovery: %w", err)
		}
	}
	return left, nil
}

// findFreezeMarkers returns the freeze markers in dir in the order of the names of the
// targets and then of the sources.
func findFreezeMarkers(dir string) ([]freezeEntry, error) {
	targets, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var found []freezeEntry
	for _, t := range targets {
		if !t.IsDir() || strings.HasPrefix(t.Name(), ".") {
			continue
		}
		inner, err := os.ReadDir(filepath.Join(dir, t.Name()))
		if err != nil {
			return nil, err
		}
		for _, e := range inner {
			base, ok := strings.CutSuffix(e.Name(), freezeMarkerExt)
			if !ok || base == "" || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			m := freezeEntry{path: filepath.Join(dir, t.Name(), e.Name()),
				target: t.Name(), source: base}
			if !e.Type().IsRegular() {
				m.err = errors.New("freeze marker: not a regular file")
			}
			found = append(found, m)
		}
	}
	return found, nil
}

// recoverFreezeEntry releases the freeze of the marker e with the freezer of the
// factory of o and removes the marker. It returns the scope of the marker and whether
// the marker is gone; a failure writes freezer recovery failed unless ctx is canceled
// and the error is context.Canceled.
func recoverFreezeEntry(ctx context.Context, o recoveryOptions, e freezeEntry) (Scope,
	bool) {
	s := Scope{Target: e.target, Source: e.source}
	logger := o.logger.With(logging.KeyTarget, e.target, logging.KeySource, e.source)
	var provider string
	err := e.err
	if err == nil {
		var data *freezeMarkerData
		data, err = readFreezeMarker(e.path, e.target, e.source)
		if err == nil {
			s.Instance, s.RunID, provider = data.Instance, data.RunID, data.Provider
			err = releaseWith(ctx, o.freezer, s, e.path, data, logger)
		}
	}
	if err == nil {
		return s, true
	}
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return s, false
	}
	masks := freezeMasks(o.masks, o.dir, s)
	logger.Error(msgFreezeRecoveryFailed, "provider", provider, "error",
		maskError(err, masks).Error())
	return s, false
}

// releaseWith builds the freezer of s with factory and releases the freeze of the
// marker data at path with it.
func releaseWith(ctx context.Context, factory FreezerFactory, s Scope, path string,
	data *freezeMarkerData, logger *slog.Logger) error {
	f, closeFreezer, err := factory(ctx, s)
	if closeFreezer != nil {
		defer closeFreezer()
	}
	if err != nil {
		return err
	}
	if f == nil {
		return errors.New("freezer factory returned no freezer")
	}
	return releaseFreeze(ctx, f, path, data, logger)
}
