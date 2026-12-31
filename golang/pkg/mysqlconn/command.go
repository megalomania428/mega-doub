// cspell:ignore allexport includable mariadb mylogin mysqlconn mysqldump SHELLOPTS xtrace

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strconv"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Errors of Command. They never hold the password.
var (
	errNoProgram    = errors.New("program is required")
	errNoSecrets    = errors.New("secret resolver is required for password")
	errPasswordLine = errors.New("password has a line break or NUL")
	errDefaultsLine = errors.New("defaults_file has a line break or NUL")
	errDefaultsCut  = errors.New("defaults_file has # or ends with a space byte")
)

// passwordFile is the option file of the password that passwordScript gives the program
// as its descriptor 3.
const passwordFile = "/dev/fd/3"

// passwordScript is the sh wrapper of a program with password, on one line for a sudoers
// rule. SHELLOPTS may turn on allexport or xtrace and export p or f, so the wrapper turns
// both off and drops the variables first.
const passwordScript = "set +avx; unset p f; " +
	// The first line of stdin is the quoted password; the arguments are defaults_file or
	// "", the program and its arguments.
	`IFS= read -r p || exit 1; f=$1; shift; ` +
	// !include skips a file that it cannot read without an error, so the program never
	// starts when defaults_file is not a readable regular file.
	`if [ -n "$f" ] && { [ ! -f "$f" ] || [ ! -r "$f" ]; }; then ` +
	`printf 'defaults_file is not readable: %s\n' "$f" >&2; exit 1; fi; exec 4<&0; ` +
	// [client] follows !include, so its password wins over the included one. The pipe is
	// made after sudo, which closes the descriptors above 2.
	`{ if [ -n "$f" ]; then printf '!include %s\n' "$f"; fi; ` +
	`printf '[client]\npassword=%s\n' "$p"; } | { exec 3<&0 0<&4 4<&-; exec "$@"; }`

// spaceBytes are the bytes that MySQL and MariaDB strip from the end of the path of
// !include, as 0xA0 is a space in latin1.
const spaceBytes = " \t\v\f\xa0"

// quoter escapes a value for the double quotes of an option file.
var quoter = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// Option sets a parameter of Command or Open; a call ignores the options that it does
// not use.
type Option func(*options)

// options are the parameters of Command and Open.
type options struct {
	secrets      secret.Resolver
	stdin        io.Reader
	args         []string
	address      bool
	host         string
	port         int
	noLoginPaths bool
	seekableFile bool
	noProtocol   bool
	scratch      string
	target       transport.Transport
	local        transport.Transport
	logger       *slog.Logger
	family       Family
}

// WithSecrets sets the resolver of password. Command needs it when password is set.
func WithSecrets(r secret.Resolver) Option {
	return func(o *options) { o.secrets = r }
}

// WithStdin sets the input of the program. With password it follows the line of the
// password in Cmd.Stdin. A Pipe takes no Cmd.Stdin, so its stream starts with it.
func WithStdin(r io.Reader) Option {
	return func(o *options) { o.stdin = r }
}

// WithArgs sets the arguments of the program, which follow the connection arguments.
func WithArgs(args ...string) Option {
	return func(o *options) { o.args = args }
}

// WithAddress replaces host and port of the fields, for the tunnel of run_on: local: a
// host that starts with / is the path of its socket, another host is its address.
func WithAddress(host string, port int) Option {
	return func(o *options) { o.address, o.host, o.port = true, host, port }
}

// WithoutLoginPaths adds --no-login-paths when password or defaults_file is set: a login
// path of ~/.mylogin.cnf wins over both. Programs of MariaDB do not know the option.
func WithoutLoginPaths() Option {
	return func(o *options) { o.noLoginPaths = true }
}

// Command returns the command of the program with User run_as and an empty Env. The
// arguments go in order --defaults-file, --no-login-paths, the address, --user, WithArgs.
func (c Config) Command(ctx context.Context, program string,
	opts ...Option) (transport.Cmd, error) {
	if program == "" {
		return transport.Cmd{}, errNoProgram
	}
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	prog := program
	if c.BinDir != nil {
		prog = path.Join(*c.BinDir, program)
	}
	defaults := ""
	if c.DefaultsFile != nil {
		defaults = *c.DefaultsFile
	}
	cmd := transport.Cmd{Path: prog, Stdin: o.stdin}
	if c.RunAs != nil {
		cmd.User = *c.RunAs
	}
	if o.wrapped(c.Password != "") {
		return c.seekableCommand(ctx, cmd, prog, defaults, o)
	}
	var args []string
	switch {
	case c.Password != "":
		if strings.ContainsAny(defaults, lineBreaks) {
			return transport.Cmd{}, errDefaultsLine
		}
		if !includable(defaults) {
			return transport.Cmd{}, errDefaultsCut
		}
		line, err := c.passwordLine(ctx, o.secrets)
		if err != nil {
			return transport.Cmd{}, err
		}
		// The password goes through passwordScript, so it is never in the arguments.
		cmd.Path = "sh"
		args = []string{"-c", passwordScript, "sh", defaults, prog,
			"--defaults-file=" + passwordFile}
		cmd.Stdin = strings.NewReader(line)
		if o.stdin != nil {
			cmd.Stdin = io.MultiReader(cmd.Stdin, o.stdin)
		}
	case defaults != "":
		args = []string{"--defaults-file=" + defaults}
	}
	if o.noLoginPaths && (c.Password != "" || defaults != "") {
		args = append(args, "--no-login-paths")
	}
	// The address is always in the arguments, which win over the same options of the
	// option files.
	args = append(args, c.connArgs(o)...)
	args = append(args, o.args...)
	cmd.Args = args
	return cmd, nil
}

// passwordLine resolves password and returns the first line of stdin of passwordScript:
// the value in double quotes with \ and " escaped and a line feed.
func (c Config) passwordLine(ctx context.Context, r secret.Resolver) (string, error) {
	value, err := c.password(ctx, r)
	if err != nil {
		return "", err
	}
	if strings.ContainsAny(value, lineBreaks) {
		return "", errPasswordLine
	}
	return `"` + quoter.Replace(value) + "\"\n", nil
}

// password resolves password with the resolver r.
func (c Config) password(ctx context.Context, r secret.Resolver) (string, error) {
	if r == nil {
		return "", errNoSecrets
	}
	v, err := r.Resolve(ctx, c.Password)
	if err != nil {
		return "", fmt.Errorf("resolve password: %w", err)
	}
	return v.Reveal(), nil
}

// includable reports whether the line of !include keeps defaults_file whole: MySQL cuts
// the line at # and strips spaceBytes from its end.
func includable(name string) bool {
	return !strings.Contains(name, "#") &&
		(name == "" || strings.IndexByte(spaceBytes, name[len(name)-1]) < 0)
}

// connArgs returns the arguments of the address of WithAddress or of the effective
// fields and --user when user is set.
func (c Config) connArgs(o options) []string {
	e := c.Effective()
	host, port := *e.Host, *e.Port
	if o.address {
		host, port = o.host, o.port
	}
	portArg := "--port=" + strconv.Itoa(port)
	args := []string{"--protocol=TCP", "--host=" + host, portArg}
	if strings.HasPrefix(host, "/") {
		// Clients of MariaDB take the protocol from the last of --port, --socket and
		// --protocol on the command line, so --protocol comes after --port.
		args = []string{"--socket=" + host,
			"--host=localhost", portArg, "--protocol=SOCKET"} // DevSkim: ignore DS162092
	}
	if o.noProtocol {
		args = withoutProtocol(args)
	}
	if c.User != nil {
		args = append(args, "--user="+*c.User)
	}
	return args
}
