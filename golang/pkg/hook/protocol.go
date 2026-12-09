// Package hook is documented in hook.go.
package hook

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
)

// commandPrefix starts a line of stdout that is a command to mega-doub.
var commandPrefix = "::" + project.Name + "::"

// lineLimit is the longest line of hook output in a record and the longest command line
// with its prefix.
const lineLimit = 4096

// defaultHoldLimit bounds the bytes of stderr lines that an attempt holds until its
// program ends.
const defaultHoldLimit = 1 << 20

// Streams of a hook, the values of the stream field of hook output.
const (
	streamStdout = "stdout"
	streamStderr = "stderr"
)

// Commands of the protocol of stdout.
const (
	commandSet        = "set"
	commandMask       = "mask"
	commandWarn       = "warn"
	commandSkip       = "skip"
	commandRenewEvery = "renew-every"
)

// commandPhases lists the phases that take a command; a command missing here is unknown.
var commandPhases = map[string][]string{
	commandSet:        {PhasePre, PhaseRenew},
	commandMask:       {PhasePre, PhaseRenew, PhasePost, PhaseRecovery},
	commandWarn:       {PhasePre, PhaseRenew, PhasePost, PhaseRecovery},
	commandSkip:       {PhasePre},
	commandRenewEvery: {PhasePre},
}

// errEmpty rejects a command without its argument.
var errEmpty = errors.New("empty argument")

// lineWriter splits the writes of one stream of an attempt into lines. A line keeps at
// most readLimit bytes; the rest of it up to the line feed is dropped unread.
type lineWriter struct {
	attempt *attempt
	stream  string
	buf     []byte
	cut     bool
	// cr holds a carriage return that ends the data so far: before a line feed it is
	// part of the line break, so it neither takes room nor counts to the length.
	cr bool
}

// Write implements io.Writer. It never fails, so the program is not stopped by it.
func (w *lineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			w.add(p)
			return n, nil
		}
		w.add(p[:i])
		w.flush()
		p = p[i+1:]
	}
}

// add keeps the part of chunk that fits the read limit of the line. A line that was cut
// stays as it is up to its line feed: a limit that grew with a new mask must not join a
// piece to the end of a line that lost its middle.
func (w *lineWriter) add(chunk []byte) {
	if w.cut || len(chunk) == 0 {
		return
	}
	if w.cr {
		w.cr = false
		w.put([]byte{'\r'})
		if w.cut {
			return
		}
	}
	if chunk[len(chunk)-1] == '\r' {
		w.cr = true
		chunk = chunk[:len(chunk)-1]
	}
	w.put(chunk)
}

// put appends the part of chunk that fits the read limit and marks the line as cut when
// something does not.
func (w *lineWriter) put(chunk []byte) {
	room := max(w.attempt.guard.readLimit()-len(w.buf), 0)
	if len(chunk) > room {
		w.cut = true
		chunk = chunk[:room]
	}
	w.buf = append(w.buf, chunk...)
}

// flush hands the line to the attempt and starts the next one. A carriage return that
// ends the line is dropped with the line feed.
func (w *lineWriter) flush() {
	w.attempt.handle(w)
	w.buf = w.buf[:0]
	w.cut = false
	w.cr = false
}

// finish hands the last line without a line feed, if there is one.
func (w *lineWriter) finish() {
	if len(w.buf) > 0 || w.cut || w.cr {
		w.flush()
	}
}

// handle takes one line of w: a command or a record of hook output on stdout, a held
// line on stderr.
func (a *attempt) handle(w *lineWriter) {
	line := string(w.buf)
	if w.stream == streamStderr {
		a.hold(outLine{text: line, cut: w.cut})
		return
	}
	a.lines++
	if strings.HasPrefix(line, commandPrefix) {
		a.command(line, w.cut)
		return
	}
	a.output(streamStdout, outLine{text: line, cut: w.cut})
}

// outLine is a line of hook output; cut tells that it lost its end at the read limit.
type outLine struct {
	text string
	cut  bool
}

// size is the part of the hold limit that the line takes: its bytes and the line feed.
func (l outLine) size() int {
	return len(l.text) + 1
}

// hold keeps a line of stderr until the program ends. The transport reads stdout and
// stderr apart, so a mask that stdout declares may come after a line of stderr with the
// value.
//
// Over the hold limit the oldest held lines are written at once with the masks known at
// that moment.
func (a *attempt) hold(l outLine) {
	a.held = append(a.held, l)
	a.heldBytes += l.size()
	for a.heldBytes > a.guard.holdLimit {
		a.output(streamStderr, a.held[0])
		a.heldBytes -= a.held[0].size()
		// The cell stays in the array behind the slice, so it must not keep the text.
		a.held[0] = outLine{}
		a.held = a.held[1:]
	}
}

// writeHeld writes the held lines of stderr with the masks known when the program ends.
func (a *attempt) writeHeld() {
	for _, l := range a.held {
		a.output(streamStderr, l)
	}
	a.held, a.heldBytes = nil, 0
}

// output writes the line of stream as hook output with the masks in force, cut to
// lineLimit. A line cut at the read limit loses the rune that the cut split, after its
// end was masked.
func (a *attempt) output(stream string, l outLine) {
	text := a.guard.hide(l.text, l.cut)
	if l.cut {
		text = dropPartialRune(text)
	}
	text = truncate(text, lineLimit)
	a.guard.logger.Info("hook output", "phase", a.call.phase, "stream", stream, "line", text)
}

// command runs one command line; cut means that the line was longer than the read limit.
//
// After the first failed command only mask still works, so a value hidden later in the
// output stays hidden. The attempt fails with the first error.
//
// No text of the output gets into the error: it has only the name of a known command
// and a constant reason.
func (a *attempt) command(line string, cut bool) {
	name, arg, _ := strings.Cut(strings.TrimPrefix(line, commandPrefix), " ")
	long := cut || len(line) > lineLimit
	if a.protoErr != nil {
		if name == commandMask && arg != "" && !long {
			a.guard.addMask(arg)
		}
		return
	}
	if commandPhases[name] == nil {
		a.protoErr = fmt.Errorf("stdout line %d: unknown command", a.lines)
		return
	}
	var err error
	switch {
	case long:
		err = fmt.Errorf("line is longer than %d bytes", lineLimit)
	case !slices.Contains(commandPhases[name], a.call.phase):
		err = fmt.Errorf("not allowed in phase %s", a.call.phase)
	default:
		err = a.apply(name, arg)
	}
	if err != nil {
		a.protoErr = fmt.Errorf("stdout line %d: command %q: %w", a.lines, name, err)
	}
}

// apply runs a known command name allowed in the phase with its argument arg.
func (a *attempt) apply(name, arg string) error {
	if name != commandSet && arg == "" {
		return errEmpty
	}
	switch name {
	case commandSet:
		key, value, ok := strings.Cut(arg, "=")
		if !ok {
			return errors.New("invalid argument")
		}
		if err := nameProblem(key); err != nil {
			return err
		}
		if strings.ContainsRune(value, 0) {
			return errors.New("invalid variable value")
		}
		a.vars[key] = value
	case commandMask:
		a.guard.addMask(arg)
	case commandWarn:
		a.guard.warn(a.call.phase, arg)
	case commandSkip:
		a.skipped, a.skipReason = true, arg
	case commandRenewEvery:
		d, err := time.ParseDuration(arg)
		if err != nil {
			return errors.New("invalid duration")
		}
		if d <= 0 {
			return errors.New("non-positive duration")
		}
		a.renewEvery = d
	}
	return nil
}
