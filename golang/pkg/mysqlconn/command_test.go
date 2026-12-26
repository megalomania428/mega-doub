// cspell:ignore allexport mysqlconn mysqld mysqldump nolint SHELLOPTS xtrace

package mysqlconn_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// testPassword is the resolved password; no other value of the tests holds it.
const testPassword = "fake-my-password"

// errUnknownReference is the error of mapResolver for a reference it does not hold.
var errUnknownReference = errors.New("unknown reference")

// mapResolver resolves the test references from the map.
type mapResolver map[secret.Ref]string

func (m mapResolver) Resolve(_ context.Context, ref secret.Ref) (secret.Value, error) {
	value, ok := m[ref]
	if !ok {
		return secret.Value{}, errUnknownReference
	}
	return secret.NewValue(value), nil
}

// skipOrFail skips the test; in GitHub Actions the test fails instead.
func skipOrFail(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}

// requirePrograms skips the test when a program is not in PATH; in GitHub Actions the
// test fails instead.
func requirePrograms(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			skipOrFail(t, fmt.Sprintf("%s is not in PATH: %v", name, err))
		}
	}
}

// readStdin returns the whole Stdin of cmd, "" for nil.
func readStdin(t *testing.T, cmd transport.Cmd) string {
	t.Helper()
	if cmd.Stdin == nil {
		return ""
	}
	data, err := io.ReadAll(cmd.Stdin)
	if err != nil {
		t.Fatalf("read Stdin: %v", err)
	}
	return string(data)
}

// checkNoPassword fails when the password is in the command outside of Stdin.
func checkNoPassword(t *testing.T, cmd transport.Cmd) {
	t.Helper()
	fields := append([]string{cmd.Path, cmd.User}, cmd.Args...)
	for _, field := range append(fields, cmd.Env...) {
		if strings.Contains(field, testPassword) {
			t.Errorf("Config.Command() field %q holds the password", field)
		}
	}
}

func TestConfig_Command(t *testing.T) {
	tests := []struct {
		name    string
		c       mysqlconn.Config
		program string
		opts    []mysqlconn.Option
		want    transport.Cmd
		stdin   string // what Stdin of the command holds
	}{
		{
			name:    "defaults",
			program: "mysql",
			opts:    []mysqlconn.Option{mysqlconn.WithArgs("-N", "-e", "select 1")},
			want: transport.Cmd{Path: "mysql", Args: []string{
				"--socket=/var/run/mysqld/mysqld.sock", "--host=localhost", "--port=3306",
				"--protocol=SOCKET", "-N", "-e", "select 1"}},
		},
		{
			name: "tcp with user, bin_dir and run_as",
			c: mysqlconn.Config{BinDir: ptr("/usr/bin"), Host: ptr("db.example.com"),
				Port: ptr(3307), User: ptr("backup"), RunAs: ptr("mysql")},
			program: "mysqldump",
			opts:    []mysqlconn.Option{mysqlconn.WithArgs("--single-transaction")},
			want: transport.Cmd{Path: "/usr/bin/mysqldump", User: "mysql",
				Args: []string{"--protocol=TCP", "--host=db.example.com", "--port=3307",
					"--user=backup", "--single-transaction"}},
		},
		{
			name:    "defaults_file first",
			c:       mysqlconn.Config{DefaultsFile: ptr("/root/.my.cnf"), RunAs: ptr("root")},
			program: "mysqldump",
			opts:    []mysqlconn.Option{mysqlconn.WithArgs("app")},
			want: transport.Cmd{Path: "mysqldump", User: "root", Args: []string{
				"--defaults-file=/root/.my.cnf",
				"--socket=/var/run/mysqld/mysqld.sock", "--host=localhost", "--port=3306",
				"--protocol=SOCKET", "app"}},
		},
		{
			name:    "defaults_file with login paths off",
			c:       mysqlconn.Config{DefaultsFile: ptr("/etc/mysql/backup.cnf")},
			program: "mysql",
			opts:    []mysqlconn.Option{mysqlconn.WithoutLoginPaths()},
			want: transport.Cmd{Path: "mysql", Args: []string{
				"--defaults-file=/etc/mysql/backup.cnf", "--no-login-paths",
				"--socket=/var/run/mysqld/mysqld.sock",
				"--host=localhost", "--port=3306", "--protocol=SOCKET"}},
		},
		{
			name:    "defaults_file with # without password",
			c:       mysqlconn.Config{DefaultsFile: ptr("/etc/mysql/#1.cnf")},
			program: "mysql",
			want: transport.Cmd{Path: "mysql", Args: []string{
				"--defaults-file=/etc/mysql/#1.cnf",
				"--socket=/var/run/mysqld/mysqld.sock", "--host=localhost", "--port=3306",
				"--protocol=SOCKET"}},
		},
		{
			name:    "login paths stay without password and defaults_file",
			c:       mysqlconn.Config{Host: ptr("127.0.0.1")},
			program: "mysql",
			opts:    []mysqlconn.Option{mysqlconn.WithoutLoginPaths(), nil},
			want: transport.Cmd{Path: "mysql", Args: []string{"--protocol=TCP",
				"--host=127.0.0.1", "--port=3306"}},
		},
		{
			name:    "address of the tunnel socket",
			c:       mysqlconn.Config{Host: ptr("db.example.com"), Port: ptr(3307)},
			program: "mysql",
			opts: []mysqlconn.Option{
				mysqlconn.WithAddress("/var/tmp/run/tunnel-1/mysqld.sock", 3307)},
			want: transport.Cmd{Path: "mysql", Args: []string{
				"--socket=/var/tmp/run/tunnel-1/mysqld.sock", "--host=localhost",
				"--port=3307", "--protocol=SOCKET"}},
		},
		{
			name:    "address of the tunnel port",
			program: "mariadb",
			opts:    []mysqlconn.Option{mysqlconn.WithAddress("127.0.0.1", 43306)},
			want: transport.Cmd{Path: "mariadb", Args: []string{"--protocol=TCP",
				"--host=127.0.0.1", "--port=43306"}},
		},
		{
			name:    "empty user",
			c:       mysqlconn.Config{User: ptr("")},
			program: "mysql",
			want: transport.Cmd{Path: "mysql", Args: []string{
				"--socket=/var/run/mysqld/mysqld.sock", "--host=localhost", "--port=3306",
				"--protocol=SOCKET", "--user="}},
		},
		{
			name:    "stdin without password",
			program: "mysql",
			opts:    []mysqlconn.Option{mysqlconn.WithStdin(strings.NewReader("select 1;\n"))},
			want: transport.Cmd{Path: "mysql", Args: []string{
				"--socket=/var/run/mysqld/mysqld.sock", "--host=localhost", "--port=3306",
				"--protocol=SOCKET"}},
			stdin: "select 1;\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.c.Command(context.Background(), tt.program, tt.opts...)
			if err != nil {
				t.Fatalf("Config.Command() error = %v", err)
			}
			stdin := readStdin(t, got)
			got.Stdin = nil
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Command() = %#v, want %#v", got, tt.want)
			}
			if stdin != tt.stdin {
				t.Errorf("Config.Command() Stdin = %q, want %q", stdin, tt.stdin)
			}
		})
	}
}

func TestConfig_Command_password(t *testing.T) {
	secrets := mysqlconn.WithSecrets(mapResolver{"test:pw": testPassword})
	tests := []struct {
		name      string
		c         mysqlconn.Config
		program   string
		opts      []mysqlconn.Option
		wantPath  string
		wantUser  string
		wantArgs  []string // the arguments after -c and the script
		wantStdin string
	}{
		{
			name: "socket with user, bin_dir and run_as",
			c: mysqlconn.Config{BinDir: ptr("/usr/bin"), User: ptr("backup"),
				Password: "test:pw", RunAs: ptr("mysql")},
			program:  "mysqldump",
			opts:     []mysqlconn.Option{secrets, mysqlconn.WithArgs("app")},
			wantPath: "sh",
			wantUser: "mysql",
			wantArgs: []string{"sh", "", "/usr/bin/mysqldump", "--defaults-file=/dev/fd/3",
				"--socket=/var/run/mysqld/mysqld.sock", "--host=localhost",
				"--port=3306", "--protocol=SOCKET", "--user=backup", "app"},
			wantStdin: `"` + testPassword + "\"\n",
		},
		{
			name: "tcp with defaults_file, login paths off and stdin",
			c: mysqlconn.Config{Host: ptr("db.example.com"), Password: "test:pw",
				DefaultsFile: ptr("/etc/mysql/back up.cnf")},
			program: "mysql",
			opts: []mysqlconn.Option{mysqlconn.WithStdin(strings.NewReader("select 1;\n")),
				mysqlconn.WithoutLoginPaths(), secrets},
			wantPath: "sh",
			wantArgs: []string{"sh", "/etc/mysql/back up.cnf", "mysql",
				"--defaults-file=/dev/fd/3", "--no-login-paths", "--protocol=TCP",
				"--host=db.example.com", "--port=3306"},
			wantStdin: `"` + testPassword + "\"\nselect 1;\n",
		},
		{
			name:     "login paths off with password only",
			c:        mysqlconn.Config{Password: "test:pw"},
			program:  "mysql",
			opts:     []mysqlconn.Option{mysqlconn.WithoutLoginPaths(), secrets},
			wantPath: "sh",
			wantArgs: []string{"sh", "", "mysql", "--defaults-file=/dev/fd/3",
				"--no-login-paths",
				"--socket=/var/run/mysqld/mysqld.sock", "--host=localhost", "--port=3306",
				"--protocol=SOCKET"},
			wantStdin: `"` + testPassword + "\"\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.c.Command(context.Background(), tt.program, tt.opts...)
			if err != nil {
				t.Fatalf("Config.Command() error = %v", err)
			}
			checkNoPassword(t, got)
			if got.Path != tt.wantPath || got.User != tt.wantUser || got.Env != nil {
				t.Errorf("Config.Command() Path, User, Env = %q, %q, %q, want %q, %q, nil",
					got.Path, got.User, got.Env, tt.wantPath, tt.wantUser)
			}
			if len(got.Args) < 2 || got.Args[0] != "-c" || got.Args[1] == "" ||
				!reflect.DeepEqual(got.Args[2:], tt.wantArgs) {
				t.Errorf("Config.Command() Args = %q, want -c, the script, %q", got.Args,
					tt.wantArgs)
			}
			if len(got.Args) > 1 && strings.ContainsAny(got.Args[1], "\n\t") {
				t.Errorf("Config.Command() script %q is not one line for sudoers",
					got.Args[1])
			}
			if stdin := readStdin(t, got); stdin != tt.wantStdin {
				t.Errorf("Config.Command() Stdin = %q, want %q", stdin, tt.wantStdin)
			}
		})
	}
}

func TestConfig_Command_errors(t *testing.T) {
	secrets := mysqlconn.WithSecrets(mapResolver{"test:pw": testPassword,
		"test:lf": testPassword + "\nx", "test:cr": testPassword + "\r",
		"test:nul": testPassword + "\x00"})
	tests := []struct {
		name    string
		c       mysqlconn.Config
		program string
		opts    []mysqlconn.Option
		wantErr string
		wantIs  error
	}{
		{name: "no program", wantErr: "program is required"},
		{
			name:    "password without resolver",
			c:       mysqlconn.Config{Password: "test:pw"},
			program: "mysql",
			wantErr: "secret resolver is required for password",
		},
		{
			name:    "unknown password",
			c:       mysqlconn.Config{Password: "test:other"},
			program: "mysql",
			opts:    []mysqlconn.Option{secrets},
			wantErr: "resolve password: unknown reference",
			wantIs:  errUnknownReference,
		},
		{
			name:    "password with a line feed",
			c:       mysqlconn.Config{Password: "test:lf"},
			program: "mysql",
			opts:    []mysqlconn.Option{secrets},
			wantErr: "password has a line break or NUL",
		},
		{
			name:    "password with a carriage return",
			c:       mysqlconn.Config{Password: "test:cr"},
			program: "mysql",
			opts:    []mysqlconn.Option{secrets},
			wantErr: "password has a line break or NUL",
		},
		{
			name:    "password with a NUL byte",
			c:       mysqlconn.Config{Password: "test:nul"},
			program: "mysql",
			opts:    []mysqlconn.Option{secrets},
			wantErr: "password has a line break or NUL",
		},
		{
			name: "defaults_file with a line feed and password",
			c: mysqlconn.Config{Password: "test:pw",
				DefaultsFile: ptr("/etc/my.cnf\n[client]")},
			program: "mysql",
			opts:    []mysqlconn.Option{secrets},
			wantErr: "defaults_file has a line break or NUL",
		},
		{
			name: "defaults_file with # and password",
			c: mysqlconn.Config{Password: "test:pw",
				DefaultsFile: ptr("/etc/mysql/#1.cnf")},
			program: "mysql",
			opts:    []mysqlconn.Option{secrets},
			wantErr: "defaults_file has # or ends with a space byte",
		},
		{
			name:    "defaults_file ending with a space and password",
			c:       mysqlconn.Config{Password: "test:pw", DefaultsFile: ptr("/etc/my.cnf ")},
			program: "mysql",
			opts:    []mysqlconn.Option{secrets},
			wantErr: "defaults_file has # or ends with a space byte",
		},
		{
			name:    "defaults_file ending with a tab and password",
			c:       mysqlconn.Config{Password: "test:pw", DefaultsFile: ptr("/etc/my.cnf\t")},
			program: "mysql",
			opts:    []mysqlconn.Option{secrets},
			wantErr: "defaults_file has # or ends with a space byte",
		},
		{
			name: "defaults_file ending with byte 0xA0 and password",
			c: mysqlconn.Config{Password: "test:pw",
				DefaultsFile: ptr("/etc/mysql/my.cnf.\u0420")},
			program: "mysql",
			opts:    []mysqlconn.Option{secrets},
			wantErr: "defaults_file has # or ends with a space byte",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.c.Command(context.Background(), tt.program, tt.opts...)
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("Config.Command() error = %v, want %s", err, tt.wantErr)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("Config.Command() error = %v, is not %v", err, tt.wantIs)
			}
			if strings.Contains(err.Error(), testPassword) {
				t.Errorf("Config.Command() error %q holds the password", err)
			}
		})
	}
}

// fakeProgram writes a program into dir that prints its arguments, its descriptor 3 and
// its stdin, each after a label.
func fakeProgram(t *testing.T, dir string) {
	t.Helper()
	script := "#!/bin/sh\n" +
		`printf 'args:'; for a in "$@"; do printf ' [%s]' "$a"; done; printf '\n'` + "\n" +
		`printf 'file:\n'; cat /dev/fd/3` + "\n" +
		`printf 'stdin:\n'; cat` + "\n"
	name := filepath.Join(dir, "fake-mysql")
	//nolint:gosec // the fake program must be executable
	if err := os.WriteFile(name, []byte(script), 0o700); err != nil {
		t.Fatalf("write the fake program: %v", err)
	}
}

func TestConfig_Command_passwordScript(t *testing.T) {
	requirePrograms(t, "sh", "cat")
	dir := t.TempDir()
	fakeProgram(t, dir)
	included := filepath.Join(dir, "back up.cnf")
	if err := os.WriteFile(included, []byte("[client]\nuser=backup\n"), 0o600); err != nil {
		t.Fatalf("write the defaults file: %v", err)
	}
	missing := filepath.Join(dir, "missing.cnf")
	unreadable := filepath.Join(dir, "unreadable.cnf")
	if err := os.WriteFile(unreadable, []byte("[client]\n"), 0o000); err != nil {
		t.Fatalf("write the unreadable file: %v", err)
	}
	passwords := map[secret.Ref]string{
		"test:plain":   testPassword,
		"test:quotes":  testPassword + `-a\b"c'd\n`,
		"test:spaces":  "  " + testPassword + " #x;y = [z]  ",
		"test:unicode": testPassword + "-пароль-ü-$HOME-`id`",
	}
	tests := []struct {
		name       string
		password   secret.Ref
		defaults   *string
		wantFile   string
		wantStdout bool // the program runs
		wantStderr string
	}{
		{
			name:       "plain password",
			password:   "test:plain",
			wantFile:   "[client]\npassword=\"" + testPassword + "\"\n",
			wantStdout: true,
		},
		{
			name:       "backslash and quotes",
			password:   "test:quotes",
			wantFile:   "[client]\npassword=\"" + testPassword + `-a\\b\"c'd\\n` + "\"\n",
			wantStdout: true,
		},
		{
			name:       "spaces, comment and group characters",
			password:   "test:spaces",
			wantFile:   "[client]\npassword=\"  " + testPassword + " #x;y = [z]  \"\n",
			wantStdout: true,
		},
		{
			name:       "unicode and shell characters",
			password:   "test:unicode",
			wantFile:   "[client]\npassword=\"" + testPassword + "-пароль-ü-$HOME-`id`\"\n",
			wantStdout: true,
		},
		{
			name:     "readable defaults_file is included",
			password: "test:plain",
			defaults: &included,
			wantFile: "!include " + included + "\n[client]\npassword=\"" + testPassword +
				"\"\n",
			wantStdout: true,
		},
		{
			name:       "missing defaults_file stops the program",
			password:   "test:plain",
			defaults:   &missing,
			wantStderr: "defaults_file is not readable: " + missing + "\n",
		},
		{
			name:       "directory as defaults_file stops the program",
			password:   "test:plain",
			defaults:   &dir,
			wantStderr: "defaults_file is not readable: " + dir + "\n",
		},
		{
			name:       "unreadable defaults_file stops the program",
			password:   "test:plain",
			defaults:   &unreadable,
			wantStderr: "defaults_file is not readable: " + unreadable + "\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.defaults == &unreadable && os.Geteuid() == 0 {
				t.Skip("root reads a file without the read permission")
			}
			c := mysqlconn.Config{BinDir: &dir, Host: ptr("127.0.0.1"), User: ptr("backup"),
				Password: tt.password, DefaultsFile: tt.defaults}
			cmd, err := c.Command(context.Background(), "fake-mysql",
				mysqlconn.WithSecrets(mapResolver(passwords)),
				mysqlconn.WithStdin(strings.NewReader("select 1;\n")),
				mysqlconn.WithArgs("-N", "a b"))
			if err != nil {
				t.Fatalf("Config.Command() error = %v", err)
			}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err = transport.NewLocal().Run(context.Background(), cmd)
			if !tt.wantStdout {
				var exitErr *transport.ExitError
				if !errors.As(err, &exitErr) || exitErr.Code != 1 {
					t.Fatalf("Run() error = %v, want exit code 1", err)
				}
				if stdout.Len() != 0 || stderr.String() != tt.wantStderr {
					t.Errorf("stdout, stderr = %q, %q, want \"\", %q", stdout.String(),
						stderr.String(), tt.wantStderr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Run() error = %v, stderr %q", err, stderr.String())
			}
			want := "args: [--defaults-file=/dev/fd/3] [--protocol=TCP] [--host=127.0.0.1]" +
				" [--port=3306] [--user=backup] [-N] [a b]\nfile:\n" + tt.wantFile +
				"stdin:\nselect 1;\n"
			if stdout.String() != want || stderr.Len() != 0 {
				t.Errorf("stdout, stderr = %q, %q, want %q, \"\"", stdout.String(),
					stderr.String(), want)
			}
		})
	}
}

func TestConfig_Command_passwordScript_environment(t *testing.T) {
	requirePrograms(t, "bash")
	dir := t.TempDir()
	script := "#!/bin/sh\n" + `printf 'p=%s f=%s\n' "${p-unset}" "${f-unset}"` + "\n"
	name := filepath.Join(dir, "fake-env")
	//nolint:gosec // the fake program must be executable
	if err := os.WriteFile(name, []byte(script), 0o700); err != nil {
		t.Fatalf("write the fake program: %v", err)
	}
	t.Setenv("SHELLOPTS", "allexport:xtrace")
	t.Setenv("p", "from-env")
	t.Setenv("f", "from-env")
	c := mysqlconn.Config{BinDir: &dir, Password: "test:pw"}
	cmd, err := c.Command(context.Background(), "fake-env",
		mysqlconn.WithSecrets(mapResolver{"test:pw": testPassword}))
	if err != nil {
		t.Fatalf("Config.Command() error = %v", err)
	}
	// Bash as sh reads SHELLOPTS of the environment.
	cmd.Path = "bash"
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := transport.NewLocal().Run(context.Background(), cmd); err != nil {
		t.Fatalf("Run() error = %v, stderr %q", err, stderr.String())
	}
	if stdout.String() != "p=unset f=unset\n" {
		t.Errorf("stdout = %q, want the variables unset", stdout.String())
	}
	if strings.Contains(stderr.String(), testPassword) {
		t.Errorf("stderr %q holds the password", stderr.String())
	}
}
