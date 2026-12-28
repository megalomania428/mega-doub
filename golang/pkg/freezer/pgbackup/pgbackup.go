// cspell:ignore labelfile pgbackup pgconn pgx spcmapfile sslmode

// Package pgbackup registers the freezer provider pg-backup. Freeze opens a session of
// PostgreSQL and starts a backup in it with pg_backup_start, Thaw stops the backup with
// pg_backup_stop in the same session and writes backup_label and tablespace_map to the
// directory of the source. The server aborts the backup when the session ends before
// Thaw, so the session lives for the whole window of the freeze.
package pgbackup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// Provider is the name of the freezer provider.
const Provider = "pg-backup"

// The values of checkpoint: fast asks pg_backup_start for an immediate checkpoint,
// spread waits for the next one.
const (
	checkpointFast   = "fast"
	checkpointSpread = "spread"
)

// The names of the result files in the directory of the source.
const (
	labelName = "backup_label"
	mapName   = "tablespace_map"
)

// tlsSSLModes are the values of sslmode that require TLS.
var tlsSSLModes = []string{"require", "verify-ca", "verify-full"}

// libpqSSLModes are the values of sslmode that libpq accepts.
var libpqSSLModes = []string{"disable", "allow", "prefer", "require", "verify-ca",
	"verify-full"}

// transactionTimeoutVersion is the first server_version_num with transaction_timeout:
// PostgreSQL 17.
const transactionTimeoutVersion = 170000

// Config is the configuration of the provider: the connection fields of pgconn,
// wait_for_archive and checkpoint.
type Config struct {
	config.FreezerBase `yaml:",inline"`
	pgconn.Config      `yaml:",inline"`
	// WaitForArchive is the argument of pg_backup_stop; true without the key.
	WaitForArchive *bool `yaml:"wait_for_archive,omitempty"`
	// Checkpoint is fast or spread; fast without the key.
	Checkpoint *string `yaml:"checkpoint,omitempty"`
}

// Validate checks the connection fields with pgconn and checkpoint. It also rejects an
// sslmode that requires TLS with psql, run_on: local and a TCP host: psql then reaches
// the tunnel through a unix socket, where libpq ignores sslmode, so the leg from the
// target to the server would go without TLS or without the check of its certificate.
// Only the key is checked here; openPsql checks the sslmode from the service and the
// environment of mega-doub when the freezer opens its session.
func (c Config) Validate() []config.Problem {
	problems := c.Config.Validate()
	e := c.Effective()
	if *e.Client == pgconn.ClientPsql && *e.RunOn == pgconn.RunOnLocal &&
		!strings.HasPrefix(*e.Host, "/") && c.SSLMode != nil &&
		slices.Contains(tlsSSLModes, *c.SSLMode) {
		problems = append(problems, config.Problem{Path: "sslmode",
			Message: "TLS is not applied by psql with run_on: local and a TCP host, " +
				"use client: pgx or run_on: target"})
	}
	if c.Checkpoint != nil && *c.Checkpoint != checkpointFast &&
		*c.Checkpoint != checkpointSpread {
		problems = append(problems, config.Problem{Path: "checkpoint",
			Message: "must be one of " + checkpointFast + ", " + checkpointSpread})
	}
	return problems
}

// HoldsControl tells that the freezer holds a service session of an ssh target from
// Freeze to Thaw: only psql on the target takes one.
func (c Config) HoldsControl() bool {
	e := c.Effective()
	return *e.Client == pgconn.ClientPsql && *e.RunOn == pgconn.RunOnTarget
}

// waitForArchive returns the effective wait_for_archive.
func (c Config) waitForArchive() bool {
	return c.WaitForArchive == nil || *c.WaitForArchive
}

// checkpoint returns the effective checkpoint.
func (c Config) checkpoint() string {
	if c.Checkpoint == nil {
		return checkpointFast
	}
	return *c.Checkpoint
}

// shown is the form of Config in config show.
type shown struct {
	config.FreezerBase `yaml:",inline"`
	pgconn.Config      `yaml:",inline"`
	WaitForArchive     bool   `yaml:"wait_for_archive"`
	Checkpoint         string `yaml:"checkpoint"`
}

// MarshalYAML gives config show the effective values, so its output loads to the same
// provider.
func (c Config) MarshalYAML() (any, error) {
	return shown{FreezerBase: c.FreezerBase, Config: c.Effective(),
		WaitForArchive: c.waitForArchive(), Checkpoint: c.checkpoint()}, nil
}

var once sync.Once

// Register registers the provider in the configuration and in the freezer registry;
// the calls after the first one do nothing, both registries panic on a repeated name.
func Register() {
	once.Do(func() {
		config.RegisterFreezer(Provider, decode)
		hook.Register(Provider, build)
	})
}

// decode builds the configuration from its node with the options of the loader.
func decode(node *yaml.Node, opts ...yaml.Option) (config.FreezerConfig, error) {
	var c Config
	err := node.Load(&c, opts...)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// build makes the freezer of a configuration that decode returned. It requires the
// configuration, the directory of the result, the transport of the target and the
// label, the resolver when the password is set, and the local transport for psql with
// run_on: local. pgx dials through the transport of the target for any run_on, so it
// does not use the local transport. The client psql writes its stderr to the logger.
func build(opts ...hook.FreezerOption) (hook.Freezer, error) {
	p := hook.NewFreezerParams(opts...)
	cfg, ok := p.Config.(Config)
	if !ok {
		return nil, fmt.Errorf("pg-backup: unexpected configuration type %T", p.Config)
	}
	e := cfg.Effective()
	switch {
	case p.Dir == "":
		return nil, errors.New("pg-backup: the directory of the result is required")
	case p.Transport == nil:
		return nil, errors.New("pg-backup: the transport of the target is required")
	case p.Label == "":
		return nil, errors.New("pg-backup: the label is required")
	case cfg.Password != "" && p.Resolver == nil:
		return nil, errors.New("pg-backup: the resolver of secrets is required")
	case *e.Client == pgconn.ClientPsql && *e.RunOn == pgconn.RunOnLocal &&
		p.LocalTransport == nil:
		return nil, errors.New(
			"pg-backup: the local transport is required for run_on: local")
	}
	open := pgxOpener(cfg.Config, p.Transport, p.Resolver)
	if *e.Client == pgconn.ClientPsql {
		open = psqlOpener(cfg.Config, p.Transport, p.LocalTransport, p.Resolver,
			p.Logger)
	}
	return &freezer{cfg: cfg, dir: p.Dir, label: p.Label, open: open}, nil
}

// freezer is the provider of a configuration. The mutex is held for a whole call, so a
// concurrent Thaw waits for the first one and returns its result.
type freezer struct {
	cfg   Config
	dir   string
	label string
	// open opens the session; the tests replace it.
	open opener

	mu sync.Mutex
	// frozen is set by a successful Freeze, which leaves the session in sess.
	frozen bool
	sess   session
	// watched is the context of the successful Freeze; unwatch stops the closing of
	// the session at its end.
	watched context.Context
	unwatch func() bool
	// thawed is set by the first Thaw after a successful Freeze, thawErr is its result.
	thawed  bool
	thawErr error
}

// Name implements hook.Freezer.
func (f *freezer) Name() string {
	return Provider
}

// Freeze closes the session of a previous Freeze without Thaw, removes the result files,
// opens the session, checks the version of the server and starts the backup. On an
// error it closes the session. After the start, the end of ctx closes the session and
// the server aborts the backup.
func (f *freezer) Freeze(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sess != nil {
		f.unwatch()
		_ = f.sess.close()
	}
	f.frozen, f.sess, f.watched, f.unwatch = false, nil, nil, nil
	f.thawed, f.thawErr = false, nil
	if err := removeResult(f.dir); err != nil {
		return err
	}
	s, err := f.open(ctx)
	if err != nil {
		return err
	}
	if err := f.start(ctx, s); err != nil {
		_ = s.close()
		return err
	}
	f.frozen, f.sess, f.watched = true, s, ctx
	f.unwatch = context.AfterFunc(ctx, s.abort)
	return nil
}

// start checks the version, turns off transaction_timeout on a server that has it and
// starts the backup.
func (f *freezer) start(ctx context.Context, s session) error {
	num, err := s.version(ctx)
	if err != nil {
		return fmt.Errorf("query server version: %w", err)
	}
	if num < pgconn.MinVersion {
		return fmt.Errorf(
			"postgres server version %d is not supported: 15 or newer is required", num)
	}
	if num >= transactionTimeoutVersion {
		if err := s.noTransactionTimeout(ctx); err != nil {
			return fmt.Errorf("turn off transaction_timeout: %w", err)
		}
	}
	if err := s.start(ctx, f.label, f.cfg.checkpoint() == checkpointFast); err != nil {
		return fmt.Errorf("start backup: %w", err)
	}
	return nil
}

// Thaw stops the backup in the session of Freeze, closes the session and writes the
// result files. It does nothing after a failed Freeze or without a Freeze, and a
// repeated Thaw returns the result of the first one.
func (f *freezer) Thaw(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.frozen {
		return nil
	}
	if f.thawed {
		return f.thawErr
	}
	f.thawed = true
	f.thawErr = f.stop(ctx)
	return f.thawErr
}

// stop closes the session right after pg_backup_stop, before the result files are
// written, and in any other case. Every error means that the copy is not usable and
// leaves no result files. An error of close after a successful stop does not matter:
// the server has already finished the backup.
func (f *freezer) stop(ctx context.Context) error {
	s := f.sess
	f.sess = nil
	if !f.unwatch() {
		_ = s.close()
		return notUsable(fmt.Errorf("the session was closed: %w", f.watched.Err()))
	}
	labelFile, mapFile, err := s.stop(ctx, f.cfg.waitForArchive())
	if err != nil {
		// pgx cancels a query in the background and Close may return before the
		// socket is closed, so the connection is closed here to not outlive Thaw.
		s.abort()
		_ = s.close()
		return notUsable(fmt.Errorf("stop backup: %w", err))
	}
	_ = s.close()
	if err := writeResult(ctx, f.dir, labelFile, mapFile); err != nil {
		return notUsable(err)
	}
	return nil
}

// notUsable marks an error of Thaw after which the copy has no result files.
func notUsable(err error) error {
	return fmt.Errorf("backup is not usable: %w", err)
}

// removeResult removes both result files from dir and joins the errors; a missing file
// is not an error.
func removeResult(dir string) error {
	var errs []error
	for _, name := range []string{labelName, mapName} {
		err := os.Remove(filepath.Join(dir, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// writeResult writes a non-empty tablespace_map and then backup_label, each one
// atomically. backup_label marks a usable copy, so an error of either file removes
// both of them.
func writeResult(ctx context.Context, dir, labelFile, mapFile string) error {
	var err error
	if mapFile != "" {
		err = writeFile(ctx, filepath.Join(dir, mapName), mapFile)
	}
	if err == nil {
		err = writeFile(ctx, filepath.Join(dir, labelName), labelFile)
	}
	if err != nil {
		return errors.Join(err, removeResult(dir))
	}
	return nil
}

// writeFile writes text to path through a part file of pkg/dump.
func writeFile(ctx context.Context, path, text string) error {
	name := filepath.Base(path)
	w, err := dump.Create(path, dump.WithKind(source.KindStream))
	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	if _, err := io.WriteString(w, text); err != nil {
		_ = w.Abort()
		return fmt.Errorf("write %s: %w", name, err)
	}
	if _, err := w.Commit(ctx); err != nil {
		_ = w.Abort()
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}
