//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/executable"
)

// mysqlFindPrograms is the sh script that prints name=path for every program named by
// its arguments that is in PATH, one per line.
const mysqlFindPrograms = `for name in "$@"; do
	if path=$(command -v "$name"); then
		printf '%s=%s\n' "$name" "$path"
	fi
done`

// mysqlForwarded are the programs whose wrappers pass the signals of a cancellation to
// them, see envWrapper.forwardDir: the programs of the physical copies.
var mysqlForwarded = []string{"xtrabackup", "mariadb-backup"}

// wrapPrograms writes into dir a wrapper for every program of programs that the
// container has in PATH, run there as user, the user of the container for "", see
// envWrapper; a program of required that the container has not got is an error.
func (m *mysqlServer) wrapPrograms(dir, container, user string, programs,
	required []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), podmanCallTimeout)
	defer cancel()
	// The environment of the server has the password of root.
	env, err := containerEnvNames(ctx, m.stand.podman, container, mysqlEnvPrefix)
	if err != nil {
		return errors.New(m.redact(err.Error()))
	}
	args := append([]string{"exec", container, "sh", "-c", mysqlFindPrograms, "sh"},
		programs...)
	out, err := commandOutput("programs of "+container, podmanCommand(ctx,
		m.stand.podman, args...))
	if err != nil {
		return err
	}
	paths, err := parseMysqlPrograms(out)
	if err != nil {
		return fmt.Errorf("%s: %w", container, err)
	}
	for _, name := range required {
		if paths[name] == "" {
			return fmt.Errorf("%s has no %s in PATH", container, name)
		}
	}
	w := m.stand.wrap
	w.user = user
	for name, path := range paths {
		w.forwardDir = ""
		if slices.Contains(mysqlForwarded, name) {
			w.forwardDir = m.stand.tmp
		}
		script := w.script(container, path, env)
		if err := executable.Write(filepath.Join(dir, name), script); err != nil {
			return fmt.Errorf("wrapper %s of %s: %w", name, container, err)
		}
	}
	return nil
}

// parseMysqlPrograms returns the paths of the lines name=path of the output of
// mysqlFindPrograms by the name; a path that is not absolute is an error.
func parseMysqlPrograms(out string) (map[string]string, error) {
	paths := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		if line == "" {
			continue
		}
		name, path, found := strings.Cut(line, "=")
		if !found || !strings.HasPrefix(path, "/") {
			return nil, fmt.Errorf("program %q has no absolute path", line)
		}
		paths[name] = path
	}
	return paths, nil
}
