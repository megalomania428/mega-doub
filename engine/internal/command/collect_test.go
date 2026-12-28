// cspell:ignore doub duplicacy

package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/internal/cli"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// collectionStarted is the pattern of the record collection started of one target.
const collectionStarted = `level=INFO msg="collection started" run_id=\S+ targets=1`

// noTargets is the pattern of the warning of a configuration without targets.
const noTargets = `level=WARN msg="configuration warning" ` +
	`.*warning="no targets configured"`

// noSources is the pattern of the warning of the target bare without sources.
const noSources = `level=WARN msg="configuration warning" ` +
	`.*warning="target \\"bare\\" has no sources"`

// targetLocal returns the section targets with the target local of the transport local
// and its sources written as a flow sequence.
func targetLocal(sources string) string {
	return "targets:\n  - name: local\n    transport: local\n    sources: " + sources + "\n"
}

// sourceCompleted returns the pattern of the record source completed of the source id
// of the target.
func sourceCompleted(target, id string) string {
	return `level=INFO msg="source completed" target=` + target + ` source=` + id +
		` duration_ms=\d+ bytes=\d+ files=\d+ warnings=0`
}

// collectionCompleted returns the pattern of the record collection completed with the
// counts of the sources.
func collectionCompleted(sources, failed, skipped, interrupted int) string {
	return fmt.Sprintf(`level=INFO msg="collection completed" run_id=\S+ sources=%d `+
		`failed=%d skipped=%d interrupted=%d duration_ms=\d+`, sources, failed, skipped,
		interrupted)
}

// collectedRecords returns the patterns of the records of a collection of one target
// whose sources complete in the order of ids, with the records copy entry not in
// configuration of the paths extra in their order.
func collectedRecords(t *testing.T, target string, ids, extra []string) []string {
	t.Helper()
	records := []string{collectionStarted}
	for _, id := range ids {
		records = append(records, sourceCompleted(target, id))
	}
	for _, p := range extra {
		records = append(records,
			`level=WARN msg="copy entry not in configuration" path=`+slogValue(t, p))
	}
	return append(records, collectionCompleted(len(ids), 0, 0, 0))
}

// backupStarted returns the patterns of the records of backup up to the end of the
// collection, where the source data of the target local completes and the paths extra
// are reported.
func (s *initSetup) backupStarted(t *testing.T, extra ...string) []string {
	t.Helper()
	return append(s.started(t, "backup"),
		collectedRecords(t, "local", []string{"data"}, extra)...)
}

// recorder notes the order of the openings of the session, of the transports and of the
// runs of the sources; watch is a file whose presence every event notes, broken is the
// name of a target whose transport fails to build.
type recorder struct {
	mu     sync.Mutex
	events []string
	watch  string
	broken string
}

// add adds the event, with the suffix + when the watched file is present.
func (r *recorder) add(event string) {
	if r.watch != "" {
		if _, err := os.Lstat(r.watch); err == nil {
			event += "+"
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

// list returns the events so far.
func (r *recorder) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

// record makes every opening of the session add the event open until the end of the
// test.
func (r *recorder) record(t *testing.T) {
	t.Helper()
	saved := openSession
	t.Cleanup(func() { openSession = saved })
	openSession = func(ctx context.Context, opts ...dup.SessionOption) (*dup.Session,
		error) {
		r.add("open")
		return saved(ctx, opts...)
	}
}

// buildTransport adds the event transport <name> <transport> <service slots> <data
// slots>, with the suffix incomplete without the resolver or the logger, and returns
// the local transport, which the test sources do not use.
func (r *recorder) buildTransport(_ context.Context, t config.TargetSettings,
	o TransportOptions) (transport.Transport, error) {
	event := fmt.Sprintf("transport %s %s %d %d", t.Name, t.Transport, o.ControlSessions,
		o.DataSessions)
	if o.Resolver == nil || o.Logger == nil {
		event += " incomplete"
	}
	r.add(event)
	if t.Name == r.broken {
		return nil, errors.New("fake-failure")
	}
	return transport.NewLocal(), nil
}

// build builds the source of cfg with source.Build, so that its run adds the event
// source <id> when it ends.
func (r *recorder) build(cfg config.SourceConfig) (source.Source, error) {
	s, err := source.Build(cfg)
	if err != nil {
		return nil, err
	}
	return recordedSource{Source: s, r: r}, nil
}

// deps returns the dependencies with the transports and the sources of the recorder.
func (r *recorder) deps() Deps {
	return Deps{NewTransport: r.buildTransport, NewSource: r.build}
}

// recordedSource is a source whose run adds an event.
type recordedSource struct {
	source.Source
	r *recorder
}

// Run runs the source and then adds the event source <id>.
func (s recordedSource) Run(ctx context.Context, rt *source.Runtime,
	dst string) (*source.Report, error) {
	report, err := s.Source.Run(ctx, rt, dst)
	s.r.add("source " + s.ID())
	return report, err
}

// emptySource builds a source that completes without writing anything.
func emptySource(cfg config.SourceConfig) (source.Source, error) {
	return idleSource{id: cfg.SourceID()}, nil
}

// idleSource is a source that writes nothing.
type idleSource struct {
	id string
}

// ID returns the identifier of the source.
func (s idleSource) ID() string {
	return s.id
}

// Run completes at once without files.
func (s idleSource) Run(context.Context, *source.Runtime, string) (*source.Report,
	error) {
	return &source.Report{}, nil
}

// stopSource is a source whose run calls stop in parallel with the source, so that the
// stop comes while the source waits for it.
type stopSource struct {
	source.Source
	stop func()
}

// Run calls stop in another goroutine and runs the source.
func (s stopSource) Run(ctx context.Context, rt *source.Runtime,
	dst string) (*source.Report, error) {
	go s.stop()
	return s.Source.Run(ctx, rt, dst)
}

func Test_handle_backupCollect(t *testing.T) {
	const (
		prunePattern = `level=ERROR msg="storage operation failed" operation=prune ` +
			`id=\S+ error=.+`
		failedBad = `level=ERROR msg="source failed" target=local source=bad ` +
			`error=fake-failure`
		emptyCopy = `level=ERROR msg="storage operation failed" operation=backup ` +
			`id=SNAPSHOT_EMPTY error=".*copy directory has no files"`
	)
	tests := []struct {
		name string
		// targets is the section targets of the configuration, none when it is empty.
		targets string
		// global holds the extra lines of global.
		global string
		// prepare prepares the setup and the recorder before the run; nil – nothing.
		prepare func(t *testing.T, s *initSetup, r *recorder)
		want    int
		// wantRecords returns the patterns of all the records, the records of the bridge
		// of duplicacy left out.
		wantRecords func(t *testing.T, s *initSetup) []string
		// wantEvents are the events of the recorder.
		wantEvents []string
		// wantRevision tells that the run has created the revision 1.
		wantRevision bool
	}{
		{
			name:    "partial file of a source removed before the backup",
			targets: targetLocal("[{type: test, id: part, path: /srv/x.part}]"),
			prepare: func(t *testing.T, s *initSetup, r *recorder) {
				s.fill(t)
				s.initialize(t)
				r.watch = filepath.Join(s.copyDir, "local", "part", "srv", "x.part")
			},
			want: model.ExitOK,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				records := append(s.started(t, "backup"),
					collectedRecords(t, "local", []string{"part"}, []string{"a.txt"})...)
				return append(records, `level=INFO msg="partial files removed" count=1`,
					s.backupRecord(t, 1),
					levelCompleted(levelAfterBackup, 1),
					levelCompleted(levelAllRevisions, 1))
			},
			wantEvents: []string{"open", "transport local local 3 7", "source part+",
				"open"},
			wantRevision: true,
		},
		{
			name:    "storage without a config",
			targets: targetLocal("[{type: test, id: data, path: /srv/data}]"),
			prepare: func(t *testing.T, s *initSetup, _ *recorder) { s.fill(t) },
			want:    model.ExitStorage,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return append(s.started(t, "backup"), s.notInitializedRecord(t))
			},
			wantEvents: []string{"open"},
		},
		{
			name: "no targets",
			prepare: func(t *testing.T, s *initSetup, _ *recorder) {
				s.fill(t)
				s.initialize(t)
				writeFiles(t, map[string]string{
					filepath.Join(s.copyDir, "b.part"): "fake-partial\n"})
			},
			want: model.ExitOK,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return append(append([]string{noTargets}, s.started(t, "backup")...),
					`level=INFO msg="partial files removed" count=1`, s.backupRecord(t, 1),
					levelCompleted(levelAfterBackup, 1),
					levelCompleted(levelAllRevisions, 1))
			},
			wantEvents:   []string{"open"},
			wantRevision: true,
		},
		{
			name: "failed source with a revision",
			targets: targetLocal("[{type: test, id: data, path: /srv/data}, " +
				"{type: test, id: bad, path: /srv/bad, fail: fake-failure}]"),
			global:  "  parallel_sources: 1\n",
			prepare: func(t *testing.T, s *initSetup, _ *recorder) { s.initialize(t) },
			want:    model.ExitSource,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return append(s.started(t, "backup"), collectionStarted,
					sourceCompleted("local", "data"), failedBad,
					collectionCompleted(2, 1, 0, 0), s.backupRecord(t, 1),
					levelCompleted(levelAfterBackup, 1),
					levelCompleted(levelAllRevisions, 1))
			},
			wantEvents: []string{"open", "transport local local 2 8", "source data",
				"source bad", "open"},
			wantRevision: true,
		},
		{
			name: "secret in the error of a source",
			targets: targetLocal("[{type: test, id: data, path: /srv/data}, " +
				"{type: test, id: bad, path: /srv/bad, fail: " + initPassword + "}]"),
			global:  "  parallel_sources: 1\n",
			prepare: func(t *testing.T, s *initSetup, _ *recorder) { s.initialize(t) },
			want:    model.ExitSource,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return append(s.started(t, "backup"), collectionStarted,
					sourceCompleted("local", "data"),
					`level=ERROR msg="source failed" target=local source=bad error=\*\*\*`,
					collectionCompleted(2, 1, 0, 0), s.backupRecord(t, 1),
					levelCompleted(levelAfterBackup, 1),
					levelCompleted(levelAllRevisions, 1))
			},
			wantEvents: []string{"open", "transport local local 2 8", "source data",
				"source bad", "open"},
			wantRevision: true,
		},
		{
			name: "target without sources",
			targets: "targets:\n  - name: good\n    transport: local\n" +
				"    sources: [{type: test, id: data, path: /srv/data}]\n" +
				"  - name: bare\n    transport: local\n    sources: []\n",
			global:  "  parallel_targets: 1\n",
			prepare: func(t *testing.T, s *initSetup, _ *recorder) { s.initialize(t) },
			want:    model.ExitOK,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return append(append([]string{noSources}, s.started(t, "backup")...),
					`level=INFO msg="collection started" run_id=\S+ targets=2`,
					sourceCompleted("good", "data"), collectionCompleted(1, 0, 0, 0),
					s.backupRecord(t, 1),
					levelCompleted(levelAfterBackup, 1),
					levelCompleted(levelAllRevisions, 1))
			},
			wantEvents: []string{"open", "transport good local 3 7", "source data",
				"transport bare local 3 7", "open"},
			wantRevision: true,
		},
		{
			name: "target without sources and a failed transport",
			targets: "targets:\n  - name: good\n    transport: local\n" +
				"    sources: [{type: test, id: data, path: /srv/data}]\n" +
				"  - name: bare\n    transport: local\n    sources: []\n",
			global: "  parallel_targets: 1\n",
			prepare: func(t *testing.T, s *initSetup, r *recorder) {
				s.initialize(t)
				r.broken = "bare"
			},
			want: model.ExitSource,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return append(append([]string{noSources}, s.started(t, "backup")...),
					`level=INFO msg="collection started" run_id=\S+ targets=2`,
					sourceCompleted("good", "data"),
					`level=ERROR msg="target failed" target=bare `+
						`error="create the transport: fake-failure"`,
					collectionCompleted(1, 0, 0, 0), s.backupRecord(t, 1),
					levelCompleted(levelAfterBackup, 1),
					levelCompleted(levelAllRevisions, 1))
			},
			wantEvents: []string{"open", "transport good local 3 7", "source data",
				"transport bare local 3 7", "open"},
			wantRevision: true,
		},
		{
			name:    "failed source and a failed backup",
			targets: targetLocal("[{type: test, id: bad, path: /srv/bad, fail: fake-failure}]"),
			prepare: func(t *testing.T, s *initSetup, _ *recorder) { s.initialize(t) },
			want:    model.ExitStorage,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return append(s.started(t, "backup"), collectionStarted, failedBad,
					collectionCompleted(1, 1, 0, 0), emptyCopy)
			},
			wantEvents: []string{"open", "transport local local 3 7", "source bad", "open"},
		},
		{
			name: "failed source and a failed prune",
			targets: targetLocal("[{type: test, id: data, path: /srv/data}, " +
				"{type: test, id: bad, path: /srv/bad, fail: fake-failure}]"),
			global: "  parallel_sources: 1\n",
			prepare: func(t *testing.T, s *initSetup, _ *recorder) {
				s.prune = pruneEnabled
				s.initialize(t)
				// The prune reads every revision of the snapshot ID and fails on this one.
				other := filepath.Join(s.storage, "snapshots", "other-main")
				if err := os.MkdirAll(other, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFiles(t, map[string]string{filepath.Join(other, "1"): "fake-broken\n"})
			},
			want: model.ExitStorage,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return append(s.started(t, "backup"), collectionStarted,
					sourceCompleted("local", "data"), failedBad,
					collectionCompleted(2, 1, 0, 0), s.backupRecord(t, 1), prunePattern,
					levelCompleted(levelAfterBackup, 1),
					levelCompleted(levelAllRevisions, 1))
			},
			wantEvents: []string{"open", "transport local local 2 8", "source data",
				"source bad", "open"},
			wantRevision: true,
		},
		{
			name:    "copy directory not prepared after the collection",
			targets: targetLocal("[{type: test, id: data, path: /srv/data}]"),
			prepare: func(t *testing.T, s *initSetup, _ *recorder) {
				if os.Geteuid() == 0 {
					t.Skip("root reads a directory without the read permission")
				}
				s.initialize(t)
				// The scan of the collection reads only the targets, the removal of the
				// partial files reads this directory.
				secret := filepath.Join(s.copyDir, "secret")
				if err := os.MkdirAll(secret, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(secret, 0o000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(secret, 0o700) })
			},
			want: model.ExitStorage,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return append(s.backupStarted(t, "secret"), `level=ERROR `+
					`msg="storage operation failed" operation=backup `+
					`error=".*prepare copy directory: .*permission denied.*"`)
			},
			wantEvents: []string{"open", "transport local local 3 7", "source data"},
		},
		{
			name: "failed target with a revision",
			targets: "targets:\n  - name: good\n    transport: local\n" +
				"    sources: [{type: test, id: data, path: /srv/data}]\n" +
				"  - name: broken\n    transport: local\n" +
				"    sources: [{type: test, id: lost, path: /srv/lost}]\n",
			global: "  parallel_targets: 1\n",
			prepare: func(t *testing.T, s *initSetup, r *recorder) {
				s.initialize(t)
				r.broken = "broken"
			},
			want: model.ExitSource,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return append(s.started(t, "backup"),
					`level=INFO msg="collection started" run_id=\S+ targets=2`,
					sourceCompleted("good", "data"),
					`level=ERROR msg="target failed" target=broken `+
						`error="create the transport: fake-failure"`,
					collectionCompleted(2, 1, 0, 0), s.backupRecord(t, 1),
					levelCompleted(levelAfterBackup, 1),
					levelCompleted(levelAllRevisions, 1))
			},
			wantEvents: []string{"open", "transport good local 3 7",
				"source data", "transport broken local 3 7", "open"},
			wantRevision: true,
		},
		{
			name: "skipped source",
			targets: targetLocal("[{type: test, id: data, path: /srv/data}, " +
				"{type: test, id: off, path: /srv/off, skip: fake-reason}]"),
			global:  "  parallel_sources: 1\n",
			prepare: func(t *testing.T, s *initSetup, _ *recorder) { s.initialize(t) },
			want:    model.ExitOK,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return append(s.started(t, "backup"), collectionStarted,
					sourceCompleted("local", "data"),
					`level=WARN msg="source skipped" target=local source=off `+
						`reason=fake-reason`,
					collectionCompleted(2, 0, 1, 0), s.backupRecord(t, 1),
					levelCompleted(levelAfterBackup, 1),
					levelCompleted(levelAllRevisions, 1))
			},
			wantEvents: []string{"open", "transport local local 2 8", "source data",
				"source off", "open"},
			wantRevision: true,
		},
		{
			name: "ssh target with the transport of Deps",
			targets: "targets:\n  - name: remote\n    transport: ssh\n" +
				"    host: db.example.invalid\n    user: backup\n" +
				"    known_hosts: /etc/mega-doub/known_hosts\n" +
				"    sources: [{type: test, id: data, path: /srv/data}]\n",
			global:  "  parallel_sources: 3\n",
			prepare: func(t *testing.T, s *initSetup, _ *recorder) { s.initialize(t) },
			want:    model.ExitOK,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return append(append(s.started(t, "backup"),
					collectedRecords(t, "remote", []string{"data"}, nil)...),
					s.backupRecord(t, 1),
					levelCompleted(levelAfterBackup, 1),
					levelCompleted(levelAllRevisions, 1))
			},
			wantEvents: []string{"open", "transport remote ssh 4 6", "source data",
				"open"},
			wantRevision: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			s.global = tt.global
			r := &recorder{}
			if tt.prepare != nil {
				tt.prepare(t, s, r)
			}
			r.record(t)
			path := s.writeTargets(t, tt.targets)
			got, stdout, stderr := execute(t, r.deps(), "backup", "-c", path)
			if got != tt.want {
				t.Errorf("cli.Execute() = %v, want %v: %s", got, tt.want, stderr)
			}
			if stdout != "" {
				t.Errorf("cli.Execute() stdout = %q, want none", stdout)
			}
			matchRecords(t, storageRecords(stderr), tt.wantRecords(t, s))
			checkOutput(t, stdout, stderr)
			if strings.Contains(stderr, initPassword) {
				t.Errorf("cli.Execute() stderr holds the storage password: %s", stderr)
			}
			if events := r.list(); !reflect.DeepEqual(events, tt.wantEvents) {
				t.Errorf("events = %q, want %q", events, tt.wantEvents)
			}
			revision := filepath.Join(s.storage, "snapshots", "init-main", "1")
			if tt.wantRevision {
				exist(t, revision)
			} else {
				notExist(t, revision)
			}
		})
	}
}

func Test_handle_backupCollectCancel(t *testing.T) {
	const (
		interrupted = `level=ERROR msg=interrupted error="context canceled"`
		timedOut    = `level=ERROR msg="timed out" timeout=1h0m0s`
	)
	tests := []struct {
		name string
		// signal cancels the run in the running source as a signal does; otherwise
		// global.timeout of 1h expires there by the replaced withTimeoutCause.
		signal bool
		// wantStop is the pattern of the last record.
		wantStop string
	}{
		{name: "signal during the collection", signal: true, wantStop: interrupted},
		{name: "timeout during the collection", wantStop: timedOut},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			s.fill(t)
			s.initialize(t)
			part := filepath.Join(s.copyDir, "b.part")
			writeFiles(t, map[string]string{part: "fake-partial\n"})
			if !tt.signal {
				s.global = "  timeout: 1h\n"
			}
			r := &recorder{}
			r.record(t)
			path := s.writeTargets(t,
				targetLocal("[{type: test, id: data, path: /srv/data, wait: true}]"))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stop := cancel
			if !tt.signal {
				saved := withTimeoutCause
				t.Cleanup(func() { withTimeoutCause = saved })
				withTimeoutCause = func(parent context.Context, _ time.Duration,
					cause error) (context.Context, context.CancelFunc) {
					expired, expire := context.WithCancelCause(parent)
					stop = func() { expire(cause) }
					return expired, func() { expire(context.Canceled) }
				}
			}
			deps := r.deps()
			deps.NewSource = func(cfg config.SourceConfig) (source.Source, error) {
				src, err := r.build(cfg)
				if err != nil {
					return nil, err
				}
				return stopSource{Source: src, stop: func() { stop() }}, nil
			}
			stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
			got := cli.Execute(ctx, []string{"backup", "-c", path}, stdout, stderr,
				cli.Build{}, New(deps))
			if got != model.ExitInterrupted {
				t.Errorf("cli.Execute() = %v, want %v: %s", got, model.ExitInterrupted,
					stderr)
			}
			if stdout.Len() > 0 {
				t.Errorf("cli.Execute() stdout = %q, want none", stdout)
			}
			// The interrupted source has no record of its own.
			want := append(s.started(t, "backup"), collectionStarted,
				collectionCompleted(1, 0, 0, 1), tt.wantStop)
			matchRecords(t, storageRecords(stderr.String()), want)
			checkOutput(t, stdout.String(), stderr.String())
			opens := 0
			for _, event := range r.list() {
				if event == "open" {
					opens++
				}
			}
			if opens != 1 {
				t.Errorf("sessions opened %d times, want once before the collection", opens)
			}
			exist(t, part)
			notExist(t, filepath.Join(s.storage, "snapshots", "init-main", "1"))
		})
	}
}

func Test_newTransport(t *testing.T) {
	type args struct {
		t config.TargetSettings
		o TransportOptions
	}
	// The transport connects at its first command, the file is there for a reader of
	// known_hosts in the constructor.
	known := filepath.Join(t.TempDir(), "known_hosts")
	writeFiles(t, map[string]string{known: ""})
	remote := config.TargetSettings{Name: "remote", Transport: transport.KindSSH,
		Host: "db.example.invalid", Port: 22, User: "backup", Auth: []string{"agent"},
		KnownHosts: known, ConnectTimeout: config.Duration(10 * time.Second)}
	tests := []struct {
		name     string
		args     args
		wantKind string
		wantErr  bool
	}{
		{
			name: "local",
			args: args{t: config.TargetSettings{Name: "here",
				Transport: transport.KindLocal}},
			wantKind: transport.KindLocal,
		},
		{
			name:     "ssh",
			args:     args{t: remote, o: TransportOptions{ControlSessions: 3, DataSessions: 7}},
			wantKind: transport.KindSSH,
		},
		{
			name:    "ssh without service slots",
			args:    args{t: remote, o: TransportOptions{DataSessions: 7}},
			wantErr: true,
		},
		{
			name:    "unknown transport",
			args:    args{t: config.TargetSettings{Name: "other", Transport: "ftp"}},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := newTransport(t.Context(), tt.args.t, tt.args.o)
			if (err != nil) != tt.wantErr {
				t.Fatalf("newTransport() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				if got != nil {
					t.Errorf("newTransport() = %v with the error, want nil", got)
				}
				return
			}
			defer func() { _ = got.Close() }()
			if got.Kind() != tt.wantKind {
				t.Errorf("newTransport().Kind() = %q, want %q", got.Kind(), tt.wantKind)
			}
		})
	}
}

// holderSource is a source configuration that holds a service slot of an ssh target for
// its whole run when hold is set.
type holderSource struct {
	config.SourceBase
	hold bool
}

func (holderSource) Validate() []config.Problem { return nil }

func (s holderSource) HoldsControl() bool { return s.hold }

// holderFreezer is a freezer configuration that holds a service slot of an ssh target
// when hold is set.
type holderFreezer struct {
	config.FreezerBase
	hold bool
}

func (holderFreezer) Validate() []config.Problem { return nil }

func (f holderFreezer) HoldsControl() bool { return f.hold }

// frozenSource returns a holderSource of hold with a holderFreezer of freezerHold.
func frozenSource(hold, freezerHold bool) config.SourceConfig {
	hooks := &config.Hooks{Freeze: &config.Freeze{Config: holderFreezer{hold: freezerHold}}}
	return holderSource{SourceBase: config.SourceBase{Type: "holder", Hooks: hooks},
		hold: hold}
}

// frozenTarget returns the target web with the sources.
func frozenTarget(sources ...config.SourceConfig) []config.Target {
	return []config.Target{{TargetSettings: config.TargetSettings{Name: "web"},
		Sources: sources}}
}

// holderTarget returns the target name with a source holderSource per value of holds.
func holderTarget(name string, holds ...bool) config.Target {
	target := config.Target{TargetSettings: config.TargetSettings{Name: name}}
	for i, hold := range holds {
		base := config.SourceBase{Type: "holder", ID: fmt.Sprintf("s%d", i)}
		target.Sources = append(target.Sources, holderSource{SourceBase: base, hold: hold})
	}
	return target
}

func Test_storageRun_transportOptions(t *testing.T) {
	tests := []struct {
		name            string
		parallelSources int
		targets         []config.Target
		wantControl     int
		wantData        int
	}{
		{name: "one source", parallelSources: 1, wantControl: 2, wantData: 8},
		{name: "default sources", parallelSources: 2, wantControl: 3, wantData: 7},
		{name: "nine sources", parallelSources: 9, wantControl: 10, wantData: 1},
		{name: "more sources than sessions", parallelSources: 12, wantControl: 13,
			wantData: 1},
		{name: "holder with one source", parallelSources: 1,
			targets: []config.Target{holderTarget("web", true)}, wantControl: 3, wantData: 7},
		{name: "holders at most parallel sources", parallelSources: 2,
			targets: []config.Target{holderTarget("web", true, true, true)}, wantControl: 5,
			wantData: 5},
		{name: "sources that hold nothing", parallelSources: 2,
			targets: []config.Target{holderTarget("web", false, false)}, wantControl: 3,
			wantData: 7},
		{name: "holders of another target", parallelSources: 2,
			targets: []config.Target{holderTarget("web", false),
				holderTarget("db", true, true)}, wantControl: 3, wantData: 7},
		{name: "holders without data sessions", parallelSources: 9,
			targets: []config.Target{holderTarget("web", true)}, wantControl: 11, wantData: 1},
		{name: "freezer that holds", parallelSources: 1,
			targets: frozenTarget(frozenSource(false, true)), wantControl: 3, wantData: 7},
		{name: "freezer that holds nothing", parallelSources: 1,
			targets: frozenTarget(frozenSource(false, false)), wantControl: 2, wantData: 8},
		{name: "source and its freezer", parallelSources: 1,
			targets: frozenTarget(frozenSource(true, true)), wantControl: 4, wantData: 6},
		{name: "sources that hold the most", parallelSources: 2,
			targets: frozenTarget(frozenSource(true, true), frozenSource(false, false),
				frozenSource(false, true), frozenSource(true, false)), wantControl: 6,
			wantData: 4},
		{name: "hooks without a freezer", parallelSources: 1,
			targets: frozenTarget(holderSource{SourceBase: config.SourceBase{
				Hooks: &config.Hooks{}}}), wantControl: 2, wantData: 8},
	}
	resolver := secret.New(secret.VaultOptions{})
	logger := slog.New(slog.DiscardHandler)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sr := storageRun{logger: logger, resolver: resolver,
				loaded: &config.Loaded{Config: &config.Config{
					Global:  config.Global{ParallelSources: tt.parallelSources},
					Targets: tt.targets}}}
			want := TransportOptions{Resolver: resolver, Logger: logger,
				ControlSessions: tt.wantControl, DataSessions: tt.wantData}
			if got := sr.transportOptions("web"); !reflect.DeepEqual(got, want) {
				t.Errorf("storageRun.transportOptions(web) = %+v, want %+v", got, want)
			}
		})
	}
}

func Test_storageRun_transportFactory(t *testing.T) {
	got := map[string]TransportOptions{}
	sr := storageRun{loaded: &config.Loaded{Config: &config.Config{
		Global:  config.Global{ParallelSources: 2},
		Targets: []config.Target{holderTarget("web", true, true), holderTarget("db")}}},
		newTransport: func(_ context.Context, t config.TargetSettings,
			o TransportOptions) (transport.Transport, error) {
			got[t.Name] = o
			return transport.NewLocal(), nil
		}}
	factory := sr.transportFactory()
	for _, name := range []string{"web", "db"} {
		if _, err := factory(t.Context(), config.TargetSettings{Name: name}); err != nil {
			t.Fatalf("factory(%s) error = %v", name, err)
		}
	}
	want := map[string]TransportOptions{"web": {ControlSessions: 5, DataSessions: 5},
		"db": {ControlSessions: 3, DataSessions: 7}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("transport options %+v, want %+v", got, want)
	}
}
