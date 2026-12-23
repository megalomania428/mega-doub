// Package config is documented in config.go.
package config

import (
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/units"
)

// Duration is a time.Duration written with units, such as 30s or 12h.
type Duration time.Duration

// UnmarshalYAML parses the duration with time.ParseDuration, so a bare number other
// than 0 is rejected.
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	var s string
	if err := node.Load(&s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return errors.New("invalid duration: want a number with a unit, such as 30s")
	}
	*d = Duration(v)
	return nil
}

// MarshalYAML writes the duration as time.Duration.String does.
func (d Duration) MarshalYAML() (any, error) {
	return time.Duration(d).String(), nil
}

// Size is a number of bytes written with an optional K, M, G or T suffix.
type Size int64

// UnmarshalYAML parses the size with units.ParseSize, a bare integer is bytes.
func (s *Size) UnmarshalYAML(node *yaml.Node) error {
	var text string
	if err := node.Load(&text); err != nil {
		return err
	}
	v, err := units.ParseSize(text)
	if err != nil {
		return valueError(err, text)
	}
	*s = Size(v)
	return nil
}

// MarshalYAML writes the size as the string of units.FormatSize, so a size without a
// suffix, such as '100', is quoted and is read back the same way.
func (s Size) MarshalYAML() (any, error) {
	return units.FormatSize(int64(s)), nil
}

// Budget is the amount of data of a test restore: a size with an optional K, M, G or T
// suffix, a share of the revision in percent with at most two decimals or -1 for the
// whole revision.
type Budget units.Budget

// UnmarshalYAML parses the budget with units.ParseBudget, a bare integer is bytes.
func (b *Budget) UnmarshalYAML(node *yaml.Node) error {
	var text string
	if err := node.Load(&text); err != nil {
		return err
	}
	v, err := units.ParseBudget(text)
	if err != nil {
		return valueError(err, text)
	}
	*b = Budget(v)
	return nil
}

// MarshalYAML writes the budget as a string, so that -1 and a size without a suffix,
// such as '100', are quoted and are read back the same way.
func (b Budget) MarshalYAML() (any, error) {
	return units.Budget(b).String(), nil
}

// String returns the budget in the form of units.Budget.String, so that logs and
// messages print it as it is written in the file.
func (b Budget) String() string {
	return units.Budget(b).String()
}

// LogLevel is a log level name accepted by logging.ParseLevel.
type LogLevel string

// UnmarshalYAML accepts only the names known to logging.ParseLevel.
func (l *LogLevel) UnmarshalYAML(node *yaml.Node) error {
	var s string
	if err := node.Load(&s); err != nil {
		return err
	}
	if _, err := logging.ParseLevel(s); err != nil {
		return valueError(err, s)
	}
	*l = LogLevel(s)
	return nil
}

// Level returns the slog level of the name.
func (l LogLevel) Level() slog.Level {
	level, _ := logging.ParseLevel(string(l))
	return level
}

// LogFormat is a log format name accepted by logging.ParseFormat.
type LogFormat string

// UnmarshalYAML accepts only the names known to logging.ParseFormat.
func (f *LogFormat) UnmarshalYAML(node *yaml.Node) error {
	var s string
	if err := node.Load(&s); err != nil {
		return err
	}
	if _, err := logging.ParseFormat(s); err != nil {
		return valueError(err, s)
	}
	*f = LogFormat(s)
	return nil
}

// Format returns the logging format of the name.
func (f LogFormat) Format() logging.Format {
	return logging.Format(f)
}

// ProgressElements are the names of the elements of the progress bar of backup:
// bytes, elapsed, rate, bar, percent and eta; Validate checks them.
type ProgressElements []string

// UnmarshalYAML accepts a list of strings only, a null element is kept in its place
// as an empty string that Validate rejects, so a string, such as the former auto,
// always or never, is an error that asks for a list; the error names no value.
func (p *ProgressElements) UnmarshalYAML(node *yaml.Node) error {
	var names []*string
	if err := node.Load(&names); err != nil {
		return errors.New("invalid progress: want a list of " +
			strings.Join(progressElements, ", "))
	}
	*p = make(ProgressElements, len(names))
	for i, name := range names {
		if name != nil {
			(*p)[i] = *name
		}
	}
	return nil
}

// valueError drops the value quoted with %q from an error of a parser: values of the
// configuration stay out of messages.
func valueError(err error, value string) error {
	return errors.New(strings.Replace(err.Error(), " "+strconv.Quote(value), "", 1))
}
