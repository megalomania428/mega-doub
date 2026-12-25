//go:build integration

package integration

import (
	"path/filepath"
	"testing"
)

// TestLocal runs the commands of mega-doub, each against its own storage in a local
// directory, then the scenario on a storage in a local directory.
func TestLocal(t *testing.T) {
	t.Run("commands", runLocalCommands)
	t.Run("scenario", func(t *testing.T) {
		runScenario(t, WithStorageURL(filepath.Join(t.TempDir(), "storage")))
	})
}
