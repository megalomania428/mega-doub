// cspell:ignore binlog ftwrl mysqlconn mysqlftwrl

// Package mysqlftwrl registers the freezer provider mysql-ftwrl. Freeze opens one
// session of MySQL or MariaDB, with the client driver or in the program mysql or mariadb
// of flavor at the place of run_on, and takes FLUSH TABLES WITH READ LOCK in it; Thaw
// reads the coordinates of the binary log in the same session, runs UNLOCK TABLES,
// closes the session and writes binlog_status.yaml to the directory of the source. The
// server drops the lock when the session is closed or killed, so the provider has no
// freeze marker and no Recover. A connection that breaks without a close, such as on a
// loss of the host of the provider, keeps the lock until the server detects it or KILL
// ends the session.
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
	msgFlavor         = "must be one of mysql, mariadb"
	msgFlavorRequired = "is required with client mysql"
	msgLockWait       = "must be whole seconds from 1s to 1h"
)

// Config is the configuration of the provider: the connection fields of mysqlconn,
// flavor and lock_wait_timeout. Warnings of mysqlconn.Config apply as they are.
type Config struct {
	config.FreezerBase `yaml:",inline"`
	mysqlconn.Config   `yaml:",inline"`
	// Flavor is the family of the server, mysql or mariadb, as the field flavor of the
	// record mysql server. The client mysql needs it to run mysql or mariadb; with the
	// client driver it is optional, and a server of another family fails Freeze.
	Flavor *mysqlconn.Family `yaml:"flavor,omitempty"`
	// LockWaitTimeout is lock_wait_timeout of the session, 60s without the key. The
	// server applies it to each stage of FLUSH TABLES WITH READ LOCK, so the whole wait
	// for the running statements, during which the server holds back the writes, can
	// last several times longer.
	LockWaitTimeout *config.Duration `yaml:"lock_wait_timeout,omitempty"`
}

// Validate checks the connection fields with mysqlconn, flavor, which the client mysql
// requires, and lock_wait_timeout, which the server takes in whole seconds.
func (c Config) Validate() []config.Problem {
	problems := c.Config.Validate()
	switch {
	case c.Flavor != nil && *c.Flavor != mysqlconn.FamilyMySQL &&
		*c.Flavor != mysqlconn.FamilyMariaDB:
		problems = append(problems, config.Problem{Path: "flavor", Message: msgFlavor})
	case c.Flavor == nil && *c.Effective().Client == mysqlconn.ClientMysql:
		problems = append(problems,
			config.Problem{Path: "flavor", Message: msgFlavorRequired})
	}
	if d := c.lockWait(); d < minLockWait || d > maxLockWait || d%time.Second != 0 {
		problems = append(problems,
			config.Problem{Path: "lock_wait_timeout", Message: msgLockWait})
	}
	return problems
}

// HoldsControl tells that the freezer holds a service session of an ssh target from
// Freeze to Thaw: only the program mysql or mariadb on the target takes one.
func (c Config) HoldsControl() bool {
	e := c.Effective()
	return *e.Client == mysqlconn.ClientMysql && *e.RunOn == mysqlconn.RunOnTarget
}

// family returns flavor, "" without the key.
func (c Config) family() mysqlconn.Family {
	if c.Flavor == nil {
		return ""
	}
	return *c.Flavor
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
	Flavor             *mysqlconn.Family `yaml:"flavor,omitempty"`
	LockWaitTimeout    config.Duration   `yaml:"lock_wait_timeout"`
}

// MarshalYAML gives config show the effective values, so its output loads to the same
// provider.
func (c Config) MarshalYAML() (any, error) {
	return shown{FreezerBase: c.FreezerBase, Config: c.Effective(), Flavor: c.Flavor,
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
// directory of the result, the transport of the target and the resolver when the
// password is set. The client is driver or mysql. The driver dials through the
// transport of the target for any run_on and checks the family of flavor when it is set.
// The client mysql requires flavor and with run_on: local the local transport, on which
// the program runs through the tunnel. The label is not used.
func build(opts ...hook.FreezerOption) (hook.Freezer, error) {
	p := hook.NewFreezerParams(opts...)
	cfg, ok := p.Config.(Config)
	if !ok {
		return nil, fmt.Errorf("mysql-ftwrl: unexpected configuration type %T", p.Config)
	}
	e := cfg.Effective()
	program := *e.Client == mysqlconn.ClientMysql
	switch {
	case p.Dir == "":
		return nil, errors.New("mysql-ftwrl: the directory of the result is required")
	case p.Transport == nil:
		return nil, errors.New("mysql-ftwrl: the transport of the target is required")
	case cfg.Password != "" && p.Resolver == nil:
		return nil, errors.New("mysql-ftwrl: the resolver of secrets is required")
	case !program && *e.Client != mysqlconn.ClientDriver:
		return nil, fmt.Errorf("mysql-ftwrl: client %q is not supported", *e.Client)
	case program && cfg.Flavor == nil:
		return nil, errors.New("mysql-ftwrl: flavor " + msgFlavorRequired)
	case program && *e.RunOn == mysqlconn.RunOnLocal && p.LocalTransport == nil:
		return nil, errors.New("mysql-ftwrl: the local transport is required for " +
			"run_on: local")
	}
	log := p.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	connOpts := []mysqlconn.Option{mysqlconn.WithTransport(p.Transport),
		mysqlconn.WithSecrets(p.Resolver), mysqlconn.WithLogger(log),
		mysqlconn.WithFamily(cfg.family())}
	var open opener
	if program {
		connOpts = append(connOpts, mysqlconn.WithLocalTransport(p.LocalTransport))
		open = func(ctx context.Context) (session, error) {
			s, err := cfg.ProgramSession(ctx, connOpts...)
			if err != nil {
				return nil, err
			}
			return s, nil
		}
	} else {
		open = func(ctx context.Context) (session, error) {
			s, err := cfg.Session(ctx, connOpts...)
			if err != nil {
				return nil, err
			}
			return s, nil
		}
	}
	return &freezer{dir: p.Dir, lockWait: cfg.lockWait(), open: open}, nil
}
