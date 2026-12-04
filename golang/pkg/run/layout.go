// Package run is documented in run.go.
package run

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// msgExtraEntry is the record of an entry of the copy directory without a target or
// source in the configuration, and of a failure to read the copy directory.
const msgExtraEntry = "copy entry not in configuration"

// scan records every entry of copy_dir and its target directories that has no target or
// source in the configuration, and removes nothing. It is skipped after an interruption,
// because the copy is then partial.
func (c *collector) scan() {
	root := c.cfg.Global.CopyDir
	targets := make(map[string]map[string]bool, len(c.cfg.Targets))
	for _, t := range c.cfg.Targets {
		ids := make(map[string]bool, len(t.Sources))
		for _, sc := range t.Sources {
			ids[sc.SourceID()] = true
		}
		targets[t.Name] = ids
	}
	var extra []string
	for _, name := range c.readDir(root) {
		if c.ctx.Err() != nil {
			return
		}
		ids, ok := targets[name]
		if !ok {
			extra = append(extra, name)
			continue
		}
		for _, child := range c.readDir(filepath.Join(root, name)) {
			if !ids[child] {
				extra = append(extra, filepath.Join(name, child))
			}
		}
	}
	if c.ctx.Err() != nil {
		return
	}
	slices.Sort(extra)
	for _, p := range extra {
		if c.ctx.Err() != nil {
			return
		}
		c.logger.Warn(msgExtraEntry, "path", p)
	}
}

// readDir returns the entry names of dir. A missing dir has no entries; another failure
// is a record without the path.
func (c *collector) readDir(dir string) []string {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		c.logger.Warn(msgExtraEntry, "error", c.mask(errorText(err)))
		return nil
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

// relPath returns p relative to dst; p must be absolute and be dst or inside it.
func relPath(dst, p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("artifact %s: the path is not absolute", p)
	}
	rel, err := filepath.Rel(dst, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("artifact %s: the path is outside the source directory", p)
	}
	return rel, nil
}

// errorText returns the text of err without the path of *fs.PathError.
func errorText(err error) string {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err.Error()
	}
	return err.Error()
}
