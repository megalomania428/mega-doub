// Package hook is documented in hook.go.
package hook

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/retry"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// keyMarker is the field of the path of a marker in the records of the recovery.
const keyMarker = "marker"

// TransportFactory returns the transport of the target named target.
type TransportFactory func(ctx context.Context, target string) (transport.Transport,
	error)

// RecoveryOption sets one parameter of Recover.
type RecoveryOption func(*recoveryOptions)

// recoveryOptions holds the parameters of Recover.
type recoveryOptions struct {
	dir     string
	factory TransportFactory
	freezer FreezerFactory
	logger  *slog.Logger
	retry   retry.Options
	masks   []string
}

// WithRecoveryDir sets the directory of the markers; it is required.
func WithRecoveryDir(dir string) RecoveryOption {
	return func(o *recoveryOptions) {
		o.dir = dir
	}
}

// WithRecoveryFactory sets the factory of the transports of the targets; it is required
// and is called once for every target with a marker, also for a post hook that runs
// locally.
func WithRecoveryFactory(f TransportFactory) RecoveryOption {
	return func(o *recoveryOptions) {
		o.factory = f
	}
}

// WithRecoveryLogger sets the logger. A nil logger discards the records.
func WithRecoveryLogger(l *slog.Logger) RecoveryOption {
	return func(o *recoveryOptions) {
		o.logger = l
	}
}

// WithRecoveryRetry sets the schedule of the pauses between the attempts of a hook.
func WithRecoveryRetry(r retry.Options) RecoveryOption {
	return func(o *recoveryOptions) {
		o.retry = r
	}
}

// WithRecoveryMasks adds values to hide in the records and the errors, besides the masks
// of each marker.
func WithRecoveryMasks(masks ...string) RecoveryOption {
	return func(o *recoveryOptions) {
		o.masks = append(slices.Clone(o.masks), masks...)
	}
}

// newRecoveryOptions returns the options of opts with the defaults: a logger that
// discards the records and the masks without empty ones. The directory is required.
func newRecoveryOptions(opts []RecoveryOption) (recoveryOptions, error) {
	var o recoveryOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if o.dir == "" {
		return o, errors.New("marker directory is required")
	}
	if o.logger == nil {
		o.logger = slog.New(slog.DiscardHandler)
	}
	o.masks = slices.DeleteFunc(o.masks, func(m string) bool {
		return m == ""
	})
	return o, nil
}

// markerEntry is a candidate marker found in the directory of the markers.
type markerEntry struct {
	// rel is the path in the directory of the markers.
	rel    string
	target string
	source string
	// err rejects an entry that is not a regular file.
	err error
}

// Recover runs the post hooks of the markers that a killed process left in the
// directory of the markers: first those of the sources, then those of the targets, each
// group in the order of the paths. The hook gets MEGA_DOUB_PHASE=recovery, the other
// variables of mega-doub and the variables that the hooks set from the marker.
//
// A marker is <dir>/<target>.json or <dir>/<target>/<source>.json; other entries and
// names that start with a dot are skipped. A successful post removes the marker and
// writes marker recovered. A marker that can not be read, a failed post and a failure of
// the factory write marker recovery failed and leave the marker.
//
// The result is the sorted names of the targets with a marker that stays. The error is
// the cancellation of ctx, which stops the walk and leaves the rest of the markers, a
// directory that can not be read or a missing required option; a missing directory has
// no markers. A canceled ctx gives the cancellation before the directory is read. After
// a cancellation the result holds the targets of the markers that were handled and
// stayed, also one that the cancellation interrupted, and none of the markers that the
// walk did not reach. A cancellation after the last marker is not an error.
func Recover(ctx context.Context, opts ...RecoveryOption) ([]string, error) {
	o, err := newRecoveryOptions(opts)
	if err != nil {
		return nil, err
	}
	if o.factory == nil {
		return nil, errors.New("transport factory is required")
	}
	// The cancellation wins over a directory that can not be read.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("marker recovery: %w", err)
	}
	entries, err := findMarkers(o.dir)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("marker recovery: %w", ctxErr)
		}
		return nil, fmt.Errorf("marker recovery: %w", err)
	}
	// The cancellation stops the walk also when there is nothing to walk.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("marker recovery: %w", err)
	}
	r := &recovery{opts: o, transports: map[string]factoryResult{}}
	defer r.closeTransports()
	failed := map[string]bool{}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return slices.Sorted(maps.Keys(failed)), fmt.Errorf("marker recovery: %w", err)
		}
		done, interrupted := r.recoverMarker(ctx, e)
		if done {
			continue
		}
		// The marker stays, so its target is reported before the cancellation is checked.
		failed[e.target] = true
		if interrupted {
			return slices.Sorted(maps.Keys(failed)),
				fmt.Errorf("marker recovery: %w", ctx.Err())
		}
	}
	return slices.Sorted(maps.Keys(failed)), nil
}

// findMarkers returns the markers of the sources and then those of the targets in dir,
// each group sorted by the path.
func findMarkers(dir string) ([]markerEntry, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sources, targets []markerEntry
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if e.IsDir() {
			inner, err := os.ReadDir(filepath.Join(dir, name))
			if err != nil {
				return nil, err
			}
			for _, s := range inner {
				if m, ok := newMarkerEntry(s, name); ok {
					sources = append(sources, m)
				}
			}
			continue
		}
		if m, ok := newMarkerEntry(e, ""); ok {
			targets = append(targets, m)
		}
	}
	byPath := func(a, b markerEntry) int {
		return strings.Compare(a.rel, b.rel)
	}
	slices.SortFunc(sources, byPath)
	slices.SortFunc(targets, byPath)
	return append(sources, targets...), nil
}

// newMarkerEntry returns the marker of the entry e in the directory of the markers, or
// with a non-empty target in the directory of that target. It reports false for an
// entry that is not a marker.
func newMarkerEntry(e fs.DirEntry, target string) (markerEntry, bool) {
	name := e.Name()
	base, ok := strings.CutSuffix(name, markerExt)
	if !ok || base == "" || strings.HasPrefix(name, ".") {
		return markerEntry{}, false
	}
	m := markerEntry{rel: name, target: base}
	if target != "" {
		m = markerEntry{rel: filepath.Join(target, name), target: target, source: base}
	}
	if !e.Type().IsRegular() {
		m.err = errors.New("not a regular file")
	}
	return m, true
}

// factoryResult is the result of one call of the factory.
type factoryResult struct {
	tr  transport.Transport
	err error
}

// recovery is one call of Recover.
type recovery struct {
	opts       recoveryOptions
	transports map[string]factoryResult
}

// recoverMarker runs the post hook of the marker e and removes the marker. It reports
// whether the marker is gone and, when it is not, whether the cancellation of ctx
// interrupted it; a failure writes marker recovery failed unless ctx is canceled.
func (r *recovery) recoverMarker(ctx context.Context, e markerEntry) (done,
	interrupted bool) {
	path := filepath.Join(r.opts.dir, e.rel)
	logger := r.opts.logger.With(logging.KeyTarget, e.target)
	if e.source != "" {
		logger = logger.With(logging.KeySource, e.source)
	}
	logger = logger.With(keyMarker, path)
	err := r.run(ctx, e, path)
	if err == nil {
		logger.Warn("marker recovered")
		return true, false
	}
	if ctx.Err() != nil {
		return false, true
	}
	logger.Error("marker recovery failed", "error", err.Error())
	return false, false
}

// run reads the marker e at path, runs its post hook and removes it. The error carries
// the masks of the options and of the marker.
func (r *recovery) run(ctx context.Context, e markerEntry, path string) error {
	masks := r.opts.masks
	if e.err != nil {
		return maskError(e.err, masks)
	}
	data, err := readMarker(path)
	if err != nil {
		return maskError(err, masks)
	}
	masks = append(slices.Clone(masks), data.Masks...)
	masks = slices.DeleteFunc(masks, func(m string) bool {
		return m == ""
	})
	if err := r.post(ctx, e, data, masks); err != nil {
		return maskError(err, masks)
	}
	return maskError(removeFile(path), masks)
}

// post runs the post hook of the marker data, found as e, in the phase recovery.
func (r *recovery) post(ctx context.Context, e markerEntry, data *markerData,
	masks []string) error {
	if data.Target != e.target || data.Source != e.source {
		return errors.New("target or source of the marker does not match its path")
	}
	post, err := data.Post.hook()
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(data.Vars)) {
		if err := checkName(name); err != nil {
			return fmt.Errorf("variable: %w", err)
		}
	}
	tr, err := r.transport(ctx, e.target)
	if err != nil {
		return err
	}
	g, err := NewGuard(WithPost(post), WithScope(Scope{Instance: data.Instance,
		RunID: data.RunID, Target: data.Target, Source: data.Source}),
		WithTargetVars(data.TargetVars), WithTargetMasks(masks...),
		WithTargetTransport(tr), WithLogger(r.opts.logger), WithRetry(r.opts.retry))
	if err != nil {
		return err
	}
	maps.Copy(g.vars, data.Vars)
	return g.runHook(ctx, call{hook: g.opts.post, phase: PhaseRecovery})
}

// transport returns the transport of the target, calling the factory once per target.
func (r *recovery) transport(ctx context.Context, target string) (transport.Transport,
	error) {
	if res, ok := r.transports[target]; ok {
		return res.tr, res.err
	}
	tr, err := r.opts.factory(ctx, target)
	if err == nil && tr == nil {
		err = errors.New("transport factory returned no transport")
	}
	r.transports[target] = factoryResult{tr: tr, err: err}
	return tr, err
}

// closeTransports closes the transports that the factory returned.
func (r *recovery) closeTransports() {
	for _, res := range r.transports {
		if res.tr != nil {
			_ = res.tr.Close()
		}
	}
}
