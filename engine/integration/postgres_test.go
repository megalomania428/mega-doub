//go:build integration && linux

package integration

// cspell:ignore dbname devel doub isready pgdg wal walfile ünïcødé юникод копия архив
// cspell:ignore libpq passwd newline conmon subtests
// cspell:ignore esac pgappname pgchannelbinding pgclientencoding pgconnect pgdatabase
// cspell:ignore pgdatestyle pggeqo pggssdelegation pggssencmode pggsslib pghost
// cspell:ignore pghostaddr pgkrbsrvname pglike pgloadbalancehosts pglocaledir
// cspell:ignore pgmaxprotocolversion pgminprotocolversion pgoauthcafile pgoptions
// cspell:ignore pgpassfile pgpassword pgport pgrequireauth pgrequirepeer pgrequiressl
// cspell:ignore pgservice pgservicefile pgsslcert pgsslcompression pgsslcrl pgsslcrldir
// cspell:ignore pgsslkey pgsslmaxprotocolversion pgsslminprotocolversion pgsslmode
// cspell:ignore pgsslrootcert pgsslsni pgsysconfdir pgtargetsessionattrs pgtest pgtz
// cspell:ignore pguser rmfail rmfailed dotenv DOTENV envdir ENVDIR fakedir FAKEDIR

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// pgStandDatabase is the database of TestPostgresStand, with spaces, '=', a quote, a
// backslash and letters outside ASCII in its name like the databases of the scenarios.
const pgStandDatabase = `копия = архив it's \ back ünïcødé`

// pgLogWait is how long a test waits for a line in the log of a container: a server
// writes it after the client got its answer, and a loaded host delays it.
const pgLogWait = 15 * time.Second

// pgMarkerWait is how long requireLogging waits for one marker: a marker that runs
// before the server applies a reloaded setting never reaches the log.
const pgMarkerWait = time.Second

// pgStandMoreDatabases are databases with names that psql takes for a connection string
// or for options as the argument -d.
var pgStandMoreDatabases = []string{"postgresql://user@host/db", "dbname=postgres",
	"--dbname=x -h y"}

// pgLibpqVars are the environment variables of libpq, psql and pg_dump from the chapter
// "Environment Variables" of the documentation of libpq.
var pgLibpqVars = []string{"PGHOST", "PGHOSTADDR", "PGPORT", "PGDATABASE", "PGUSER",
	"PGPASSWORD", "PGPASSFILE", "PGREQUIREAUTH", "PGCHANNELBINDING", "PGSERVICE",
	"PGSERVICEFILE", "PGOPTIONS", "PGAPPNAME", "PGSSLMODE", "PGREQUIRESSL",
	"PGSSLCOMPRESSION", "PGSSLCERT", "PGSSLKEY", "PGSSLROOTCERT", "PGSSLCRL",
	"PGSSLCRLDIR", "PGSSLSNI", "PGREQUIREPEER", "PGSSLMINPROTOCOLVERSION",
	"PGSSLMAXPROTOCOLVERSION", "PGMINPROTOCOLVERSION", "PGMAXPROTOCOLVERSION",
	"PGGSSENCMODE", "PGKRBSRVNAME", "PGGSSLIB", "PGGSSDELEGATION", "PGCONNECT_TIMEOUT",
	"PGCLIENTENCODING", "PGTARGETSESSIONATTRS", "PGLOADBALANCEHOSTS", "PGOAUTHCAFILE",
	"PGSYSCONFDIR", "PGLOCALEDIR", "PGDATESTYLE", "PGTZ", "PGGEQO"}

// TestPostgresStand runs a cluster of every version of the stand in parallel: logins
// by peer over the socket and by password over TCP, a database with rows, the archive
// of WAL, a second container from a copy of the data directory of the stopped cluster
// and the removal of both containers. Clusters of the newest version run with
// superusers of other names of the OS. The times of the slowest podman run of a new
// cluster of every version, with the pull of its image, go into the summary of
// integration.sh; copies of clusters are left out.
func TestPostgresStand(t *testing.T) {
	s := newPgStand(t)
	s.timings = &pgTimings{slowest: map[int]pgTiming{}}
	summary := os.Getenv("MEGA_DOUB_IT_SUMMARY")
	// A cleanup of the test runs after its parallel subtests have ended.
	t.Cleanup(func() {
		writePgSummary(t, summary, pgSummaryLine(s.client, s.versions, s.timings.times()))
	})
	for _, version := range s.versions {
		t.Run(fmt.Sprintf("pg%d", version), func(t *testing.T) {
			t.Parallel()
			testPostgresStand(t, s, version)
		})
	}
	newest := slices.Max(s.versions)
	for _, name := range []string{"postgres", "pgtest", pgRole} {
		t.Run("user-"+name, func(t *testing.T) {
			t.Parallel()
			testPostgresUser(t, s, newest, name)
		})
	}
}

// testPostgresUser checks a cluster of the version whose superuser has the name of the
// user of the OS, whatever the image has under the ID of the user: the container takes
// the name from the passwd of the stand, so the login by peer works.
func testPostgresUser(t *testing.T, s *pgStand, version int, name string) {
	named := *s
	named.user, named.role = name, pgRoleFor(name)
	c := named.start(t, version, false)
	if got := c.sql(t, "postgres", "SELECT current_user;\n"); got != name {
		t.Errorf("user over the socket = %q, want %q", got, name)
	}
	got, err := c.tcp(c.rolePassword, "SELECT current_user;\n", "dbname=postgres")
	if err != nil || got != named.role {
		t.Errorf("user over TCP = %q, %v, want %q", got, err, named.role)
	}
	requirePeer(t, c)
}

// requirePeer fails the test when the socket of c accepts the role of the stand: with
// peer the role is another user than the one of the OS, with trust the login passes.
func requirePeer(t *testing.T, c *pgCluster) {
	t.Helper()
	_, err := c.psql("postgres", c.stand.role, "SELECT current_user;\n")
	if err == nil || !strings.Contains(err.Error(), "Peer authentication failed") {
		t.Errorf("login of %s over the socket: %v, want Peer authentication failed",
			c.stand.role, err)
	}
}

// requireGone fails the test when podman still knows the container name or cannot tell.
func requireGone(t *testing.T, s *pgStand, name string) {
	t.Helper()
	exists, err := s.containerExists(name)
	if err != nil {
		t.Errorf("removal of %s: %v", name, err)
	} else if exists {
		t.Errorf("container %s exists after its removal", name)
	}
}

// podmanLog returns the whole log of the container of c and whether podman ended in
// the timeout: a hung podman cannot hold the test for more than timeout and pgWaitDelay.
func podmanLog(t *testing.T, c *pgCluster, timeout time.Duration) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var out bytes.Buffer
	cmd := c.stand.podmanCmd(ctx, "logs", c.name)
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err != nil && ctx.Err() != nil {
		return "", false
	}
	if err != nil {
		t.Fatal(c.redact(fmt.Sprintf("podman logs %s: %v: %s", c.name, err, out.Bytes())))
	}
	return out.String(), true
}

// waitLog reads the log of the container of c until it has the line with want, which
// a server can write after the client got its answer, for up to wait and pgWaitDelay
// of a hung podman. It returns the last log and whether it has want.
func waitLog(t *testing.T, c *pgCluster, want string, wait time.Duration) (string, bool) {
	t.Helper()
	deadline := time.Now().Add(wait)
	var log string
	for {
		timeout := min(pgLogsTimeout, time.Until(deadline))
		if out, ok := podmanLog(t, c, timeout); ok {
			if log = out; strings.Contains(log, want) {
				return log, true
			}
		}
		if !time.Now().Before(deadline) {
			return log, false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// requireLogging runs a statement with a new marker, waiting pgMarkerWait for it in
// the log of the container of c, again with another marker up to pgLogWait in all.
// A marker in the log shows that the server logs statements, also after the
// asynchronous reload of a setting; without it the test cannot tell whether a password
// stays out of the log, so it fails.
func requireLogging(t *testing.T, c *pgCluster, setting string) {
	t.Helper()
	deadline := time.Now().Add(pgLogWait)
	for {
		marker := "marker_" + strings.ToLower(rand.Text())
		c.sql(t, "postgres", "SELECT '"+marker+"';\n")
		if _, ok := waitLog(t, c, marker, pgMarkerWait); ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s does not make the server log statements", setting)
		}
	}
}

// requireNoRolePassword creates a role in the database postgres, once with a failure
// of CREATE ROLE and once with its success, while the server logs every statement
// because of the settings of the server, the database or the role. It fails the test
// when the password of the role is in the log of the container or in the error. The
// messages have no password: the passwords of c are masked in them.
func requireNoRolePassword(t *testing.T, c *pgCluster) {
	t.Helper()
	user := pgIdent(c.stand.user)
	tests := []struct {
		name  string
		set   string
		reset string
	}{
		{
			name:  "log_statement of the database",
			set:   "ALTER DATABASE postgres SET log_statement = 'all';\n",
			reset: "ALTER DATABASE postgres RESET log_statement;\n",
		},
		{
			name:  "log_min_duration_statement of the database",
			set:   "ALTER DATABASE postgres SET log_min_duration_statement = 0;\n",
			reset: "ALTER DATABASE postgres RESET log_min_duration_statement;\n",
		},
		{
			name: "sampling of statements of the role",
			set: "ALTER ROLE " + user + " SET log_min_duration_sample = 0;\n" +
				"ALTER ROLE " + user + " SET log_statement_sample_rate = 1;\n",
			reset: "ALTER ROLE " + user + " RESET log_min_duration_sample;\n" +
				"ALTER ROLE " + user + " RESET log_statement_sample_rate;\n",
		},
		{
			name:  "sampling of transactions of the database",
			set:   "ALTER DATABASE postgres SET log_transaction_sample_rate = 1;\n",
			reset: "ALTER DATABASE postgres RESET log_transaction_sample_rate;\n",
		},
		{
			name: "log_statement of the server",
			set: "ALTER SYSTEM SET log_statement = 'all';\n" +
				"ALTER SYSTEM SET log_min_duration_statement = 0;\n" +
				"SELECT pg_reload_conf();\n",
			reset: "ALTER SYSTEM RESET log_statement;\n" +
				"ALTER SYSTEM RESET log_min_duration_statement;\n" +
				"SELECT pg_reload_conf();\n",
		},
	}
	for _, tt := range tests {
		for _, fail := range []bool{true, false} {
			name := tt.name + "/success"
			if fail {
				name = tt.name + "/failure"
			}
			t.Run(name, func(t *testing.T) {
				c.sql(t, "postgres", tt.set)
				requireLogging(t, c, tt.name)
				begin := "begin_" + strings.ToLower(rand.Text())
				c.sql(t, "postgres", "SELECT '"+begin+"';\n")
				role := randomPgRole(c.stand.user)
				if _, ok := waitLog(t, c, begin, pgLogWait); !ok {
					t.Fatalf("no begin marker in the log of %s", c.name)
				}
				if fail {
					c.sql(t, "postgres",
						"ALTER DATABASE postgres SET default_transaction_read_only = on;\n")
				}
				err := c.createRole(role, c.rolePassword)
				if fail {
					c.sql(t, "postgres", "SET default_transaction_read_only = off;\n"+
						"ALTER DATABASE postgres RESET default_transaction_read_only;\n")
					if err == nil {
						t.Fatal("CREATE ROLE succeeds in a read-only transaction")
					}
					if msg := err.Error(); strings.Contains(msg, c.rolePassword) ||
						strings.Contains(msg, pgSecretMask) || strings.Contains(msg, "LINE 1") {
						t.Errorf("error of CREATE ROLE has the password or its statement: %s",
							c.redact(msg))
					}
				} else {
					must(t, err)
					c.sql(t, "postgres", "DROP ROLE "+pgIdent(role)+";\n")
				}
				marker := "end_" + strings.ToLower(rand.Text())
				c.sql(t, "postgres", "SELECT '"+marker+"';\n")
				log, ok := waitLog(t, c, marker, pgLogWait)
				if !ok {
					t.Fatalf("no end marker in the log of %s:\n%s", c.name,
						c.redact(lastLines(log, pgLogLines)))
				}
				_, current, _ := strings.Cut(log, begin)
				if fail && !strings.Contains(current, "read-only transaction") {
					t.Errorf("no failure of CREATE ROLE in the log of %s:\n%s", c.name,
						c.redact(lastLines(log, pgLogLines)))
				}
				if strings.Contains(log, c.rolePassword) {
					t.Errorf("the log of %s has the password of a role", c.name)
				}
				c.sql(t, "postgres", tt.reset)
			})
		}
	}
}

// randomPgRole returns a name for a role of a test that is not the name user of the OS,
// the name of the superuser.
func randomPgRole(user string) string {
	for {
		if role := "stand_" + strings.ToLower(rand.Text()); role != user {
			return role
		}
	}
}

// testPostgresStand checks the stand with a cluster of the version.
func testPostgresStand(t *testing.T, s *pgStand, version int) {
	c := s.start(t, version, true)
	label := `{{index .Config.Labels "%s"}}`
	ctx, cancel := context.WithTimeout(context.Background(), pgCallTimeout)
	owner := text(t, s.podmanCmd(ctx, "inspect", "--format",
		fmt.Sprintf(label+" "+label+" "+label, pgLabelPID, pgLabelStart, pgLabelRun),
		c.name))
	cancel()
	// text trims the space before an empty label of the run.
	wantOwner := strings.TrimSpace(fmt.Sprintf("%d %d %s", os.Getpid(), s.startTime,
		s.run))
	if owner != wantOwner {
		t.Errorf("labels %s, %s and %s of %s differ from the process and the run of "+
			"the test", pgLabelPID, pgLabelStart, pgLabelRun, c.name)
	}
	if got := c.sql(t, "postgres", "SELECT current_user;\n"); got != s.user {
		t.Errorf("user over the socket = %q, want %q", got, s.user)
	}
	requirePeer(t, c)
	requireNoRolePassword(t, c)
	got, err := c.tcp(c.rolePassword, "SELECT current_user;\n", "dbname=postgres")
	if err != nil || got != s.role {
		t.Errorf("user over TCP = %q, %v, want %q", got, err, s.role)
	}
	if _, err := c.tcp(c.rolePassword+"x", "SELECT 1;\n", "dbname=postgres"); err == nil {
		t.Error("a wrong password logs in over TCP")
	}
	_, err = c.tcp(c.rolePassword, "IDENTIFY_SYSTEM;\n", "replication=true")
	if err != nil {
		t.Errorf("replication over TCP: %v", err)
	}
	c.createDatabase(t, pgStandDatabase, 2, 1000)
	c.sql(t, pgStandDatabase, `CREATE SCHEMA "a.b";
CREATE TABLE "a.b".c (id int);
INSERT INTO "a.b".c SELECT generate_series(1, 3);
CREATE SCHEMA a;
CREATE TABLE a."b.c" (id int);
INSERT INTO a."b.c" SELECT generate_series(1, 5);
CREATE SCHEMA "new
line";
CREATE TABLE "new
line"."t""q" (id int);
INSERT INTO "new
line"."t""q" SELECT generate_series(1, 7);
`)
	want := map[string]int64{"public.t1": 1000, "public.t2": 1000, `"a.b".c`: 3,
		`a."b.c"`: 5, "\"new\nline\".\"t\"\"q\"": 7}
	for _, name := range pgStandMoreDatabases {
		c.createDatabase(t, name, 1, 10)
		if got := c.sql(t, name, "SELECT current_database();\n"); got != name {
			t.Errorf("database over the socket = %q, want %q", got, name)
		}
		got, err := c.tcp(c.rolePassword, "SELECT current_database();\n", pgDBName(name))
		if err != nil || got != name {
			t.Errorf("database over TCP = %q, %v, want %q", got, err, name)
		}
		more := map[string]int64{"public.t1": 10}
		if got := c.rowCounts(t, name); !reflect.DeepEqual(got, more) {
			t.Errorf("rows of %q = %v, want %v", name, got, more)
		}
	}
	if got := c.rowCounts(t, pgStandDatabase); !reflect.DeepEqual(got, want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
	segment := c.sql(t, "postgres", "SELECT pg_walfile_name(pg_switch_wal());\n")
	waitFile(t, filepath.Join(c.archive, segment), 60*time.Second)
	c.stop(t)
	// The first attempt publishes the free port of the stopped cluster, as podman can;
	// podman can publish it again on the next attempts, which then are rejected too.
	var attempts []int
	c.pickPort = func(attempt, avoid int) int {
		attempts = append(attempts, attempt)
		if attempt == 0 {
			return avoid
		}
		return 0
	}
	copied := c.startCopy(t, c.copyData(t))
	if len(attempts) < 2 || len(attempts) > pgCopyAttempts ||
		len(c.rejected) != len(attempts)-1 {
		t.Errorf("attempts of the copy = %v, rejected = %v, want 2 to %d attempts, "+
			"all but the last rejected", attempts, c.rejected, pgCopyAttempts)
	}
	for _, name := range c.rejected {
		requireGone(t, s, name)
	}
	if copied.port == c.port {
		t.Errorf("the copy publishes the port %d of the original cluster", c.port)
	}
	if got := copied.rowCounts(t, pgStandDatabase); !reflect.DeepEqual(got, want) {
		t.Errorf("rows of the copy = %v, want %v", got, want)
	}
	got, err = copied.tcp(c.rolePassword, "SELECT current_user;\n", "dbname=postgres")
	if err != nil || got != s.role {
		t.Errorf("user over TCP of the copy = %q, %v, want %q", got, err, s.role)
	}
	for _, cluster := range []*pgCluster{copied, c} {
		cluster.remove(t)
		requireGone(t, s, cluster.name)
	}
}

// waitFile waits up to timeout for the file path.
func waitFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s after %s", path, timeout)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func Test_waitLog(t *testing.T) {
	type args struct {
		podman string
		want   string
		wait   time.Duration
	}
	tests := []struct {
		name   string
		args   args
		wantOK bool
	}{
		{
			name:   "line in the log",
			args:   args{podman: "echo 'a line'", want: "line", wait: time.Second},
			wantOK: true,
		},
		{
			name: "no line",
			args: args{podman: "echo 'a line'", want: "other", wait: time.Second},
		},
		{
			// The child of the script keeps the pipe of the output, as conmon can.
			name: "hung podman",
			args: args{podman: "sleep 12; echo 'a line'", want: "line", wait: time.Second},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podman := fakeProgram(t, t.TempDir(), "podman", tt.args.podman)
			c := &pgCluster{stand: &pgStand{podman: podman}, name: "mega-doub-it-pg"}
			start := time.Now()
			_, ok := waitLog(t, c, tt.args.want, tt.args.wait)
			if ok != tt.wantOK {
				t.Errorf("waitLog() = %v, want %v", ok, tt.wantOK)
			}
			if limit := tt.args.wait + pgWaitDelay + 4*time.Second; time.Since(start) > limit {
				t.Errorf("waitLog() took %s, want not more than %s", time.Since(start),
					limit)
			}
		})
	}
}

func Test_parsePgVersions(t *testing.T) {
	type args struct {
		list string
	}
	tests := []struct {
		name    string
		args    args
		want    []int
		wantErr bool
	}{
		{
			name: "default",
			args: args{list: pgVersionsDefault},
			want: []int{15, 16, 17, 18},
		},
		{
			name: "any white space",
			args: args{list: " 18\t17\n"},
			want: []int{18, 17},
		},
		{
			name:    "empty",
			args:    args{list: " "},
			wantErr: true,
		},
		{
			name:    "not a number",
			args:    args{list: "15 16.1"},
			wantErr: true,
		},
		{
			name:    "older than 15",
			args:    args{list: "14 15"},
			wantErr: true,
		},
		{
			name:    "repeated",
			args:    args{list: "16 17 16"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parsePgVersions(tt.args.list)
			if (err != nil) != tt.wantErr {
				t.Errorf("parsePgVersions() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parsePgVersions() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_newestPgBin(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"9.6", "15", "17", "18", "main"} {
		must(t, os.MkdirAll(filepath.Join(root, dir, "bin"), 0o755))
	}
	for _, dir := range []string{"9.6", "15", "17", "main"} {
		must(t, os.WriteFile(filepath.Join(root, dir, "bin", "pg_dump"), nil, 0o755))
	}
	// 18 has pg_dump as a directory, not as a program.
	must(t, os.Mkdir(filepath.Join(root, "18", "bin", "pg_dump"), 0o755))
	type args struct {
		root string
	}
	tests := []struct {
		name    string
		args    args
		want    string
		wantErr bool
	}{
		{
			name: "newest with pg_dump",
			args: args{root: root},
			want: filepath.Join(root, "17", "bin"),
		},
		{
			name:    "no versions",
			args:    args{root: t.TempDir()},
			wantErr: true,
		},
		{
			name:    "no root",
			args:    args{root: filepath.Join(root, "absent")},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := newestPgBin(tt.args.root)
			if (err != nil) != tt.wantErr {
				t.Errorf("newestPgBin() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("newestPgBin() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_parsePgVersion(t *testing.T) {
	type args struct {
		out string
	}
	tests := []struct {
		name    string
		args    args
		want    int
		wantErr bool
	}{
		{
			name: "Debian",
			args: args{out: "pg_dump (PostgreSQL) 17.11 (Debian 17.11-1.pgdg13+1)\n"},
			want: 17,
		},
		{
			name: "plain",
			args: args{out: "pg_dump (PostgreSQL) 18.1"},
			want: 18,
		},
		{
			name: "development",
			args: args{out: "pg_dump (PostgreSQL) 19devel"},
			want: 19,
		},
		{
			name:    "not PostgreSQL",
			args:    args{out: "pg_dump 17.11"},
			wantErr: true,
		},
		{
			name:    "no number",
			args:    args{out: "pg_dump (PostgreSQL) devel"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parsePgVersion(tt.args.out)
			if (err != nil) != tt.wantErr {
				t.Errorf("parsePgVersion() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("parsePgVersion() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_parsePodmanPort(t *testing.T) {
	type args struct {
		out string
	}
	tests := []struct {
		name    string
		args    args
		want    int
		wantErr bool
	}{
		{
			name: "loopback",
			args: args{out: loopback + ":44713\n"},
			want: 44713,
		},
		{
			name: "first line",
			args: args{out: loopback + ":44713\n" + loopback + ":44714\n"},
			want: 44713,
		},
		{
			name:    "empty",
			args:    args{out: "\n"},
			wantErr: true,
		},
		{
			name:    "all addresses",
			args:    args{out: "0.0.0.0:44713\n"},
			wantErr: true,
		},
		{
			name:    "not a port",
			args:    args{out: loopback + ":x\n"},
			wantErr: true,
		},
		{
			name:    "no port",
			args:    args{out: loopback + "\n"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parsePodmanPort(tt.args.out)
			if (err != nil) != tt.wantErr {
				t.Errorf("parsePodmanPort() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("parsePodmanPort() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_parseRowCounts(t *testing.T) {
	type args struct {
		out string
	}
	tests := []struct {
		name    string
		args    args
		want    map[string]int64
		wantErr bool
	}{
		{
			name: "tables",
			args: args{out: "public.t1|1000\x00public.t2|0\x00"},
			want: map[string]int64{"public.t1": 1000, "public.t2": 0},
		},
		{
			name: "bar in the name",
			args: args{out: `public."a|b"|7` + "\x00"},
			want: map[string]int64{`public."a|b"`: 7},
		},
		{
			name: "dots in the names",
			args: args{out: `"a.b".c|1` + "\x00" + `a."b.c"|2` + "\x00"},
			want: map[string]int64{`"a.b".c`: 1, `a."b.c"`: 2},
		},
		{
			name: "line feed in the name",
			args: args{out: "\"a\nb\".c|3\x00public.t1|4"},
			want: map[string]int64{"\"a\nb\".c": 3, "public.t1": 4},
		},
		{
			name: "no tables",
			args: args{out: ""},
			want: map[string]int64{},
		},
		{
			name:    "no count",
			args:    args{out: "public.t1\x00"},
			wantErr: true,
		},
		{
			name:    "count is not a number",
			args:    args{out: "public.t1|many"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseRowCounts(tt.args.out)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseRowCounts() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !tt.wantErr && !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseRowCounts() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_pgRoleFor(t *testing.T) {
	type args struct {
		osUser string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "user of the name of the role",
			args: args{osUser: pgRole},
			want: pgRole + pgRoleSuffix,
		},
		{
			name: "another user",
			args: args{osUser: "coder"},
			want: pgRole,
		},
		{
			name: "user of the name with the suffix",
			args: args{osUser: pgRole + pgRoleSuffix},
			want: pgRole,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := pgRoleFor(tt.args.osUser)
			if got != tt.want {
				t.Errorf("pgRoleFor() = %v, want %v", got, tt.want)
			}
			if got == tt.args.osUser {
				t.Errorf("pgRoleFor() = %v, equal to the user", got)
			}
		})
	}
}

func Test_pgIdent(t *testing.T) {
	type args struct {
		name string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "space and letters outside ASCII",
			args: args{name: pgStandDatabase},
			want: `"` + pgStandDatabase + `"`,
		},
		{
			name: "double quote",
			args: args{name: `a"b`},
			want: `"a""b"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pgIdent(tt.args.name); got != tt.want {
				t.Errorf("pgIdent() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_validPgRun(t *testing.T) {
	type args struct {
		run string
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "empty",
			args: args{run: ""},
			want: true,
		},
		{
			name: "letters, digits, dot, underscore and dash",
			args: args{run: "run-Ab_1.z"},
			want: true,
		},
		{
			name: "longest",
			args: args{run: strings.Repeat("a", pgRunMax)},
			want: true,
		},
		{
			name: "too long",
			args: args{run: strings.Repeat("a", pgRunMax+1)},
			want: false,
		},
		{
			name: "equals sign",
			args: args{run: "a=b"},
			want: false,
		},
		{
			name: "space",
			args: args{run: "a b"},
			want: false,
		},
		{
			name: "letter outside ASCII",
			args: args{run: "юникод"},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := validPgRun(tt.args.run); got != tt.want {
				t.Errorf("validPgRun() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_lastLines(t *testing.T) {
	type args struct {
		s string
		n int
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "more lines",
			args: args{s: "1\n2\n3\n", n: 2},
			want: "2\n3",
		},
		{
			name: "fewer lines",
			args: args{s: "1\n2", n: 40},
			want: "1\n2",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := lastLines(tt.args.s, tt.args.n); got != tt.want {
				t.Errorf("lastLines() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_pgSummaryLine(t *testing.T) {
	type args struct {
		client   int
		versions []int
		times    map[int]pgTiming
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "every version",
			args: args{client: 18, versions: []int{15, 18}, times: map[int]pgTiming{
				15: {run: 1234567890 * time.Nanosecond, ready: 2 * time.Second},
				18: {run: 500 * time.Millisecond, ready: 1500 * time.Millisecond},
			}},
			want: "postgres client 18: pg15 1.235s + 2s, pg18 500ms + 1.5s",
		},
		{
			name: "version without a cluster",
			args: args{client: 17, versions: []int{15, 16}, times: map[int]pgTiming{
				15: {run: 500 * time.Millisecond, ready: 1500 * time.Millisecond},
			}},
			want: "postgres client 17: pg15 500ms + 1.5s, pg16 -",
		},
		{
			name: "order of the versions",
			args: args{client: 18, versions: []int{18, 15}, times: map[int]pgTiming{
				15: {run: 500 * time.Millisecond, ready: 1500 * time.Millisecond},
				18: {run: 2 * time.Second, ready: 3 * time.Second},
			}},
			want: "postgres client 18: pg18 2s + 3s, pg15 500ms + 1.5s",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := pgSummaryLine(tt.args.client, tt.args.versions, tt.args.times)
			if got != tt.want {
				t.Errorf("pgSummaryLine() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_pgTimings_note(t *testing.T) {
	type noted struct {
		version int
		timing  pgTiming
	}
	short := pgTiming{run: time.Second, ready: 2 * time.Second}
	long := pgTiming{run: 5 * time.Second, ready: 3 * time.Second}
	tests := []struct {
		name  string
		notes []noted
		want  map[int]pgTiming
	}{
		{
			name:  "short run after a long one",
			notes: []noted{{18, long}, {18, short}},
			want:  map[int]pgTiming{18: long},
		},
		{
			name:  "long run after a short one",
			notes: []noted{{18, short}, {18, long}},
			want:  map[int]pgTiming{18: long},
		},
		{
			name:  "versions do not affect each other",
			notes: []noted{{15, long}, {18, short}},
			want:  map[int]pgTiming{15: long, 18: short},
		},
		{
			name:  "no notes",
			notes: nil,
			want:  map[int]pgTiming{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &pgTimings{slowest: map[int]pgTiming{}}
			for _, n := range tt.notes {
				p.note(n.version, n.timing)
			}
			if got := p.times(); !maps.Equal(got, tt.want) {
				t.Errorf("times() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_pgTimings_times(t *testing.T) {
	p := &pgTimings{slowest: map[int]pgTiming{}}
	kept := pgTiming{run: time.Second, ready: 2 * time.Second}
	p.note(18, kept)
	got := p.times()
	got[18] = pgTiming{run: time.Hour}
	got[15] = pgTiming{run: time.Hour}
	want := map[int]pgTiming{18: kept}
	if again := p.times(); !maps.Equal(again, want) {
		t.Errorf("times() after a change of the copy = %v, want %v", again, want)
	}
}

// fakeProgram writes the executable shell script name with the body into dir.
func fakeProgram(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	must(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755))
	return path
}

func Test_pgClientEnv(t *testing.T) {
	type args struct {
		environ []string
		extra   []string
	}
	all := []string{"PATH=/bin", "HOME=/home/a", "TMPDIR=/var/tmp/t", "PGLIKE=1"}
	var libpq []string
	for _, name := range pgLibpqVars {
		libpq = append(libpq, name+"=x")
	}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{
			name: "no variables of libpq",
			args: args{environ: []string{"PATH=/bin", "HOME=/home/a"}},
			want: []string{"PATH=/bin", "HOME=/home/a"},
		},
		{
			name: "every variable of libpq",
			args: args{environ: append([]string{"PATH=/bin"}, libpq...)},
			want: []string{"PATH=/bin"},
		},
		{
			name: "host address, service and options",
			args: args{environ: []string{"PGHOSTADDR=127.0.0.1", "PGSERVICE=a",
				"PGOPTIONS=-c x=y", "PGSSLMODE=require", "PGPASSFILE=/f", "HOME=/h"}},
			want: []string{"HOME=/h"},
		},
		{
			name: "extra variables come last and replace the inherited ones",
			args: args{environ: append([]string{"PGPASSWORD=old"}, all...),
				extra: []string{"PGPASSWORD=new"}},
			want: []string{"PATH=/bin", "HOME=/home/a", "TMPDIR=/var/tmp/t",
				"PGPASSWORD=new"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := pgClientEnv(tt.args.environ, tt.args.extra...)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("pgClientEnv() = %v, want %v", got, tt.want)
			}
		})
	}
}

// envNames returns the names of the variables of the entries NAME=value, so that a
// message of a test has no value: the environment of CI has secrets.
func envNames(entries []string) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name, _, _ := strings.Cut(entry, "=")
		names = append(names, name)
	}
	return names
}

// Test_pgCluster_clientEnv runs fake client programs that save their environment with
// every variable of libpq set in the environment of the test, and a variable with a
// value of many lines, one of which looks like a variable of libpq, as in a DOTENV of
// CI. The programs write the entries with a zero byte after each, and the messages of
// the test have the names of the variables only.
func Test_pgCluster_clientEnv(t *testing.T) {
	for _, name := range pgLibpqVars {
		t.Setenv(name, "127.0.0.1")
	}
	const dotenv = "A=1\nPGPASSWORD=from-dotenv\nB=2\n"
	t.Setenv("MEGA_DOUB_IT_KEEP", "1")
	t.Setenv("MEGA_DOUB_IT_DOTENV", dotenv)
	dir := t.TempDir()
	t.Setenv("MEGA_DOUB_IT_ENVDIR", dir)
	dump := `dir=${MEGA_DOUB_IT_ENVDIR:?}; env -0 > "$dir/$(basename "$0").env"`
	fakeProgram(t, dir, "psql", dump+"\necho ok")
	fakeProgram(t, dir, "pg_dump", dump+"\necho 'pg_dump (PostgreSQL) 18.1'")
	fakeProgram(t, dir, "pg_isready", dump)
	s := &pgStand{bin: dir, user: "u", role: pgRole, ready: time.Second}
	c := &pgCluster{stand: s, socket: dir, port: 1}
	tests := []struct {
		name string
		prog string
		call func() error
		want string
	}{
		{
			name: "version",
			prog: "pg_dump",
			call: func() error { _, err := s.clientVersion(); return err },
		},
		{
			name: "script over the socket",
			prog: "psql",
			call: func() error {
				_, err := c.psql("postgres", "u", "SELECT 1;\n")
				return err
			},
			want: "PGDATABASE=postgres",
		},
		{
			name: "script over TCP",
			prog: "psql",
			call: func() error {
				_, err := c.tcp("pw", "SELECT 1;\n", "dbname=postgres")
				return err
			},
			want: "PGPASSWORD=pw",
		},
		{
			name: "readiness",
			prog: "pg_isready",
			call: c.waitReady,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.call(); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(dir, tt.prog+".env"))
			must(t, err)
			entries := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
			var got []string
			for _, entry := range entries {
				if strings.HasPrefix(entry, "PG") {
					got = append(got, entry)
				}
			}
			var want []string
			if tt.want != "" {
				want = []string{tt.want}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("variables of libpq of %s: names %v, want names %v (or other values)",
					tt.prog, envNames(got), envNames(want))
			}
			for _, keep := range []string{"MEGA_DOUB_IT_KEEP=1", "MEGA_DOUB_IT_DOTENV=" + dotenv} {
				if !slices.Contains(entries, keep) {
					t.Errorf("%s lost the variable %s that is not of libpq", tt.prog,
						envNames([]string{keep})[0])
				}
			}
		})
	}
}

func Test_validPgUser(t *testing.T) {
	type args struct {
		name string
		uid  int
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{name: "ordinary", args: args{name: "coder", uid: 1000}},
		{name: "name of the user of the image", args: args{name: "postgres", uid: 1000}},
		{name: "ID of the user of the image", args: args{name: "pgtest", uid: 999}},
		{name: "name of the role", args: args{name: pgRole, uid: 1001}},
		{name: "pg_ in the middle", args: args{name: "a_pg_b", uid: 1000}},
		{name: "root", args: args{name: "root", uid: 0}, wantErr: true},
		{name: "empty", args: args{name: "", uid: 1000}, wantErr: true},
		{name: "reserved prefix", args: args{name: "pg_monitor", uid: 1000}, wantErr: true},
		{name: "reserved prefix only", args: args{name: "pg_", uid: 1000}, wantErr: true},
		{name: "colon", args: args{name: "a:b", uid: 1000}, wantErr: true},
		{name: "line feed", args: args{name: "a\nb", uid: 1000}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := validPgUser(tt.args.name, tt.args.uid); (err != nil) != tt.wantErr {
				t.Errorf("validPgUser() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func Test_pgPasswd(t *testing.T) {
	type args struct {
		name string
		uid  int
		gid  int
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "name of the user of the image with another ID",
			args: args{name: "postgres", uid: 1000, gid: 1000},
			want: "root:x:0:0:root:/root:/bin/sh\n" +
				"postgres:x:1000:1000:PostgreSQL stand:/var/lib/postgresql:/bin/sh\n",
		},
		{
			name: "ID of the user of the image with another name",
			args: args{name: "pgtest", uid: 999, gid: 998},
			want: "root:x:0:0:root:/root:/bin/sh\n" +
				"pgtest:x:999:998:PostgreSQL stand:/var/lib/postgresql:/bin/sh\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := pgPasswd(tt.args.name, tt.args.uid, tt.args.gid)
			if got != tt.want {
				t.Errorf("pgPasswd() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_checkPgImage(t *testing.T) {
	type args struct {
		image string
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{name: "default", args: args{image: pgImageDefault}},
		{name: "Docker Hub", args: args{image: "docker.io/library/postgres"}},
		{name: "registry with a port", args: args{image: "registry:5000/postgres"}},
		{name: "localhost", args: args{image: "localhost/postgres"}},
		{name: "localhost with a port", args: args{image: "localhost:5000/team/pg"}},
		{name: "short name", args: args{image: "postgres"}, wantErr: true},
		{name: "user and name", args: args{image: "library/postgres"}, wantErr: true},
		{name: "empty registry", args: args{image: "/postgres"}, wantErr: true},
		{name: "empty", args: args{image: ""}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := checkPgImage(tt.args.image); (err != nil) != tt.wantErr {
				t.Errorf("checkPgImage() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func Test_pgRedact(t *testing.T) {
	type args struct {
		s       string
		secrets []string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "statement of the error",
			args: args{s: "LINE 1: CREATE ROLE r PASSWORD 'ABC'", secrets: []string{"ABC"}},
			want: "LINE 1: CREATE ROLE r PASSWORD '" + pgSecretMask + "'",
		},
		{
			name: "two passwords, one of them twice",
			args: args{s: "a B a", secrets: []string{"a", "B"}},
			want: pgSecretMask + " " + pgSecretMask + " " + pgSecretMask,
		},
		{
			name: "empty password",
			args: args{s: "text", secrets: []string{""}},
			want: "text",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pgRedact(tt.args.s, tt.args.secrets...); got != tt.want {
				t.Errorf("pgRedact() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_pgDBName(t *testing.T) {
	type args struct {
		name string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "plain", args: args{name: "postgres"}, want: "dbname='postgres'"},
		{name: "equals sign", args: args{name: "a = b"}, want: "dbname='a = b'"},
		{name: "quote", args: args{name: "it's"}, want: `dbname='it\'s'`},
		{name: "backslash", args: args{name: `a\b`}, want: `dbname='a\\b'`},
		{name: "both", args: args{name: `\'`}, want: `dbname='\\\''`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pgDBName(tt.args.name); got != tt.want {
				t.Errorf("pgDBName() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_pgStand_containerExists(t *testing.T) {
	type args struct {
		code int
	}
	tests := []struct {
		name    string
		args    args
		want    bool
		wantErr bool
	}{
		{name: "exists", args: args{code: 0}, want: true},
		{name: "does not exist", args: args{code: 1}},
		{name: "broken storage", args: args{code: 125}, wantErr: true},
		{name: "other code", args: args{code: 2}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podman := fakeProgram(t, t.TempDir(), "podman",
				fmt.Sprintf("echo 'storage failed' >&2; exit %d", tt.args.code))
			s := &pgStand{podman: podman}
			got, err := s.containerExists("mega-doub-it-pg17-x")
			if (err != nil) != tt.wantErr {
				t.Fatalf("containerExists() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("containerExists() = %v, want %v", got, tt.want)
			}
			if err != nil && (!strings.Contains(err.Error(), fmt.Sprint(tt.args.code)) ||
				!strings.Contains(err.Error(), "storage failed")) {
				t.Errorf("containerExists() error %q has no code or output", err)
			}
		})
	}
}

func Test_pgCluster_waitReady(t *testing.T) {
	type args struct {
		isready string
		podman  string
		ready   time.Duration
	}
	hang := "exec sleep 60"
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{
			name: "ready at once",
			args: args{isready: "exit 0", podman: hang, ready: time.Second},
		},
		{
			name: "container stopped",
			args: args{isready: "exit 2", podman: `case $1 in inspect) echo false;;
logs) echo 'the log of the server';; esac`, ready: time.Minute},
			wantErr: "stopped before the server was ready:\nthe log of the server",
		},
		{
			name: "server never ready",
			args: args{isready: "exit 2", podman: `case $1 in inspect) echo true;;
logs) echo 'the log of the server';; esac`, ready: time.Second},
			wantErr: "not ready after 1s:\nthe log of the server",
		},
		{
			name:    "pg_isready and podman hang",
			args:    args{isready: hang, podman: hang, ready: time.Second},
			wantErr: "not ready after 1s",
		},
		{
			name:    "only podman hangs",
			args:    args{isready: "exit 2", podman: hang, ready: time.Second},
			wantErr: "not ready after 1s",
		},
		{
			name: "only pg_isready hangs",
			args: args{isready: hang, podman: `case $1 in inspect) echo true;;
logs) echo 'the log of the server';; esac`, ready: time.Second},
			wantErr: "not ready after 1s:\nthe log of the server",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			fakeProgram(t, dir, "pg_isready", tt.args.isready)
			s := &pgStand{podman: fakeProgram(t, dir, "podman", tt.args.podman), bin: dir,
				user: "u", ready: tt.args.ready}
			c := &pgCluster{stand: s, name: "c", socket: dir}
			begin := time.Now()
			err := c.waitReady()
			limit := tt.args.ready + pgLogsTimeout + 2*pgWaitDelay + 2*time.Second
			if took := time.Since(begin); took > limit {
				t.Errorf("waitReady() took %s, want up to %s", took, limit)
			}
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("waitReady() error = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("waitReady() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func Test_pgCluster_copyCluster(t *testing.T) {
	type args struct {
		ports  []string
		rmFail bool
	}
	const avoid = 41000
	same := fmt.Sprintf("127.0.0.1:%d", avoid)
	tests := []struct {
		name         string
		args         args
		wantErr      string
		wantRuns     int
		wantRemoved  int
		wantRejected int
	}{
		{
			name:         "first copy on the port of the original",
			args:         args{ports: []string{same, "127.0.0.1:41001"}},
			wantRuns:     2,
			wantRemoved:  2,
			wantRejected: 1,
		},
		{
			name:         "no copy on another port",
			args:         args{ports: []string{"127.0.0.1:41001"}},
			wantRuns:     1,
			wantRemoved:  1,
			wantRejected: 0,
		},
		{
			name:         "removal of the rejected copy fails",
			args:         args{ports: []string{same, "127.0.0.1:41001"}, rmFail: true},
			wantErr:      "is not removed",
			wantRuns:     1,
			wantRemoved:  1,
			wantRejected: 0,
		},
		{
			name:         "every attempt on the port of the original",
			args:         args{ports: []string{same}},
			wantErr:      "times in a row",
			wantRuns:     pgCopyAttempts,
			wantRemoved:  pgCopyAttempts,
			wantRejected: pgCopyAttempts,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := t.TempDir()
			var ports []string
			for i := range pgCopyAttempts {
				ports = append(ports, tt.args.ports[min(i, len(tt.args.ports)-1)])
			}
			must(t, os.WriteFile(filepath.Join(dir, "ports"),
				[]byte(strings.Join(ports, "\n")+"\n"), 0o600))
			if tt.args.rmFail {
				must(t, os.WriteFile(filepath.Join(dir, "rmfail"), nil, 0o600))
			}
			fakeProgram(t, bin, "pg_isready", "exit 0")
			fakeProgram(t, bin, "psql", "echo 170002")
			t.Setenv("MEGA_DOUB_IT_FAKEDIR", dir)
			podman := fakeProgram(t, bin, "podman", `dir=${MEGA_DOUB_IT_FAKEDIR:?}
case $1 in
run) echo "$*" >> "$dir/runs"; echo id;;
port) sed -n "$(wc -l < "$dir/runs")p" "$dir/ports";;
rm)
	if [ -e "$dir/rmfail" ] && [ ! -e "$dir/rmfailed" ]; then
		touch "$dir/rmfailed"; echo 'storage is locked' >&2; exit 125
	fi
	echo "$*" >> "$dir/rms";;
esac`)
			s := &pgStand{podman: podman, bin: bin, user: "u", ready: 5 * time.Second}
			c := &pgCluster{stand: s, version: 17, name: "original", port: avoid}
			var copied *pgCluster
			var err error
			// The cleanup of the subtest retries a removal that has failed.
			t.Run("copy", func(t *testing.T) {
				copied, err = c.copyCluster(t, t.TempDir())
			})
			if tt.wantErr == "" {
				if err != nil || copied == nil || copied.port == avoid {
					t.Fatalf("copyCluster() error = %v, want a copy on another port", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("copyCluster() error = %v, want %q", err, tt.wantErr)
			}
			runs := fileLines(t, filepath.Join(dir, "runs"))
			rms := fileLines(t, filepath.Join(dir, "rms"))
			if len(runs) != tt.wantRuns || len(rms) != tt.wantRemoved ||
				len(c.rejected) != tt.wantRejected {
				t.Errorf("runs = %d, removals = %d, rejected = %d, want %d, %d, %d",
					len(runs), len(rms), len(c.rejected), tt.wantRuns, tt.wantRemoved,
					tt.wantRejected)
			}
			for _, name := range c.rejected {
				if !slices.ContainsFunc(rms, func(rm string) bool {
					return strings.HasSuffix(rm, " "+name)
				}) {
					t.Errorf("no removal of the rejected container %s in %v", name, rms)
				}
			}
			if tt.args.rmFail && (len(runs) != 1 || len(rms) != 1) {
				t.Errorf("container of the failed removal: runs = %v, removals = %v", runs,
					rms)
			}
		})
	}
}

// fileLines returns the lines of the file path, none when the file does not exist.
func fileLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	must(t, err)
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

func Test_pgArchiveCommand(t *testing.T) {
	type step struct {
		cpFails bool
		wantErr bool
	}
	type args struct {
		steps    []step
		existing string
	}
	const segment = "000000010000000000000001"
	content := strings.Repeat("wal data ", 1000)
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "whole segment",
			args: args{steps: []step{{}}},
			want: content,
		},
		{
			name: "copy fails in the middle",
			args: args{steps: []step{{cpFails: true, wantErr: true}}},
		},
		{
			name: "retry after a failed copy",
			args: args{steps: []step{{cpFails: true, wantErr: true}, {}}},
			want: content,
		},
		{
			name: "two failed copies, then a copy",
			args: args{steps: []step{{cpFails: true, wantErr: true},
				{cpFails: true, wantErr: true}, {}}},
			want: content,
		},
		{
			name: "existing segment stays",
			args: args{steps: []step{{wantErr: true}}, existing: "old"},
			want: "old",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The command runs in work with relative names, as the paths of the host can
			// have any character, which the command does not quote.
			work, bin := t.TempDir(), t.TempDir()
			must(t, os.Mkdir(filepath.Join(work, "wal"), 0o755))
			must(t, os.Mkdir(filepath.Join(work, "archive"), 0o755))
			source := filepath.Join("wal", segment)
			must(t, os.WriteFile(filepath.Join(work, source), []byte(content), 0o600))
			final := filepath.Join(work, "archive", segment)
			if tt.args.existing != "" {
				must(t, os.WriteFile(final, []byte(tt.args.existing), 0o600))
			}
			// A copy that writes the first half of the file and fails, like ENOSPC.
			fakeProgram(t, bin, "cp", `head -c 4000 "$1" > "$2"; exit 1`)
			expand := strings.NewReplacer("%p", source, "%f", segment)
			for i, step := range tt.args.steps {
				cmd := exec.Command("sh", "-c", expand.Replace(pgArchiveCommand("archive")))
				cmd.Dir = work
				if step.cpFails {
					cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
				}
				if out, err := cmd.CombinedOutput(); (err != nil) != step.wantErr {
					t.Fatalf("step %d: error = %v, wantErr %v: %s", i, err, step.wantErr,
						out)
				}
			}
			data, err := os.ReadFile(final)
			if tt.want == "" {
				if err == nil {
					t.Errorf("archive has the segment %q after a failed copy", data)
				}
				return
			}
			must(t, err)
			if string(data) != tt.want {
				t.Errorf("segment in the archive has %d bytes, want %d", len(data),
					len(tt.want))
			}
		})
	}
}

// fakePodmanCalls puts a fake podman that records its calls in front of PATH and
// returns the file with them; the path reaches the program in the environment, since a
// path can have any character.
func fakePodmanCalls(t *testing.T) (podman, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	t.Setenv("MEGA_DOUB_IT_CALLS", calls)
	podman = fakeProgram(t, dir, "podman", `echo "$*" >> "${MEGA_DOUB_IT_CALLS:?}"`)
	return podman, calls
}

func Test_openPgStand(t *testing.T) {
	type args struct {
		key   string
		value string
		// pgDump is the body of pg_dump in a directory of fake client programs, which
		// MEGA_DOUB_IT_PG_BIN gets, or its value when the key is another one; "" for
		// no directory.
		pgDump string
	}
	const version = "echo 'pg_dump (PostgreSQL) 18.0'"
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{
			name:    "short name, Docker Hub",
			args:    args{key: "MEGA_DOUB_IT_PG_IMAGE", value: "s3cr3t"},
			wantErr: "has no registry",
		},
		{
			name:    "user and name without a registry",
			args:    args{key: "MEGA_DOUB_IT_PG_IMAGE", value: "team/s3cr3t"},
			wantErr: "has no registry",
		},
		{
			name:    "empty registry",
			args:    args{key: "MEGA_DOUB_IT_PG_IMAGE", value: "/s3cr3t"},
			wantErr: "has no registry",
		},
		{
			name:    "image with a secret",
			args:    args{key: "MEGA_DOUB_IT_PG_IMAGE", value: "s3cr3t/img x"},
			wantErr: "MEGA_DOUB_IT_PG_IMAGE: the image has no registry",
		},
		{
			name:    "version is not a number",
			args:    args{key: "MEGA_DOUB_IT_PG_VERSIONS", value: "17 s3cr3t"},
			wantErr: "MEGA_DOUB_IT_PG_VERSIONS: a version is not a number",
		},
		{
			name:    "version is too old",
			args:    args{key: "MEGA_DOUB_IT_PG_VERSIONS", value: "13 17"},
			wantErr: "MEGA_DOUB_IT_PG_VERSIONS: a version is older than",
		},
		{
			name:    "version is repeated",
			args:    args{key: "MEGA_DOUB_IT_PG_VERSIONS", value: "17 18 17"},
			wantErr: "MEGA_DOUB_IT_PG_VERSIONS: a version is repeated",
		},
		{
			name:    "no versions",
			args:    args{key: "MEGA_DOUB_IT_PG_VERSIONS", value: " \t"},
			wantErr: "MEGA_DOUB_IT_PG_VERSIONS: no versions",
		},
		{
			name:    "client fails",
			args:    args{key: "MEGA_DOUB_IT_PG_BIN", pgDump: "exit 1"},
			wantErr: "MEGA_DOUB_IT_PG_BIN: pg_dump --version",
		},
		{
			name:    "run with a space",
			args:    args{key: "MEGA_DOUB_IT_PG_RUN", value: "s3cr3t val", pgDump: version},
			wantErr: "MEGA_DOUB_IT_PG_RUN: want up to",
		},
		{
			name: "run is too long",
			args: args{key: "MEGA_DOUB_IT_PG_RUN", value: strings.Repeat("s", pgRunMax+1),
				pgDump: version},
			wantErr: "MEGA_DOUB_IT_PG_RUN: want up to",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podman, calls := fakePodmanCalls(t)
			t.Setenv("PATH", filepath.Dir(podman))
			for _, key := range []string{"MEGA_DOUB_IT_PG_IMAGE",
				"MEGA_DOUB_IT_PG_VERSIONS", "MEGA_DOUB_IT_PG_BIN", "MEGA_DOUB_IT_PG_RUN"} {
				t.Setenv(key, "")
			}
			value := tt.args.value
			if tt.args.pgDump != "" {
				bin := t.TempDir()
				for _, name := range pgPrograms {
					fakeProgram(t, bin, name, "exit 0")
				}
				fakeProgram(t, bin, "pg_dump", tt.args.pgDump)
				t.Setenv("MEGA_DOUB_IT_PG_BIN", bin)
				if tt.args.key == "MEGA_DOUB_IT_PG_BIN" {
					value = bin
				}
			}
			t.Setenv(tt.args.key, value)
			_, err := openPgStand(t)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("openPgStand() error = %v, want %q", err, tt.wantErr)
			}
			for _, part := range append(strings.Fields(value), value) {
				if len(part) > 2 && strings.Contains(err.Error(), part) {
					t.Errorf("the error has %q of the value of %s", part, tt.args.key)
				}
			}
			if got := fileLines(t, calls); len(got) != 0 {
				t.Errorf("podman was called: %v", got)
			}
		})
	}
}

func Test_pgStand_startCluster(t *testing.T) {
	type args struct {
		user    string
		uid     int
		version int
	}
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{
			name:    "reserved prefix",
			args:    args{user: "pg_monitor", uid: 1000, version: 17},
			wantErr: "reserved by PostgreSQL",
		},
		{
			name:    "reserved prefix only",
			args:    args{user: "pg_", uid: 1000, version: 17},
			wantErr: "reserved by PostgreSQL",
		},
		{
			name:    "user with ID 0",
			args:    args{user: "coder", uid: 0, version: 17},
			wantErr: "does not run as root",
		},
		{
			name:    "root",
			args:    args{user: "root", uid: 0, version: 17},
			wantErr: "does not run as root",
		},
		{
			name:    "server newer than the client",
			args:    args{user: "coder", uid: 1000, version: 19},
			wantErr: "is newer than the client",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podman, calls := fakePodmanCalls(t)
			s := &pgStand{podman: podman, bin: t.TempDir(), user: tt.args.user,
				uid: tt.args.uid, gid: 1000, client: 18, ready: time.Second}
			_, err := s.startCluster(t, tt.args.version, false)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("startCluster() error = %v, want %q", err, tt.wantErr)
			}
			for _, call := range fileLines(t, calls) {
				if strings.HasPrefix(call, "run ") {
					t.Errorf("podman run was called: %s", call)
				}
			}
		})
	}
}

// pgRefuseEnv makes Test_newPgStand and Test_pgStand_start the child of the test of
// the same name: the child calls the wrapper, which ends the test binary when it
// refuses, and the test that started it looks at the exit, the output and the calls of
// podman. The test of the refusal inside the test binary would stop with the wrapper.
const pgRefuseEnv = "MEGA_DOUB_IT_REFUSE"

// runRefusal runs this test binary with only the test name, as a child with pgRefuseEnv
// and env more variables, and returns its output, its error and the calls that its
// fake podman recorded. The variables of the stand that env does not set are empty.
func runRefusal(t *testing.T, name string, env []string, calls string) (string,
	[]string, error) {
	t.Helper()
	exe, err := os.Executable()
	must(t, err)
	cmd := exec.Command(exe, "-test.run", "^"+name+"$")
	cmd.Env = append(os.Environ(), "MEGA_DOUB_IT_PG_VERSIONS=", "MEGA_DOUB_IT_PG_BIN=",
		"MEGA_DOUB_IT_PG_RUN=", "MEGA_DOUB_IT_PG_IMAGE=", pgRefuseEnv+"=1")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), fileLines(t, calls), err
}

// requireRefusal fails the test unless the child ended with an error, printed want but
// not secret, and did not call podman run.
func requireRefusal(t *testing.T, out string, calls []string, err error, want,
	secret string) {
	t.Helper()
	if secret != "" && strings.Contains(out, secret) {
		t.Errorf("the output of the child has %q:\n%s", secret, out)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() == 0 {
		t.Errorf("the child ended with %v, want a failure", err)
	}
	if !strings.Contains(out, want) {
		t.Errorf("the output of the child has no %q:\n%s", want, out)
	}
	for _, call := range calls {
		if strings.HasPrefix(call, "run ") {
			t.Errorf("podman run was called: %s", call)
		}
	}
}

func Test_newPgStand(t *testing.T) {
	if os.Getenv(pgRefuseEnv) != "" {
		newPgStand(t)
		return
	}
	type args struct {
		image string
		bin   string
	}
	tests := []struct {
		name    string
		args    args
		wantErr string
		secret  string
	}{
		{
			name:    "short name, Docker Hub",
			args:    args{image: "postgres"},
			wantErr: "has no registry",
		},
		{
			name:    "user and name without a registry",
			args:    args{image: "library/postgres"},
			wantErr: "has no registry",
		},
		{
			name:    "empty registry",
			args:    args{image: "/postgres"},
			wantErr: "has no registry",
		},
		{
			name:    "directory of the client without its programs",
			args:    args{bin: "/s3cr3t-bin/dir"},
			wantErr: "MEGA_DOUB_IT_PG_BIN",
			secret:  "s3cr3t-bin",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podman, calls := fakePodmanCalls(t)
			out, got, err := runRefusal(t, "Test_newPgStand", []string{
				"PATH=" + filepath.Dir(podman), "MEGA_DOUB_IT_PG_IMAGE=" + tt.args.image,
				"MEGA_DOUB_IT_PG_BIN=" + tt.args.bin, "GITHUB_ACTIONS=true",
			}, calls)
			requireRefusal(t, out, got, err, tt.wantErr, tt.secret)
		})
	}
}

func Test_pgStand_start(t *testing.T) {
	if os.Getenv(pgRefuseEnv) != "" {
		uid, err := strconv.Atoi(os.Getenv(pgRefuseEnv + "_UID"))
		must(t, err)
		version, err := strconv.Atoi(os.Getenv(pgRefuseEnv + "_VERSION"))
		must(t, err)
		s := &pgStand{podman: os.Getenv(pgRefuseEnv + "_PODMAN"), bin: t.TempDir(),
			user: os.Getenv(pgRefuseEnv + "_USER"), uid: uid, gid: 1000, client: 18,
			ready: time.Second}
		s.start(t, version, false)
		return
	}
	type args struct {
		user    string
		uid     int
		version int
	}
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{
			name:    "reserved prefix",
			args:    args{user: "pg_monitor", uid: 1000, version: 17},
			wantErr: "reserved by PostgreSQL",
		},
		{
			name:    "user with ID 0",
			args:    args{user: "coder", uid: 0, version: 17},
			wantErr: "does not run as root",
		},
		{
			name:    "server newer than the client",
			args:    args{user: "coder", uid: 1000, version: 19},
			wantErr: "is newer than the client",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podman, calls := fakePodmanCalls(t)
			out, got, err := runRefusal(t, "Test_pgStand_start", []string{
				pgRefuseEnv + "_PODMAN=" + podman, pgRefuseEnv + "_USER=" + tt.args.user,
				pgRefuseEnv + "_UID=" + strconv.Itoa(tt.args.uid),
				pgRefuseEnv + "_VERSION=" + strconv.Itoa(tt.args.version),
			}, calls)
			requireRefusal(t, out, got, err, tt.wantErr, "")
		})
	}
}
