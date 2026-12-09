// cspell:ignore dumpall pgconn pgdump pgsource tablespaces

// Package pgdump is the source type pg_dump: it dumps every selected database of a
// PostgreSQL cluster with the pg_dump program, on the side of the data or on the host of
// mega-doub through a tunnel, in the format plain, custom or tar, into one file per
// database in the directory of the source or, with unpack, into one directory per
// database. With globals it also dumps the roles and the tablespaces of the cluster with
// pg_dumpall into the file _globals.sql of the source.
package pgdump

import (
	"slices"
	"sync"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source/pgsource"
)

// Type is the name of the source type.
const Type = "pg_dump"

// Values of format.
const (
	formatPlain  = "plain"
	formatCustom = "custom"
	formatTar    = "tar"
)

// Keys of the fields of the configuration that the problems and the skipped databases
// name.
const (
	keyInclude = "databases_include"
	keyExclude = "databases_exclude"
)

// Config is the configuration of a pg_dump source. A nil pointer or list means that the
// key is absent or null, and the default applies.
type Config struct {
	config.SourceBase `yaml:",inline"`
	pgconn.Config     `yaml:",inline"`
	// DatabasesInclude are the regular expressions of the databases to dump, all
	// databases by default; an expression matches the whole name.
	DatabasesInclude []string `yaml:"databases_include,omitempty"`
	// DatabasesExclude are the regular expressions of the databases to skip, none by
	// default; an expression matches the whole name.
	DatabasesExclude []string `yaml:"databases_exclude,omitempty"`
	// Parallel is the number of the databases dumped at once, 1 by default.
	Parallel *int `yaml:"parallel,omitempty"`
	// Format is the format of pg_dump: custom by default, plain or tar.
	Format *string `yaml:"format,omitempty"`
	// Unpack unpacks the dump of the format tar into the directory <name>.dir, false by
	// default; it is allowed only with the format tar.
	Unpack *bool `yaml:"unpack,omitempty"`
	// Globals dumps the roles and the tablespaces of the cluster into _globals.sql with
	// pg_dumpall --globals-only, true by default.
	Globals *bool `yaml:"globals,omitempty"`
	// Args are more options of pg_dump, none by default; pg_dumpall does not get them.
	Args []string `yaml:"args,omitempty"`
}

// shown is the form of Config in config show. args has no omitempty, so the key is
// always shown.
type shown struct {
	pgsource.Base    `yaml:",inline"`
	DatabasesInclude []string `yaml:"databases_include,omitempty"`
	DatabasesExclude []string `yaml:"databases_exclude,omitempty"`
	Parallel         int      `yaml:"parallel"`
	Format           string   `yaml:"format"`
	Unpack           bool     `yaml:"unpack"`
	Globals          bool     `yaml:"globals"`
	Args             []string `yaml:"args"`
}

// MarshalYAML gives config show the effective values of the selection, the format and
// globals of newSource and of the connection fields, so its output loads to the same
// source.
func (c Config) MarshalYAML() (any, error) {
	s := newSource(c)
	return shown{DatabasesInclude: s.include, DatabasesExclude: s.exclude,
		Parallel: s.parallel, Format: s.format, Unpack: s.unpack, Globals: s.globals,
		Args: s.args, Base: pgsource.Show(c.SourceBase, c.Config)}, nil
}

var once sync.Once

// Register registers the source type pg_dump in the configuration and in the source
// registry; the calls after the first one do nothing, both registries panic on a
// repeated type.
func Register() {
	pgsource.Register(&once, Type, newSource)
}

// Source dumps the databases of the cluster of its connection fields.
type Source struct {
	id       string
	conn     pgconn.Config
	include  []string
	exclude  []string
	parallel int
	format   string
	unpack   bool
	globals  bool
	args     []string
}

// newSource applies the defaults to the configuration c.
func newSource(c Config) *Source {
	s := &Source{
		id:       c.ID,
		conn:     c.Config,
		include:  slices.Clone(c.DatabasesInclude),
		exclude:  slices.Clone(c.DatabasesExclude),
		parallel: 1,
		format:   formatCustom,
		globals:  true,
		args:     []string{},
	}
	if c.Parallel != nil {
		s.parallel = *c.Parallel
	}
	if c.Format != nil {
		s.format = *c.Format
	}
	if c.Unpack != nil {
		s.unpack = *c.Unpack
	}
	if c.Globals != nil {
		s.globals = *c.Globals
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
