// cspell:ignore doub duplicacy

// Package command is documented in command.go.
package command

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/config"
)

var errCheckPath = errors.New("cannot resolve the local storage or state path")

// Open creates the preferences and repair takes the lock even earlier. With all
// IDs, a chunks check may also remove a stale cache file before the first cache
// check in the session. Paths must stay stable during the run.
func (r checkRequest) checkPaths(c *config.Config) error {
	root := c.Storage.URL
	switch {
	case strings.HasPrefix(root, "flat://"):
		root = strings.TrimPrefix(root, "flat://")
	case strings.HasPrefix(root, "samba://"):
		root = strings.TrimPrefix(root, "samba://")
	case !filepath.IsAbs(root):
		return nil
	}
	root, err := checkRealPath(root)
	if err != nil {
		return err
	}
	info, err := os.Stat(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errCheckPath
	}
	state := c.Global.StateDir
	prefs := filepath.Join(state, "duplicacy")
	cache := filepath.Join(prefs, "cache", c.Storage.Name)
	paths := []string{state, prefs, cache}
	if r.Chunks {
		paths = append(paths, filepath.Join(cache, "verified_chunks"))
	}
	for _, name := range paths {
		if err := outsideStorage(root, info, name); err != nil {
			return err
		}
	}
	return nil
}

// The root may not exist yet. For an existing root the file system also gets
// to decide whether two distinct names denote the same directory.
func outsideStorage(root string, info fs.FileInfo, name string) error {
	path, err := checkRealPath(name)
	if err != nil {
		return err
	}
	for p := path; ; p = filepath.Dir(p) {
		entry, err := os.Stat(p)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errCheckPath
		}
		if p == root || (info != nil && entry != nil && os.SameFile(info, entry)) {
			return errors.New("the local storage contains the state or cache path")
		}
		if filepath.Dir(p) == p {
			return nil
		}
	}
}

// Only a missing suffix can be rebuilt. A dangling link is an existing entry
// whose target cannot be resolved, not a missing directory to create.
func checkRealPath(name string) (string, error) {
	path := filepath.Clean(name)
	for p := path; ; p = filepath.Dir(p) {
		_, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) && filepath.Dir(p) != p {
			continue
		}
		if err != nil {
			return "", errCheckPath
		}
		ancestor, err := filepath.EvalSymlinks(p)
		if err != nil {
			return "", errCheckPath
		}
		resolved := filepath.Join(ancestor, path[len(p):])
		// The backend opens the root as written but joins file names to it
		// lexically. A parent step after a link can select two different roots.
		if strings.Contains(filepath.ToSlash(name)+"/", "/../") {
			raw, err := filepath.EvalSymlinks(name)
			if err != nil || raw != resolved {
				return "", errCheckPath
			}
		}
		return resolved, nil
	}
}
