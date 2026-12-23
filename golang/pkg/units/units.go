// Package units parses human readable sizes and budgets.
package units

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

const sizeSyntax = "digits with an optional K, M, G or T suffix"

// ParseSize converts a decimal size with an optional K, M, G or T suffix to bytes.
// Suffixes are case insensitive and multiply the number by powers of 1024.
func ParseSize(s string) (int64, error) {
	v, reason := size(s)
	if reason != "" {
		return 0, fmt.Errorf("invalid size %q: %s", s, reason)
	}
	return v, nil
}

// size converts s as ParseSize does and returns the reason of a failure instead of an
// error, so that ParseBudget names the value once in its own error.
func size(s string) (int64, string) {
	digits, shift := s, 0
	if n := len(s); n > 0 {
		switch s[n-1] {
		case 'k', 'K':
			shift = 10
		case 'm', 'M':
			shift = 20
		case 'g', 'G':
			shift = 30
		case 't', 'T':
			shift = 40
		}
		if shift > 0 {
			digits = s[:n-1]
		}
	}
	if !digitsOnly(digits) {
		return 0, "want " + sizeSyntax
	}
	v, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || v > math.MaxInt64>>shift {
		return 0, fmt.Sprintf("exceeds %d bytes", int64(math.MaxInt64))
	}
	return v << shift, ""
}

// digitsOnly tells whether s is one or more ASCII digits.
func digitsOnly(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// FormatSize writes n with the largest K, M, G or T suffix that divides it exactly,
// so ParseSize of the result returns a non-negative n again.
func FormatSize(n int64) string {
	for _, unit := range []struct {
		suffix string
		shift  uint
	}{{"T", 40}, {"G", 30}, {"M", 20}, {"K", 10}} {
		if n != 0 && n%(1<<unit.shift) == 0 {
			return strconv.FormatInt(n>>unit.shift, 10) + unit.suffix
		}
	}
	return strconv.FormatInt(n, 10)
}
