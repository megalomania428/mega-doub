// cspell:ignore mongox

// Package mongox is documented in mongox.go.
package mongox

import (
	"context"
	"io"
	"log/slog"
	"strings"
)

// outputMessage is the message of a record with the output of mongo-tools.
const outputMessage = "mongo output"

// outputWriter turns the messages that a logger of mongo-tools writes into records
// outputMessage of its logger at its level.
type outputWriter struct {
	logger *slog.Logger
	level  slog.Level
}

// newOutputWriter returns the writer for a logger of mongo-tools that sends each of its
// messages to logger as one record outputMessage at level.
func newOutputWriter(logger *slog.Logger, level slog.Level) io.Writer {
	return &outputWriter{logger: logger, level: level}
}

// Write sends p, one message of a logger of mongo-tools in the form
// "<time>\t<text>\n", as one record with the field text: the text without the time in
// front of the first tab and without the line breaks at its end, so a message of
// several lines stays one record.
func (w *outputWriter) Write(p []byte) (int, error) {
	text := strings.TrimRight(string(p), "\r\n")
	if _, message, ok := strings.Cut(text, "\t"); ok {
		text = message
	}
	w.logger.LogAttrs(context.Background(), w.level, outputMessage,
		slog.String("text", text))
	return len(p), nil
}
