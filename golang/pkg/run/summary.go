// Package run is documented in run.go.
package run

import "github.com/megalomania428/mega-doub/pkg/source"

// State is the outcome of a target or a source.
type State string

// States of targets and sources.
const (
	StateOK      State = "ok"
	StateFailed  State = "failed"
	StateSkipped State = "skipped"
	// StateInterrupted means that the cancellation of the collection context stopped the
	// target or source or kept it from starting.
	StateInterrupted State = "interrupted"
)

// Summary is the outcome of a collection.
type Summary struct {
	RunID   string
	Targets []TargetResult
	// interrupted is set when the collection context ended during the collection.
	interrupted bool
}

// TargetResult is the outcome of a target and of its sources in the configuration order.
type TargetResult struct {
	Name    string
	State   State
	Sources []SourceResult
}

// SourceResult is the outcome of a source. Only a source in StateOK has the numbers,
// warnings and artifacts of its report.
type SourceResult struct {
	ID       string
	State    State
	Bytes    int64
	Files    int64
	Warnings []string // masked
	// Artifacts have paths relative to copy_dir.
	Artifacts []source.Artifact
}

// Failed reports whether at least one target or source failed.
func (s *Summary) Failed() bool {
	for _, t := range s.Targets {
		if t.State == StateFailed {
			return true
		}
		for _, src := range t.Sources {
			if src.State == StateFailed {
				return true
			}
		}
	}
	return false
}

// Interrupted reports whether the collection context was canceled during the collection.
func (s *Summary) Interrupted() bool {
	return s.interrupted
}

// sources returns the number of sources of all targets.
func (s *Summary) sources() int {
	n := 0
	for _, t := range s.Targets {
		n += len(t.Sources)
	}
	return n
}

// count returns the number of sources in state.
func (s *Summary) count(state State) int {
	n := 0
	for _, t := range s.Targets {
		for _, src := range t.Sources {
			if src.State == state {
				n++
			}
		}
	}
	return n
}
