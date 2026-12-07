package guards

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/megalomania428/mega-doub/internal/testfreezer"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/run"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Providers of the tests of the parameters of the freezers.
const (
	// probeProvider keeps its parameters in the sink of its probeConfig.
	probeProvider = "guards-probe"
	// nilProvider builds no freezer and no error.
	nilProvider = "guards-nil"
	// nilPointerProvider builds a nil pointer of a type that implements hook.Freezer.
	nilPointerProvider = "guards-nil-pointer"
	// nilMapProvider builds a nil map of a type that implements hook.Freezer.
	nilMapProvider = "guards-nil-map"
	// nilSliceProvider builds a nil slice of a type that implements hook.Freezer.
	nilSliceProvider = "guards-nil-slice"
	// nilFuncProvider builds a nil func of a type that implements hook.Freezer.
	nilFuncProvider = "guards-nil-func"
	// nilChanProvider builds a nil chan of a type that implements hook.Freezer.
	nilChanProvider = "guards-nil-chan"
	// skipProvider fails with a skip of the source.
	skipProvider = "guards-skip"
)

var probeOnce sync.Once

// registerProbes registers the providers of the tests of the parameters once.
func registerProbes() {
	probeOnce.Do(func() {
		hook.Register(probeProvider, func(opts ...hook.FreezerOption) (hook.Freezer,
			error) {
			p := hook.NewFreezerParams(opts...)
			if c, ok := p.Config.(probeConfig); ok && c.sink != nil {
				*c.sink = p
			}
			return probeFreezer{}, nil
		})
		hook.Register(nilProvider, func(...hook.FreezerOption) (hook.Freezer, error) {
			return nil, nil
		})
		hook.Register(nilPointerProvider, func(...hook.FreezerOption) (hook.Freezer,
			error) {
			return (*nilPointerFreezer)(nil), nil
		})
		hook.Register(nilMapProvider, func(...hook.FreezerOption) (hook.Freezer, error) {
			return nilMapFreezer(nil), nil
		})
		hook.Register(nilSliceProvider, func(...hook.FreezerOption) (hook.Freezer,
			error) {
			return nilSliceFreezer(nil), nil
		})
		hook.Register(nilFuncProvider, func(...hook.FreezerOption) (hook.Freezer,
			error) {
			return nilFuncFreezer(nil), nil
		})
		hook.Register(nilChanProvider, func(...hook.FreezerOption) (hook.Freezer,
			error) {
			return nilChanFreezer(nil), nil
		})
		hook.Register(skipProvider, func(...hook.FreezerOption) (hook.Freezer, error) {
			return nil, &source.SkipError{Reason: "probe"}
		})
	})
}

// probeConfig is the configuration of the providers of the tests of the parameters.
type probeConfig struct {
	config.FreezerBase
	sink *hook.FreezerParams
}

// Validate implements config.FreezerConfig.
func (probeConfig) Validate() []config.Problem {
	return nil
}

// probeFreezer is the freezer of probeProvider; its calls do nothing.
type probeFreezer struct{}

func (probeFreezer) Name() string                 { return probeProvider }
func (probeFreezer) Freeze(context.Context) error { return nil }
func (probeFreezer) Thaw(context.Context) error   { return nil }

// nilPointerFreezer is the type of the nil pointer of nilPointerProvider: its methods
// panic on a nil receiver.
type nilPointerFreezer struct {
	name string
}

func (f *nilPointerFreezer) Name() string                 { return f.name }
func (f *nilPointerFreezer) Freeze(context.Context) error { return errors.New(f.name) }
func (f *nilPointerFreezer) Thaw(context.Context) error   { return errors.New(f.name) }

// The types of the nil values of the providers nilMapProvider, nilSliceProvider,
// nilFuncProvider and nilChanProvider: they implement hook.Freezer and their methods
// fail, so a freezer that is not found nil does not stay unnoticed.
type (
	nilMapFreezer   map[string]string
	nilSliceFreezer []string
	nilFuncFreezer  func()
	nilChanFreezer  chan struct{}
)

func (nilMapFreezer) Name() string                   { return "nil-map" }
func (nilMapFreezer) Freeze(context.Context) error   { return errors.New("map") }
func (nilMapFreezer) Thaw(context.Context) error     { return errors.New("map") }
func (nilSliceFreezer) Name() string                 { return "nil-slice" }
func (nilSliceFreezer) Freeze(context.Context) error { return errors.New("slice") }
func (nilSliceFreezer) Thaw(context.Context) error   { return errors.New("slice") }
func (nilFuncFreezer) Name() string                  { return "nil-func" }
func (nilFuncFreezer) Freeze(context.Context) error  { return errors.New("func") }
func (nilFuncFreezer) Thaw(context.Context) error    { return errors.New("func") }
func (nilChanFreezer) Name() string                  { return "nil-chan" }
func (nilChanFreezer) Freeze(context.Context) error  { return errors.New("chan") }
func (nilChanFreezer) Thaw(context.Context) error    { return errors.New("chan") }

// probeResolver is a resolver that the tests tell apart by its address.
type probeResolver struct {
	name string
}

func (*probeResolver) Resolve(context.Context, secret.Ref) (secret.Value, error) {
	return secret.Value{}, nil
}

// probeTransport is a transport that the tests tell apart by its address; nothing calls
// its methods.
type probeTransport struct {
	transport.Transport
	name string
}

// journalSource is the source of the tests of the freezer: its run appends work to the
// journal of the provider test in its directory.
type journalSource struct {
	id string
}

func (s journalSource) ID() string {
	return s.id
}

func (s journalSource) Run(_ context.Context, _ *source.Runtime, dst string) (
	*source.Report, error) {
	f, err := os.OpenFile(filepath.Join(dst, testfreezer.JournalName),
		os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = f.WriteString("work\n")
	if err = errors.Join(err, f.Close()); err != nil {
		return nil, err
	}
	return &source.Report{}, nil
}

// appendHook returns a hook that appends line, expanded by sh, to the file journal.
func appendHook(t *testing.T, journal, line string) *config.Hook {
	t.Helper()
	return &config.Hook{Command: []string{script(t, `echo "`+line+`" >> '`+journal+"'")}}
}

// records returns the records of the JSON log out with the message msg.
func records(t *testing.T, out []byte, msg string) []map[string]any {
	t.Helper()
	var got []map[string]any
	for _, line := range bytes.Split(out, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var r map[string]any
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("record %q: %v", line, err)
		}
		if r["msg"] == msg {
			got = append(got, r)
		}
	}
	return got
}

func TestWrapper_freezer(t *testing.T) {
	needSh(t)
	testfreezer.Register()
	registerProbes()
	freeze := func(cfg config.FreezerConfig) *config.Freeze {
		return &config.Freeze{Config: cfg}
	}
	test := func(file string) testfreezer.Config {
		return testfreezer.Config{
			FreezerBase: config.FreezerBase{Provider: testfreezer.Provider}, File: file}
	}
	tests := []struct {
		name string
		// hooks returns the hooks of the target and of the source; journal is the
		// journal of the provider test in the directory of the source.
		hooks     func(t *testing.T, journal string) (target, source *config.Hooks)
		wantState run.State
		// wantJournal is the journal of the source, nil for none.
		wantJournal []string
		// wantLabel is the content of the result file label, "" for none.
		wantLabel string
		// wantCalls is the number of the records test freezer call.
		wantCalls int
		// wantProvider and wantFailed are the fields provider and error of the record
		// freezer failed; wantFailed "" means no such record.
		wantProvider string
		wantFailed   string
		// wantErr is the field error of the record source failed, "" for none.
		wantErr string
		// noLogger leaves WithLogger out of the Wrapper and routes slog.Default to the
		// log of the freezers, so any record that bypasses the guard logger is seen.
		noLogger bool
	}{
		{
			name: "pre, freeze, work, thaw and post in order",
			hooks: func(t *testing.T, journal string) (target, source *config.Hooks) {
				return nil, &config.Hooks{Pre: appendHook(t, journal, "pre"),
					Post: appendHook(t, journal, "post"), Freeze: freeze(test("label"))}
			},
			wantState:   run.StateOK,
			wantJournal: []string{"pre", "freeze ok", "work", "thaw ok", "post"},
			wantLabel:   "mega-doub-test-r1",
			wantCalls:   2,
		},
		{
			name: "source with only freeze",
			hooks: func(*testing.T, string) (target, source *config.Hooks) {
				return nil, &config.Hooks{Freeze: freeze(test(""))}
			},
			wantState:   run.StateOK,
			wantJournal: []string{"freeze ok", "work", "thaw ok"},
			wantCalls:   2,
		},
		{
			name: "hooks of the target and freeze of the source",
			hooks: func(t *testing.T, journal string) (target, source *config.Hooks) {
				set := script(t, "echo '::mega-doub::set DB_LSN=fake-lsn'")
				return &config.Hooks{Pre: &config.Hook{Command: []string{set}},
						Post: appendHook(t, journal, "target post")},
					&config.Hooks{Pre: appendHook(t, journal, "pre $DB_LSN"),
						Post: appendHook(t, journal, "post"), Freeze: freeze(test(""))}
			},
			wantState: run.StateOK,
			wantJournal: []string{"pre fake-lsn", "freeze ok", "work", "thaw ok",
				"post", "target post"},
			wantCalls: 2,
		},
		{
			name: "unknown provider after a spoiled configuration",
			hooks: func(t *testing.T, journal string) (target, source *config.Hooks) {
				spoiled := testfreezer.Config{FreezerBase: config.FreezerBase{
					Provider: "nope"}}
				return nil, &config.Hooks{Pre: appendHook(t, journal, "pre"),
					Post: appendHook(t, journal, "post"), Freeze: freeze(spoiled)}
			},
			wantState:    run.StateFailed,
			wantProvider: "nope",
			wantFailed:   `unknown freezer provider "nope"`,
			wantErr:      `freezer nope freeze: unknown freezer provider "nope"`,
		},
		{
			name: "unknown provider without WithLogger",
			hooks: func(t *testing.T, journal string) (target, source *config.Hooks) {
				spoiled := testfreezer.Config{FreezerBase: config.FreezerBase{
					Provider: "nope"}}
				return nil, &config.Hooks{Pre: appendHook(t, journal, "pre"),
					Post: appendHook(t, journal, "post"), Freeze: freeze(spoiled)}
			},
			wantState: run.StateFailed,
			wantErr:   `freezer nope freeze: unknown freezer provider "nope"`,
			noLogger:  true,
		},
		{
			name: "error of the builder",
			hooks: func(t *testing.T, journal string) (target, source *config.Hooks) {
				wrong := &testfreezer.Config{FreezerBase: config.FreezerBase{
					Provider: testfreezer.Provider}}
				return nil, &config.Hooks{Pre: appendHook(t, journal, "pre"),
					Post: appendHook(t, journal, "post"), Freeze: freeze(wrong)}
			},
			wantState:    run.StateFailed,
			wantProvider: testfreezer.Provider,
			wantFailed:   "test: unexpected configuration type *testfreezer.Config",
			wantErr: "freezer test freeze: " +
				"test: unexpected configuration type *testfreezer.Config",
		},
		{
			name: "nil pointer of a freezer type",
			hooks: func(t *testing.T, journal string) (target, source *config.Hooks) {
				nilPtr := probeConfig{FreezerBase: config.FreezerBase{
					Provider: nilPointerProvider}}
				return nil, &config.Hooks{Pre: appendHook(t, journal, "pre"),
					Post: appendHook(t, journal, "post"), Freeze: freeze(nilPtr)}
			},
			wantState:    run.StateFailed,
			wantProvider: nilPointerProvider,
			wantFailed:   "the provider built no freezer",
			wantErr:      "freezer guards-nil-pointer freeze: the provider built no freezer",
		},
		{
			name: "freeze without the configuration of the provider",
			hooks: func(t *testing.T, journal string) (target, source *config.Hooks) {
				return nil, &config.Hooks{Pre: appendHook(t, journal, "pre"),
					Freeze: &config.Freeze{}}
			},
			wantState:  run.StateFailed,
			wantFailed: "the configuration of the freezer is missing",
			wantErr:    "freezer freeze: the configuration of the freezer is missing",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			copyDir := t.TempDir()
			dst := filepath.Join(copyDir, "db", "data")
			target, src := tt.hooks(t, filepath.Join(dst, testfreezer.JournalName))
			c := testConfig(t, target, src)
			c.Global.CopyDir = copyDir
			c.Global.ParallelTargets, c.Global.ParallelSources = 1, 1
			// out takes the logs of the guards and of the runner, freezerOut that of
			// WithLogger.
			var out, freezerOut bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&out, nil))
			freezerLogger := slog.New(slog.NewJSONHandler(&freezerOut, nil))
			opts := []Option{WithOptions(hook.WithLogger(logger))}
			if tt.noLogger {
				prevSlog, prevWriter := slog.Default(), log.Writer()
				prevFlags, prevPrefix := log.Flags(), log.Prefix()
				slog.SetDefault(freezerLogger)
				t.Cleanup(func() {
					slog.SetDefault(prevSlog)
					log.SetOutput(prevWriter)
					log.SetFlags(prevFlags)
					log.SetPrefix(prevPrefix)
				})
			} else {
				opts = append(opts, WithLogger(freezerLogger))
			}
			wrap := Wrapper(c, opts...)
			factory := func(context.Context, config.TargetSettings) (transport.Transport,
				error) {
				return transport.NewLocal(), nil
			}
			build := func(cfg config.SourceConfig) (source.Source, error) {
				return journalSource{id: cfg.SourceID()}, nil
			}
			summary, err := run.Collect(t.Context(), run.WithConfig(c),
				run.WithTransportFactory(factory), run.WithLogger(logger),
				run.WithRunID("r1"), run.WithWrapper(wrap), run.WithBuilder(build))
			if err != nil {
				t.Fatalf("run.Collect() error = %v", err)
			}
			if got := summary.Targets[0].Sources[0].State; got != tt.wantState {
				t.Errorf("Wrapper() state of the source %q, want %q", got, tt.wantState)
			}
			journal, err := testfreezer.ReadJournal(dst)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(journal, tt.wantJournal) {
				t.Errorf("Wrapper() journal %q, want %q", journal, tt.wantJournal)
			}
			gotLabel, err := os.ReadFile(filepath.Join(dst, "label"))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if string(gotLabel) != tt.wantLabel {
				t.Errorf("Wrapper() label %q, want %q", gotLabel, tt.wantLabel)
			}
			if got := records(t, out.Bytes(), "test freezer call"); len(got) != 0 {
				t.Errorf("Wrapper() records test freezer call in the log of the guards "+
					"%v, want none", got)
			}
			if got := records(t, freezerOut.Bytes(), "freezer frozen"); len(got) != 0 {
				t.Errorf("Wrapper() records freezer frozen in the log of WithLogger %v, "+
					"want none", got)
			}
			if tt.wantCalls > 0 {
				if got := records(t, out.Bytes(), "freezer frozen"); len(got) != 1 {
					t.Errorf("Wrapper() %d records freezer frozen in the log of the "+
						"guards, want 1", len(got))
				}
			}
			calls := records(t, freezerOut.Bytes(), "test freezer call")
			if len(calls) != tt.wantCalls {
				t.Errorf("Wrapper() %d records test freezer call, want %d", len(calls),
					tt.wantCalls)
			}
			for _, r := range calls {
				if r["target"] != "db" || r["source"] != "data" {
					t.Errorf("Wrapper() record of the freezer %v, want db and data", r)
				}
			}
			if got := records(t, out.Bytes(), "freezer failed"); len(got) != 0 {
				t.Errorf("Wrapper() records freezer failed in the log of the guards %v, "+
					"want none", got)
			}
			failed := records(t, freezerOut.Bytes(), "freezer failed")
			switch {
			case tt.wantFailed == "" && len(failed) != 0:
				t.Errorf("Wrapper() records freezer failed %v, want none", failed)
			case tt.wantFailed != "" && len(failed) != 1:
				t.Errorf("Wrapper() records freezer failed %v, want one", failed)
			case tt.wantFailed != "":
				r := failed[0]
				if r["target"] != "db" || r["source"] != "data" ||
					r["provider"] != tt.wantProvider || r["phase"] != "freeze" ||
					r["error"] != tt.wantFailed || r["level"] != "ERROR" {
					t.Errorf("Wrapper() record freezer failed %v, want %q, %q and "+
						"ERROR", r, tt.wantProvider, tt.wantFailed)
				}
			}
			var gotErr string
			for _, r := range records(t, out.Bytes(), "source failed") {
				gotErr, _ = r["error"].(string)
			}
			if gotErr != tt.wantErr {
				t.Errorf("Wrapper() source failed with %q, want %q", gotErr, tt.wantErr)
			}
		})
	}
}

func TestWrapper_freezerParams(t *testing.T) {
	registerProbes()
	res := &probeResolver{name: "secrets"}
	local := &probeTransport{name: "local"}
	logger := slog.New(slog.DiscardHandler)
	tests := []struct {
		name     string
		provider string
		opts     []Option
		// wantErr is the start of the text of the error, "" for none.
		wantErr      string
		wantResolver secret.Resolver
		wantLocal    transport.Transport
		wantLogger   bool
	}{
		{
			name:     "options reach the provider",
			provider: probeProvider,
			opts: []Option{WithSecrets(res), WithLocalTransport(local),
				WithLogger(logger)},
			wantResolver: res,
			wantLocal:    local,
			wantLogger:   true,
		},
		{
			name:     "provider gets nil without options",
			provider: probeProvider,
		},
		{
			name:     "provider without a freezer",
			provider: nilProvider,
			wantErr:  "freezer guards-nil freeze: ",
		},
		{
			name:     "provider with a nil pointer of a freezer type",
			provider: nilPointerProvider,
			wantErr:  "freezer guards-nil-pointer freeze: ",
		},
		{
			name:     "provider with a nil map of a freezer type",
			provider: nilMapProvider,
			wantErr:  "freezer guards-nil-map freeze: the provider built no freezer",
		},
		{
			name:     "provider with a nil slice of a freezer type",
			provider: nilSliceProvider,
			wantErr:  "freezer guards-nil-slice freeze: the provider built no freezer",
		},
		{
			name:     "provider with a nil func of a freezer type",
			provider: nilFuncProvider,
			wantErr:  "freezer guards-nil-func freeze: the provider built no freezer",
		},
		{
			name:     "provider with a nil chan of a freezer type",
			provider: nilChanProvider,
			wantErr:  "freezer guards-nil-chan freeze: the provider built no freezer",
		},
		{
			name:     "skip of the builder fails the source",
			provider: skipProvider,
			wantErr:  "freezer guards-skip freeze: ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var params hook.FreezerParams
			fc := probeConfig{FreezerBase: config.FreezerBase{Provider: tt.provider},
				sink: &params}
			c := testConfig(t, nil, &config.Hooks{Freeze: &config.Freeze{Config: fc}})
			tr := &probeTransport{name: "target"}
			dir := t.TempDir()
			worked := false
			scope := run.Scope{RunID: "r1", Target: "db", Source: "data", Dir: dir,
				Transport: tr}
			err := Wrapper(c, tt.opts...)(t.Context(), scope,
				func(context.Context, func(context.Context) error) error {
					worked = true
					return nil
				})
			if tt.wantErr != "" {
				var skip *source.SkipError
				if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) ||
					errors.As(err, &skip) || worked {
					t.Fatalf("Wrapper()() error = %v and work %v, want %q and no work",
						err, worked, tt.wantErr)
				}
				return
			}
			if err != nil || !worked {
				t.Fatalf("Wrapper()() error = %v and work %v, want the work", err, worked)
			}
			if params.Config != fc || params.Dir != dir || params.Transport != tr ||
				params.Label != "mega-doub-test-r1" {
				t.Errorf("Wrapper()() parameters %+v, want the configuration, %s, the "+
					"transport of the target and mega-doub-test-r1", params, dir)
			}
			if params.Resolver != tt.wantResolver ||
				params.LocalTransport != tt.wantLocal ||
				(params.Logger != nil) != tt.wantLogger {
				t.Errorf("Wrapper()() resolver %v, local transport %v, logger %v, want "+
					"%v, %v, %v", params.Resolver, params.LocalTransport,
					params.Logger != nil, tt.wantResolver, tt.wantLocal, tt.wantLogger)
			}
		})
	}
}

func TestWrapper_freezerErrors(t *testing.T) {
	registerProbes()
	tests := []struct {
		name     string
		provider string
		wantIs   error
	}{
		{name: "unknown provider", provider: "nope", wantIs: hook.ErrUnknownFreezer},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fc := probeConfig{FreezerBase: config.FreezerBase{Provider: tt.provider}}
			c := testConfig(t, nil, &config.Hooks{Freeze: &config.Freeze{Config: fc}})
			scope := run.Scope{RunID: "r1", Target: "db", Source: "data",
				Dir: t.TempDir(), Transport: transport.NewLocal()}
			err := Wrapper(c)(t.Context(), scope,
				func(context.Context, func(context.Context) error) error { return nil })
			if !errors.Is(err, tt.wantIs) {
				t.Errorf("Wrapper()() error = %v, want %v", err, tt.wantIs)
			}
		})
	}
}
