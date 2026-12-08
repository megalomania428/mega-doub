// Package config is documented in config.go.
package config

// TargetWarner is implemented by a type configuration whose warnings need the target
// settings. TargetWarnings is called also for a target with problems, such as an
// unknown transport. Warner goes first only at one position.
type TargetWarner interface {
	TargetWarnings(target *TargetSettings) []Problem
}

// typeWarnings returns the warnings of the configuration c of a type: those of Warner,
// then those of TargetWarner with the settings of the target.
func typeWarnings(c any, target *TargetSettings) []Problem {
	var warnings []Problem
	if w, ok := c.(Warner); ok {
		warnings = append(warnings, w.Warnings()...)
	}
	if tw, ok := c.(TargetWarner); ok {
		warnings = append(warnings, tw.TargetWarnings(target)...)
	}
	return warnings
}
