package command

import (
	"testing"

	"github.com/megalomania428/mega-doub/internal/project/literals"
)

// TestNoNameLiterals fails on a string literal with the default name in a Go file of the
// engine module outside the tests and the integration tests. The same check runs in the
// golang module, but go test caches that one by the files of its own module only, so a
// change in engine/ alone would not rerun it.
func TestNoNameLiterals(t *testing.T) {
	result, err := literals.Scan("../..", "../../integration")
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
