// Package units is documented in units.go.
package units

import (
	"fmt"
	"strconv"
	"strings"
)

// BudgetKind tells what the value of a Budget counts.
type BudgetKind int

const (
	// BudgetSize counts bytes, it is the zero kind.
	BudgetSize BudgetKind = iota
	// BudgetShare counts hundredths of a percent of the revision, 500 is 5%.
	BudgetShare
	// BudgetAll is the whole revision, written as -1.
	BudgetAll
)

// budgetSyntax is the form of a budget that the errors of ParseBudget ask for.
const budgetSyntax = "a size with an optional K, M, G or T suffix, a percentage " +
	"with at most two decimals, such as 5% or 0.5%, or -1"

// Budget is the amount of data to read: a size, a share of the revision or all of it.
type Budget struct {
	Kind BudgetKind
	// Value holds the bytes of BudgetSize and the hundredths of a percent of
	// BudgetShare, it is zero for BudgetAll.
	Value int64
}

// ParseBudget reads -1 as the whole revision, a number with at most two decimals and
// the suffix % as a share and anything else as a size of ParseSize. A zero budget and
// a share above 100% are valid here, the caller decides on them.
func ParseBudget(s string) (Budget, error) {
	if s == "-1" {
		return Budget{Kind: BudgetAll}, nil
	}
	number, share := strings.CutSuffix(s, "%")
	if !share {
		v, reason := size(s)
		if reason == "want "+sizeSyntax {
			reason = "want " + budgetSyntax
		}
		if reason != "" {
			return Budget{}, fmt.Errorf("invalid budget %q: %s", s, reason)
		}
		return Budget{Kind: BudgetSize, Value: v}, nil
	}
	whole, fraction, dot := strings.Cut(number, ".")
	if !digitsOnly(whole) || dot && (!digitsOnly(fraction) || len(fraction) > 2) {
		return Budget{}, fmt.Errorf("invalid budget %q: want %s", s, budgetSyntax)
	}
	hundredths := whole + fraction + strings.Repeat("0", 2-len(fraction))
	v, err := strconv.ParseInt(hundredths, 10, 64)
	if err != nil {
		return Budget{}, fmt.Errorf("invalid budget %q: the percentage is too large", s)
	}
	return Budget{Kind: BudgetShare, Value: v}, nil
}

// String writes the budget so that ParseBudget reads it back: -1, the share with its
// decimals without trailing zeros and the suffix %, or the size of FormatSize.
func (b Budget) String() string {
	switch b.Kind {
	case BudgetAll:
		return "-1"
	case BudgetShare:
		s := strconv.FormatInt(b.Value/100, 10)
		if rest := b.Value % 100; rest != 0 {
			s += strings.TrimRight(fmt.Sprintf(".%02d", rest), "0")
		}
		return s + "%"
	}
	return FormatSize(b.Value)
}
