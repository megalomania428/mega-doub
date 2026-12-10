// cspell:ignore bwlimit hhmm tpslimit

// Package rclone is documented in rclone.go.
package rclone

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rclone/rclone/fs"

	"github.com/megalomania428/mega-doub/pkg/config"
)

// The global options of rclone that limit the whole process.
const (
	flagBwLimit       = "bwlimit"
	flagTPSLimit      = "tpslimit"
	flagTPSLimitBurst = "tpslimit_burst"
)

// msgLimit is the warning of a limit that the sources set to different values, before
// the value of the process.
const msgLimit = "differs between rclone sources, the process uses "

// unlimited is the shown value of a limit that limits nothing.
const unlimited = "off"

// week is a Sunday midnight: a moment of a timetable is a time of this week.
var week = time.Date(2000, time.January, 2, 0, 0, 0, 0, time.UTC)

// Limits are the limits of rclone that all the sources of the process share, in the
// format of rclone; an empty value is not set.
type Limits struct {
	BwLimit       string
	TPSLimit      string
	TPSLimitBurst string
}

// setting is a value of a limit that a source sets.
type setting struct {
	// path is the absolute path of the flag.
	path string
	// shown is the value as rclone prints it, off for no limit.
	shown string
}

// ProcessLimits returns the smallest positive tpslimit, tpslimit_burst and bwlimit of
// all rclone sources. off, zero, an empty value and a source with flag problems take no
// part. Differing values get a warning at each flag.
func ProcessLimits(c *config.Config) (Limits, []config.Problem) {
	var (
		bwSettings, tpsSettings, burstSettings []setting
		tables                                 []fs.BwTimetable
		tps                                    float64
		burst                                  int
	)
	for i, t := range c.Targets {
		for j, s := range t.Sources {
			src, ok := s.(Config)
			if !ok || len(flagProblems(src.Flags)) > 0 {
				continue
			}
			prefix := fmt.Sprintf("targets[%d].sources[%d].flags.", i, j)
			if v := src.Flags[flagBwLimit]; v != "" {
				shown := unlimited
				if table := parsed[fs.BwTimetable](flagBwLimit, v); limits(table) {
					tables = append(tables, table)
					// The timetable alone, normalized as the value of the process.
					shown = exactTimetable(smallestTimetable([]fs.BwTimetable{table}))
				}
				bwSettings = append(bwSettings, setting{prefix + flagBwLimit, shown})
			}
			if v := src.Flags[flagTPSLimit]; v != "" {
				shown := unlimited
				if n := parsed[float64](flagTPSLimit, v); n > 0 {
					tps = smaller(tps, n)
					shown = strconv.FormatFloat(n, 'g', -1, 64)
				}
				tpsSettings = append(tpsSettings, setting{prefix + flagTPSLimit, shown})
			}
			if v := src.Flags[flagTPSLimitBurst]; v != "" {
				shown := unlimited
				if n := parsed[int](flagTPSLimitBurst, v); n > 0 {
					burst = smaller(burst, n)
					shown = strconv.Itoa(n)
				}
				burstSettings = append(burstSettings,
					setting{prefix + flagTPSLimitBurst, shown})
			}
		}
	}
	var l Limits
	if len(tables) > 0 {
		l.BwLimit = exactTimetable(smallestTimetable(tables))
	}
	if tps > 0 {
		l.TPSLimit = strconv.FormatFloat(tps, 'g', -1, 64)
	}
	if burst > 0 {
		l.TPSLimitBurst = strconv.Itoa(burst)
	}
	warnings := differing(bwSettings, l.BwLimit)
	warnings = append(warnings, differing(tpsSettings, l.TPSLimit)...)
	return l, append(warnings, differing(burstSettings, l.TPSLimitBurst)...)
}

// limitWarnings returns the warnings of ProcessLimits for config.RegisterWholeWarner.
func limitWarnings(c *config.Config) []config.Problem {
	_, warnings := ProcessLimits(c)
	return warnings
}

// parsed returns the value of a limit that flagProblems has checked; the zero value
// would only come from a value that fails to parse.
func parsed[T any](name, s string) T {
	v, err := parseFlag(name, s)
	if err != nil {
		var zero T
		return zero
	}
	value, _ := v.(T)
	return value
}

// smaller returns the smaller of the positive value n and the current value, which is
// zero before the first one.
func smaller[T cmp.Ordered](current, n T) T {
	var zero T
	if current == zero || n < current {
		return n
	}
	return current
}

// limits reports whether the timetable limits a direction at any of its moments.
func limits(table fs.BwTimetable) bool {
	return slices.ContainsFunc(table, func(slot fs.BwTimeSlot) bool {
		return slot.Bandwidth.IsSet()
	})
}

// moment is a time of the week of a slot of a timetable.
type moment struct {
	day, hhmm int
}

// smallestTimetable merges the timetables into one with the smallest positive value of
// each direction at each moment, off without one. A moment that repeats the previous
// values is dropped, the week being a cycle.
func smallestTimetable(tables []fs.BwTimetable) fs.BwTimetable {
	var moments []moment
	for _, table := range tables {
		for _, slot := range table {
			moments = append(moments, moment{slot.DayOfTheWeek, slot.HHMM})
		}
	}
	slices.SortFunc(moments, func(a, b moment) int {
		return cmp.Or(cmp.Compare(a.day, b.day), cmp.Compare(a.hhmm, b.hhmm))
	})
	moments = slices.Compact(moments)
	var result fs.BwTimetable
	for _, m := range moments {
		at := week.AddDate(0, 0, m.day).Add(time.Duration(m.hhmm/100)*time.Hour +
			time.Duration(m.hhmm%100)*time.Minute)
		pair := fs.BwPair{Tx: -1, Rx: -1}
		for _, table := range tables {
			inForce := table.LimitAt(at).Bandwidth
			pair.Tx = lower(pair.Tx, inForce.Tx)
			pair.Rx = lower(pair.Rx, inForce.Rx)
		}
		if n := len(result); n > 0 && result[n-1].Bandwidth == pair {
			continue
		}
		result = append(result, fs.BwTimeSlot{DayOfTheWeek: m.day, HHMM: m.hhmm,
			Bandwidth: pair})
	}
	if n := len(result); n > 1 && result[0].Bandwidth == result[n-1].Bandwidth {
		result = result[1:]
	}
	if len(result) == 1 {
		result[0].DayOfTheWeek, result[0].HHMM = 0, 0
	}
	return result
}

// exactTimetable formats the timetable as fs.BwTimetable.String does, but a size that
// String rounds is written as bytes, so that Set parses back the same value.
func exactTimetable(table fs.BwTimetable) string {
	var out strings.Builder
	bwOnly := len(table) == 1 && table[0].DayOfTheWeek == 0 && table[0].HHMM == 0
	for _, slot := range table {
		if out.Len() != 0 {
			out.WriteRune(' ')
		}
		if !bwOnly {
			_, _ = fmt.Fprintf(&out, "%s-%02d:%02d,",
				time.Weekday(slot.DayOfTheWeek).String()[:3], slot.HHMM/100, slot.HHMM%100)
		}
		out.WriteString(exactSize(slot.Bandwidth.Tx))
		if slot.Bandwidth.Rx != slot.Bandwidth.Tx {
			out.WriteRune(':')
			out.WriteString(exactSize(slot.Bandwidth.Rx))
		}
	}
	return out.String()
}

// exactSize returns the size as Set parses it back to the same value: the String of
// rclone with B after a bare number, or the number of bytes when String rounds.
func exactSize(x fs.SizeSuffix) string {
	s := x.String()
	var back fs.SizeSuffix
	if err := back.Set(s); err != nil || back != x {
		return strconv.FormatInt(int64(x), 10) + "B"
	}
	if last := s[len(s)-1]; last >= '0' && last <= '9' && s != "0" {
		s += "B"
	}
	return s
}

// lower returns the smaller positive one of the bandwidths a and b, -1 for off when
// neither is positive.
func lower(a, b fs.SizeSuffix) fs.SizeSuffix {
	switch {
	case b <= 0:
		return a
	case a <= 0 || b < a:
		return b
	}
	return a
}

// differing returns the warnings for all the settings of a limit when their values
// differ, with the value of the process or off without one.
func differing(settings []setting, process string) []config.Problem {
	if len(settings) < 2 || !slices.ContainsFunc(settings[1:], func(s setting) bool {
		return s.shown != settings[0].shown
	}) {
		return nil
	}
	if process == "" {
		process = unlimited
	}
	warnings := make([]config.Problem, 0, len(settings))
	for _, s := range settings {
		warnings = append(warnings, config.Problem{Path: s.path, Message: msgLimit + process})
	}
	return warnings
}
