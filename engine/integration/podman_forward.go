//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore mkfifo

import (
	"fmt"
	"path/filepath"
	"strings"
)

// commMax is the most bytes of the command name of a process in /proc/<pid>/comm.
const commMax = 15

// forwardArgs returns the lines of the script of w with forwardDir that create the
// directory d of the wrapper under forwardDir with the FIFO hold and put before the
// program the sh of the container that writes its PID into d/pid and executes the
// program in its place. The modes are explicit, whatever the umask of the caller, such
// as 077 of the wrapper of a password: the user of the container is another one.
func (w envWrapper) forwardArgs() string {
	return fmt.Sprintf("d=$(mktemp -d %s) && chmod 777 \"$d\" && "+
		"mkfifo -m 666 \"$d/hold\" || exit %d\n",
		shellQuote(filepath.Join(w.forwardDir, "wrapper.XXXXXXXXXX")), wrapperFailed) +
		"set -- \"$@\" sh -c 'echo \"$$\" > \"$0/pid\" && exec \"$@\"' \"$d\"\n"
}

// forwardRun returns the end of the script of w with forwardDir, after forwardArgs: it
// runs podman exec -i in the background instead of exec and passes TERM, INT and HUP to
// the PID of program in container as the same signal. The first signal also starts a
// detached sh in the container that reads the FIFO hold, which the wrapper holds open on
// descriptor 9: when the wrapper ends, such as by SIGKILL of the transport killDelay
// after SIGTERM, the sh kills the program, if the PID still has its command name. So the
// program ends as it would end in the group of the transport. After a signal the wrapper
// waits for the end of the program in the container even when podman exec has ended, as
// TERM of the group ends it. A signal before the start of podman waits in q. The
// descriptors of the wrapper are 8 and 9, so with fds at most 5 descriptors of the
// caller, 3 to 7, go into the container.
func (w envWrapper) forwardRun(container, program string) string {
	comm := filepath.Base(program)
	if len(comm) > commMax {
		comm = comm[:commMax]
	}
	execArgs := shellQuote(w.podman) + " exec"
	if w.user != "" {
		execArgs += " --user " + shellQuote(w.user)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "exec 9<>\"$d/hold\" 8<&0 || exit %d\n", wrapperFailed)
	b.WriteString("p= c= q= k=\nfwd() {\n" +
		"\tif [ -z \"$c\" ]; then\n\t\tq=$1\n\t\treturn 0\n\tfi\n" +
		"\twhile [ -z \"$p\" ]; do\n" +
		"\t\tp=$(cat \"$d/pid\" 2>/dev/null)\n" +
		"\t\t[ -n \"$p\" ] || kill -0 \"$c\" 2>/dev/null || return 0\n" +
		"\t\t[ -n \"$p\" ] || sleep 0.1\n\tdone\n" +
		"\tif [ -z \"$k\" ]; then\n\t\tk=1\n")
	fmt.Fprintf(&b, "\t\t%s -d %s sh -c %s \"$d\" \"$p\" %s >/dev/null 2>&1 9>&-\n",
		execArgs, shellQuote(container), shellQuote(`cat "$0/hold" >/dev/null && `+
			`[ "$(cat "/proc/$1/comm" 2>/dev/null)" = "$2" ] && kill -KILL "$1"`),
		shellQuote(comm))
	b.WriteString("\tfi\n")
	fmt.Fprintf(&b, "\t%s %s sh -c %s \"$1\" \"$p\" >/dev/null 2>&1 9>&-\n}\n", execArgs,
		shellQuote(container), shellQuote(`kill -"$0" "$1"`))
	b.WriteString("trap 'fwd TERM' TERM\ntrap 'fwd INT' INT\ntrap 'fwd HUP' HUP\n")
	fmt.Fprintf(&b, "%s exec -i \"$@\" <&8 8<&- 9>&- &\n", shellQuote(w.podman))
	b.WriteString("c=$!\nexec 8<&-\n[ -z \"$q\" ] || fwd \"$q\"\n" +
		"while :; do\n\twait \"$c\"\n\tr=$?\n\tkill -0 \"$c\" 2>/dev/null || break\ndone\n")
	// The program is gone only when the check in the container exits with 3: a failure
	// of podman exec keeps the poll, so the KILL waits for killDelay of the transport.
	fmt.Fprintf(&b, "while [ -n \"$k\" ]; do\n\t%s %s sh -c %s \"$p\" %s "+
		">/dev/null 2>&1 9>&-\n\t[ $? -ne 3 ] || break\n\tsleep 0.1\ndone\n", execArgs,
		shellQuote(container),
		shellQuote(`[ "$(cat "/proc/$0/comm" 2>/dev/null)" = "$1" ] || exit 3`),
		shellQuote(comm))
	b.WriteString("rm -rf -- \"$d\"\nexit \"$r\"\n")
	return b.String()
}
