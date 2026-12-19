// cspell:ignore mongox toollog

// Package mongox is documented in mongox.go.
package mongox

import (
	"context"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"unicode"

	toollog "github.com/mongodb/mongo-tools/common/log"

	"github.com/megalomania428/mega-doub/pkg/mask"
)

// The fields of the records mongo output of an instance.
const (
	keyText = "text"
	keyItem = "item"
)

// mongoScheme matches the scheme of a MongoDB URI in any case.
var mongoScheme = regexp.MustCompile(`(?i)mongodb(?:\+srv)?://`)

// loggerOptions is the state that the options of NewLogger fill. It is not named
// options: a test file of the package imports a package of that name.
type loggerOptions struct {
	masks []string
	item  string
}

// Option sets a part of the state of the logger that NewLogger returns.
type Option func(*loggerOptions)

// WithMasks adds literal strings that the logger replaces with *** in the text and the
// item of every record. It copies values when made; repeated calls add up, and an empty
// string masks nothing.
//
// The source passes every literal form of a secret that can occur apart from a URI,
// such as the password and its percent-encoded form.
func WithMasks(values ...string) Option {
	masks := slices.Clone(values)
	return func(o *loggerOptions) {
		o.masks = append(o.masks, masks...)
	}
}

// WithItem sets the name of the database that the instance dumps as the field item of
// every record. A later WithItem replaces the name, and an empty name drops the field.
func WithItem(name string) Option {
	return func(o *loggerOptions) {
		o.item = name
	}
}

// NewLogger returns the logger of one MongoDump or MongoExport instance. Each record
// goes to logger as the record mongo output with the field text and, with WithItem, the
// field item. The fields of logger stay.
//
// Always and Info records are at info, DebugLow and DebugHigh records are at debug. The
// verbosity is fixed once: DebugHigh if logger takes debug, Info if it takes info, else
// quiet. A nil logger discards the records.
//
// A record stays one record whatever its lines are; the line breaks at its end are cut.
// Every MongoDB URI, mongodb:// or mongodb+srv:// in any case, is hidden whole up to the
// next white space, in the text and in the item.
//
// Do not change the settings of the returned logger after it goes to the consumer. The
// global logger of mongo-tools stays as it is.
func NewLogger(logger *slog.Logger, opts ...Option) *toollog.ToolLogger {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	var o loggerOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	tl := toollog.NewToolLogger(loggerVerbosity(logger))
	sink := &instanceSink{logger: logger, masks: o.masks, item: o.item}
	tl.SetGravesSink(sink.write)
	return tl
}

// loggerVerbosity returns the verbosity of the instance logger for logger.
func loggerVerbosity(logger *slog.Logger) verbosity {
	ctx := context.Background()
	if logger.Enabled(ctx, slog.LevelDebug) {
		return verbosity{level: toollog.DebugHigh}
	}
	if logger.Enabled(ctx, slog.LevelInfo) {
		return verbosity{level: toollog.Info}
	}
	return verbosity{quiet: true}
}

// instanceSink writes the records of one instance to its logger.
type instanceSink struct {
	logger *slog.Logger
	masks  []string
	item   string
}

// write is the sink of the instance logger: it gets a record that the verbosity let
// through and writes it as one record mongo output.
func (s *instanceSink) write(minVerb int, msg string) {
	level := slog.LevelDebug
	if minVerb <= toollog.Info {
		level = slog.LevelInfo
	}
	ctx := context.Background()
	if !s.logger.Enabled(ctx, level) {
		return
	}
	text := strings.TrimRight(s.hide(msg), "\r\n")
	attrs := make([]slog.Attr, 0, 2)
	attrs = append(attrs, slog.String(keyText, text))
	if s.item != "" {
		attrs = append(attrs, slog.String(keyItem, s.hide(s.item)))
	}
	s.logger.LogAttrs(ctx, level, outputMessage, attrs...)
}

// hide replaces the masks of the instance and the MongoDB URIs of text in text.
func (s *instanceSink) hide(text string) string {
	return mask.Apply(text, slices.Concat(s.masks, mongoURIs(text)))
}

// mongoURIs returns the distinct fragments of text that start with a scheme of a
// MongoDB URI and end before the next white space or at the end of text.
func mongoURIs(text string) []string {
	var found []string
	for pos := 0; pos < len(text); {
		loc := mongoScheme.FindStringIndex(text[pos:])
		if loc == nil {
			break
		}
		start, end := pos+loc[0], pos+loc[1]
		if n := strings.IndexFunc(text[end:], unicode.IsSpace); n >= 0 {
			end += n
		} else {
			end = len(text)
		}
		if uri := text[start:end]; !slices.Contains(found, uri) {
			found = append(found, uri)
		}
		pos = end
	}
	return found
}
