// cspell:ignore rsync

// Package files is the source type files: it copies the paths of its target into the
// directory of the source with the rsync program of the system.
package files

import (
	"fmt"
	"maps"
	"slices"
	"sync"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/rsync"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// Type is the name of the source type.
const Type = "files"

// Config is the configuration of a files source. A nil pointer, list or map means that
// the key is absent or null, and the default applies.
type Config struct {
	config.SourceBase `yaml:",inline"`
	// Paths are the paths on the target in the rsync format; /./ marks where -R cuts.
	Paths []string `yaml:"paths"`
	// Args are the options of rsync as is: nil means -aHAX --delete, an empty list none.
	Args []string `yaml:"args,omitempty"`
	// Rsync is the local rsync program, rsync from PATH by default.
	Rsync *string `yaml:"rsync,omitempty"`
	// RsyncPath is the rsync program on an ssh target, rsync by default.
	RsyncPath *string `yaml:"rsync_path,omitempty"`
	// Sudo runs rsync on the data side under sudo -n, the sudo of the target by default.
	Sudo *bool `yaml:"sudo,omitempty"`
	// ExitCodes give ok, warn or error to a non-zero exit code of rsync; they add to the
	// default 24: warn.
	ExitCodes map[int]string `yaml:"exit_codes,omitempty"`
}

// shown is the form of Config in config show. args has no omitempty: an empty list
// means no options, while a missing key would load as the default.
type shown struct {
	config.SourceBase `yaml:",inline"`
	Paths             []string       `yaml:"paths"`
	Args              []string       `yaml:"args"`
	Rsync             string         `yaml:"rsync"`
	RsyncPath         string         `yaml:"rsync_path"`
	Sudo              *bool          `yaml:"sudo,omitempty"`
	ExitCodes         map[int]string `yaml:"exit_codes"`
}

// MarshalYAML gives config show the effective values of newSource, so its output loads
// to the same source; sudo stays unset when it is not set, as it comes from the target.
func (c Config) MarshalYAML() (any, error) {
	s := newSource(c)
	return shown{SourceBase: c.SourceBase, Paths: s.paths, Args: s.args, Rsync: s.rsync,
		RsyncPath: s.rsyncPath, Sudo: c.Sudo, ExitCodes: s.exitCodes}, nil
}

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
		return nil, fmt.Errorf("files: unexpected configuration type %T", cfg)
	}
	return newSource(c), nil
}

// Source copies the paths of its target with rsync.
type Source struct {
	id        string
	paths     []string
	args      []string
	rsync     string
	rsyncPath string
	// sudo is nil when the source takes the sudo of the target.
	sudo      *bool
	exitCodes map[int]string
}

// newSource applies the defaults to the configuration c.
func newSource(c Config) *Source {
	s := &Source{
		id:        c.ID,
		paths:     slices.Clone(c.Paths),
		args:      []string{"-aHAX", "--delete"},
		rsync:     "rsync",
		rsyncPath: "rsync",
		sudo:      c.Sudo,
		exitCodes: map[int]string{24: string(rsync.ReactionWarn)},
	}
	if c.Args != nil {
		s.args = slices.Clone(c.Args)
	}
	if c.Rsync != nil {
		s.rsync = *c.Rsync
	}
	if c.RsyncPath != nil {
		s.rsyncPath = *c.RsyncPath
	}
	maps.Copy(s.exitCodes, c.ExitCodes)
	return s
}

// ID returns the identifier of the source.
func (s *Source) ID() string {
	return s.id
}
