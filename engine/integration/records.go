//go:build integration

// Package integration is documented in manifest.go.
package integration

import (
	"encoding/json"
	"errors"
	"os/exec"
	"testing"
)

// find returns the records with the message msg whose string fields have the values of
// match, as maps of the fields; an empty value also matches a record without the field.
func (r records) find(msg string, match map[string]string) []map[string]any {
	var found []map[string]any
	for _, rec := range r {
		if rec.msg != msg {
			continue
		}
		var fields map[string]any
		if json.Unmarshal(rec.raw, &fields) != nil {
			continue
		}
		if matches(fields, match) {
			found = append(found, fields)
		}
	}
	return found
}

// matches reports whether the string fields have the values of match; an empty value
// also matches a missing field.
func matches(fields map[string]any, match map[string]string) bool {
	for key, want := range match {
		value, present := fields[key]
		if !present && want == "" {
			continue
		}
		s, ok := value.(string)
		if !ok || s != want {
			return false
		}
	}
	return true
}

// exitCode returns the exit code of a finished run: 0 without an error, the code of an
// *exec.ExitError, which is -1 for a process that a signal has ended, and -1 otherwise.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

// wantRecord fails the test when recs have no record with the message msg and the
// fields of match.
func wantRecord(t *testing.T, recs records, msg string, match map[string]string) {
	t.Helper()
	if len(recs.find(msg, match)) == 0 {
		t.Errorf("no record %q with %v", msg, match)
	}
}
