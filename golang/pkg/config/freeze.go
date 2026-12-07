// Package config is documented in config.go.
package config

import (
	"go.yaml.in/yaml/v4"
)

// Freeze is the key freeze of the hooks of a source: the name of the freezer provider
// and its fields on one level. The library calls UnmarshalYAML without the options of
// the loader, so it only keeps the node and the loader decodes the node strictly with
// the decoder of the provider. A target rejects the key and its node stays undecoded.
type Freeze struct {
	// Config is the configuration of the provider, nil while it is not decoded.
	Config FreezerConfig `yaml:",inline"`
	node   *yaml.Node
}

// UnmarshalYAML keeps the node for the loader.
func (f *Freeze) UnmarshalYAML(node *yaml.Node) error {
	f.node = node
	return nil
}

// MarshalYAML gives the configuration of the provider, so its own MarshalYAML prints
// the effective values when it has one.
func (f *Freeze) MarshalYAML() (any, error) {
	return f.Config, nil
}

// freezeHead is the provider of a freeze, read before its decoder is known.
type freezeHead struct {
	Provider yaml.Node `yaml:"provider"`
}

// selection is the key that selects the decoder of a mapping of the element at scope,
// such as the type of a source. node is the mapping itself and mapping its path, where
// the problem missing of an absent or null key is reported. key is the value of the
// selecting key and path its path, where the problem unknown of a value no decoder has
// is reported.
type selection struct {
	scope, mapping, path, missing, unknown string
	node, key                              *yaml.Node
}

// freeze decodes the key freeze of the hooks h of the source at path with the decoder of
// its provider and the options of the loader, as a source is decoded by its type.
func (l *loader) freeze(path string, h *Hooks) {
	if h == nil || h.Freeze == nil || h.Freeze.node == nil {
		return
	}
	node := h.Freeze.node
	var head freezeHead
	// Duplicate keys are allowed here: the strict decoding of the source with the options
	// of the loader and the decoder of the provider report them. Only a fatal error or a
	// freeze that is not a mapping stops here.
	if l.addError(path, node.Load(&head, yaml.WithUniqueKeys(false))) {
		return
	}
	s := selection{scope: path, mapping: path + ".hooks.freeze",
		path: path + ".hooks.freeze.provider", missing: "freezer provider is required",
		unknown: "unknown freezer provider", node: node, key: &head.Provider}
	provider, ok := l.selected(s)
	if !ok {
		return
	}
	// An explicit '' is a provider no decoder has.
	dec, ok := FreezerDecoderFor(provider)
	if !ok {
		l.unselected(s)
		return
	}
	c, err := dec(node, l.opts...)
	if l.addError(path, err) {
		return
	}
	h.Freeze.Config = c
	h.Freeze.node = nil
}

// selected loads the string value of the selecting key s, ok is false on any problem.
// A missing or null key is the problem s.missing at the position of the mapping.
func (l *loader) selected(s selection) (value string, ok bool) {
	if !isGiven(s.key) {
		at := resolve(s.node)
		l.add(s.scope, Problem{Line: at.Line, Column: at.Column, Path: s.mapping,
			Message: s.missing})
		return "", false
	}
	if l.addError(s.scope, s.key.Load(&value, l.opts...)) {
		return "", false
	}
	return value, true
}

// unselected adds the problem s.unknown for a value of the selecting key s that no
// decoder has, at the position of the value.
func (l *loader) unselected(s selection) {
	at := resolve(s.key)
	l.add(s.scope, Problem{Line: at.Line, Column: at.Column, Path: s.path,
		Message: s.unknown})
}
