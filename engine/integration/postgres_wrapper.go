//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore awk devel esac pgdg tesac pgcluster

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/executable"
)

// pgWrapperFailed is the exit code of a wrapper that fails before podman, see
// wrapperFailed.
const pgWrapperFailed = wrapperFailed

// pgFindClients is the sh script that, run in the environment of a wrapper, prints, for
// every program named by its arguments after the first, the first path in PATH of the
// container whose --version is of the major version in the first argument, one per
// line, such as "pg_dump (PostgreSQL) 18.1 (Debian 18.1-1.pgdg13+2)" or "psql
// (PostgreSQL) 19devel" for 18 and 19; it fails when a program has none. An empty entry
// of PATH, the leading, a middle or the trailing one or PATH itself, is the working
// directory. The script needs only sh and the programs.
const pgFindClients = `major=$1
shift
for name in "$@"; do
	found=
	rest=$PATH:
	while [ -n "$rest" ]; do
		dir=${rest%%:*}
		rest=${rest#*:}
		[ -n "$dir" ] || dir=$(pwd)
		[ -x "$dir/$name" ] || continue
		version=$("$dir/$name" --version 2>/dev/null) || continue
		case $version in
		"$name (PostgreSQL) $major"[!0-9]*)
			found=$dir/$name
			break
			;;
		esac
	done
	if [ -z "$found" ]; then
		echo "no $name of PostgreSQL $major in PATH $PATH" >&2
		exit 1
	fi
	printf '%s\n' "$found"
done`

// parsePgEnv returns the names of the variables that start with PG in envJSON, see
// parseEnvNames.
func parsePgEnv(envJSON string) ([]string, error) {
	return parseEnvNames(envJSON, "PG")
}

// findClients returns the paths in the container of c of the programs of pgPrograms of
// the major version of its server, in their order, and keeps the names of the
// variables of the container that start with PG in c.env: an image can have the
// clients of another version first in its PATH, and its own variables of libpq. The
// names come from podman inspect, so a name that sh does not take, such as PG-EXTRA,
// is there too. The search runs behind env -u of these names, as a wrapper runs a
// program without the variables of the caller, since a dispatcher such as pg_wrapper
// of Debian picks its version by PGCLUSTER.
func (c *pgCluster) findClients() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), podmanCallTimeout)
	defer cancel()
	names, err := containerEnvNames(ctx, c.stand.podman, c.name, "PG")
	if err != nil {
		return nil, err
	}
	args := []string{"exec", c.name, "env"}
	for _, name := range names {
		args = append(args, "-u", name)
	}
	args = append(args, "sh", "-c", pgFindClients, "sh", strconv.Itoa(c.version))
	out, err := commandOutput("clients of "+c.name,
		c.stand.podmanCmd(ctx, append(args, pgPrograms...)...))
	if err != nil {
		return nil, err
	}
	paths := strings.Split(out, "\n")
	if len(paths) != len(pgPrograms) {
		return nil, fmt.Errorf("%s: clients %q, want one path per program of %v",
			c.name, out, pgPrograms)
	}
	c.env = names
	return paths, nil
}

// writeWrappers writes into dir a wrapper for every program of pgPrograms that runs the
// program at the path of the same index in paths in the container, which has the
// variables PG* named by env.
func (s *pgStand) writeWrappers(dir, container string, paths, env []string) error {
	for i, name := range pgPrograms {
		script := s.wrapper(container, paths[i], env)
		path := filepath.Join(dir, name)
		if err := executable.Write(path, script); err != nil {
			return fmt.Errorf("wrapper %s of %s: %w", name, container, err)
		}
	}
	return nil
}

// wrapper returns the sh script that runs program, a name or a path, in the container
// with the variables PG* of the caller, see envWrapper.script; env names the variables
// PG* of the container.
func (s *pgStand) wrapper(container, program string, env []string) string {
	return envWrapper{podman: s.podman, awk: s.awk, runtimeDir: s.runtimeDir,
		runtimeSet: s.runtimeSet, prefix: "PG"}.script(container, program, env)
}
