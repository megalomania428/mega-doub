// cspell:ignore duplicacy

// Package dup runs duplicacy inside the process of mega-doub: the bridge from the log of
// duplicacy to log/slog and the session that opens the storage of duplicacy.
package dup

import (
	"context"
	"log/slog"
	"slices"

	duplicacy "duplicacy.invalid/v3/src"

	"github.com/megalomania428/mega-doub/pkg/mask"
)

// The msg and the fields of the records of the bridge.
const (
	logMessage = "duplicacy"
	keyID      = "id"
	keyText    = "text"
)

// Option is an option of LogFunction.
type Option func(*options)

// options are the settings of LogFunction.
type options struct {
	masks []string
}

// WithMasks adds strings, such as the values of secrets, that LogFunction replaces with
// *** in the text of a record; an empty string masks nothing. The option keeps its own
// copy of values, and a repeated WithMasks adds its strings to the earlier ones.
func WithMasks(values ...string) Option {
	masks := slices.Clone(values)
	return func(o *options) {
		o.masks = append(o.masks, masks...)
	}
}

// LogFunction returns a value for duplicacy.LogFunction that writes every record of
// duplicacy to logger as a record with the msg duplicacy and the fields id, the log ID,
// left out when it is empty, and text, the message with the masks of WithMasks replaced.
// The levels DEBUG and TRACE of duplicacy become slog.LevelDebug, INFO becomes
// slog.LevelInfo, WARN becomes slog.LevelWarn and the others, the unknown ones included,
// become slog.LevelError. A nil logger discards the records and a nil option is skipped.
// The returned function is safe for concurrent use and does not panic; duplicacy itself
// panics with an Exception after it returns from a record above WARN.
func LogFunction(logger *slog.Logger, opts ...Option) func(int, string, string) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	masks := o.masks
	return func(level int, logID, message string) {
		ctx := context.Background()
		l := slogLevel(level)
		if !logger.Enabled(ctx, l) {
			return
		}
		attrs := make([]slog.Attr, 0, 2)
		if logID != "" {
			attrs = append(attrs, slog.String(keyID, logID))
		}
		attrs = append(attrs, slog.String(keyText, mask.Apply(message, masks)))
		logger.LogAttrs(ctx, l, logMessage, attrs...)
	}
}

// slogLevel converts a level of duplicacy to a level of slog.
func slogLevel(level int) slog.Level {
	switch level {
	case duplicacy.DEBUG, duplicacy.TRACE:
		return slog.LevelDebug
	case duplicacy.INFO:
		return slog.LevelInfo
	case duplicacy.WARN:
		return slog.LevelWarn
	}
	return slog.LevelError
}
