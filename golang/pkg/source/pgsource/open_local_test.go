// cspell:ignore pgconn pgdg pgsource

package pgsource_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/source/pgsource"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// debian17 is what pg_dump 17 of Debian prints for --version.
const debian17 = "pg_dump (PostgreSQL) 17.11 (Debian 17.11-1.pgdg13+1)"

// tunnelPrefix is the start of the name of the directory of a tunnel.
const tunnelPrefix = "mega-doub-tunnel-"

// maxSocketPath is the longest path of a unix socket on every supported system.
const maxSocketPath = 103

// socketPathTail is the longest part that the tunnel adds to the directory of
// shortTempDir: its directory and its socket.
const socketPathTail = len("/mega-doub-tunnel-1234567890/.s.PGSQL.65535")

// shortTempDir returns the temporary directory of the process for the sockets of the
// test and points TMPDIR to it: the tunnel puts its socket there. The directory is a new
// one, removed after the test, unless that is too long for socket paths and the
// temporary directory itself still fits. The test fails when even that is too long.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(os.TempDir())
	if err == nil {
		dir, err = filepath.Abs(dir)
	}
	if err != nil {
		t.Fatal(err)
	}
	const nested = len("/pgs4294967295")
	if len(dir)+nested+socketPathTail <= maxSocketPath {
		if dir, err = os.MkdirTemp(dir, "pgs"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
	}
	if len(dir)+socketPathTail > maxSocketPath {
		t.Fatalf("temporary directory %q is too long for socket paths of %d bytes, "+
			"set a shorter TMPDIR", dir, maxSocketPath)
	}
	t.Setenv("TMPDIR", dir)
	return dir
}

// writeFakes writes the fake programs psql and pg_dump into a new directory and returns
// it. psql prints server for any query, or fails when it is empty; pg_dump prints client
// for --version.
func writeFakes(t *testing.T, server, client string) string {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skipf("no sh for the fake programs: %v", err)
	}
	bin := t.TempDir()
	psql := "#!/bin/sh\nprintf '%s\\n' " + transport.Quote(server) + "\n"
	if server == "" {
		psql = "#!/bin/sh\nprintf 'psql: connection refused\\n' >&2\nexit 2\n"
	}
	programs := map[string]string{"psql": psql, "pg_dump": "#!/bin/sh\nprintf '%s\\n' " +
		transport.Quote(client) + "\n"}
	for name, body := range programs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// tunnelDirs returns the names of the directories of the tunnels in dir.
func tunnelDirs(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		if strings.HasPrefix(e.Name(), tunnelPrefix) {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestOpen_local(t *testing.T) {
	both := []pgsource.Option{pgsource.WithVersion(),
		pgsource.WithClientCheck("pg_dump")}
	tests := []struct {
		name    string
		server  string
		client  string
		opts    []pgsource.Option
		wantErr string
	}{
		{name: "client of the same major version", server: "170004", client: debian17,
			opts: both},
		{name: "older client", server: "180001", client: debian17, opts: both,
			wantErr: "pg_dump version 17 is older than postgres server version 18"},
		{name: "failed query of the version", client: debian17, opts: both,
			wantErr: "query server version"},
		{name: "failed query of the version alone", opts: []pgsource.Option{
			pgsource.WithVersion()}, wantErr: "query server version"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := shortTempDir(t)
			bin := writeFakes(t, tt.server, tt.client)
			rt := &source.Runtime{Transport: transport.NewLocal(),
				LocalTransport: transport.NewLocal()}
			conn := pgconn.Config{RunOn: ptr(pgconn.RunOnLocal), Host: ptr("/run/pg"),
				Port: ptr(5433), BinDir: &bin}
			place, log, err := pgsource.Open(context.Background(), conn, rt, nil,
				tt.opts...)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Open() error = %v", err)
				}
				if place == nil || log == nil {
					t.Fatalf("Open() = %v, %v, want the place and the logger", place, log)
				}
				if dirs := tunnelDirs(t, tmp); len(dirs) != 1 {
					t.Errorf("directories of tunnels while the place is open = %q, "+
						"want one", dirs)
				}
				var report *source.Report
				err = nil
				pgsource.Close(place, &report, &err)
				if err != nil || report != nil {
					t.Errorf("Close() left error = %v, report = %v", err, report)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Open() error = %v, want %q in it", err, tt.wantErr)
				}
				if place != nil || log != nil {
					t.Errorf("Open() = %v, %v, want nil, nil", place, log)
				}
			}
			if dirs := tunnelDirs(t, tmp); len(dirs) != 0 {
				t.Errorf("directories of tunnels after Open and Close = %q, want none",
					dirs)
			}
		})
	}
}
