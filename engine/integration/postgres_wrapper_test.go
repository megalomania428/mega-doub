//go:build integration && linux

package integration

// cspell:ignore awk devel pgappname pgdata pgdg pgempty pghostaddr pgpassword pgport
// cspell:ignore pgsslmode pgline pgnovalue xpgdata

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/executable"
)

// pgWrapperCall is what the fake podman of Test_pgStand_wrapper got: its arguments and
// XDG_RUNTIME_DIR, "unset" without it.
type pgWrapperCall struct {
	args       []string
	runtimeDir string
}

// parseWrapperArgs splits the arguments of podman of a wrapper: exec -i, the pairs
// --env NAME up to the container, env, the pairs -u NAME up to the program, the program
// and its arguments. It returns the names of --env sorted, the names of -u, the program
// and its arguments, or an error for any other form.
func parseWrapperArgs(args []string, container string) (envs, unset []string,
	program string, rest []string, err error) {
	if len(args) < 2 || args[0] != "exec" || args[1] != "-i" {
		return nil, nil, "", nil, fmt.Errorf("arguments %q do not start with exec -i",
			args)
	}
	i := 2
	for ; i+1 < len(args) && args[i] == "--env"; i += 2 {
		envs = append(envs, args[i+1])
	}
	if i+1 >= len(args) || args[i] != container || args[i+1] != "env" {
		return nil, nil, "", nil, fmt.Errorf("arguments %q have no %s env after --env",
			args, container)
	}
	for i += 2; i+1 < len(args) && args[i] == "-u"; i += 2 {
		unset = append(unset, args[i+1])
	}
	if i >= len(args) {
		return nil, nil, "", nil, fmt.Errorf("arguments %q have no program", args)
	}
	slices.Sort(envs)
	return envs, unset, args[i], args[i+1:], nil
}

func Test_pgStand_wrapper(t *testing.T) {
	awk := requireProgram(t, "awk")
	type fields struct {
		runtimeDir string
		runtimeSet bool
	}
	type args struct {
		env  []string
		args []string
	}
	const container, program = "mega-doub-it-pg18-abc", "/usr/lib/postgresql/18/bin/psql"
	// env names the variables PG* of the container: those of the stand and of an image,
	// one of them with a name that sh does not take.
	env := []string{"PGDATA", "PGPORT", "PGSSLMODE", "PG-EXTRA"}
	tests := []struct {
		name           string
		fields         fields
		args           args
		wantEnvs       []string
		wantUnset      []string
		wantRuntimeDir string
	}{
		{
			name:           "arguments pass as they are",
			args:           args{args: []string{"-c", "a b", "", `it's \ $x "q"`, "-u"}},
			wantUnset:      env,
			wantRuntimeDir: "unset",
		},
		{
			name: "variables of libpq by name",
			args: args{env: []string{"PGPASSWORD=s3cr3t-value", "PGHOSTADDR=",
				"PGAPPNAME=a b"}, args: []string{"-X"}},
			wantEnvs:       []string{"PGAPPNAME", "PGHOSTADDR", "PGPASSWORD"},
			wantUnset:      env,
			wantRuntimeDir: "unset",
		},
		{
			name:           "variable of the container set by the caller",
			args:           args{env: []string{"PGPORT=5432"}, args: []string{"-X"}},
			wantEnvs:       []string{"PGPORT"},
			wantUnset:      []string{"PGDATA", "PGSSLMODE", "PG-EXTRA"},
			wantRuntimeDir: "unset",
		},
		{
			name:   "runtime directory of the test",
			fields: fields{runtimeDir: "/run/user/77", runtimeSet: true},
			args: args{env: []string{"XDG_RUNTIME_DIR=/run/user/other"},
				args: []string{"-X"}},
			wantUnset:      env,
			wantRuntimeDir: "/run/user/77",
		},
		{
			name: "no runtime directory in the test",
			args: args{env: []string{"XDG_RUNTIME_DIR=/run/user/other"},
				args: []string{"-X"}},
			wantUnset:      env,
			wantRuntimeDir: "unset",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			calls := filepath.Join(dir, "calls")
			// The arguments end with a zero byte each, since an argument can hold a
			// line feed; the last record is XDG_RUNTIME_DIR.
			podman := fakeProgram(t, dir, "podman", `printf '%s\0' "$@" `+
				`"${XDG_RUNTIME_DIR-unset}" > "${MEGA_DOUB_IT_CALLS:?}"; exit 3`)
			s := &pgStand{podman: podman, awk: awk, runtimeDir: tt.fields.runtimeDir,
				runtimeSet: tt.fields.runtimeSet}
			wrapper := filepath.Join(dir, "psql")
			must(t, executable.Write(wrapper, s.wrapper(container, program, env)))
			cmd := exec.Command(wrapper, tt.args.args...)
			cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"),
				"MEGA_DOUB_IT_CALLS=" + calls}, tt.args.env...)
			out, err := cmd.CombinedOutput()
			if code := exitCode(err); code != 3 {
				t.Fatalf("wrapper exit code = %d, want 3 of podman: %v: %s", code, err, out)
			}
			data, err := os.ReadFile(calls)
			must(t, err)
			records := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
			got := pgWrapperCall{args: records[:len(records)-1],
				runtimeDir: records[len(records)-1]}
			for _, arg := range got.args {
				if strings.Contains(arg, "s3cr3t") {
					t.Errorf("an argument of podman has the value of a variable: %q", arg)
				}
			}
			envs, unset, gotProgram, rest, err := parseWrapperArgs(got.args, container)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(envs, tt.wantEnvs) {
				t.Errorf("--env = %v, want %v", envs, tt.wantEnvs)
			}
			if !slices.Equal(unset, tt.wantUnset) {
				t.Errorf("env -u = %v, want %v", unset, tt.wantUnset)
			}
			if gotProgram != program || !slices.Equal(rest, tt.args.args) {
				t.Errorf("program = %q %q, want %q %q", gotProgram, rest, program,
					tt.args.args)
			}
			if got.runtimeDir != tt.wantRuntimeDir {
				t.Errorf("XDG_RUNTIME_DIR of podman = %q, want %q", got.runtimeDir,
					tt.wantRuntimeDir)
			}
		})
	}
}

func Test_parsePgEnv(t *testing.T) {
	type args struct {
		envJSON string
	}
	tests := []struct {
		name    string
		args    args
		want    []string
		wantErr bool
	}{
		{
			name: "variables PG",
			args: args{envJSON: `["PATH=/usr/bin","PGDATA=/var/lib/pg","PGPORT=5432"]`},
			want: []string{"PGDATA", "PGPORT"},
		},
		{
			name: "variables that do not start with PG",
			args: args{envJSON: `["PATH=/usr/bin","LANG=C","XPGDATA=1"]`},
		},
		{
			name: "value with a line break and a line of a variable",
			args: args{envJSON: `["PGX=a\nPGPASSWORD: s3cr3t","LANG=C","PGV=1\nPGLINE=2"]`},
			want: []string{"PGX", "PGV"},
		},
		{
			name: "name that sh does not take",
			args: args{envJSON: `["PG-EXTRA=1"]`},
			want: []string{"PG-EXTRA"},
		},
		{
			name: "name without a value",
			args: args{envJSON: `["PGNOVALUE","PGEMPTY="]`},
			want: []string{"PGNOVALUE", "PGEMPTY"},
		},
		{
			name: "empty list",
			args: args{envJSON: `[]`},
		},
		{
			name: "no environment",
			args: args{envJSON: `null`},
		},
		{
			name:    "text lines instead of JSON",
			args:    args{envJSON: "PATH=/usr/bin\nPGDATA=/var/lib/pg"},
			wantErr: true,
		},
		{
			name:    "empty output",
			args:    args{envJSON: ""},
			wantErr: true,
		},
		{
			name:    "JSON that is not a list of strings",
			args:    args{envJSON: `{"PGDATA":"1"}`},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parsePgEnv(tt.args.envJSON)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parsePgEnv() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parsePgEnv() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_pgFindClients(t *testing.T) {
	// program is a fake client program in the directory a or b under the root.
	type program struct {
		dir, name, version string
	}
	type args struct {
		major string
		names []string
		// path lists the directories of PATH, "" for an empty entry; the working
		// directory is a.
		path []string
	}
	tests := []struct {
		name     string
		programs []program
		args     args
		want     []string // under the root
		wantErr  string
	}{
		{
			name: "client of the version after one of another version",
			programs: []program{{"a", "pg_dump", "pg_dump (PostgreSQL) 18.1"},
				{"b", "pg_dump", "pg_dump (PostgreSQL) 15.3 (Debian 15.3-1.pgdg13+1)"},
				{"b", "psql", "psql (PostgreSQL) 15.3"}},
			args: args{major: "15", names: []string{"pg_dump", "psql"},
				path: []string{"a", "b"}},
			want: []string{"b/pg_dump", "b/psql"},
		},
		{
			name:     "development version",
			programs: []program{{"a", "psql", "psql (PostgreSQL) 19devel"}},
			args:     args{major: "19", names: []string{"psql"}, path: []string{"a"}},
			want:     []string{"a/psql"},
		},
		{
			name:     "leading empty entry of PATH",
			programs: []program{{"a", "psql", "psql (PostgreSQL) 16.4"}},
			args:     args{major: "16", names: []string{"psql"}, path: []string{"", "b"}},
			want:     []string{"a/psql"},
		},
		{
			name:     "trailing empty entry of PATH",
			programs: []program{{"a", "psql", "psql (PostgreSQL) 16.4"}},
			args:     args{major: "16", names: []string{"psql"}, path: []string{"b", ""}},
			want:     []string{"a/psql"},
		},
		{
			name:     "empty PATH",
			programs: []program{{"a", "psql", "psql (PostgreSQL) 16.4"}},
			args:     args{major: "16", names: []string{"psql"}, path: []string{""}},
			want:     []string{"a/psql"},
		},
		{
			name:     "major version with more digits",
			programs: []program{{"a", "psql", "psql (PostgreSQL) 150.1"}},
			args:     args{major: "15", names: []string{"psql"}, path: []string{"a"}},
			wantErr:  "no psql of PostgreSQL 15",
		},
		{
			name:     "no client of the version",
			programs: []program{{"a", "psql", "psql (PostgreSQL) 16.4"}},
			args: args{major: "16", names: []string{"psql", "pg_dump"},
				path: []string{"a", "b"}},
			wantErr: "no pg_dump of PostgreSQL 16",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range []string{"a", "b"} {
				must(t, os.Mkdir(filepath.Join(root, dir), 0o700))
			}
			for _, p := range tt.programs {
				fakeProgram(t, filepath.Join(root, p.dir), p.name, "echo '"+p.version+"'")
			}
			var dirs []string
			for _, dir := range tt.args.path {
				if dir != "" {
					dir = filepath.Join(root, dir)
				}
				dirs = append(dirs, dir)
			}
			cmd := exec.Command("/bin/sh", append([]string{"-c", pgFindClients, "sh",
				tt.args.major}, tt.args.names...)...)
			cmd.Dir = filepath.Join(root, "a")
			cmd.Env = []string{"PATH=" + strings.Join(dirs, ":")}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(stderr.String(), tt.wantErr) {
					t.Fatalf("error = %v, stderr %q, want %q", err, stderr.String(),
						tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("error = %v: %s", err, stderr.String())
			}
			var want []string
			for _, path := range tt.want {
				want = append(want, filepath.Join(root, path))
			}
			got := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
			if !slices.Equal(got, want) {
				t.Errorf("paths = %q, want %q", got, want)
			}
		})
	}
}

// testPgWrapper runs /bin/sh of the container of c through a wrapper and the client
// programs through the wrappers of c: the exit code, stdin and stdout of binary data,
// separate stderr, the variables of libpq and of the container, the versions of the
// clients and an unknown container.
func testPgWrapper(t *testing.T, c *pgCluster) {
	t.Helper()
	dir := t.TempDir()
	sh := filepath.Join(dir, "sh")
	must(t, executable.Write(sh, c.stand.wrapper(c.name, "/bin/sh", c.env)))
	absent := filepath.Join(dir, "absent")
	must(t, executable.Write(absent, c.stand.wrapper(c.name+"-absent", "/bin/sh", c.env)))
	data := make([]byte, 1<<20)
	_, _ = rand.Read(data)
	const vars = `printf '%s|%s|%s|%s' "${PGAPPNAME-unset}" "${PGEMPTY-unset}" ` +
		`"${PGPORT-unset}" "${PGDATA-unset}"`
	type wrapperCase struct {
		name       string
		program    string
		args       []string
		env        []string
		stdin      []byte
		wantCode   int
		wantStdout []byte
		// wantVersion: stdout starts with wantStdout and goes on with no digit.
		wantVersion bool
		wantStderr  string
	}
	tests := []wrapperCase{
		{
			name:       "exit code and separate stderr",
			program:    sh,
			args:       []string{"-c", "echo out; echo err >&2; exit 7"},
			wantCode:   7,
			wantStdout: []byte("out\n"),
			wantStderr: "err",
		},
		{
			name:       "binary stdin and stdout",
			program:    sh,
			args:       []string{"-c", "cat"},
			stdin:      data,
			wantStdout: data,
		},
		{
			name:       "variables of libpq",
			program:    sh,
			args:       []string{"-c", vars},
			env:        []string{"PGAPPNAME=a b", "PGEMPTY="},
			wantStdout: []byte("a b||unset|unset"),
		},
		{
			name:       "variables of the container set by the caller",
			program:    sh,
			args:       []string{"-c", vars},
			env:        []string{"PGPORT=6000", "PGDATA=/x"},
			wantStdout: []byte("unset|unset|6000|/x"),
		},
		{
			name:       "unknown container",
			program:    absent,
			args:       []string{"-c", "true"},
			wantCode:   pgWrapperFailed,
			wantStderr: "no such container",
		},
	}
	// Every client program of the cluster is of the version of its server: the minor
	// version or such as devel and the package follow the major version.
	for _, name := range pgPrograms {
		tests = append(tests, wrapperCase{
			name:        name + " of the version of the server",
			program:     filepath.Join(c.bin, name),
			args:        []string{"--version"},
			wantStdout:  fmt.Appendf(nil, "%s (PostgreSQL) %d", name, c.version),
			wantVersion: true,
		})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), pgCommandTimeout)
			defer cancel()
			cmd := exec.CommandContext(ctx, tt.program, tt.args...)
			cmd.Env = pgClientEnv(os.Environ(), tt.env...)
			cmd.WaitDelay = waitDelay
			cmd.Stdin = bytes.NewReader(tt.stdin)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if code := exitCode(err); code != tt.wantCode {
				t.Errorf("exit code = %d, want %d: %v: %s", code, tt.wantCode, err,
					c.redact(stderr.String()))
			}
			got := stdout.Bytes()
			n := len(tt.wantStdout)
			if !bytes.HasPrefix(got, tt.wantStdout) || (!tt.wantVersion && len(got) != n) ||
				(tt.wantVersion && (len(got) == n || got[n] >= '0' && got[n] <= '9')) {
				t.Errorf("stdout has %d bytes %q…, want %d bytes %q…", len(got),
					got[:min(len(got), 40)], len(tt.wantStdout),
					tt.wantStdout[:min(len(tt.wantStdout), 40)])
			}
			if !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Errorf("stderr = %q, want %q", c.redact(stderr.String()), tt.wantStderr)
			}
		})
	}
}
