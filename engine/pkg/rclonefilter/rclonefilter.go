// Package rclonefilter checks the filter rules of rclone in the syntaxes rclone and
// regexp and builds the filter of rclone from them.
package rclonefilter

import (
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"strings"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/filter"
)

// Syntax is the syntax of the patterns of the rules.
type Syntax string

const (
	// SyntaxRclone passes the pattern to rclone as it is.
	SyntaxRclone Syntax = "rclone"
	// SyntaxRegexp searches the regular expression of Go anywhere in the path of a file.
	// Its rules never exclude a directory, so rclone walks all of them.
	SyntaxRegexp Syntax = "regexp"
)

const (
	msgForm  = `must be "+ <pattern>", "- <pattern>" or "!"`
	msgSpace = "the sign must be followed by exactly one space"
	msgEmpty = "the pattern must not be empty"
	msgClear = `"!" must have nothing after it`
)

// msgRegexpBraces replaces the error of rclone, which quotes the whole regexp rclone
// makes of the glob instead of the expression in {{}}.
const msgRegexpBraces = "invalid regexp in {{}}"

const msgRegexpRclone = "rclone can't take the regexp"

// Problem is the problem of one rule.
type Problem struct {
	// Index is the index of the rule in the rules.
	Index   int
	Message string
}

// Option is an option of New.
type Option func(*options)

type options struct {
	deleteExcluded bool
	// flags are the options of the block filter of WithFlags by name.
	flags map[string]string
}

// WithDeleteExcluded sets delete_excluded of the filter: the sync of rclone deletes the
// excluded files in the destination.
func WithDeleteExcluded(on bool) Option {
	return func(o *options) { o.deleteExcluded = on }
}

// adder adds the rule of the right form to the filter and returns the problem of the
// rule or "".
type adder func(f *filter.Filter, rule string) string

// Check checks the rules in their order and returns the problems of the wrong rules.
// The error is only for an unknown syntax.
func Check(s Syntax, rules []string) ([]Problem, error) {
	_, problems, err := options{}.build(s, rules)
	return problems, err
}

// New builds the filter of rclone from the rules. The options of the filter are the
// defaults of rclone with delete_excluded and the flags of WithFlags over them; no rules
// give a filter that takes all.
func New(s Syntax, rules []string, opts ...Option) (*filter.Filter, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	f, problems, err := o.build(s, rules)
	if err != nil {
		return nil, err
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("filter rule %d: %s", problems[0].Index, problems[0].Message)
	}
	return f, nil
}

// build returns the filter even with problems, and New drops it then: rclone may keep a
// part of a wrong rule in it.
func (o options) build(s Syntax, rules []string) (*filter.Filter, []Problem, error) {
	var add adder
	switch s {
	case SyntaxRclone:
		add = addGlob
	case SyntaxRegexp:
		add = addRegexp
	default:
		return nil, nil, fmt.Errorf("unknown filter syntax %q", string(s))
	}
	// rclone takes the zero ages for limits, so the defaults are set here.
	opts := filter.Options{
		MinAge:  fs.DurationOff,
		MaxAge:  fs.DurationOff,
		MinSize: -1,
		MaxSize: -1,
	}
	if err := o.apply(&opts); err != nil {
		return nil, nil, err
	}
	f, err := filter.NewFilter(&opts)
	if err != nil {
		return nil, nil, err
	}
	var problems []Problem
	for i, rule := range rules {
		msg := checkForm(rule)
		switch {
		case msg != "":
		case rule == "!":
			f.Clear()
		default:
			msg = add(f, rule)
		}
		if msg != "" {
			problems = append(problems, Problem{Index: i, Message: msg})
		}
	}
	return f, problems, nil
}

// checkForm returns the problem of the form of the rule or "". AddRule of rclone takes an
// empty pattern and the spaces after the sign into the pattern.
func checkForm(rule string) string {
	switch {
	case rule == "!":
		return ""
	case strings.HasPrefix(rule, "!"):
		return msgClear
	case !strings.HasPrefix(rule, "+") && !strings.HasPrefix(rule, "-"):
		return msgForm
	}
	pattern, ok := strings.CutPrefix(rule[1:], " ")
	switch {
	case !ok || strings.HasPrefix(pattern, " "):
		return msgSpace
	case pattern == "":
		return msgEmpty
	}
	return ""
}

// addGlob adds the rule of the syntax rclone. GlobPathToRegexp checks the pattern, and
// AddRule checks the rules of directories rclone makes of a pattern of "+".
func addGlob(f *filter.Filter, rule string) string {
	pattern := rule[2:]
	_, err := filter.GlobPathToRegexp(pattern, false)
	if err == nil {
		err = f.AddRule(rule)
	}
	exprs, stub := braceRegexps(pattern)
	switch {
	case err == nil:
		// rclone takes {{a(}}{{b)}}: the expressions close each other.
		return badBraces(exprs, "")
	case regexpCode(err) == "":
		return err.Error()
	}
	// The error is of the glob outside {{}} if the glob still fails with harmless
	// expressions in {{}}.
	if _, serr := filter.GlobPathToRegexp(stub, false); regexpCode(serr) == "" {
		if msg := badBraces(exprs, regexpCode(err)); msg != "" {
			return msg
		}
	}
	return err.Error()
}

// badBraces returns the problem of the first expression that fails alone with the code,
// or with any code if the code is empty, and "" without one. The code is of the first
// error of rclone: Go reports only it.
func badBraces(exprs []string, code string) string {
	for _, expr := range exprs {
		_, err := regexp.Compile(expr)
		if c := regexpCode(err); c != "" && (code == "" || c == code) {
			return msgRegexpBraces + ": " + c
		}
	}
	return ""
}

// braceRegexps returns the expressions in {{}} of the glob and the glob with "a" in place
// of each of them. It repeats globToRegexp of rclone: e.g. \{{ in a group {} opens {{.
func braceRegexps(glob string) (exprs []string, stub string) {
	var (
		out, expr                    strings.Builder
		braces, brackets             int
		slashed, inRegexp, regexpEnd bool
		next, last                   rune
	)
	for _, c := range glob {
		next, last = c, next
		if slashed {
			slashed = false
			out.WriteRune(c)
			continue
		}
		if regexpEnd {
			if c == '}' {
				exprs[len(exprs)-1] += "}"
				continue
			}
			regexpEnd = false
		}
		if inRegexp {
			if c == '}' && last == '}' {
				inRegexp, regexpEnd = false, true
				exprs = append(exprs, strings.TrimSuffix(expr.String(), "}"))
				expr.Reset()
				out.WriteString("a}}")
			} else {
				expr.WriteRune(c)
			}
			continue
		}
		out.WriteRune(c)
		if brackets > 0 {
			switch c {
			case '[':
				brackets++
			case ']':
				brackets--
			}
			continue
		}
		switch c {
		case '\\':
			slashed = true
		case '[':
			brackets++
		case '{':
			if braces > 0 && last == '{' {
				inRegexp = true
				braces--
			} else {
				braces++
			}
		case '}':
			if braces > 0 {
				braces--
			}
		}
	}
	return exprs, out.String()
}

// addRegexp wraps the expression E as /{{(?s:.*)(?:E)(?s:.*)}}. E is parsed and printed
// again, so it has no }} to close {{}}; its ** becomes *{0,}, since rclone makes a rule
// with ** a rule of directories.
func addRegexp(f *filter.Filter, rule string) string {
	pattern := rule[2:]
	if _, err := regexp.Compile(pattern); err != nil {
		return err.Error()
	}
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return err.Error()
	}
	expr := strings.ReplaceAll(re.String(), "**", "*{0,}")
	err = f.AddRule(rule[:2] + "/{{(?s:.*)(?:" + expr + ")(?s:.*)}}")
	switch {
	case err == nil:
		return ""
	case regexpCode(err) != "":
		return msgRegexpRclone + ": " + regexpCode(err)
	default:
		return msgRegexpRclone
	}
}

// regexpCode returns the code of the error of regexp in err or "".
func regexpCode(err error) string {
	var serr *syntax.Error
	if errors.As(err, &serr) {
		return string(serr.Code)
	}
	return ""
}
