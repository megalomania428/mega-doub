// Package config is documented in config.go.
package config

import (
	"fmt"

	"go.yaml.in/yaml/v4"
)

// Decoder builds a source configuration from its YAML node.
type Decoder func(node *yaml.Node, opts ...yaml.Option) (SourceConfig, error)

// SourceConfig is the common part every source configuration carries.
type SourceConfig interface {
	SourceID() string
	SourceType() string
	SourceHooks() *Hooks
	Validate() []Problem
}

// TargetValidator is implemented by a source configuration whose rules need the
// settings of the target; Validate adds its problems after those of Validate.
type TargetValidator interface {
	ValidateTarget(target *TargetSettings) []Problem
}

// ControlHolder is implemented by a source or freezer configuration that may hold a
// service session of an ssh target while the source runs; the target adds sessions only
// for holders of the sources that can run at once.
type ControlHolder interface {
	HoldsControl() bool
}

// SourceBase holds the fields every source has, source types embed it inline.
type SourceBase struct {
	Type  string `yaml:"type"`
	ID    string `yaml:"id"`
	Hooks *Hooks `yaml:"hooks,omitempty"`
}

// SourceType returns the source type.
func (b SourceBase) SourceType() string {
	return b.Type
}

// SourceID returns the source identifier.
func (b SourceBase) SourceID() string {
	return b.ID
}

// SourceHooks returns the hooks of the source, nil without them.
func (b SourceBase) SourceHooks() *Hooks {
	return b.Hooks
}

var decoders = map[string]Decoder{}

// Register adds a decoder for one source type. It panics on a duplicate
// type, which can only happen at init time.
func Register(sourceType string, dec Decoder) {
	if _, ok := decoders[sourceType]; ok {
		panic(fmt.Sprintf("config: source type %q is already registered", sourceType))
	}
	decoders[sourceType] = dec
}
