// cspell:ignore binlog ftwrl mysqlconn mysqlftwrl

// Package mysqlftwrl registers the freezer provider mysql-ftwrl. Freeze opens one
// session of MySQL or MariaDB with the client driver and takes FLUSH TABLES WITH READ
// LOCK in it; Thaw reads the coordinates of the binary log in the same session, runs
// UNLOCK TABLES, closes the session and writes binlog_status.yaml to the directory of
// the source. The server drops the lock when the session is closed or killed, so the
// provider has no freeze marker and no Recover. A connection that breaks without a close,
// such as on a loss of the host of the provider, keeps the lock until the server detects
// it or KILL ends the session.
package mysqlftwrl

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

// Provider is the name of the freezer provider.
const Provider = "mysql-ftwrl"

// The bounds and the default of lock_wait_timeout.
const (
	minLockWait     = time.Second
	maxLockWait     = time.Hour
	defaultLockWait = time.Minute
)

// Messages of Validate.
const (
	msgClient   = "client mysql is not supported yet"
	msgLockWait = "must be whole seconds from 1s to 1h"
)

// Config is the configuration of the provider: the connection fields of mysqlconn and
// lock_wait_timeout. Warnings of mysqlconn.Config apply as they are.
type Config struct {
	config.FreezerBase `yaml:",inline"`
	mysqlconn.Config   `yaml:",inline"`
	// LockWaitTimeout is lock_wait_timeout of the session, 60s without the key. The
	// server applies it to each stage of FLUSH TABLES WITH READ LOCK, so the whole wait
	// for the running statements, during which the server holds back the writes, can
	// last several times longer.
	LockWaitTimeout *config.Duration `yaml:"lock_wait_timeout,omitempty"`
}

// Validate checks the connection fields with mysqlconn, the client, of which only
// driver works so far, and lock_wait_timeout, which the server takes in whole seconds.
func (c Config) Validate() []config.Problem {
	problems := c.Config.Validate()
	if *c.Effective().Client == mysqlconn.ClientMysql {
		problems = append(problems, config.Problem{Path: "client", Message: msgClient})
	}
	if d := c.lockWait(); d < minLockWait || d > maxLockWait || d%time.Second != 0 {
		problems = append(problems,
			config.Problem{Path: "lock_wait_timeout", Message: msgLockWait})
	}
	return problems
}

// lockWait returns the effective lock_wait_timeout.
func (c Config) lockWait() time.Duration {
	if c.LockWaitTimeout == nil {
		return defaultLockWait
	}
	return time.Duration(*c.LockWaitTimeout)
}

// shown is the form of Config in config show.
type shown struct {
	config.FreezerBase `yaml:",inline"`
	mysqlconn.Config   `yaml:",inline"`
	LockWaitTimeout    config.Duration `yaml:"lock_wait_timeout"`
}

// MarshalYAML gives config show the effective values, so its output loads to the same
// provider.
func (c Config) MarshalYAML() (any, error) {
	return shown{FreezerBase: c.FreezerBase, Config: c.Effective(),
		LockWaitTimeout: config.Duration(c.lockWait())}, nil
}

// jscpd:ignore-start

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
	if err := node.Load(&c, opts...); err != nil {
		return nil, err
	}
	return c, nil
}

// jscpd:ignore-end

// build makes the freezer of a configuration that decode returned. It requires the
// configuration with the client driver, the directory of the result, the transport of
// the target and the resolver when the password is set. The driver dials through the
// transport of the target for any run_on, so the local transport and the label are not
// used.
func build(opts ...hook.FreezerOption) (hook.Freezer, error) {
	p := hook.NewFreezerParams(opts...)
	cfg, ok := p.Config.(Config)
	if !ok {
		return nil, fmt.Errorf("mysql-ftwrl: unexpected configuration type %T", p.Config)
	}
	switch {
	case *cfg.Effective().Client != mysqlconn.ClientDriver:
		return nil, errors.New("mysql-ftwrl: " + msgClient)
	case p.Dir == "":
		return nil, errors.New("mysql-ftwrl: the directory of the result is required")
	case p.Transport == nil:
		return nil, errors.New("mysql-ftwrl: the transport of the target is required")
	case cfg.Password != "" && p.Resolver == nil:
		return nil, errors.New("mysql-ftwrl: the resolver of secrets is required")
	}
	log := p.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	open := func(ctx context.Context) (session, error) {
		s, err := cfg.Session(ctx, mysqlconn.WithTransport(p.Transport),
			mysqlconn.WithSecrets(p.Resolver), mysqlconn.WithLogger(log))
		if err != nil {
			return nil, err
		}
		return s, nil
	}
	return &freezer{dir: p.Dir, lockWait: cfg.lockWait(), open: open}, nil
}
