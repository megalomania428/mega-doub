//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore keygen psql sshd sslmode

import (
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
)

// TestPostgresFreezeControl dumps a database with pg_dump under pg-backup of the same
// source with the client psql, see runFreezeControl, on the newest version of the stand.
func TestPostgresFreezeControl(t *testing.T) {
	unsetPgEnv(t)
	stand := newPgStand(t)
	bin := megaDoubBinary(t)
	sshd := startSSHD(t, sshdProgram(t), requireProgram(t, "ssh-keygen"))
	c := stand.start(t, slices.Max(stand.versions), true)
	c.sql(t, "postgres", "GRANT EXECUTE ON FUNCTION pg_backup_start(text, boolean), "+
		"pg_backup_stop(boolean) TO "+pgIdent(stand.role)+";\n")
	c.createDatabase(t, freezeControlDatabase, 1, 10)
	source := fmt.Sprintf("        type: pg_dump\n        bin_dir: %s\n        host: %s\n"+
		"        port: %s\n        user: %s\n        databases_include: ['%s']\n"+
		"        globals: false\n", strconv.Quote(c.bin), strconv.Quote(c.socket), pgPort,
		strconv.Quote(stand.user), freezeControlDatabase)
	// psql runs in the container of the cluster, where the server listens on the loopback.
	freeze := fmt.Sprintf("            provider: %s\n            client: %s\n"+
		"            bin_dir: %s\n            host: %s\n            port: %s\n"+
		"            user: %s\n            password: %s\n            sslmode: disable\n",
		freezeProvider, pgconn.ClientPsql, strconv.Quote(c.bin), strconv.Quote(loopback),
		pgPort, strconv.Quote(stand.role), strconv.Quote("env:"+dumpsPasswordVariable))
	runFreezeControl(t, bin, sshd, c.rolePassword, source, freeze)
}
