// cspell:ignore pgbackup pgconn pgpass postgresql spcmap sslmode

package pgbackup

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// ptr returns a pointer to v.
func ptr[T any](v T) *T {
	return &v
}

// pgxConfig returns a valid configuration with the client pgx.
func pgxConfig() Config {
	return Config{FreezerBase: config.FreezerBase{Provider: Provider},
		Config: pgconn.Config{Client: ptr(pgconn.ClientPgx)}}
}

func TestRegister(t *testing.T) {
	Register()
	Register()
	if _, ok := config.FreezerDecoderFor(Provider); !ok {
		t.Fatalf("config.FreezerDecoderFor(%q) ok = false", Provider)
	}
	got, err := hook.BuildFreezer(Provider, hook.WithFreezerConfig(pgxConfig()),
		hook.WithFreezerDir(t.TempDir()), hook.WithFreezerTransport(transport.NewLocal()),
		hook.WithFreezerLabel("mega-doub-test-1"))
	if err != nil {
		t.Fatalf("hook.BuildFreezer() error = %v", err)
	}
	if got.Name() != Provider {
		t.Errorf("hook.BuildFreezer().Name() = %q, want %q", got.Name(), Provider)
	}
}

func Test_decode(t *testing.T) {
	type args struct {
		text string
	}
	tests := []struct {
		name    string
		args    args
		want    config.FreezerConfig
		wantErr bool
	}{
		{name: "all fields", args: args{text: "provider: pg-backup\nhost: db.internal\n" +
			"port: 5433\nuser: backup\npassword: env:PGPASS\nclient: pgx\n" +
			"wait_for_archive: false\ncheckpoint: spread\n"},
			want: Config{FreezerBase: config.FreezerBase{Provider: Provider},
				Config: pgconn.Config{Host: ptr("db.internal"), Port: ptr(5433),
					User: ptr("backup"), Password: "env:PGPASS",
					Client: ptr(pgconn.ClientPgx)},
				WaitForArchive: ptr(false), Checkpoint: ptr(checkpointSpread)}},
		{name: "no optional fields", args: args{text: "provider: pg-backup\n"},
			want: Config{FreezerBase: config.FreezerBase{Provider: Provider}}},
		{name: "unknown key", args: args{text: "provider: pg-backup\nlabel: x\n"},
			wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var doc yaml.Node
			if err := yaml.Load([]byte(tt.args.text), &doc); err != nil {
				t.Fatal(err)
			}
			got, err := decode(doc.Content[0], yaml.WithKnownFields())
			if (err != nil) != tt.wantErr {
				t.Fatalf("decode() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("decode() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestConfig_Validate(t *testing.T) {
	sslProblem := []config.Problem{{Path: "sslmode",
		Message: "TLS is not applied by psql with run_on: local and a TCP host, " +
			"use client: pgx or run_on: target"}}
	// tlsConfig is the configuration of a freezer with the fields of the arguments.
	tlsConfig := func(client, runOn, host, sslMode *string) Config {
		return Config{Config: pgconn.Config{Client: client, RunOn: runOn, Host: host,
			SSLMode: sslMode}}
	}
	local, target := ptr(pgconn.RunOnLocal), ptr(pgconn.RunOnTarget)
	psql, pgx := ptr(pgconn.ClientPsql), ptr(pgconn.ClientPgx)
	tests := []struct {
		name string
		c    Config
		want []config.Problem
	}{
		{name: "pgx", c: pgxConfig()},
		{name: "client psql by default",
			c: Config{FreezerBase: config.FreezerBase{Provider: Provider}}},
		{name: "client psql",
			c: Config{Config: pgconn.Config{Client: ptr(pgconn.ClientPsql)}}},
		{name: "checkpoint spread",
			c: Config{Config: pgconn.Config{Client: ptr(pgconn.ClientPgx)},
				Checkpoint: ptr(checkpointSpread)}},
		{name: "unknown checkpoint and port of pgconn",
			c: Config{Config: pgconn.Config{Client: ptr(pgconn.ClientPgx), Port: ptr(0)},
				Checkpoint: ptr("slow")},
			want: []config.Problem{{Path: "port", Message: "must be from 1 to 65535"},
				{Path: "checkpoint", Message: "must be one of fast, spread"}}},
		{name: "require with psql by default", want: sslProblem,
			c: tlsConfig(nil, local, ptr("db.example"), ptr("require"))},
		{name: "require with psql", want: sslProblem,
			c: tlsConfig(psql, local, ptr("db.example"), ptr("require"))},
		{name: "verify-ca with psql by default", want: sslProblem,
			c: tlsConfig(nil, local, ptr("db.example"), ptr("verify-ca"))},
		{name: "verify-ca with psql", want: sslProblem,
			c: tlsConfig(psql, local, ptr("db.example"), ptr("verify-ca"))},
		{name: "verify-full with psql by default", want: sslProblem,
			c: tlsConfig(nil, local, ptr("db.example"), ptr("verify-full"))},
		{name: "verify-full with psql", want: sslProblem,
			c: tlsConfig(psql, local, ptr("db.example"), ptr("verify-full"))},
		{name: "disable with a TCP host", c: tlsConfig(psql, local, ptr("db.example"),
			ptr("disable"))},
		{name: "allow with a TCP host", c: tlsConfig(psql, local, ptr("db.example"),
			ptr("allow"))},
		{name: "prefer with a TCP host", c: tlsConfig(psql, local, ptr("db.example"),
			ptr("prefer"))},
		{name: "no sslmode with a TCP host",
			c: tlsConfig(psql, local, ptr("db.example"), nil)},
		{name: "verify-full with a socket directory",
			c: tlsConfig(psql, local, ptr("/run/postgresql"), ptr("verify-full"))},
		{name: "verify-full without host",
			c: tlsConfig(psql, local, nil, ptr("verify-full"))},
		{name: "verify-full with run_on target",
			c: tlsConfig(psql, target, ptr("db.example"), ptr("verify-full"))},
		{name: "verify-full with run_on by default",
			c: tlsConfig(psql, nil, ptr("db.example"), ptr("verify-full"))},
		{name: "verify-full with pgx", c: tlsConfig(pgx, local, ptr("db.example"),
			ptr("verify-full"))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.Validate(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Validate() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestConfig_Warnings(t *testing.T) {
	c := pgxConfig()
	c.RunAs = ptr("postgres")
	var w config.Warner = c
	want := []config.Problem{{Path: "client",
		Message: "pgx cannot use peer authentication of run_as without password"}}
	if got := w.Warnings(); !reflect.DeepEqual(got, want) {
		t.Errorf("Config.Warnings() = %#v, want %#v", got, want)
	}
}

func TestConfig_HoldsControl(t *testing.T) {
	tests := []struct {
		name string
		c    pgconn.Config
		want bool
	}{
		{name: "default", want: true},
		{name: "psql on the target", c: pgconn.Config{Client: ptr(pgconn.ClientPsql),
			RunOn: ptr(pgconn.RunOnTarget)}, want: true},
		{name: "psql on the local host",
			c: pgconn.Config{RunOn: ptr(pgconn.RunOnLocal)}},
		{name: "pgx", c: pgconn.Config{Client: ptr(pgconn.ClientPgx)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var h config.ControlHolder = Config{Config: tt.c}
			if got := h.HoldsControl(); got != tt.want {
				t.Errorf("Config.HoldsControl() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfig_MarshalYAML(t *testing.T) {
	setValues := pgxConfig()
	setValues.User = ptr("backup")
	setValues.WaitForArchive = ptr(false)
	setValues.Checkpoint = ptr(checkpointSpread)
	tests := []struct {
		name string
		c    Config
		want string
	}{
		{name: "defaults", c: pgxConfig(),
			want: "provider: pg-backup\nhost: /var/run/postgresql\nport: 5432\n" +
				"run_on: target\nclient: pgx\nwait_for_archive: true\ncheckpoint: fast\n"},
		{name: "set values", c: setValues,
			want: "provider: pg-backup\nhost: /var/run/postgresql\nport: 5432\n" +
				"user: backup\nrun_on: target\nclient: pgx\nwait_for_archive: false\n" +
				"checkpoint: spread\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := yaml.Dump(tt.c)
			if err != nil {
				t.Fatalf("yaml.Dump() error = %v", err)
			}
			if string(out) != tt.want {
				t.Errorf("yaml.Dump() = %q, want %q", out, tt.want)
			}
			var doc yaml.Node
			if err := yaml.Load(out, &doc); err != nil {
				t.Fatal(err)
			}
			back, err := decode(doc.Content[0], yaml.WithKnownFields())
			if err != nil {
				t.Fatalf("decode() error = %v", err)
			}
			again, err := yaml.Dump(back)
			if err != nil || string(again) != tt.want {
				t.Errorf("yaml.Dump() after decode = %q, %v, want %q", again, err,
					tt.want)
			}
		})
	}
}

// otherConfig is a configuration of another provider.
type otherConfig struct {
	config.FreezerBase
}

// Validate implements config.FreezerConfig.
func (otherConfig) Validate() []config.Problem {
	return nil
}

func Test_build(t *testing.T) {
	withPassword := pgxConfig()
	withPassword.Password = "env:PGPASS"
	psqlLocal := Config{FreezerBase: config.FreezerBase{Provider: Provider},
		Config: pgconn.Config{RunOn: ptr(pgconn.RunOnLocal)}}
	pgxLocal := pgxConfig()
	pgxLocal.RunOn = ptr(pgconn.RunOnLocal)
	type args struct {
		opts []hook.FreezerOption
	}
	dir := t.TempDir()
	local := transport.NewLocal()
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{name: "ok", args: args{opts: []hook.FreezerOption{
			hook.WithFreezerConfig(pgxConfig()), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local), hook.WithFreezerLabel("l")}}},
		{name: "password with resolver", args: args{opts: []hook.FreezerOption{
			hook.WithFreezerConfig(withPassword), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local), hook.WithFreezerLabel("l"),
			hook.WithFreezerResolver(secret.New(secret.VaultOptions{}))}}},
		{name: "other configuration", args: args{opts: []hook.FreezerOption{
			hook.WithFreezerConfig(otherConfig{}), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local), hook.WithFreezerLabel("l")}},
			wantErr: "unexpected configuration type"},
		{name: "no directory", args: args{opts: []hook.FreezerOption{
			hook.WithFreezerConfig(pgxConfig()), hook.WithFreezerTransport(local),
			hook.WithFreezerLabel("l")}},
			wantErr: "the directory of the result is required"},
		{name: "no transport", args: args{opts: []hook.FreezerOption{
			hook.WithFreezerConfig(pgxConfig()), hook.WithFreezerDir(dir),
			hook.WithFreezerLabel("l")}},
			wantErr: "the transport of the target is required"},
		{name: "no label", args: args{opts: []hook.FreezerOption{
			hook.WithFreezerConfig(pgxConfig()), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local)}},
			wantErr: "the label is required"},
		{name: "password without resolver", args: args{opts: []hook.FreezerOption{
			hook.WithFreezerConfig(withPassword), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local), hook.WithFreezerLabel("l")}},
			wantErr: "the resolver of secrets is required"},
		{name: "psql on target", args: args{opts: []hook.FreezerOption{
			hook.WithFreezerConfig(Config{}), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local), hook.WithFreezerLabel("l")}}},
		{name: "psql run_on local", args: args{opts: []hook.FreezerOption{
			hook.WithFreezerConfig(psqlLocal), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local), hook.WithFreezerLocalTransport(local),
			hook.WithFreezerLabel("l")}}},
		{name: "psql run_on local without the local transport",
			args: args{opts: []hook.FreezerOption{
				hook.WithFreezerConfig(psqlLocal), hook.WithFreezerDir(dir),
				hook.WithFreezerTransport(local), hook.WithFreezerLabel("l")}},
			wantErr: "the local transport is required for run_on: local"},
		{name: "pgx run_on local without the local transport",
			args: args{opts: []hook.FreezerOption{
				hook.WithFreezerConfig(pgxLocal), hook.WithFreezerDir(dir),
				hook.WithFreezerTransport(local), hook.WithFreezerLabel("l")}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := build(tt.args.opts...)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("build() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("build() error = %v", err)
			}
			if got.Name() != Provider {
				t.Errorf("build().Name() = %q, want %q", got.Name(), Provider)
			}
		})
	}
}

// errLost is the error of a stop in a lost session.
var errLost = errors.New("conn closed")

// stubSession is a session of the tests: it records its calls and answers with its
// fields. stop waits for the end of its context when block is set. close records
// "close after write" when backup_label is already in dir.
type stubSession struct {
	num        int
	versionErr error
	startErr   error
	stopErr    error
	labelFile  string
	mapFile    string
	block      bool
	dir        string

	mu      sync.Mutex
	calls   []string
	aborted chan struct{}
}

// newStub returns a stubSession of PostgreSQL 16 with a label file.
func newStub() *stubSession {
	return &stubSession{num: 160000, labelFile: "START WAL LOCATION: 0/2000028\n",
		aborted: make(chan struct{})}
}

// record appends a call.
func (s *stubSession) record(call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
}

// Calls returns the recorded calls.
func (s *stubSession) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

func (s *stubSession) version(context.Context) (int, error) {
	s.record("version")
	return s.num, s.versionErr
}

func (s *stubSession) noTransactionTimeout(context.Context) error {
	s.record("no transaction_timeout")
	return nil
}

func (s *stubSession) start(_ context.Context, label string, fast bool) error {
	if fast {
		s.record("start " + label + " fast")
	} else {
		s.record("start " + label + " spread")
	}
	return s.startErr
}

func (s *stubSession) stop(ctx context.Context, wait bool) (string, string, error) {
	if wait {
		s.record("stop wait")
	} else {
		s.record("stop no wait")
	}
	if s.block {
		<-ctx.Done()
		return "", "", ctx.Err()
	}
	return s.labelFile, s.mapFile, s.stopErr
}

func (s *stubSession) abort() {
	s.record("abort")
	close(s.aborted)
}

func (s *stubSession) close() error {
	if _, err := os.Stat(filepath.Join(s.dir, labelName)); s.dir != "" && err == nil {
		s.record("close after write")
	} else {
		s.record("close")
	}
	return nil
}

// newFreezer returns a freezer of cfg in dir whose sessions are s, or errOpen.
func newFreezer(cfg Config, dir string, s *stubSession, errOpen error) *freezer {
	s.dir = dir
	return &freezer{cfg: cfg, dir: dir, label: "mega-doub-test-1",
		open: func(context.Context) (session, error) {
			if errOpen != nil {
				return nil, errOpen
			}
			return s, nil
		}}
}

// writeOld writes old result files to dir.
func writeOld(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{labelName, mapName} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// exists tells whether dir has the file name.
func exists(t *testing.T, dir, name string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func Test_freezer_Freeze(t *testing.T) {
	errOpen := errors.New("connect: refused")
	spread := pgxConfig()
	spread.Checkpoint = ptr(checkpointSpread)
	tests := []struct {
		name      string
		cfg       Config
		num       int
		startErr  error
		errOpen   error
		wantErr   string
		wantCalls []string
	}{
		{name: "fast on 16", cfg: pgxConfig(), num: 160000,
			wantCalls: []string{"version", "start mega-doub-test-1 fast"}},
		{name: "spread on 17", cfg: spread, num: 170000,
			wantCalls: []string{"version", "no transaction_timeout",
				"start mega-doub-test-1 spread"}},
		{name: "version 14", cfg: pgxConfig(), num: 140000,
			wantErr:   "postgres server version 140000 is not supported",
			wantCalls: []string{"version", "close"}},
		{name: "start fails", cfg: pgxConfig(), num: 150000,
			startErr: errors.New("permission denied"), wantErr: "start backup",
			wantCalls: []string{"version", "start mega-doub-test-1 fast", "close"}},
		{name: "open fails", cfg: pgxConfig(), errOpen: errOpen,
			wantErr: "connect: refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeOld(t, dir)
			s := newStub()
			s.num, s.startErr = tt.num, tt.startErr
			f := newFreezer(tt.cfg, dir, s, tt.errOpen)
			err := f.Freeze(context.Background())
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("freezer.Freeze() error = %v, want %q", err, tt.wantErr)
				}
				if err := f.Thaw(context.Background()); err != nil {
					t.Errorf("freezer.Thaw() after a failed Freeze = %v, want nil", err)
				}
			} else if err != nil {
				t.Fatalf("freezer.Freeze() error = %v", err)
			}
			if got := s.Calls(); !reflect.DeepEqual(got, tt.wantCalls) {
				t.Errorf("calls = %q, want %q", got, tt.wantCalls)
			}
			for _, name := range []string{labelName, mapName} {
				if exists(t, dir, name) {
					t.Errorf("old %s is left after Freeze", name)
				}
			}
		})
	}
}

func Test_freezer_Thaw(t *testing.T) {
	noWait := pgxConfig()
	noWait.WaitForArchive = ptr(false)
	tests := []struct {
		name      string
		cfg       Config
		mapFile   string
		stopErr   error
		wantMap   bool
		wantErr   string
		wantCalls []string
	}{
		{name: "label only", cfg: pgxConfig(),
			wantCalls: []string{"version", "start mega-doub-test-1 fast", "stop wait",
				"close"}},
		{name: "label and map", cfg: noWait, mapFile: "16384 /srv/tbs\n", wantMap: true,
			wantCalls: []string{"version", "start mega-doub-test-1 fast", "stop no wait",
				"close"}},
		{name: "lost session", cfg: pgxConfig(), stopErr: errLost,
			wantErr: "backup is not usable: stop backup: conn closed",
			wantCalls: []string{"version", "start mega-doub-test-1 fast", "stop wait",
				"abort", "close"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			s := newStub()
			s.mapFile, s.stopErr = tt.mapFile, tt.stopErr
			f := newFreezer(tt.cfg, dir, s, nil)
			if err := f.Freeze(context.Background()); err != nil {
				t.Fatalf("freezer.Freeze() error = %v", err)
			}
			err := f.Thaw(context.Background())
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("freezer.Thaw() error = %v, want %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("freezer.Thaw() error = %v", err)
			}
			if again := f.Thaw(context.Background()); again != err {
				t.Errorf("repeated freezer.Thaw() = %v, want %v", again, err)
			}
			if got := s.Calls(); !reflect.DeepEqual(got, tt.wantCalls) {
				t.Errorf("calls = %q, want %q", got, tt.wantCalls)
			}
			label, err := os.ReadFile(filepath.Join(dir, labelName))
			switch {
			case tt.wantErr != "":
				if !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s after a failed Thaw: error = %v", labelName, err)
				}
			case err != nil || string(label) != s.labelFile:
				t.Errorf("%s = %q, %v, want %q", labelName, label, err, s.labelFile)
			}
			spcmap, err := os.ReadFile(filepath.Join(dir, mapName))
			switch {
			case !tt.wantMap:
				if !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s without a map: error = %v", mapName, err)
				}
			case err != nil || string(spcmap) != tt.mapFile:
				t.Errorf("%s = %q, %v, want %q", mapName, spcmap, err, tt.mapFile)
			}
		})
	}
}

func Test_freezer_Freeze_canceled(t *testing.T) {
	dir := t.TempDir()
	s := newStub()
	f := newFreezer(pgxConfig(), dir, s, nil)
	ctx, cancel := context.WithCancel(context.Background())
	if err := f.Freeze(ctx); err != nil {
		t.Fatalf("freezer.Freeze() error = %v", err)
	}
	cancel()
	<-s.aborted
	err := f.Thaw(ctx)
	if err == nil || !errors.Is(err, context.Canceled) ||
		!strings.HasPrefix(err.Error(), "backup is not usable: ") {
		t.Fatalf("freezer.Thaw() error = %v, want not usable with context.Canceled", err)
	}
	want := []string{"version", "start mega-doub-test-1 fast", "abort", "close"}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
	if exists(t, dir, labelName) {
		t.Errorf("%s is written after the cancellation", labelName)
	}
}

func Test_freezer_Thaw_canceled(t *testing.T) {
	dir := t.TempDir()
	s := newStub()
	s.block = true
	f := newFreezer(pgxConfig(), dir, s, nil)
	if err := f.Freeze(context.Background()); err != nil {
		t.Fatalf("freezer.Freeze() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.Thaw(ctx) }()
	cancel()
	err := <-done
	if err == nil || !errors.Is(err, context.Canceled) ||
		!strings.HasPrefix(err.Error(), "backup is not usable: ") {
		t.Fatalf("freezer.Thaw() error = %v, want not usable with context.Canceled", err)
	}
	want := []string{"version", "start mega-doub-test-1 fast", "stop wait", "abort",
		"close"}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
	if exists(t, dir, labelName) {
		t.Errorf("%s is written after the cancellation", labelName)
	}
}

func Test_freezer_Thaw_publishesAtomically(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newStub()
	f := newFreezer(pgxConfig(), dir, s, nil)
	if err := f.Freeze(context.Background()); err != nil {
		t.Fatalf("freezer.Freeze() error = %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, labelName)); err != nil {
		t.Fatal(err)
	}
	if err := f.Thaw(context.Background()); err != nil {
		t.Fatalf("freezer.Thaw() error = %v", err)
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "outside" {
		t.Errorf("the file behind the link = %q, %v, want it unchanged", got, err)
	}
	info, err := os.Lstat(filepath.Join(dir, labelName))
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("%s mode = %v, %v, want a regular file", labelName, info, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, labelName))
	if err != nil || string(got) != s.labelFile {
		t.Errorf("%s = %q, %v, want %q", labelName, got, err, s.labelFile)
	}
}

func Test_freezer_Thaw_writeFails(t *testing.T) {
	dir := t.TempDir()
	s := newStub()
	s.mapFile = "16384 /srv/tbs\n"
	f := newFreezer(pgxConfig(), dir, s, nil)
	if err := f.Freeze(context.Background()); err != nil {
		t.Fatalf("freezer.Freeze() error = %v", err)
	}
	// A directory that is not empty in place of backup_label fails its writing after
	// tablespace_map is written, and it cannot be removed.
	blocker := filepath.Join(dir, labelName)
	if err := os.MkdirAll(filepath.Join(blocker, "keep"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := f.Thaw(context.Background())
	if err == nil || !strings.HasPrefix(err.Error(), "backup is not usable: ") {
		t.Fatalf("freezer.Thaw() error = %v, want not usable", err)
	}
	if exists(t, dir, mapName) {
		t.Errorf("%s is left after the failed %s", mapName, labelName)
	}
}

// watchCtx is a context whose AfterFunc method, which context.AfterFunc uses, keeps the
// registered function and counts the calls of the returned stop function. The package
// calls the method only for a context with a done channel that is not a standard
// cancelable one, so done is its own channel that is never closed.
type watchCtx struct {
	context.Context
	done       chan struct{}
	registered func()
	stops      int
}

func (c *watchCtx) Done() <-chan struct{} {
	return c.done
}

func (c *watchCtx) AfterFunc(f func()) func() bool {
	c.registered = f
	return func() bool {
		c.stops++
		return true
	}
}

func Test_freezer_Freeze_again(t *testing.T) {
	s := newStub()
	f := newFreezer(pgxConfig(), t.TempDir(), s, nil)
	first := &watchCtx{Context: context.Background(), done: make(chan struct{})}
	if err := f.Freeze(first); err != nil {
		t.Fatalf("first freezer.Freeze() error = %v", err)
	}
	if first.registered == nil || first.stops != 0 {
		t.Fatalf("after the first Freeze: registered = %t, stops = %d, want true, 0",
			first.registered != nil, first.stops)
	}
	if err := f.Freeze(context.Background()); err != nil {
		t.Fatalf("second freezer.Freeze() error = %v", err)
	}
	// The end of the first context must not abort the session of the second Freeze.
	if first.stops != 1 {
		t.Errorf("stops of the first context = %d, want 1", first.stops)
	}
	if got := s.Calls(); slices.Contains(got, "abort") {
		t.Errorf("calls after the second Freeze = %q, want no abort", got)
	}
	if err := f.Thaw(context.Background()); err != nil {
		t.Fatalf("freezer.Thaw() error = %v", err)
	}
	want := []string{"version", "start mega-doub-test-1 fast", "close", "version",
		"start mega-doub-test-1 fast", "stop wait", "close"}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

func Test_freezer_Thaw_writeCanceled(t *testing.T) {
	dir := t.TempDir()
	s := newStub()
	s.mapFile = "16384 /srv/tbs\n"
	f := newFreezer(pgxConfig(), dir, s, nil)
	if err := f.Freeze(context.Background()); err != nil {
		t.Fatalf("freezer.Freeze() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := f.Thaw(ctx)
	if err == nil || !errors.Is(err, context.Canceled) ||
		!strings.HasPrefix(err.Error(), "backup is not usable: ") {
		t.Fatalf("freezer.Thaw() error = %v, want not usable with context.Canceled", err)
	}
	for _, name := range []string{labelName, mapName} {
		if exists(t, dir, name) {
			t.Errorf("%s is written after the cancellation", name)
		}
	}
}

func Test_freezer_Thaw_withoutFreeze(t *testing.T) {
	f := newFreezer(pgxConfig(), t.TempDir(), newStub(), nil)
	if err := f.Thaw(context.Background()); err != nil {
		t.Errorf("freezer.Thaw() without Freeze = %v, want nil", err)
	}
}
