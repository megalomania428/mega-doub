// cspell:ignore vFc

package dump

import (
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
)

func TestCheckArgs(t *testing.T) {
	type args struct {
		key  string
		args []string
		opts Options
	}
	long := []string{"file", "format", "table", "table-and-children", "schema"}
	opts := Options{
		ShortWithArg:   "dfFtnZ",
		ForbiddenShort: "fFZV?",
		LongWithArg:    long,
		ForbiddenLong:  []string{"file", "format", "help", "version", "no-password"},
	}
	const operand = "must be an option or the value of an option"
	problem := func(k int, msg string) config.Problem {
		return config.Problem{Path: "args[" + string(rune('0'+k)) + "]", Message: msg}
	}
	tests := []struct {
		name string
		args args
		want []config.Problem
	}{
		{name: "allowed options", args: args{key: "args", opts: opts,
			args: []string{"-v", "--no-owner", "-t", "app", "--schema=public"}}},
		{name: "forbidden option inside a group", args: args{key: "args", opts: opts,
			args: []string{"-vFc", "-xZ0"}}, want: []config.Problem{
			problem(0, "option -F is not allowed"),
			problem(1, "option -Z is not allowed")}},
		{name: "forbidden option at the end of a group", args: args{key: "args",
			opts: opts, args: []string{"-vF", "c", "-v"}},
			want: []config.Problem{problem(0, "option -F is not allowed")}},
		{name: "value like a forbidden option", args: args{key: "args", opts: opts,
			args: []string{"-t", "-f", "--table", "--file", "-tV"}}},
		{name: "equals form", args: args{key: "args", opts: opts,
			args: []string{"--file=x.sql", "--format=c", "--table=-F"}},
			want: []config.Problem{problem(0, "option --file is not allowed"),
				problem(1, "option --format is not allowed")}},
		{name: "forbidden long option takes its value", args: args{key: "args",
			opts: opts, args: []string{"--file", "x.sql"}},
			want: []config.Problem{problem(0, "option --file is not allowed")}},
		{name: "end of the options", args: args{key: "args", opts: opts,
			args: []string{"-v", "--", "app"}}, want: []config.Problem{
			problem(1, `"--" is not allowed`), problem(2, operand)}},
		{name: "exact names before abbreviations", args: args{key: "args", opts: opts,
			args: []string{"--table=x", "--schema=x"}}},
		{name: "abbreviations", args: args{key: "args", opts: opts,
			args: []string{"--tab=x", "--fi=x", "--no-pass", "--he"}},
			want: []config.Problem{
				problem(0, "option --tab is an abbreviation of a long option"),
				problem(1, "option --fi is an abbreviation of a long option"),
				problem(2, "option --no-pass is an abbreviation of a long option"),
				problem(3, "option --he is an abbreviation of a long option")}},
		{name: "abbreviation takes the next value", args: args{key: "args", opts: opts,
			args: []string{"--form", "c"}}, want: []config.Problem{
			problem(0, "option --form is an abbreviation of a long option")}},
		{name: "unknown long option takes no value", args: args{key: "args", opts: opts,
			args: []string{"--unknown", "x"}},
			want: []config.Problem{problem(1, operand)}},
		{name: "value missing at the end", args: args{key: "args", opts: opts,
			args: []string{"-v", "--table"}}, want: []config.Problem{
			problem(1, "must be followed by the value of the option")}},
		{name: "long option without a name", args: args{key: "args", opts: opts,
			args: []string{"--=x"}}, want: []config.Problem{
			problem(0, "option without a name")}},
		{name: "long option without a name and a value", args: args{key: "args",
			opts: opts, args: []string{"--=", "-v"}}, want: []config.Problem{
			problem(0, "option without a name")}},
		{name: "empty element and dash", args: args{key: "args", opts: opts,
			args: []string{"", "-"}}, want: []config.Problem{
			problem(0, "must not be empty"), problem(1, operand)}},
		{name: "help and version in groups", args: args{key: "extra_args", opts: opts,
			args: []string{"-v?", "-V"}}, want: []config.Problem{
			{Path: "extra_args[0]", Message: "option -? is not allowed"},
			{Path: "extra_args[1]", Message: "option -V is not allowed"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CheckArgs(tt.args.key, tt.args.args, tt.args.opts)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("CheckArgs() = %v, want %v", got, tt.want)
			}
		})
	}
}
