// cspell:ignore rsync aHAX avn FLIST bwlimit dparam

package rsync

import (
	"reflect"
	"testing"
)

func TestCheckArgs(t *testing.T) {
	type args struct {
		args []string
	}
	const (
		operand   = "must be an option or the value of an option"
		clearRule = `filter rule "!" is not allowed: it clears the exclusions of mega-doub`
	)
	tests := []struct {
		name string
		args args
		want []ArgProblem
	}{
		{name: "allowed options", args: args{args: []string{"-aHAX", "--delete",
			"--bwlimit=3000", "--chown", "backup:backup"}}},
		{name: "empty element", args: args{args: []string{"-a", ""}},
			want: []ArgProblem{{Index: 1, Message: "must not be empty"}}},
		{name: "end of the options", args: args{args: []string{"--"}},
			want: []ArgProblem{{Index: 0, Message: `"--" is not allowed`}}},
		{name: "forbidden long option with a value", args: args{args: []string{
			"--rsh=ssh"}}, want: []ArgProblem{{Index: 0,
			Message: "option --rsh is not allowed"}}},
		{name: "forbidden long options of the output and the help", args: args{args: []string{
			"--stderr=all", "--msgs2stderr", "--dparam=x", "--help", "--version"}},
			want: []ArgProblem{{Index: 0, Message: "option --stderr is not allowed"},
				{Index: 1, Message: "option --msgs2stderr is not allowed"},
				{Index: 2, Message: "option --dparam is not allowed"},
				{Index: 3, Message: "option --help is not allowed"},
				{Index: 4, Message: "option --version is not allowed"}}},
		{name: "forbidden short options in groups", args: args{args: []string{"-avn",
			"-aq", "-aV"}}, want: []ArgProblem{{Index: 0, Message: "option -n is not allowed"},
			{Index: 1, Message: "option -q is not allowed"},
			{Index: 2, Message: "option -V is not allowed"}}},
		{name: "operand", args: args{args: []string{"-a", "/etc"}},
			want: []ArgProblem{{Index: 1, Message: operand}}},
		{name: "unknown long option takes no value", args: args{args: []string{
			"--unknown", "x"}}, want: []ArgProblem{{Index: 1, Message: operand}}},
		{name: "option without its value at the end", args: args{args: []string{"-a",
			"--exclude"}}, want: []ArgProblem{{Index: 1,
			Message: "must be followed by the value of the option"}}},
		{name: "value that looks like an option is not checked", args: args{args: []string{
			"--exclude", "-e", "-f", "- /var/run/"}}},
		{name: "help in the value of --debug", args: args{args: []string{
			"--debug=FLIST2,help", "--debug", "HELP2"}},
			want: []ArgProblem{{Index: 0, Message: msgDebugHelp},
				{Index: 2, Message: msgDebugHelp}}},
		{name: "rules that clear the filters", args: args{args: []string{"--filter=!",
			"-f!", "--include", "!"}}, want: []ArgProblem{{Index: 0, Message: clearRule},
			{Index: 1, Message: clearRule}, {Index: 3, Message: clearRule}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CheckArgs(tt.args.args); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("CheckArgs() = %v, want %v", got, tt.want)
			}
		})
	}
}
