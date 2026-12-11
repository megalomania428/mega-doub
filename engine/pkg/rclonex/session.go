// cspell:ignore bwlimit configmap configstruct inplace rclonex tpslimit

// Package rclonex is documented in rclonex.go.
package rclonex

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/configstruct"
	"github.com/rclone/rclone/fs/filter"
	"github.com/rclone/rclone/fs/rc"

	"github.com/megalomania428/mega-doub/internal/project"
)

// The msg and the fields of the record of the statistics of a session.
const (
	msgStats            = "rclone stats"
	keyTransferredFiles = "transferred_files"
	keyTransferredBytes = "transferred_bytes"
	keyChecks           = "checks"
	keyDeletes          = "deletes"
	keyErrors           = "errors"
)

// sessionPrefix starts the name of a session, which is also the name of its section of
// the config of rclone and of its stats group.
func sessionPrefix() string {
	return project.Name + "-"
}

// partialSuffix is the suffix of the partial files of a session.
const partialSuffix = ".part"

// statsDelete is the call of rc that deletes a stats group: rclone has no function for
// it.
const statsDelete = "core/stats-delete"

// statsInterval is the period of the record rclone stats; a variable for the tests.
var statsInterval = time.Minute

// sessionCount numbers the sessions of the process.
var sessionCount atomic.Uint64

// limitOptions are the global options of the setup of the process, which a session skips
// in its flags.
var limitOptions = []string{optBwLimit, optTPSLimit, optTPSLimitBurst}

// SessionOption is an option of Open.
type SessionOption func(*sessionOptions)

// sessionOptions are the settings of Open.
type sessionOptions struct {
	logger *slog.Logger
	masks  []string
	flags  map[string]string
	filter *filter.Filter
}

// WithSessionLogger sets the logger of the session, with the fields target and source:
// it writes the records of rclone that belong to the session and the record rclone stats,
// and its level sets the level of the config of the session. A nil logger discards the
// records.
func WithSessionLogger(logger *slog.Logger) SessionOption {
	return func(o *sessionOptions) {
		o.logger = logger
	}
}

// WithMasks adds strings, such as the values of secrets, that the session replaces with
// *** in the records of rclone; an empty string masks nothing. The option keeps its own
// copy of values, and a repeated WithMasks adds its strings to the earlier ones.
func WithMasks(values ...string) SessionOption {
	masks := slices.Clone(values)
	return func(o *sessionOptions) {
		o.masks = append(o.masks, masks...)
	}
}

// WithFlags sets global options of rclone for the session by their names in the block
// main, like transfers, with the values as rclone parses them. bwlimit, tpslimit and
// tpslimit_burst are skipped: the limits are shared by the process. The option keeps its
// own copy of flags, and a repeated WithFlags adds its flags to the earlier ones.
func WithFlags(flags map[string]string) SessionOption {
	flags = maps.Clone(flags)
	return func(o *sessionOptions) {
		if o.flags == nil {
			o.flags = map[string]string{}
		}
		maps.Copy(o.flags, flags)
	}
}

// WithFilter sets the filter of the session; without it the session gets a filter that
// takes everything.
func WithFilter(f *filter.Filter) SessionOption {
	return func(o *sessionOptions) {
		o.filter = f
	}
}

// Session is a session of a source that runs rclone: its context carries a copy of the
// global config of rclone, the filter and the stats group of the session. Sessions are
// independent and may run in parallel.
type Session struct {
	name   string
	ctx    context.Context
	logger *slog.Logger
	masks  []string
	stats  *accounting.StatsInfo
	stop   chan struct{}
	done   chan struct{}
	closed sync.Once
	final  atomic.Pointer[Stats]
}

// Stats are the counters of the stats group of a session.
type Stats struct {
	TransferredFiles int64
	TransferredBytes int64
	Checks           int64
	Deletes          int64
	Errors           int64
}

// Open opens a session in the context ctx, which must not be nil. Without Configure
// before it Open sets rclone up for the process without limits: the logger of the
// session writes the records of the setup and the records of rclone that belong to no
// session are discarded. The error of the setup is returned by every Open. The config of
// the session is a copy of the config of ctx, the context of the command, with the flags,
// then the level by the logger of the session, max_stats_groups of the config of ctx,
// retries, low_level_retries, transfers and checkers at least 1, partial_suffix .part and
// inplace false over them; an unknown flag, a flag of the block filter and a wrong value
// are errors with the name of the flag. Until Close the session writes the record rclone
// stats once in a minute. A nil option is skipped.
func Open(ctx context.Context, opts ...SessionOption) (*Session, error) {
	var o sessionOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	logger := discardNil(o.logger)
	if _, err := configure(logger, nil, Limits{}); err != nil {
		return nil, err
	}
	ctx, ci := fs.AddConfig(ctx)
	groups := ci.MaxStatsGroups
	if err := applyFlags(ci, o.flags); err != nil {
		return nil, err
	}
	// The flags do not change what the package sets: the level by the logger, the limit
	// of the stats groups of the process, a small one drops the groups of the other
	// sessions and 0 panics, and the partial files.
	ci.LogLevel = rcloneLevel(logger)
	ci.MaxStatsGroups = groups
	// As ConfigInfo.Reload does, which configstruct.Set does not call: rclone panics on a
	// copy without a low level try, and a copy without transfers or checkers hangs.
	ci.Retries = max(ci.Retries, 1)
	ci.LowLevelRetries = max(ci.LowLevelRetries, 1)
	ci.Transfers = max(ci.Transfers, 1)
	ci.Checkers = max(ci.Checkers, 1)
	ci.PartialSuffix = partialSuffix
	ci.Inplace = false
	f := o.filter
	if f == nil {
		var err error
		f, err = filter.NewFilter(&filter.Options{
			MinAge:  fs.DurationOff,
			MaxAge:  fs.DurationOff,
			MinSize: -1,
			MaxSize: -1,
		})
		if err != nil {
			return nil, fmt.Errorf("rclone filter: %w", err)
		}
	}
	ctx = filter.ReplaceConfig(ctx, f)
	name := sessionPrefix() + strconv.FormatUint(sessionCount.Add(1), 10)
	ctx = accounting.WithStatsGroup(ctx, name)
	s := &Session{
		name:   name,
		ctx:    ctx,
		logger: logger,
		masks:  o.masks,
		stats:  accounting.StatsGroup(ctx, name),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	registry.mu.Lock()
	if registry.sessions == nil {
		registry.sessions = map[string]*Session{}
	}
	registry.sessions[name] = s
	for _, m := range s.masks {
		if !slices.Contains(registry.masks, m) {
			registry.masks = append(registry.masks, m)
		}
	}
	registry.mu.Unlock()
	go s.logStats(statsInterval)
	return s, nil
}

// applyFlags sets the flags in ci, the config of a session.
func applyFlags(ci *fs.ConfigInfo, flags map[string]string) error {
	values := configmap.Simple{}
	for _, name := range slices.Sorted(maps.Keys(flags)) {
		switch {
		case slices.Contains(limitOptions, name):
			continue
		case fs.OptionsRegistry[blockMain].Options.Get(name) != nil:
			values[name] = flags[name]
		case fs.OptionsRegistry[blockFilter].Options.Get(name) != nil:
			return fmt.Errorf("rclone flag %q is a filter option", name)
		default:
			return fmt.Errorf("unknown rclone flag %q", name)
		}
	}
	if err := configstruct.Set(values, ci); err != nil {
		return fmt.Errorf("rclone flags: %w", err)
	}
	return nil
}

// AddMasks adds strings that the session replaces with *** in the records of rclone from
// now on, such as the values of a token that an attempt read; an empty string masks
// nothing. It is safe to call while rclone runs, and Close keeps the masks in the
// process registry.
func (s *Session) AddMasks(values ...string) {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	masks := slices.Clone(s.masks)
	for _, m := range values {
		if m != "" && !slices.Contains(masks, m) {
			masks = append(masks, m)
		}
		if m != "" && !slices.Contains(registry.masks, m) {
			registry.masks = append(registry.masks, m)
		}
	}
	s.masks = masks
}

// Name is the name of the session: the name of its section of the config of rclone, which
// is in memory, and of its stats group.
func (s *Session) Name() string {
	return s.name
}

// Context is the context of the session: rclone runs in it with the config, the filter
// and the stats group of the session.
func (s *Session) Context() context.Context {
	return s.ctx
}

// Stats returns the counters of the session; after Close they are the counters at the
// moment of Close.
func (s *Session) Stats() Stats {
	if final := s.final.Load(); final != nil {
		return *final
	}
	return s.liveStats()
}

// liveStats returns the counters of the stats group of the session.
func (s *Session) liveStats() Stats {
	return Stats{
		TransferredFiles: s.stats.GetTransfers(),
		TransferredBytes: s.stats.GetBytes(),
		Checks:           s.stats.GetChecks(),
		Deletes:          s.stats.GetDeletes(),
		Errors:           s.stats.GetErrors(),
	}
}

// ResetErrors clears the errors of the session before a retry; the other counters keep
// their values.
func (s *Session) ResetErrors() {
	s.stats.ResetErrors()
}

// Close stops the record rclone stats, keeps the counters for Stats and deletes the stats
// group and the section of the config of the session. The masks of the session stay with
// the records of rclone that belong to no session. Close always returns nil, and a
// repeated Close does nothing.
func (s *Session) Close() error {
	s.closed.Do(func() {
		close(s.stop)
		<-s.done
		stats := s.liveStats()
		s.final.Store(&stats)
		registry.mu.Lock()
		delete(registry.sessions, s.name)
		registry.mu.Unlock()
		if call := rc.Calls.Get(statsDelete); call != nil {
			// The group may be gone already: rclone drops the oldest group when there
			// are more than max_stats_groups of them.
			_, _ = call.Fn(context.Background(), rc.Params{"group": s.name})
		}
		config.Data().DeleteSection(s.name)
	})
	return nil
}

// logStats writes the record rclone stats once in interval until Close.
func (s *Session) logStats(interval time.Duration) {
	defer close(s.done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			stats := s.Stats()
			s.logger.Info(msgStats,
				keyTransferredFiles, stats.TransferredFiles,
				keyTransferredBytes, stats.TransferredBytes,
				keyChecks, stats.Checks,
				keyDeletes, stats.Deletes,
				keyErrors, stats.Errors)
		}
	}
}
