// cspell:ignore rclonefilter

// Package rclone is the source type rclone: the checked configuration of a remote
// storage, the limits of rclone shared in the process and the run that copies the path
// into the directory of the source.
package rclone

import (
	"maps"
	"slices"
	"sync"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/engine/pkg/rclonefilter"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// Type is the name of the source type.
const Type = "rclone"

// Remote is the remote storage of rclone: the backend and its options.
type Remote struct {
	// Type is the name of the backend of rclone, such as s3 or sftp.
	Type string `yaml:"type"`
	// Options are the options of the backend that are no secrets.
	Options map[string]string `yaml:"options,omitempty"`
	// Secrets are the options of the backend that come from the secret references.
	Secrets map[string]secret.Ref `yaml:"secrets,omitempty"`
}

// Config is the configuration of an rclone source. A nil pointer, list or map means that
// the key is absent or null, and the default applies.
type Config struct {
	config.SourceBase `yaml:",inline"`
	Remote            Remote `yaml:"remote"`
	// Path is the path in the remote storage, its root by default.
	Path string `yaml:"path,omitempty"`
	// FilterSyntax is the syntax of the filters, rclone by default.
	FilterSyntax *string `yaml:"filter_syntax,omitempty"`
	// Filters are the filter rules in their order, none by default: all objects.
	Filters []string `yaml:"filters,omitempty"`
	// DeleteRemoved deletes from the copy what the remote storage no longer has or the
	// filters exclude, true by default.
	DeleteRemoved *bool `yaml:"delete_removed,omitempty"`
	// Flags are the global options of rclone by name, none by default.
	Flags map[string]string `yaml:"flags,omitempty"`
}

// shown is the form of Config in config show: the effective values, an empty list and
// an empty map included, so its output loads to the same source.
type shown struct {
	config.SourceBase `yaml:",inline"`
	Remote            Remote            `yaml:"remote"`
	Path              string            `yaml:"path"`
	FilterSyntax      string            `yaml:"filter_syntax"`
	Filters           []string          `yaml:"filters"`
	DeleteRemoved     bool              `yaml:"delete_removed"`
	Flags             map[string]string `yaml:"flags"`
}

// MarshalYAML gives config show the effective values; the secrets stay references,
// config show prints them as it prints all the references.
func (c Config) MarshalYAML() (any, error) {
	return effective(c), nil
}

// effective returns the configuration c with the defaults applied.
func effective(c Config) shown {
	s := shown{
		SourceBase:    c.SourceBase,
		Remote:        c.Remote,
		Path:          c.Path,
		FilterSyntax:  string(rclonefilter.SyntaxRclone),
		Filters:       []string{},
		DeleteRemoved: true,
		Flags:         map[string]string{},
	}
	if c.FilterSyntax != nil {
		s.FilterSyntax = *c.FilterSyntax
	}
	if c.Filters != nil {
		s.Filters = slices.Clone(c.Filters)
	}
	if c.DeleteRemoved != nil {
		s.DeleteRemoved = *c.DeleteRemoved
	}
	maps.Copy(s.Flags, c.Flags)
	return s
}

var once sync.Once

// Register registers the decoder of the source type and the warnings about the limits
// of rclone in the configuration and the builder in the source registry; the calls after
// the first one do nothing.
func Register() {
	once.Do(func() {
		config.Register(Type, decode)
		config.RegisterWholeWarner(Type, limitWarnings)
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
