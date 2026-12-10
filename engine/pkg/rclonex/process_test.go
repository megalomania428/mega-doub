// cspell:ignore bwlimit fdst fshttp fsrc rclonelog rclonex tpslimit

package rclonex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/filter"
	"github.com/rclone/rclone/fs/fshttp"
	rclonelog "github.com/rclone/rclone/fs/log"
	"github.com/rclone/rclone/fs/operations"

	"github.com/megalomania428/mega-doub/internal/project"
)

// The variables of the environment of the child of TestConfigure_signal with its
// directories.
const (
	signalSrcEnv = "MEGA_DOUB_TEST_RCLONEX_SRC"
	signalDstEnv = "MEGA_DOUB_TEST_RCLONEX_DST"
)

// cacheOwnEnv is the variable of the environment of the child of
// TestConfigure_cacheBackend with the directory for its own cache paths: the parent
// removes it after the child has exited, since the databases of the backend cache are
// open until then.
const cacheOwnEnv = "MEGA_DOUB_TEST_RCLONEX_OWN"

// The variables of the environment of the child of TestConfigure_limitsRecord with the
// limits and the values of the record rclone limits that it expects.
const (
	limitsEnvPrefix = "MEGA_DOUB_TEST_RCLONEX_LIMITS_"
	limitsBwEnv     = limitsEnvPrefix + "BW"
	limitsTPSEnv    = limitsEnvPrefix + "TPS"
	limitsBurstEnv  = limitsEnvPrefix + "BURST"
	wantBwEnv       = limitsEnvPrefix + "WANT_BW"
	wantTPSEnv      = limitsEnvPrefix + "WANT_TPS"
	wantBurstEnv    = limitsEnvPrefix + "WANT_BURST"
)

// signalExitCode is the exit code of the child of TestConfigure_signal after SIGINT.
const signalExitCode = 3

// The sizes of the copies and the number of the requests of the tests of the limits.
const (
	limitedSize = 8 << 20
	requests    = 10
)

// The setup removes RCLONE_* with one record, RCLONE_CONFIG_DIR included, keeps them
// removed after a storage opens, reloads the global options without them, runs once and
// writes nothing in the home and the XDG base directories.
func TestConfigure(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runConfigureChild(t)
		return
	}
	root := t.TempDir()
	runChild(t, t.Name(), root, "RCLONE_TRANSFERS=8", "RCLONE_FAKE_A=fake-a")
	checkHomes(t, root)
}

// runConfigureChild sets rclone up and checks the process in the child.
func runConfigureChild(t *testing.T) {
	rec, logger := newRecorder(slog.LevelDebug)
	if err := Configure(WithLogger(logger)); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}
	removed := rec.records(msgEnvRemoved)
	if len(removed) != 1 {
		t.Fatalf("records %q = %v, want one", msgEnvRemoved, removed)
	}
	names, _ := removed[0].attrs["variables"].([]string)
	for _, name := range []string{"RCLONE_TRANSFERS", "RCLONE_FAKE_A", "RCLONE_CONFIG_DIR"} {
		if !slices.Contains(names, name) {
			t.Errorf("variables = %q, want %s", names, name)
		}
		if _, ok := os.LookupEnv(name); ok {
			t.Errorf("%s is in the environment after Configure()", name)
		}
	}
	if got := fmt.Sprint(removed[0].attrs); strings.Contains(got, "fake-a") {
		t.Errorf("record %q = %s, want no values", msgEnvRemoved, got)
	}
	ci := fs.GetConfig(context.Background())
	want, err := strconv.Atoi(GlobalOptions()["transfers"].Default)
	if err != nil {
		t.Fatal(err)
	}
	if ci.Transfers != want {
		t.Errorf("transfers = %d, want the default %d", ci.Transfers, want)
	}
	if ci.LogLevel != fs.LogLevelDebug {
		t.Errorf("log level = %v, want %v", ci.LogLevel, fs.LogLevelDebug)
	}
	tmp, err := filepath.Abs(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := config.GetCacheDir()
	name := filepath.Base(cacheDir)
	prefix := project.Name + "-rclone-"
	if filepath.Dir(cacheDir) != tmp || !strings.HasPrefix(name, prefix) {
		t.Errorf("cache directory = %s, want %s/%s<random>", cacheDir, tmp, prefix)
	}
	if _, err := os.Stat(cacheDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Stat(%s) error = %v, want not exist", cacheDir, err)
	}
	if err := Configure(WithLogger(logger)); err != nil {
		t.Errorf("repeated Configure() error = %v", err)
	}
	if err := Configure(WithLimits(Limits{BwLimit: "1M"})); !errors.Is(err, errOtherLimits) {
		t.Errorf("Configure() with other limits error = %v, want %v", err, errOtherLimits)
	}
	if got := len(rec.records(msgEnvRemoved)) + len(rec.records(msgLimits)); got != 2 {
		t.Errorf("records of the setup = %d, want 2: the setup runs once", got)
	}
	s := openSession(t, WithSessionLogger(logger))
	dir := t.TempDir()
	writeFile(t, dir, "a.txt", 3)
	f := newFs(t, s, "local", dir, nil)
	entries, err := f.List(s.Context(), "")
	if err != nil || len(entries) != 1 {
		t.Errorf("List() = %v, %v, want a.txt", entries, err)
	}
	if _, ok := os.LookupEnv("RCLONE_CONFIG_DIR"); ok {
		t.Error("RCLONE_CONFIG_DIR is in the environment after NewFs()")
	}
}

// A wrong limit is the error of the setup for every call.
func TestConfigure_error(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runConfigureErrorChild(t)
		return
	}
	runChild(t, t.Name(), t.TempDir())
}

// runConfigureErrorChild sets rclone up with a wrong limit in the child.
func runConfigureErrorChild(t *testing.T) {
	err := Configure(WithLimits(Limits{TPSLimit: "fake-a"}))
	if err == nil || !strings.Contains(err.Error(), `"tpslimit"`) {
		t.Fatalf("Configure() error = %v, want one with \"tpslimit\"", err)
	}
	if got := Configure(); !errors.Is(got, err) {
		t.Errorf("repeated Configure() error = %v, want %v", got, err)
	}
	s, got := Open(context.Background())
	if s != nil || !errors.Is(got, err) {
		t.Errorf("Open() = %v, %v, want nil, %v", s, got, err)
	}
}

// The backend cache without explicit paths keeps its database and its chunks in the cache
// directory of the process and writes nothing in the home and the XDG base directories;
// the chunks follow an explicit db_path, and an explicit chunk_path leaves the database
// in the cache directory.
func TestConfigure_cacheBackend(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runCacheBackendChild(t)
		return
	}
	root := t.TempDir()
	own := filepath.Join(root, "own")
	if err := os.Mkdir(own, 0o700); err != nil {
		t.Fatal(err)
	}
	runChild(t, t.Name(), root, cacheOwnEnv+"="+own)
	checkHomes(t, root, "own")
}

// runCacheBackendChild opens the backend cache in three sessions in the child.
func runCacheBackendChild(t *testing.T) {
	if err := Configure(); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}
	cacheDir := config.GetCacheDir()
	defaultDir := filepath.Join(cacheDir, "cache-backend")
	own := os.Getenv(cacheOwnEnv)
	for _, tt := range []struct {
		name               string
		values             map[string]string
		wantDB, wantChunks string
	}{
		{name: "no paths", wantDB: defaultDir, wantChunks: defaultDir},
		{
			name:       "db_path",
			values:     map[string]string{"db_path": filepath.Join(own, "db")},
			wantDB:     filepath.Join(own, "db"),
			wantChunks: filepath.Join(own, "db"),
		},
		{
			name:       "chunk_path",
			values:     map[string]string{"chunk_path": filepath.Join(own, "chunks")},
			wantDB:     defaultDir,
			wantChunks: filepath.Join(own, "chunks"),
		},
	} {
		s := openSession(t)
		values := map[string]string{"remote": t.TempDir()}
		maps.Copy(values, tt.values)
		newFs(t, s, "cache", "", values)
		db := filepath.Join(tt.wantDB, s.Name()+".db")
		chunks := filepath.Join(tt.wantChunks, s.Name())
		for _, path := range []string{db, chunks} {
			if _, err := os.Stat(path); err != nil {
				t.Errorf("%s: Stat(%s) error = %v, want the path to exist", tt.name, path, err)
			}
		}
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "cache-backend" {
		t.Errorf("ReadDir(%s) = %v, %v, want only cache-backend", cacheDir, entries, err)
	}
}

// The limits of the setup act on a copy of the backend local and on the requests of
// rclone over HTTP, and the record rclone limits has them.
func TestConfigure_limits(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runLimitsChild(t)
		return
	}
	runChild(t, t.Name(), t.TempDir())
}

// runLimitsChild checks the limits in the child.
func runLimitsChild(t *testing.T) {
	rec, logger := newRecorder(slog.LevelDebug)
	limits := Limits{BwLimit: "1M", TPSLimit: "4", TPSLimitBurst: "2"}
	if err := Configure(WithLogger(logger), WithLimits(limits)); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}
	ci := fs.GetConfig(context.Background())
	bw := ci.BwLimit.LimitAt(time.Now()).Bandwidth
	if !bw.IsSet() || ci.TPSLimit != 4 ||
		ci.TPSLimitBurst != 2 {
		t.Errorf("global config: bwlimit %s, tpslimit %v, tpslimit_burst %d, want %+v",
			ci.BwLimit, ci.TPSLimit, ci.TPSLimitBurst, limits)
	}
	checkLimitsRecord(t, rec, ci.BwLimit.String(), "4", "2")
	for _, tt := range []struct {
		name string
		opts []ConfigureOption
		want error
	}{
		{name: "same limits", opts: []ConfigureOption{WithLimits(limits)}},
		{name: "no option", opts: nil},
		{
			name: "no limits",
			opts: []ConfigureOption{WithLimits(Limits{})},
			want: errOtherLimits,
		},
		{
			name: "other limits",
			opts: []ConfigureOption{WithLimits(Limits{BwLimit: "2M"})},
			want: errOtherLimits,
		},
		{
			name: "same values in other notation",
			opts: []ConfigureOption{WithLimits(Limits{
				BwLimit: "1Mi", TPSLimit: "4.0", TPSLimitBurst: "2",
			})},
		},
		{
			name: "same bwlimit in KiB",
			opts: []ConfigureOption{WithLimits(Limits{
				BwLimit: "1024k", TPSLimit: "4", TPSLimitBurst: "2",
			})},
		},
		{
			name: "other bwlimit",
			opts: []ConfigureOption{WithLimits(Limits{
				BwLimit: "1M:2M", TPSLimit: "4", TPSLimitBurst: "2",
			})},
			want: errOtherLimits,
		},
		{
			name: "one entry with a time, the same band all week",
			opts: []ConfigureOption{WithLimits(Limits{
				BwLimit: "12:00,1M", TPSLimit: "4", TPSLimitBurst: "2",
			})},
		},
		{
			name: "different bands at different times",
			opts: []ConfigureOption{WithLimits(Limits{
				BwLimit: "08:00,1M 20:00,2M", TPSLimit: "4", TPSLimitBurst: "2",
			})},
			want: errOtherLimits,
		},
		{
			name: "the same band as two entries",
			opts: []ConfigureOption{WithLimits(Limits{
				BwLimit: "08:00,1M 20:00,1Mi", TPSLimit: "4", TPSLimitBurst: "2",
			})},
		},
		{
			name: "other tpslimit",
			opts: []ConfigureOption{WithLimits(Limits{
				BwLimit: "1M", TPSLimit: "5", TPSLimitBurst: "2",
			})},
			want: errOtherLimits,
		},
		{
			name: "other burst",
			opts: []ConfigureOption{WithLimits(Limits{
				BwLimit: "1M", TPSLimit: "4", TPSLimitBurst: "3",
			})},
			want: errOtherLimits,
		},
		{
			name: "wrong value",
			opts: []ConfigureOption{WithLimits(Limits{BwLimit: "fake-a"})},
			want: errOtherLimits,
		},
	} {
		if err := Configure(tt.opts...); !errors.Is(err, tt.want) {
			t.Errorf("repeated Configure() with %s error = %v, want %v", tt.name, err, tt.want)
		}
	}
	s := openSession(t)
	if got := copyLimited(t, s); got < 2*time.Second {
		t.Errorf("a copy of %d bytes at 1M took %v, want at least 2s", limitedSize, got)
	}
	if got := request(t, s); got < 1500*time.Millisecond {
		t.Errorf("%d requests at tpslimit 4 took %v, want at least 1.5s", requests, got)
	}
}

// A repeated Configure with a timetable of bwlimit is an error only if the timetable
// puts other bandwidth at some moment of the week, whatever the order and the number of
// its entries.
func TestConfigure_limitsTimetable(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runLimitsTimetableChild(t)
		return
	}
	runChild(t, t.Name(), t.TempDir())
}

// runLimitsTimetableChild checks the repeated timetables in the child.
func runLimitsTimetableChild(t *testing.T) {
	const base = "08:00,1M 20:00,2M"
	if err := Configure(WithLimits(Limits{BwLimit: base})); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}
	for _, tt := range []struct {
		name    string
		bwLimit string
		want    error
	}{
		{name: "same", bwLimit: base},
		{name: "other order", bwLimit: "20:00,2M 08:00,1M"},
		{name: "extra boundary", bwLimit: "08:00,1M 12:00,1M 20:00,2M"},
		{name: "every day spelled out", bwLimit: "Sun-08:00,1M Mon-08:00,1M " +
			"Tue-08:00,1M Wed-08:00,1M Thu-08:00,1M Fri-08:00,1M Sat-08:00,1M " +
			"Sun-20:00,2M Mon-20:00,2M Tue-20:00,2M Wed-20:00,2M Thu-20:00,2M " +
			"Fri-20:00,2M Sat-20:00,2M"},
		{name: "other notation", bwLimit: "08:00,1024k 20:00,2Mi"},
		{name: "constant", bwLimit: "1M", want: errOtherLimits},
		{name: "other band", bwLimit: "08:00,1M 20:00,3M", want: errOtherLimits},
		{name: "other time", bwLimit: "08:00,1M 21:00,2M", want: errOtherLimits},
		{name: "one minute apart", bwLimit: "08:01,1M 20:00,2M", want: errOtherLimits},
		{name: "other upload", bwLimit: "08:00,1M 20:00,3M:2M", want: errOtherLimits},
		{name: "other download", bwLimit: "08:00,1M 20:00,2M:3M", want: errOtherLimits},
		{name: "one day other", bwLimit: "08:00,1M 20:00,2M Sat-20:00,1M",
			want: errOtherLimits},
		{name: "no limits", bwLimit: "off", want: errOtherLimits},
	} {
		err := Configure(WithLimits(Limits{BwLimit: tt.bwLimit}))
		if !errors.Is(err, tt.want) {
			t.Errorf("repeated Configure() with %s error = %v, want %v", tt.name, err,
				tt.want)
		}
	}
}

// Without Configure the first Open sets rclone up without limits and with its logger for
// the records of the setup.
func TestOpen_noLimits(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runNoLimitsChild(t)
		return
	}
	runChild(t, t.Name(), t.TempDir())
}

// runNoLimitsChild checks the absence of the limits in the child.
func runNoLimitsChild(t *testing.T) {
	rec, logger := newRecorder(slog.LevelDebug)
	s := openSession(t, WithSessionLogger(logger))
	ci := fs.GetConfig(context.Background())
	if bw := ci.BwLimit.LimitAt(time.Now()).Bandwidth; bw.IsSet() || ci.TPSLimit != 0 {
		t.Errorf(
			"global config: bwlimit %s, tpslimit %v, want no limits", ci.BwLimit, ci.TPSLimit,
		)
	}
	if ci.LogLevel != fs.LogLevelDebug {
		t.Errorf("log level = %v, want %v by the logger of the session", ci.LogLevel,
			fs.LogLevelDebug)
	}
	checkLimitsRecord(t, rec, ci.BwLimit.String(), "0", "1")
	for _, tt := range []struct {
		name   string
		limits Limits
		want   error
	}{
		{name: "off", limits: Limits{BwLimit: "off"}},
		{name: "off with a time", limits: Limits{BwLimit: "12:00,off"}},
		{name: "off by day and time", limits: Limits{BwLimit: "Mon-08:00,off 20:00,0"}},
		{name: "no transactions limit", limits: Limits{TPSLimit: "0", TPSLimitBurst: "0"}},
		{name: "a bandwidth limit", limits: Limits{BwLimit: "1M"}, want: errOtherLimits},
		{name: "a transactions limit", limits: Limits{TPSLimit: "1"}, want: errOtherLimits},
	} {
		if err := Configure(WithLimits(tt.limits)); !errors.Is(err, tt.want) {
			t.Errorf("repeated Configure() with %s error = %v, want %v", tt.name, err,
				tt.want)
		}
	}
	if got := copyLimited(t, s); got >= 3*time.Second {
		t.Errorf("a copy of %d bytes without limits took %v, want less than 3s",
			limitedSize, got)
	}
	if got := request(t, s); got >= 1500*time.Millisecond {
		t.Errorf("%d requests without limits took %v, want less than 1.5s", requests, got)
	}
}

// The record rclone limits has the values as rclone prints them and applies them: the
// burst of the transactions limiter is at least 1 while the limiter works, and tpslimit
// is printed as fmt.Sprint prints a float.
func TestConfigure_limitsRecord(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runLimitsRecordChild(t)
		return
	}
	for _, tt := range []struct {
		name                       string
		bw, tps, burst             string
		wantBw, wantTPS, wantBurst string
	}{
		{name: "defaults", wantTPS: "0", wantBurst: "1"},
		{name: "burst 0", tps: "4", burst: "0", wantTPS: "4", wantBurst: "1"},
		{name: "negative burst", tps: "4", burst: "-3", wantTPS: "4", wantBurst: "1"},
		{name: "burst", tps: "4", burst: "2", wantTPS: "4", wantBurst: "2"},
		{name: "no burst", tps: "4", wantTPS: "4", wantBurst: "1"},
		{name: "fraction", tps: "0.5", burst: "3", wantTPS: "0.5", wantBurst: "3"},
		{name: "small fraction", tps: "0.00001", burst: "0", wantTPS: "1e-05", wantBurst: "1"},
		{name: "no limiter", tps: "0", burst: "0", wantTPS: "0", wantBurst: "0"},
		{name: "burst without limiter", burst: "5", wantTPS: "0", wantBurst: "5"},
		{
			name: "bandwidth", bw: "1M", tps: "2.50", burst: "7",
			wantBw: "1Mi", wantTPS: "2.5", wantBurst: "7",
		},
		{name: "off", bw: "off", wantBw: "off", wantTPS: "0", wantBurst: "1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			runChild(t, "TestConfigure_limitsRecord", t.TempDir(),
				limitsBwEnv+"="+tt.bw, limitsTPSEnv+"="+tt.tps, limitsBurstEnv+"="+tt.burst,
				wantBwEnv+"="+tt.wantBw, wantTPSEnv+"="+tt.wantTPS,
				wantBurstEnv+"="+tt.wantBurst)
		})
	}
}

// runLimitsRecordChild checks the record rclone limits in the child.
func runLimitsRecordChild(t *testing.T) {
	rec, logger := newRecorder(slog.LevelDebug)
	limits := Limits{
		BwLimit:       os.Getenv(limitsBwEnv),
		TPSLimit:      os.Getenv(limitsTPSEnv),
		TPSLimitBurst: os.Getenv(limitsBurstEnv),
	}
	if err := Configure(WithLogger(logger), WithLimits(limits)); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}
	checkLimitsRecord(t, rec, os.Getenv(wantBwEnv), os.Getenv(wantTPSEnv),
		os.Getenv(wantBurstEnv))
}

// The values of RCLONE_* at the start of the process, valid for rclone, do not make the
// setup fail and do not change the options of any block.
func TestConfigure_rcloneEnvironment(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runRcloneEnvironmentChild(t)
		return
	}
	for _, tt := range []struct {
		name string
		env  []string
	}{
		{name: "windows event log level", env: []string{
			"RCLONE_WINDOWS_EVENT_LOG_LEVEL=DEBUG",
		}},
		{name: "windows event log level and log level", env: []string{
			"RCLONE_WINDOWS_EVENT_LOG_LEVEL=DEBUG", "RCLONE_LOG_LEVEL=DEBUG",
		}},
		{name: "log level", env: []string{"RCLONE_LOG_LEVEL=DEBUG"}},
		{name: "other blocks", env: []string{
			"RCLONE_MIN_SIZE=1k", "RCLONE_INCLUDE=*.txt", "RCLONE_TRANSFERS=8",
			"RCLONE_BWLIMIT=1k", "RCLONE_TPSLIMIT=5", "RCLONE_LOG_FILE_MAX_BACKUPS=3",
			"RCLONE_RETRIES=0",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			runChild(t, "TestConfigure_rcloneEnvironment", t.TempDir(), tt.env...)
		})
	}
}

// runRcloneEnvironmentChild checks the setup and the options of the blocks main, log and
// filter in the child.
func runRcloneEnvironmentChild(t *testing.T) {
	_, logger := newRecorder(slog.LevelInfo)
	if err := Configure(WithLogger(logger)); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}
	s, err := Open(context.Background(), WithSessionLogger(logger))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() { _ = s.Close() }()
	ci := fs.GetConfig(context.Background())
	transfers, err := strconv.Atoi(GlobalOptions()["transfers"].Default)
	if err != nil {
		t.Fatal(err)
	}
	if ci.LogLevel != fs.LogLevelNotice || ci.Transfers != transfers ||
		ci.BwLimit.String() != "" || ci.TPSLimit != 0 {
		t.Errorf("global config: log level %v, transfers %d, bwlimit %q, tpslimit %v, want "+
			"%v, %d, no limits", ci.LogLevel, ci.Transfers, ci.BwLimit, ci.TPSLimit,
			fs.LogLevelNotice, transfers)
	}
	if got := rclonelog.Opt.WindowsEventLogLevel; got != fs.LogLevelOff {
		t.Errorf("windows_event_log_level = %v, want %v", got, fs.LogLevelOff)
	}
	if filter.Opt.MinSize != -1 || len(filter.Opt.IncludeRule) != 0 {
		t.Errorf("filter: min_size %v, include %q, want the defaults", filter.Opt.MinSize,
			filter.Opt.IncludeRule)
	}
	if f := filter.GetConfig(context.Background()); !f.InActive() {
		t.Error("the global filter has rules, want none")
	}
}

// checkLimitsRecord checks the only record rclone limits of rec.
func checkLimitsRecord(
	t *testing.T, rec *recorder, bwLimit, tpsLimit, burst string,
) {
	t.Helper()
	records := rec.records(msgLimits)
	if len(records) != 1 {
		t.Fatalf("records %q = %v, want one", msgLimits, records)
	}
	got := records[0]
	want := map[string]any{
		optBwLimit: bwLimit, optTPSLimit: tpsLimit, optTPSLimitBurst: burst,
	}
	if got.level != slog.LevelInfo || !reflect.DeepEqual(got.attrs, want) {
		t.Errorf("record %q = %v %#v, want %v %#v", msgLimits, got.level, got.attrs,
			slog.LevelInfo, want)
	}
}

// copyLimited copies a file of limitedSize bytes between two local directories in the
// session and returns how long the copy took.
func copyLimited(t *testing.T, s *Session) time.Duration {
	t.Helper()
	src := t.TempDir()
	writeFile(t, src, "big", limitedSize)
	return copyFile(t, s, newFs(t, s, "local", t.TempDir(), nil), src, "big")
}

// request makes requests to an HTTP server of the test with the client of rclone in the
// session and returns how long they took.
func request(t *testing.T, s *Session) time.Duration {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(
		w http.ResponseWriter, _ *http.Request,
	) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()
	client := fshttp.NewClient(s.Context())
	start := time.Now()
	for range requests {
		resp, err := client.Get(server.URL)
		if err != nil {
			t.Fatalf("Get() error = %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	return time.Since(start)
}

// SIGINT during a copy without inplace cancels the context of the process, as in
// engine/cmd/mega-doub/main.go, and the child exits with its own code, not with 130 of
// the handler of rclone.
func TestConfigure_signal(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runSignalChild(t)
		return
	}
	if runtime.GOOS == "windows" {
		t.Skip("no SIGINT to a child on Windows")
	}
	root := t.TempDir()
	src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
	for _, dir := range []string{src, dst} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, src, "big", 2*limitedSize)
	cmd := childCommand(t, t.Name(), root, signalSrcEnv+"="+src, signalDstEnv+"="+dst)
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute)
	for {
		partial, err := filepath.Glob(filepath.Join(dst, "*"+partialSuffix))
		if err != nil {
			t.Fatal(err)
		}
		if len(partial) > 0 {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("no partial file in a minute, output:\n%s", out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != signalExitCode {
		t.Fatalf("child: %v, want the exit code %d, output:\n%s", err, signalExitCode,
			out.String())
	}
	checkHomes(t, root, "src", "dst")
}

// runSignalChild copies a big file at a low limit until SIGINT in the child and exits
// with signalExitCode once the copy has stopped with the context cancelled.
func runSignalChild(t *testing.T) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	if err := Configure(WithLimits(Limits{BwLimit: "1M"})); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}
	s, err := Open(ctx)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	fdst := newFs(t, s, "local", os.Getenv(signalDstEnv), nil)
	fsrc, err := fs.NewFs(s.Context(), os.Getenv(signalSrcEnv))
	if err != nil {
		t.Fatalf("NewFs() error = %v", err)
	}
	err = operations.CopyFile(s.Context(), fdst, fsrc, "big", "big")
	if ctx.Err() == nil {
		t.Fatalf("CopyFile() error = %v before SIGINT", err)
	}
	stop()
	os.Exit(signalExitCode)
}

func Test_rcloneLevel(t *testing.T) {
	type args struct {
		level slog.Level
	}
	tests := []struct {
		name string
		args args
		want fs.LogLevel
	}{
		{name: "debug", args: args{level: slog.LevelDebug}, want: fs.LogLevelDebug},
		{name: "info", args: args{level: slog.LevelInfo}, want: fs.LogLevelNotice},
		{name: "warn", args: args{level: slog.LevelWarn}, want: fs.LogLevelWarning},
		{name: "error", args: args{level: slog.LevelError}, want: fs.LogLevelError},
		{name: "above error", args: args{level: slog.LevelError + 4}, want: fs.LogLevelError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, logger := newRecorder(tt.args.level)
			if got := rcloneLevel(logger); got != tt.want {
				t.Errorf("rcloneLevel() = %v, want %v", got, tt.want)
			}
		})
	}
	t.Run("discard", func(t *testing.T) {
		if got := rcloneLevel(discardNil(nil)); got != fs.LogLevelError {
			t.Errorf("rcloneLevel() = %v, want %v", got, fs.LogLevelError)
		}
	})
}
