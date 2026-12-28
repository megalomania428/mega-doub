//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore keygen sshd spassword

import (
	"crypto/rand"
	"fmt"
	"go/version"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

const (
	// freezeControlDatabase is the database that the dumps of the tests of the service
	// session of a freezer copy.
	freezeControlDatabase = "it_freeze_control"
	// freezeControlSource is the ID of the source of these tests.
	freezeControlSource = "frozen"
)

// TestMysqlFreezeControl dumps a database with mysqldump under mysql-ftwrl of the same
// source with the client mysql, see runFreezeControl, on the newest version of MySQL of
// the stand.
func TestMysqlFreezeControl(t *testing.T) {
	s := newMysqlStand(t)
	bin := megaDoubBinary(t)
	sshd := startSSHD(t, sshdProgram(t), requireProgram(t, "ssh-keygen"))
	var kind mysqlKind
	for _, k := range s.servers {
		// Compare takes versions of Go; an empty one is older than any other.
		if k.family == mysqlFamilies[0] &&
			version.Compare("go"+k.version, "go"+kind.version) > 0 {
			kind = k
		}
	}
	m := s.start(t, kind)
	m.createDatabase(t, freezeControlDatabase, 1, 10)
	// login returns the fields of the connection after indent. The programs run in the
	// container of the server and reach it on its port there.
	login := func(indent string) string {
		return fmt.Sprintf("%[1]sbin_dir: %[2]s\n%[1]shost: %[3]s\n%[1]sport: %[4]s\n"+
			"%[1]suser: %[5]s\n%[1]spassword: %[6]s\n", indent, strconv.Quote(m.bin),
			strconv.Quote(loopback), mysqlPort, strconv.Quote(mysqlBackupUser),
			strconv.Quote("env:"+dumpsPasswordVariable))
	}
	source := "        type: mysqldump\n" + login("        ") +
		"        databases_include: ['" + freezeControlDatabase + "']\n" +
		"        globals: false\n"
	freeze := "            provider: mysql-ftwrl\n            client: " +
		mysqlconn.ClientMysql + "\n            flavor: " + kind.family.name + "\n" +
		login("            ")
	runFreezeControl(t, bin, sshd, m.password, source, freeze)
}

// runFreezeControl backs up one source of the ssh target loop with the fields source and
// the freezer with the fields freeze, which runs a program on the target. With 8
// parallel sources the target has one data session, and the dump of the source needs it
// before the thaw, so a freezer in the data session would hold up its own source until
// max_freeze. password is the value of dumpsPasswordVariable.
func runFreezeControl(t *testing.T, bin string, sshd *sshServer, password, source,
	freeze string) {
	t.Helper()
	dir := t.TempDir()
	base := storageConfig{dir: dir, url: filepath.Join(dir, "storage"),
		snapshotID: "it-freeze-control"}
	var b strings.Builder
	b.WriteString(strings.Replace(base.yaml(), "global:\n",
		"global:\n  parallel_sources: 8\n  timeout: 3m\n", 1))
	b.WriteString("targets:\n")
	target := dumpsScenario{dumpsShared: dumpsShared{sshd: sshd}}
	target.loopTarget(&b)
	fmt.Fprintf(&b, "      - id: %s\n%s        hooks:\n          max_freeze: 60s\n"+
		"          freeze:\n%s", freezeControlSource, source, freeze)
	config := filepath.Join(dir, "mega-doub.yaml")
	must(t, os.WriteFile(config, []byte(b.String()), 0o600))
	env := pgClientEnv(environ(passwordVariable+"="+rand.Text(),
		dumpsPasswordVariable+"="+password))
	var recs records
	for _, command := range []string{"init", "backup"} {
		run := startMega(t, bin, config, env, command)
		if err := run.finish(); err != nil {
			t.Fatalf("mega-doub %s: %v\n%s", command, err,
				strings.ReplaceAll(run.stderr.String(), password, "***"))
		}
		recs = parseRecords(run.stderr.Bytes())
	}
	match := map[string]string{"target": "loop", "source": freezeControlSource}
	for _, msg := range []string{"freezer frozen", "source completed", "freezer thawed"} {
		wantRecord(t, recs, msg, match)
	}
}
