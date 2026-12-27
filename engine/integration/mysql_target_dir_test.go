//go:build integration && linux

package integration

// cspell:ignore mariadb mysqlconn rsync xtrabackup

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/source/xtrabackup"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Values of the runtime of TestMysqlTargetDir, which name the temporary directory.
const (
	mysqlTargetInstance = "it"
	mysqlTargetRunID    = "20261227T000000Z-0123abcd"
)

// mysqlPrepared are the values of backup_type in the file of the checkpoints of a
// prepared copy: that of xtrabackup, then that of mariadb-backup.
var mysqlPrepared = []string{"backup_type = full-prepared", "backup_type = log-applied"}

// TestMysqlTargetDir copies in parallel a server of every version of the stand that has
// a physical copy with mode target_dir and prepare over the socket with the password:
// the program copies into a new directory under remote_tmp and prepares it there, and
// rsync brings it into dst/backup. A second run replaces dst/backup. After each run the
// copy is prepared, dst holds backup only and remote_tmp is empty. The directory of
// remote_tmp is under TMPDIR, which the containers of the stand see by the same path.
func TestMysqlTargetDir(t *testing.T) {
	requireProgram(t, "rsync")
	xtrabackup.Register()
	s := newMysqlStand(t)
	for _, kind := range s.servers {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			testMysqlTargetDir(t, s, kind)
		})
	}
}

// testMysqlTargetDir copies a server of kind twice, see TestMysqlTargetDir.
func testMysqlTargetDir(t *testing.T, s *mysqlStand, kind mysqlKind) {
	requirePhysical(t, kind)
	m := s.start(t, kind)
	m.createDatabase(t, mysqlStandDatabase, mysqlStandTables, mysqlStandRows)
	dst, remote := t.TempDir(), t.TempDir()
	dir := filepath.Join(dst, "backup")
	for run := 1; run <= 2; run++ {
		report, err := runTargetDir(context.Background(), t, m, dst, remote)
		if err != nil {
			t.Fatalf("Source.Run() %d error = %s", run, m.redact(err.Error()))
		}
		checkPhysicalReport(t, report, dir, source.KindTree)
		if names := entries(t, dst); !reflect.DeepEqual(names, []string{"backup"}) {
			t.Errorf("dst after run %d holds %q, want backup only", run, names)
		}
		if names := entries(t, remote); len(names) != 0 {
			t.Errorf("remote_tmp after run %d holds %q, want nothing", run, names)
		}
		checkPrepared(t, dir)
	}
}

// runTargetDir runs the source of the physical copy of m with mode target_dir, prepare
// and remote_tmp remote into dst over the socket with the password and the wrappers of
// m, on the local target with a new state directory.
func runTargetDir(ctx context.Context, t *testing.T, m *mysqlServer, dst,
	remote string) (*source.Report, error) {
	t.Helper()
	user, port, prepare := mysqlBackupUser, mysqlClosedPort, true
	mode := xtrabackup.ModeTargetDir
	src, err := source.Build(xtrabackup.Config{
		SourceBase: config.SourceBase{Type: physicalType(m.mysqlKind), ID: "physical"},
		Config: mysqlconn.Config{BinDir: &m.bin, Host: &m.socket, Port: &port,
			User: &user, Password: mysqlPhysicalRef},
		Mode: &mode, Prepare: &prepare, RemoteTmp: &remote})
	must(t, err)
	rt := &source.Runtime{Log: slog.New(slog.DiscardHandler),
		Transport: transport.NewLocal(), Secrets: connSecrets{mysqlPhysicalRef: m.password},
		Target: config.TargetSettings{Name: "it", Transport: "local"}, StateDir: t.TempDir(),
		Instance: mysqlTargetInstance, RunID: mysqlTargetRunID}
	return src.Run(ctx, rt, dst)
}

// checkPrepared checks that the file of the checkpoints in dir tells a prepared copy.
func checkPrepared(t *testing.T, dir string) {
	t.Helper()
	for _, name := range mysqlCheckpoints {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		must(t, err)
		for _, want := range mysqlPrepared {
			if strings.Contains(string(data), want) {
				return
			}
		}
		t.Errorf("%s = %q, want one of %q", filepath.Join(dir, name), data, mysqlPrepared)
		return
	}
	t.Errorf("%s has none of %q", dir, mysqlCheckpoints)
}
