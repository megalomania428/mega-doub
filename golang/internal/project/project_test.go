package project

import (
	"testing"

	"github.com/megalomania428/mega-doub/internal/project/literals"
)

// TestNoNameLiterals fails on a string literal with the default name in a Go file of the
// modules golang and engine outside this package, the tests and the integration tests:
// such a literal keeps the old name in a build with PROJECT_NAME. The engine module has
// its own test of its tree: go test caches this one by the files of this module only.
func TestNoNameLiterals(t *testing.T) {
	for _, root := range []string{"../..", "../../../engine"} {
		result, err := literals.Scan(root, ".", "../../../engine/integration")
		if err != nil {
			t.Fatal(err)
		}
		for _, err := range result.Errors {
			t.Error(err)
		}
		for _, finding := range result.Findings {
			t.Error(finding)
		}
	}
}
