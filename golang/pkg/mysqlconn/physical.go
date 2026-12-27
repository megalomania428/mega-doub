// cspell:ignore includable mariadb mysqlconn mysqld shellopts tmpfs xtrabackup

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// shmDir is the tmpfs of the option file of WithSeekableDefaults.
const shmDir = "/dev/shm"

// protocolPrefix starts the argument of the protocol of the address.
const protocolPrefix = "--protocol="

// Opener returns the function that opens the place of the fields for family with the
// transports and the secrets of rt and with log.
func (c Config) Opener(family Family) func(ctx context.Context, rt *source.Runtime,
	log *slog.Logger) (*Place, error) {
	return func(ctx context.Context, rt *source.Runtime,
		log *slog.Logger) (*Place, error) {
		return c.Open(ctx, WithFamily(family), WithTransport(rt.Transport),
			WithLocalTransport(rt.LocalTransport), WithSecrets(rt.Secrets),
			WithLogger(log))
	}
}

// seekableScript is the sh wrapper of the programs that open their option file by its
// path more than once and so read a pipe empty, such as xtrabackup and mariadb-backup.
// It is on one line for a sudoers rule and turns off and drops what SHELLOPTS may export
// first, as passwordScript.
var seekableScript = "set +avx; unset p f o d c r m s; " +
	// The arguments are p with the quoted password on the first line of stdin or "",
	// defaults_file or "", the option of the scratch directory or "", the program and
	// its arguments.
	`m=$1; f=$2; o=$3; shift 3; if [ "$m" = p ]; then IFS= read -r p || exit 1; ` +
	`if [ -n "$f" ] && { [ ! -f "$f" ] || [ ! -r "$f" ]; }; then ` +
	`printf 'defaults_file is not readable: %s\n' "$f" >&2; exit 1; fi; ` +
	// The name of the option file goes away before the password is written, so only
	// the descriptor 3 of the wrapper and the program holds it.
	`if [ "$(stat -f -c %T ` + shmDir + ` 2>/dev/null)" != tmpfs ] || ` +
	`[ ! -w ` + shmDir + ` ]; then printf '%s is not a writable tmpfs\n' ` + shmDir +
	` >&2; exit 1; fi; umask 077; d=$(mktemp ` + shmDir + `/` + project.Name +
	`-defaults.XXXXXXXXXX) || exit 1; exec 3<>"$d"; rm -f -- "$d" || exit 1; ` +
	`{ if [ -n "$f" ]; then printf '!include %s\n' "$f"; fi; ` +
	`printf '[client]\npassword=%s\n' "$p"; } >&3 || exit 1; unset p; fi; ` +
	`if [ -z "$o" ]; then exec "$@"; fi; ` +
	// With a scratch directory the program is a child, so the trap removes the
	// directory after it. The traps come before the directory. The wrapper passes TERM
	// to the child on TERM, INT and HUP, as a child in the background of sh ignores INT;
	// a signal before the start of the child ends the wrapper or waits in s until c is
	// known. mktemp ignores the signals, which the group of the transport gets too, so it
	// prints the name of the directory it has made.
	`c=; s=; d=; trap '[ -z "$d" ] || rm -rf -- "$d"' EXIT; ` +
	`trap 's=1; [ -z "$c" ] || kill -TERM "$c" 2>/dev/null' TERM INT HUP; ` +
	`d=$(trap '' TERM INT HUP; exec mktemp -d "${TMPDIR:-/tmp}/` + project.Name +
	`-scratch.XXXXXXXXXX") || exit 1; ` +
	`[ -z "$s" ] || exit 143; "$@" "$o=$d/target" & c=$!; ` +
	`[ -z "$s" ] || kill -TERM "$c" 2>/dev/null; ` +
	`while :; do wait "$c"; r=$?; kill -0 "$c" 2>/dev/null || break; done; exit "$r"`

// WithSeekableDefaults puts the option file of a set password into an unlinked file of
// the tmpfs /dev/shm on descriptor 3 instead of a pipe: xtrabackup and mariadb-backup
// read a pipe empty. Without a writable tmpfs the wrapper fails before the program.
// Without password it changes nothing.
func WithSeekableDefaults() Option {
	return func(o *options) { o.seekableFile = true }
}

// WithoutProtocol leaves --protocol out of the address, as xtrabackup does not know it:
// the program takes the socket for --host=localhost and TCP for another host.
func WithoutProtocol() Option {
	return func(o *options) { o.noProtocol = true }
}

// WithScratchDir makes the wrapper create a new directory under TMPDIR, /tmp without it,
// pass <option>=<directory>/target to the program as its last argument and remove the
// directory after the program, unless the wrapper is killed. The program then runs as a
// child of the wrapper with stdin from /dev/null, and the wrapper passes TERM to it on
// TERM, INT and HUP.
func WithScratchDir(option string) Option {
	return func(o *options) { o.scratch = option }
}

// wrapped reports whether Command runs the program through seekableScript.
func (o options) wrapped(password bool) bool {
	return o.scratch != "" || (o.seekableFile && password)
}

// seekableCommand returns cmd of Command with seekableScript: the arguments go in the
// order of Command after those of the wrapper.
func (c Config) seekableCommand(ctx context.Context, cmd transport.Cmd, prog,
	defaults string, o options) (transport.Cmd, error) {
	mode := ""
	var first []string
	switch {
	case c.Password != "":
		line, err := c.passwordInput(ctx, defaults, o)
		if err != nil {
			return transport.Cmd{}, err
		}
		mode, first = "p", []string{"--defaults-file=" + passwordFile}
		cmd.Stdin = strings.NewReader(line)
		if o.stdin != nil {
			cmd.Stdin = io.MultiReader(cmd.Stdin, o.stdin)
		}
	case defaults != "":
		first = []string{"--defaults-file=" + defaults}
	}
	if o.noLoginPaths && (c.Password != "" || defaults != "") {
		first = append(first, "--no-login-paths")
	}
	cmd.Path = "sh"
	cmd.Args = slices.Concat([]string{"-c", seekableScript, "sh", mode, defaults,
		o.scratch, prog}, first, c.connArgs(o), o.args)
	return cmd, nil
}

// passwordInput checks defaults, the file included before the password, and returns the
// line of the password for the option file.
func (c Config) passwordInput(ctx context.Context, defaults string,
	o options) (string, error) {
	if strings.ContainsAny(defaults, lineBreaks) {
		return "", errDefaultsLine
	}
	if !includable(defaults) {
		return "", errDefaultsCut
	}
	return c.passwordLine(ctx, o.secrets)
}

// withoutProtocol returns args without the argument of the protocol.
func withoutProtocol(args []string) []string {
	return slices.DeleteFunc(args, func(a string) bool {
		return strings.HasPrefix(a, protocolPrefix)
	})
}
