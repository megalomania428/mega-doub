// cspell:ignore dbconn

// Package dbconn is the part of the connection packages of the database sources that
// knows no database: the place of the programs, the kept version of the server and the
// records of the programs.
package dbconn

import (
	"context"
	"log/slog"
	"slices"
)

// Output returns the function that writes a line of the stream of program to the record
// msg of log at level: args first, then the fields program, stream and line.
func Output(log *slog.Logger, level slog.Level, msg, program, stream string,
	args ...any) func(line string) {
	fields := append(slices.Clip(args), "program", program, "stream", stream)
	return func(line string) {
		log.Log(context.Background(), level, msg,
			append(slices.Clip(fields), "line", line)...)
	}
}
