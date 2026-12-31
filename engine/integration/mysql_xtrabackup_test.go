//go:build integration && linux

package integration

// cspell:ignore mariadb mbstream mysqlconn tablespaces xbstream xtrabackup

import (
	"context"
	"crypto/sha256"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/source/xtrabackup"
	"github.com/megalomania428/mega-doub/pkg/transport"
	"github.com/megalomania428/mega-doub/pkg/xbstream"
)

// mysqlPhysicalRef is the reference of the password of mysqlBackupUser in the tests of
// the physical copies.
const mysqlPhysicalRef = secret.Ref("it:physical")

// mysqlCancelBytes is the size of the part file of the stream at which
// TestMysqlXtrabackupCancel cancels the copy: the program streams the data files by
// then, and the system tablespaces of a server alone are bigger.
const mysqlCancelBytes = 1 << 20

// mysqlCancelWait is how long TestMysqlXtrabackupCancel waits for the part file to reach
// mysqlCancelBytes.
const mysqlCancelWait = 5 * time.Minute

// mysqlCheckpoints are the names of the file of the checkpoints at the top of a copy:
// xtrabackup and mariadb-backup 10.11, then mariadb-backup 11.4 and newer.
var mysqlCheckpoints = []string{"xtrabackup_checkpoints", "mariadb_backup_checkpoints"}

// TestMysqlXtrabackup copies in parallel a server of every version of the stand that has
// a physical copy with the source types xtrabackup and mariadb-backup over the socket
// with the password: a stream into a file that xbstream verifies, then unpack into a
// directory with the file of the checkpoints, which replaces the file.
func TestMysqlXtrabackup(t *testing.T) {
	xtrabackup.Register()
	s := newMysqlStand(t)
	for _, kind := range s.servers {
		t.Run(kind.key(), func(t *testing.T) {
			t.Parallel()
			testMysqlXtrabackup(t, s, kind)
		})
	}
}

// testMysqlXtrabackup copies a server of kind, see TestMysqlXtrabackup.
func testMysqlXtrabackup(t *testing.T, s *mysqlStand, kind mysqlKind) {
	requirePhysical(t, kind)
	m := s.start(t, kind)
	m.createDatabase(t, mysqlStandDatabase, mysqlStandTables, mysqlStandRows)
	dst := t.TempDir()
	file := filepath.Join(dst, physicalFile(kind))
	report, err := runPhysical(context.Background(), t, m, dst, false)
	if err != nil {
		t.Fatalf("Source.Run() of the file error = %s", m.redact(err.Error()))
	}
	checkPhysicalReport(t, report, file, source.KindStream)
	f, err := os.Open(file)
	must(t, err)
	stats, err := xbstream.Verify(context.Background(), f, xbstream.WithFormat(
		physicalFormat(kind)))
	_ = f.Close()
	if err != nil || stats.Files == 0 {
		t.Errorf("xbstream.Verify() of %s = %+v, %v, want files and no error", file, stats,
			err)
	}
	report, err = runPhysical(context.Background(), t, m, dst, true)
	if err != nil {
		t.Fatalf("Source.Run() of unpack error = %s", m.redact(err.Error()))
	}
	dir := filepath.Join(dst, "backup")
	checkPhysicalReport(t, report, dir, source.KindTree)
	if names := entries(t, dst); !reflect.DeepEqual(names, []string{"backup"}) {
		t.Errorf("dst after unpack holds %q, want backup only", names)
	}
	found := false
	for _, name := range mysqlCheckpoints {
		fi, err := os.Lstat(filepath.Join(dir, name))
		found = found || err == nil && fi.Mode().IsRegular()
	}
	if !found {
		t.Errorf("%s has none of %q", dir, mysqlCheckpoints)
	}
}

// requirePhysical skips the test for a version of MySQL without an image of xtrabackup.
func requirePhysical(t *testing.T, kind mysqlKind) {
	t.Helper()
	if _, ok := xtrabackupTags[kind.version]; !kind.family.mariadb && !ok {
		t.Skipf("no image of xtrabackup for MySQL %s: no physical copy", kind.version)
	}
}

// physicalType returns the source type of the family of kind.
func physicalType(kind mysqlKind) string {
	if kind.family.mariadb {
		return xtrabackup.TypeMariaDB
	}
	return xtrabackup.TypeMySQL
}

// physicalFile returns the name of the file of the stream of the source of kind.
func physicalFile(kind mysqlKind) string {
	if kind.family.mariadb {
		return "backup.mbstream"
	}
	return "backup.xbstream"
}

// physicalFormat returns the dialect of the stream of the source of kind.
func physicalFormat(kind mysqlKind) xbstream.Format {
	if kind.family.mariadb {
		return xbstream.MariaDB
	}
	return xbstream.Percona
}

// runPhysical runs the source of the physical copy of m into dst with ctx over the
// socket with the password and the wrappers of m.
func runPhysical(ctx context.Context, t *testing.T, m *mysqlServer, dst string,
	unpack bool) (*source.Report, error) {
	t.Helper()
	user, port := mysqlBackupUser, mysqlClosedPort
	src, err := source.Build(xtrabackup.Config{
		SourceBase: config.SourceBase{Type: physicalType(m.mysqlKind), ID: "physical"},
		Config: mysqlconn.Config{BinDir: &m.bin, Host: &m.socket, Port: &port,
			User: &user, Password: mysqlPhysicalRef},
		Unpack: &unpack})
	must(t, err)
	rt := &source.Runtime{Log: slog.New(slog.DiscardHandler),
		Transport: transport.NewLocal(), Secrets: connSecrets{mysqlPhysicalRef: m.password}}
	return src.Run(ctx, rt, dst)
}

// checkPhysicalReport checks that report has the one artifact path of kind and no
// warnings: the user of the stand has every right of the copy.
func checkPhysicalReport(t *testing.T, report *source.Report, path, kind string) {
	t.Helper()
	if len(report.Artifacts) != 1 || report.Artifacts[0].Path != path ||
		report.Artifacts[0].Kind != kind || report.Bytes == 0 || report.Files == 0 {
		t.Errorf("Report = %+v, want one %s artifact %s with bytes and files", report, kind,
			path)
	}
	if len(report.Warnings) != 0 {
		t.Errorf("Report.Warnings = %q, want none", report.Warnings)
	}
}

// entries returns the sorted names in dir.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	must(t, err)
	names := make([]string, 0, len(list))
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

// TestMysqlXtrabackupCancel cancels a copy in the middle, one after the other, on the
// first version of MySQL of the stand with an image of xtrabackup and on the first
// version of MariaDB, once the part file of the stream has mysqlCancelBytes. Right after
// Run the program is gone from its container, the scratch directory and the option file
// in /dev/shm are gone, the server holds no lock of the copy and the previous file of
// the stream is intact. The wrappers of the stand pass the signals of the cancellation
// to the program, see envWrapper.forwardDir.
func TestMysqlXtrabackupCancel(t *testing.T) {
	xtrabackup.Register()
	s := newMysqlStand(t)
	// Under the temporary directory of the stand, which the containers see. No other
	// copy runs meanwhile, so the scratch directories under it are those of the test.
	// The subtest sets TMPDIR to scratch only after the start of the server, whose
	// socket is under TMPDIR.
	scratch := t.TempDir()
	seen := map[string]bool{}
	for _, kind := range s.servers {
		_, tagged := xtrabackupTags[kind.version]
		if seen[kind.family.name] || !kind.family.mariadb && !tagged {
			continue
		}
		seen[kind.family.name] = true
		t.Run(kind.key(), func(t *testing.T) {
			testMysqlXtrabackupCancel(t, s, kind, scratch)
		})
	}
	if len(seen) == 0 {
		t.Skip("no version of the stand has a physical copy")
	}
}

// testMysqlXtrabackupCancel cancels a copy of a server of kind, see
// TestMysqlXtrabackupCancel.
func testMysqlXtrabackupCancel(t *testing.T, s *mysqlStand, kind mysqlKind,
	scratch string) {
	m := s.start(t, kind)
	m.createDatabase(t, mysqlStandDatabase, mysqlStandTables, mysqlStandRows)
	dst := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	if _, err := runPhysical(context.Background(), t, m, dst, false); err != nil {
		t.Fatalf("Source.Run() before the cancellation error = %s", m.redact(err.Error()))
	}
	file := filepath.Join(dst, physicalFile(kind))
	before := fileSum(t, file)
	shm := shmFiles(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var fired atomic.Bool
	go func() {
		deadline := time.Now().Add(mysqlCancelWait)
		for ctx.Err() == nil && time.Now().Before(deadline) {
			if fi, err := os.Stat(file + ".part"); err == nil && fi.Size() >= mysqlCancelBytes {
				fired.Store(true)
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	_, err := runPhysical(ctx, t, m, dst, false)
	if !fired.Load() {
		t.Fatalf("the part file did not reach %d bytes before the end, Source.Run() "+
			"error = %v", mysqlCancelBytes, err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Source.Run() error = %v, want context.Canceled", err)
	}
	container := m.name
	if !kind.family.mariadb {
		container = m.xtrabackup
	}
	checkProgramGone(t, s, container, physicalType(kind))
	if names := entries(t, dst); !reflect.DeepEqual(names, []string{filepath.Base(file)}) {
		t.Errorf("dst holds %q, want %s only", names, filepath.Base(file))
	}
	if fileSum(t, file) != before {
		t.Errorf("%s changed after the cancelled copy", file)
	}
	for _, name := range entries(t, scratch) {
		if strings.HasPrefix(name, project.Name+"-scratch.") {
			t.Errorf("scratch directory %s is left in TMPDIR", name)
		}
	}
	if left := shmLeft(t, shm); len(left) > 0 {
		t.Errorf("/dev/shm holds the new option files %q", left)
	}
	if kind.family.mariadb {
		m.sql(t, "", "SET SESSION lock_wait_timeout = 10;\nBACKUP STAGE START;\n"+
			"BACKUP STAGE END;\n")
		return
	}
	table := mysqlIdent(mysqlStandDatabase) + ".after_cancel"
	m.sql(t, "", "SET SESSION lock_wait_timeout = 10;\nLOCK INSTANCE FOR BACKUP;\n"+
		"UNLOCK INSTANCE;\nCREATE TABLE "+table+" (x INT);\nDROP TABLE "+table+";\n")
}

// fileSum returns the SHA-256 of the file.
func fileSum(t *testing.T, file string) [sha256.Size]byte {
	t.Helper()
	data, err := os.ReadFile(file)
	must(t, err)
	return sha256.Sum256(data)
}

// shmWait is how long shmLeft reads /dev/shm again for the new option files to go.
const shmWait = 5 * time.Second

// shmLeft returns the option files in /dev/shm that are not in before. Those of other
// copies on the host live only between their mktemp and rm, so it reads the directory
// again until no file is new or shmWait passes; a file left by the copy stays.
func shmLeft(t *testing.T, before map[string]bool) []string {
	t.Helper()
	deadline := time.Now().Add(shmWait)
	for {
		var left []string
		for name := range shmFiles(t) {
			if !before[name] {
				left = append(left, name)
			}
		}
		if len(left) == 0 || time.Now().After(deadline) {
			slices.Sort(left)
			return left
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// shmFiles returns the names in /dev/shm of the option files of the passwords.
func shmFiles(t *testing.T) map[string]bool {
	t.Helper()
	list, err := os.ReadDir("/dev/shm")
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]bool{}
	}
	must(t, err)
	names := map[string]bool{}
	for _, e := range list {
		if strings.HasPrefix(e.Name(), project.Name+"-defaults.") {
			names[e.Name()] = true
		}
	}
	return names
}

// checkProgramGone fails the test when a process of the container has the command name
// program. No other copy runs in the container meanwhile.
func checkProgramGone(t *testing.T, s *mysqlStand, container, program string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), podmanCallTimeout)
	defer cancel()
	out, err := commandOutput("processes of "+container, podmanCommand(ctx, s.podman,
		"exec", container, "sh", "-c",
		`for f in /proc/[0-9]*/comm; do cat "$f"; done 2>/dev/null; true`))
	must(t, err)
	if slices.Contains(strings.Split(out, "\n"), program) {
		t.Errorf("%s still runs in %s right after the cancelled copy", program, container)
	}
}
