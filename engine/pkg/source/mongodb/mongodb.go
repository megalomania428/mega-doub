// cspell:ignore mongoconn mongodump mongoexport oplog

// Package mongodb is the source type mongodb: the mongodump library in the process
// dumps the selected databases each into its directory or all into dump.archive; oplog
// true dumps the whole deployment. With format json the mongoexport library exports the
// collections of each database into its directory.
package mongodb

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// Type is the name of the source type.
const Type = "mongodb"

// Values of format.
const (
	formatBSON = "bson"
	formatJSON = "json"
)

// Defaults of the fields.
const (
	defaultParallelCollections = 4
	defaultTimeout             = 4 * time.Hour
)

// Keys of the fields of the configuration that the problems and the skipped items name.
const (
	keyDatabasesInclude   = "databases_include"
	keyDatabasesExclude   = "databases_exclude"
	keyCollectionsInclude = "collections_include"
	keyCollectionsExclude = "collections_exclude"
)

// defaultDatabasesExclude are the databases that the source skips without
// databases_exclude, unless oplog is true: admin with the users and roles is dumped.
var defaultDatabasesExclude = []string{"local", "config"}

// Config is the configuration of a mongodb source. A nil pointer or list means that the
// key is absent or null, and the default applies; an empty list is kept as a value.
type Config struct {
	config.SourceBase `yaml:",inline"`
	mongoconn.Config  `yaml:",inline"`
	// DatabasesInclude are the regular expressions of the databases to dump, all
	// databases by default; an expression matches the whole name.
	DatabasesInclude []string `yaml:"databases_include,omitempty"`
	// DatabasesExclude are the regular expressions of the databases to skip, local and
	// config by default, none with oplog true; an expression matches the whole name.
	DatabasesExclude []string `yaml:"databases_exclude,omitempty"`
	// CollectionsInclude are the regular expressions of the collections to dump in every
	// selected database, all collections by default; an expression matches the whole
	// name of the collection without the database.
	CollectionsInclude []string `yaml:"collections_include,omitempty"`
	// CollectionsExclude are the regular expressions of the collections to skip, none by
	// default.
	CollectionsExclude []string `yaml:"collections_exclude,omitempty"`
	// Format is the format of the dump, bson by default; json exports every selected
	// collection with mongoexport into <database>/<collection>.json, both names encoded
	// by dump.FileName, without archive and oplog.
	Format *string `yaml:"format,omitempty"`
	// Archive dumps into the one archive file dump.archive, false by default.
	Archive *bool `yaml:"archive,omitempty"`
	// Oplog dumps the whole server with its oplog, false by default; it allows no
	// selection.
	Oplog *bool `yaml:"oplog,omitempty"`
	// ParallelCollections is the number of the collections of a database dumped at
	// once, 4 by default; archive true dumps one at a time and format json exports them
	// one by one.
	ParallelCollections *int `yaml:"parallel_collections,omitempty"`
	// Timeout limits the whole run of the source, 4h by default.
	Timeout *config.Duration `yaml:"timeout,omitempty"`
}

// shown is the form of Config in config show: the effective values, empty lists
// included, so its output loads to the same source.
type shown struct {
	config.SourceBase   `yaml:",inline"`
	mongoconn.Config    `yaml:",inline"`
	DatabasesInclude    []string        `yaml:"databases_include"`
	DatabasesExclude    []string        `yaml:"databases_exclude"`
	CollectionsInclude  []string        `yaml:"collections_include"`
	CollectionsExclude  []string        `yaml:"collections_exclude"`
	Format              string          `yaml:"format"`
	Archive             bool            `yaml:"archive"`
	Oplog               bool            `yaml:"oplog"`
	ParallelCollections int             `yaml:"parallel_collections"`
	Timeout             config.Duration `yaml:"timeout"`
}

// MarshalYAML gives config show the effective values of the fields and of the
// connection fields; the secrets stay references.
func (c Config) MarshalYAML() (any, error) {
	return effective(c), nil
}

// effective returns the configuration c with the defaults applied.
func effective(c Config) shown {
	s := shown{
		SourceBase:          c.SourceBase,
		Config:              c.Effective(),
		DatabasesInclude:    cloneOr(c.DatabasesInclude, []string{}),
		DatabasesExclude:    cloneOr(c.DatabasesExclude, defaultDatabasesExclude),
		CollectionsInclude:  cloneOr(c.CollectionsInclude, []string{}),
		CollectionsExclude:  cloneOr(c.CollectionsExclude, []string{}),
		Format:              formatBSON,
		ParallelCollections: defaultParallelCollections,
		Timeout:             config.Duration(defaultTimeout),
	}
	if c.Format != nil {
		s.Format = *c.Format
	}
	if c.Archive != nil {
		s.Archive = *c.Archive
	}
	if c.Oplog != nil {
		s.Oplog = *c.Oplog
	}
	// With oplog mongodump dumps the whole server: no database is excluded by default.
	if s.Oplog && c.DatabasesExclude == nil {
		s.DatabasesExclude = []string{}
	}
	if c.ParallelCollections != nil {
		s.ParallelCollections = *c.ParallelCollections
	}
	if c.Timeout != nil {
		s.Timeout = *c.Timeout
	}
	return s
}

// cloneOr returns a copy of list, or a copy of def when list is nil.
func cloneOr(list, def []string) []string {
	if list == nil {
		return slices.Clone(def)
	}
	return slices.Clone(list)
}

var once sync.Once

// Register registers the decoder of the source type in the configuration and the
// builder in the source registry; the calls after the first one do nothing.
func Register() {
	once.Do(func() {
		config.Register(Type, decode)
		source.Register(Type, build)
	})
}

// jscpd:ignore-start

// decode builds the configuration from its node with the options of the loader.
func decode(node *yaml.Node, opts ...yaml.Option) (config.SourceConfig, error) {
	var c Config
	if err := node.Load(&c, opts...); err != nil {
		return nil, err
	}
	return c, nil
}

// jscpd:ignore-end

// build makes the source of a configuration that decode returned.
func build(cfg config.SourceConfig) (source.Source, error) {
	c, ok := cfg.(Config)
	if !ok {
		return nil, fmt.Errorf("mongodb: unexpected configuration type %T", cfg)
	}
	return newSource(c), nil
}

// Source dumps the databases of the deployment of its connection fields.
type Source struct {
	id                  string
	conn                mongoconn.Config
	databasesInclude    []string
	databasesExclude    []string
	collectionsInclude  []string
	collectionsExclude  []string
	format              string
	archive             bool
	oplog               bool
	parallelCollections int
	timeout             time.Duration
}

// newSource applies the defaults to the configuration c. The connection fields stay as
// they are: Open applies their defaults.
func newSource(c Config) *Source {
	e := effective(c)
	return &Source{id: c.ID, conn: c.Config, databasesInclude: e.DatabasesInclude,
		databasesExclude: e.DatabasesExclude, collectionsInclude: e.CollectionsInclude,
		collectionsExclude: e.CollectionsExclude, format: e.Format, archive: e.Archive,
		oplog: e.Oplog, parallelCollections: e.ParallelCollections,
		timeout: time.Duration(e.Timeout)}
}

// ID returns the identifier of the source.
func (s *Source) ID() string {
	return s.id
}
