// cspell:ignore printf

package transport

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
)

// printArgs is the sh script that prints its arguments, each of them followed by NUL.
const printArgs = `for a; do printf '%s\0' "$a"; done`

// runLine runs the command line with sh -c and returns the arguments that the script
// printArgs has printed.
func runLine(t *testing.T, line string) []string {
	t.Helper()
	var out bytes.Buffer
	c := Cmd{Path: "sh", Args: []string{"-c", line}, Stdout: &out}
	if err := NewLocal().Run(context.Background(), c); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if out.Len() == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(out.String(), "\x00"), "\x00")
}

// quoteStrings are the arguments of TestQuote with their escaped form. TestSSH_Run_quote
// runs them through the ssh transport.
var quoteStrings = []struct {
	name string
	s    string
	want string
}{
	{name: "empty", s: "", want: `''`},
	{name: "spaces", s: "a b  c", want: `'a b  c'`},
	{name: "single quote", s: "it's", want: `'it'\''s'`},
	{name: "double quote", s: `say "hi"`, want: `'say "hi"'`},
	{name: "dollar", s: "$HOME ${PATH}", want: `'$HOME ${PATH}'`},
	{name: "backquote", s: "`id`", want: "'`id`'"},
	{name: "backslash", s: `a\b\\`, want: `'a\b\\'`},
	{name: "newline", s: "one\ntwo\n", want: "'one\ntwo\n'"},
	{
		name: "newline between words",
		s:    "one two\nthree four",
		want: "'one two\nthree four'",
	},
	{name: "glob", s: "*", want: `'*'`},
	{
		name: "mixed",
		s:    `'"$` + "`\\\n*'",
		want: `''\''"$` + "`\\\n*'\\'''",
	},
}

func TestQuote(t *testing.T) {
	requirePrograms(t, "sh")
	for _, tt := range quoteStrings {
		t.Run(tt.name, func(t *testing.T) {
			got := Quote(tt.s)
			if got != tt.want {
				t.Errorf("Quote() = %q, want %q", got, tt.want)
			}
			// The line of CommandLine is parsed by the outer sh, the inner sh prints its
			// argument.
			line := CommandLine("sh", "-c", printArgs, "sh", tt.s)
			if out := runLine(t, line); !slices.Equal(out, []string{tt.s}) {
				t.Errorf("sh returned %q, want %q", out, tt.s)
			}
		})
	}
}

func TestCommandLine(t *testing.T) {
	type args struct {
		path string
		args []string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "no arguments", args: args{path: "true"}, want: `'true'`},
		{
			name: "arguments",
			args: args{path: "/usr/bin/printf", args: []string{"%s", "", "it's a b"}},
			want: `'/usr/bin/printf' '%s' '' 'it'\''s a b'`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CommandLine(tt.args.path, tt.args.args...); got != tt.want {
				t.Errorf("CommandLine() = %q, want %q", got, tt.want)
			}
		})
	}
}

// commandLineArgs are the argument lists of TestCommandLine_sh. TestSSH_Run_quote runs
// them through the ssh transport.
var commandLineArgs = []struct {
	name string
	args []string
}{
	{name: "no arguments"},
	{name: "empty arguments", args: []string{"", "", "x", ""}},
	{name: "words", args: []string{"a b", "c  d", "it's", `say "hi"`}},
	{name: "newlines", args: []string{"one\ntwo three\nfour", "\n", "x\n"}},
	{name: "shell characters", args: []string{"$HOME", "`id`", `a\b`, "*", "a;b|&"}},
}

func TestCommandLine_sh(t *testing.T) {
	requirePrograms(t, "sh")
	for _, tt := range commandLineArgs {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"-c", printArgs, "sh"}, tt.args...)
			got := runLine(t, CommandLine("sh", args...))
			if !slices.Equal(got, tt.args) {
				t.Errorf("sh returned %q, want %q", got, tt.args)
			}
		})
	}
}
