// cspell:ignore Distrib mariadb mysqlconn mysqldump ubu

package mysqlconn_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

func TestPlace_CheckClientVersion(t *testing.T) {
	const (
		mysql84 = "mysqldump  Ver 8.4.13 for Linux on x86_64 " +
			"(MySQL Community Server - GPL)"
		maria118 = "mariadb-dump from 11.8.10-MariaDB, client 10.19 for " +
			"debian-linux-gnu (x86_64)"
		maria1011 = "mariadb-dump  Ver 10.19 Distrib 10.11.20-MariaDB, for " +
			"debian-linux-gnu (x86_64)"
	)
	tests := []struct {
		name        string
		family      mysqlconn.Family
		password    bool   // password and user are set
		server      string // body of the fake client for SELECT VERSION()
		program     string
		programBody string // body of the program after it keeps its arguments
		wantPrefix  []string
		wantErr     string
		wantExit    int  // code of the unwrapped *transport.ExitError, 0 for none
		wantRun     bool // the program ran
		wantStdout  []string
		wantStderr  []string
	}{
		{
			name:        "same version",
			family:      mysqlconn.FamilyMySQL,
			server:      `printf '8.4.13\n'`,
			program:     "mysqldump",
			programBody: `printf '%s\n' '` + mysql84 + `'`,
			wantRun:     true,
			wantStdout:  []string{mysql84},
		},
		{
			name:        "older patch of the same series with password",
			family:      mysqlconn.FamilyMySQL,
			password:    true,
			server:      `printf '8.4.20\n'`,
			program:     "mysqldump",
			programBody: `printf '%s\n' '` + mysql84 + `'`,
			wantPrefix:  []string{"--defaults-file=/dev/fd/3", "--no-login-paths"},
			wantRun:     true,
			wantStdout:  []string{mysql84},
		},
		{
			name:        "newer series",
			family:      mysqlconn.FamilyMySQL,
			server:      `printf '8.4.13\n'`,
			program:     "mysqldump",
			programBody: `printf 'mysqldump  Ver 9.7.4 for Linux on x86_64\n'`,
			wantRun:     true,
			wantStdout:  []string{"mysqldump  Ver 9.7.4 for Linux on x86_64"},
		},
		{
			name:        "older series",
			family:      mysqlconn.FamilyMySQL,
			server:      `printf '9.7.4\n'`,
			program:     "mysqldump",
			programBody: `printf '%s\n' '` + mysql84 + `'`,
			wantErr: "mysqldump version 8.4.13 is older than mysql server " +
				"version 9.7.4",
			wantRun:    true,
			wantStdout: []string{mysql84},
		},
		{
			name:        "mariadb 11",
			family:      mysqlconn.FamilyMariaDB,
			server:      `printf '11.8.10-MariaDB-ubu2404\n'`,
			program:     "mariadb-dump",
			programBody: `printf '%s\n' '` + maria118 + `'`,
			wantRun:     true,
			wantStdout:  []string{maria118},
		},
		{
			name:        "mariadb 10.11 for a newer server",
			family:      mysqlconn.FamilyMariaDB,
			server:      `printf '11.4.14-MariaDB-ubu2404\n'`,
			program:     "mariadb-dump",
			programBody: `printf '%s\n' '` + maria1011 + `'`,
			wantErr: "mariadb-dump version 10.11.20 is older than mariadb server " +
				"version 11.4.14",
			wantRun:    true,
			wantStdout: []string{maria1011},
		},
		{
			name:        "program of another family",
			family:      mysqlconn.FamilyMySQL,
			server:      `printf '8.4.13\n'`,
			program:     "mysqldump",
			programBody: `printf 'mysqldump from 11.8.6-MariaDB, client 10.19\n'`,
			wantErr: "mysqldump is a program of mariadb version 11.8.6: " +
				"mysql is required for mysql server version 8.4.13",
			wantRun:    true,
			wantStdout: []string{"mysqldump from 11.8.6-MariaDB, client 10.19"},
		},
		{
			name:        "output without the version",
			family:      mysqlconn.FamilyMySQL,
			server:      `printf '8.4.13\n'`,
			program:     "mysqldump",
			programBody: `printf 'mysqldump Ver 8.4\n'`,
			wantErr: "no version of MySQL or MariaDB in output of " +
				"mysqldump --version",
			wantRun:    true,
			wantStdout: []string{"mysqldump Ver 8.4"},
		},
		{
			name:        "failed run",
			family:      mysqlconn.FamilyMariaDB,
			server:      `printf '11.8.10-MariaDB\n'`,
			program:     "mariadb-dump",
			programBody: `printf 'boom\n' >&2; exit 3`,
			wantErr:     "exit code 3",
			wantExit:    3,
			wantRun:     true,
			wantStderr:  []string{"boom"},
		},
		{
			name:        "server below the minimum",
			family:      mysqlconn.FamilyMySQL,
			server:      `printf '8.0.40\n'`,
			program:     "mysqldump",
			programBody: `printf '%s\n' '` + mysql84 + `'`,
			wantErr:     "mysql server version 8.0.40 is not supported",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeClient(t, tt.family, fakeBodies{server: tt.server})
			argsFile := filepath.Join(f.dir, "program-args")
			writeProgram(t, f.dir, tt.program,
				fmt.Sprintf("printf '%%s\\0' \"$@\" > '%s'\n%s\n", argsFile,
					tt.programBody))
			c := mysqlconn.Config{BinDir: &f.dir, Host: ptr(testSocket)}
			if tt.password {
				c.User, c.Password = ptr("backup"), "test:plain"
			}
			rec := &logRecorder{}
			p := openPlace(t, c, tt.family, rec)
			err := p.CheckClientVersion(context.Background(), tt.program)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("Place.CheckClientVersion() error = %v", err)
			case tt.wantErr != "" &&
				(err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("Place.CheckClientVersion() error = %v, want %q", err,
					tt.wantErr)
			}
			if exitErr, ok := err.(*transport.ExitError); tt.wantExit != 0 &&
				(!ok || exitErr.Code != tt.wantExit) {
				t.Errorf("error = %#v, want unwrapped *transport.ExitError with code %d",
					err, tt.wantExit)
			}
			data, statErr := os.ReadFile(argsFile)
			if ran := statErr == nil; ran != tt.wantRun {
				t.Fatalf("%s ran = %v, want %v", tt.program, ran, tt.wantRun)
			}
			if tt.wantRun {
				got := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
				want := slices.Concat(tt.wantPrefix, socketArgs)
				if tt.password {
					want = append(want, "--user=backup")
				}
				want = append(want, "--version")
				if !slices.Equal(got, want) {
					t.Errorf("arguments of %s = %q, want %q", tt.program, got, want)
				}
			}
			if got := outputLines(t, rec, tt.program, "stdout", "DEBUG"); !slices.Equal(
				got, tt.wantStdout) {
				t.Errorf("stdout records = %q, want %q", got, tt.wantStdout)
			}
			if got := outputLines(t, rec, tt.program, "stderr", "INFO"); !slices.Equal(
				got, tt.wantStderr) {
				t.Errorf("stderr records = %q, want %q", got, tt.wantStderr)
			}
			if got := len(rec.records(t, "mysql server")); got != 1 {
				t.Errorf("records mysql server = %d, want 1", got)
			}
		})
	}
}
