// cspell:ignore bashopts noexec shellopts

// Package transport runs programs and opens connections on the side of a target.
package transport

import (
	"context"
	"io"
	"net"
)

// Kinds of transports returned by Transport.Kind.
const (
	KindLocal = "local"
	KindSSH   = "ssh"
)

// Cmd describes one program run.
type Cmd struct {
	Path string   // program name or path
	Args []string // arguments without the program
	// Env holds NAME=value entries. On the local transport without Sudo and User they
	// are added to the environment of mega-doub and win over its variables of the same
	// name; with Sudo or User and on a remote target they are delivered by the
	// environment wrapper, inside sudo under Sudo or User, so they never get into argv.
	// Under User the wrapper is env -u SHELLOPTS -u BASHOPTS sh -c userEnvWrapper --
	// <path> <args>.
	// The program starts only with every value of Env as it is: the wrapper checks the
	// values in the sh after the export and ends with 125 without the program when a cut
	// stream, a failed export or a value that the sh did not take is found, and it drops
	// the output of the export lines, so no value reaches stdout or stderr. The call is
	// refused before the start for the names that the check cannot see, those of
	// managedNames. No value gets into argv.
	// Under Sudo and without sudo it is the sh -c '. /dev/stdin; exec "$@"' of the
	// earlier releases.
	Env []string
	// Dir is the working directory; empty means the default of the transport. The ssh
	// transport refuses a non-empty Dir before the start.
	Dir string
	// Sudo or User makes sudo start the program, so a missing or forbidden program
	// gives the exit code of sudo or of the wrapper (*ExitError), not a start error.
	Sudo bool // run as sudo -n -- <path> <args>; a password prompt fails at once
	// User makes sudo start the program as this user: sudo -n -u <User> -- <path>
	// <args>, with the exit codes as under Sudo; Sudo adds nothing to it. With Env sudo
	// starts the env -u SHELLOPTS -u BASHOPTS sh -c wrapper above, with the script
	// userEnvWrapper, as the user, so the sudoers rule of the user must allow exactly
	// this command; env drops the shell options that the session of the user may carry,
	// since SHELLOPTS=noexec would make the sh exit 0 without the program. The name
	// must pass CheckUser, or the call fails before the start. Empty means no user.
	User string
	// Control marks a short service command such as a hook: the ssh transport does not
	// queue it behind the data commands. The local transport ignores it.
	Control bool
	// Stdin is the input; nil means empty, and it must be nil with Env under the wrapper
	// (Sudo or User on the local transport, always on ssh).
	// Run returns only after a started read of Stdin ends, even after the cancellation.
	Stdin io.Reader
	// Stdout receives the output; nil discards it. Run returns only after a started
	// write to Stdout ends, even after the cancellation.
	Stdout io.Writer
	// Stderr gets the error output; nil discards it, the error keeps its tail anyway.
	// Run returns only after a started write to Stderr ends, as with Stdout.
	//
	// The writes to Stdout and Stderr never overlap, so both may be one writer.
	Stderr io.Writer
}

// Transport runs commands and opens connections on one target.
type Transport interface {
	// Kind returns KindLocal or KindSSH.
	Kind() string
	// Run executes cmd and waits for it. A non-zero exit status gives *ExitError;
	// after the cancellation of ctx before the end of the program the error satisfies
	// errors.Is(err, ctx.Err()).
	Run(ctx context.Context, cmd Cmd) error
	// Pipe starts cmd and returns its stdin and stdout as one stream plus a wait
	// function that reports the result as Run does. Close of the stream closes stdin;
	// the stdout is read to the end before the wait function is called. The wait
	// function closes the stream, a repeated call returns the same result. Cmd.Stdin
	// and Cmd.Stdout must be nil, and Env under the environment wrapper is an error.
	Pipe(ctx context.Context, cmd Cmd) (io.ReadWriteCloser, func() error, error)
	// Dial opens a connection from the target side, tunnelling it for ssh.
	Dial(ctx context.Context, network, address string) (net.Conn, error)
	// ReadFile reads a file on the target side, under sudo with WithSudo.
	ReadFile(ctx context.Context, path string, opts ...ReadOption) ([]byte, error)
	// Close releases the underlying connection. A repeated call is safe.
	Close() error
}

// ReadOption changes one call of Transport.ReadFile.
type ReadOption func(*readOptions)

// readOptions holds the settings of one ReadFile call.
type readOptions struct {
	sudo bool
}

// WithSudo reads the file with cat under sudo: sudo -n -- cat -- <path>.
func WithSudo() ReadOption {
	return func(o *readOptions) {
		o.sudo = true
	}
}

// newReadOptions applies opts to the defaults.
func newReadOptions(opts ...ReadOption) readOptions {
	var o readOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}
