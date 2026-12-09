// cspell:ignore pgconn

// Package pgconn is documented in pgconn.go.
package pgconn

import (
	"context"
	"log/slog"
	"slices"
)

// Output returns the function that writes a line of the stream of program to the record
// postgres output of log at level: args first, then the fields program, stream and
// line. A lines.Writer passes it the lines of the stream.
func Output(log *slog.Logger, level slog.Level, program, stream string,
	args ...any) func(line string) {
	fields := append(slices.Clip(args), "program", program, "stream", stream)
	return func(line string) {
		log.Log(context.Background(), level, "postgres output",
			append(slices.Clip(fields), "line", line)...)
	}
}
