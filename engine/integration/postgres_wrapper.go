//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore awk devel esac pgdg tesac pgcluster

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// pgEnvNames is the program of awk that prints the names of the variables of its
// environment that start with PG, one per line.
const pgEnvNames = `BEGIN { for (name in ENVIRON) if (name ~ /^PG/) print name }`

// pgWrapperFailed is the exit code of a wrapper that fails before podman: the one that
// podman has for its own errors.
const pgWrapperFailed = 125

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

// parsePgEnv returns the names of the variables that start with PG in envJSON, the
// JSON array of NAME=value strings of .Config.Env of podman inspect, in its order. JSON
// keeps a value with a line break inside one string, so no value gives a name.
func parsePgEnv(envJSON string) ([]string, error) {
	var env []string
	if err := json.Unmarshal([]byte(envJSON), &env); err != nil {
		return nil, fmt.Errorf("environment %q: %w", envJSON, err)
	}
	var names []string
	for _, entry := range env {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "PG") {
			names = append(names, name)
		}
	}
	return names, nil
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
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	out, err := commandOutput("environment of "+c.name, c.stand.podmanCmd(ctx, "inspect",
		"--format", "{{json .Config.Env}}", c.name))
	if err != nil {
		return nil, err
	}
	names, err := parsePgEnv(out)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.name, err)
	}
	args := []string{"exec", c.name, "env"}
	for _, name := range names {
		args = append(args, "-u", name)
	}
	args = append(args, "sh", "-c", pgFindClients, "sh", strconv.Itoa(c.version))
	out, err = commandOutput("clients of "+c.name,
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
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			return fmt.Errorf("wrapper %s of %s: %w", name, container, err)
		}
	}
	return nil
}

// wrapper returns the sh script that runs program, a name or a path, in the container
// with podman exec -i and the arguments of the script. The variables of the environment
// of the script whose names start with PG go into the container by name, so that no
// value is in an argv, and the variables PG* of the container, named by env, that the
// script has not got are removed there; stdin, stdout, stderr and the exit code of the
// program, or of podman, such as 125 for an unknown container, pass through.
// XDG_RUNTIME_DIR, which tells rootless podman where its containers run, gets the value
// of the test, or is unset when the test has none: sudo and sshd do not pass the
// variable of the test. A killed wrapper leaves its program running in the container
// until the program ends or the container is removed.
func (s *pgStand) wrapper(container, program string, env []string) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\nset -f\n")
	if s.runtimeSet {
		fmt.Fprintf(&b, "XDG_RUNTIME_DIR=%s\nexport XDG_RUNTIME_DIR\n",
			shellQuote(s.runtimeDir))
	} else {
		b.WriteString("unset XDG_RUNTIME_DIR\n")
	}
	fmt.Fprintf(&b, "names=$(%s %s) || exit %d\n", shellQuote(s.awk),
		shellQuote(pgEnvNames), pgWrapperFailed)
	// The arguments of the script stay first while the arguments of podman are
	// appended, then move behind them one by one.
	b.WriteString("n=$#\nfor name in $names; do\n\tset -- \"$@\" --env \"$name\"\ndone\n")
	fmt.Fprintf(&b, "set -- \"$@\" %s env\n", shellQuote(container))
	if len(env) > 0 {
		// A variable of the container is given when awk has printed its name.
		quoted := make([]string, len(env))
		for i, name := range env {
			quoted[i] = shellQuote(name)
		}
		b.WriteString("nl='\n'\n")
		fmt.Fprintf(&b, "for name in %s; do\n", strings.Join(quoted, " "))
		b.WriteString("\tcase \"$nl$names$nl\" in\n\t*\"$nl$name$nl\"*) ;;\n" +
			"\t*) set -- \"$@\" -u \"$name\" ;;\n\tesac\ndone\n")
	}
	fmt.Fprintf(&b, "set -- \"$@\" %s\n", shellQuote(program))
	b.WriteString("while [ \"$n\" -gt 0 ]; do\n\tset -- \"$@\" \"$1\"\n\tshift\n" +
		"\tn=$((n - 1))\ndone\n")
	fmt.Fprintf(&b, "exec %s exec -i \"$@\"\n", shellQuote(s.podman))
	return b.String()
}
