// cspell:ignore doub printf

package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

func Test_prepare(t *testing.T) {
	type args struct {
		c       Cmd
		wrapEnv bool
	}
	tests := []struct {
		name      string
		args      args
		wantArgv  []string
		wantStdin string // content of stdin of the invocation; "-" means nil
		wantEnv   []string
		wantErr   error
	}{
		{
			name:      "plain",
			args:      args{c: Cmd{Path: "/bin/x", Args: []string{"a", "b c"}}},
			wantArgv:  []string{"/bin/x", "a", "b c"},
			wantStdin: "-",
		},
		{
			name:     "env added directly without wrapper",
			args:     args{c: Cmd{Path: "/bin/x", Env: []string{"A=1"}}},
			wantArgv: []string{"/bin/x"}, wantStdin: "-", wantEnv: []string{"A=1"},
		},
		{
			name: "sudo without env",
			args: args{
				c: Cmd{Path: "/bin/x", Args: []string{"a"}, Sudo: true}, wrapEnv: true,
			},
			wantArgv:  []string{"sudo", "-n", "--", "/bin/x", "a"},
			wantStdin: "-",
		},
		{
			name: "sudo with env uses wrapper",
			args: args{
				c: Cmd{
					Path: "/bin/x", Args: []string{"a"}, Env: []string{"A=it's $x"},
					Sudo: true,
				},
				wrapEnv: true,
			},
			wantArgv: []string{
				"sudo", "-n", "--", "sh", "-c", `. /dev/stdin; exec "$@"`, "--",
				"/bin/x", "a",
			},
			wantStdin: "export A='it'\\''s $x'\n",
		},
		{
			name: "wrapper without sudo",
			args: args{
				c: Cmd{Path: "/bin/x", Env: []string{"A=1", "B="}}, wrapEnv: true,
			},
			wantArgv:  []string{"sh", "-c", `. /dev/stdin; exec "$@"`, "--", "/bin/x"},
			wantStdin: "export A='1'\nexport B=''\n",
		},
		{name: "no path", args: args{c: Cmd{}}, wantErr: errNoPath},
		{
			name: "env and stdin under wrapper",
			args: args{
				c: Cmd{
					Path: "/bin/x", Env: []string{"A=1"}, Stdin: strings.NewReader(""),
				},
				wrapEnv: true,
			},
			wantErr: errEnvStdin,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := prepare(tt.args.c, tt.args.wrapEnv)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("prepare() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				return
			}
			if !reflect.DeepEqual(got.argv, tt.wantArgv) {
				t.Errorf("prepare() argv = %q, want %q", got.argv, tt.wantArgv)
			}
			if !reflect.DeepEqual(got.env, tt.wantEnv) {
				t.Errorf("prepare() env = %q, want %q", got.env, tt.wantEnv)
			}
			stdin := "-"
			if got.stdin != nil {
				data, err := io.ReadAll(got.stdin)
				if err != nil {
					t.Fatalf("read stdin: %v", err)
				}
				stdin = string(data)
			}
			if stdin != tt.wantStdin {
				t.Errorf("prepare() stdin = %q, want %q", stdin, tt.wantStdin)
			}
			for _, arg := range got.argv {
				for _, entry := range tt.args.c.Env {
					_, value, _ := strings.Cut(entry, "=")
					if got.wrapped && value != "" && strings.Contains(arg, value) {
						t.Errorf("argv element %q holds the value %q", arg, value)
					}
				}
			}
		})
	}
}

// Test_prepare_wrapperRun runs the wrapper on sh without sudo: the value reaches the
// program, it is not in argv and the program sees empty stdin.
func Test_prepare_wrapperRun(t *testing.T) {
	requirePrograms(t, "sh", "cat")
	value := `it's a "quoted" $HOME value`
	program := Cmd{
		Path: "sh",
		Args: []string{
			"-c", `printf '%s\n' "$MEGA_DOUB_TEST_VALUE"; cat; printf '%s\n' "$@"`,
			"program", "first", "second",
		},
		Env: []string{"MEGA_DOUB_TEST_VALUE=" + value},
	}
	inv, err := prepare(program, true)
	if err != nil {
		t.Fatalf("prepare() error = %v", err)
	}
	for _, arg := range inv.argv {
		if strings.Contains(arg, value) {
			t.Fatalf("argv element %q holds the value", arg)
		}
	}
	var out bytes.Buffer
	c := Cmd{Path: inv.argv[0], Args: inv.argv[1:], Stdin: inv.stdin, Stdout: &out}
	if err := NewLocal().Run(context.Background(), c); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if want := value + "\nfirst\nsecond\n"; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
}

func Test_checkEnv(t *testing.T) {
	tests := []struct {
		name    string
		env     []string
		wantErr string
	}{
		{name: "valid", env: []string{"A=1", "_b9=", "C=x=y"}},
		{
			name:    "no equal sign",
			env:     []string{"A=1", "secret"},
			wantErr: "environment entry 1 is not NAME=value",
		},
		{
			name:    "digit first",
			env:     []string{"1A=x"},
			wantErr: "environment entry 0 has an invalid variable name",
		},
		{
			name:    "dash",
			env:     []string{"A-B=x"},
			wantErr: "environment entry 0 has an invalid variable name",
		},
		{
			name:    "empty name",
			env:     []string{"=x"},
			wantErr: "environment entry 0 has an invalid variable name",
		},
		{
			name:    "nul byte",
			env:     []string{"A=x\x00y"},
			wantErr: "environment entry 0 has a NUL byte",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkEnv(tt.env)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("checkEnv() error = %v", err)
				}
				return
			}
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("checkEnv() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}
