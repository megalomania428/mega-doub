// cspell:ignore fsynclock tlsca

package config_test

import (
	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
)

// mongodbType and mongoFsyncLock are the names of the source type mongodb and of the
// freezer provider mongo-fsynclock of engine/, which golang/ does not import:
// mongodbStub and mongoFreezerStub stand for them, so that example.yaml loads in the
// tests of this package. The tests of engine/ check the file with the real ones.
const (
	mongodbType    = "mongodb"
	mongoFsyncLock = "mongo-fsynclock"
)

// mongoConn has the connection keys of the real type and provider.
type mongoConn struct {
	Hosts          []string   `yaml:"hosts,omitempty"`
	URI            secret.Ref `yaml:"uri,omitempty"`
	ReplicaSet     *string    `yaml:"replica_set,omitempty"`
	Through        *string    `yaml:"through,omitempty"`
	User           *string    `yaml:"user,omitempty"`
	Password       secret.Ref `yaml:"password,omitempty"`
	AuthDB         *string    `yaml:"auth_db,omitempty"`
	TLS            *bool      `yaml:"tls,omitempty"`
	TLSCA          *string    `yaml:"tls_ca,omitempty"`
	ReadPreference *string    `yaml:"read_preference,omitempty"`
}

// mongodbStub has the keys of the source type mongodb and checks none of them.
type mongodbStub struct {
	config.SourceBase   `yaml:",inline"`
	Conn                mongoConn        `yaml:",inline"`
	DatabasesInclude    []string         `yaml:"databases_include,omitempty"`
	DatabasesExclude    []string         `yaml:"databases_exclude,omitempty"`
	CollectionsInclude  []string         `yaml:"collections_include,omitempty"`
	CollectionsExclude  []string         `yaml:"collections_exclude,omitempty"`
	Format              *string          `yaml:"format,omitempty"`
	Archive             *bool            `yaml:"archive,omitempty"`
	Oplog               *bool            `yaml:"oplog,omitempty"`
	ParallelCollections *int             `yaml:"parallel_collections,omitempty"`
	Timeout             *config.Duration `yaml:"timeout,omitempty"`
}

// Validate reports no problems: the real type checks the source.
func (mongodbStub) Validate() []config.Problem {
	return nil
}

// mongoFreezerStub has the keys of the freezer provider mongo-fsynclock and checks none
// of them.
type mongoFreezerStub struct {
	config.FreezerBase `yaml:",inline"`
	Conn               mongoConn `yaml:",inline"`
}

// Validate reports no problems: the real provider checks the freezer.
func (mongoFreezerStub) Validate() []config.Problem {
	return nil
}

func init() {
	config.Register(mongodbType, func(node *yaml.Node, opts ...yaml.Option) (
		config.SourceConfig, error) {
		var s mongodbStub
		if err := node.Load(&s, opts...); err != nil {
			return nil, err
		}
		return s, nil
	})
	config.RegisterFreezer(mongoFsyncLock, func(node *yaml.Node, opts ...yaml.Option) (
		config.FreezerConfig, error) {
		var f mongoFreezerStub
		if err := node.Load(&f, opts...); err != nil {
			return nil, err
		}
		return f, nil
	})
}
