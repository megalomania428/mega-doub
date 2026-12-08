// cspell:ignore basebackup pgbasebackup pgconn

// Package pgbasebackup is the source type pg_basebackup: it takes a physical copy of a
// PostgreSQL cluster. With run_on: target pg_basebackup of the side of the data writes a
// tar stream into the file base.tar of the source or unpacked into its directory base;
// with run_on: local pg_basebackup of the host of mega-doub writes its archives through
// a tunnel into the directory basebackup of the source.
package pgbasebackup

import (
	"fmt"
	"slices"
	"sync"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// Type is the name of the source type.
const Type = "pg_basebackup"

// Values of wal_method and checkpoint.
const (
	walFetch         = "fetch"
	walNone          = "none"
	walStream        = "stream"
	checkpointFast   = "fast"
	checkpointSpread = "spread"
)

// Config is the configuration of a pg_basebackup source. A nil pointer or list means
// that the key is absent or null, and the default applies.
type Config struct {
	config.SourceBase `yaml:",inline"`
	pgconn.Config     `yaml:",inline"`
	// WalMethod is the value of -X: stream by default with run_on: local, else fetch.
	WalMethod *string `yaml:"wal_method,omitempty"`
	// Checkpoint is the value of -c: fast by default or spread.
	Checkpoint *string `yaml:"checkpoint,omitempty"`
	// Unpack writes the unpacked data directory base, false by default.
	Unpack *bool `yaml:"unpack,omitempty"`
	// Args are more options of pg_basebackup, none by default.
	Args []string `yaml:"args,omitempty"`
}

// shown is the form of Config in config show. args has no omitempty, so the key is
// always shown.
type shown struct {
	config.SourceBase `yaml:",inline"`
	pgconn.Config     `yaml:",inline"`
	WalMethod         string   `yaml:"wal_method"`
	Checkpoint        string   `yaml:"checkpoint"`
	Unpack            bool     `yaml:"unpack"`
	Args              []string `yaml:"args"`
}

// MarshalYAML gives config show the effective values of newSource and of the connection
// fields, so its output loads to the same source.
func (c Config) MarshalYAML() (any, error) {
	s := newSource(c)
	return shown{SourceBase: c.SourceBase, Config: c.Effective(), WalMethod: s.walMethod,
		Checkpoint: s.checkpoint, Unpack: s.unpack, Args: s.args}, nil
}

// jscpd:ignore-start

var once sync.Once

// Register registers the source type in the configuration and in the source registry;
// the calls after the first one do nothing, both registries panic on a repeated type.
func Register() {
	once.Do(func() {
		config.Register(Type, decode)
		source.Register(Type, build)
	})
}

// decode builds the configuration from its node with the options of the loader.
func decode(node *yaml.Node, opts ...yaml.Option) (config.SourceConfig, error) {
	var c Config
	if err := node.Load(&c, opts...); err != nil {
		return nil, err
	}
	return c, nil
}

// build makes the source of a configuration that decode returned.
func build(cfg config.SourceConfig) (source.Source, error) {
	c, ok := cfg.(Config)
	if !ok {
		return nil, fmt.Errorf("pg_basebackup: unexpected configuration type %T", cfg)
	}
	return newSource(c), nil
}

// jscpd:ignore-end

// Source takes a physical copy of the cluster of its connection fields.
type Source struct {
	id         string
	conn       pgconn.Config
	walMethod  string
	checkpoint string
	unpack     bool
	args       []string
}

// newSource applies the defaults to the configuration c.
func newSource(c Config) *Source {
	s := &Source{
		id:         c.ID,
		conn:       c.Config,
		walMethod:  walFetch,
		checkpoint: checkpointFast,
		args:       []string{},
	}
	if *c.Config.Effective().RunOn == pgconn.RunOnLocal {
		s.walMethod = walStream
	}
	if c.WalMethod != nil {
		s.walMethod = *c.WalMethod
	}
	if c.Checkpoint != nil {
		s.checkpoint = *c.Checkpoint
	}
	if c.Unpack != nil {
		s.unpack = *c.Unpack
	}
	if c.Args != nil {
		s.args = slices.Clone(c.Args)
	}
	return s
}

// ID returns the identifier of the source.
func (s *Source) ID() string {
	return s.id
}
