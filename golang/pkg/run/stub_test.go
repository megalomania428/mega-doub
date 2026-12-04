package run

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// testRunID is the run identifier of the tests.
const testRunID = "run-1"

// record is one decoded log record.
type record map[string]any

// counts are the numbers of the record "collection completed".
type counts struct {
	sources, failed, skipped, interrupted int
}

// startedRecord is the record "collection started" for the number of targets.
func startedRecord(targets int) record {
	return record{
		"level": "INFO", "msg": "collection started", "run_id": testRunID,
		"targets": float64(targets),
	}
}

// completedRecord is the record "collection completed" with the numbers.
func completedRecord(n counts) record {
	return record{
		"level": "INFO", "msg": "collection completed", "run_id": testRunID,
		"sources": float64(n.sources), "failed": float64(n.failed),
		"skipped": float64(n.skipped), "interrupted": float64(n.interrupted),
		"duration_ms": "set",
	}
}

// decodeRaw returns the json records of b without the time field.
func decodeRaw(t *testing.T, b *bytes.Buffer) []record {
	t.Helper()
	var records []record
	dec := json.NewDecoder(b)
	for dec.More() {
		var r record
		if err := dec.Decode(&r); err != nil {
			t.Fatalf("decode a record: %v", err)
		}
		delete(r, "time")
		records = append(records, r)
	}
	return records
}

// decodeRecords returns the records of b like decodeRaw; a non-negative duration_ms
// becomes "set".
func decodeRecords(t *testing.T, b *bytes.Buffer) []record {
	t.Helper()
	records := decodeRaw(t, b)
	for _, r := range records {
		if d, ok := r["duration_ms"].(float64); ok && d >= 0 {
			r["duration_ms"] = "set"
		}
	}
	return records
}

// sortRecords orders records by their json text where parallel sources make the order
// of the records random.
func sortRecords(t *testing.T, records []record) {
	t.Helper()
	type keyed struct {
		key string
		r   record
	}
	items := make([]keyed, len(records))
	for i, r := range records {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("marshal a record: %v", err)
		}
		items[i] = keyed{key: string(b), r: r}
	}
	slices.SortFunc(items, func(a, b keyed) int { return strings.Compare(a.key, b.key) })
	for i := range items {
		records[i] = items[i].r
	}
}

// stubTransport is the transport of the tests; only Kind and Close work.
type stubTransport struct {
	transport.Transport
	onClose func()
}

func (*stubTransport) Kind() string {
	return transport.KindLocal
}

func (s *stubTransport) Close() error {
	if s.onClose != nil {
		s.onClose()
	}
	return nil
}

// stubFactory returns a new stubTransport.
func stubFactory(context.Context, config.TargetSettings) (transport.Transport, error) {
	return &stubTransport{}, nil
}

// stubResolver is the secret resolver of the tests.
type stubResolver struct{}

func (*stubResolver) Resolve(context.Context, secret.Ref) (secret.Value, error) {
	return secret.Value{}, nil
}

// runFunc is what a stub source does in Run.
type runFunc func(
	ctx context.Context, rt *source.Runtime, dst string,
) (*source.Report, error)

// stubConfig is the source configuration of the tests.
type stubConfig struct {
	config.SourceBase
	run      runFunc
	buildErr error
}

func (*stubConfig) Validate() []config.Problem {
	return nil
}

// stubSource runs the function of its configuration; without one it reports nothing.
type stubSource struct {
	cfg *stubConfig
}

// ID differs from the identifier of the configuration: the runner must not read it.
func (s stubSource) ID() string {
	return "own-" + s.cfg.ID
}

func (s stubSource) Run(
	ctx context.Context, rt *source.Runtime, dst string,
) (*source.Report, error) {
	if s.cfg.run == nil {
		return &source.Report{}, nil
	}
	return s.cfg.run(ctx, rt, dst)
}

// buildStub is the source builder of the tests.
func buildStub(cfg config.SourceConfig) (source.Source, error) {
	sc, ok := cfg.(*stubConfig)
	if !ok {
		return nil, fmt.Errorf("unexpected source configuration %T", cfg)
	}
	if sc.buildErr != nil {
		return nil, sc.buildErr
	}
	return stubSource{cfg: sc}, nil
}

// stub returns the configuration of a stub source.
func stub(id string, run runFunc) *stubConfig {
	return &stubConfig{SourceBase: config.SourceBase{Type: "stub", ID: id}, run: run}
}

// newTarget returns a local target with the stub sources.
func newTarget(name string, sources ...*stubConfig) config.Target {
	target := config.Target{
		TargetSettings: config.TargetSettings{Name: name, Transport: transport.KindLocal},
	}
	for _, sc := range sources {
		target.Sources = append(target.Sources, sc)
	}
	return target
}

// newConfig returns a configuration with copy_dir and state_dir in a temporary directory;
// copy_dir does not exist yet.
func newConfig(t *testing.T, targets ...config.Target) *config.Config {
	dir := t.TempDir()
	return &config.Config{
		Global: config.Global{
			CopyDir:         filepath.Join(dir, "copy"),
			StateDir:        filepath.Join(dir, "state"),
			ParallelTargets: 4,
			ParallelSources: 2,
		},
		Targets: targets,
	}
}

// baseOptions are the options of the tests: cfg, the stub factory and builder, the run
// identifier testRunID and a json logger that writes to buf.
func baseOptions(cfg *config.Config, buf *bytes.Buffer) []Option {
	return []Option{
		WithConfig(cfg),
		WithTransportFactory(stubFactory),
		WithBuilder(buildStub),
		WithRunID(testRunID),
		WithLogger(logging.New(buf, slog.LevelDebug, logging.FormatJSON)),
	}
}

// collect runs Collect with baseOptions followed by opts and returns the summary and the
// records.
func collect(t *testing.T, cfg *config.Config, opts ...Option) (*Summary, []record) {
	t.Helper()
	var buf bytes.Buffer
	sum, err := Collect(t.Context(), append(baseOptions(cfg, &buf), opts...)...)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	return sum, decodeRecords(t, &buf)
}

// events is a list of texts that goroutines append to.
type events struct {
	mu   sync.Mutex
	list []string
}

func (e *events) add(s string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, s)
}

func (e *events) get() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.list)
}

// meter counts the scopes that run at once; full is closed when the count first reaches
// want.
type meter struct {
	mu        sync.Mutex
	cur, peak int
	want      int
	full      chan struct{}
	closed    bool
}

func newMeter(want int) *meter {
	return &meter{want: want, full: make(chan struct{})}
}

func (m *meter) add(d int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cur += d
	m.peak = max(m.peak, m.cur)
	if d > 0 && m.cur == m.want && !m.closed {
		m.closed = true
		close(m.full)
	}
}

func (m *meter) current() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cur
}

func (m *meter) highest() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.peak
}

// expiring is a context that ends with DeadlineExceeded when expire is called, so a test
// controls the moment of the deadline.
type expiring struct {
	context.Context
	done chan struct{}
}

func (e *expiring) Done() <-chan struct{} { return e.done }

func (e *expiring) Err() error {
	select {
	case <-e.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (e *expiring) expire() { close(e.done) }

// cancelHandler cancels the collection after the first record with the message msg.
type cancelHandler struct {
	slog.Handler
	msg    string
	cancel func()
}

func (h *cancelHandler) Handle(ctx context.Context, r slog.Record) error {
	err := h.Handler.Handle(ctx, r)
	if r.Message == h.msg {
		h.cancel()
	}
	return err
}

func (h *cancelHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &cancelHandler{Handler: h.Handler.WithAttrs(attrs), msg: h.msg, cancel: h.cancel}
}

func (h *cancelHandler) WithGroup(name string) slog.Handler {
	return &cancelHandler{Handler: h.Handler.WithGroup(name), msg: h.msg, cancel: h.cancel}
}
