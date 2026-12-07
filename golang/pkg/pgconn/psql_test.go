// cspell:ignore datallowconn datistemplate datname esac PGAPPNAME PGDATABASE pgconn psql

package pgconn_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
)

// fakePsql is a fake psql of a test: it answers the query of the version by versionBody
// and every other query by listBody, and keeps the arguments, the environment and the
// run counters of each in files of its directory.
type fakePsql struct {
	dir string
}

// newFakePsql writes the program psql with the two bodies of sh into a new directory.
func newFakePsql(t *testing.T, versionBody, listBody string) fakePsql {
	t.Helper()
	f := fakePsql{dir: t.TempDir()}
	writeProgram(t, f.dir, "psql", fmt.Sprintf(`last=''
for arg in "$@"; do last="$arg"; done
case "$last" in
'SHOW server_version_num')
	echo run >> '%[1]s'
	printf '%%s\0' "$@" > '%[7]s'
	printf '%%s\n%%s\n' "$PGDATABASE" "$PGAPPNAME" > '%[8]s'
	%[3]s
	;;
*)
	echo run >> '%[2]s'
	printf '%%s\0' "$@" > '%[4]s'
	printf '%%s\n%%s\n' "$PGDATABASE" "$PGAPPNAME" > '%[5]s'
	%[6]s
	;;
esac
`, f.file("version-runs"), f.file("list-runs"), versionBody, f.file("list-args"),
		f.file("list-env"), listBody, f.file("version-args"), f.file("version-env")))
	return f
}

// file returns the path of the file name of the fake.
func (f fakePsql) file(name string) string {
	return filepath.Join(f.dir, name)
}

// versionRuns returns how many times the query of the version ran.
func (f fakePsql) versionRuns(t *testing.T) int {
	t.Helper()
	return countLines(t, f.file("version-runs"))
}

// listRuns returns how many times the query of the list ran.
func (f fakePsql) listRuns(t *testing.T) int {
	t.Helper()
	return countLines(t, f.file("list-runs"))
}

// listArgs returns the arguments of the last query of the list.
func (f fakePsql) listArgs(t *testing.T) []string {
	t.Helper()
	return f.args(t, "list-args")
}

// versionArgs returns the arguments of the last query of the version.
func (f fakePsql) versionArgs(t *testing.T) []string {
	t.Helper()
	return f.args(t, "version-args")
}

// args returns the arguments that the fake wrote, separated by zero, to the file name.
func (f fakePsql) args(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(f.file(name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

// openPsql opens the place of a source with the fake psql in a bin_dir. The target
// transport runs the fake locally and fails Dial with errDial.
func openPsql(t *testing.T, f fakePsql, rec *logRecorder) *pgconn.Place {
	t.Helper()
	c := pgconn.Config{BinDir: &f.dir, Password: "test:pw"}
	p, err := c.Open(context.Background(),
		pgconn.WithTransport(newDialTransport("", errDial)),
		pgconn.WithSecrets(mapResolver{"test:pw": testPassword}),
		pgconn.WithLogger(rec.logger()))
	if err != nil {
		t.Fatalf("Config.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// outputLines returns the lines of the records postgres output of the stream.
func outputLines(t *testing.T, rec *logRecorder, stream, level string) []string {
	t.Helper()
	var lines []string
	for _, r := range rec.records(t, "postgres output") {
		if r["stream"] == stream && r["level"] == level && r["program"] == "psql" {
			lines = append(lines, fmt.Sprint(r["line"]))
		}
	}
	return lines
}

func TestClient_Databases_psql(t *testing.T) {
	requirePrograms(t, "sh")
	const listQuery = "SELECT datname FROM pg_database " +
		"WHERE datallowconn AND NOT datistemplate ORDER BY datname"
	tests := []struct {
		name        string
		versionBody string
		listBody    string
		want        []string
		wantErr     string
		wantListRun int
		wantStdout  []string
		wantStderr  []string
		wantServer  int
	}{
		{
			name:        "names separated by zero",
			versionBody: `printf '170004\n'`,
			listBody:    `printf 'alpha\000two\nlines\000юникод\000'`,
			want:        []string{"alpha", "two\nlines", "юникод"},
			wantListRun: 1,
			wantStdout:  []string{"170004", "alpha", "two\nlines", "юникод"},
			wantServer:  1,
		},
		{
			name:        "empty output",
			versionBody: `printf '170004\n'`,
			listBody:    `printf ''`,
			want:        []string{},
			wantListRun: 1,
			wantStdout:  []string{"170004"},
			wantServer:  1,
		},
		{
			name:        "server below the minimum",
			versionBody: `printf '140013\n'`,
			listBody:    `printf 'alpha\000'`,
			wantErr:     "postgres server version 140013 is not supported",
			wantStdout:  []string{"140013"},
			wantServer:  1,
		},
		{
			name:        "failed query",
			versionBody: `printf '170004\n'`,
			listBody:    `printf 'ERROR: boom\nsecond' >&2; exit 3`,
			wantErr:     "list databases:",
			wantListRun: 1,
			wantStdout:  []string{"170004"},
			wantStderr:  []string{"ERROR: boom", "second"},
			wantServer:  1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakePsql(t, tt.versionBody, tt.listBody)
			rec := &logRecorder{}
			c := openPsql(t, f, rec).Client()
			got, err := c.Databases(context.Background())
			if tt.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
					t.Fatalf("Client.Databases() error = %v, want prefix %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("Client.Databases() error = %v", err)
			}
			if tt.want != nil && (got == nil || !slices.Equal(got, tt.want)) {
				t.Errorf("Client.Databases() = %#v, want %#v", got, tt.want)
			}
			if tt.wantErr != "" && got != nil {
				t.Errorf("Client.Databases() = %#v with an error, want nil", got)
			}
			if runs := f.listRuns(t); runs != tt.wantListRun {
				t.Errorf("runs of the list query = %d, want %d", runs, tt.wantListRun)
			}
			if got := outputLines(t, rec, "stdout", "DEBUG"); !slices.Equal(got, tt.wantStdout) {
				t.Errorf("stdout records = %q, want %q", got, tt.wantStdout)
			}
			if got := outputLines(t, rec, "stderr", "INFO"); !slices.Equal(got, tt.wantStderr) {
				t.Errorf("stderr records = %q, want %q", got, tt.wantStderr)
			}
			if got := len(rec.records(t, "postgres server")); got != tt.wantServer {
				t.Errorf("postgres server records = %d, want %d", got, tt.wantServer)
			}
			if strings.Contains(rec.text(), testPassword) ||
				err != nil && strings.Contains(err.Error(), testPassword) {
				t.Errorf("the password is in the log %q or in the error %v", rec.text(), err)
			}
			if tt.wantListRun == 0 {
				return
			}
			wantArgs := []string{"-X", "-w", "-A", "-t", "-v", "ON_ERROR_STOP=1",
				"--record-separator-zero", "-c", listQuery}
			if args := f.listArgs(t); !slices.Equal(args, wantArgs) {
				t.Errorf("arguments = %q, want %q", args, wantArgs)
			}
			env, err := os.ReadFile(f.file("list-env"))
			if err != nil || string(env) != "postgres\nmega-doub\n" {
				t.Errorf("PGDATABASE and PGAPPNAME = %q, %v, want postgres and mega-doub",
					env, err)
			}
		})
	}
}
