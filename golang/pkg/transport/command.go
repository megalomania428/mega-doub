// cspell:ignore bashopts cmds esac noexec pipestatus shellopts shlvl xtrace

// Package transport is documented in transport.go.
package transport

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// envWrapper is the sh script that sources the export lines from stdin and then
// replaces itself with the program, so the values stay out of argv.
const envWrapper = `. /dev/stdin; exec "$@"`

// userEnvWrapper is the envWrapper under Cmd.User. It reads the stream (userStream) from
// descriptor 0 and runs its lines only if the stream ends with the mark. A cut stream,
// a failed export or a value that the sh did not take ends with 125 before the program
// starts, and the output of the lines is dropped. Only cat is external and the wrapper
// has no variables of its own, so no value gets into argv. It turns xtrace and verbose
// off first, since they would print the stream.
const userEnvWrapper = `set +vx; set -- "$(cat)" "$@"; ` +
	`case $1 in *:*) ;; *) exit 125;; esac; ` +
	`set -- "${1%%:*}" "${1#*:}" "$@"; ` +
	`case $1 in "") exit 125;; esac; ` +
	`case $2 in *"$1") ;; *) exit 125;; esac; ` +
	`eval "${2%"$1"}" >/dev/null 2>&1 || exit 125; shift 3; exec "$@"`

// userShellReset is the program that sudo starts before the sh of userEnvWrapper under
// Cmd.User. It drops SHELLOPTS and BASHOPTS that the session of the user may carry, for
// example from pam_env: with noexec in SHELLOPTS the sh reads the script, runs nothing
// and exits 0, and the wrapper cannot see that from inside.
var userShellReset = []string{"env", "-u", "SHELLOPTS", "-u", "BASHOPTS"}

// managedNames are the variables that the sh changes at exec or accepts but does not
// export, which the check of the values in userStream cannot see: bash lowers SHLVL and
// sets _ for the program, and its associative arrays BASH_ALIASES and BASH_CMDS take a
// scalar and are never exported. They are refused under Cmd.User.
var managedNames = map[string]bool{
	"_": true, "BASH_ALIASES": true, "BASH_CMDS": true, "SHLVL": true,
}

// envName is the allowed form of a variable name in Cmd.Env.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Errors of a call that is refused before the start of the program.
var (
	errNoPath = errors.New("command path is required")
	// errEnvStdin is returned when the environment wrapper needs stdin that the caller
	// also wants to use: Cmd.Stdin with Run, the stream with Pipe.
	errEnvStdin   = errors.New("environment wrapper and stdin are both set")
	errPipeStream = errors.New("pipe takes stdin and stdout from the stream")
	// errEnvManaged is returned for a name that the shell of the wrapper manages.
	errEnvManaged = errors.New("variable name is managed by the shell")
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
	if c.User != "" {
		if err := CheckUser(c.User); err != nil {
			return invocation{}, err
		}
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
		wrapper := envWrapper
		if c.User != "" {
			if err := checkManaged(c.Env); err != nil {
				return invocation{}, err
			}
			wrapper = userEnvWrapper
		}
		inv.argv = append([]string{"sh", "-c", wrapper, "--"}, inv.argv...)
		if c.User != "" {
			inv.argv = append(slices.Clone(userShellReset), inv.argv...)
		}
		stream := exportLines(c.Env)
		if c.User != "" {
			stream = userStream(c.Env)
		}
		inv.stdin = strings.NewReader(stream)
		inv.env = nil
	}
	switch {
	case c.User != "":
		inv.argv = append([]string{"sudo", "-n", "-u", c.User, "--"}, inv.argv...)
	case c.Sudo:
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

// checkManaged refuses an entry whose name is in managedNames. Like checkEnv it names
// the entry by its index.
func checkManaged(env []string) error {
	for i, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if managedNames[name] {
			return fmt.Errorf("environment entry %d: %w", i, errEnvManaged)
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

// userStream renders checked entries as the stream of userEnvWrapper: a mark that is
// not in the lines, a colon, the lines and the mark. For every entry the lines export a
// probe value that differs from the value and require the sh to hold it, then export
// the value; after all the exports the lines require the sh to hold the last value of
// every name. The probe catches a variable whose value is computed, such as PIPESTATUS,
// that would hold the value by chance. A failed export or a different value ends with
// exit 125.
func userStream(env []string) string {
	last := map[string]int{}
	for i, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		last[name] = i
	}
	var set, check strings.Builder
	for i, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		probe := "probe"
		for probe == value {
			probe += "!"
		}
		set.WriteString(exportLine(name, probe) + holdLine(name, probe))
		set.WriteString(exportLine(name, value))
		if last[name] == i {
			check.WriteString(holdLine(name, value))
		}
	}
	lines := set.String() + check.String()
	mark := rand.Text()
	for strings.Contains(lines, mark) {
		mark = rand.Text()
	}
	return mark + ":" + lines + mark
}

// exportLine is the line of userStream that exports the value or ends with 125.
func exportLine(name, value string) string {
	return "export " + name + "=" + Quote(value) + " || exit 125\n"
}

// holdLine is the line of userStream that ends with 125 unless the variable holds the
// value.
func holdLine(name, value string) string {
	return "case $" + name + " in " + Quote(value) + ") ;; *) exit 125;; esac\n"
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
