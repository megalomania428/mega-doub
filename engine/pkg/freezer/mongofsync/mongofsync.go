// cspell:ignore connstring dbsrv fsynclock mongoconn mongofsync

// Package mongofsync registers the freezer provider mongo-fsynclock. Freeze takes the
// lock fsyncLock of one MongoDB server and Thaw releases it with fsyncUnlock. The server
// keeps the lock when the connection that took it ends, so the provider implements
// hook.Recoverer: Recover releases a lock that a lost reply or a killed process left.
// The provider writes no result files.
package mongofsync

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/connstring"
	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/secret"
)

// Provider is the name of the freezer provider.
const Provider = "mongo-fsynclock"

// Messages of the problems of the fields that name more than one server.
const (
	msgReplicaSet = "is not allowed: mongo-fsynclock locks one server"
	msgHosts      = "must have one host: mongo-fsynclock locks one server"
	msgURI        = "must name one server: mongodb://host:port without replicaSet, " +
		"loadBalanced=true and directConnection=false, mongo-fsynclock locks one server"
	msgReadPreference = "is not used by mongo-fsynclock"
)

// errNotOneServer is the error of a resolved uri that names more than one server.
var errNotOneServer = errors.New("uri " + msgURI)

// Config is the configuration of the provider: the connection fields of mongoconn for
// one server.
type Config struct {
	config.FreezerBase `yaml:",inline"`
	mongoconn.Config   `yaml:",inline"`
}

// Validate checks the connection fields with mongoconn and rejects the fields that name
// more than one server and read_preference. With uri mongoconn already rejects the other
// fields, and only a plain uri is checked here: a reference is checked when the
// provider opens the connection.
func (c Config) Validate() []config.Problem {
	problems := c.Config.Validate()
	report := func(path, msg string) {
		problems = append(problems, config.Problem{Path: path, Message: msg})
	}
	if c.URI != "" {
		if msg := literalProblem(c.URI); msg != "" {
			report("uri", msg)
		}
		return problems
	}
	if len(c.Hosts) > 1 {
		report("hosts", msgHosts)
	}
	if c.ReplicaSet != nil {
		report("replica_set", msgReplicaSet)
	}
	if c.ReadPreference != nil {
		report("read_preference", msgReadPreference)
	}
	return problems
}

// literalProblem returns the message of a plain uri that names more than one server and
// an empty one for a reference and for a uri that mongoconn rejects itself. A
// mongodb+srv uri is rejected without a DNS lookup.
func literalProblem(ref secret.Ref) string {
	parsed, err := secret.Parse(ref)
	if err != nil || parsed.Kind != secret.KindPlain {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(parsed.Body),
		connstring.SchemeMongoDBSRV+"://") {
		return msgURI
	}
	cs, err := connstring.ParseAndValidate(parsed.Body)
	if err != nil {
		return ""
	}
	return connProblem(cs)
}

// connProblem returns msgURI for a parsed connection string that does not name one
// server directly and an empty message otherwise.
func connProblem(cs *connstring.ConnString) string {
	if cs.Scheme == connstring.SchemeMongoDBSRV || len(cs.Hosts) != 1 ||
		cs.ReplicaSet != "" || cs.LoadBalanced ||
		(cs.DirectConnectionSet && !cs.DirectConnection) {
		return msgURI
	}
	return ""
}

// shown is the form of Config in config show.
type shown struct {
	config.FreezerBase `yaml:",inline"`
	mongoconn.Config   `yaml:",inline"`
}

// MarshalYAML gives config show the effective fields without the default of
// read_preference, which the provider does not use, so its output loads to the same
// provider.
func (c Config) MarshalYAML() (any, error) {
	e := c.Effective()
	e.ReadPreference = c.ReadPreference
	return shown{FreezerBase: c.FreezerBase, Config: e}, nil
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
// transport of the target and, with password or uri, the resolver. The provider writes
// no files and does not use the label: it finds the lock by the server of the fields.
func build(opts ...hook.FreezerOption) (hook.Freezer, error) {
	p := hook.NewFreezerParams(opts...)
	cfg, ok := p.Config.(Config)
	if !ok {
		return nil, fmt.Errorf("mongo-fsynclock: unexpected configuration type %T",
			p.Config)
	}
	switch {
	case p.Transport == nil:
		return nil, errors.New("mongo-fsynclock: the transport of the target is required")
	case (cfg.Password != "" || cfg.URI != "") && p.Resolver == nil:
		return nil, errors.New("mongo-fsynclock: the resolver of secrets is required")
	}
	log := p.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return newFreezer(serverOpener(cfg.Config, p.Transport, p.Resolver, log)), nil
}
