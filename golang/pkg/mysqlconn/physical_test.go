// cspell:ignore includable mariadb mysqlconn mysqld shellopts tmpfs xtrabackup

package mysqlconn_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// socketAddress is the address of the default host, a socket, without --protocol.
var socketAddress = []string{"--socket=/var/run/mysqld/mysqld.sock", "--host=localhost",
	"--port=3306"}

func TestConfig_Command_seekable(t *testing.T) {
	secrets := mysqlconn.WithSecrets(mapResolver{"test:pw": testPassword})
	tests := []struct {
		name      string
		c         mysqlconn.Config
		program   string
		opts      []mysqlconn.Option
		wantPath  string
		wantUser  string
		wantArgs  []string // the arguments after -c and the script with the path sh
		wantStdin string
	}{
		{
			name: "password, defaults_file, scratch, tcp without protocol",
			c: mysqlconn.Config{Host: ptr("db.example.com"), User: ptr("backup"),
				Password: "test:pw", DefaultsFile: ptr("/etc/mysql/back up.cnf"),
				RunAs: ptr("mysql")},
			program: "xtrabackup",
			opts: []mysqlconn.Option{secrets, mysqlconn.WithSeekableDefaults(),
				mysqlconn.WithoutProtocol(), mysqlconn.WithoutLoginPaths(),
				mysqlconn.WithScratchDir("--target-dir"), mysqlconn.WithArgs("--backup")},
			wantPath: "sh",
			wantUser: "mysql",
			wantArgs: []string{"sh", "p", "/etc/mysql/back up.cnf", "--target-dir",
				"xtrabackup", "--defaults-file=/dev/fd/3", "--no-login-paths",
				"--host=db.example.com", "--port=3306", "--user=backup", "--backup"},
			wantStdin: `"` + testPassword + "\"\n",
		},
		{
			name:    "scratch without password over the socket",
			c:       mysqlconn.Config{BinDir: ptr("/opt/xb/bin")},
			program: "xtrabackup",
			opts: []mysqlconn.Option{mysqlconn.WithoutProtocol(),
				mysqlconn.WithScratchDir("--target-dir")},
			wantPath: "sh",
			wantArgs: append([]string{"sh", "", "", "--target-dir", "/opt/xb/bin/xtrabackup"},
				socketAddress...),
		},
		{
			name:     "password with the protocol",
			c:        mysqlconn.Config{Password: "test:pw"},
			program:  "mariadb-backup",
			opts:     []mysqlconn.Option{secrets, mysqlconn.WithSeekableDefaults()},
			wantPath: "sh",
			wantArgs: append(append([]string{"sh", "p", "", "", "mariadb-backup",
				"--defaults-file=/dev/fd/3"}, socketAddress...), "--protocol=SOCKET"),
			wantStdin: `"` + testPassword + "\"\n",
		},
		{
			name:     "seekable defaults without password",
			c:        mysqlconn.Config{DefaultsFile: ptr("/etc/my.cnf")},
			program:  "mariadb-backup",
			opts:     []mysqlconn.Option{mysqlconn.WithSeekableDefaults()},
			wantPath: "mariadb-backup",
			wantArgs: append(append([]string{"--defaults-file=/etc/my.cnf"},
				socketAddress...), "--protocol=SOCKET"),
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
			args := got.Args
			if tt.wantPath == "sh" {
				if len(args) < 2 || args[0] != "-c" || strings.ContainsAny(args[1], "\n\t") {
					t.Fatalf("Config.Command() Args = %q, want -c and a script of one line",
						args)
				}
				args = args[2:]
			}
			if !reflect.DeepEqual(args, tt.wantArgs) {
				t.Errorf("Config.Command() Args = %q, want %q", args, tt.wantArgs)
			}
			if stdin := readStdin(t, got); stdin != tt.wantStdin {
				t.Errorf("Config.Command() Stdin = %q, want %q", stdin, tt.wantStdin)
			}
		})
	}
}

// requireShm skips or fails the test when /dev/shm is not a tmpfs.
func requireShm(t *testing.T) {
	t.Helper()
	out, err := exec.Command("stat", "-f", "-c", "%T", "/dev/shm").Output()
	if err != nil || strings.TrimSpace(string(out)) != "tmpfs" {
		skipOrFail(t, "/dev/shm is not a tmpfs: "+string(out))
	}
}

// seekableProgram is the fake program of TestConfig_Command_seekableRun: it writes its
// arguments ended with NUL, its descriptor 3 and the target of it into files of dir,
// touches dir/started, and with wait it waits for a signal, which it notes in dir/term.
func seekableProgram(dir string, wait bool) string {
	d := transport.Quote(dir)
	body := `printf '%s\0' "$@" > ` + d + "/args\n" +
		"cat /dev/fd/3 > " + d + "/fd3\nreadlink /proc/self/fd/3 > " + d + "/link\n"
	if wait {
		body += "trap ': > " + d + "/term; exit 143' TERM\n"
	}
	body += ": > " + d + "/started\n"
	if wait {
		body += "while :; do sleep 0.1; done\n"
	}
	return body + "exit 3\n"
}

func TestConfig_Command_seekableRun(t *testing.T) {
	requirePrograms(t, "sh", "cat", "readlink", "sleep", "stat", "mktemp")
	requireShm(t)
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	defaults := filepath.Join(t.TempDir(), "my.cnf")
	if err := os.WriteFile(defaults, []byte("[client]\nuser=backup\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantFile := "!include " + defaults + "\n[client]\npassword=\"" + testPassword + "\"\n"
	tests := []struct {
		name string
		wait bool // the run is cancelled after the program starts
	}{
		{name: "exit code of the program"},
		{name: "cancellation", wait: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin, out := t.TempDir(), t.TempDir()
			writeProgram(t, bin, "xtrabackup", seekableProgram(out, tt.wait))
			c := mysqlconn.Config{BinDir: &bin, Password: "test:pw", DefaultsFile: &defaults}
			cmd, err := c.Command(context.Background(), "xtrabackup",
				mysqlconn.WithSecrets(mapResolver{"test:pw": testPassword}),
				mysqlconn.WithSeekableDefaults(), mysqlconn.WithoutProtocol(),
				mysqlconn.WithScratchDir("--target-dir"))
			if err != nil {
				t.Fatalf("Config.Command() error = %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			started := filepath.Join(out, "started")
			if tt.wait {
				go func() {
					deadline := time.Now().Add(10 * time.Second)
					for time.Now().Before(deadline) {
						if _, err := os.Stat(started); err == nil {
							break
						}
						time.Sleep(10 * time.Millisecond)
					}
					cancel()
				}()
			}
			err = transport.NewLocal().Run(ctx, cmd)
			var exit *transport.ExitError
			switch {
			case tt.wait && !errors.Is(err, context.Canceled):
				t.Errorf("Run() error = %v, want context.Canceled", err)
			case !tt.wait && (!errors.As(err, &exit) || exit.Code != 3):
				t.Errorf("Run() error = %v, want exit code 3", err)
			}
			if tt.wait {
				if _, err := os.Stat(filepath.Join(out, "term")); err != nil {
					t.Errorf("the program got no TERM: %v", err)
				}
			}
			checkSeekableRun(t, out, scratch, wantFile)
		})
	}
}

// checkSeekableRun checks the files of seekableProgram in out: the option file wantFile
// on an unlinked file of /dev/shm, --target-dir of a scratch directory under scratch as
// the last argument and no scratch directory left.
func checkSeekableRun(t *testing.T, out, scratch, wantFile string) {
	t.Helper()
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return string(data)
	}
	if got := read("fd3"); got != wantFile {
		t.Errorf("descriptor 3 = %q, want %q", got, wantFile)
	}
	link := strings.TrimSpace(read("link"))
	prefix := "/dev/shm/" + project.Name + "-defaults."
	if !strings.HasPrefix(link, prefix) || !strings.HasSuffix(link, " (deleted)") {
		t.Errorf("target of descriptor 3 = %q, want %s… (deleted)", link, prefix)
	}
	args := strings.Split(strings.TrimSuffix(read("args"), "\x00"), "\x00")
	last := args[len(args)-1]
	dir, found := strings.CutPrefix(last, "--target-dir=")
	if args[0] != "--defaults-file=/dev/fd/3" || !found ||
		!strings.HasPrefix(dir, filepath.Join(scratch, project.Name+"-scratch.")) ||
		filepath.Base(dir) != "target" {
		t.Errorf("arguments = %q, want --defaults-file=/dev/fd/3 first and "+
			"--target-dir=%s/%s-scratch.…/target last", args, scratch, project.Name)
	}
	if _, err := os.Lstat(filepath.Dir(dir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("scratch directory %q after the run: %v", filepath.Dir(dir), err)
	}
}
