// cspell:ignore rsync bwlimit aHAX avnB dparam msgs2stderr avfX FLIST fclear

package files

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
)

func TestConfig_Validate(t *testing.T) {
	type fields struct {
		Paths     []string
		Args      []string
		Rsync     *string
		RsyncPath *string
		Sudo      *bool
		ExitCodes map[int]string
	}
	clearMsg := func(rule string) string {
		return fmt.Sprintf("filter rule %q is not allowed: it clears the exclusions of "+
			"mega-doub", rule)
	}
	tests := []struct {
		name   string
		fields fields
		want   []config.Problem
	}{
		{name: "defaults", fields: fields{Paths: []string{"/etc"}}},
		{
			name: "all fields",
			fields: fields{
				Paths:     []string{"/etc", "/srv/./www/"},
				Args:      []string{"-aHAX", "--delete", "--exclude=/var/www/cache/"},
				Rsync:     ptr("/usr/bin/rsync"),
				RsyncPath: ptr("rsync"),
				Sudo:      ptr(true),
				ExitCodes: map[int]string{1: "ok", 23: "error", 24: "warn"},
			},
		},
		{
			name:   "explicit empty args",
			fields: fields{Paths: []string{"/etc"}, Args: []string{}},
		},
		{
			name: "no paths",
			want: []config.Problem{{Path: "paths", Message: "must not be empty"}},
		},
		{
			name:   "empty paths",
			fields: fields{Paths: []string{}},
			want:   []config.Problem{{Path: "paths", Message: "must not be empty"}},
		},
		{
			name:   "path elements",
			fields: fields{Paths: []string{"", "etc", "/a\x00b", "b\x00", "/ok/"}},
			want: []config.Problem{
				{Path: "paths[0]", Message: "must not be empty"},
				{Path: "paths[1]", Message: "must start with /"},
				{Path: "paths[2]", Message: "must not contain NUL"},
				{Path: "paths[3]", Message: "must start with /"},
			},
		},
		{
			name: "args elements",
			fields: fields{Paths: []string{"/etc"},
				Args: []string{"", "--", "/root", "--dry-run=x", "-avn"}},
			want: []config.Problem{
				{Path: "args[0]", Message: "must not be empty"},
				{Path: "args[1]", Message: `"--" is not allowed`},
				{Path: "args[2]", Message: "must be an option or the value of an option"},
				{Path: "args[3]", Message: "option --dry-run is not allowed"},
				{Path: "args[4]", Message: "option -n is not allowed"},
			},
		},
		{
			name: "values of options",
			fields: fields{Paths: []string{"/etc"}, Args: []string{
				"--exclude", "-e", "-f", "- /var/run/", "-avf", "- *.tmp", "--filter=- -n",
				"-B1024n", "--rsh", "ssh", "-ve", "ssh", "-nB", "1024"}},
			want: []config.Problem{
				{Path: "args[8]", Message: "option --rsh is not allowed"},
				{Path: "args[10]", Message: "option -e is not allowed"},
				{Path: "args[12]", Message: "option -n is not allowed"},
			},
		},
		{
			name: "rules that clear the filters",
			fields: fields{Paths: []string{"/etc"}, Args: []string{"--filter=!",
				"--filter=clear", "--filter=!,", "--filter=clear,", "--filter", "!",
				"--filter", "clear", "-f!", "-fclear", "-f", "!", "-f", "clear,",
				"-aHAXf!", "-aHAXf", "clear", "-af", "!,", "--exclude=!", "--include",
				"!", "--include=!"}},
			want: []config.Problem{
				{Path: "args[0]", Message: clearMsg("!")},
				{Path: "args[1]", Message: clearMsg("clear")},
				{Path: "args[2]", Message: clearMsg("!,")},
				{Path: "args[3]", Message: clearMsg("clear,")},
				{Path: "args[5]", Message: clearMsg("!")},
				{Path: "args[7]", Message: clearMsg("clear")},
				{Path: "args[8]", Message: clearMsg("!")},
				{Path: "args[9]", Message: clearMsg("clear")},
				{Path: "args[11]", Message: clearMsg("!")},
				{Path: "args[13]", Message: clearMsg("clear,")},
				{Path: "args[14]", Message: clearMsg("!")},
				{Path: "args[16]", Message: clearMsg("clear")},
				{Path: "args[18]", Message: clearMsg("!,")},
				{Path: "args[19]", Message: clearMsg("!")},
				{Path: "args[21]", Message: clearMsg("!")},
				{Path: "args[22]", Message: clearMsg("!")},
			},
		},
		{
			name: "rules that do not clear the filters",
			fields: fields{Paths: []string{"/etc"}, Args: []string{"--filter=- /proc/",
				"-f+ x", "--filter=merge f", "--filter=dir-merge .f", "--filter=. f",
				"--filter=:C", "--filter", "- !", "-f", "! x", "--filter=! ", "-f !",
				"--filter=clear x", "--filter=!x", "--filter=Clear", "--filter=!,,",
				"--include=/***", "--include=state/", "--include=*", "--include=!,",
				"--exclude=clear", "--exclude-from=f", "--exclude-from", "!",
				"--suffix=!", "--suffix", "clear", "--debug", "!", "-B", "!"}},
		},
		{
			name:   "long option without its value",
			fields: fields{Paths: []string{"/etc"}, Args: []string{"-a", "--exclude"}},
			want: []config.Problem{
				{Path: "args[1]", Message: "must be followed by the value of the option"},
			},
		},
		{
			name:   "short option without its value",
			fields: fields{Paths: []string{"/etc"}, Args: []string{"-avf"}},
			want: []config.Problem{
				{Path: "args[0]", Message: "must be followed by the value of the option"},
			},
		},
		{
			name: "help in the value of --debug",
			fields: fields{Paths: []string{"/etc"}, Args: []string{"--debug=FLIST2,Help",
				"--debug", "HELP2", "--debug=FLIST2", "--debug", "del", "--debug=helper"}},
			want: []config.Problem{
				{Path: "args[0]", Message: "help is not allowed in the value of --debug"},
				{Path: "args[2]", Message: "help is not allowed in the value of --debug"},
			},
		},
		{
			name:   "unknown long option takes no value",
			fields: fields{Paths: []string{"/etc"}, Args: []string{"--unknown", "value"}},
			want: []config.Problem{
				{Path: "args[1]", Message: "must be an option or the value of an option"},
			},
		},
		{
			name: "empty programs",
			fields: fields{Paths: []string{"/etc"}, Rsync: ptr(""),
				RsyncPath: ptr("")},
			want: []config.Problem{
				{Path: "rsync", Message: "must not be empty"},
				{Path: "rsync_path", Message: "must not be empty"},
			},
		},
		{
			name: "exit codes",
			fields: fields{Paths: []string{"/etc"},
				ExitCodes: map[int]string{-1: "ok", 0: "ok", 23: "fail", 256: "warn"}},
			want: []config.Problem{
				{Path: "exit_codes.-1", Message: "exit code must be from 1 to 255"},
				{Path: "exit_codes.0", Message: "exit code must be from 1 to 255"},
				{Path: "exit_codes.23", Message: "must be one of ok, warn, error"},
				{Path: "exit_codes.256", Message: "exit code must be from 1 to 255"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Config{
				SourceBase: config.SourceBase{Type: Type, ID: "s"},
				Paths:      tt.fields.Paths,
				Args:       tt.fields.Args,
				Rsync:      tt.fields.Rsync,
				RsyncPath:  tt.fields.RsyncPath,
				Sudo:       tt.fields.Sudo,
				ExitCodes:  tt.fields.ExitCodes,
			}
			if got := c.Validate(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Validate() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfig_Validate_forbidden(t *testing.T) {
	long := []string{"rsh", "rsync-path", "server", "sender", "remote-option", "daemon",
		"config", "dparam", "relative", "no-relative", "no-R", "files-from", "list-only",
		"dry-run", "remove-source-files", "remove-sent-files", "write-batch",
		"only-write-batch", "read-batch", "partial-dir", "temp-dir", "inplace", "append",
		"append-verify", "delay-updates", "stats", "info", "human-readable",
		"no-human-readable", "no-h", "quiet", "stderr", "msgs2stderr", "help", "version",
		"detach", "no-detach", "write-devices"}
	short := []string{"e", "M", "R", "n", "T", "h", "q", "V"}
	type args struct {
		arg string
	}
	tests := []struct {
		name string
		args args
		want []config.Problem
	}{}
	for _, name := range long {
		want := []config.Problem{
			{Path: "args[1]", Message: "option --" + name + " is not allowed"}}
		tests = append(tests,
			struct {
				name string
				args args
				want []config.Problem
			}{name: "--" + name, args: args{arg: "--" + name}, want: want},
			struct {
				name string
				args args
				want []config.Problem
			}{name: "--" + name + "=x", args: args{arg: "--" + name + "=x"}, want: want})
	}
	for _, letter := range short {
		want := []config.Problem{
			{Path: "args[1]", Message: "option -" + letter + " is not allowed"}}
		for _, form := range []string{"-" + letter, "-av" + letter, "-" + letter + "v"} {
			tests = append(tests, struct {
				name string
				args args
				want []config.Problem
			}{name: form, args: args{arg: form}, want: want})
		}
	}
	allowed := []string{"--delete", "--delete-after", "--del", "--partial", "--no-partial",
		"--whole-file", "--no-whole-file", "--no-inc-recursive", "--no-msgs2stderr",
		"--itemize-changes", "--relative-x", "--exclude=/tmp/", "--bwlimit=1000",
		"--stop-after=10", "--out-format=%n", "--detached", "--write-devices-x",
		"-avz", "-P", "-rHAX", "-v"}
	for _, arg := range allowed {
		tests = append(tests, struct {
			name string
			args args
			want []config.Problem
		}{name: arg, args: args{arg: arg}})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Config{Paths: []string{"/etc"}, Args: []string{"-a", tt.args.arg}}
			if got := c.Validate(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Validate() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfig_ValidateTarget(t *testing.T) {
	type args struct {
		target *config.TargetSettings
	}
	ssh := func(auth ...string) *config.TargetSettings {
		return &config.TargetSettings{Name: "web", Transport: "ssh", Host: "h", Port: 22,
			User: "u", Auth: auth, ConnectTimeout: config.Duration(10 * time.Second)}
	}
	problem := []config.Problem{{Message: "files over ssh needs auth agent or key"}}
	tests := []struct {
		name string
		args args
		want []config.Problem
	}{
		{name: "ssh password", args: args{target: ssh("password")}, want: problem},
		{name: "ssh agent", args: args{target: ssh("agent")}},
		{name: "ssh key", args: args{target: ssh("key")}},
		{name: "ssh password and key", args: args{target: ssh("password", "key")}},
		{
			name: "local",
			args: args{target: &config.TargetSettings{Name: "l", Transport: "local",
				Auth: []string{"agent"}}},
		},
		{name: "local without auth", args: args{target: &config.TargetSettings{
			Name: "l", Transport: "local"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Config{Paths: []string{"/etc"}}
			if got := c.ValidateTarget(tt.args.target); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.ValidateTarget() = %v, want %v", got, tt.want)
			}
		})
	}
}
