package config_test

import (
	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
)

// rcloneType is the name of the source type rclone of engine/, which golang/ does not
// import: rcloneStub stands for it, so that example.yaml loads in the tests of this
// package. The tests of engine/ check the file with the real type.
const rcloneType = "rclone"

// rcloneRemote is the remote of rcloneStub with the keys of the real type.
type rcloneRemote struct {
	Type    string                `yaml:"type"`
	Options map[string]string     `yaml:"options,omitempty"`
	Secrets map[string]secret.Ref `yaml:"secrets,omitempty"`
}

// rcloneStub has the keys of the source type rclone and checks none of them.
type rcloneStub struct {
	config.SourceBase `yaml:",inline"`
	Remote            rcloneRemote      `yaml:"remote"`
	Path              string            `yaml:"path,omitempty"`
	FilterSyntax      *string           `yaml:"filter_syntax,omitempty"`
	Filters           []string          `yaml:"filters,omitempty"`
	DeleteRemoved     *bool             `yaml:"delete_removed,omitempty"`
	Flags             map[string]string `yaml:"flags,omitempty"`
}

// Validate reports no problems: the real type checks the source.
func (rcloneStub) Validate() []config.Problem {
	return nil
}

func init() {
	config.Register(rcloneType, func(node *yaml.Node, opts ...yaml.Option) (
		config.SourceConfig, error) {
		var s rcloneStub
		if err := node.Load(&s, opts...); err != nil {
			return nil, err
		}
		return s, nil
	})
}
