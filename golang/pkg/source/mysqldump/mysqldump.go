// cspell:ignore dbsource mariadb mysqlconn mysqldump

// Package mysqldump is the source types mysqldump and mariadb-dump: the program of the
// type dumps each selected database of a MySQL or MariaDB server into its own SQL file,
// and the accounts go into _globals.sql.
package mysqldump

import (
	"slices"
	"sync"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/source/dbsource"
)

// Names of the source types, which are also the names of their programs: mysqldump
// serves MySQL, mariadb-dump serves MariaDB.
const (
	TypeMySQL   = "mysqldump"
	TypeMariaDB = "mariadb-dump"
)

// Keys of the fields of the configuration that the problems and the skipped databases
// name.
const (
	keyInclude = "databases_include"
	keyExclude = "databases_exclude"
)

// Config is the configuration of a mysqldump or a mariadb-dump source; the type of the
// base tells which one. A nil pointer or list means that the key is absent or null, and
// the default applies.
type Config struct {
	config.SourceBase `yaml:",inline"`
	mysqlconn.Config  `yaml:",inline"`
	// DatabasesInclude are the regular expressions of the databases to dump, all
	// databases by default; an expression matches the whole name.
	DatabasesInclude []string `yaml:"databases_include,omitempty"`
	// DatabasesExclude are the regular expressions of the databases to skip, none by
	// default; an expression matches the whole name.
	DatabasesExclude []string `yaml:"databases_exclude,omitempty"`
	// Parallel is the number of the databases dumped at once, 1 by default.
	Parallel *int `yaml:"parallel,omitempty"`
	// Globals dumps the accounts, their grants and their default roles into
	// _globals.sql, true by default.
	Globals *bool `yaml:"globals,omitempty"`
	// Args are more options of the program, none by default.
	Args []string `yaml:"args,omitempty"`
}

// shown is the form of Config in config show. globals and args have no omitempty, so
// their keys are always shown.
type shown struct {
	dbsource.Base[mysqlconn.Config] `yaml:",inline"`
	DatabasesInclude                []string `yaml:"databases_include,omitempty"`
	DatabasesExclude                []string `yaml:"databases_exclude,omitempty"`
	Parallel                        int      `yaml:"parallel"`
	Globals                         bool     `yaml:"globals"`
	Args                            []string `yaml:"args"`
}

// MarshalYAML gives config show the effective values of the selection, parallel, globals
// and args of newSource and of the connection fields, so its output loads to the same
// source.
func (c Config) MarshalYAML() (any, error) {
	s := newSource(c)
	return shown{Base: dbsource.Show(c.SourceBase, c.Config),
		DatabasesInclude: s.include, DatabasesExclude: s.exclude, Parallel: s.parallel,
		Globals: s.globals, Args: s.args}, nil
}

var onceMySQL, onceMariaDB sync.Once

// Register registers the source types mysqldump and mariadb-dump in the configuration
// and in the source registry; the calls after the first one do nothing, both registries
// panic on a repeated type.
func Register() {
	dbsource.Register(&onceMySQL, TypeMySQL, newSource)
	dbsource.Register(&onceMariaDB, TypeMariaDB, newSource)
}

// Source dumps the databases of the server of its connection fields.
type Source struct {
	id       string
	program  string
	family   mysqlconn.Family
	conn     mysqlconn.Config
	include  []string
	exclude  []string
	parallel int
	globals  bool
	args     []string
}

// newSource applies the defaults to the configuration c. The type mariadb-dump gives the
// program mariadb-dump of the family MariaDB; any other type, mysqldump included, gives
// the program mysqldump of the family MySQL.
func newSource(c Config) *Source {
	s := &Source{
		id:       c.ID,
		program:  TypeMySQL,
		family:   mysqlconn.FamilyMySQL,
		conn:     c.Config,
		include:  slices.Clone(c.DatabasesInclude),
		exclude:  slices.Clone(c.DatabasesExclude),
		parallel: 1,
		globals:  c.Globals == nil || *c.Globals,
		args:     []string{},
	}
	if c.Type == TypeMariaDB {
		s.program, s.family = TypeMariaDB, mysqlconn.FamilyMariaDB
	}
	if c.Parallel != nil {
		s.parallel = *c.Parallel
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
