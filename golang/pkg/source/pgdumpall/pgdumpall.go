// cspell:ignore dumpall pgconn pgdumpall pgsource

// Package pgdumpall is the source type pg_dumpall: it dumps the whole PostgreSQL cluster
// with the pg_dumpall program, on the side of the data or on the host of mega-doub
// through a tunnel, into the file cluster.sql of the source.
package pgdumpall

import (
	"slices"
	"sync"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source/pgsource"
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
	pgsource.Base `yaml:",inline"`
	Args          []string `yaml:"args"`
}

// MarshalYAML gives config show the effective args of newSource and the effective
// connection fields, so its output loads to the same source.
func (c Config) MarshalYAML() (any, error) {
	return shown{Base: pgsource.Show(c.SourceBase, c.Config), Args: newSource(c).args}, nil
}

var once sync.Once

// Register registers the source type pg_dumpall in the configuration and in the source
// registry; the calls after the first one do nothing, both registries panic on a
// repeated type.
func Register() {
	pgsource.Register(&once, Type, newSource)
}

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
