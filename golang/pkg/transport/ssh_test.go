// cspell:ignore knownhosts keepalive ecdsa gssapi printf Mkfifo RSASHA

package transport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestNewSSH(t *testing.T) {
	valid := config.TargetSettings{
		Name:           "web",
		Transport:      KindSSH,
		Host:           "example.com",
		Port:           22,
		User:           "backup",
		Auth:           []string{"agent", "key", "password"},
		Key:            keyRef,
		Password:       passwordRef,
		KnownHosts:     "/etc/ssh/ssh_known_hosts",
		ConnectTimeout: config.Duration(10 * time.Second),
	}
	// change returns the valid target changed by f.
	change := func(f func(*config.TargetSettings)) config.TargetSettings {
		target := valid
		target.Auth = slices.Clone(valid.Auth)
		f(&target)
		return target
	}
	resolver := mapResolver{}
	type args struct {
		opts []SSHOption
	}
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{
			name: "valid",
			args: args{opts: []SSHOption{WithTarget(valid), WithResolver(resolver)}},
		},
		{
			name: "agent without resolver",
			args: args{opts: []SSHOption{WithTarget(change(func(ts *config.TargetSettings) {
				ts.Auth = []string{"agent"}
			}))}},
		},
		{
			name: "sessions",
			args: args{opts: []SSHOption{
				WithTarget(valid), WithResolver(resolver), WithDataSessions(1),
				WithControlSessions(3),
			}},
		},
		{
			name:    "no target",
			args:    args{opts: []SSHOption{WithResolver(resolver)}},
			wantErr: "ssh target is required",
		},
		{
			name: "local transport",
			args: args{opts: []SSHOption{WithResolver(resolver),
				WithTarget(change(func(ts *config.TargetSettings) { ts.Transport = KindLocal }))}},
			wantErr: `ssh target "web": transport must be ssh`,
		},
		{
			name: "empty host and user",
			args: args{opts: []SSHOption{WithResolver(resolver),
				WithTarget(change(func(ts *config.TargetSettings) { ts.Host, ts.User = "", "" }))}},
			wantErr: `ssh target "web": host is required; user is required`,
		},
		{
			name: "zero port",
			args: args{opts: []SSHOption{WithResolver(resolver),
				WithTarget(change(func(ts *config.TargetSettings) { ts.Port = 0 }))}},
			wantErr: "port must be from 1 to 65535",
		},
		{
			name: "large port",
			args: args{opts: []SSHOption{WithResolver(resolver),
				WithTarget(change(func(ts *config.TargetSettings) { ts.Port = 65536 }))}},
			wantErr: "port must be from 1 to 65535",
		},
		{
			name: "empty auth",
			args: args{opts: []SSHOption{WithResolver(resolver),
				WithTarget(change(func(ts *config.TargetSettings) { ts.Auth = nil }))}},
			wantErr: "auth must not be empty",
		},
		{
			name: "unknown method",
			args: args{opts: []SSHOption{WithResolver(resolver),
				WithTarget(change(func(ts *config.TargetSettings) {
					ts.Auth = append(ts.Auth, "gssapi")
				}))}},
			wantErr: `auth method "gssapi" is unknown`,
		},
		{
			name: "repeated method",
			args: args{opts: []SSHOption{WithResolver(resolver),
				WithTarget(change(func(ts *config.TargetSettings) {
					ts.Auth = append(ts.Auth, "key")
				}))}},
			wantErr: `auth method "key" is repeated`,
		},
		{
			name: "key method without key",
			args: args{opts: []SSHOption{WithResolver(resolver),
				WithTarget(change(func(ts *config.TargetSettings) { ts.Key = "" }))}},
			wantErr: "key is required for the key method",
		},
		{
			name: "key_passphrase without key method",
			args: args{opts: []SSHOption{WithResolver(resolver),
				WithTarget(change(func(ts *config.TargetSettings) {
					ts.Auth = []string{"agent"}
					ts.KeyPassphrase = passphraseRef
				}))}},
			wantErr: "key_passphrase is set without the key method",
		},
		{
			name: "password method without password",
			args: args{opts: []SSHOption{WithResolver(resolver),
				WithTarget(change(func(ts *config.TargetSettings) { ts.Password = "" }))}},
			wantErr: "password is required for the password method",
		},
		{
			name: "empty known_hosts",
			args: args{opts: []SSHOption{WithResolver(resolver),
				WithTarget(change(func(ts *config.TargetSettings) { ts.KnownHosts = "" }))}},
			wantErr: "known_hosts is required",
		},
		{
			name: "relative known_hosts",
			args: args{opts: []SSHOption{WithResolver(resolver),
				WithTarget(change(func(ts *config.TargetSettings) {
					ts.KnownHosts = "known_hosts"
				}))}},
			wantErr: "known_hosts must be an absolute path",
		},
		{
			name: "zero connect_timeout",
			args: args{opts: []SSHOption{WithResolver(resolver),
				WithTarget(change(func(ts *config.TargetSettings) { ts.ConnectTimeout = 0 }))}},
			wantErr: "connect_timeout must be greater than zero",
		},
		{
			name:    "no resolver",
			args:    args{opts: []SSHOption{WithTarget(valid)}},
			wantErr: "secret resolver is required for the key and password methods",
		},
		{
			name: "zero data sessions",
			args: args{opts: []SSHOption{
				WithTarget(valid), WithResolver(resolver), WithDataSessions(0),
			}},
			wantErr: "data sessions must be at least 1",
		},
		{
			name: "zero control sessions",
			args: args{opts: []SSHOption{
				WithTarget(valid), WithResolver(resolver), WithControlSessions(0),
			}},
			wantErr: "control sessions must be at least 1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewSSH(tt.args.opts...)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("NewSSH() error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewSSH() error = %v", err)
			}
			if kind := got.Kind(); kind != KindSSH {
				t.Errorf("Kind() = %q, want %q", kind, KindSSH)
			}
			if err := got.Close(); err != nil {
				t.Errorf("Close() error = %v", err)
			}
		})
	}
}

func TestSSH_Run(t *testing.T) {
	requirePrograms(t, "sh", "cat", "printf")
	srv := newTestServer(t)
	s, _ := newTestSSH(t, srv.target(t))
	value := `it's a "quoted" $HOME value`
	envScript := `printf %s "$MEGA_DOUB_TEST_VAR"`
	env := []string{"MEGA_DOUB_TEST_VAR=" + value}
	long := strings.Repeat("a", 1000) + strings.Repeat("b", stderrLimit)
	type args struct {
		c Cmd
	}
	tests := []struct {
		name      string
		args      args
		wantOut   string
		wantLine  string // command line of the server; empty when nothing reaches it
		wantStdin string
		wantExit  *ExitError
		wantIs    error
	}{
		{
			name:     "arguments",
			args:     args{c: Cmd{Path: "printf", Args: []string{"%s|", "a b", "it's"}}},
			wantOut:  "a b|it's|",
			wantLine: CommandLine("printf", "%s|", "a b", "it's"),
		},
		{
			name:      "stdin",
			args:      args{c: Cmd{Path: "cat", Stdin: strings.NewReader("one\ntwo\n")}},
			wantOut:   "one\ntwo\n",
			wantLine:  CommandLine("cat"),
			wantStdin: "one\ntwo\n",
		},
		{
			name:      "environment",
			args:      args{c: Cmd{Path: "sh", Args: []string{"-c", envScript}, Env: env}},
			wantOut:   value,
			wantLine:  CommandLine("sh", "-c", envWrapper, "--", "sh", "-c", envScript),
			wantStdin: exportLines(env),
		},
		{
			name:     "exit code",
			args:     args{c: Cmd{Path: "sh", Args: []string{"-c", "echo oops >&2; exit 3"}}},
			wantLine: CommandLine("sh", "-c", "echo oops >&2; exit 3"),
			wantExit: &ExitError{
				Path:   "sh",
				Args:   []string{"-c", "echo oops >&2; exit 3"},
				Code:   3,
				Stderr: "oops\n",
			},
		},
		{
			name: "stderr tail",
			args: args{c: Cmd{
				Path: "sh",
				Args: []string{"-c", `printf %s "$1" >&2; exit 1`, "sh", long},
			}},
			wantLine: CommandLine("sh", "-c", `printf %s "$1" >&2; exit 1`, "sh", long),
			wantExit: &ExitError{
				Path:   "sh",
				Args:   []string{"-c", `printf %s "$1" >&2; exit 1`, "sh", long},
				Code:   1,
				Stderr: strings.Repeat("b", stderrLimit),
			},
		},
		{
			name:     "signal",
			args:     args{c: Cmd{Path: "sh", Args: []string{"-c", "kill -TERM $$"}}},
			wantLine: CommandLine("sh", "-c", "kill -TERM $$"),
			wantExit: &ExitError{Path: "sh", Args: []string{"-c", "kill -TERM $$"}, Code: -1},
		},
		{
			name:   "working directory",
			args:   args{c: Cmd{Path: "true", Dir: "/"}},
			wantIs: errDir,
		},
		{
			name: "environment and stdin",
			args: args{c: Cmd{
				Path:  "cat",
				Env:   env,
				Stdin: strings.NewReader("x"),
			}},
			wantIs: errEnvStdin,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv.takeLines()
			srv.takeStdin()
			var out bytes.Buffer
			c := tt.args.c
			c.Stdout = &out
			err := s.Run(context.Background(), c)
			switch {
			case tt.wantExit != nil:
				var exitErr *ExitError
				if !errors.As(err, &exitErr) || !reflect.DeepEqual(exitErr, tt.wantExit) {
					t.Errorf("Run() error = %#v, want %#v", err, tt.wantExit)
				}
			case tt.wantIs != nil:
				if !errors.Is(err, tt.wantIs) {
					t.Errorf("Run() error = %v, want %v", err, tt.wantIs)
				}
			case err != nil:
				t.Errorf("Run() error = %v", err)
			}
			if out.String() != tt.wantOut {
				t.Errorf("output = %q, want %q", out.String(), tt.wantOut)
			}
			var wantLines []string
			if tt.wantLine != "" {
				wantLines = []string{tt.wantLine}
			}
			if lines := srv.takeLines(); !slices.Equal(lines, wantLines) {
				t.Errorf("command lines = %q, want %q", lines, wantLines)
			}
			stdin := srv.takeStdin()
			if tt.wantStdin != "" && !slices.Equal(stdin, []string{tt.wantStdin}) {
				t.Errorf("stdin = %q, want %q", stdin, tt.wantStdin)
			}
		})
	}
}

// TestSSH_Run_sudo runs the environment wrapper under the sudo of fakeSudo on the server.
func TestSSH_Run_sudo(t *testing.T) {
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
		Sudo:   true,
		Stdout: &out,
	}
	if err := s.Run(context.Background(), c); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if out.String() != value {
		t.Errorf("output = %q, want %q", out.String(), value)
	}
	want := CommandLine("sudo", "-n", "--", "sh", "-c", envWrapper, "--", "sh", "-c",
		envScript)
	if lines := srv.takeLines(); !slices.Equal(lines, []string{want}) {
		t.Errorf("command lines = %q, want %q", lines, want)
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(log), "sh -c "+envWrapper+" -- sh -c ") {
		t.Errorf("sudo calls = %q", log)
	}
}

// TestSSH_Run_quote runs the strings of TestQuote and TestCommandLine_sh through the
// server, which runs the command line with sh -c, and compares them byte by byte.
func TestSSH_Run_quote(t *testing.T) {
	requirePrograms(t, "sh", "printf")
	srv := newTestServer(t)
	s, _ := newTestSSH(t, srv.target(t))
	run := func(t *testing.T, args []string) []string {
		t.Helper()
		var out bytes.Buffer
		c := Cmd{
			Path:   "sh",
			Args:   append([]string{"-c", printArgs, "sh"}, args...),
			Stdout: &out,
		}
		if err := s.Run(context.Background(), c); err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		return splitNUL(out.String())
	}
	for _, tt := range quoteStrings {
		t.Run("Quote "+tt.name, func(t *testing.T) {
			if got := run(t, []string{tt.s}); !slices.Equal(got, []string{tt.s}) {
				t.Errorf("sh returned %q, want %q", got, tt.s)
			}
		})
	}
	for _, tt := range commandLineArgs {
		t.Run("CommandLine "+tt.name, func(t *testing.T) {
			if got := run(t, tt.args); !slices.Equal(got, tt.args) {
				t.Errorf("sh returned %q, want %q", got, tt.args)
			}
		})
	}
}

// TestSSH_Run_cancel cancels a running command: SIGTERM goes first, SIGKILL and the close
// of the session follow killDelay later, the result is the error of the context.
func TestSSH_Run_cancel(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	tests := []struct {
		name        string
		script      string
		killDelay   time.Duration // long when SIGTERM must end the program
		wantSignals []string
	}{
		{
			name:        "SIGTERM",
			script:      "echo started; sleep 30",
			killDelay:   time.Minute,
			wantSignals: []string{"TERM"},
		},
		{
			name:        "SIGKILL after the delay",
			script:      "trap '' TERM; echo started; sleep 30",
			killDelay:   200 * time.Millisecond,
			wantSignals: []string{"TERM", "KILL"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setKillDelay(t, tt.killDelay)
			srv := newTestServer(t)
			s, _ := newTestSSH(t, srv.target(t))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			canceled := make(chan time.Time, 1)
			c := Cmd{
				Path: "sh",
				Args: []string{"-c", tt.script},
				Stdout: &onFirstWrite{f: func() {
					canceled <- time.Now()
					cancel()
				}},
			}
			start := time.Now()
			err := s.Run(ctx, c)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Run() error = %v, want %v", err, context.Canceled)
			}
			want := commandText(c.Path, c.Args) + ": " + context.Canceled.Error()
			if err != nil && err.Error() != want {
				t.Errorf("Run() error = %q, want %q", err, want)
			}
			if got := srv.waitSignals(tt.wantSignals); !slices.Equal(got, tt.wantSignals) {
				t.Errorf("signals = %q, want %q", got, tt.wantSignals)
			}
			if slices.Contains(tt.wantSignals, "KILL") {
				requireKillAfter(t, srv, <-canceled, tt.killDelay)
			}
			if elapsed := time.Since(start); elapsed > waitForTestStep {
				t.Errorf("Run() took %v", elapsed)
			}
		})
	}
}

// TestSSH_Run_ended cancels a command whose program has ended while a background child
// still holds the output or a slow stream of the caller holds Run: the server refuses
// SIGTERM, and Run returns the result of the program when the output closes within
// killDelay, or the error of the context when the close after killDelay cuts the output.
func TestSSH_Run_ended(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	tests := []struct {
		name      string
		script    string
		killDelay time.Duration
		slowWrite time.Duration // pause of the first write to Stdout
		wantCode  int           // 0 for no error
		wantCut   bool          // the error of the context
		// wantSignals are the signals that the server has got; nil checks none, as
		// SIGTERM may reach a closed channel.
		wantSignals []string
	}{
		{
			name:        "success",
			script:      "sleep 2 &",
			killDelay:   time.Minute,
			wantSignals: []string{"TERM"},
		},
		{
			name:        "failure",
			script:      "sleep 2 & exit 3",
			killDelay:   time.Minute,
			wantCode:    3,
			wantSignals: []string{"TERM"},
		},
		{
			name:        "output cut after the delay",
			script:      "sleep 30 &",
			killDelay:   200 * time.Millisecond,
			wantCut:     true,
			wantSignals: []string{"TERM", "KILL"},
		},
		{
			name:      "slow stream of the caller",
			script:    "echo data",
			killDelay: 200 * time.Millisecond,
			slowWrite: time.Second,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setKillDelay(t, tt.killDelay)
			srv := newTestServer(t)
			s, _ := newTestSSH(t, srv.target(t))
			if err := s.Run(context.Background(), Cmd{Path: "true"}); err != nil {
				t.Fatalf("Run() of the connection error = %v", err)
			}
			// The cancellation comes after the end of the program, however slow the start;
			// with a slow stream also after the close of the channel by the server. The
			// command under the test is the second one on the server.
			count := srv.endedPrograms
			if tt.slowWrite > 0 {
				count = srv.closedChannels
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			watched := make(chan struct{})
			canceled := make(chan time.Time, 1)
			go func() {
				defer close(watched)
				defer func() {
					canceled <- time.Now()
					cancel()
				}()
				deadline := time.Now().Add(waitForTestStep)
				for count() < 2 {
					if time.Now().After(deadline) {
						t.Errorf("the server has not counted the command in %v",
							waitForTestStep)
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
			}()
			c := Cmd{Path: "sh", Args: []string{"-c", tt.script}}
			if tt.slowWrite > 0 {
				c.Stdout = &onFirstWrite{f: func() { time.Sleep(tt.slowWrite) }}
			}
			err := s.Run(ctx, c)
			<-watched
			var exitErr *ExitError
			switch {
			case tt.wantCut:
				want := commandText(c.Path, c.Args) + ": " + context.Canceled.Error()
				if err == nil || err.Error() != want {
					t.Errorf("Run() error = %v, want %q", err, want)
				}
			case tt.wantCode == 0 && err != nil:
				t.Errorf("Run() error = %v, want nil", err)
			case tt.wantCode != 0 && (!errors.As(err, &exitErr) || exitErr.Code != tt.wantCode):
				t.Errorf("Run() error = %v, want the exit code %d", err, tt.wantCode)
			}
			if tt.wantSignals == nil {
				return
			}
			if got := srv.waitSignals(tt.wantSignals); !slices.Equal(got, tt.wantSignals) {
				t.Errorf("signals = %q, want %q", got, tt.wantSignals)
			}
			if slices.Contains(tt.wantSignals, "KILL") {
				requireKillAfter(t, srv, <-canceled, tt.killDelay)
			}
		})
	}
}

// TestSSH_Run_control runs a command with Control while the only data place is taken.
func TestSSH_Run_control(t *testing.T) {
	requirePrograms(t, "sh", "cat")
	srv := newTestServer(t)
	s, _ := newTestSSH(t, srv.target(t), WithDataSessions(1))
	stream, wait, err := s.Pipe(context.Background(), Cmd{Path: "cat"})
	if err != nil {
		t.Fatalf("Pipe() error = %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- s.Run(context.Background(), Cmd{Path: "true"})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), waitForTestStep)
	defer cancel()
	if err := s.Run(ctx, Cmd{Path: "true", Control: true}); err != nil {
		t.Fatalf("Run() of the control command error = %v", err)
	}
	select {
	case err := <-done:
		t.Fatalf("Run() of the data command did not wait for the place: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	_ = stream.Close()
	if _, err := io.ReadAll(stream); err != nil {
		t.Errorf("ReadAll() error = %v", err)
	}
	if err := wait(); err != nil {
		t.Errorf("wait() error = %v", err)
	}
	if err := <-done; err != nil {
		t.Errorf("Run() of the data command error = %v", err)
	}
}

// TestSSH_held leaves commands whose session channel or exec request has no answer: the
// call returns at the end of its context, and the place stays taken, so no other session
// is asked for until the late session is closed.
func TestSSH_held(t *testing.T) {
	type args struct {
		hold func(*testServer) func()
		pipe bool
	}
	tests := []struct {
		name string
		args args
	}{
		{name: "Run, channel", args: args{hold: (*testServer).holdOpen}},
		{name: "Run, exec", args: args{hold: (*testServer).holdExec}},
		{name: "Pipe, channel", args: args{hold: (*testServer).holdOpen, pipe: true}},
		{name: "Pipe, exec", args: args{hold: (*testServer).holdExec, pipe: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t)
			s, _ := newTestSSH(t, srv.target(t), WithDataSessions(1))
			call := func(ctx context.Context) error {
				if !tt.args.pipe {
					return s.Run(ctx, Cmd{Path: "true"})
				}
				stream, wait, err := s.Pipe(ctx, Cmd{Path: "true"})
				if err == nil {
					_ = stream.Close()
					err = wait()
				}
				return err
			}
			if err := call(context.Background()); err != nil {
				t.Fatalf("first call error = %v", err)
			}
			asked := srv.askedSessions()
			release := tt.args.hold(srv)
			t.Cleanup(release)
			want := "start true: " + context.DeadlineExceeded.Error()
			for _, timeout := range []time.Duration{
				100 * time.Millisecond, 300 * time.Millisecond,
			} {
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				done := make(chan error, 1)
				go func() {
					done <- call(ctx)
				}()
				select {
				case err := <-done:
					if !errors.Is(err, context.DeadlineExceeded) || err.Error() != want {
						t.Errorf("call error = %v, want %q", err, want)
					}
				case <-time.After(waitForTestStep):
					t.Fatal("call did not return at the end of its context")
				}
				cancel()
			}
			if got := srv.askedSessions() - asked; got != 1 {
				t.Errorf("asked sessions = %d, want 1", got)
			}
			release()
			ctx, cancel := context.WithTimeout(context.Background(), waitForTestStep)
			defer cancel()
			if err := call(ctx); err != nil {
				t.Errorf("call after the release error = %v", err)
			}
		})
	}
}

// TestSSH_late answers the session channel or the exec request after the end of the
// context of the command: a program that starts then gets SIGTERM, and SIGKILL after
// killDelay unless it has ended, its output does not reach the streams of the caller,
// and the place is free after the close. A channel opened late starts no program.
func TestSSH_late(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	type args struct {
		hold   func(*testServer) func()
		pipe   bool
		script string
	}
	const chatty = "touch late-ready; echo out; echo err >&2; sleep 60"
	tests := []struct {
		name string
		args args
		// The kill frees the place, so killDelay outlasts the probe of the place.
		killDelay   time.Duration // long when SIGTERM must end the program
		wantStart   bool
		wantSignals []string
	}{
		{
			name:        "Run, SIGTERM",
			args:        args{hold: (*testServer).holdExec, script: chatty},
			killDelay:   time.Minute,
			wantStart:   true,
			wantSignals: []string{"TERM"},
		},
		{
			name: "Pipe, SIGTERM",
			args: args{
				hold: (*testServer).holdExec, pipe: true, script: chatty,
			},
			killDelay:   time.Minute,
			wantStart:   true,
			wantSignals: []string{"TERM"},
		},
		{
			name: "Run, SIGKILL after the delay",
			args: args{
				hold: (*testServer).holdExec, script: "trap '' TERM; " + chatty,
			},
			killDelay:   2 * time.Second,
			wantStart:   true,
			wantSignals: []string{"TERM", "KILL"},
		},
		{
			name: "Pipe, SIGKILL after the delay",
			args: args{
				hold: (*testServer).holdExec, pipe: true,
				script: "trap '' TERM; " + chatty,
			},
			killDelay:   2 * time.Second,
			wantStart:   true,
			wantSignals: []string{"TERM", "KILL"},
		},
		{
			name:      "Run, channel",
			args:      args{hold: (*testServer).holdOpen, script: chatty},
			killDelay: 200 * time.Millisecond,
		},
		{
			name: "Pipe, channel",
			args: args{
				hold: (*testServer).holdOpen, pipe: true, script: chatty,
			},
			killDelay: 200 * time.Millisecond,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setKillDelay(t, tt.killDelay)
			srv := newTestServer(t)
			s, _ := newTestSSH(t, srv.target(t), WithDataSessions(1))
			var stdout, stderr syncBuffer
			call := func(ctx context.Context, c Cmd) error {
				if !tt.args.pipe || c.Path == "true" {
					return s.Run(ctx, c)
				}
				stream, wait, err := s.Pipe(ctx, c)
				if err == nil {
					_ = stream.Close()
					err = wait()
				}
				return err
			}
			if err := call(context.Background(), Cmd{Path: "true"}); err != nil {
				t.Fatalf("first call error = %v", err)
			}
			_ = srv.takeLines()
			closed := srv.closedChannels()
			release := tt.args.hold(srv)
			t.Cleanup(release)
			// A signal before the trap of the program would end it, so the signals wait
			// until the program has made its marker.
			releaseSignal := srv.holdSignal()
			t.Cleanup(releaseSignal)
			ctx, cancel := context.WithTimeout(context.Background(),
				100*time.Millisecond)
			defer cancel()
			c := Cmd{Path: "sh", Args: []string{"-c", tt.args.script}}
			if !tt.args.pipe {
				c.Stdout, c.Stderr = &stdout, &stderr
			}
			start := time.Now()
			err := call(ctx, c)
			want := "start " + commandText(c.Path, c.Args) + ": " +
				context.DeadlineExceeded.Error()
			if !errors.Is(err, context.DeadlineExceeded) || err.Error() != want {
				t.Errorf("call error = %v, want %q", err, want)
			}
			if elapsed := time.Since(start); elapsed > waitForTestStep {
				t.Errorf("call took %v", elapsed)
			}
			release()
			if tt.wantStart {
				marker := filepath.Join(srv.dir, "late-ready")
				eventually(t, "the start of the late program", func() bool {
					_, err := os.Stat(marker)
					return err == nil
				})
				// The program is alive while the signals wait, so its place stays taken.
				asked := srv.askedSessions()
				probe, cancelProbe := context.WithTimeout(context.Background(),
					200*time.Millisecond)
				wantProbe := "start true: " + context.DeadlineExceeded.Error()
				err := call(probe, Cmd{Path: "true"})
				cancelProbe()
				if !errors.Is(err, context.DeadlineExceeded) ||
					err.Error() != wantProbe {
					t.Errorf("call during the late program error = %v, want %q", err,
						wantProbe)
				}
				if got := srv.askedSessions() - asked; got != 0 {
					t.Errorf("sessions asked during the late program = %d, want 0", got)
				}
			}
			releaseSignal()
			if tt.wantStart {
				eventually(t, "the close of the late session", func() bool {
					return srv.closedChannels() > closed
				})
			}
			next, stop := context.WithTimeout(context.Background(), waitForTestStep)
			defer stop()
			if err := call(next, Cmd{Path: "true"}); err != nil {
				t.Errorf("call after the late session error = %v", err)
			}
			wantLines := []string{CommandLine("true")}
			if tt.wantStart {
				wantLines = []string{CommandLine(c.Path, c.Args...),
					CommandLine("true")}
			}
			if got := srv.takeLines(); !slices.Equal(got, wantLines) {
				t.Errorf("command lines = %q, want %q", got, wantLines)
			}
			if got := srv.waitSignals(tt.wantSignals); !slices.Equal(got, tt.wantSignals) {
				t.Errorf("signals = %q, want %q", got, tt.wantSignals)
			}
			if slices.Contains(tt.wantSignals, "KILL") {
				// The timer of the late session starts after the answer to its exec.
				answered, ok := srv.execAnsweredAt(CommandLine(c.Path, c.Args...))
				if !ok {
					t.Fatal("the server has not answered the exec of the late program")
				}
				requireKillAfter(t, srv, answered, tt.killDelay)
			}
			if out, errOut := stdout.String(), stderr.String(); out != "" || errOut != "" {
				t.Errorf("late output reached the caller: stdout %q, stderr %q", out,
					errOut)
			}
		})
	}
}

// requireKillAfter checks that SIGKILL has come to the server not earlier than delay
// after since, a moment before the start of the timer of the client.
func requireKillAfter(
	t *testing.T, srv *testServer, since time.Time, delay time.Duration,
) {
	t.Helper()
	arrived, ok := srv.signalArrivedAt("KILL")
	if !ok {
		t.Error("SIGKILL has not come")
		return
	}
	if got := arrived.Sub(since); got < delay {
		t.Errorf("SIGKILL came %v after the start, want at least %v", got, delay)
	}
}

// streamErrWriter fails every write with err.
type streamErrWriter struct {
	err error
}

// Write returns the error.
func (w streamErrWriter) Write([]byte) (int, error) {
	return 0, w.err
}

// TestSSH_Run_streams fails a stream of the caller: the command still ends, and Run
// returns the failure of the stream.
func TestSSH_Run_streams(t *testing.T) {
	requirePrograms(t, "sh", "head", "cat")
	srv := newTestServer(t)
	s, _ := newTestSSH(t, srv.target(t))
	errStream := errors.New("stream failed")
	// The output is larger than the window of the channel: a blocked reader would hang.
	tests := []struct {
		name string
		c    Cmd
	}{
		{
			name: "stdout",
			c: Cmd{
				Path:   "head",
				Args:   []string{"-c", "4194304", "/dev/zero"},
				Stdout: streamErrWriter{err: errStream},
			},
		},
		{
			name: "stderr",
			c: Cmd{
				Path:   "sh",
				Args:   []string{"-c", "head -c 4194304 /dev/zero >&2"},
				Stderr: streamErrWriter{err: errStream},
			},
		},
		{
			name: "stdin",
			c:    Cmd{Path: "cat", Stdin: iotest.ErrReader(errStream), Stdout: io.Discard},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), waitForTestStep)
			defer cancel()
			err := s.Run(ctx, tt.c)
			want := commandText(tt.c.Path, tt.c.Args) + ": " + errStream.Error()
			if !errors.Is(err, errStream) || err.Error() != want {
				t.Errorf("Run() error = %v, want %q", err, want)
			}
		})
	}
}

func TestSSH_Pipe(t *testing.T) {
	requirePrograms(t, "sh", "cat")
	srv := newTestServer(t)
	s, _ := newTestSSH(t, srv.target(t))
	type args struct {
		c Cmd
	}
	tests := []struct {
		name     string
		args     args
		input    string
		wantOut  string
		wantExit *ExitError
		wantIs   error
	}{
		{
			name:    "echo",
			args:    args{c: Cmd{Path: "cat"}},
			input:   "hello\nworld\n",
			wantOut: "hello\nworld\n",
		},
		{
			name:    "exit code",
			args:    args{c: Cmd{Path: "sh", Args: []string{"-c", "cat; exit 4"}}},
			input:   "x",
			wantOut: "x",
			wantExit: &ExitError{
				Path: "sh",
				Args: []string{"-c", "cat; exit 4"},
				Code: 4,
			},
		},
		{
			name:   "stdin set",
			args:   args{c: Cmd{Path: "cat", Stdin: strings.NewReader("")}},
			wantIs: errPipeStream,
		},
		{
			name:   "stdout set",
			args:   args{c: Cmd{Path: "cat", Stdout: io.Discard}},
			wantIs: errPipeStream,
		},
		{
			name:   "environment",
			args:   args{c: Cmd{Path: "cat", Env: []string{"MEGA_DOUB_TEST_VAR=x"}}},
			wantIs: errEnvStdin,
		},
		{
			name:   "working directory",
			args:   args{c: Cmd{Path: "cat", Dir: "/"}},
			wantIs: errDir,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv.takeLines()
			stream, wait, err := s.Pipe(context.Background(), tt.args.c)
			if tt.wantIs != nil {
				if !errors.Is(err, tt.wantIs) {
					t.Errorf("Pipe() error = %v, want %v", err, tt.wantIs)
				}
				if lines := srv.takeLines(); len(lines) != 0 {
					t.Errorf("command lines = %q, want none", lines)
				}
				return
			}
			if err != nil {
				t.Fatalf("Pipe() error = %v", err)
			}
			if _, err := io.WriteString(stream, tt.input); err != nil {
				t.Errorf("Write() error = %v", err)
			}
			if err := stream.Close(); err != nil {
				t.Errorf("Close() error = %v", err)
			}
			out, err := io.ReadAll(stream)
			if err != nil {
				t.Errorf("ReadAll() error = %v", err)
			}
			if string(out) != tt.wantOut {
				t.Errorf("output = %q, want %q", out, tt.wantOut)
			}
			err = wait()
			if tt.wantExit != nil {
				var exitErr *ExitError
				if !errors.As(err, &exitErr) || !reflect.DeepEqual(exitErr, tt.wantExit) {
					t.Errorf("wait() error = %#v, want %#v", err, tt.wantExit)
				}
			} else if err != nil {
				t.Errorf("wait() error = %v", err)
			}
			if again := wait(); again != err {
				t.Errorf("repeated wait() = %v, want %v", again, err)
			}
		})
	}
}

// TestSSH_Pipe_place checks that the place of a Pipe command is free after the end of
// the remote program, before the wait function.
func TestSSH_Pipe_place(t *testing.T) {
	srv := newTestServer(t)
	s, _ := newTestSSH(t, srv.target(t), WithDataSessions(1))
	stream, wait, err := s.Pipe(context.Background(), Cmd{Path: "true"})
	if err != nil {
		t.Fatalf("Pipe() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), waitForTestStep)
	defer cancel()
	if err := s.Run(ctx, Cmd{Path: "true"}); err != nil {
		t.Errorf("Run() error = %v", err)
	}
	_ = stream.Close()
	if err := wait(); err != nil {
		t.Errorf("wait() error = %v", err)
	}
}

func TestSSH_Dial(t *testing.T) {
	requirePrograms(t, "cat")
	srv := newTestServer(t)
	s, _ := newTestSSH(t, srv.target(t), WithDataSessions(1))
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = echo.Close() })
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			go func() {
				_, _ = io.Copy(conn, conn)
				_ = conn.Close()
			}()
		}
	}()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closed.Addr().String()
	_ = closed.Close()
	// The only data place is taken: Dial needs none.
	stream, wait, err := s.Pipe(context.Background(), Cmd{Path: "cat"})
	if err != nil {
		t.Fatalf("Pipe() error = %v", err)
	}
	defer func() {
		_ = stream.Close()
		_, _ = io.ReadAll(stream)
		_ = wait()
	}()
	type args struct {
		network string
		address string
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{name: "tcp", args: args{network: "tcp", address: echo.Addr().String()}},
		{name: "refused", args: args{network: "tcp", address: closedAddr}, wantErr: true},
		{name: "udp", args: args{network: "udp", address: echo.Addr().String()}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), waitForTestStep)
			defer cancel()
			conn, err := s.Dial(ctx, tt.args.network, tt.args.address)
			if tt.wantErr {
				if err == nil {
					_ = conn.Close()
					t.Fatal("Dial() error = nil, want an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("Dial() error = %v", err)
			}
			defer func() { _ = conn.Close() }()
			// The channel has no deadlines: the close ends a read that waits too long.
			timer := time.AfterFunc(waitForTestStep, func() { _ = conn.Close() })
			defer timer.Stop()
			if _, err := io.WriteString(conn, "ping"); err != nil {
				t.Fatalf("Write() error = %v", err)
			}
			got := make([]byte, 4)
			if _, err := io.ReadFull(conn, got); err != nil || string(got) != "ping" {
				t.Errorf("Read() = %q, %v, want %q", got, err, "ping")
			}
		})
	}
}

func TestSSH_ReadFile(t *testing.T) {
	requirePrograms(t, "sh", "cat")
	calls := fakeSudo(t)
	srv := newTestServer(t)
	s, _ := newTestSSH(t, srv.target(t))
	dir := t.TempDir()
	path := filepath.Join(dir, "file with ' quote")
	if err := os.WriteFile(path, []byte("content\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The server runs the commands in its directory, so "./-" is found there.
	dash := filepath.Join(srv.dir, "-")
	if err := os.WriteFile(dash, []byte("dash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	type args struct {
		path string
		opts []ReadOption
	}
	tests := []struct {
		name     string
		args     args
		want     string
		wantLine string
		wantCode int // code of *ExitError, 0 for success
	}{
		{name: "file", args: args{path: path}, want: "content\n",
			wantLine: CommandLine("cat", "--", path)},
		{
			name:     "sudo",
			args:     args{path: path, opts: []ReadOption{WithSudo()}},
			want:     "content\n",
			wantLine: CommandLine("sudo", "-n", "--", "cat", "--", path),
		},
		{name: "dash", args: args{path: "-"}, want: "dash\n",
			wantLine: CommandLine("cat", "--", "./-")},
		{
			name:     "missing",
			args:     args{path: filepath.Join(dir, "missing")},
			wantLine: CommandLine("cat", "--", filepath.Join(dir, "missing")),
			wantCode: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv.takeLines()
			got, err := s.ReadFile(context.Background(), tt.args.path, tt.args.opts...)
			if tt.wantCode != 0 {
				var exitErr *ExitError
				if !errors.As(err, &exitErr) || exitErr.Code != tt.wantCode {
					t.Errorf("ReadFile() error = %v, want exit code %d", err, tt.wantCode)
				}
			} else if err != nil {
				t.Errorf("ReadFile() error = %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("ReadFile() = %q, want %q", got, tt.want)
			}
			if lines := srv.takeLines(); !slices.Equal(lines, []string{tt.wantLine}) {
				t.Errorf("command lines = %q, want %q", lines, tt.wantLine)
			}
		})
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if want := "cat -- " + path + "\n"; string(log) != want {
		t.Errorf("sudo calls = %q, want %q", log, want)
	}
}

func TestSSH_Close(t *testing.T) {
	tests := []struct {
		name    string
		connect bool
	}{
		{name: "before the connection"},
		{name: "after the connection", connect: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t)
			s, _ := newTestSSH(t, srv.target(t))
			if tt.connect {
				if err := s.Run(context.Background(), Cmd{Path: "true"}); err != nil {
					t.Fatalf("Run() error = %v", err)
				}
			}
			for range 2 {
				if err := s.Close(); err != nil {
					t.Errorf("Close() error = %v", err)
				}
			}
			err := s.Run(context.Background(), Cmd{Path: "true"})
			want := "start true: ssh " + srv.addr() + ": transport is closed"
			if !errors.Is(err, errTransportClosed) || err.Error() != want {
				t.Errorf("Run() error = %v, want %q", err, want)
			}
			wantConnections := 0
			if tt.connect {
				wantConnections = 1
			}
			if got := srv.connections(); got != wantConnections {
				t.Errorf("connections = %d, want %d", got, wantConnections)
			}
		})
	}
}

// TestSSH_auth tries the methods of auth: their order, the skip of the methods that are
// not ready, and the publickey method shared by the agent and the key.
func TestSSH_auth(t *testing.T) {
	requirePrograms(t, "sh")
	agentKey, fileKey, otherKey := newEd25519Key(t), newEd25519Key(t), newEd25519Key(t)
	sock := startAgent(t, agentKey)
	otherSock := startAgent(t, otherKey)
	plainKey := privateKeyPEM(t, fileKey, "")
	encryptedKey := privateKeyPEM(t, fileKey, testPassphrase)
	fingerprint := func(key any) string {
		return ssh.FingerprintSHA256(newSigner(t, key).PublicKey())
	}
	tests := []struct {
		name        string
		auth        []string
		secrets     mapResolver
		passphrase  bool   // the target has key_passphrase
		sock        string // SSH_AUTH_SOCK
		wantMethods []string
		wantKeys    []string // fingerprints of the offered keys in their order
		wantErr     []string // parts of the error text
		wantLog     string
	}{
		{
			name:        "password",
			auth:        []string{"password"},
			secrets:     mapResolver{passwordRef: testPassword},
			wantMethods: []string{"password"},
		},
		{
			name:        "key",
			auth:        []string{"key"},
			secrets:     mapResolver{keyRef: plainKey},
			wantMethods: []string{"publickey"},
		},
		{
			name:        "key with passphrase",
			auth:        []string{"key"},
			secrets:     mapResolver{keyRef: encryptedKey, passphraseRef: testPassphrase},
			passphrase:  true,
			wantMethods: []string{"publickey"},
		},
		{
			name:        "agent",
			auth:        []string{"agent"},
			secrets:     mapResolver{},
			sock:        sock,
			wantMethods: []string{"publickey"},
		},
		{
			name:        "agent and key in one method before the password",
			auth:        []string{"agent", "password", "key"},
			secrets:     mapResolver{passwordRef: "wrong", keyRef: plainKey},
			sock:        otherSock,
			wantMethods: []string{"publickey"},
			wantKeys:    []string{fingerprint(otherKey), fingerprint(fileKey)},
		},
		{
			name:        "key in the place of the agent without socket",
			auth:        []string{"agent", "password", "key"},
			secrets:     mapResolver{passwordRef: testPassword, keyRef: plainKey},
			wantMethods: []string{"publickey"},
			wantKeys:    []string{fingerprint(fileKey)},
			wantLog: `level=DEBUG msg="ssh auth method skipped" method=agent ` +
				`reason="SSH_AUTH_SOCK is not set"`,
		},
		{
			name:        "agent without socket",
			auth:        []string{"agent", "password"},
			secrets:     mapResolver{passwordRef: testPassword},
			wantMethods: []string{"password"},
			wantLog: `level=DEBUG msg="ssh auth method skipped" method=agent ` +
				`reason="SSH_AUTH_SOCK is not set"`,
		},
		{
			name:        "broken key",
			auth:        []string{"key", "password"},
			secrets:     mapResolver{keyRef: "not a key", passwordRef: testPassword},
			wantMethods: []string{"password"},
			wantLog:     `level=WARN msg="ssh auth method skipped" method=key`,
		},
		{
			name: "wrong passphrase",
			auth: []string{"key", "password"},
			secrets: mapResolver{
				keyRef: encryptedKey, passphraseRef: "wrong", passwordRef: testPassword,
			},
			passphrase:  true,
			wantMethods: []string{"password"},
			wantLog:     `level=WARN msg="ssh auth method skipped" method=key`,
		},
		{
			name:        "unresolved password",
			auth:        []string{"password", "key"},
			secrets:     mapResolver{keyRef: plainKey},
			wantMethods: []string{"publickey"},
			wantLog:     `level=WARN msg="ssh auth method skipped" method=password`,
		},
		{
			name:        "rejected password then key",
			auth:        []string{"password", "key"},
			secrets:     mapResolver{passwordRef: "wrong", keyRef: plainKey},
			wantMethods: []string{"password", "publickey"},
		},
		{
			name: "rejected key then password",
			auth: []string{"key", "password"},
			secrets: mapResolver{
				keyRef: privateKeyPEM(t, otherKey, ""), passwordRef: testPassword,
			},
			wantMethods: []string{"publickey", "password"},
		},
		{
			name:    "no method is ready",
			auth:    []string{"agent"},
			secrets: mapResolver{},
			wantErr: []string{"no auth method is ready: agent: SSH_AUTH_SOCK is not set"},
		},
		{
			name:    "all methods rejected",
			auth:    []string{"agent", "password"},
			secrets: mapResolver{passwordRef: "wrong"},
			wantErr: []string{
				"unable to authenticate",
				"; skipped auth methods: agent: SSH_AUTH_SOCK is not set",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t)
			srv.authorize(newSigner(t, agentKey).PublicKey())
			srv.authorize(newSigner(t, fileKey).PublicKey())
			t.Setenv("SSH_AUTH_SOCK", tt.sock)
			target := srv.target(t)
			target.Auth = tt.auth
			target.Key = keyRef
			if tt.passphrase {
				target.KeyPassphrase = passphraseRef
			}
			s, logs := newTestSSH(t, target, WithResolver(tt.secrets))
			err := s.Run(context.Background(), Cmd{Path: "true"})
			if len(tt.wantErr) > 0 {
				prefix := "start true: ssh " + srv.addr() + ": "
				if err == nil || !strings.HasPrefix(err.Error(), prefix) {
					t.Fatalf("Run() error = %v, want the prefix %q", err, prefix)
				}
				for _, part := range tt.wantErr {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("Run() error = %v, want it to contain %q", err, part)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if got := srv.authMethods(); !slices.Equal(got, tt.wantMethods) {
				t.Errorf("auth methods = %q, want %q", got, tt.wantMethods)
			}
			if got := srv.offeredKeys(); tt.wantKeys != nil && !slices.Equal(got, tt.wantKeys) {
				t.Errorf("offered keys = %q, want %q", got, tt.wantKeys)
			}
			if tt.wantLog != "" && !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("logs = %q, want them to contain %q", logs, tt.wantLog)
			}
			connected := fmt.Sprintf(`level=INFO msg="ssh connected" host=127.0.0.1 `+
				`port=%d user=%s`, srv.port(), testUser)
			if !strings.Contains(logs.String(), connected) {
				t.Errorf("logs = %q, want them to contain %q", logs, connected)
			}
			for _, value := range []string{testPassword, testPassphrase} {
				if strings.Contains(logs.String(), value) {
					t.Errorf("logs = %q contain a secret", logs)
				}
			}
		})
	}
}

// TestSSH_hostKey checks the refusals of the host key: the error names the address, the
// SHA256 fingerprint and the type of the key of the server.
func TestSSH_hostKey(t *testing.T) {
	hostKey := newSigner(t, newEd25519Key(t))
	srv := newTestServer(t, hostKey)
	fingerprint := ssh.FingerprintSHA256(hostKey.PublicKey()) + " (ssh-ed25519)"
	prefix := "start true: ssh " + srv.addr() + ": "
	otherKey := newSigner(t, newEd25519Key(t)).PublicKey()
	otherType := newSigner(t, newECDSAKey(t)).PublicKey()
	tests := []struct {
		name  string
		lines []string // lines of known_hosts
		want  string
	}{
		{name: "empty known_hosts", want: prefix + "unknown host key " + fingerprint},
		{
			name:  "unknown host",
			lines: []string{knownHostsLine("127.0.0.1:1", hostKey.PublicKey())},
			want:  prefix + "unknown host key " + fingerprint,
		},
		{
			name:  "changed key",
			lines: []string{knownHostsLine(srv.addr(), otherKey)},
			want:  prefix + "host key mismatch " + fingerprint,
		},
		{
			name:  "key of another type",
			lines: []string{knownHostsLine(srv.addr(), otherType)},
			want:  prefix + "host key mismatch " + fingerprint,
		},
		{
			name:  "revoked key",
			lines: []string{"@revoked " + knownHostsLine(srv.addr(), hostKey.PublicKey())},
			want:  prefix + "revoked host key " + fingerprint,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := srv.target(t)
			target.KnownHosts = writeKnownHosts(t, tt.lines...)
			s, _ := newTestSSH(t, target)
			err := s.Run(context.Background(), Cmd{Path: "true"})
			if err == nil || !strings.HasPrefix(err.Error(), tt.want) {
				t.Errorf("Run() error = %v, want the prefix %q", err, tt.want)
			}
			if lines := srv.takeLines(); len(lines) != 0 {
				t.Errorf("command lines = %q, want none", lines)
			}
		})
	}
}

func Test_hostKeyAlgorithms(t *testing.T) {
	addr := "127.0.0.1:2222"
	rsaKey := newSigner(t, newRSAKey(t)).PublicKey()
	ecdsaKey := newSigner(t, newECDSAKey(t)).PublicKey()
	ed25519Key := newSigner(t, newEd25519Key(t)).PublicKey()
	type args struct {
		lines []string // lines of known_hosts
	}
	tests := []struct {
		name      string
		args      args
		wantFirst []string // first algorithms, the known types
	}{
		{name: "empty known_hosts"},
		{
			name: "other host",
			args: args{lines: []string{knownHostsLine("10.0.0.1:22", rsaKey)}},
		},
		{
			name:      "RSA",
			args:      args{lines: []string{knownHostsLine(addr, rsaKey)}},
			wantFirst: []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256},
		},
		{
			name: "ECDSA and ed25519",
			args: args{lines: []string{
				knownHostsLine(addr, ecdsaKey), knownHostsLine(addr, ed25519Key),
			}},
			wantFirst: []string{ecdsaKey.Type(), ed25519Key.Type()},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check, err := knownhosts.New(writeKnownHosts(t, tt.args.lines...))
			if err != nil {
				t.Fatal(err)
			}
			got, err := hostKeyAlgorithms(check, addr)
			if err != nil {
				t.Fatalf("hostKeyAlgorithms() error = %v", err)
			}
			if !slices.Equal(got[:min(len(tt.wantFirst), len(got))], tt.wantFirst) {
				t.Errorf("hostKeyAlgorithms() = %q, want the start %q", got, tt.wantFirst)
			}
			// The defaults keep the strong algorithms of every key type.
			for _, want := range []string{
				ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoRSASHA256,
			} {
				if !slices.Contains(got, want) {
					t.Errorf("hostKeyAlgorithms() = %q, want %q in it", got, want)
				}
			}
			for _, algorithm := range got {
				if algorithm == ssh.KeyAlgoRSA || strings.Contains(algorithm, "-cert-") {
					t.Errorf("hostKeyAlgorithms() = %q, want no %q", got, algorithm)
				}
			}
			if len(slices.Compact(slices.Sorted(slices.Values(got)))) != len(got) {
				t.Errorf("hostKeyAlgorithms() = %q has repeats", got)
			}
		})
	}
}

// TestSSH_hostKeyAlgorithms connects to a server with three host keys while known_hosts
// has only one of them: the known type is negotiated.
func TestSSH_hostKeyAlgorithms(t *testing.T) {
	keys := []ssh.Signer{
		newSigner(t, newEd25519Key(t)),
		newSigner(t, newECDSAKey(t)),
		newSigner(t, newRSAKey(t)),
	}
	srv := newTestServer(t, keys...)
	for _, key := range keys {
		t.Run(key.PublicKey().Type(), func(t *testing.T) {
			target := srv.target(t)
			target.KnownHosts = writeKnownHosts(t, knownHostsLine(srv.addr(), key.PublicKey()))
			s, _ := newTestSSH(t, target)
			if err := s.Run(context.Background(), Cmd{Path: "true"}); err != nil {
				t.Errorf("Run() error = %v", err)
			}
		})
	}
}

// TestSSH_connect checks the one attempt to connect: its failure is kept, the timeout
// covers the handshake, Close stops it and a caller leaves it by its context.
func TestSSH_connect(t *testing.T) {
	t.Run("failure is kept", func(t *testing.T) {
		raw := newRawServer(t, true)
		s, _ := newTestSSH(t, raw.target(t, waitForTestStep))
		first := s.Run(context.Background(), Cmd{Path: "true"})
		second := s.Run(context.Background(), Cmd{Path: "true"})
		prefix := "start true: ssh " + raw.listener.Addr().String() + ": "
		if first == nil || !strings.HasPrefix(first.Error(), prefix) {
			t.Fatalf("Run() error = %v, want the prefix %q", first, prefix)
		}
		if second == nil || second.Error() != first.Error() {
			t.Errorf("second Run() error = %v, want %v", second, first)
		}
		if got := raw.count.Load(); got != 1 {
			t.Errorf("connections = %d, want 1", got)
		}
	})
	t.Run("timeout of the handshake", func(t *testing.T) {
		raw := newRawServer(t, false)
		s, _ := newTestSSH(t, raw.target(t, 200*time.Millisecond))
		start := time.Now()
		err := s.Run(context.Background(), Cmd{Path: "true"})
		want := "start true: ssh " + raw.listener.Addr().String() +
			": connect timeout 200ms exceeded"
		if err == nil || err.Error() != want {
			t.Errorf("Run() error = %v, want %q", err, want)
		}
		if elapsed := time.Since(start); elapsed > waitForTestStep {
			t.Errorf("Run() took %v", elapsed)
		}
	})
	t.Run("close during the attempt", func(t *testing.T) {
		raw := newRawServer(t, false)
		s, _ := newTestSSH(t, raw.target(t, time.Minute))
		done := make(chan error, 1)
		go func() {
			done <- s.Run(context.Background(), Cmd{Path: "true"})
		}()
		<-raw.accepted
		if err := s.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
		select {
		case err := <-done:
			if !errors.Is(err, errTransportClosed) {
				t.Errorf("Run() error = %v, want %v", err, errTransportClosed)
			}
		case <-time.After(waitForTestStep):
			t.Fatal("Run() did not return after Close()")
		}
	})
	t.Run("caller leaves the wait", func(t *testing.T) {
		raw := newRawServer(t, false)
		s, _ := newTestSSH(t, raw.target(t, time.Minute))
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		err := s.Run(ctx, Cmd{Path: "true"})
		want := "start true: " + context.DeadlineExceeded.Error()
		if !errors.Is(err, context.DeadlineExceeded) || err.Error() != want {
			t.Errorf("Run() error = %v, want %q", err, want)
		}
	})
	t.Run("step that ignores the context", func(t *testing.T) {
		srv := newTestServer(t)
		target := srv.target(t)
		target.Auth = []string{"password"}
		target.ConnectTimeout = config.Duration(200 * time.Millisecond)
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		s, _ := newTestSSH(t, target, WithResolver(blockingResolver(release)))
		start := time.Now()
		done := make(chan error, 1)
		go func() {
			done <- s.Run(context.Background(), Cmd{Path: "true"})
		}()
		select {
		case err := <-done:
			want := "start true: ssh " + srv.addr() + ": connect timeout 200ms exceeded"
			if err == nil || err.Error() != want {
				t.Errorf("Run() error = %v, want %q", err, want)
			}
		case <-time.After(waitForTestStep):
			t.Fatal("Run() did not return at connect_timeout")
		}
		// The bound keeps a wait several times longer than connect_timeout visible.
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("Run() took %v, want about 200ms", elapsed)
		}
	})
	t.Run("known_hosts is a FIFO", func(t *testing.T) {
		srv := newTestServer(t)
		target := srv.target(t)
		target.KnownHosts = filepath.Join(t.TempDir(), "known_hosts")
		if err := syscall.Mkfifo(target.KnownHosts, 0o600); err != nil {
			t.Fatal(err)
		}
		s, _ := newTestSSH(t, target)
		ctx, cancel := context.WithTimeout(context.Background(), waitForTestStep)
		defer cancel()
		err := s.Run(ctx, Cmd{Path: "true"})
		want := "start true: ssh " + srv.addr() + ": known_hosts " + target.KnownHosts +
			" is not a regular file"
		if err == nil || err.Error() != want {
			t.Errorf("Run() error = %v, want %q", err, want)
		}
	})
	t.Run("silent agent", func(t *testing.T) {
		srv := newTestServer(t)
		sock, _ := startSilentAgent(t)
		t.Setenv("SSH_AUTH_SOCK", sock)
		target := srv.target(t)
		target.Auth = []string{"agent", "password"}
		target.ConnectTimeout = config.Duration(200 * time.Millisecond)
		s, _ := newTestSSH(t, target)
		start := time.Now()
		err := s.Run(context.Background(), Cmd{Path: "true"})
		want := "start true: ssh " + srv.addr() + ": connect timeout 200ms exceeded"
		if err == nil || err.Error() != want {
			t.Errorf("Run() error = %v, want %q", err, want)
		}
		if elapsed := time.Since(start); elapsed > waitForTestStep {
			t.Errorf("Run() took %v", elapsed)
		}
	})
	t.Run("close during the wait for the agent", func(t *testing.T) {
		srv := newTestServer(t)
		sock, accepted := startSilentAgent(t)
		t.Setenv("SSH_AUTH_SOCK", sock)
		target := srv.target(t)
		target.Auth = []string{"agent", "password"}
		target.ConnectTimeout = config.Duration(time.Minute)
		s, _ := newTestSSH(t, target)
		done := make(chan error, 1)
		go func() {
			done <- s.Run(context.Background(), Cmd{Path: "true"})
		}()
		<-accepted
		closed := make(chan struct{})
		go func() {
			_ = s.Close()
			close(closed)
		}()
		select {
		case <-closed:
		case <-time.After(waitForTestStep):
			t.Fatal("Close() did not return")
		}
		if err := <-done; !errors.Is(err, errTransportClosed) {
			t.Errorf("Run() error = %v, want %v", err, errTransportClosed)
		}
		if got := srv.connections(); got != 0 {
			t.Errorf("connections = %d, want 0", got)
		}
	})
}

// TestSSH_keepalive checks that a negative answer keeps the connection and no answer
// closes it.
func TestSSH_keepalive(t *testing.T) {
	setKeepaliveInterval(t, 50*time.Millisecond)
	t.Run("negative answer", func(t *testing.T) {
		srv := newTestServer(t)
		s, logs := newTestSSH(t, srv.target(t))
		for range 2 {
			if err := s.Run(context.Background(), Cmd{Path: "true"}); err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			time.Sleep(300 * time.Millisecond)
		}
		if strings.Contains(logs.String(), "ssh keepalive failed") {
			t.Errorf("logs = %q, want no keepalive failure", logs)
		}
		// Each session is also followed by a request, so the count is not checked.
		types := srv.globalRequestTypes()
		if len(types) == 0 {
			t.Error("the server has got no global request")
		}
		for _, got := range types {
			if got != "keepalive@openssh.com" {
				t.Errorf("global request type = %q, want %q", got, "keepalive@openssh.com")
			}
		}
	})
	t.Run("no answer", func(t *testing.T) {
		srv := newTestServer(t)
		s, logs := newTestSSH(t, srv.target(t))
		// A command waits for the answer to the request after its session, so the
		// server falls silent after the first command.
		if err := s.Run(context.Background(), Cmd{Path: "true"}); err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		srv.silent.Store(true)
		deadline := time.Now().Add(waitForTestStep)
		var err error
		for err == nil && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
			err = s.Run(context.Background(), Cmd{Path: "true"})
		}
		// The failed command may have been running at the loss; the next one starts
		// after it.
		err = s.Run(context.Background(), Cmd{Path: "true"})
		want := "start true: ssh " + srv.addr() + ": keepalive: " + errKeepaliveTimeout.Error()
		if !errors.Is(err, errKeepaliveTimeout) || err.Error() != want {
			t.Errorf("Run() error = %v, want %q", err, want)
		}
		if !strings.Contains(logs.String(), `level=DEBUG msg="ssh keepalive failed"`) {
			t.Errorf("logs = %q, want the keepalive failure", logs)
		}
	})
	t.Run("slow answers", func(t *testing.T) {
		// Each answer comes within the interval, but the answers to the requests after
		// the sessions that run at once take longer than it all together and hold the
		// keepalive request in the queue of the client.
		const workers, rounds = 8, 4
		srv := newTestServer(t)
		srv.replyDelay.Store(int64(30 * time.Millisecond))
		s, logs := newTestSSH(t, srv.target(t), WithDataSessions(workers))
		errs := make(chan error, workers*rounds)
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				for range rounds {
					errs <- s.Run(context.Background(), Cmd{Path: "true"})
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Errorf("Run() error = %v", err)
			}
		}
		if strings.Contains(logs.String(), "ssh keepalive failed") {
			t.Errorf("logs = %q, want no keepalive failure", logs)
		}
		if err := s.Run(context.Background(), Cmd{Path: "true"}); err != nil {
			t.Errorf("Run() after the answers error = %v", err)
		}
	})
}

// TestSSH_lost drops the connection under a running command: the command and the next
// one fail.
func TestSSH_lost(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	srv := newTestServer(t)
	s, _ := newTestSSH(t, srv.target(t))
	c := Cmd{
		Path:   "sh",
		Args:   []string{"-c", "echo started; sleep 30"},
		Stdout: &onFirstWrite{f: srv.drop},
	}
	ctx, cancel := context.WithTimeout(context.Background(), waitForTestStep)
	defer cancel()
	err := s.Run(ctx, c)
	var exitErr *ExitError
	if err == nil || errors.As(err, &exitErr) || ctx.Err() != nil {
		t.Fatalf("Run() error = %v, want an error of the connection", err)
	}
	err = s.Run(ctx, Cmd{Path: "true"})
	if prefix := "start true: ssh " + srv.addr() + ": "; err == nil ||
		!strings.HasPrefix(err.Error(), prefix) {
		t.Errorf("next Run() error = %v, want the prefix %q", err, prefix)
	}
}

// TestSSH_places runs commands in a row and at once while the other places are taken, on
// a server that counts a session until it handles the close of its channel and refuses
// the channels over MaxSessions equal to the places: no place may be freed before the
// server has handled the close, so no command gets a refusal.
func TestSSH_places(t *testing.T) {
	requirePrograms(t, "sh", "cat")
	type args struct {
		held    []bool // Control of each Pipe command that holds a place
		queued  int    // commands that run at once and wait for the places
		inARow  int    // commands that run one after another
		control bool   // Control of the commands that run
	}
	tests := []struct {
		name string
		args args
	}{
		{
			name: "control in a row",
			args: args{held: []bool{false, false}, inARow: 10, control: true},
		},
		{
			name: "data in a row",
			args: args{held: []bool{false, true}, inARow: 10},
		},
		{
			name: "data queued",
			args: args{held: []bool{false, false, true}, queued: 6},
		},
		{
			name: "control queued",
			args: args{held: []bool{false, false, true}, queued: 6, control: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t)
			srv.limitSessions(3)
			s, _ := newTestSSH(t, srv.target(t), WithDataSessions(2),
				WithControlSessions(1))
			type pipe struct {
				stream io.ReadWriteCloser
				wait   func() error
			}
			var pipes []pipe
			for _, control := range tt.args.held {
				stream, wait, err := s.Pipe(context.Background(),
					Cmd{Path: "cat", Control: control})
				if err != nil {
					t.Fatalf("Pipe() error = %v", err)
				}
				pipes = append(pipes, pipe{stream: stream, wait: wait})
			}
			ctx, cancel := context.WithTimeout(context.Background(), waitForTestStep)
			defer cancel()
			run := Cmd{Path: "true", Control: tt.args.control}
			errs := make(chan error, tt.args.queued)
			for range tt.args.queued {
				go func() {
					errs <- s.Run(ctx, run)
				}()
			}
			for i := range tt.args.inARow {
				if err := s.Run(ctx, run); err != nil {
					t.Errorf("Run() %d in a row error = %v", i, err)
				}
			}
			// Each end of a pipe frees a place for a queued command, which opens its
			// session at once.
			for _, p := range pipes {
				_ = p.stream.Close()
				if err := p.wait(); err != nil {
					t.Errorf("wait() error = %v", err)
				}
			}
			for range tt.args.queued {
				if err := <-errs; err != nil {
					t.Errorf("Run() queued error = %v", err)
				}
			}
			if got := srv.refusedSessions(); got != 0 {
				t.Errorf("refused sessions = %d, want 0", got)
			}
		})
	}
}

// TestSSH_connectionLost cuts the connection after the exit status and a part of the
// output, without the close of the channel: Session.Wait of x/crypto gives nil for the
// status 0 and an exit error for the others, the command gives the error of the lost
// connection for both.
func TestSSH_connectionLost(t *testing.T) {
	requirePrograms(t, "sh", "cat", "echo")
	type args struct {
		call func(context.Context, *SSH, string) (string, error)
	}
	failing := func(c Cmd) Cmd {
		c.Path, c.Args = "sh", []string{"-c", "echo partial; exit 7"}
		return c
	}
	run := func(ctx context.Context, s *SSH, _ string) (string, error) {
		c := Cmd{Path: "echo", Args: []string{"partial"}, Stdout: io.Discard}
		return commandText(c.Path, c.Args), s.Run(ctx, c)
	}
	runFailing := func(ctx context.Context, s *SSH, _ string) (string, error) {
		c := failing(Cmd{Stdout: io.Discard})
		return commandText(c.Path, c.Args), s.Run(ctx, c)
	}
	pipe := func(ctx context.Context, s *SSH, _ string) (string, error) {
		c := Cmd{Path: "echo", Args: []string{"partial"}}
		stream, wait, err := s.Pipe(ctx, c)
		if err != nil {
			return "", err
		}
		_, _ = io.Copy(io.Discard, stream)
		return commandText(c.Path, c.Args), wait()
	}
	pipeFailing := func(ctx context.Context, s *SSH, _ string) (string, error) {
		c := failing(Cmd{})
		stream, wait, err := s.Pipe(ctx, c)
		if err != nil {
			return "", err
		}
		_, _ = io.Copy(io.Discard, stream)
		return commandText(c.Path, c.Args), wait()
	}
	readFile := func(ctx context.Context, s *SSH, path string) (string, error) {
		_, err := s.ReadFile(ctx, path)
		return commandText("cat", []string{"--", path}), err
	}
	tests := []struct {
		name string
		args args
	}{
		{name: "Run", args: args{call: run}},
		{name: "Run with exit code", args: args{call: runFailing}},
		{name: "Pipe", args: args{call: pipe}},
		{name: "Pipe with exit code", args: args{call: pipeFailing}},
		{name: "ReadFile", args: args{call: readFile}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t)
			path := filepath.Join(srv.dir, "data")
			if err := os.WriteFile(path, []byte("partial\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			srv.dropAtExit.Store(true)
			s, _ := newTestSSH(t, srv.target(t))
			ctx, cancel := context.WithTimeout(context.Background(), waitForTestStep)
			defer cancel()
			text, err := tt.args.call(ctx, s, path)
			var exitErr *ExitError
			prefix := text + ": ssh " + srv.addr() + ": connection lost: "
			if err == nil || errors.As(err, &exitErr) ||
				!strings.HasPrefix(err.Error(), prefix) {
				t.Errorf("error = %v, want the prefix %q", err, prefix)
			}
		})
	}
}

// TestSSH_lostPlace drops the connection while a command that waits for a stream of the
// caller holds the only place: the next command for the place gets the error of the lost
// connection and does not wait.
func TestSSH_lostPlace(t *testing.T) {
	requirePrograms(t, "sh", "cat")
	tests := []struct {
		name    string
		control bool
		opt     SSHOption
	}{
		{name: "data place", opt: WithDataSessions(1)},
		{name: "control place", control: true, opt: WithControlSessions(1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t)
			s, _ := newTestSSH(t, srv.target(t), tt.opt)
			// The reader never ends, so the copy of the stdin holds Run after the loss.
			reader, writer := io.Pipe()
			dropped := make(chan struct{})
			c := Cmd{
				Path:    "sh",
				Args:    []string{"-c", "echo started; cat"},
				Stdin:   reader,
				Control: tt.control,
				Stdout: &onFirstWrite{f: func() {
					srv.drop()
					close(dropped)
				}},
			}
			running := make(chan struct{})
			go func() {
				defer close(running)
				_ = s.Run(context.Background(), c)
			}()
			t.Cleanup(func() {
				_ = writer.Close()
				<-running
			})
			select {
			case <-dropped:
			case <-time.After(waitForTestStep):
				t.Fatal("the program has not started")
			}
			ctx, cancel := context.WithTimeout(context.Background(), waitForTestStep)
			defer cancel()
			err := s.Run(ctx, Cmd{Path: "true", Control: tt.control})
			prefix := "start true: ssh " + srv.addr() + ": connection lost: "
			if err == nil || ctx.Err() != nil || !strings.HasPrefix(err.Error(), prefix) {
				t.Errorf("Run() error = %v, want the prefix %q", err, prefix)
			}
			select {
			case <-running:
				t.Error("Run() with the stream of the caller has returned")
			default:
			}
		})
	}
}

// TestWithTarget applies one option to many NewSSH at once and changes the Auth of the
// source after the option: every transport has its own copy of the target.
func TestWithTarget(t *testing.T) {
	srv := newTestServer(t)
	type args struct {
		parallel int
		change   bool // the source Auth is changed after WithTarget
	}
	tests := []struct {
		name string
		args args
	}{
		{name: "concurrent", args: args{parallel: 16}},
		{name: "source changed", args: args{parallel: 1, change: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := srv.target(t)
			opt := WithTarget(target)
			if tt.args.change {
				target.Auth[0] = "agent"
			}
			transports := make([]*SSH, tt.args.parallel)
			var wg sync.WaitGroup
			for i := range transports {
				wg.Go(func() {
					transports[i], _ = NewSSH(opt, WithResolver(mapResolver{}))
				})
			}
			wg.Wait()
			seen := map[*string]bool{}
			for i, s := range transports {
				if s == nil {
					t.Fatalf("NewSSH() %d failed", i)
				}
				if got := s.target.Auth; !slices.Equal(got, []string{"password"}) {
					t.Errorf("Auth of %d = %q, want [password]", i, got)
				}
				if seen[&s.target.Auth[0]] {
					t.Errorf("Auth of %d shares the slice of another transport", i)
				}
				seen[&s.target.Auth[0]] = true
			}
		})
	}
}
