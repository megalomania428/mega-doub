// cspell:ignore dumpall pgconn pgdg psql

package pgconn_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/transport"
)

func TestPlace_CheckClientVersion(t *testing.T) {
	requirePrograms(t, "sh")
	const debian17 = "pg_dumpall (PostgreSQL) 17.11 (Debian 17.11-1.pgdg13+1)"
	tests := []struct {
		name        string
		versionBody string // body of the fake psql
		programBody string // body of the fake pg_dumpall after it keeps its arguments
		wantErr     string
		wantExit    int  // code of the *transport.ExitError, 0 for none
		wantRun     bool // pg_dumpall ran
		wantStdout  []string
		wantStderr  []string
	}{
		{
			name:        "same major version",
			versionBody: `printf '170004\n'`,
			programBody: `printf '%s\n' '` + debian17 + `'`,
			wantRun:     true,
			wantStdout:  []string{debian17},
		},
		{
			name:        "newer client",
			versionBody: `printf '170004\n'`,
			programBody: `printf 'pg_dumpall (PostgreSQL) 18.7\n'`,
			wantRun:     true,
			wantStdout:  []string{"pg_dumpall (PostgreSQL) 18.7"},
		},
		{
			name:        "development version",
			versionBody: `printf '190000\n'`,
			programBody: `printf 'pg_dumpall (PostgreSQL) 19devel'`,
			wantRun:     true,
			wantStdout:  []string{"pg_dumpall (PostgreSQL) 19devel"},
		},
		{
			name:        "older client",
			versionBody: `printf '180001\n'`,
			programBody: `printf 'pg_dumpall (PostgreSQL) 17.11\n'`,
			wantErr:     "pg_dumpall version 17 is older than postgres server version 18",
			wantRun:     true,
			wantStdout:  []string{"pg_dumpall (PostgreSQL) 17.11"},
		},
		{
			name:        "output without the version",
			versionBody: `printf '170004\n'`,
			programBody: `printf 'pg_dumpall 17.11\n'`,
			wantErr:     "no version of PostgreSQL in output of pg_dumpall --version",
			wantRun:     true,
			wantStdout:  []string{"pg_dumpall 17.11"},
		},
		{
			name:        "prefix without digits",
			versionBody: `printf '170004\n'`,
			programBody: `printf 'pg_dumpall (PostgreSQL) devel\n'`,
			wantErr:     "no version of PostgreSQL in output of pg_dumpall --version",
			wantRun:     true,
			wantStdout:  []string{"pg_dumpall (PostgreSQL) devel"},
		},
		{
			name:        "failed run",
			versionBody: `printf '170004\n'`,
			programBody: `printf 'boom\n' >&2; exit 3`,
			wantErr:     "exit code 3",
			wantExit:    3,
			wantRun:     true,
			wantStderr:  []string{"boom"},
		},
		{
			name:        "server below the minimum",
			versionBody: `printf '140013\n'`,
			programBody: `printf 'pg_dumpall (PostgreSQL) 17.11\n'`,
			wantErr:     "postgres server version 140013 is not supported",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakePsql(t, tt.versionBody, ":")
			writeProgram(t, f.dir, "pg_dumpall",
				fmt.Sprintf("printf '%%s\\0' \"$@\" > '%s'\n%s\n",
					f.file("dumpall-args"), tt.programBody))
			rec := &logRecorder{}
			err := openPsql(t, f, rec).CheckClientVersion(context.Background(),
				"pg_dumpall")
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("Place.CheckClientVersion() error = %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("Place.CheckClientVersion() error = %v, want %q", err, tt.wantErr)
			}
			if exitErr, ok := err.(*transport.ExitError); tt.wantExit != 0 &&
				(!ok || exitErr.Code != tt.wantExit) {
				t.Errorf("error = %#v, want unwrapped *transport.ExitError with code %d",
					err, tt.wantExit)
			}
			_, statErr := os.Stat(f.file("dumpall-args"))
			if ran := statErr == nil; ran != tt.wantRun {
				t.Fatalf("pg_dumpall ran = %v, want %v", ran, tt.wantRun)
			}
			if tt.wantRun {
				if got := f.args(t, "dumpall-args"); !slices.Equal(got,
					[]string{"--version"}) {
					t.Errorf("arguments of pg_dumpall = %q, want [--version]", got)
				}
			}
			if got := programLines(t, rec, "pg_dumpall", "stdout", "DEBUG"); !slices.Equal(
				got, tt.wantStdout) {
				t.Errorf("stdout records = %q, want %q", got, tt.wantStdout)
			}
			if got := programLines(t, rec, "pg_dumpall", "stderr", "INFO"); !slices.Equal(
				got, tt.wantStderr) {
				t.Errorf("stderr records = %q, want %q", got, tt.wantStderr)
			}
			if got := len(rec.records(t, "postgres server")); got != 1 {
				t.Errorf("records postgres server = %d, want 1", got)
			}
		})
	}
}

// programLines returns the lines of the records postgres output of the program, of the
// stream and of the level.
func programLines(t *testing.T, rec *logRecorder, program, stream,
	level string) []string {
	t.Helper()
	var lines []string
	for _, r := range rec.records(t, "postgres output") {
		if r["program"] == program && r["stream"] == stream && r["level"] == level {
			lines = append(lines, fmt.Sprint(r["line"]))
		}
	}
	return lines
}
