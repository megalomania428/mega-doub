// Package hook runs the hooks of a target or a source and the freezer of a source and
// guards the freeze window that lies between pre or Freeze and Thaw or post.
package hook

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
)

// Places to run a hook, the values of Hook.RunOn.
const (
	RunOnTarget = "target"
	RunOnLocal  = "local"
)

// Phases of a hook, the values of MEGA_DOUB_PHASE.
const (
	PhasePre      = "pre"
	PhaseRenew    = "renew"
	PhasePost     = "post"
	PhaseRecovery = "recovery"
)

// defaultTimeout limits one attempt of a hook without Timeout.
const defaultTimeout = 60 * time.Second

// envPrefix starts the names of the variables that mega-doub sets itself.
var envPrefix = project.EnvPrefix

// envName matches a name that the environment wrapper of the transport accepts.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Hook is one program that runs around the collection of a target or a source.
type Hook struct {
	// Command is the program and its arguments, run without a shell.
	Command []string
	// Timeout limits one attempt; zero means 60 s.
	Timeout time.Duration
	// Retries is the number of attempts after the first failed one.
	Retries int
	// RunOn is RunOnTarget, also meant by an empty value, or RunOnLocal.
	RunOn string
	// Sudo runs the program as sudo -n -- <command>.
	Sudo bool
	// Env names the variables of mega-doub given to a hook that may not inherit the
	// environment of mega-doub: one on a transport of the ssh kind or under Sudo.
	//
	// Under Sudo the policy of sudo (env_reset) clears the environment, not the package.
	// A variable that mega-doub does not have is skipped.
	Env []string
	// Every is the interval of a renew hook from the configuration, zero for none; the
	// other phases do not read it.
	Every time.Duration
}

// validate reports the first problem of h.
func (h Hook) validate() error {
	if len(h.Command) == 0 || h.Command[0] == "" {
		return errors.New("command is required")
	}
	if h.Timeout < 0 {
		return fmt.Errorf("timeout %s is negative", h.Timeout)
	}
	if h.Retries < 0 {
		return fmt.Errorf("retries %d is negative", h.Retries)
	}
	if h.RunOn != "" && h.RunOn != RunOnTarget && h.RunOn != RunOnLocal {
		return fmt.Errorf("run_on %q is neither %s nor %s", h.RunOn, RunOnTarget, RunOnLocal)
	}
	for _, name := range h.Env {
		if err := checkName(name); err != nil {
			return fmt.Errorf("env: %w", err)
		}
	}
	return nil
}

// timeout returns the limit of one attempt of h.
func (h Hook) timeout() time.Duration {
	if h.Timeout == 0 {
		return defaultTimeout
	}
	return h.Timeout
}

// Problems of a variable name; their text leaves out the name, which may come from the
// output of a hook.
var (
	errVarName     = errors.New("invalid variable name")
	errVarReserved = errors.New("reserved variable name")
)

// nameProblem returns errVarName for a name that is not a variable name, errVarReserved
// for one that takes the prefix of the variables of mega-doub and nil for a good one.
func nameProblem(name string) error {
	if !envName.MatchString(name) {
		return errVarName
	}
	if strings.HasPrefix(name, envPrefix) {
		return errVarReserved
	}
	return nil
}

// checkName reports a name of the configuration that nameProblem rejects.
func checkName(name string) error {
	switch err := nameProblem(name); {
	case errors.Is(err, errVarName):
		return fmt.Errorf("%q is not a variable name", name)
	case err != nil:
		return fmt.Errorf("%q has the reserved prefix %s", name, envPrefix)
	}
	return nil
}
