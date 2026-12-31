//go:build integration && linux

package integration

// cspell:ignore duplicacy mongorestore norc

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/internal/project"
)

// The objects of TestMongoAdmin on the server of every version.
const (
	mongoAdminDB     = "admin"           // the database of the users and the roles
	mongoAdminApp    = "it_admin_app"    // the database of mongoAdminUser, in the copy
	mongoAdminOther  = "it_admin_other"  // a database that mongoAdminUser only reads
	mongoAdminRole   = "itAdminReader"   // the role of admin that reads mongoAdminOther
	mongoAdminUser   = "it_admin_user"   // readWrite on mongoAdminApp and mongoAdminRole
	mongoAdminNarrow = "it_admin_narrow" // user and role: mongoAdminApp, no listDatabases
	// mongoAdminAppVar and mongoAdminNarrowVar are the variables of podman exec with the
	// passwords of mongoAdminUser and mongoAdminNarrow.
	mongoAdminAppVar    = "IT_MONGO_APP"
	mongoAdminNarrowVar = "IT_MONGO_NARROW"
)

// mongoAdminNarrowVariable holds the password of mongoAdminNarrow for the env:
// reference of the source narrow.
var mongoAdminNarrowVariable = project.EnvPrefix + "IT_MONGO_NARROW_PASSWORD"

// mongoAdminSeed fills %[1]q and %[2]q with a document each and creates the role %[3]q
// that reads %[2]q, the user %[4]q with readWrite on %[1]q and %[3]q, whose password is
// in the variable %[5]s, and the user %[6]q with its role of the same name that reads
// %[1]q without listDatabases, whose password is in the variable %[7]s.
const mongoAdminSeed = `const admin = db.getSiblingDB("admin");
db.getSiblingDB(%[1]q).items.insertOne({_id: 1});
db.getSiblingDB(%[2]q).items.insertOne({_id: 1});
admin.createRole({role: %[3]q, roles: [],
	privileges: [{resource: {db: %[2]q, collection: ""}, actions: ["find"]}]});
admin.createUser({user: %[4]q, pwd: process.env.%[5]s,
	roles: [{role: "readWrite", db: %[1]q}, {role: %[3]q, db: "admin"}]});
admin.createRole({role: %[6]q, roles: [], privileges: [{resource: {db: %[1]q,
	collection: ""}, actions: ["find", "listCollections", "listIndexes"]}]});
admin.createUser({user: %[6]q, pwd: process.env.%[7]s, roles: [%[6]q]});`

// mongoAdminGrants prints the roles of the user %[1]q and the roles and privileges of
// the role %[2]q as JSON with sorted arrays, whose order differs between servers.
const mongoAdminGrants = `const admin = db.getSiblingDB("admin");
const user = admin.getUser(%[1]q), role = admin.getRole(%[2]q, {showPrivileges: true});
if (!user || !role) throw Error("no user or role");
const sorted = list => list.map(x => JSON.stringify(x)).sort();
print(JSON.stringify({user: sorted(user.roles), roles: sorted(role.roles),
	privileges: sorted(role.privileges.map(p => ({db: p.resource.db,
		collection: p.resource.collection, actions: p.actions.slice().sort()})))}));`

// mongoAdminWrites writes into %[1]q, reads %[2]q and wants the write into %[2]q
// refused with the code 13, Unauthorized.
const mongoAdminWrites = `db.getSiblingDB(%[1]q).items.insertOne({_id: 2});
db.getSiblingDB(%[2]q).items.find().toArray();
let refused = false;
try {
	db.getSiblingDB(%[2]q).items.insertOne({_id: 2});
} catch (e) {
	if (e.code !== 13) throw e;
	refused = true;
}
if (!refused) throw Error("the write into %[2]s passed");`

// mongoAdminForms are the sources of TestMongoAdmin: format bson into directories and
// into dump.archive.
var mongoAdminForms = []mongoDumpsForm{
	{source: "dir", keys: "format: bson"},
	{source: "archive", keys: "archive: true"},
}

// mongoAdminNarrowForms are the sources of the user without listDatabases: format bson
// and json into directories write the other databases, dump.archive fails as a whole.
var mongoAdminNarrowForms = []mongoDumpsForm{
	{source: "narrow", keys: "format: bson"},
	{source: "narrow-json", keys: "format: json"},
	{source: "narrow-archive", keys: "archive: true"},
}

// TestMongoAdmin backs up admin, which the default databases_exclude keeps, and a
// database of a server of every version in parallel into directories and into
// dump.archive.
//
// mongorestore of every restored form puts the users and the roles on a
// clean server without access control and on a new server of the stand: the grants
// equal the source, and on the new server the restored user logs in, writes its
// database and may not write another. A user without the action listDatabases does
// not see admin: admin and its sources fail in directories, bson and json, and in
// dump.archive.
func TestMongoAdmin(t *testing.T) {
	s := newMongoStand(t)
	patched := duplicacyCLI{name: "patched", bin: requireEnv(t, "MEGA_DOUB_IT_PATCHED")}
	bin := megaDoubBinary(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			t.Parallel()
			mongoAdminScenario(t, s, version, bin, patched)
		})
	}
}

// mongoAdminScenario runs TestMongoAdmin on a server of the version.
func mongoAdminScenario(t *testing.T, s *mongoStand, version, bin string,
	patched duplicacyCLI) {
	t.Helper()
	server := s.start(t, version)
	appPassword, narrowPassword := rand.Text(), rand.Text()
	env := []string{mongoPasswordVar + "=" + server.adminPassword,
		mongoAdminAppVar + "=" + appPassword, mongoAdminNarrowVar + "=" + narrowPassword}
	_, err := mongoAdminShell(server, mongoAdmin, env, fmt.Sprintf(mongoAdminSeed,
		mongoAdminApp, mongoAdminOther, mongoAdminRole, mongoAdminUser, mongoAdminAppVar,
		mongoAdminNarrow, mongoAdminNarrowVar))
	must(t, err)
	grantsScript := fmt.Sprintf(mongoAdminGrants, mongoAdminUser, mongoAdminRole)
	grants, err := mongoAdminShell(server, mongoAdmin, env, grantsScript)
	must(t, err)
	sc := newMegaScenario(t, "admin"+version, bin, patched,
		[]string{mongoDumpsPasswordVariable + "=" + server.backupPassword,
			mongoAdminNarrowVariable + "=" + narrowPassword},
		[]string{server.adminPassword, server.backupPassword, appPassword, narrowPassword})
	sc.configure(t, mongoAdminTargets(server, mongoBackup, mongoDumpsPasswordVariable,
		mongoDumpsPatterns(mongoAdminDB, mongoAdminApp), mongoAdminForms))
	sc.wait(t, sc.start(t, "init"), 0)
	recs, rev := sc.finishBackup(t, sc.start(t, "backup"), 0)
	for _, f := range mongoAdminForms {
		match := map[string]string{"target": mongoDumpsTarget, "source": f.source,
			"item": mongoAdminDB}
		if skipped := recs.find("source item skipped", match); len(skipped) > 0 {
			t.Errorf("source %s skipped admin: %v", f.source, skipped)
		}
	}
	restored := sc.restore(t, rev)
	dir := filepath.Join(restored, mongoDumpsTarget, "dir")
	users := filepath.Join(dir, mongoAdminDB, "system.users.bson")
	if _, err := os.Stat(users); err != nil {
		t.Errorf("source dir has no users: %v", err)
	}
	archive := filepath.Join(restored, mongoDumpsTarget, "archive", "dump.archive")
	if !slices.Contains(archivePrelude(t, archive), "admin.system.users") {
		t.Error("source archive has no users")
	}
	for _, option := range []string{"--dir=" + dir, "--archive=" + archive} {
		t.Run(strings.TrimPrefix(strings.SplitN(option, "=", 2)[0], "--"),
			func(t *testing.T) {
				args := []string{option, "--stopOnError"}
				clean := server.restoreStandalone(t, args)
				got, err := mongoAdminShell(clean, "", nil, grantsScript)
				must(t, err)
				if got != grants {
					t.Errorf("grants on a clean server = %s, want %s", got, grants)
				}
				target := s.start(t, version)
				must(t, target.mongorestore(args...))
				got, err = mongoAdminShell(target, mongoAdmin,
					[]string{mongoPasswordVar + "=" + target.adminPassword}, grantsScript)
				must(t, err)
				if got != grants {
					t.Errorf("grants on a new server = %s, want %s", got, grants)
				}
				_, err = mongoAdminShell(target, mongoAdminUser,
					[]string{mongoAdminAppVar + "=" + appPassword},
					fmt.Sprintf(mongoAdminWrites, mongoAdminApp, mongoAdminOther))
				must(t, err)
			})
	}
	t.Run("narrow", func(t *testing.T) {
		sc.configure(t, mongoAdminTargets(server, mongoAdminNarrow,
			mongoAdminNarrowVariable, nil, mongoAdminNarrowForms))
		recs, _ := sc.finishBackup(t, sc.start(t, "backup"), 1)
		for _, f := range mongoAdminNarrowForms {
			match := map[string]string{"target": mongoDumpsTarget, "source": f.source}
			wantRecord(t, recs, "source failed", match)
			// An archive fails its one item; a directory fails admin and writes app.
			if f.keys != "archive: true" {
				wantRecord(t, recs, "source item completed", map[string]string{
					"target": mongoDumpsTarget, "source": f.source,
					"item": mongoAdminApp})
				match["item"] = mongoAdminDB
			}
			failed := recs.find("source item failed", match)
			if len(failed) != 1 || !strings.Contains(fmt.Sprint(failed[0]["error"]),
				"listDatabases") {
				t.Errorf("records source item failed of %s = %v, want one about "+
					"listDatabases", f.source, failed)
			}
		}
	})
}

// mongoAdminTargets returns the YAML of the target here with a source mongodb of the
// keys of every form: direct to the port of the server m as the user with the password
// of the env: reference variable and with the default databases_exclude. include goes
// into databases_include; nil leaves it out.
func mongoAdminTargets(m *mongoServer, user, variable string, include []string,
	forms []mongoDumpsForm) string {
	var b strings.Builder
	fmt.Fprintf(&b, "targets:\n  - name: %s\n    transport: local\n    sources:\n",
		mongoDumpsTarget)
	for _, f := range forms {
		fmt.Fprintf(&b, "      - id: %s\n        type: mongodb\n        hosts: %s\n",
			f.source, quoteList([]string{net.JoinHostPort(loopback,
				strconv.Itoa(m.port))}))
		fmt.Fprintf(&b, "        through: direct\n        user: %s\n        password: %s\n",
			strconv.Quote(user), strconv.Quote("env:"+variable))
		if include != nil {
			fmt.Fprintf(&b, "        databases_include: %s\n", quoteList(include))
		}
		fmt.Fprintf(&b, "        %s\n", f.keys)
	}
	return b.String()
}

// mongoAdminShell runs the script with mongosh in the container of m and returns its
// trimmed stdout without the passwords of m. With a user the script runs after the
// login of the user of admin with the password of the first variable of env; env goes
// only into the environment of podman, see mongoServer.command. A failed login or a
// script that throws is an error.
func mongoAdminShell(m *mongoServer, user string, env []string,
	script string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), mongoCommandTimeout)
	defer cancel()
	if user != "" {
		name, _, _ := strings.Cut(env[0], "=")
		script = fmt.Sprintf("db.getSiblingDB(\"admin\").auth(%q, process.env.%s);\n",
			user, name) + script
	}
	out, err := commandOutput("mongosh as "+user+" in "+m.name, m.command(ctx, env,
		"mongosh", "--quiet", "--norc", m.localURI(), "--eval", script))
	if err != nil {
		return "", errors.New(m.redact(err.Error()))
	}
	return m.redact(out), nil
}
