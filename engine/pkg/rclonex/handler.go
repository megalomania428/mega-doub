// cspell:ignore rclonex

// Package rclonex is documented in rclonex.go.
package rclonex

import (
	"context"
	"log/slog"
	"strings"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"

	"github.com/megalomania428/mega-doub/pkg/mask"
)

// The msg and the fields of the records of rclone.
const (
	msgOutput      = "rclone output"
	keyRcloneLevel = "rclone_level"
	keyObject      = "object"
	keyText        = "text"
)

// attrObject is the attribute of a record of rclone with the object of the record.
const attrObject = "object"

// handler is the handler of the records of rclone for fs.SetLogger. It writes a record of
// rclone as the record rclone output to the logger of the session that the record
// belongs to, with the masks of that session, or to the base logger with the masks of all
// the sessions opened in the process when it belongs to none. The level is checked by
// the logger that gets the record, so Enabled always says yes, and rclone never calls
// WithAttrs and WithGroup, which return the handler as it is.
type handler struct{}

// Enabled implements slog.Handler.
func (handler) Enabled(context.Context, slog.Level) bool {
	return true
}

// Handle implements slog.Handler. The level of the record is converted to the level of
// mega-doub: debug stays debug, info and notice become info, warning becomes warn and the
// levels above it become error. The field rclone_level is the name of the level of rclone
// in lower case, not level, which every handler writes for the level of the record;
// object is the object of the record, left out when there is none or it is empty, and
// text is the message; the masks and the values of the address parameters access_token,
// refresh_token and token are replaced in object and text. The other attributes
// of rclone, such as objectType and fs, are not written.
func (handler) Handle(ctx context.Context, r slog.Record) error {
	var object, fsName string
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case attrObject:
			object = a.Value.String()
		case fs.LogFsKey:
			fsName = a.Value.String()
		}
		return true
	})
	logger, masks := route(ctx, fsName)
	level := outputLevel(r.Level)
	out := context.Background()
	if !logger.Enabled(out, level) {
		return nil
	}
	hide := func(s string) string {
		return mask.Apply(mask.ApplyParams(s), masks)
	}
	attrs := make([]slog.Attr, 0, 3)
	attrs = append(attrs, slog.String(keyRcloneLevel, levelName(r.Level)))
	if object != "" {
		attrs = append(attrs, slog.String(keyObject, hide(object)))
	}
	attrs = append(attrs, slog.String(keyText, hide(r.Message)))
	logger.LogAttrs(out, level, msgOutput, attrs...)
	return nil
}

// WithAttrs implements slog.Handler.
func (h handler) WithAttrs([]slog.Attr) slog.Handler {
	return h
}

// WithGroup implements slog.Handler.
func (h handler) WithGroup(string) slog.Handler {
	return h
}

// route returns the logger and the masks for a record of rclone with the context ctx and
// the attribute fs fsName, empty without one. The record belongs to the open session
// whose name is the stats group of ctx, else to the open session whose name is fsName,
// else to the only open session; else it belongs to no session. A record of the only
// open session gets the masks of all the sessions of the process: it may be a late record
// of a closed one. A nil ctx counts as one without a stats group: rclone itself passes
// context.Background instead of nil, but the handler does not rely on it.
func route(ctx context.Context, fsName string) (*slog.Logger, []string) {
	group := ""
	if ctx != nil {
		group, _ = accounting.StatsGroupFromContext(ctx)
	}
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	for _, name := range []string{group, fsName} {
		if s, ok := registry.sessions[name]; ok && name != "" {
			return s.logger, s.masks
		}
	}
	if len(registry.sessions) == 1 {
		var only *Session
		for _, s := range registry.sessions {
			only = s
		}
		return only.logger, registry.masks
	}
	return discardNil(registry.base), registry.masks
}

// outputLevel converts a level of rclone in slog to the level of the record rclone
// output.
func outputLevel(level slog.Level) slog.Level {
	switch {
	case level < slog.LevelInfo:
		return slog.LevelDebug
	case level < slog.LevelWarn:
		return slog.LevelInfo
	case level < slog.LevelError:
		return slog.LevelWarn
	}
	return slog.LevelError
}

// levelName is the name of the level of rclone in lower case, like notice, for a level of
// rclone in slog; a level that rclone does not have gets the name of slog in lower case.
func levelName(level slog.Level) string {
	for l := fs.LogLevelEmergency; l <= fs.LogLevelDebug; l++ {
		if fs.LogLevelToSlog(l) == level {
			return strings.ToLower(l.String())
		}
	}
	return strings.ToLower(level.String())
}
