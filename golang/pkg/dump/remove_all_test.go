// cspell:ignore Geteuid

package dump

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveAll(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a tree without the permissions")
	}
	tests := []struct {
		name string
		mode fs.FileMode
	}{
		{"directory without write permission", 0o555},
		{"directory without any permission", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "tree")
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(path, "top"), "data")
			lockedTree(t, path, tt.mode)
			// Let t.TempDir remove what a failed RemoveAll leaves.
			t.Cleanup(func() { unlock(path) })
			if err := RemoveAll(path); err != nil {
				t.Fatalf("RemoveAll() error = %v, want nil", err)
			}
			assertMissing(t, path)
		})
	}
	t.Run("missing path", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "none")
		if err := RemoveAll(path); err != nil {
			t.Errorf("RemoveAll() error = %v, want nil", err)
		}
	})
}
