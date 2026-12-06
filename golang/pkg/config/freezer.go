// Package config is documented in config.go.
package config

import (
	"fmt"

	"go.yaml.in/yaml/v4"
)

// FreezerDecoder builds the configuration of a freezer provider from its YAML node.
type FreezerDecoder func(node *yaml.Node, opts ...yaml.Option) (FreezerConfig, error)

// FreezerConfig is the common part every configuration of a freezer provider carries.
type FreezerConfig interface {
	FreezerProvider() string
	Validate() []Problem
}

// FreezerBase holds the fields every freezer provider has, providers embed it inline.
type FreezerBase struct {
	Provider string `yaml:"provider"`
}

// FreezerProvider returns the name of the provider.
func (b FreezerBase) FreezerProvider() string {
	return b.Provider
}

// freezerDecoders maps the name of a freezer provider to its decoder. Providers are
// registered at init time, so the map has no lock, as the registry of sources.
var freezerDecoders = map[string]FreezerDecoder{}

// RegisterFreezer adds the decoder of one freezer provider. It panics on an empty name,
// on a nil decoder and on a duplicate name, which can only happen at init time.
func RegisterFreezer(provider string, dec FreezerDecoder) {
	if provider == "" {
		panic("config: empty freezer provider")
	}
	if dec == nil {
		panic(fmt.Sprintf("config: nil decoder for freezer provider %q", provider))
	}
	if _, ok := freezerDecoders[provider]; ok {
		panic(fmt.Sprintf("config: freezer provider %q is already registered", provider))
	}
	freezerDecoders[provider] = dec
}

// FreezerDecoderFor returns the decoder of a freezer provider and whether the provider
// is registered.
func FreezerDecoderFor(provider string) (FreezerDecoder, bool) {
	dec, ok := freezerDecoders[provider]
	return dec, ok
}
