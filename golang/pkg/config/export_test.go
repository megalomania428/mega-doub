package config

// SourceProblems exposes sourceProblems to the external tests of the package.
func (l *Loaded) SourceProblems(i, j int, problems []Problem) []Problem {
	return l.sourceProblems(i, j, problems)
}

// HasNode reports whether f still holds the YAML node it was loaded from.
func (f *Freeze) HasNode() bool {
	return f.node != nil
}
