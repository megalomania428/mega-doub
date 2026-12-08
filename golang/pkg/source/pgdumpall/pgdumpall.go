// cspell:ignore dumpall pgconn pgdumpall

// Package pgdumpall is the source type pg_dumpall: it dumps the whole PostgreSQL cluster
// with the pg_dumpall program, on the side of the data or on the host of mega-doub
// through a tunnel, into the file cluster.sql of the source.
package pgdumpall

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
const Type = "pg_dumpall"

// Config is the configuration of a pg_dumpall source. A nil pointer or list means that
// the key is absent or null, and the default applies.
type Config struct {
	config.SourceBase `yaml:",inline"`
	pgconn.Config     `yaml:",inline"`
	// Args are more options of pg_dumpall, none by default.
	Args []string `yaml:"args,omitempty"`
}

// shown is the form of Config in config show. args has no omitempty, so the key is
// always shown.
type shown struct {
	config.SourceBase `yaml:",inline"`
	pgconn.Config     `yaml:",inline"`
	Args              []string `yaml:"args"`
}

// MarshalYAML gives config show the effective values of newSource and of the connection
// fields, so its output loads to the same source.
func (c Config) MarshalYAML() (any, error) {
	s := newSource(c)
	return shown{SourceBase: c.SourceBase, Config: c.Effective(), Args: s.args}, nil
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
		return nil, fmt.Errorf("pg_dumpall: unexpected configuration type %T", cfg)
	}
	return newSource(c), nil
}

// jscpd:ignore-end

// Source dumps the cluster of its connection fields.
type Source struct {
	id   string
	conn pgconn.Config
	args []string
}

// newSource applies the defaults to the configuration c.
func newSource(c Config) *Source {
	s := &Source{id: c.ID, conn: c.Config, args: []string{}}
	if c.Args != nil {
		s.args = slices.Clone(c.Args)
	}
	return s
}

// ID returns the identifier of the source.
func (s *Source) ID() string {
	return s.id
}
