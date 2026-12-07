// cspell:ignore bashopts bashpid ctype dirstack doub epochrealtime epochseconds esac
// cspell:ignore extglob noexec xpg
// cspell:ignore euid funcname histcmd mailcheck oldpwd optarg opterr optind pipestatus
// cspell:ignore ppid printf shellopts shlvl srandom subshell tmout versinfo xtrace Zxret

package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// testRunAs is the user of Cmd.User in the tests; the sudo of fakeSudo does not switch
// to it.
const testRunAs = "mega-doub-test-user"

// The invalid names of the tests hold secretPart, which neither an error text nor a
// usual temporary path holds.
const secretPart = "q7Zx"

func TestCheckUser(t *testing.T) {
	type args struct {
		name string
	}
	tests := []struct {
		name    string
		args    args
		wantErr error
		// wantText is the exact text of the error, "" without an error.
		wantText string
	}{
		{name: "plain", args: args{name: "postgres"}},
		{name: "dots, digits and underscores", args: args{name: "backup.agent_01"}},
		{
			name:     "empty",
			args:     args{name: ""},
			wantErr:  errUserEmpty,
			wantText: "user name is empty",
		},
		{
			name:     "only spaces",
			args:     args{name: " \t\n"},
			wantErr:  errUserEmpty,
			wantText: "user name is empty",
		},
		{
			name:     "only a unicode space",
			args:     args{name: "\u00a0"},
			wantErr:  errUserEmpty,
			wantText: "user name is empty",
		},
		{
			name:     "leading dash",
			args:     args{name: "-q7Zxret"},
			wantErr:  errUserDash,
			wantText: "user name starts with a dash",
		},
		{
			name:     "dash before a space",
			args:     args{name: "-q7Zx ret"},
			wantErr:  errUserDash,
			wantText: "user name starts with a dash",
		},
		{
			name:     "space",
			args:     args{name: "q7Zx ret"},
			wantErr:  errUserSpace,
			wantText: "user name has a space",
		},
		{
			name:     "leading space",
			args:     args{name: " q7Zxret"},
			wantErr:  errUserSpace,
			wantText: "user name has a space",
		},
		{
			name:     "tab",
			args:     args{name: "q7Zx\tret"},
			wantErr:  errUserSpace,
			wantText: "user name has a space",
		},
		{
			name:     "unicode space",
			args:     args{name: "q7Zx\u2003ret"},
			wantErr:  errUserSpace,
			wantText: "user name has a space",
		},
		{
			name:     "colon",
			args:     args{name: "q7Zx:ret"},
			wantErr:  errUserColon,
			wantText: "user name has a colon",
		},
		{
			name:     "NUL byte",
			args:     args{name: "q7Zx\x00ret"},
			wantErr:  errUserNUL,
			wantText: "user name has a NUL byte",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckUser(tt.args.name)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("CheckUser() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), secretPart) {
				t.Errorf("CheckUser() error = %q holds the name", err)
			}
			if got := errText(err); got != tt.wantText {
				t.Errorf("CheckUser() error text = %q, want %q", got, tt.wantText)
			}
		})
	}
	texts := map[string]bool{}
	for _, tt := range tests {
		if tt.wantText != "" {
			texts[tt.wantText] = true
		}
	}
	if len(texts) != 5 {
		t.Errorf("the table has %d different error texts, want 5", len(texts))
	}
	rules := []error{errUserEmpty, errUserDash, errUserSpace, errUserColon, errUserNUL}
	seen := map[string]bool{}
	for _, err := range rules {
		if seen[err.Error()] {
			t.Errorf("the text %q belongs to more than one error", err)
		}
		seen[err.Error()] = true
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func Test_prepare_user(t *testing.T) {
	type args struct {
		c       Cmd
		wrapEnv bool
	}
	tests := []struct {
		name     string
		args     args
		wantArgv []string
		// wantStdin is the stdin of the invocation: "-" means nil, {mark} the random mark.
		wantStdin string
		wantErr   error
	}{
		{
			name: "user without env",
			args: args{
				c:       Cmd{Path: "/bin/x", Args: []string{"a"}, User: "pg"},
				wrapEnv: true,
			},
			wantArgv:  []string{"sudo", "-n", "-u", "pg", "--", "/bin/x", "a"},
			wantStdin: "-",
		},
		{
			name: "user with env uses the wrapper inside sudo",
			args: args{
				c: Cmd{
					Path: "/bin/x", Args: []string{"a"}, Env: []string{"A=1"}, User: "pg",
				},
				wrapEnv: true,
			},
			wantArgv: []string{
				"sudo", "-n", "-u", "pg", "--", "env", "-u", "SHELLOPTS", "-u", "BASHOPTS",
				"sh", "-c", userEnvWrapper, "--", "/bin/x", "a",
			},
			wantStdin: "{mark}:export A='probe' || exit 125\n" +
				"case $A in 'probe') ;; *) exit 125;; esac\n" +
				"export A='1' || exit 125\n" +
				"case $A in '1') ;; *) exit 125;; esac\n{mark}",
		},
		{
			name: "sudo adds nothing to the user",
			args: args{
				c:       Cmd{Path: "/bin/x", User: "pg", Sudo: true},
				wrapEnv: true,
			},
			wantArgv:  []string{"sudo", "-n", "-u", "pg", "--", "/bin/x"},
			wantStdin: "-",
		},
		{
			name: "invalid user",
			args: args{
				c:       Cmd{Path: "/bin/x", User: "q7Zx:ret"},
				wrapEnv: true,
			},
			wantErr: errUserColon,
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
			stdin := "-"
			if got.stdin != nil {
				data, err := io.ReadAll(got.stdin)
				if err != nil {
					t.Fatalf("read stdin: %v", err)
				}
				stdin = string(data)
			}
			want := tt.wantStdin
			if strings.Contains(want, "{mark}") {
				mark, _, _ := strings.Cut(stdin, ":")
				if mark == "" {
					t.Fatalf("prepare() stdin = %q, want a mark before the colon", stdin)
				}
				want = strings.ReplaceAll(want, "{mark}", mark)
			}
			if stdin != want {
				t.Errorf("prepare() stdin = %q, want %q", stdin, want)
			}
		})
	}
}

// TestLocal_Run_user runs a command with User under the sudo of fakeSudo: Env goes
// through the wrapper inside sudo -n -u, and the value reaches the program.
func TestLocal_Run_user(t *testing.T) {
	requirePrograms(t, "sh", "printf")
	value := `it's a "quoted" $HOME value`
	envScript := `printf %s "$MEGA_DOUB_TEST_VAR"`
	tests := []struct {
		name string
		sudo bool
	}{
		{name: "user"},
		{name: "user with sudo", sudo: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := fakeSudo(t)
			var out bytes.Buffer
			c := Cmd{
				Path:   "sh",
				Args:   []string{"-c", envScript},
				Env:    []string{"MEGA_DOUB_TEST_VAR=" + value},
				User:   testRunAs,
				Sudo:   tt.sudo,
				Stdout: &out,
			}
			if err := NewLocal().Run(context.Background(), c); err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if out.String() != value {
				t.Errorf("output = %q, want %q", out.String(), value)
			}
			log, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			want := "-u " + testRunAs + " env -u SHELLOPTS -u BASHOPTS sh -c " +
				userEnvWrapper + " -- sh -c " + envScript + "\n"
			if string(log) != want {
				t.Errorf("sudo calls = %q, want %q", log, want)
			}
		})
	}
}

// TestLocal_user_refused checks the calls with User that fail without a start: the
// program would create the marker file, and the error does not hold the name.
func TestLocal_user_refused(t *testing.T) {
	requirePrograms(t, "sh")
	fakeSudo(t)
	tests := []struct {
		name    string
		user    string
		env     []string
		sudo    bool
		pipe    bool
		wantErr error
		// wantText is a part of the message when wantErr is nil.
		wantText string
	}{
		{name: "only spaces", user: "  ", wantErr: errUserEmpty},
		{name: "leading dash", user: "-q7Zxret", wantErr: errUserDash},
		{name: "space", user: "q7Zx ret", wantErr: errUserSpace},
		{name: "colon", user: "q7Zx:ret", wantErr: errUserColon},
		{name: "NUL byte", user: "q7Zx\x00ret", wantErr: errUserNUL},
		{
			name:    "pipe with an invalid user",
			user:    "q7Zx ret",
			pipe:    true,
			wantErr: errUserSpace,
		},
		{
			name:    "pipe with user and env",
			user:    testRunAs,
			env:     []string{"A=1"},
			pipe:    true,
			wantErr: errEnvStdin,
		},
		{
			name:    "pipe with user and a managed name",
			user:    testRunAs,
			env:     []string{"SHLVL=7"},
			pipe:    true,
			wantErr: errEnvStdin,
		},
		{
			name:    "pipe with an invalid user and env",
			user:    "q7Zx ret",
			env:     []string{"A=1"},
			pipe:    true,
			wantErr: errEnvStdin,
		},
		{
			name:    "pipe with a dash user and env",
			user:    "-x",
			env:     []string{"A=1"},
			pipe:    true,
			wantErr: errEnvStdin,
		},
		{
			name:    "pipe with user and an invalid env name",
			user:    testRunAs,
			env:     []string{"BAD-NAME=x"},
			pipe:    true,
			wantErr: errEnvStdin,
		},
		{
			name:    "pipe with sudo and an invalid env name",
			sudo:    true,
			env:     []string{"BAD-NAME=x"},
			pipe:    true,
			wantErr: errEnvStdin,
		},
		{
			name:    "run with an invalid user and env",
			user:    "q7Zx ret",
			env:     []string{"A=1"},
			wantErr: errUserSpace,
		},
		{
			name:    "run with a dash user and env",
			user:    "-x",
			env:     []string{"A=1"},
			wantErr: errUserDash,
		},
		{
			name:     "run with user and an invalid env name",
			user:     testRunAs,
			env:      []string{"BAD-NAME=x"},
			wantText: "invalid variable name",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "ran")
			c := Cmd{
				Path: "sh",
				Args: []string{"-c", `: > "$1"`, "sh", marker},
				Env:  tt.env,
				User: tt.user,
				Sudo: tt.sudo,
			}
			var err error
			if tt.pipe {
				var stream io.ReadWriteCloser
				var wait func() error
				stream, wait, err = NewLocal().Pipe(context.Background(), c)
				if stream != nil || wait != nil {
					t.Error("Pipe() returned a stream with an error")
				}
			} else {
				err = NewLocal().Run(context.Background(), c)
			}
			switch {
			case tt.wantErr != nil && !errors.Is(err, tt.wantErr):
				t.Errorf("error = %v, want %v", err, tt.wantErr)
			case tt.wantErr == nil && (err == nil || !strings.Contains(err.Error(), tt.wantText)):
				t.Errorf("error = %v, want text %q", err, tt.wantText)
			}
			if err != nil {
				// The error holds the arguments of the command, among them the temporary path.
				text := strings.ReplaceAll(err.Error(), marker, "")
				if strings.Contains(text, secretPart) {
					t.Errorf("error = %q holds the name", err)
				}
			}
			if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("the program ran: stat error = %v", statErr)
			}
		})
	}
}

// TestSSH_Run_user runs a command with User under the sudo of fakeSudo on the server and
// checks the command line it gets; an invalid name gives the server no command.
func TestSSH_Run_user(t *testing.T) {
	requirePrograms(t, "sh", "printf")
	calls := fakeSudo(t)
	srv := newTestServer(t)
	s, _ := newTestSSH(t, srv.target(t))
	value := `it's a "quoted" $HOME value`
	envScript := `printf %s "$MEGA_DOUB_TEST_VAR"`
	var out bytes.Buffer
	c := Cmd{
		Path:   "sh",
		Args:   []string{"-c", envScript},
		Env:    []string{"MEGA_DOUB_TEST_VAR=" + value},
		User:   testRunAs,
		Stdout: &out,
	}
	if err := s.Run(context.Background(), c); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if out.String() != value {
		t.Errorf("output = %q, want %q", out.String(), value)
	}
	want := CommandLine("sudo", "-n", "-u", testRunAs, "--", "env", "-u", "SHELLOPTS", "-u",
		"BASHOPTS", "sh", "-c", userEnvWrapper, "--", "sh", "-c", envScript)
	if lines := srv.takeLines(); !slices.Equal(lines, []string{want}) {
		t.Errorf("command lines = %q, want %q", lines, want)
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	wantLog := "-u " + testRunAs + " env -u SHELLOPTS -u BASHOPTS sh -c " +
		userEnvWrapper + " -- sh -c " + envScript + "\n"
	if string(log) != wantLog {
		t.Errorf("sudo calls = %q, want %q", log, wantLog)
	}
	refused := Cmd{Path: "sh", Args: []string{"-c", ":"}, User: "q7Zx ret"}
	err = s.Run(context.Background(), refused)
	if !errors.Is(err, errUserSpace) {
		t.Errorf("Run() with an invalid user error = %v, want %v", err, errUserSpace)
	}
	if err != nil && strings.Contains(err.Error(), secretPart) {
		t.Errorf("Run() error = %q holds the name", err)
	}
	if lines := srv.takeLines(); len(lines) != 0 {
		t.Errorf("command lines after the refused call = %q, want none", lines)
	}
	pipes := []struct {
		name string
		env  []string
		user string
		sudo bool
	}{
		{name: "invalid user", env: []string{"A=1"}, user: "q7Zx ret"},
		{name: "dash user", env: []string{"A=1"}, user: "-x"},
		{name: "valid user", env: []string{"A=1"}, user: testRunAs},
		{name: "invalid name", env: []string{"BAD-NAME=x"}, user: testRunAs},
		{name: "managed name", env: []string{"SHLVL=7"}, user: testRunAs},
		{name: "sudo and invalid name", env: []string{"BAD-NAME=x"}, sudo: true},
	}
	for _, p := range pipes {
		piped := Cmd{
			Path: "sh", Args: []string{"-c", ":"}, Env: p.env, User: p.user, Sudo: p.sudo,
		}
		if _, _, err = s.Pipe(context.Background(), piped); !errors.Is(err, errEnvStdin) {
			t.Errorf("Pipe() with %s error = %v, want %v", p.name, err, errEnvStdin)
		}
	}
	for _, r := range []struct {
		user string
		want error
	}{{"q7Zx ret", errUserSpace}, {"-x", errUserDash}} {
		c := Cmd{Path: "sh", Args: []string{"-c", ":"}, Env: []string{"A=1"}, User: r.user}
		if err = s.Run(context.Background(), c); !errors.Is(err, r.want) {
			t.Errorf("Run() with user %q and env error = %v, want %v", r.user, err, r.want)
		}
	}
	if lines := srv.takeLines(); len(lines) != 0 {
		t.Errorf("command lines after the refused pipe = %q, want none", lines)
	}
}

// TestUserEnvWrapper_socketStdin runs the wrapper of prepare under User, without
// sudo, on a stdin that cannot be opened again by a path, as the pipe of another user
// under sudo: a socket from socketpair.
func TestUserEnvWrapper_socketStdin(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a socket is refused by /proc/self/fd only on Linux")
	}
	requirePrograms(t, "sh", "printf")
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	reader := os.NewFile(uintptr(fds[0]), "socket-reader")
	writer := os.NewFile(uintptr(fds[1]), "socket-writer")
	defer reader.Close()
	defer writer.Close()
	path := "/proc/self/fd/" + strconv.Itoa(int(reader.Fd()))
	if f, openErr := os.Open(path); openErr == nil {
		f.Close()
		t.Skip("the socket can be opened again by its path")
	}
	value := "it's a \"quoted\" $HOME value\nwith a second line\n\n"
	inv, err := prepare(Cmd{
		Path: "sh", Args: []string{"-c", `printf %s "$MEGA_DOUB_TEST_VAR"`},
		Env: []string{"MEGA_DOUB_TEST_VAR=" + value}, User: testRunAs,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	argv := afterSudo(t, inv.argv)
	data, err := io.ReadAll(inv.stdin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Shutdown(int(writer.Fd()), syscall.SHUT_WR); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	e := exec.Command(argv[0], argv[1:]...)
	e.Stdin, e.Stdout, e.Stderr = reader, &out, &stderr
	if err := e.Run(); err != nil {
		t.Fatalf("wrapper error = %v, stderr = %q", err, stderr.String())
	}
	if out.String() != value {
		t.Errorf("output = %q, want %q", out.String(), value)
	}
}

// TestUserEnvWrapper_inheritedShellOptions starts the invocation of prepare under User as
// sudo -n -u <user> -- does, with the environment kept, in a session whose environment
// carries SHELLOPTS with noexec and BASHOPTS, under every sh: the program starts with
// every value of Env, or the call fails; success without the program is a failure of the
// test. The values reach neither stderr nor, on a failure, stdout.
func TestUserEnvWrapper_inheritedShellOptions(t *testing.T) {
	requirePrograms(t, "sh", "cat", "env")
	envPath, err := exec.LookPath("env")
	if err != nil {
		t.Fatal(err)
	}
	session := []struct{ name, shellopts, bashopts string }{
		{name: "noexec", shellopts: "noexec"},
		{name: "noexec xtrace verbose", shellopts: "noexec:xtrace:verbose"},
		{
			name:      "noexec xtrace verbose with BASHOPTS",
			shellopts: "noexec:xtrace:verbose", bashopts: "extglob:xpg_echo",
		},
	}
	values := []string{"it's a \"q\" $HOME " + secretPart + "\nline2\n", "x" + secretPart}
	for _, shell := range wrapperShells() {
		t.Run(shell.name, func(t *testing.T) {
			if shell.path == "" {
				t.Skip(shell.name + " is not installed")
			}
			bin := t.TempDir()
			if err := os.Symlink(shell.path, filepath.Join(bin, "sh")); err != nil {
				t.Fatal(err)
			}
			for _, tt := range session {
				t.Run(tt.name, func(t *testing.T) {
					c := Cmd{
						Path: envPath, Args: []string{"-0"}, User: testRunAs,
						Env: []string{
							"MEGA_DOUB_TEST_A=" + values[0], "MEGA_DOUB_TEST_B=" + values[1],
						},
					}
					inv, err := prepare(c, true)
					if err != nil {
						t.Fatal(err)
					}
					argv := inv.argv[5:] // without sudo -n -u <user> --
					var out, errOut bytes.Buffer
					e := exec.Command(argv[0], argv[1:]...)
					if argv[0] == "sh" {
						e.Path = filepath.Join(bin, "sh")
					}
					e.Env = []string{
						"PATH=" + bin + ":" + filepath.Dir(envPath) + ":/usr/bin:/bin",
						"SHELLOPTS=" + tt.shellopts,
					}
					if tt.bashopts != "" {
						e.Env = append(e.Env, "BASHOPTS="+tt.bashopts)
					}
					e.Stdin, e.Stdout, e.Stderr = inv.stdin, &out, &errOut
					runErr := e.Run()
					for _, v := range values {
						if strings.Contains(errOut.String(), v) {
							t.Errorf("stderr holds a value: %q", errOut.String())
						}
						if runErr != nil && strings.Contains(out.String(), v) {
							t.Errorf("stdout of the failed call holds a value: %q", out.String())
						}
					}
					if runErr != nil {
						return
					}
					vars := strings.Split(out.String(), "\x00")
					if !slices.Contains(vars, e.Env[0]) {
						t.Fatalf("success without the program: stdout %q, stderr %q",
							out.String(), errOut.String())
					}
					for i, name := range []string{"MEGA_DOUB_TEST_A", "MEGA_DOUB_TEST_B"} {
						if !slices.Contains(vars, name+"="+values[i]) {
							t.Errorf("%s: the program got %q, want %q", name,
								entryOf(vars, name), values[i])
						}
					}
				})
			}
		})
	}
}

// TestUserEnvWrapper_unreadStdin runs the wrapper of prepare under User, without sudo,
// where cat is not available, so the export lines cannot be read: the program must not
// start and the wrapper must fail.
func TestUserEnvWrapper_unreadStdin(t *testing.T) {
	requirePrograms(t, "sh")
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "started")
	inv, err := prepare(Cmd{
		Path: shPath, Args: []string{"-c", `: > "$1"`, "--", marker},
		Env: []string{"MEGA_DOUB_TEST_VAR=value"}, User: testRunAs,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	argv := afterSudo(t, inv.argv)
	argv[0] = shPath
	var stderr bytes.Buffer
	e := exec.Command(argv[0], argv[1:]...)
	e.Env = []string{"PATH=" + t.TempDir()}
	e.Stdin, e.Stderr = inv.stdin, &stderr
	err = e.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
		t.Errorf("wrapper error = %v, want a non-zero exit code, stderr = %q",
			err, stderr.String())
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Error("the program started although the export lines were not read")
	} else if !errors.Is(statErr, os.ErrNotExist) {
		t.Error(statErr)
	}
}

// afterSudo returns the sh -c wrapper of the argv of prepare under User, without
// sudo -n -u <user> -- and the env that drops the shell options.
func afterSudo(t *testing.T, argv []string) []string {
	t.Helper()
	rest := slices.Clone(argv[5:])
	if !slices.Equal(rest[:len(userShellReset)], userShellReset) {
		t.Fatalf("argv = %q, want %q after sudo", argv, userShellReset)
	}
	rest = rest[len(userShellReset):]
	if rest[0] != "sh" || rest[1] != "-c" {
		t.Fatalf("argv = %q, want the wrapper after sudo", argv)
	}
	return rest
}

// userWrapperArgv returns the argv of the wrapper of prepare under User without sudo,
// with the stream that the call would write to its stdin.
func userWrapperArgv(t *testing.T, c Cmd) (argv []string, stream string) {
	t.Helper()
	c.User = testRunAs
	inv, err := prepare(c, true)
	if err != nil {
		t.Fatal(err)
	}
	argv = afterSudo(t, inv.argv)
	data, err := io.ReadAll(inv.stdin)
	if err != nil {
		t.Fatal(err)
	}
	return argv, string(data)
}

// wrapperShell is a sh that can run the wrapper: the program, the argv[0] that selects
// its mode and the arguments before the ones of the wrapper.
type wrapperShell struct {
	name string
	path string
	arg0 string
	pre  []string
}

// wrapperShells returns dash, bash as sh and the sh of busybox; the path of a shell that
// is not installed is empty.
func wrapperShells() []wrapperShell {
	var shells []wrapperShell
	for _, c := range []wrapperShell{
		{name: "dash", arg0: "dash"},
		{name: "bash", arg0: "sh"},
		{name: "busybox", arg0: "busybox", pre: []string{"sh"}},
	} {
		c.path, _ = exec.LookPath(c.name)
		shells = append(shells, c)
	}
	return shells
}

// command returns the process that runs the wrapper argv of userWrapperArgv by the
// shell.
func (s wrapperShell) command(argv []string) *exec.Cmd {
	e := exec.Command(s.path, append(slices.Clone(s.pre), argv[1:]...)...)
	e.Args = append([]string{s.arg0}, e.Args[1:]...)
	return e
}

// stubPath makes a directory of programs that only leave a line in the trace file, one
// for every name, and returns the PATH that holds it before the system directories,
// with the trace file.
func stubPath(t *testing.T, names []string) (path, trace string) {
	t.Helper()
	dir, trace := t.TempDir(), filepath.Join(t.TempDir(), "trace")
	for _, name := range names {
		script := "#!/bin/sh\necho \"$0\" >> '" + trace + "'\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir + ":/usr/bin:/bin", trace
}

// TestUserEnvWrapper_truncatedStdin cuts the stream of the wrapper at every position
// before its end, the empty stream among them, under every shell: the program must not
// start, nothing from the stream must run, no value may reach the output and the
// wrapper must fail. The whole stream starts the program with every value as it is.
func TestUserEnvWrapper_truncatedStdin(t *testing.T) {
	requirePrograms(t, "sh", "cat", "wc")
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	env := []string{
		"MEGA_DOUB_TEST_A=it's mark1",
		"MEGA_DOUB_TEST_B=two\nlines \"q\" $HOME `id` mark2\n\n",
		"MEGA_DOUB_TEST_C=3:\nexport MEGA_DOUB_TEST_D=1 || exit 125\n" +
			`set -- x; exec "$@"; exit 0` + "\nmark3",
	}
	marker := filepath.Join(t.TempDir(), "started")
	names := []string{
		"exit", "exec", "set", "eval", "case", "shift", "MEGA_DOUB_TEST_A",
		"MEGA_DOUB_TEST_D", "x", "3", "1", "0",
	}
	for n := 1; n <= len("export"); n++ {
		names = append(names, "export"[:n])
	}
	stubs, trace := stubPath(t, names)
	for _, shell := range wrapperShells() {
		t.Run(shell.name, func(t *testing.T) {
			if shell.path == "" {
				t.Skip(shell.name + " is not installed")
			}
			run := func(argv []string, input string) (string, error) {
				var out bytes.Buffer
				e := shell.command(argv)
				e.Env = []string{"PATH=" + stubs}
				e.Stdin, e.Stdout, e.Stderr = strings.NewReader(input), &out, &out
				err := e.Run()
				return out.String(), err
			}
			argv, stream := userWrapperArgv(t, Cmd{
				Path: shPath, Args: []string{"-c", `: > "$1"`, "--", marker}, Env: env,
			})
			for n := range len(stream) {
				cut := stream[:n]
				t.Run("cut at "+strconv.Itoa(n), func(t *testing.T) {
					out, err := run(argv, cut)
					var exitErr *exec.ExitError
					if !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
						t.Errorf("wrapper error = %v, want a non-zero exit code", err)
					}
					if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
						t.Errorf("the program started on %q: stat error = %v", cut, statErr)
					}
					if data, _ := os.ReadFile(trace); len(data) != 0 {
						t.Errorf("the wrapper ran %q from the stream %q", data, cut)
					}
					if strings.Contains(out, "mark") {
						t.Errorf("the output of the wrapper holds a value: %q", out)
					}
				})
			}
			out, err := run(argv, stream)
			if err != nil {
				t.Fatalf("wrapper error on the whole stream = %v, output = %q", err, out)
			}
			if _, err := os.Stat(marker); err != nil {
				t.Errorf("the program did not start on the whole stream: %v", err)
			}
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			dump := `printf '%s\0' "$MEGA_DOUB_TEST_A" "$MEGA_DOUB_TEST_B" "$MEGA_DOUB_TEST_C"`
			argv, stream = userWrapperArgv(t, Cmd{
				Path: shPath, Args: []string{"-c", dump}, Env: env,
			})
			out, err = run(argv, stream)
			if err != nil {
				t.Fatalf("wrapper error on the whole stream = %v, output = %q", err, out)
			}
			want := ""
			for _, entry := range env {
				_, value, _ := strings.Cut(entry, "=")
				want += value + "\x00"
			}
			if out != want {
				t.Errorf("values = %q, want %q", out, want)
			}
		})
	}
}

// TestUserEnvWrapper_failedExport runs the wrapper of prepare under Bash with a stream
// that names a variable that Bash does not let to assign, UID: the program must not
// start and the wrapper must fail. Bash called as sh
// exits at the failed export by itself; Bash called by another name goes on, so only
// the wrapper stops it.
func TestUserEnvWrapper_failedExport(t *testing.T) {
	requirePrograms(t, "bash", "sh", "cat")
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	for _, shell := range []wrapperShell{
		{name: "bash as sh", path: bashPath, arg0: "sh"},
		{name: "bash", path: bashPath, arg0: "bash"},
	} {
		t.Run(shell.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "started")
			argv, _ := userWrapperArgv(t, Cmd{
				Path: "sh", Args: []string{"-c", `: > "$1"`, "--", marker},
				Env: []string{"MEGA_DOUB_TEST_A=1"},
			})
			stream := userStream([]string{"MEGA_DOUB_TEST_A=1", "UID=7"})
			e := shell.command(argv)
			e.Stdin = strings.NewReader(stream)
			err := e.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
				t.Errorf("wrapper error = %v, want a non-zero exit code", err)
			}
			if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("the program started: stat error = %v", statErr)
			}
		})
	}
}

// envOutput runs the wrapper argv of userWrapperArgv by the shell on the stream with
// the program env -0 and returns its stdout and stderr and the variables of the
// program, split by NUL; the variables are nil when the wrapper failed.
func envOutput(
	t *testing.T, shell wrapperShell, argv []string, stream string,
) (stdout, stderr string, vars []string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	e := shell.command(argv)
	e.Stdin, e.Stdout, e.Stderr = strings.NewReader(stream), &out, &errOut
	err = e.Run()
	if err == nil {
		vars = strings.Split(out.String(), "\x00")
	}
	return out.String(), errOut.String(), vars, err
}

// entryOf returns the entry of vars with the name, or "" when there is none.
func entryOf(vars []string, name string) string {
	for _, v := range vars {
		if strings.HasPrefix(v, name+"=") {
			return v
		}
	}
	return ""
}

// TestUserEnvWrapper_managedNames checks the names that prepare refuses under User and
// the delivery of the other names that the shells treat as special: every name of the
// fixed list is refused with an error that does not hold the value, and every other
// name reaches the program byte by byte under every shell, the wrapper never fails.
func TestUserEnvWrapper_managedNames(t *testing.T) {
	requirePrograms(t, "sh", "cat", "env")
	envPath, err := exec.LookPath("env")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"_", "SHLVL", "BASH_ALIASES", "BASH_CMDS"} {
		t.Run("refused "+name, func(t *testing.T) {
			if !managedNames[name] {
				t.Fatalf("%s is not in managedNames", name)
			}
			_, err := prepare(Cmd{
				Path: "/bin/x", Env: []string{name + "=" + secretPart}, User: testRunAs,
			}, true)
			if !errors.Is(err, errEnvManaged) {
				t.Fatalf("prepare() error = %v, want %v", err, errEnvManaged)
			}
			if strings.Contains(err.Error(), secretPart) {
				t.Errorf("error = %q holds the value", err)
			}
		})
	}
	values := []string{"7", "/tmp/dir", "a b'c", ""}
	names := []string{
		"HOME", "PWD", "PATH", "OLDPWD", "IFS", "OPTARG", "OPTERR", "COLUMNS", "LINES",
		"ENV", "HOSTNAME", "PS4", "MAILCHECK", "BASH_VERSION", "BASH_ENV", "TMOUT",
	}
	for _, shell := range wrapperShells() {
		t.Run(shell.name, func(t *testing.T) {
			if shell.path == "" {
				t.Skip(shell.name + " is not installed")
			}
			for _, name := range names {
				for _, value := range values {
					argv, stream := userWrapperArgv(t, Cmd{
						Path: envPath, Args: []string{"-0"},
						Env: []string{"MEGA_DOUB_TEST_A=1", name + "=" + value},
					})
					out, errOut, vars, runErr := envOutput(t, shell, argv, stream)
					if runErr != nil {
						t.Errorf("%s=%q: the program did not run: %v, stdout %q, stderr %q",
							name, value, runErr, out, errOut)
						continue
					}
					if !slices.Contains(vars, name+"="+value) {
						t.Errorf("%s=%q: the program got %q", name, value, entryOf(vars, name))
					}
				}
			}
		})
	}
}

// TestUserEnvWrapper_specialNames feeds the stream of userStream straight to the
// wrapper for the names that the shells compute or do not let to assign, which prepare
// does not refuse: the program starts only with the value byte by byte, otherwise the
// wrapper fails and the program does not run. It is run under every shell.
func TestUserEnvWrapper_specialNames(t *testing.T) {
	requirePrograms(t, "sh", "cat", "env")
	envPath, err := exec.LookPath("env")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{
		"PIPESTATUS", "BASH_ARGV0", "HISTCMD", "UID", "LINENO", "EUID", "PPID",
		"GROUPS", "RANDOM", "SRANDOM", "SECONDS", "BASHPID", "EPOCHSECONDS",
		"EPOCHREALTIME", "FUNCNAME", "DIRSTACK", "BASH_COMMAND", "BASH_SUBSHELL",
		"BASH_LINENO", "BASH_SOURCE", "BASH_ARGC", "BASH_ARGV", "BASH_VERSINFO",
		"SHELLOPTS", "BASHOPTS", "OPTIND",
	}
	values := []string{"x", "0", "1", "7", "", "a b'c"}
	argv, _ := userWrapperArgv(t, Cmd{
		Path: envPath, Args: []string{"-0"}, Env: []string{"MEGA_DOUB_TEST_A=1"},
	})
	for _, shell := range wrapperShells() {
		t.Run(shell.name, func(t *testing.T) {
			if shell.path == "" {
				t.Skip(shell.name + " is not installed")
			}
			for _, name := range names {
				for _, value := range values {
					stream := userStream([]string{name + "=" + value})
					out, _, vars, runErr := envOutput(t, shell, argv, stream)
					if runErr != nil {
						if out != "" {
							t.Errorf("%s=%q: the wrapper failed after the program ran: %q",
								name, value, out)
						}
						continue
					}
					if !slices.Contains(vars, name+"="+value) {
						t.Errorf("%s=%q: the program started with %q",
							name, value, entryOf(vars, name))
					}
				}
			}
		})
	}
}

// TestUserEnvWrapper_localeWarning runs the wrapper with the locale variables set to a
// locale that is not installed, as Bash warns about it with the value at the export:
// neither stdout nor stderr of the wrapper may hold the value, on the whole stream and
// on a cut one, and the output of the program is its own. It is run under every shell.
func TestUserEnvWrapper_localeWarning(t *testing.T) {
	requirePrograms(t, "sh", "cat", "echo")
	echoPath, err := exec.LookPath("echo")
	if err != nil {
		t.Fatal(err)
	}
	for _, shell := range wrapperShells() {
		t.Run(shell.name, func(t *testing.T) {
			if shell.path == "" {
				t.Skip(shell.name + " is not installed")
			}
			for _, name := range []string{"LC_ALL", "LANG", "LC_CTYPE", "LC_MESSAGES"} {
				argv, stream := userWrapperArgv(t, Cmd{
					Path: echoPath, Args: []string{"ok"},
					Env: []string{name + "=" + secretPart + "_XX.UTF-8"},
				})
				for _, input := range []string{stream, stream[:len(stream)/2]} {
					var out, errOut bytes.Buffer
					e := shell.command(argv)
					e.Stdin, e.Stdout, e.Stderr = strings.NewReader(input), &out, &errOut
					runErr := e.Run()
					if strings.Contains(out.String()+errOut.String(), secretPart) {
						t.Errorf("%s: the output holds the value: %q and %q",
							name, out.String(), errOut.String())
					}
					if input == stream && runErr == nil &&
						(out.String() != "ok\n" || errOut.Len() != 0) {
						t.Errorf("%s: the program output = %q and %q, want ok",
							name, out.String(), errOut.String())
					}
					if input != stream && runErr == nil {
						t.Errorf("%s: the wrapper succeeded on the cut stream", name)
					}
				}
			}
		})
	}
}

// TestUserEnvWrapper_noExternalCommands runs the wrapper of prepare under User with a
// PATH that holds only cat and stubs of the commands that a wrapper could use to check
// the stream: the stubs must never run, on the whole stream and on the stream cut at
// every position, so no value gets into the argv of a process; the whole stream starts
// the program with every value as it is. It is run under every shell.
func TestUserEnvWrapper_noExternalCommands(t *testing.T) {
	requirePrograms(t, "sh", "cat", "env")
	envPath, err := exec.LookPath("env")
	if err != nil {
		t.Fatal(err)
	}
	catPath, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	dir, trace := t.TempDir(), filepath.Join(t.TempDir(), "trace")
	if err := os.Symlink(catPath, filepath.Join(dir, "cat")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"printf", "wc", "[", "test", "expr", "awk", "sed", "head", "tail", "tr",
	} {
		script := "#!/bin/sh\necho \"$0 $*\" >> '" + trace + "'\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{
		"MEGA_DOUB_TEST_A=it's mark1",
		"MEGA_DOUB_TEST_B=two\nlines \"q\" $HOME `id` mark2\n\n",
	}
	for _, shell := range wrapperShells() {
		t.Run(shell.name, func(t *testing.T) {
			if shell.path == "" {
				t.Skip(shell.name + " is not installed")
			}
			run := func(argv []string, input string) (string, error) {
				var out bytes.Buffer
				e := shell.command(argv)
				e.Env = []string{"PATH=" + dir}
				e.Stdin, e.Stdout, e.Stderr = strings.NewReader(input), &out, &out
				err := e.Run()
				return out.String(), err
			}
			argv, stream := userWrapperArgv(t, Cmd{
				Path: envPath, Args: []string{"-0"}, Env: env,
			})
			for n := range len(stream) {
				if out, err := run(argv, stream[:n]); err == nil || out != "" {
					t.Errorf("cut at %d: error = %v, output = %q, want a failure", n, err, out)
				}
			}
			out, err := run(argv, stream)
			if err != nil {
				t.Fatalf("wrapper error on the whole stream = %v, output = %q", err, out)
			}
			vars := strings.Split(out, "\x00")
			for _, entry := range env {
				if !slices.Contains(vars, entry) {
					t.Errorf("the program got %q, want %q among its variables", vars, entry)
				}
			}
			if data, _ := os.ReadFile(trace); len(data) != 0 {
				t.Errorf("the wrapper ran the stubs: %q", data)
			}
		})
	}
}

// TestUserEnvWrapper_traceOff runs the wrapper of prepare under User with xtrace and
// verbose on, as a session of the user may start the sh (SHELLOPTS from pam_env): the
// output before the start of the program must hold no value of Env and no export line,
// on the whole stream and on streams cut at several positions. The whole stream starts
// the program with every value. It is run under every shell.
func TestUserEnvWrapper_traceOff(t *testing.T) {
	requirePrograms(t, "sh", "cat", "env")
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	envPath, err := exec.LookPath("env")
	if err != nil {
		t.Fatal(err)
	}
	env := []string{
		"MEGA_DOUB_TEST_A=it's s3cr3t1",
		"MEGA_DOUB_TEST_B=two\nlines \"q\" $HOME `id` s3cr3t2\n\n",
	}
	out := filepath.Join(t.TempDir(), "values")
	dump := `printf '%s\0' "$MEGA_DOUB_TEST_A" "$MEGA_DOUB_TEST_B" > "$1"`
	for _, shell := range wrapperShells() {
		t.Run(shell.name, func(t *testing.T) {
			if shell.path == "" {
				t.Skip(shell.name + " is not installed")
			}
			argv, stream := userWrapperArgv(t, Cmd{
				Path: envPath, Args: []string{"-u", "SHELLOPTS", shPath, "-c", dump, "--", out},
				Env: env,
			})
			environ := []string{"PATH=/usr/bin:/bin"}
			if shell.name == "bash" {
				environ = append(environ, "SHELLOPTS=xtrace:verbose")
			} else {
				argv = append([]string{argv[0], "-x", "-v"}, argv[1:]...)
			}
			run := func(input string) (string, error) {
				var output bytes.Buffer
				e := shell.command(argv)
				e.Env = environ
				e.Stdin, e.Stdout, e.Stderr = strings.NewReader(input), &output, &output
				err := e.Run()
				return output.String(), err
			}
			check := func(output string) {
				t.Helper()
				if strings.Contains(output, "s3cr3t") {
					t.Errorf("the output of the wrapper holds a value: %q", output)
				}
				if strings.Contains(output, "export") {
					t.Errorf("the output of the wrapper holds an export line: %q", output)
				}
			}
			for _, n := range []int{0, 1, len(stream) / 2, len(stream) - 1} {
				t.Run("cut at "+strconv.Itoa(n), func(t *testing.T) {
					output, err := run(stream[:n])
					if err == nil {
						t.Errorf("wrapper error = nil, want a failure")
					}
					check(output)
				})
			}
			output, err := run(stream)
			if err != nil {
				t.Fatalf("wrapper error on the whole stream = %v, output = %q", err, output)
			}
			check(output)
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			want := ""
			for _, entry := range env {
				_, value, _ := strings.Cut(entry, "=")
				want += value + "\x00"
			}
			if string(data) != want {
				t.Errorf("values = %q, want %q", data, want)
			}
		})
	}
}

// TestUserEnvWrapper_serviceVariables runs the wrapper in an environment that holds the
// names a wrapper could use for itself: an inherited variable of such a name that Env
// does not set must reach the program unchanged, and an Env entry with such a name
// must reach it with its value.
func TestUserEnvWrapper_serviceVariables(t *testing.T) {
	requirePrograms(t, "sh", "env")
	names := []string{"input", "stream", "lines", "data", "mark", "export", "line"}
	envPath, err := exec.LookPath("env")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		env  []string
		want map[string]string
	}{
		{
			name: "env under other names",
			env:  []string{"MEGA_DOUB_TEST_A=1", "MEGA_DOUB_TEST_B=2"},
			want: map[string]string{"MEGA_DOUB_TEST_A": "1", "MEGA_DOUB_TEST_B": "2"},
		},
		{
			name: "env under the service names",
			env:  envOfNames(names, "mine\ninput="),
			want: wantOfNames(names, "mine\ninput="),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argv, stream := userWrapperArgv(t, Cmd{
				Path: envPath, Args: []string{"-0"}, Env: tt.env,
			})
			var out bytes.Buffer
			e := exec.Command(argv[0], argv[1:]...)
			e.Env = append(os.Environ(), envOfNames(names, "preset ")...)
			e.Stdin, e.Stdout = strings.NewReader(stream), &out
			if err := e.Run(); err != nil {
				t.Fatalf("wrapper error = %v", err)
			}
			got := map[string]string{}
			for _, entry := range strings.Split(out.String(), "\x00") {
				name, value, _ := strings.Cut(entry, "=")
				got[name] = value
			}
			for _, name := range names {
				want, set := tt.want[name]
				if !set {
					want = "preset " + name
				}
				if got[name] != want {
					t.Errorf("%s = %q, want %q", name, got[name], want)
				}
			}
			for name, want := range tt.want {
				if got[name] != want {
					t.Errorf("%s = %q, want %q", name, got[name], want)
				}
			}
		})
	}
}

// envOfNames returns NAME=prefix+NAME entries for the names.
func envOfNames(names []string, prefix string) []string {
	var env []string
	for _, name := range names {
		env = append(env, name+"="+prefix+name)
	}
	return env
}

// wantOfNames is envOfNames as a map.
func wantOfNames(names []string, prefix string) map[string]string {
	want := map[string]string{}
	for _, name := range names {
		want[name] = prefix + name
	}
	return want
}
