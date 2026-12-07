// cspell:ignore synctest wctx

package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/retry"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

var runIDPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{8}$`)

func TestCollect(t *testing.T) {
	tests := []struct {
		name      string
		edit      func(cfg *config.Config)
		noConfig  bool
		noFactory bool
		wantErr   error
	}{
		{name: "valid"},
		{name: "no configuration", noConfig: true, wantErr: errNoConfig},
		{name: "no transport factory", noFactory: true, wantErr: errNoFactory},
		{
			name:    "parallel targets below 1",
			edit:    func(cfg *config.Config) { cfg.Global.ParallelTargets = 0 },
			wantErr: errParallelTargets,
		},
		{
			name:    "parallel sources below 1",
			edit:    func(cfg *config.Config) { cfg.Global.ParallelSources = -1 },
			wantErr: errParallelSources,
		},
		{
			name:    "empty copy directory",
			edit:    func(cfg *config.Config) { cfg.Global.CopyDir = "" },
			wantErr: errNoCopyDir,
		},
		{
			name:    "relative copy directory",
			edit:    func(cfg *config.Config) { cfg.Global.CopyDir = "copy" },
			wantErr: errCopyDirRelative,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newConfig(t, newTarget("a", stub("s", nil)))
			if tt.edit != nil {
				tt.edit(cfg)
			}
			opts := []Option{WithBuilder(buildStub)}
			if !tt.noConfig {
				opts = append(opts, WithConfig(cfg))
			}
			if !tt.noFactory {
				opts = append(opts, WithTransportFactory(stubFactory))
			}
			got, err := Collect(t.Context(), opts...)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Collect() error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				if got != nil {
					t.Errorf("Collect() = %+v, want nil with the error", got)
				}
				return
			}
			if !runIDPattern.MatchString(got.RunID) {
				t.Errorf("RunID = %q, want the generated identifier", got.RunID)
			}
		})
	}
}

func Test_newRunID(t *testing.T) {
	tests := []struct {
		name       string
		now        time.Time
		wantPrefix string
	}{
		{
			name:       "utc",
			now:        time.Date(2026, 12, 3, 10, 15, 0, 0, time.UTC),
			wantPrefix: "20261203T101500Z-",
		},
		{
			name:       "other zone",
			now:        time.Date(2026, 12, 3, 13, 15, 0, 0, time.FixedZone("east", 3*3600)),
			wantPrefix: "20261203T101500Z-",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := newRunID(tt.now)
			if !strings.HasPrefix(got, tt.wantPrefix) || !runIDPattern.MatchString(got) {
				t.Errorf("newRunID() = %q, want %s and 8 hexadecimal digits", got, tt.wantPrefix)
			}
			if again := newRunID(tt.now); again == got {
				t.Errorf("newRunID() returned %q twice, want random suffixes", got)
			}
		})
	}
}

// TestCollect_records checks the states and records of one target "a" with one source
// "s".
func TestCollect_records(t *testing.T) {
	const secretText = "hunter2"
	mask := WithMask(func(s string) string {
		return strings.ReplaceAll(s, secretText, "***")
	})
	skipTarget := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
		if sc.Source == "" {
			return &source.SkipError{Reason: "frozen"}
		}
		return work(ctx, nil)
	})
	skipSource := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
		if sc.Source != "" {
			return fmt.Errorf("pre: %w", &source.SkipError{Reason: "frozen"})
		}
		return work(ctx, nil)
	})
	postFails := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
		err := work(ctx, nil)
		if sc.Source == "" {
			return errors.Join(err, errors.New("post failed"))
		}
		return err
	})
	preFails := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
		if sc.Source == "" {
			return errors.New("pre failed")
		}
		return work(ctx, nil)
	})
	noWork := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
		if sc.Source == "" {
			return nil
		}
		return work(ctx, nil)
	})
	skipAfter := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
		if err := work(ctx, nil); err != nil || sc.Source != "" {
			return err
		}
		return &source.SkipError{Reason: "frozen"}
	})
	dropError := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
		err := work(ctx, nil)
		if sc.Source != "" {
			return nil
		}
		return err
	})
	refused := WithTransportFactory(
		func(context.Context, config.TargetSettings) (transport.Transport, error) {
			return nil, errors.New("refused")
		})
	dropRelease := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
		if sc.Source != "" {
			return work(ctx, nil)
		}
		_ = work(ctx, func(context.Context) error { return errors.New("thaw failed") })
		return nil
	})
	skipDropRelease := WithWrapper(
		func(ctx context.Context, sc Scope, work Work) error {
			if sc.Source != "" {
				return work(ctx, nil)
			}
			_ = work(ctx, func(context.Context) error { return errors.New("thaw failed") })
			return &source.SkipError{Reason: "frozen"}
		})
	secretFactory := WithTransportFactory(
		func(context.Context, config.TargetSettings) (transport.Transport, error) {
			return nil, errors.New("login " + secretText + " rejected")
		})
	secretSkipTarget := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
		if sc.Source == "" {
			return &source.SkipError{Reason: secretText}
		}
		return work(ctx, nil)
	})
	skipFactory := WithTransportFactory(
		func(context.Context, config.TargetSettings) (transport.Transport, error) {
			return nil, &source.SkipError{Reason: "offline"}
		})
	report := func(r *source.Report, err error) runFunc {
		return func(context.Context, *source.Runtime, string) (*source.Report, error) {
			return r, err
		}
	}
	failedSource := SourceResult{ID: "s", State: StateFailed}
	tests := []struct {
		name        string
		src         *stubConfig
		opts        []Option
		wantTarget  State
		wantSource  SourceResult
		wantRecords []record
		wantCounts  counts
		wantFile    string // a file under copy_dir that stays
	}{
		{
			name: "completed with a warning and an artifact",
			src: stub("s", func(_ context.Context, _ *source.Runtime, dst string) (
				*source.Report, error,
			) {
				path := filepath.Join(dst, "data.txt")
				if err := os.WriteFile(path, []byte("abc"), 0o600); err != nil {
					return nil, err
				}
				return &source.Report{
					Artifacts: []source.Artifact{
						{Path: path, Kind: source.KindArchive, Bytes: 3},
					},
					Bytes:    3,
					Files:    1,
					Warnings: []string{"slow disk"},
				}, nil
			}),
			wantTarget: StateOK,
			wantSource: SourceResult{
				ID: "s", State: StateOK, Bytes: 3, Files: 1, Warnings: []string{"slow disk"},
				Artifacts: []source.Artifact{
					{Path: "a/s/data.txt", Kind: source.KindArchive, Bytes: 3},
				},
			},
			wantRecords: []record{
				{
					"level": "INFO", "msg": "source completed", "target": "a", "source": "s",
					"duration_ms": "set", "bytes": 3.0, "files": 1.0, "warnings": 1.0,
				},
				{
					"level": "WARN", "msg": "source warning", "target": "a", "source": "s",
					"text": "slow disk",
				},
			},
			wantCounts: counts{sources: 1},
			wantFile:   "a/s/data.txt",
		},
		{
			name: "run error keeps the data",
			src: stub("s", func(_ context.Context, _ *source.Runtime, dst string) (
				*source.Report, error,
			) {
				path := filepath.Join(dst, "part.txt")
				if err := os.WriteFile(path, []byte("ab"), 0o600); err != nil {
					return nil, err
				}
				return nil, errors.New("disk full")
			}),
			wantTarget: StateOK,
			wantSource: failedSource,
			wantRecords: []record{{
				"level": "ERROR", "msg": "source failed", "target": "a", "source": "s",
				"error": "disk full",
			}},
			wantCounts: counts{sources: 1, failed: 1},
			wantFile:   "a/s/part.txt",
		},
		{
			name: "build error",
			src: &stubConfig{
				SourceBase: config.SourceBase{ID: "s"}, buildErr: errors.New("broken"),
			},
			wantTarget: StateOK,
			wantSource: failedSource,
			wantRecords: []record{{
				"level": "ERROR", "msg": "source failed", "target": "a", "source": "s",
				"error": "build the source: broken",
			}},
			wantCounts: counts{sources: 1, failed: 1},
		},
		{
			name:       "transport error",
			src:        stub("s", nil),
			opts:       []Option{refused},
			wantTarget: StateFailed,
			wantSource: failedSource,
			wantRecords: []record{{
				"level": "ERROR", "msg": "target failed", "target": "a",
				"error": "create the transport: refused",
			}},
			wantCounts: counts{sources: 1, failed: 1},
		},
		{
			name: "skip from the builder fails",
			src: &stubConfig{
				SourceBase: config.SourceBase{ID: "s"},
				buildErr:   fmt.Errorf("plugin: %w", &source.SkipError{Reason: "disabled"}),
			},
			wantTarget: StateOK,
			wantSource: failedSource,
			wantRecords: []record{{
				"level": "ERROR", "msg": "source failed", "target": "a", "source": "s",
				"error": "build the source: plugin: skipped: disabled",
			}},
			wantCounts: counts{sources: 1, failed: 1},
		},
		{
			name:       "skip from the factory fails",
			src:        stub("s", nil),
			opts:       []Option{skipFactory},
			wantTarget: StateFailed,
			wantSource: failedSource,
			wantRecords: []record{{
				"level": "ERROR", "msg": "target failed", "target": "a",
				"error": "create the transport: skipped: offline",
			}},
			wantCounts: counts{sources: 1, failed: 1},
		},
		{
			name:       "skip from the target wrapper after the sources",
			src:        stub("s", nil),
			opts:       []Option{skipAfter},
			wantTarget: StateSkipped,
			wantSource: SourceResult{ID: "s", State: StateOK},
			wantRecords: []record{
				{
					"level": "INFO", "msg": "source completed", "target": "a", "source": "s",
					"duration_ms": "set", "bytes": 0.0, "files": 0.0, "warnings": 0.0,
				},
				{
					"level": "WARN", "msg": "target skipped", "target": "a", "reason": "frozen",
				},
			},
			wantCounts: counts{sources: 1},
		},
		{
			name:       "target wrapper drops the release error",
			src:        stub("s", nil),
			opts:       []Option{dropRelease},
			wantTarget: StateFailed,
			wantSource: SourceResult{ID: "s", State: StateOK},
			wantRecords: []record{
				{
					"level": "INFO", "msg": "source completed", "target": "a", "source": "s",
					"duration_ms": "set", "bytes": 0.0, "files": 0.0, "warnings": 0.0,
				},
				{
					"level": "ERROR", "msg": "target failed", "target": "a",
					"error": "thaw failed",
				},
			},
			wantCounts: counts{sources: 1},
		},
		{
			name:       "target wrapper skips after the release error",
			src:        stub("s", nil),
			opts:       []Option{skipDropRelease},
			wantTarget: StateFailed,
			wantSource: SourceResult{ID: "s", State: StateOK},
			wantRecords: []record{
				{
					"level": "INFO", "msg": "source completed", "target": "a", "source": "s",
					"duration_ms": "set", "bytes": 0.0, "files": 0.0, "warnings": 0.0,
				},
				{
					"level": "ERROR", "msg": "target failed", "target": "a",
					"error": "skipped: frozen\nthaw failed",
				},
			},
			wantCounts: counts{sources: 1},
		},
		{
			name:       "source wrapper drops the error",
			src:        stub("s", report(nil, errors.New("disk full"))),
			opts:       []Option{dropError},
			wantTarget: StateOK,
			wantSource: failedSource,
			wantRecords: []record{{
				"level": "ERROR", "msg": "source failed", "target": "a", "source": "s",
				"error": "disk full",
			}},
			wantCounts: counts{sources: 1, failed: 1},
		},
		{
			name:       "skip from run",
			src:        stub("s", report(nil, &source.SkipError{Reason: "maintenance"})),
			wantTarget: StateOK,
			wantSource: SourceResult{ID: "s", State: StateSkipped},
			wantRecords: []record{{
				"level": "WARN", "msg": "source skipped", "target": "a", "source": "s",
				"reason": "maintenance",
			}},
			wantCounts: counts{sources: 1, skipped: 1},
		},
		{
			name:       "skip from the target wrapper",
			src:        stub("s", nil),
			opts:       []Option{skipTarget},
			wantTarget: StateSkipped,
			wantSource: SourceResult{ID: "s", State: StateSkipped},
			wantRecords: []record{{
				"level": "WARN", "msg": "target skipped", "target": "a", "reason": "frozen",
			}},
			wantCounts: counts{sources: 1, skipped: 1},
		},
		{
			name:       "skip from the source wrapper",
			src:        stub("s", nil),
			opts:       []Option{skipSource},
			wantTarget: StateOK,
			wantSource: SourceResult{ID: "s", State: StateSkipped},
			wantRecords: []record{{
				"level": "WARN", "msg": "source skipped", "target": "a", "source": "s",
				"reason": "frozen",
			}},
			wantCounts: counts{sources: 1, skipped: 1},
		},
		{
			name:       "target wrapper error after the sources",
			src:        stub("s", nil),
			opts:       []Option{postFails},
			wantTarget: StateFailed,
			wantSource: SourceResult{ID: "s", State: StateOK},
			wantRecords: []record{
				{
					"level": "INFO", "msg": "source completed", "target": "a", "source": "s",
					"duration_ms": "set", "bytes": 0.0, "files": 0.0, "warnings": 0.0,
				},
				{
					"level": "ERROR", "msg": "target failed", "target": "a",
					"error": "post failed",
				},
			},
			wantCounts: counts{sources: 1},
		},
		{
			name:       "target wrapper error before the sources",
			src:        stub("s", nil),
			opts:       []Option{preFails},
			wantTarget: StateFailed,
			wantSource: failedSource,
			wantRecords: []record{{
				"level": "ERROR", "msg": "target failed", "target": "a", "error": "pre failed",
			}},
			wantCounts: counts{sources: 1, failed: 1},
		},
		{
			name:       "target wrapper without the work",
			src:        stub("s", nil),
			opts:       []Option{noWork},
			wantTarget: StateFailed,
			wantSource: failedSource,
			wantRecords: []record{{
				"level": "ERROR", "msg": "target failed", "target": "a",
				"error": errTargetNoWork.Error(),
			}},
			wantCounts: counts{sources: 1, failed: 1},
		},
		{
			name: "masked warning",
			src: stub("s", report(&source.Report{
				Warnings: []string{"password " + secretText + " is old"},
			}, nil)),
			opts:       []Option{mask},
			wantTarget: StateOK,
			wantSource: SourceResult{
				ID: "s", State: StateOK, Warnings: []string{"password *** is old"},
			},
			wantRecords: []record{
				{
					"level": "INFO", "msg": "source completed", "target": "a", "source": "s",
					"duration_ms": "set", "bytes": 0.0, "files": 0.0, "warnings": 1.0,
				},
				{
					"level": "WARN", "msg": "source warning", "target": "a", "source": "s",
					"text": "password *** is old",
				},
			},
			wantCounts: counts{sources: 1},
		},
		{
			name:       "masked error",
			src:        stub("s", report(nil, errors.New("login "+secretText+" rejected"))),
			opts:       []Option{mask},
			wantTarget: StateOK,
			wantSource: failedSource,
			wantRecords: []record{{
				"level": "ERROR", "msg": "source failed", "target": "a", "source": "s",
				"error": "login *** rejected",
			}},
			wantCounts: counts{sources: 1, failed: 1},
		},
		{
			name:       "masked target failure",
			src:        stub("s", nil),
			opts:       []Option{mask, secretFactory},
			wantTarget: StateFailed,
			wantSource: failedSource,
			wantRecords: []record{{
				"level": "ERROR", "msg": "target failed", "target": "a",
				"error": "create the transport: login *** rejected",
			}},
			wantCounts: counts{sources: 1, failed: 1},
		},
		{
			name:       "masked target skip reason",
			src:        stub("s", nil),
			opts:       []Option{mask, secretSkipTarget},
			wantTarget: StateSkipped,
			wantSource: SourceResult{ID: "s", State: StateSkipped},
			wantRecords: []record{{
				"level": "WARN", "msg": "target skipped", "target": "a", "reason": "***",
			}},
			wantCounts: counts{sources: 1, skipped: 1},
		},
		{
			name:       "masked skip reason",
			src:        stub("s", report(nil, &source.SkipError{Reason: secretText})),
			opts:       []Option{mask},
			wantTarget: StateOK,
			wantSource: SourceResult{ID: "s", State: StateSkipped},
			wantRecords: []record{{
				"level": "WARN", "msg": "source skipped", "target": "a", "source": "s",
				"reason": "***",
			}},
			wantCounts: counts{sources: 1, skipped: 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newConfig(t, newTarget("a", tt.src))
			sum, records := collect(t, cfg, tt.opts...)
			want := []TargetResult{{
				Name: "a", State: tt.wantTarget, Sources: []SourceResult{tt.wantSource},
			}}
			if !reflect.DeepEqual(sum.Targets, want) {
				t.Errorf("Targets = %+v, want %+v", sum.Targets, want)
			}
			wantRecords := append([]record{startedRecord(1)}, tt.wantRecords...)
			wantRecords = append(wantRecords, completedRecord(tt.wantCounts))
			if !reflect.DeepEqual(records, wantRecords) {
				t.Errorf("records = %v, want %v", records, wantRecords)
			}
			if sum.Interrupted() {
				t.Error("Interrupted() = true, want false")
			}
			if tt.wantFile != "" {
				path := filepath.Join(cfg.Global.CopyDir, tt.wantFile)
				if _, err := os.Stat(path); err != nil {
					t.Errorf("the file of the source is gone: %v", err)
				}
			}
		})
	}
}

func TestCollect_artifacts(t *testing.T) {
	outside := func(dst string) string { return filepath.Join(filepath.Dir(dst), "t") }
	tests := []struct {
		name    string
		path    func(dst string) string
		want    string                  // path in the summary
		wantErr func(dst string) string // error of the record "source failed"
	}{
		{
			name: "inside",
			path: func(dst string) string { return filepath.Join(dst, "db", "dump.sql") },
			want: "a/s/db/dump.sql",
		},
		{
			name: "directory of the source",
			path: func(dst string) string { return dst },
			want: "a/s",
		},
		{
			name: "relative",
			path: func(string) string { return "dump.sql" },
			wantErr: func(string) string {
				return "artifact dump.sql: the path is not absolute"
			},
		},
		{
			name: "outside",
			path: outside,
			wantErr: func(dst string) string {
				return "artifact " + outside(dst) + ": the path is outside the source directory"
			},
		},
		{
			name: "sibling with the same prefix",
			path: func(dst string) string { return dst + "x" },
			wantErr: func(dst string) string {
				return "artifact " + dst + "x: the path is outside the source directory"
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var dst string
			src := stub("s", func(_ context.Context, _ *source.Runtime, d string) (
				*source.Report, error,
			) {
				dst = d
				artifacts := []source.Artifact{{Path: tt.path(d), Kind: source.KindTree}}
				return &source.Report{Artifacts: artifacts}, nil
			})
			sum, records := collect(t, newConfig(t, newTarget("a", src)))
			got := sum.Targets[0].Sources[0]
			if tt.wantErr == nil {
				want := []source.Artifact{{Path: tt.want, Kind: source.KindTree}}
				if got.State != StateOK || !reflect.DeepEqual(got.Artifacts, want) {
					t.Errorf("source = %+v, want state ok and artifacts %+v", got, want)
				}
				return
			}
			if got.State != StateFailed {
				t.Errorf("State = %q, want %q", got.State, StateFailed)
			}
			want := record{
				"level": "ERROR", "msg": "source failed", "target": "a", "source": "s",
				"error": tt.wantErr(dst),
			}
			if len(records) != 3 || !reflect.DeepEqual(records[1], want) {
				t.Errorf("records = %v, want %v between the collection records", records, want)
			}
		})
	}
}

func TestCollect_layout(t *testing.T) {
	tests := []struct {
		name     string
		existing bool
		wantMode fs.FileMode
	}{
		{name: "new directories", wantMode: 0o700},
		{name: "existing directory keeps its mode", existing: true, wantMode: 0o755},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := stub("s", func(_ context.Context, _ *source.Runtime, dst string) (
				*source.Report, error,
			) {
				info, err := os.Stat(dst)
				if err != nil || !info.IsDir() {
					return nil, fmt.Errorf("no directory %s before Run: %v", dst, err)
				}
				return &source.Report{}, nil
			})
			cfg := newConfig(t, newTarget("a", src))
			copyDir := cfg.Global.CopyDir
			dst := filepath.Join(copyDir, "a", "s")
			if tt.existing {
				if err := os.MkdirAll(dst, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dst, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			sum, _ := collect(t, cfg)
			if got := sum.Targets[0].Sources[0].State; got != StateOK {
				t.Fatalf("State = %q, want %q", got, StateOK)
			}
			dirs := []string{dst}
			if !tt.existing {
				dirs = append(dirs, copyDir, filepath.Join(copyDir, "a"))
			}
			for _, dir := range dirs {
				info, err := os.Stat(dir)
				if err != nil {
					t.Fatal(err)
				}
				if got := info.Mode().Perm(); got != tt.wantMode {
					t.Errorf("mode of %s = %v, want %v", dir, got, tt.wantMode)
				}
			}
		})
	}
}

// TestCollect_directoryError checks a source directory that cannot be created: the
// error text holds the path, so only its prefix is compared.
func TestCollect_directoryError(t *testing.T) {
	const prefix = "create the source directory: "
	cfg := newConfig(t, newTarget("a", stub("s", nil)))
	if err := os.WriteFile(cfg.Global.CopyDir, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, records := collect(t, cfg)
	wantSource := SourceResult{ID: "s", State: StateFailed}
	want := []TargetResult{{Name: "a", State: StateOK, Sources: []SourceResult{wantSource}}}
	if !reflect.DeepEqual(sum.Targets, want) {
		t.Errorf("Targets = %+v, want %+v", sum.Targets, want)
	}
	var failed []record
	for _, r := range records {
		if r["msg"] == "source failed" {
			failed = append(failed, r)
		}
	}
	if len(failed) != 1 {
		t.Fatalf("source failed records = %v, want 1", failed)
	}
	text, _ := failed[0]["error"].(string)
	if !strings.HasPrefix(text, prefix) || failed[0]["level"] != "ERROR" {
		t.Errorf("record = %v, want an ERROR with the error prefix %q", failed[0], prefix)
	}
	for _, r := range records {
		if r["msg"] == "source skipped" {
			t.Errorf("unexpected record %v", r)
		}
	}
}

// TestCollect_parallel checks the limits by the number of running scopes: every source
// waits until the expected number of sources runs at once.
func TestCollect_parallel(t *testing.T) {
	tests := []struct {
		name                             string
		targets, sources                 int
		parallelTargets, parallelSources int
	}{
		{name: "targets over the limit", targets: 3, sources: 1, parallelTargets: 2,
			parallelSources: 2},
		{name: "sources over the limit", targets: 1, sources: 3, parallelTargets: 2,
			parallelSources: 2},
		{name: "both over the limits", targets: 3, sources: 3, parallelTargets: 2,
			parallelSources: 2},
		{name: "one at a time", targets: 2, sources: 2, parallelTargets: 1,
			parallelSources: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				wantTargets := min(tt.targets, tt.parallelTargets)
				wantSources := min(tt.sources, tt.parallelSources)
				all := newMeter(wantTargets * wantSources)
				open := newMeter(0)
				perTarget := make([]*meter, tt.targets)
				gates := make([]chan struct{}, tt.targets)
				var targets []config.Target
				for i := range tt.targets {
					m := newMeter(0)
					perTarget[i] = m
					gate := make(chan struct{})
					gates[i] = gate
					var sources []*stubConfig
					for j := range tt.sources {
						sources = append(sources, stub(fmt.Sprintf("s%d", j), func(
							ctx context.Context, _ *source.Runtime, _ string,
						) (*source.Report, error) {
							m.add(1)
							all.add(1)
							defer func() {
								m.add(-1)
								all.add(-1)
							}()
							select {
							case <-gate:
								return &source.Report{}, nil
							case <-ctx.Done():
								return nil, ctx.Err()
							}
						}))
					}
					targets = append(targets, newTarget(fmt.Sprintf("t%d", i), sources...))
				}
				cfg := newConfig(t, targets...)
				cfg.Global.ParallelTargets = tt.parallelTargets
				cfg.Global.ParallelSources = tt.parallelSources
				factory := func(context.Context, config.TargetSettings) (transport.Transport, error) {
					open.add(1)
					return &stubTransport{onClose: func() { open.add(-1) }}, nil
				}
				type result struct {
					sum *Summary
					err error
				}
				done := make(chan result, 1)
				go func() {
					sum, err := Collect(t.Context(), WithConfig(cfg),
						WithTransportFactory(factory), WithBuilder(buildStub))
					done <- result{sum: sum, err: err}
				}()
				select {
				case <-all.full:
				case <-time.After(10 * time.Second):
					t.Fatalf("%d sources never ran at once", wantTargets*wantSources)
				}
				// Wait returns when every goroutine of the bubble is blocked, so each target
				// is observed under its own closed gate and a source that the limit let
				// through has already started.
				released := make([]bool, tt.targets)
				for left := tt.targets; left > 0; left-- {
					synctest.Wait()
					var running []int
					for i, m := range perTarget {
						if released[i] || m.current() == 0 {
							continue
						}
						running = append(running, i)
						if got := m.current(); got != wantSources {
							t.Errorf("target %d: %d sources run at once, want %d", i, got,
								wantSources)
						}
					}
					if want := min(left, tt.parallelTargets); len(running) != want ||
						open.current() != want {
						t.Fatalf("%d targets run, %d transports open, want %d", len(running),
							open.current(), want)
					}
					released[running[0]] = true
					close(gates[running[0]])
				}
				res := <-done
				if res.err != nil {
					t.Fatalf("Collect() error = %v", res.err)
				}
				if res.sum.Failed() {
					t.Errorf("Failed() = true, targets %+v", res.sum.Targets)
				}
				if got := open.highest(); got != wantTargets {
					t.Errorf("at most %d targets ran at once, want %d", got, wantTargets)
				}
				for i, m := range perTarget {
					if got := m.highest(); got != wantSources {
						t.Errorf("target %d: at most %d sources ran at once, want %d", i, got,
							wantSources)
					}
				}
				if got := all.highest(); got != wantTargets*wantSources {
					t.Errorf("at most %d sources ran at once, want %d", got,
						wantTargets*wantSources)
				}
			})
		})
	}
}

// ctxKey is the context key the target wrapper of TestCollect_wrapper sets.
type ctxKey struct{}

// eventWrapper records the begin, release and end of every scope; the target scope puts
// the target name into the context; fail holds the errors of the release functions by
// scope name.
func eventWrapper(ev *events, fail map[string]error) Wrapper {
	return func(ctx context.Context, sc Scope, work Work) error {
		name := sc.Target
		if sc.Source == "" {
			ctx = context.WithValue(ctx, ctxKey{}, sc.Target)
		} else {
			name += "/" + sc.Source
		}
		if sc.RunID != testRunID || sc.Transport == nil {
			ev.add("bad scope " + name)
		}
		ev.add(fmt.Sprintf("begin %s in %v", name, ctx.Value(ctxKey{})))
		err := work(ctx, func(context.Context) error {
			ev.add("release " + name)
			return fail[name]
		})
		ev.add("end " + name)
		return err
	}
}

func TestCollect_wrapper(t *testing.T) {
	tests := []struct {
		name       string
		early      map[string]bool // sources that call Runtime.Release
		fail       map[string]error
		wantEvents []string
		wantTarget State
		noSources  bool
	}{
		{
			name:       "target without sources",
			noSources:  true,
			wantEvents: []string{"begin a in a", "release a", "end a"},
			wantTarget: StateOK,
		},
		{
			name:  "one source releases early",
			early: map[string]bool{"s1": true},
			wantEvents: []string{
				"begin a in a",
				"begin a/s1 in a", "run a/s1 in a", "release a/s1", "released a/s1: <nil>",
				"end a/s1",
				"begin a/s2 in a", "run a/s2 in a", "end a/s2",
				"release a", "end a",
			},
			wantTarget: StateOK,
		},
		{
			name:  "all sources release early",
			early: map[string]bool{"s1": true, "s2": true},
			wantEvents: []string{
				"begin a in a",
				"begin a/s1 in a", "run a/s1 in a", "release a/s1", "released a/s1: <nil>",
				"end a/s1",
				"begin a/s2 in a", "run a/s2 in a", "release a/s2", "release a",
				"released a/s2: <nil>", "end a/s2",
				"end a",
			},
			wantTarget: StateOK,
		},
		{
			name:  "release errors",
			early: map[string]bool{"s1": true},
			fail: map[string]error{
				"a/s1": errors.New("thaw a/s1"), "a": errors.New("thaw a"),
			},
			wantEvents: []string{
				"begin a in a",
				"begin a/s1 in a", "run a/s1 in a", "release a/s1",
				"released a/s1: thaw a/s1", "end a/s1",
				"begin a/s2 in a", "run a/s2 in a", "end a/s2",
				"release a", "end a",
			},
			wantTarget: StateFailed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := &events{}
			ids := []string{"s1", "s2"}
			if tt.noSources {
				ids = nil
			}
			var sources []*stubConfig
			for _, id := range ids {
				sources = append(sources, stub(id, func(
					ctx context.Context, rt *source.Runtime, _ string,
				) (*source.Report, error) {
					ev.add(fmt.Sprintf("run a/%s in %v", id, ctx.Value(ctxKey{})))
					if tt.early[id] {
						ev.add(fmt.Sprintf("released a/%s: %v", id, rt.Release(ctx)))
					}
					return &source.Report{}, nil
				}))
			}
			cfg := newConfig(t, newTarget("a", sources...))
			cfg.Global.ParallelSources = 1
			sum, _ := collect(t, cfg, WithWrapper(eventWrapper(ev, tt.fail)))
			if got := ev.get(); !reflect.DeepEqual(got, tt.wantEvents) {
				t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"),
					strings.Join(tt.wantEvents, "\n"))
			}
			if got := sum.Targets[0].State; got != tt.wantTarget {
				t.Errorf("target State = %q, want %q", got, tt.wantTarget)
			}
			for _, s := range sum.Targets[0].Sources {
				if s.State != StateOK {
					t.Errorf("source %s State = %q, want %q", s.ID, s.State, StateOK)
				}
			}
		})
	}
}

func TestCollect_runtime(t *testing.T) {
	tr := &stubTransport{}
	resolver := &stubResolver{}
	retryOpts := retry.Options{
		MaxRetriesTime:      time.Second,
		BackoffInitial:      time.Millisecond,
		BackoffStep:         2 * time.Millisecond,
		BackoffCap:          3 * time.Millisecond,
		BackoffStepAttempts: 4,
	}
	var got *source.Runtime
	src := stub("s", func(_ context.Context, rt *source.Runtime, _ string) (
		*source.Report, error,
	) {
		got = rt
		rt.Logger().Info("probe")
		return &source.Report{}, nil
	})
	cfg := newConfig(t, newTarget("a", src))
	factory := func(context.Context, config.TargetSettings) (transport.Transport, error) {
		return tr, nil
	}
	_, records := collect(t, cfg, WithTransportFactory(factory), WithSecrets(resolver),
		WithRetry(retryOpts))
	if got == nil {
		t.Fatal("Run was not called")
	}
	if got.RunID != testRunID || got.StateDir != cfg.Global.StateDir {
		t.Errorf("RunID, StateDir = %q, %q, want %q, %q", got.RunID, got.StateDir,
			testRunID, cfg.Global.StateDir)
	}
	if got.Target.Name != "a" || got.Transport != tr || got.Secrets != resolver {
		t.Errorf("Runtime = %+v, want the target a, its transport and the resolver", got)
	}
	if got.Retry != retryOpts {
		t.Errorf("Retry = %+v, want %+v", got.Retry, retryOpts)
	}
	probe := record{"level": "INFO", "msg": "probe", "target": "a", "source": "s"}
	if len(records) < 2 || !reflect.DeepEqual(records[1], probe) {
		t.Errorf("records = %v, want %v after the start", records, probe)
	}
}

// TestCollect_cancel checks the interruption with parallel_sources 1: the first source
// waits for the cancellation, the others wait for a slot.
func TestCollect_cancel(t *testing.T) {
	errFreeze := errors.New("freeze window exceeded")
	skipCancel := errors.Join(&source.SkipError{Reason: "stopped"}, context.Canceled)
	skipDeadline := errors.Join(&source.SkipError{Reason: "stopped"},
		context.DeadlineExceeded)
	same := func(s State) [3]State { return [3]State{s, s, s} }
	tests := []struct {
		name string
		// cancelEarly cancels the collection context before Collect.
		cancelEarly bool
		// deadline ends the collection context with DeadlineExceeded instead of Canceled.
		deadline bool
		// runErr is the error of s1 after the end of its context.
		runErr error
		// guard makes the target wrapper cancel its work instead of the collection.
		guard bool
		// guardDeadline makes the guard end the work with DeadlineExceeded.
		guardDeadline bool
		// detach makes the target wrapper pass a work context that ignores the end of the
		// collection; s1 returns after the test ends the collection.
		detach bool
		// guardErr is what the guard returns after the work.
		guardErr error
		// factoryErr makes the factory cancel the collection and return this error.
		factoryErr error
		// targetWrapErr is what the target wrapper returns after the work, with the
		// collection canceled while s1 runs.
		targetWrapErr error
		// sourceWrapErr is what the wrapper of s1 returns after its work, under guard.
		sourceWrapErr   error
		wantTarget      State
		wantSources     [3]State
		wantInterrupted bool
		wantRecords     []record
	}{
		{
			name:            "cancel during a source",
			wantTarget:      StateInterrupted,
			wantSources:     same(StateInterrupted),
			wantInterrupted: true,
			wantRecords: []record{
				completedRecord(counts{sources: 3, interrupted: 3}),
				startedRecord(1),
			},
		},
		{
			name:            "deadline during a source",
			deadline:        true,
			wantTarget:      StateInterrupted,
			wantSources:     same(StateInterrupted),
			wantInterrupted: true,
			wantRecords: []record{
				completedRecord(counts{sources: 3, interrupted: 3}),
				startedRecord(1),
			},
		},
		{
			name:            "canceled collection and a deadline error from run",
			runErr:          fmt.Errorf("copy: %w", context.DeadlineExceeded),
			wantTarget:      StateInterrupted,
			wantSources:     same(StateInterrupted),
			wantInterrupted: true,
			wantRecords: []record{
				completedRecord(counts{sources: 3, interrupted: 3}),
				startedRecord(1),
			},
		},
		{
			name:            "skip together with the cancellation",
			runErr:          skipCancel,
			wantTarget:      StateInterrupted,
			wantSources:     same(StateInterrupted),
			wantInterrupted: true,
			wantRecords: []record{
				completedRecord(counts{sources: 3, interrupted: 3}),
				startedRecord(1),
			},
		},
		{
			name:            "canceled collection and a canceled error from the factory",
			factoryErr:      context.Canceled,
			wantTarget:      StateInterrupted,
			wantSources:     same(StateInterrupted),
			wantInterrupted: true,
			wantRecords: []record{
				completedRecord(counts{sources: 3, interrupted: 3}),
				startedRecord(1),
			},
		},
		{
			name:            "canceled collection and a deadline error from the factory",
			factoryErr:      context.DeadlineExceeded,
			wantTarget:      StateInterrupted,
			wantSources:     same(StateInterrupted),
			wantInterrupted: true,
			wantRecords: []record{
				completedRecord(counts{sources: 3, interrupted: 3}),
				startedRecord(1),
			},
		},
		{
			name:            "skip together with the cancellation from the target wrapper",
			targetWrapErr:   skipCancel,
			wantTarget:      StateInterrupted,
			wantSources:     same(StateInterrupted),
			wantInterrupted: true,
			wantRecords: []record{
				completedRecord(counts{sources: 3, interrupted: 3}),
				startedRecord(1),
			},
		},
		{
			name:            "deadline and a deadline error from run",
			deadline:        true,
			runErr:          fmt.Errorf("copy: %w", context.DeadlineExceeded),
			wantTarget:      StateInterrupted,
			wantSources:     same(StateInterrupted),
			wantInterrupted: true,
			wantRecords: []record{
				completedRecord(counts{sources: 3, interrupted: 3}),
				startedRecord(1),
			},
		},
		{
			name:            "deadline and a deadline error from the factory",
			deadline:        true,
			factoryErr:      context.DeadlineExceeded,
			wantTarget:      StateInterrupted,
			wantSources:     same(StateInterrupted),
			wantInterrupted: true,
			wantRecords: []record{
				completedRecord(counts{sources: 3, interrupted: 3}),
				startedRecord(1),
			},
		},
		{
			name:     "skip together with the deadline from the target wrapper",
			deadline: true,
			targetWrapErr: errors.Join(&source.SkipError{Reason: "stopped"},
				context.DeadlineExceeded),
			wantTarget:      StateInterrupted,
			wantSources:     same(StateInterrupted),
			wantInterrupted: true,
			wantRecords: []record{
				completedRecord(counts{sources: 3, interrupted: 3}),
				startedRecord(1),
			},
		},
		{
			name:            "canceled before the start",
			cancelEarly:     true,
			wantTarget:      StateInterrupted,
			wantSources:     same(StateInterrupted),
			wantInterrupted: true,
			wantRecords: []record{
				completedRecord(counts{sources: 3, interrupted: 3}),
				startedRecord(1),
			},
		},
		{
			name:            "target wrapper detaches its work from the collection",
			detach:          true,
			wantTarget:      StateInterrupted,
			wantSources:     same(StateInterrupted),
			wantInterrupted: true,
			wantRecords: []record{
				completedRecord(counts{sources: 3, interrupted: 3}),
				startedRecord(1),
			},
		},
		{
			name:        "target wrapper cancels its sources",
			guard:       true,
			wantTarget:  StateOK,
			wantSources: [3]State{StateFailed, StateFailed, StateFailed},
			wantRecords: []record{
				completedRecord(counts{sources: 3, failed: 3}),
				startedRecord(1),
				{
					"level": "ERROR", "msg": "source failed", "target": "a", "source": "s1",
					"error": "copy: " + context.Canceled.Error(),
				},
			},
		},
		{
			name:        "target wrapper cancels its sources and fails",
			guard:       true,
			guardErr:    errFreeze,
			wantTarget:  StateFailed,
			wantSources: [3]State{StateFailed, StateFailed, StateFailed},
			wantRecords: []record{
				completedRecord(counts{sources: 3, failed: 3}),
				startedRecord(1),
				{
					"level": "ERROR", "msg": "source failed", "target": "a", "source": "s1",
					"error": "copy: " + context.Canceled.Error(),
				},
				{
					"level": "ERROR", "msg": "target failed", "target": "a",
					"error": errFreeze.Error(),
				},
			},
		},
		{
			name:        "target wrapper cancels its sources and skips",
			guard:       true,
			guardErr:    &source.SkipError{Reason: "frozen"},
			wantTarget:  StateSkipped,
			wantSources: [3]State{StateFailed, StateSkipped, StateSkipped},
			wantRecords: []record{
				completedRecord(counts{sources: 3, failed: 1, skipped: 2}),
				startedRecord(1),
				{
					"level": "ERROR", "msg": "source failed", "target": "a", "source": "s1",
					"error": "copy: " + context.Canceled.Error(),
				},
				{
					"level": "WARN", "msg": "target skipped", "target": "a",
					"reason": "frozen",
				},
			},
		},
		{
			name:        "skip together with the cancellation of the target work",
			guard:       true,
			runErr:      skipCancel,
			wantTarget:  StateOK,
			wantSources: [3]State{StateFailed, StateFailed, StateFailed},
			wantRecords: []record{
				completedRecord(counts{sources: 3, failed: 3}),
				startedRecord(1),
				{
					"level": "ERROR", "msg": "source failed", "target": "a", "source": "s1",
					"error": skipCancel.Error(),
				},
			},
		},
		{
			name:          "skip together with the deadline of the target work",
			guard:         true,
			guardDeadline: true,
			runErr:        skipDeadline,
			wantTarget:    StateOK,
			wantSources:   [3]State{StateFailed, StateFailed, StateFailed},
			wantRecords: []record{
				completedRecord(counts{sources: 3, failed: 3}),
				startedRecord(1),
				{
					"level": "ERROR", "msg": "source failed", "target": "a", "source": "s1",
					"error": skipDeadline.Error(),
				},
			},
		},
		{
			name:          "skip from the source wrapper together with the deadline",
			guard:         true,
			guardDeadline: true,
			sourceWrapErr: skipDeadline,
			wantTarget:    StateOK,
			wantSources:   [3]State{StateFailed, StateFailed, StateFailed},
			wantRecords: []record{
				completedRecord(counts{sources: 3, failed: 3}),
				startedRecord(1),
				{
					"level": "ERROR", "msg": "source failed", "target": "a", "source": "s1",
					"error": skipDeadline.Error(),
				},
			},
		},
		{
			name:          "skip from the source wrapper together with the cancellation",
			guard:         true,
			sourceWrapErr: skipCancel,
			wantTarget:    StateOK,
			wantSources:   [3]State{StateFailed, StateFailed, StateFailed},
			wantRecords: []record{
				completedRecord(counts{sources: 3, failed: 3}),
				startedRecord(1),
				{
					"level": "ERROR", "msg": "source failed", "target": "a", "source": "s1",
					"error": skipCancel.Error(),
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			started := make(chan struct{})
			proceed := make(chan struct{})
			ev := &events{}
			var sources []*stubConfig
			for _, id := range []string{"s1", "s2", "s3"} {
				sources = append(sources, stub(id, func(
					ctx context.Context, _ *source.Runtime, _ string,
				) (*source.Report, error) {
					ev.add("run " + id)
					if id != "s1" {
						return &source.Report{}, nil
					}
					close(started)
					if tt.detach {
						<-proceed
					} else {
						<-ctx.Done()
					}
					if tt.runErr != nil {
						return nil, tt.runErr
					}
					// A context derived inside a source reports Canceled even when the
					// collection context ended with its deadline.
					return nil, fmt.Errorf("copy: %w", context.Canceled)
				}))
			}
			cfg := newConfig(t, newTarget("a", sources...))
			cfg.Global.ParallelSources = 1
			if err := os.MkdirAll(filepath.Join(cfg.Global.CopyDir, "old"), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			collectCtx := context.Context(ctx)
			// end ends the collection context the way the case wants it.
			end := cancel
			if tt.deadline {
				exp := &expiring{Context: ctx, done: make(chan struct{})}
				collectCtx = exp
				end = sync.OnceFunc(exp.expire)
			}
			var factoryCalls int
			factory := func(context.Context, config.TargetSettings) (transport.Transport, error) {
				factoryCalls++
				if tt.factoryErr != nil {
					end()
					return nil, fmt.Errorf("dial: %w", tt.factoryErr)
				}
				return &stubTransport{}, nil
			}
			var buf bytes.Buffer
			opts := append(baseOptions(cfg, &buf), WithTransportFactory(factory))
			switch {
			case tt.guard:
				opts = append(opts, WithWrapper(
					func(ctx context.Context, sc Scope, work Work) error {
						if sc.Source != "" {
							if tt.sourceWrapErr != nil && sc.Source == "s1" {
								_ = work(ctx, nil)
								return tt.sourceWrapErr
							}
							return work(ctx, nil)
						}
						wctx, stop := context.WithCancelCause(ctx)
						defer stop(nil)
						if tt.guardDeadline {
							exp := &expiring{Context: ctx, done: make(chan struct{})}
							wctx = exp
							stop = func(error) { exp.expire() }
						}
						go func() {
							<-started
							stop(errFreeze)
						}()
						if err := work(wctx, nil); err != nil {
							return err
						}
						return tt.guardErr
					}))
				// The old entry stays, the scan reports it after a collection that is not
				// interrupted.
				tt.wantRecords = append(tt.wantRecords, record{
					"level": "WARN", "msg": msgExtraEntry, "path": "old",
				})
			case tt.detach:
				opts = append(opts, WithWrapper(
					func(ctx context.Context, sc Scope, work Work) error {
						if sc.Source != "" {
							return work(ctx, nil)
						}
						return work(context.WithoutCancel(ctx), nil)
					}))
				go func() {
					<-started
					end()
					close(proceed)
				}()
			case tt.targetWrapErr != nil:
				opts = append(opts, WithWrapper(
					func(ctx context.Context, sc Scope, work Work) error {
						if sc.Source != "" {
							return work(ctx, nil)
						}
						_ = work(ctx, nil)
						return tt.targetWrapErr
					}))
				go func() {
					<-started
					end()
				}()
			case tt.factoryErr != nil:
				// The factory cancels the collection itself.
			case tt.cancelEarly:
				cancel()
			default:
				go func() {
					<-started
					end()
				}()
			}
			sum, err := Collect(collectCtx, opts...)
			if err != nil {
				t.Fatalf("Collect() error = %v", err)
			}
			if sum.Interrupted() != tt.wantInterrupted {
				t.Errorf("Interrupted() = %t, want %t", sum.Interrupted(), tt.wantInterrupted)
			}
			target := sum.Targets[0]
			if target.State != tt.wantTarget {
				t.Errorf("target State = %q, want %q", target.State, tt.wantTarget)
			}
			for i, s := range target.Sources {
				if s.State != tt.wantSources[i] {
					t.Errorf("source %s State = %q, want %q", s.ID, s.State,
						tt.wantSources[i])
				}
			}
			for _, e := range ev.get() {
				if e != "run s1" {
					t.Errorf("%s: a source started after the cancellation", e)
				}
			}
			if tt.cancelEarly && factoryCalls != 0 {
				t.Errorf("the factory ran %d times after the cancellation", factoryCalls)
			}
			records := decodeRecords(t, &buf)
			sortRecords(t, records)
			sortRecords(t, tt.wantRecords)
			if !reflect.DeepEqual(records, tt.wantRecords) {
				t.Errorf("records = %v, want %v", records, tt.wantRecords)
			}
		})
	}
}

func TestCollect_cancelInSource(t *testing.T) {
	tests := []struct {
		name string
		// buildCancel makes the builder end the collection and return the source.
		buildCancel bool
		// wrapCancel makes the source wrapper end the collection and run the work.
		wrapCancel bool
		// wrapNil makes the source wrapper return nil instead of the error of the work.
		wrapNil bool
		// noWork makes the source wrapper skip the call of the work.
		noWork bool
		// wrapSkip makes the source wrapper return a skip instead of the error of the work.
		wrapSkip bool
		// wrapErr makes the source wrapper return its own error instead of the error of
		// the work.
		wrapErr bool
	}{
		{name: "builder cancels", buildCancel: true},
		{name: "wrapper cancels and returns the error", wrapCancel: true},
		{name: "wrapper cancels and returns nil", wrapCancel: true, wrapNil: true},
		{name: "wrapper cancels, runs the work and skips", wrapCancel: true, wrapSkip: true},
		{name: "wrapper cancels, runs the work and fails", wrapCancel: true, wrapErr: true},
		{
			name: "wrapper cancels, drops the work and skips", wrapCancel: true,
			noWork: true, wrapSkip: true,
		},
		{
			name: "wrapper cancels, drops the work and fails", wrapCancel: true,
			noWork: true, wrapErr: true,
		},
	}
	for _, tt := range tests {
		for _, detach := range []bool{false, true} {
			name := tt.name
			if detach {
				name += " with a detached target work"
			}
			t.Run(name, func(t *testing.T) {
				var ran atomic.Bool
				cfg := newConfig(t, newTarget("a", stub("s1", func(
					context.Context, *source.Runtime, string,
				) (*source.Report, error) {
					ran.Store(true)
					return &source.Report{}, nil
				})))
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var buf bytes.Buffer
				opts := baseOptions(cfg, &buf)
				opts = append(opts, WithBuilder(
					func(c config.SourceConfig) (source.Source, error) {
						if tt.buildCancel {
							cancel()
						}
						return buildStub(c)
					}),
					WithWrapper(func(wctx context.Context, sc Scope, work Work) error {
						if sc.Source == "" {
							if detach {
								wctx = context.WithoutCancel(wctx)
							}
							return work(wctx, nil)
						}
						if !tt.wrapCancel {
							return work(wctx, nil)
						}
						cancel()
						var err error
						if !tt.noWork {
							err = work(wctx, nil)
						}
						switch {
						case tt.wrapSkip:
							return &source.SkipError{Reason: "wrapper skip"}
						case tt.wrapErr:
							return errors.New("wrapper failure")
						case tt.wrapNil:
							return nil
						}
						return err
					}))
				sum, err := Collect(ctx, opts...)
				if err != nil {
					t.Fatalf("Collect() error = %v", err)
				}
				if ran.Load() {
					t.Error("Run was called after the end of the collection")
				}
				if !sum.Interrupted() {
					t.Error("Interrupted() = false, want true")
				}
				if got := sum.Targets[0].Sources[0].State; got != StateInterrupted {
					t.Errorf("source State = %q, want %q", got, StateInterrupted)
				}
				want := []record{
					completedRecord(counts{sources: 1, interrupted: 1}),
					startedRecord(1),
				}
				records := decodeRecords(t, &buf)
				sortRecords(t, records)
				sortRecords(t, want)
				if !reflect.DeepEqual(records, want) {
					t.Errorf("records = %v, want %v", records, want)
				}
			})
		}
	}
}

func TestCollect_cancelInTarget(t *testing.T) {
	tests := []struct {
		name string
		// wrapErr is what the target wrapper returns after it ends the collection
		// without the call of the work.
		wrapErr    error
		wantTarget State
		wantRecord record
	}{
		{
			name:       "target wrapper cancels, drops the work and skips",
			wrapErr:    &source.SkipError{Reason: "wrapper skip"},
			wantTarget: StateSkipped,
			wantRecord: record{
				"level": "WARN", "msg": "target skipped", "target": "a",
				"reason": "wrapper skip",
			},
		},
		{
			name:       "target wrapper cancels, drops the work and fails",
			wrapErr:    errors.New("wrapper failure"),
			wantTarget: StateFailed,
			wantRecord: record{
				"level": "ERROR", "msg": "target failed", "target": "a",
				"error": "wrapper failure",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var ran atomic.Bool
			run := func(
				context.Context, *source.Runtime, string,
			) (*source.Report, error) {
				ran.Store(true)
				return &source.Report{}, nil
			}
			cfg := newConfig(t, newTarget("a", stub("s1", run), stub("s2", run),
				stub("s3", run)))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var buf bytes.Buffer
			opts := append(baseOptions(cfg, &buf), WithWrapper(
				func(_ context.Context, sc Scope, _ Work) error {
					if sc.Source != "" {
						t.Errorf("the wrapper of the source %s ran", sc.Source)
						return nil
					}
					cancel()
					return tt.wrapErr
				}))
			sum, err := Collect(ctx, opts...)
			if err != nil {
				t.Fatalf("Collect() error = %v", err)
			}
			if ran.Load() {
				t.Error("Run was called after the end of the collection")
			}
			if !sum.Interrupted() {
				t.Error("Interrupted() = false, want true")
			}
			target := sum.Targets[0]
			if target.State != tt.wantTarget {
				t.Errorf("target State = %q, want %q", target.State, tt.wantTarget)
			}
			for _, s := range target.Sources {
				if s.State != StateInterrupted {
					t.Errorf("source %s State = %q, want %q", s.ID, s.State,
						StateInterrupted)
				}
			}
			want := []record{
				completedRecord(counts{sources: 3, interrupted: 3}),
				startedRecord(1),
				tt.wantRecord,
			}
			records := decodeRecords(t, &buf)
			sortRecords(t, records)
			sortRecords(t, want)
			if !reflect.DeepEqual(records, want) {
				t.Errorf("records = %v, want %v", records, want)
			}
		})
	}
}

func TestCollect_extraEntries(t *testing.T) {
	mkdir := func(t *testing.T, path string) {
		t.Helper()
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name        string
		targets     []config.Target
		opts        []Option
		setup       func(t *testing.T, copyDir string)
		wantRecords []record
		wantCounts  counts
	}{
		{
			name:    "extra target, source and file",
			targets: []config.Target{newTarget("a", stub("s", nil))},
			setup: func(t *testing.T, copyDir string) {
				mkdir(t, filepath.Join(copyDir, "old"))
				mkdir(t, filepath.Join(copyDir, "a", "old"))
				path := filepath.Join(copyDir, "notes.txt")
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantRecords: []record{
				{
					"level": "INFO", "msg": "source completed", "target": "a", "source": "s",
					"duration_ms": "set", "bytes": 0.0, "files": 0.0, "warnings": 0.0,
				},
				{"level": "WARN", "msg": msgExtraEntry, "path": "a/old"},
				{"level": "WARN", "msg": msgExtraEntry, "path": "notes.txt"},
				{"level": "WARN", "msg": msgExtraEntry, "path": "old"},
			},
			wantCounts: counts{sources: 1},
		},
		{
			name:    "order of the paths, not of the walk",
			targets: []config.Target{newTarget("a", stub("s", nil))},
			setup: func(t *testing.T, copyDir string) {
				mkdir(t, filepath.Join(copyDir, "a", "z"))
				if err := os.WriteFile(filepath.Join(copyDir, "a.txt"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantRecords: []record{
				{
					"level": "INFO", "msg": "source completed", "target": "a", "source": "s",
					"duration_ms": "set", "bytes": 0.0, "files": 0.0, "warnings": 0.0,
				},
				{"level": "WARN", "msg": msgExtraEntry, "path": "a.txt"},
				{"level": "WARN", "msg": msgExtraEntry, "path": "a/z"},
			},
			wantCounts: counts{sources: 1},
		},
		{
			name: "missing copy directory",
		},
		{
			name:    "target directory is a file",
			targets: []config.Target{newTarget("a")},
			setup: func(t *testing.T, copyDir string) {
				mkdir(t, copyDir)
				if err := os.WriteFile(filepath.Join(copyDir, "a"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantRecords: []record{
				{"level": "WARN", "msg": msgExtraEntry, "error": "not a directory"},
			},
		},
		{
			// The error of the directory has no path, so the only text a secret can
			// have there is the system message; the mask must still see it.
			name:    "masked error of the target directory",
			targets: []config.Target{newTarget("a")},
			opts: []Option{WithMask(func(s string) string {
				return strings.ReplaceAll(s, "not a directory", "***")
			})},
			setup: func(t *testing.T, copyDir string) {
				mkdir(t, copyDir)
				if err := os.WriteFile(filepath.Join(copyDir, "a"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantRecords: []record{
				{"level": "WARN", "msg": msgExtraEntry, "error": "***"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newConfig(t, tt.targets...)
			if tt.setup != nil {
				tt.setup(t, cfg.Global.CopyDir)
			}
			_, records := collect(t, cfg, tt.opts...)
			want := append([]record{startedRecord(len(tt.targets))}, tt.wantRecords...)
			want = append(want, completedRecord(tt.wantCounts))
			if !reflect.DeepEqual(records, want) {
				t.Errorf("records = %v, want %v", records, want)
			}
		})
	}
}

// TestCollect_scanCancel checks that the scan writes no record of an extra path after the
// collection ended.
func TestCollect_scanCancel(t *testing.T) {
	cfg := newConfig(t, newTarget("a", stub("s", nil)))
	for _, name := range []string{"x", "y", "z"} {
		if err := os.MkdirAll(filepath.Join(cfg.Global.CopyDir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var buf bytes.Buffer
	handler := &cancelHandler{
		Handler: logging.New(&buf, slog.LevelDebug, logging.FormatJSON).Handler(),
		msg:     msgExtraEntry,
		cancel:  cancel,
	}
	opts := append(baseOptions(cfg, &buf), WithLogger(slog.New(handler)))
	sum, err := Collect(ctx, opts...)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if !sum.Interrupted() {
		t.Error("Interrupted() = false, want true")
	}
	var extra []record
	for _, r := range decodeRecords(t, &buf) {
		if r["msg"] == msgExtraEntry {
			extra = append(extra, r)
		}
	}
	want := []record{{"level": "WARN", "msg": msgExtraEntry, "path": "x"}}
	if !reflect.DeepEqual(extra, want) {
		t.Errorf("extra path records = %v, want %v", extra, want)
	}
}

// TestCollect_releaseError checks that the work of a target returns the error of the
// early end of the target window to the target wrapper.
func TestCollect_releaseError(t *testing.T) {
	errThaw := errors.New("thaw failed")
	tests := []struct {
		name        string
		sources     []*stubConfig
		wantRecords []record
		wantCounts  counts
	}{
		{
			name:    "one source",
			sources: []*stubConfig{stub("s", nil)},
			wantRecords: []record{
				{
					"level": "INFO", "msg": "source completed", "target": "a", "source": "s",
					"duration_ms": "set", "bytes": 0.0, "files": 0.0, "warnings": 0.0,
				},
				{
					"level": "ERROR", "msg": "target failed", "target": "a",
					"error": errThaw.Error(),
				},
			},
			wantCounts: counts{sources: 1},
		},
		{
			name: "no sources",
			wantRecords: []record{{
				"level": "ERROR", "msg": "target failed", "target": "a",
				"error": errThaw.Error(),
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wrapper := WithWrapper(func(ctx context.Context, sc Scope, work Work) error {
				if sc.Source != "" {
					return work(ctx, nil)
				}
				err := work(ctx, func(context.Context) error { return errThaw })
				if !errors.Is(err, errThaw) {
					t.Errorf("work() error = %v, want it to wrap %v", err, errThaw)
				}
				return err
			})
			cfg := newConfig(t, newTarget("a", tt.sources...))
			sum, records := collect(t, cfg, wrapper)
			if got := sum.Targets[0].State; got != StateFailed {
				t.Errorf("target State = %q, want %q", got, StateFailed)
			}
			want := append([]record{startedRecord(1)}, tt.wantRecords...)
			want = append(want, completedRecord(tt.wantCounts))
			if !reflect.DeepEqual(records, want) {
				t.Errorf("records = %v, want %v", records, want)
			}
		})
	}
}

// TestCollect_duration checks that duration_ms is the time the runner measured around
// Run, not the Duration the source reports.
func TestCollect_duration(t *testing.T) {
	const reported = time.Hour
	tests := []struct {
		name string
		src  *stubConfig
	}{
		{
			name: "the report claims an hour",
			src: stub("s", func(context.Context, *source.Runtime, string) (
				*source.Report, error,
			) {
				return &source.Report{Duration: reported}, nil
			}),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newConfig(t, newTarget("a", tt.src))
			var buf bytes.Buffer
			if _, err := Collect(t.Context(), baseOptions(cfg, &buf)...); err != nil {
				t.Fatalf("Collect() error = %v", err)
			}
			var found int
			for _, r := range decodeRaw(t, &buf) {
				if r["msg"] != "source completed" {
					continue
				}
				found++
				got, ok := r["duration_ms"].(float64)
				if !ok || got < 0 || got >= float64(reported.Milliseconds()) {
					t.Errorf("duration_ms = %v, want from 0 to below %d", r["duration_ms"],
						reported.Milliseconds())
				}
			}
			if found != 1 {
				t.Errorf("source completed records = %d, want 1", found)
			}
		})
	}
}
