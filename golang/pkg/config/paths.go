// Package config is documented in config.go.
package config

// Within tells whether the path child is inside the path parent or equal to it, as
// Validate compares the directories of global and a local storage.url: after cleaning,
// without links and letter case resolved.
func Within(parent, child string) bool {
	return within(parent, child)
}
