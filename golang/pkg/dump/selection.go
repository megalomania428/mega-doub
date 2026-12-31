// Package dump is documented in dump.go.
package dump

import "github.com/megalomania428/mega-doub/pkg/config"

// CheckSelection checks the fields databases_include, databases_exclude and parallel that
// the sources dumping one database at a time share: every expression must compile, and
// a set parallel must be at least 1.
func CheckSelection(include, exclude []string, parallel *int) []config.Problem {
	problems := CheckPatterns(Patterns{Key: "databases_include", Values: include})
	problems = append(problems,
		CheckPatterns(Patterns{Key: "databases_exclude", Values: exclude})...)
	if parallel != nil && *parallel < 1 {
		problems = append(problems,
			config.Problem{Path: "parallel", Message: "must be at least 1"})
	}
	return problems
}
