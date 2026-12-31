// cspell:ignore autoset compr getopt

package dump

import (
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
)

func TestCheckArgs_myGetopt(t *testing.T) {
	type args struct {
		args []string
		opts Options
	}
	plain := Options{
		LongWithArg:    []string{"host", "where", "result-file", "compression-algorithms"},
		ForbiddenLong:  []string{"host", "result-file", "dump-date"},
		LongWithoutArg: []string{"compress"},
	}
	forms := plain
	forms.MyGetopt = true
	const operand = "must be an option or the value of an option"
	problem := func(k int, msg string) config.Problem {
		return config.Problem{Path: "args[" + string(rune('0'+k)) + "]", Message: msg}
	}
	tests := []struct {
		name string
		args args
		want []config.Problem
	}{
		{name: "case and underscore", args: args{opts: forms,
			args: []string{"--HOST=x", "--Result_File=x"}}, want: []config.Problem{
			problem(0, "option --host is not allowed"),
			problem(1, "option --result-file is not allowed")}},
		{name: "prefixes", args: args{opts: forms,
			args: []string{"--loose-host=x", "--maximum-host=x", "--skip-host",
				"--disable-result-file", "--enable-dump-date"}}, want: []config.Problem{
			problem(0, "option --host is not allowed"),
			problem(1, "option --host is not allowed"),
			problem(2, "option --host is not allowed"),
			problem(3, "option --result-file is not allowed"),
			problem(4, "option --dump-date is not allowed")}},
		{name: "chain of prefixes", args: args{opts: forms,
			args: []string{"--loose-LOOSE_host=x", "--skip-loose-dump-date",
				"--loose-skip-where", "x", "--skip-loose-where", "y"}},
			want: []config.Problem{
				problem(0, "option --host is not allowed"),
				problem(1, "option --dump-date is not allowed"),
				problem(3, operand)}},
		{name: "autoset", args: args{opts: forms,
			args: []string{"--autoset-dump-date", "--loose-autoset-host", "--autoset-where",
				"x", "--autoset-loose-where", "y"}},
			want: []config.Problem{
				problem(0, "option --dump-date is not allowed"),
				problem(1, "option --host is not allowed"),
				problem(3, operand),
				problem(5, operand)}},
		{name: "option in the place of a value", args: args{opts: forms,
			args: []string{"--loose-where", "--host=x", "--where", "--loose-dump-date",
				"--where", "-v", "--where", "-"}}, want: []config.Problem{
			problem(1, "option --host is not allowed"),
			problem(3, "option --dump-date is not allowed")}},
		{name: "group before a dot", args: args{opts: forms,
			args: []string{"--client.host=x", "--loose-mysqldump.Dump_Date",
				"--client.loose-host=x", "--.host=x", "--client.=x"}},
			want: []config.Problem{
				problem(0, "option --host is not allowed"),
				problem(1, "option --dump-date is not allowed"),
				problem(2, "option --host is not allowed")}},
		{name: "without MyGetopt the value is not checked", args: args{opts: plain,
			args: []string{"--where", "--host=x"}}},
		{name: "skip takes no value", args: args{opts: forms,
			args: []string{"--skip-where", "x"}}, want: []config.Problem{problem(1, operand)}},
		{name: "loose takes the value", args: args{opts: forms,
			args: []string{"--loose-where", "x", "--LOOSE_WHERE", "y"}}},
		{name: "exact name without an argument", args: args{opts: forms,
			args: []string{"--compress", "--skip-compress", "--compression-algorithms=zstd"}}},
		{name: "abbreviation after a prefix", args: args{opts: forms,
			args: []string{"--loose-res=x"}}, want: []config.Problem{
			problem(0, "option --res is an abbreviation of a long option")}},
		{name: "prefix without a name", args: args{opts: forms, args: []string{"--skip-"}}},
		{name: "without MyGetopt the forms are unknown options", args: args{opts: plain,
			args: []string{"--HOST=x", "--loose-host=x", "--result_file=x"}}},
		{name: "without MyGetopt the exact name without an argument", args: args{
			opts: plain, args: []string{"--compress", "--compr"}}, want: []config.Problem{
			problem(1, "option --compr is an abbreviation of a long option")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CheckArgs("args", tt.args.args, tt.args.opts)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("CheckArgs() = %v, want %v", got, tt.want)
			}
		})
	}
}
