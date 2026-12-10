// cspell:ignore bwlimit configmap configstruct rclonex tpslimit unsetenv

// Package rclonex is documented in rclonex.go.
package rclonex

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/configstruct"
	"github.com/rclone/rclone/lib/atexit"

	"github.com/megalomania428/mega-doub/internal/project"
)

// The msgs of the records of the setup of the process.
const (
	msgEnvRemoved = "rclone environment removed"
	msgLimits     = "rclone limits"
)

// envPrefix starts the names of the variables of the environment that rclone reads.
const envPrefix = "RCLONE_"

// The global options of rclone that only the setup of the process sets: they are shared
// by all the sessions.
const (
	optBwLimit       = "bwlimit"
	optTPSLimit      = "tpslimit"
	optTPSLimitBurst = "tpslimit_burst"
)

// cacheDirPrefix starts the name of the cache directory of rclone, which is in the
// temporary directory of the process and has a random end.
func cacheDirPrefix() string {
	return project.Name + "-rclone-"
}

// errOtherLimits is the error of a repeated Configure with limits other than those of the
// setup.
var errOtherLimits = errors.New("rclone is already configured with other limits")

// Limits are the limits shared by all the sessions of the process: the values of the
// global options bwlimit, tpslimit and tpslimit_burst of rclone as rclone parses them. An
// empty value keeps the default of rclone, that is no limit.
type Limits struct {
	BwLimit       string
	TPSLimit      string
	TPSLimitBurst string
}

// ConfigureOption is an option of Configure.
type ConfigureOption func(*configureOptions)

// configureOptions are the settings of Configure.
type configureOptions struct {
	logger *slog.Logger
	limits *Limits
}

// WithLogger sets the base logger of the process, a logger without the fields target and
// source: it writes the records of the setup and the records of rclone that belong to no
// session, and its level sets the level of the global config of rclone. A nil logger
// discards the records.
func WithLogger(logger *slog.Logger) ConfigureOption {
	return func(o *configureOptions) {
		o.logger = logger
	}
}

// WithLimits sets the limits of the process; empty Limits are no limits.
func WithLimits(limits Limits) ConfigureOption {
	return func(o *configureOptions) {
		o.limits = &limits
	}
}

// limitKey is what limits do for rclone: equal keys are equal limits, whatever the
// notation of the values.
type limitKey struct {
	bwLimit  string
	tpsLimit float64
	burst    int
}

// newLimitKey returns the key of the limits in ci as rclone applies them: the bandwidth
// of the timetable at every minute of the week, no transactions limit at tpslimit 0 or
// less, and at least 1 for the burst of the transactions limiter, as
// accounting.StartLimitTPS takes it.
func newLimitKey(ci *fs.ConfigInfo) limitKey {
	var key limitKey
	key.bwLimit = timetableKey(ci.BwLimit)
	if ci.TPSLimit > 0 {
		key.tpsLimit = ci.TPSLimit
		key.burst = max(ci.TPSLimitBurst, 1)
	}
	return key
}

// timetableKey describes what the timetable does: the runs of minutes of the week with
// the same upload and download bandwidth, where a bandwidth of 0 or less is no limit. It
// is empty if the timetable limits nothing, and it does not depend on the notation of
// the timetable.
func timetableKey(table fs.BwTimetable) string {
	const minutesInWeek = 7 * 24 * 60
	// 2023-01-01 is a Sunday, the day 0 of rclone.
	week := time.Date(2023, time.January, 1, 0, 0, 0, 0, time.UTC)
	var key strings.Builder
	var last fs.BwPair
	limited := false
	for minute := range minutesInWeek {
		pair := table.LimitAt(week.Add(time.Duration(minute) * time.Minute)).Bandwidth
		pair.Tx, pair.Rx = max(pair.Tx, 0), max(pair.Rx, 0)
		if minute > 0 && pair == last {
			continue
		}
		last = pair
		limited = limited || pair.IsSet()
		fmt.Fprintf(&key, "%d:%d:%d,", minute, pair.Tx, pair.Rx)
	}
	if !limited {
		return ""
	}
	return key.String()
}

// setLimits sets the limits in ci as rclone parses them; an empty value keeps the value
// of ci.
func setLimits(ci *fs.ConfigInfo, limits Limits) error {
	return configstruct.Set(configmap.Simple{
		optBwLimit:       limits.BwLimit,
		optTPSLimit:      limits.TPSLimit,
		optTPSLimitBurst: limits.TPSLimitBurst,
	}, ci)
}

// setup is the setup of rclone in the process, which runs once: the key of the limits of
// the setup and the limits that rclone had before it, which empty values of a repeated
// call keep.
var setup struct {
	once     sync.Once
	err      error
	limits   limitKey
	defaults fs.ConfigInfo
}

// registry is what the handler of the records of rclone needs: the base logger, the open
// sessions by name and the masks of all the sessions opened in the process, the closed
// ones included.
var registry struct {
	mu       sync.RWMutex
	base     *slog.Logger
	sessions map[string]*Session
	masks    []string
}

// Configure sets up the global state of rclone once for the process: the config of rclone
// only in memory, no RCLONE_* in the environment, the global options reloaded without
// them, the cache directory of rclone in the temporary directory, the level of the global
// config by the base logger, the limits, the signals of SIGINT and SIGTERM left to the
// process and the accounting of rclone started. The command calls it before the
// collection with the limits and the base logger; without the call the first Open sets
// rclone up without limits. A repeated call returns the error of the setup, if any, and
// errOtherLimits if it has WithLimits with limits that act differently from those of the
// setup, empty Limits included, while the same limits in another notation, like 1M and
// 1Mi, are not an error; its logger is not used. A nil option is skipped.
func Configure(opts ...ConfigureOption) error {
	var o configureOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	var limits Limits
	if o.limits != nil {
		limits = *o.limits
	}
	ran, err := configure(o.logger, o.logger, limits)
	if err != nil {
		return err
	}
	if !ran && o.limits != nil {
		ci := setup.defaults
		if setLimits(&ci, limits) != nil || newLimitKey(&ci) != setup.limits {
			return errOtherLimits
		}
	}
	return nil
}

// configure runs the setup once for the process: logger writes the records of the setup
// and sets the level of the global config, base writes the records of rclone that belong
// to no session; nil discards. It tells whether this very call has run the setup and
// returns the error of the setup, the same for every call.
func configure(logger, base *slog.Logger, limits Limits) (bool, error) {
	ran := false
	setup.once.Do(func() {
		ran = true
		setup.err = setUp(discardNil(logger), discardNil(base), limits)
	})
	return ran, setup.err
}

// setUp sets up the global state of rclone; the order of the steps matters.
func setUp(logger, base *slog.Logger, limits Limits) error {
	registry.mu.Lock()
	registry.base = base
	registry.mu.Unlock()
	fs.SetLogger(handler{})
	if err := config.SetConfigPath(""); err != nil {
		return fmt.Errorf("rclone config in memory: %w", err)
	}
	// The first load of the config sets RCLONE_CONFIG_DIR, which removeEnv removes then.
	config.LoadedData()
	if err := removeEnv(logger); err != nil {
		return err
	}
	// The global options took RCLONE_* in the init of rclone: they are loaded again
	// without them, which also resets every global option to its default.
	if err := resetOptions(); err != nil {
		return err
	}
	if err := fs.GlobalOptionsInit(); err != nil {
		return fmt.Errorf("rclone global options: %w", err)
	}
	oldCacheDir := config.GetCacheDir()
	cacheDir := filepath.Join(os.TempDir(), cacheDirPrefix()+rand.Text())
	if err := config.SetCacheDir(cacheDir); err != nil {
		return fmt.Errorf("rclone cache directory: %w", err)
	}
	moveCacheDefaults(oldCacheDir, config.GetCacheDir())
	ci := fs.GetConfig(context.Background())
	ci.LogLevel = rcloneLevel(logger)
	setup.defaults = fs.ConfigInfo{
		BwLimit:       ci.BwLimit,
		TPSLimit:      ci.TPSLimit,
		TPSLimitBurst: ci.TPSLimitBurst,
	}
	if err := setLimits(ci, limits); err != nil {
		return fmt.Errorf("rclone limits: %w", err)
	}
	setup.limits = newLimitKey(ci)
	atexit.IgnoreSignals()
	accounting.Start(context.Background())
	burst := ci.TPSLimitBurst
	if ci.TPSLimit > 0 {
		burst = max(burst, 1)
	}
	logger.Info(msgLimits,
		optBwLimit, ci.BwLimit.String(),
		optTPSLimit, fmt.Sprint(ci.TPSLimit),
		optTPSLimitBurst, strconv.Itoa(burst))
	return nil
}

// resetOptions sets the options of every block of the global options to their defaults,
// without Reload. The init of rclone put RCLONE_* in them, and the Reload of one block
// checks the state of another: main refuses the log level of its config when the block
// log still has the level of the Windows event log from the environment. An option is
// zeroed first, since configstruct.Set keeps the value for an empty default that the
// type cannot parse, like bwlimit.
func resetOptions() error {
	for _, name := range slices.Sorted(maps.Keys(fs.OptionsRegistry)) {
		oi := fs.OptionsRegistry[name]
		if oi.Opt == nil || oi.Options == nil {
			continue
		}
		items, err := configstruct.Items(oi.Opt)
		if err != nil {
			return fmt.Errorf("rclone %s options: %w", name, err)
		}
		for _, item := range items {
			if item.Value != nil && oi.Options.Get(item.Name) != nil {
				item.Set(reflect.Zero(reflect.TypeOf(item.Value)).Interface())
			}
		}
		if err := configstruct.Set(fs.ConfigMap("", oi.Options, "", nil), oi.Opt); err != nil {
			return fmt.Errorf("rclone %s options: %w", name, err)
		}
	}
	return nil
}

// moveCacheDefaults moves the defaults of the options of the backends that point into the
// old cache directory of rclone, which some backends compute in their init, into the new
// one. The description of the backends is built first, so that it keeps the defaults of
// rclone and does not depend on the random name of the new directory.
func moveCacheDefaults(oldDir, newDir string) {
	backends()
	for _, info := range fs.Registry {
		for i := range info.Options {
			opt := &info.Options[i]
			path, ok := opt.Default.(string)
			if !ok || path == "" || isUnder(newDir, path) {
				continue
			}
			if rel, ok := relUnder(oldDir, path); ok {
				opt.Default = filepath.Join(newDir, rel)
			}
		}
	}
}

// isUnder tells whether path is dir or is inside it.
func isUnder(dir, path string) bool {
	_, ok := relUnder(dir, path)
	return ok
}

// relUnder returns path relative to dir, if path is dir or is inside it.
func relUnder(dir, path string) (string, bool) {
	rel, err := filepath.Rel(dir, path)
	up := ".." + string(filepath.Separator)
	if err != nil || rel == ".." || strings.HasPrefix(rel, up) {
		return "", false
	}
	return rel, true
}

// removeEnv removes RCLONE_* from the environment of the process and writes their names,
// if any, in one record of logger.
func removeEnv(logger *slog.Logger) error {
	var removed []string
	for _, pair := range os.Environ() {
		name, _, _ := strings.Cut(pair, "=")
		if name != "" && hasEnvPrefix(name) {
			removed = append(removed, name)
		}
	}
	for _, name := range removed {
		if err := os.Unsetenv(name); err != nil {
			return fmt.Errorf("unset %s: %w", name, err)
		}
	}
	if len(removed) > 0 {
		logger.Debug(msgEnvRemoved, "variables", removed)
	}
	return nil
}

// hasEnvPrefix tells whether the name of a variable starts with RCLONE_, in any case on
// Windows, where the names of the environment do not depend on the case.
func hasEnvPrefix(name string) bool {
	if runtime.GOOS == "windows" {
		name = strings.ToUpper(name)
	}
	return strings.HasPrefix(name, envPrefix)
}

// rcloneLevel is the level of rclone for logger: debug for debug, notice for info, since
// the level info of rclone is its verbose output, warning for warn and error for the
// rest.
func rcloneLevel(logger *slog.Logger) fs.LogLevel {
	ctx := context.Background()
	switch {
	case logger.Enabled(ctx, slog.LevelDebug):
		return fs.LogLevelDebug
	case logger.Enabled(ctx, slog.LevelInfo):
		return fs.LogLevelNotice
	case logger.Enabled(ctx, slog.LevelWarn):
		return fs.LogLevelWarning
	}
	return fs.LogLevelError
}

// discardNil returns logger, or a logger that discards the records for nil.
func discardNil(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return logger
}
