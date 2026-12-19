// cspell:ignore mongoexport mongox toollog

// Package mongox is documented in mongox.go.
package mongox

import (
	"context"
	"log/slog"
	"sync"

	toollog "github.com/mongodb/mongo-tools/common/log"
)

// configureOnce runs configure for the first call of Configure.
var configureOnce sync.Once

// Configure sends the global logger of mongo-tools to logger once for the process: only
// the first call takes effect, a nil logger discards the output. Call it before the
// first use of mongo-tools: until then mongo-tools writes its messages of the level
// Always to stderr.
//
// The writer of the global logger gets no level of a message, so every message is a
// record mongo output at level info with the field text. Configure sets the verbosity
// to Info while logger takes info records and to quiet otherwise, which leaves out the
// messages of the levels DebugLow and DebugHigh of the global logger.
//
// Other code can replace the verbosity later by calling SetVerbosity on the global
// logger, as the option parsing of mongoexport and main of mongodump do. The writer
// stays. The calling code restores the verbosity with SetVerbosity and its own
// implementation of VerbosityLevel. Verbosity 2 (-vv) lets DebugLow messages in as
// info records, verbosity 3 (-vvv) adds DebugHigh.
func Configure(logger *slog.Logger) {
	configureOnce.Do(func() { configure(logger) })
}

// configure sets the writer and the verbosity of the global logger of mongo-tools for
// logger, see Configure.
func configure(logger *slog.Logger) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	level := verbosity{level: toollog.Info}
	if !logger.Enabled(context.Background(), slog.LevelInfo) {
		level.quiet = true
	}
	toollog.SetWriter(newOutputWriter(logger, slog.LevelInfo))
	toollog.SetVerbosity(level)
}

// verbosity is the toollog.VerbosityLevel of the global logger of mongo-tools.
type verbosity struct {
	level int
	quiet bool
}

// Level returns the verbosity level.
func (v verbosity) Level() int {
	return v.level
}

// IsQuiet reports whether the logger writes nothing, even the messages of Always.
func (v verbosity) IsQuiet() bool {
	return v.quiet
}
