// cspell:ignore dbconn pgconn

// Package pgconn is documented in pgconn.go.
package pgconn

import (
	"log/slog"

	"github.com/megalomania428/mega-doub/pkg/dbconn"
)

// outputMsg is the message of the records of the output of the programs.
const outputMsg = "postgres output"

// Output returns the function that writes a line of the stream of program to the record
// postgres output of log at level: args first, then the fields program, stream and
// line. A lines.Writer passes it the lines of the stream.
func Output(log *slog.Logger, level slog.Level, program, stream string,
	args ...any) func(line string) {
	return dbconn.Output(log, level, outputMsg, program, stream, args...)
}
