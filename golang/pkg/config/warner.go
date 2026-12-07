// Package config is documented in config.go.
package config

// Warner is implemented by the configuration of a type of a source or of a freezer
// provider that has warnings. Validate reports them as configuration warnings at the
// joined paths, as it reports the problems of Validate of the type.
type Warner interface {
	Warnings() []Problem
}
