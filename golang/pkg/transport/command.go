// Package transport is documented in transport.go.
package transport

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// envWrapper is the sh script that sources the export lines from stdin and then
// replaces itself with the program, so the values stay out of argv.
const envWrapper = `. /dev/stdin; exec "$@"`

// envName is the allowed form of a variable name in Cmd.Env.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Errors of a call that is refused before the start of the program.
var (
	errNoPath = errors.New("command path is required")
	// errEnvStdin is returned when the environment wrapper needs stdin that the caller
	// also wants to use: Cmd.Stdin with Run, the stream with Pipe.
	errEnvStdin   = errors.New("environment wrapper and stdin are both set")
	errPipeStream = errors.New("pipe takes stdin and stdout from the stream")
)

// invocation is a command prepared for the start: argv with sudo and the environment
// wrapper applied, the input and the variables added to the environment of the process.
type invocation struct {
	argv    []string
	stdin   io.Reader
	env     []string // nil under the wrapper
	wrapped bool     // the environment wrapper is used and takes stdin
}

// prepare checks c and builds its invocation without starting anything. wrapEnv tells
// that Env must be delivered by the wrapper; it is used only when Env is not empty.
func prepare(c Cmd, wrapEnv bool) (invocation, error) {
	if c.Path == "" {
		return invocation{}, errNoPath
	}
	if err := checkEnv(c.Env); err != nil {
		return invocation{}, err
	}
	inv := invocation{
		argv:    append([]string{c.Path}, c.Args...),
		stdin:   c.Stdin,
		env:     c.Env,
		wrapped: wrapEnv && len(c.Env) > 0,
	}
	if inv.wrapped {
		if c.Stdin != nil {
			return invocation{}, errEnvStdin
		}
		inv.argv = append([]string{"sh", "-c", envWrapper, "--"}, inv.argv...)
		inv.stdin = strings.NewReader(exportLines(c.Env))
		inv.env = nil
	}
	if c.Sudo {
		inv.argv = append([]string{"sudo", "-n", "--"}, inv.argv...)
	}
	return inv, nil
}

// checkEnv checks every NAME=value entry. The messages name the entry by its index, so a
// misplaced value does not get into the error.
func checkEnv(env []string) error {
	for i, entry := range env {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			return fmt.Errorf("environment entry %d is not NAME=value", i)
		}
		if !envName.MatchString(name) {
			return fmt.Errorf("environment entry %d has an invalid variable name", i)
		}
		if strings.ContainsRune(value, 0) {
			return fmt.Errorf("environment entry %d has a NUL byte", i)
		}
	}
	return nil
}

// exportLines renders checked entries as export NAME='value' lines for the wrapper.
func exportLines(env []string) string {
	var b strings.Builder
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		b.WriteString("export " + name + "=" + Quote(value) + "\n")
	}
	return b.String()
}

// callError is err of the call of c that is refused before the start. It names the
// command, unless the call has no program.
func callError(c Cmd, err error) error {
	if c.Path == "" {
		return err
	}
	return fmt.Errorf("%s: %w", commandText(c.Path, c.Args), err)
}

// commandText is the command in errors: the program and the arguments separated by
// spaces, without the environment and stdin.
func commandText(path string, args []string) string {
	return strings.Join(append([]string{path}, args...), " ")
}
