// Package source is documented in source.go.
package source

import (
	"errors"
	"fmt"

	"github.com/megalomania428/mega-doub/pkg/config"
)

// ErrUnknownType is the error of Build for a type without a registered builder.
var ErrUnknownType = errors.New("unknown source type")

// errNoConfig is the error of Build for a nil configuration.
var errNoConfig = errors.New("source configuration is required")

// Builder makes a Source from its configuration.
type Builder func(cfg config.SourceConfig) (Source, error)

// builders maps a source type to its builder. Types are registered at init time, so the
// map has no lock, as the registry of config.
var builders = map[string]Builder{}

// Register adds the builder of one source type. It panics on a nil builder and on a
// duplicate type, which can only happen at init time.
func Register(sourceType string, b Builder) {
	if b == nil {
		panic(fmt.Sprintf("source: nil builder for source type %q", sourceType))
	}
	if _, ok := builders[sourceType]; ok {
		panic(fmt.Sprintf("source: source type %q is already registered", sourceType))
	}
	builders[sourceType] = b
}

// Build makes the Source of cfg with the builder of its type. A type without a builder
// gives an error that wraps ErrUnknownType: unknown source type "<type>".
func Build(cfg config.SourceConfig) (Source, error) {
	if cfg == nil {
		return nil, errNoConfig
	}
	sourceType := cfg.SourceType()
	b, ok := builders[sourceType]
	if !ok {
		return nil, fmt.Errorf("%w %q", ErrUnknownType, sourceType)
	}
	return b(cfg)
}
