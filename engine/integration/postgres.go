//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore basebackup conninfo dbname doub dumpall gexec hba isready keepid pgdata
// cspell:ignore pgdg pgpassword pgport pgsql psql runroot scram schemaname sslmode
// cspell:ignore gcr tablename userns verifybackup wal walfile hostaddr libpq passwd
// cspell:ignore PGHOSTADDR PGDATABASE PSQLRC
// cspell:ignore subtests

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// pgVersionsDefault are the major versions of the servers without
	// MEGA_DOUB_IT_PG_VERSIONS.
	pgVersionsDefault = "15 16 17 18"
	// pgImageDefault is the image of the servers without MEGA_DOUB_IT_PG_IMAGE, which
	// gets the major version as its tag.
	pgImageDefault = "mirror.gcr.io/library/postgres"
	// pgMinVersion is the oldest server that mega-doub supports.
	pgMinVersion = 15
	// pgPort is the port of the server in its container and of the socket.
	pgPort = "5432"
	// pgInitPort is the port of the temporary server of the entrypoint of the image while
	// it initializes a new cluster, so that the server is not ready on pgPort before
	// the initialization ends.
	pgInitPort = "5433"
	// pgLabel marks every container of the stand.
	pgLabel = "mega-doub-it"
	// pgRole is the role with a password and REPLICATION of a new cluster, unless the
	// user of the OS, the superuser of the cluster, has this name: pgRoleSuffix then
	// makes another name.
	pgRole = "mega_doub"
	// pgRoleSuffix is appended to pgRole when the user of the OS is named pgRole.
	pgRoleSuffix = "_replication"
	// pgCopyAttempts is how many times startCopy starts a container again, when the
	// container publishes the port of the original cluster.
	pgCopyAttempts = 5
	// pgReadyTimeout is how long a server has to become ready after podman run returns.
	pgReadyTimeout = 120 * time.Second
	// pgCallTimeout is how long one call of a program that probes a server or a
	// container, or prints a version, may take.
	pgCallTimeout = 10 * time.Second
	// pgCommandTimeout is how long one script of psql may take.
	pgCommandTimeout = 5 * time.Minute
	// pgRemoveTimeout is how long podman rm of a container may take.
	pgRemoveTimeout = 2 * time.Minute
	// pgLogsTimeout is how long podman logs of a container may take.
	pgLogsTimeout = 5 * time.Second
	// pgWaitDelay is how long a killed program may keep the test waiting: descendants
	// of a hung program can hold its pipes open.
	pgWaitDelay = 2 * time.Second
	// pgSocketMax is the longest path of a socket file that the tests of mega-doub
	// allow, below the 107 bytes of sun_path of Linux without its terminating zero.
	pgSocketMax = 103
	// pgLogLines is how many last lines of the log of a container a failure prints.
	pgLogLines = 40
	// pgLabelPID and pgLabelStart label every container with the process ID of the
	// test binary and its start time in clock ticks after the boot, field 22 of
	// /proc/<pid>/stat: a container whose process is gone, or has another start time,
	// belongs to a killed test.
	pgLabelPID   = pgLabel + ".pid"
	pgLabelStart = pgLabel + ".start"
	// pgLabelRun labels every container with MEGA_DOUB_IT_PG_RUN when it is set, so
	// that the caller knows the label of its containers before the test starts.
	pgLabelRun = pgLabel + ".run"
	// pgRunMax is the longest MEGA_DOUB_IT_PG_RUN.
	pgRunMax = 63
	// pgSecretMask replaces a password in a message of the test.
	pgSecretMask = "***"
)

// pgLocalRegistry is the name of a registry on the host, which has no '.' or ':'.
const pgLocalRegistry = "localhost" // DevSkim: ignore DS162092

// pgPrograms are the client programs that the tests of PostgreSQL run.
var pgPrograms = []string{"pg_dump", "pg_dumpall", "pg_basebackup", "pg_restore",
	"pg_verifybackup", "psql", "pg_isready"}

// The paths of the mounts in a container.
const (
	pgDataMount    = "/pgdata"
	pgSocketMount  = "/var/run/postgresql"
	pgConfMount    = "/etc/mega-doub-it"
	pgArchiveMount = "/archive"
	pgPasswdMount  = "/etc/passwd"
)

// pgHBA is the pg_hba.conf of a cluster: peer over the socket, scram-sha-256 over TCP
// from any address that reaches the published port.
const pgHBA = `local all all peer
local replication all peer
host all all all scram-sha-256
host replication all all scram-sha-256
`

// pgStand runs clusters of PostgreSQL in containers of rootless podman for the client
// programs of the host.
type pgStand struct {
	podman    string        // the program podman
	bin       string        // directory of the client programs
	client    int           // major version of the client
	image     string        // image without the tag
	versions  []int         // major versions of the servers
	user      string        // the user of the OS, the superuser of every cluster
	uid       int           // the ID of the user of the OS
	gid       int           // the group ID of the user of the OS
	role      string        // the role with REPLICATION of every cluster, not user
	pid       int           // process ID of the test binary
	startTime uint64        // start time of the test binary in clock ticks after the boot
	run       string        // MEGA_DOUB_IT_PG_RUN, "" without it
	ready     time.Duration // how long a server has to become ready
	timings   *pgTimings    // times of the new clusters for the summary, or nil
}

// pgCluster is a server of PostgreSQL in a container: its data directory, socket
// directory and archive of WAL are directories of the test on the host.
type pgCluster struct {
	stand        *pgStand
	version      int
	name         string // name of the container
	data         string // data directory on the host
	socket       string // directory of the socket on the host
	archive      string // archive of WAL on the host, "" without archiving
	port         int    // port of the host that the container publishes on loopback
	publish      int    // port of the host to publish, 0 for any free port
	password     string // password of the superuser
	rolePassword string // password of the role of the stand
	removed      bool   // podman has confirmed the removal of the container
	logged       bool   // the end of the log was printed
	rejected     []string
	// pickPort, when set, chooses the port that attempt of startCopy publishes, where
	// avoid is the port of c; 0 means any free port. A test makes a copy meet the port
	// of the original cluster with it.
	pickPort func(attempt, avoid int) int
}

// newPgStand returns the stand of the test: podman from PATH, the client programs of
// MEGA_DOUB_IT_PG_BIN or of the newest /usr/lib/postgresql/<N>/bin with pg_dump, the
// image of MEGA_DOUB_IT_PG_IMAGE and the versions of MEGA_DOUB_IT_PG_VERSIONS. Without
// podman or any of pgPrograms the test is skipped, and fails in GitHub Actions. Any
// other failure fails the test.
func newPgStand(t *testing.T) *pgStand {
	t.Helper()
	s, err := openPgStand(t)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// openPgStand is newPgStand that returns its failure, which comes before any call of
// podman other than the search for it.
func openPgStand(t *testing.T) (*pgStand, error) {
	t.Helper()
	s := &pgStand{
		podman: requireProgram(t, "podman"),
		image:  pgImageDefault,
		ready:  pgReadyTimeout,
	}
	if image := os.Getenv("MEGA_DOUB_IT_PG_IMAGE"); image != "" {
		if err := checkPgImage(image); err != nil {
			return nil, fmt.Errorf("MEGA_DOUB_IT_PG_IMAGE: %w", err)
		}
		s.image = image
	}
	versions := os.Getenv("MEGA_DOUB_IT_PG_VERSIONS")
	if versions == "" {
		versions = pgVersionsDefault
	}
	var err error
	if s.versions, err = parsePgVersions(versions); err != nil {
		return nil, fmt.Errorf("MEGA_DOUB_IT_PG_VERSIONS: %w", err)
	}
	binEnv := os.Getenv("MEGA_DOUB_IT_PG_BIN")
	s.bin = binEnv
	if s.bin == "" {
		if s.bin, err = newestPgBin("/usr/lib/postgresql"); err != nil {
			missing(t, fmt.Sprintf("PostgreSQL client: %v, set MEGA_DOUB_IT_PG_BIN", err))
		}
	}
	// A relative directory would make exec.LookPath search PATH for a bare name.
	if s.bin, err = filepath.Abs(s.bin); err != nil {
		return nil, fmt.Errorf("MEGA_DOUB_IT_PG_BIN: %w", err)
	}
	for _, name := range pgPrograms {
		if _, err := exec.LookPath(s.program(name)); err != nil {
			missing(t, fmt.Sprintf("PostgreSQL client: no executable %s in "+
				"MEGA_DOUB_IT_PG_BIN or in the newest /usr/lib/postgresql/<N>/bin", name))
		}
	}
	if s.client, err = s.clientVersion(); err != nil {
		// The error of the program can have the directory, which can be a secret.
		return nil, fmt.Errorf("MEGA_DOUB_IT_PG_BIN: %s",
			pgRedact(err.Error(), s.bin, binEnv))
	}
	current, err := user.Current()
	must(t, err)
	s.user, s.uid, s.gid = current.Username, os.Getuid(), os.Getgid()
	s.role = pgRoleFor(s.user)
	data, err := os.ReadFile("/proc/self/stat")
	must(t, err)
	self, err := parseStat(string(data))
	must(t, err)
	s.pid, s.startTime = self.pid, self.start
	s.run = os.Getenv("MEGA_DOUB_IT_PG_RUN")
	if !validPgRun(s.run) {
		return nil, fmt.Errorf(
			"MEGA_DOUB_IT_PG_RUN: want up to %d letters, digits, '.', '_' or '-'", pgRunMax)
	}
	return s, nil
}

// program returns the path of the client program name.
func (s *pgStand) program(name string) string {
	return filepath.Join(s.bin, name)
}

// clientCmd returns the command of the client program name that the context ends. The
// environment of the command has no variable of libpq, so that the program connects
// only where its arguments say; a caller adds the variables that it needs.
func (s *pgStand) clientCmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, s.program(name), args...)
	cmd.Env = pgClientEnv(os.Environ())
	cmd.WaitDelay = pgWaitDelay
	return cmd
}

// podmanCmd returns the command of podman that the context ends.
func (s *pgStand) podmanCmd(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, s.podman, args...)
	cmd.WaitDelay = pgWaitDelay
	return cmd
}

// clientVersion returns the major version of the client from pg_dump --version.
func (s *pgStand) clientVersion() (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), pgCallTimeout)
	defer cancel()
	out, err := pgOutput("pg_dump --version", s.clientCmd(ctx, "pg_dump", "--version"))
	if err != nil {
		return 0, err
	}
	return parsePgVersion(out)
}

// containerExists reports whether podman knows the container name. Only exit code 1 of
// podman container exists means that it does not: another failure, such as 125 of a
// broken storage, is an error.
func (s *pgStand) containerExists(name string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), pgCallTimeout)
	defer cancel()
	cmd := s.podmanCmd(ctx, "container", "exists", name)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("podman container exists %s: %w: %s", name, err,
		bytes.TrimSpace(out))
}

// start runs a new cluster of the major version with WAL level replica, the
// superuser of the name of the user of the OS and the role of the stand, both with new
// passwords; archive turns on the archiving of WAL into a directory of the test. The
// container goes away when the test ends.
func (s *pgStand) start(t *testing.T, version int, archive bool) *pgCluster {
	t.Helper()
	c, err := s.startCluster(t, version, archive)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// startCluster is start that returns its failure. A user of the OS that cannot be the
// superuser and a server newer than the client fail before podman run.
func (s *pgStand) startCluster(t *testing.T, version int, archive bool) (*pgCluster,
	error) {
	t.Helper()
	if err := validPgUser(s.user, s.uid); err != nil {
		return nil, fmt.Errorf("user of the OS %q: %w", s.user, err)
	}
	if version > s.client {
		return nil, fmt.Errorf("PostgreSQL server %d is newer than the client %d of %s",
			version, s.client, s.bin)
	}
	c := &pgCluster{
		stand:        s,
		version:      version,
		data:         t.TempDir(),
		password:     rand.Text(),
		rolePassword: rand.Text(),
	}
	if archive {
		c.archive = t.TempDir()
	}
	if _, err := c.run(t, true, 0); err != nil {
		return nil, err
	}
	if err := c.createRole(s.role, c.rolePassword); err != nil {
		return nil, fmt.Errorf("%s: %w", c.name, err)
	}
	return c, nil
}

// startCopy runs a cluster of the version and the passwords of c from the data
// directory data, a copy of a stopped cluster or a restored backup, without archiving.
// The port of the host of the copy differs from the port of c: the port of a stopped
// cluster is free, so podman can publish it again, and a container on it is removed and
// started anew up to pgCopyAttempts times. The container goes away when the test ends.
func (c *pgCluster) startCopy(t *testing.T, data string) *pgCluster {
	t.Helper()
	copied, err := c.copyCluster(t, data)
	if err != nil {
		t.Fatal(err)
	}
	return copied
}

// copyCluster is startCopy that returns its failure. A container that publishes the
// port of c is removed; when its removal is not confirmed, no container starts on the
// same data directory and the failure is returned. The names of the removed containers
// are in c.rejected.
func (c *pgCluster) copyCluster(t *testing.T, data string) (*pgCluster, error) {
	t.Helper()
	for attempt := range pgCopyAttempts {
		copied := &pgCluster{
			stand:        c.stand,
			version:      c.version,
			data:         data,
			password:     c.password,
			rolePassword: c.rolePassword,
		}
		if c.pickPort != nil {
			copied.publish = c.pickPort(attempt, c.port)
		}
		ok, err := copied.run(t, false, c.port)
		if err != nil {
			return nil, err
		}
		if ok {
			return copied, nil
		}
		c.rejected = append(c.rejected, copied.name)
	}
	return nil, fmt.Errorf("copy of %s: podman published its port %d %d times in a row",
		c.name, c.port, pgCopyAttempts)
}

// run starts the container of c, initialized as a new cluster when fresh, waits until
// the server is ready on its socket and checks its version. A container that publishes
// the port avoid is removed before it is waited for, and run reports false; avoid 0
// accepts every port. A failure of podman, of the removal of that container or of the
// server is returned.
func (c *pgCluster) run(t *testing.T, fresh bool, avoid int) (bool, error) {
	t.Helper()
	s := c.stand
	conf := t.TempDir()
	must(t, os.WriteFile(filepath.Join(conf, "pg_hba.conf"), []byte(pgHBA), 0o600))
	// The superuser of the cluster has the name of the user of the OS: peer takes the
	// name of the user of the socket from passwd of the container, so passwd of the
	// image, with its own names of the same IDs, is replaced.
	must(t, os.WriteFile(filepath.Join(conf, "passwd"),
		[]byte(pgPasswd(s.user, s.uid, s.gid)), 0o600))
	c.socket = pgSocketDir(t)
	c.name = fmt.Sprintf("mega-doub-it-pg%d-%s", c.version,
		strings.ToLower(rand.Text()[:10]))
	// Straight to the output of the test binary: go test keeps t.Logf of a test until
	// the test ends without -v, and loses it when the binary is killed.
	fmt.Fprintf(os.Stderr, "%s: starting PostgreSQL %d for test process %d\n", c.name,
		c.version, s.pid)
	// Registered after the directories, so the container goes before them. A removal
	// that failed before is tried again here.
	t.Cleanup(func() { c.remove(t) })
	published := loopback + "::" + pgPort
	if c.publish != 0 {
		published = loopback + ":" + strconv.Itoa(c.publish) + ":" + pgPort
	}
	args := []string{
		"run", "-d", "--name", c.name, "--label", pgLabel,
		"--label", fmt.Sprintf("%s=%d", pgLabelPID, s.pid),
		"--label", fmt.Sprintf("%s=%d", pgLabelStart, s.startTime),
		// containers.conf can make host the default network, where -p does nothing.
		"--network=bridge", "-p", published,
		"--userns=keep-id", "--user", fmt.Sprintf("%d:%d", s.uid, s.gid),
		// The directories belong to the test: with SELinux enforcing the container
		// would not write to their labels, and relabeling them is not wanted.
		"--security-opt", "label=disable",
		"-v", c.data + ":" + pgDataMount, "-v", c.socket + ":" + pgSocketMount,
		"-v", conf + ":" + pgConfMount + ":ro",
		"-v", filepath.Join(conf, "passwd") + ":" + pgPasswdMount + ":ro",
		"-e", "PGDATA=" + pgDataMount, "-e", "PGPORT=" + pgInitPort,
		"-e", "POSTGRES_USER=" + s.user,
	}
	if c.archive != "" {
		args = append(args, "-v", c.archive+":"+pgArchiveMount)
	}
	if s.run != "" {
		args = append(args, "--label", pgLabelRun+"="+s.run)
	}
	cmd := s.podmanCmd(context.Background())
	if fresh {
		// The value comes from the environment of podman and stays out of its argv.
		args = append(args, "-e", "POSTGRES_PASSWORD")
		cmd.Env = append(os.Environ(), "POSTGRES_PASSWORD="+c.password)
	}
	args = append(args, fmt.Sprintf("%s:%d", s.image, c.version),
		"-c", "hba_file="+pgConfMount+"/pg_hba.conf", "-c", "port="+pgPort,
		"-c", "wal_level=replica")
	if c.archive != "" {
		args = append(args, "-c", "archive_mode=on", "-c",
			"archive_command="+pgArchiveCommand(pgArchiveMount))
	}
	cmd.Args = append(cmd.Args, args...)
	begin := time.Now()
	if _, err := pgOutput("podman run "+c.name, cmd); err != nil {
		return false, err
	}
	started := time.Since(begin)
	ctx, cancel := context.WithTimeout(context.Background(), pgCallTimeout)
	defer cancel()
	ports, err := pgOutput("podman port "+c.name,
		s.podmanCmd(ctx, "port", c.name, pgPort+"/tcp"))
	if err != nil {
		return false, err
	}
	if c.port, err = parsePodmanPort(ports); err != nil {
		return false, fmt.Errorf("podman port %s: %w", c.name, err)
	}
	if c.port == avoid {
		if err := c.discard(); err != nil {
			return false, fmt.Errorf("%s publishes the port %d of the original cluster "+
				"and is not removed, so no other container starts on its data "+
				"directory: %w", c.name, avoid, err)
		}
		return false, nil
	}
	if err := c.waitReady(); err != nil {
		return false, err
	}
	ready := time.Since(begin) - started
	t.Logf("%s: podman run %s, ready %s later", c.name, started.Round(time.Millisecond),
		ready.Round(time.Millisecond))
	if fresh && s.timings != nil {
		s.timings.note(c.version, pgTiming{run: started, ready: ready})
	}
	version := c.sql(t, "postgres", "SHOW server_version_num;\n")
	number, err := strconv.Atoi(version)
	if err != nil || number/10000 != c.version {
		return false, fmt.Errorf("%s: server_version_num %q is not of PostgreSQL %d",
			c.name, version, c.version)
	}
	return true, nil
}

// pgSocketDir returns a new directory of the socket under the temporary directory of
// the OS, removed when the test ends. A path of the socket file over pgSocketMax bytes
// fails the test: the server could not bind it.
func pgSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pg")
	must(t, err)
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	if path := filepath.Join(dir, ".s.PGSQL."+pgPort); len(path) > pgSocketMax {
		t.Fatalf("socket path %s is %d bytes, longer than %d: set a shorter TMPDIR", path,
			len(path), pgSocketMax)
	}
	return dir
}

// waitReady waits up to the time of the stand until pg_isready accepts connections on
// the socket of c. A container that has stopped running, or a server that is not ready
// in time, is an error with the log of the container. Every call of a program ends with
// the time, so a program that hangs delays the end by pgCallTimeout at most.
func (c *pgCluster) waitReady() error {
	s := c.stand
	ctx, cancel := context.WithTimeout(context.Background(), s.ready)
	defer cancel()
	var lastErr error
	for ctx.Err() == nil {
		probe, stop := context.WithTimeout(ctx, pgCallTimeout)
		_, err := pgOutput("pg_isready", s.clientCmd(probe, "pg_isready", "-q", "-h",
			c.socket, "-p", pgPort, "-d", "postgres", "-U", s.user, "-t", "2"))
		stop()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			break
		}
		probe, stop = context.WithTimeout(ctx, pgCallTimeout)
		state, err := pgOutput("podman inspect "+c.name, s.podmanCmd(probe, "inspect",
			"--format", "{{.State.Running}}", c.name))
		stop()
		if err != nil {
			lastErr = err
		} else if state != "true" {
			return fmt.Errorf("container %s stopped before the server was ready:\n%s",
				c.name, c.logs())
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
	if lastErr != nil {
		return fmt.Errorf("server of %s is not ready after %s (%v):\n%s", c.name,
			s.ready, lastErr, c.logs())
	}
	return fmt.Errorf("server of %s is not ready after %s:\n%s", c.name, s.ready,
		c.logs())
}

// logs returns the last pgLogLines lines of the log of the container of c without the
// passwords of its roles. A hung podman cannot hold the test for more than pgLogsTimeout.
func (c *pgCluster) logs() string {
	ctx, cancel := context.WithTimeout(context.Background(), pgLogsTimeout)
	defer cancel()
	var out bytes.Buffer
	cmd := c.stand.podmanCmd(ctx, "logs", c.name)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return c.redact(fmt.Sprintf("podman logs %s: %v: %s", c.name, err, out.String()))
	}
	return c.redact(lastLines(out.String(), pgLogLines))
}

// redact returns s without the passwords of c.
func (c *pgCluster) redact(s string) string {
	return pgRedact(s, c.password, c.rolePassword)
}

// stop stops the container of c with a clean shutdown of the server; its data
// directory can then be copied.
func (c *pgCluster) stop(t *testing.T) {
	t.Helper()
	output(t, exec.Command(c.stand.podman, "stop", c.name))
}

// copyData returns a copy of the data directory of the stopped c in a new directory of
// the test.
func (c *pgCluster) copyData(t *testing.T) string {
	t.Helper()
	data := filepath.Join(t.TempDir(), "data")
	output(t, exec.Command("cp", "-a", c.data, data))
	return data
}

// discard removes the container of c with its anonymous volumes. Only a podman that
// reports success counts as the removal: a failure leaves removed false, so that the
// caller does not start another container on the same data directory and remove tries
// again.
func (c *pgCluster) discard() error {
	ctx, cancel := context.WithTimeout(context.Background(), pgRemoveTimeout)
	defer cancel()
	_, err := pgOutput("podman rm "+c.name, c.stand.podmanCmd(ctx, "rm", "-f", "-v",
		"-t", "0", "--ignore", c.name))
	if err != nil {
		return err
	}
	c.removed = true
	return nil
}

// remove removes the container of c with discard, unless an earlier call has removed it,
// and prints the end of its log first, once, when the test has failed. A failed removal
// fails the test, and the next call, such as the Cleanup of the test, tries it again.
// Other containers of pgLabel belong to other tests and stay.
func (c *pgCluster) remove(t *testing.T) {
	t.Helper()
	if c.removed {
		return
	}
	if t.Failed() && !c.logged {
		c.logged = true
		t.Logf("end of the log of %s:\n%s", c.name, c.logs())
	}
	if err := c.discard(); err != nil {
		t.Errorf("%v", err)
	}
}

// psql runs the script as the user over the socket in the database db with psql of the
// client, stops at the first error and returns the rows of the output unaligned,
// without headers; flags are more options of psql. The database comes in PGDATABASE,
// which libpq does not take for a connection string, unlike the argument -d.
func (c *pgCluster) psql(db, user, script string, flags ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), pgCommandTimeout)
	defer cancel()
	args := append([]string{"-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-h",
		c.socket, "-p", pgPort, "-U", user}, flags...)
	cmd := c.stand.clientCmd(ctx, "psql", append(args, "-f", "-")...)
	cmd.Env = append(cmd.Env, "PGDATABASE="+db)
	cmd.Stdin = strings.NewReader(script)
	out, err := pgOutput(fmt.Sprintf("psql -U %s on %q", user, db), cmd)
	if err != nil {
		return "", errors.New(c.redact(err.Error()))
	}
	return out, nil
}

// sql runs the script as the superuser over the socket, see psql, and stops the test at
// a failure.
func (c *pgCluster) sql(t *testing.T, db, script string) string {
	t.Helper()
	out, err := c.psql(db, c.stand.user, script)
	must(t, err)
	return out
}

// pgNoLogSettings are the statements that make the session of createRole log no
// statement of its own, whatever log_statement, log_min_duration_statement and the
// sampling of statements and transactions are set to for the server, the database or
// the role: the superuser overrides them for its session. A statement of an error is
// not logged either.
const pgNoLogSettings = `\set VERBOSITY terse
SET log_statement = 'none';
SET log_min_duration_statement = -1;
SET log_min_duration_sample = -1;
SET log_transaction_sample_rate = 0;
SET log_min_error_statement = panic;
`

// createRole creates the role name with LOGIN, REPLICATION and the password. The
// password is neither in the log of the server, whether the statement succeeds or
// fails, nor in the message of a failure: the session first turns the logging of
// statements off, see pgNoLogSettings, and psql does not print the line of the error.
func (c *pgCluster) createRole(name, password string) error {
	_, err := c.psql("postgres", c.stand.user, pgNoLogSettings+fmt.Sprintf(
		"CREATE ROLE %s LOGIN REPLICATION PASSWORD '%s';\n", pgIdent(name), password))
	if err != nil {
		return fmt.Errorf("create role %s: %w", name, err)
	}
	return nil
}

// tcp runs the script with psql of the client as the role of the stand with the password
// over TCP of the published port, with the keywords of the connection string such as
// "dbname=postgres" or "replication=true". It returns stdout like sql, or the error
// with stderr of psql.
func (c *pgCluster) tcp(password, script string, keywords ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), pgCommandTimeout)
	defer cancel()
	conninfo := strings.Join(append([]string{"host=" + loopback,
		"port=" + strconv.Itoa(c.port), "user=" + c.stand.role, "sslmode=disable"},
		keywords...), " ")
	cmd := c.stand.clientCmd(ctx, "psql", "-X", "-q", "-A", "-t", "-v",
		"ON_ERROR_STOP=1", "-d", conninfo, "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	cmd.Env = append(cmd.Env, "PGPASSWORD="+password)
	out, err := pgOutput("psql "+conninfo, cmd)
	if err != nil {
		return "", errors.New(c.redact(err.Error()))
	}
	return out, nil
}

// createDatabase creates the database name with the tables t1…t<tables> of rows rows
// each.
func (c *pgCluster) createDatabase(t *testing.T, name string, tables, rows int) {
	t.Helper()
	c.sql(t, "postgres", "CREATE DATABASE "+pgIdent(name)+";\n")
	var script strings.Builder
	for i := 1; i <= tables; i++ {
		fmt.Fprintf(&script,
			"CREATE TABLE t%d (id bigint PRIMARY KEY, payload text NOT NULL);\n", i)
		fmt.Fprintf(&script,
			"INSERT INTO t%d SELECT g, repeat(g::text, 3) FROM generate_series(1, %d) AS g;\n",
			i, rows)
	}
	c.sql(t, name, script.String())
}

// rowCounts returns the number of rows of every table of the database db outside the
// system schemas by <schema>.<table>, each name quoted as an identifier of SQL only
// when it needs it: public.t1, but "a.b".c and a."b.c" for the tables with a dot.
func (c *pgCluster) rowCounts(t *testing.T, db string) map[string]int64 {
	t.Helper()
	out, err := c.psql(db, c.stand.user, `SELECT format('SELECT %L, count(*) FROM %I.%I',
	format('%I.%I', schemaname, tablename), schemaname, tablename)
FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema')
ORDER BY 1 \gexec
`, "-0")
	must(t, err)
	counts, err := parseRowCounts(out)
	if err != nil {
		t.Fatalf("row counts of %s in %s: %v", db, c.name, err)
	}
	return counts
}

// parsePgVersions returns the major versions of a list separated by white space; a
// version under pgMinVersion, a repeated version and an empty list are errors.
func parsePgVersions(list string) ([]int, error) {
	var versions []int
	for field := range strings.FieldsSeq(list) {
		version, err := strconv.Atoi(field)
		if err != nil {
			return nil, errors.New("a version is not a number")
		}
		if version < pgMinVersion {
			return nil, fmt.Errorf("a version is older than %d", pgMinVersion)
		}
		if slices.Contains(versions, version) {
			return nil, errors.New("a version is repeated")
		}
		versions = append(versions, version)
	}
	if len(versions) == 0 {
		return nil, errors.New("no versions")
	}
	return versions, nil
}

// newestPgBin returns <root>/<N>/bin of the greatest number N with the program pg_dump
// in it.
func newestPgBin(root string) (string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	newest, bin := -1, ""
	for _, entry := range entries {
		number, err := strconv.Atoi(entry.Name())
		if err != nil || number <= newest {
			continue
		}
		dir := filepath.Join(root, entry.Name(), "bin")
		if info, err := os.Stat(filepath.Join(dir, "pg_dump")); err == nil &&
			info.Mode().IsRegular() {
			newest, bin = number, dir
		}
	}
	if bin == "" {
		return "", fmt.Errorf("no %s/<version>/bin/pg_dump", root)
	}
	return bin, nil
}

// parsePgVersion returns the major version from the output of --version of a program
// of PostgreSQL, such as "pg_dump (PostgreSQL) 17.11 (Debian 17.11-1.pgdg13+1)".
func parsePgVersion(out string) (int, error) {
	_, after, found := strings.Cut(out, "(PostgreSQL) ")
	if !found {
		return 0, fmt.Errorf("no version of PostgreSQL in %q", out)
	}
	end := strings.IndexFunc(after, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(after)
	}
	version, err := strconv.Atoi(after[:end])
	if err != nil {
		return 0, fmt.Errorf("no version of PostgreSQL in %q", out)
	}
	return version, nil
}

// parsePodmanPort returns the port of the first line of the output of podman port,
// which must be on loopback.
func parsePodmanPort(out string) (int, error) {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if line == "" {
		return 0, errors.New("no published port")
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(line))
	if err != nil {
		return 0, err
	}
	if host != loopback {
		return 0, fmt.Errorf("port %s is published on %s, not on %s", port, host,
			loopback)
	}
	number, err := strconv.Atoi(port)
	if err != nil || number <= 0 || number > 65535 {
		return 0, fmt.Errorf("port %q is not a port number", port)
	}
	return number, nil
}

// parseRowCounts returns the counts of the records <table>|<count> of the output of
// rowCounts, which ends every record with a zero byte, since a name can hold a line
// feed.
func parseRowCounts(out string) (map[string]int64, error) {
	counts := map[string]int64{}
	for record := range strings.SplitSeq(out, "\x00") {
		if strings.TrimSpace(record) == "" {
			continue
		}
		i := strings.LastIndexByte(record, '|')
		if i < 0 {
			return nil, fmt.Errorf("record %q has no count", record)
		}
		count, err := strconv.ParseInt(record[i+1:], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("record %q: %w", record, err)
		}
		counts[record[:i]] = count
	}
	return counts, nil
}

// pgRoleFor returns the name of the role with REPLICATION for the superuser osUser:
// pgRole, or pgRole with pgRoleSuffix when the superuser has the name pgRole.
func pgRoleFor(osUser string) string {
	if osUser == pgRole {
		return pgRole + pgRoleSuffix
	}
	return pgRole
}

// validPgUser returns the reason why the user of the OS with the ID uid cannot be the
// superuser of a cluster, nil otherwise: the user is the superuser of the cluster and
// an entry of the passwd of the container.
func validPgUser(name string, uid int) error {
	switch {
	case uid == 0:
		return errors.New("PostgreSQL does not run as root")
	case name == "":
		return errors.New("the name is empty")
	case strings.HasPrefix(name, "pg_"):
		return errors.New("roles named pg_… are reserved by PostgreSQL")
	case strings.ContainsAny(name, ":\n\x00"):
		return errors.New("the name cannot be a name of passwd")
	}
	return nil
}

// pgPasswd returns the passwd of the container: root and the user with the IDs of the
// user of the OS, so that the server finds the name of its own user and of a peer on
// the socket whatever the image has under these IDs.
func pgPasswd(name string, uid, gid int) string {
	return fmt.Sprintf("root:x:0:0:root:/root:/bin/sh\n"+
		"%s:x:%d:%d:PostgreSQL stand:/var/lib/postgresql:/bin/sh\n", name, uid, gid)
}

// checkPgImage returns the error for an image without the registry in its name: podman
// would search the registries of its configuration, among them Docker Hub. The first
// component is a registry when it has a '.' or a ':', or is localhost.
func checkPgImage(image string) error {
	first, _, found := strings.Cut(image, "/")
	if !found || (!strings.ContainsAny(first, ".:") && first != pgLocalRegistry) {
		return fmt.Errorf("the image has no registry, write it as <registry>/<name>, "+
			"such as %s", pgImageDefault)
	}
	return nil
}

// pgArchiveCommand returns archive_command that copies a segment into the directory dir
// under a temporary name and renames it, so that only a whole file has the name of the
// segment, and refuses to replace a segment.
func pgArchiveCommand(dir string) string {
	return fmt.Sprintf("test ! -f %[1]s/%%f && cp %%p %[1]s/%%f.tmp && "+
		"mv %[1]s/%%f.tmp %[1]s/%%f", dir)
}

// pgClientEnv returns environ without the variables whose names start with PG, among
// them all of libpq, and with the variables extra at the end. PSQLRC, PSQL_HISTORY and
// PSQL_PAGER stay: the stand runs psql with -X, a script from stdin and no terminal, so
// psql reads no startup file and uses no history or pager.
func pgClientEnv(environ []string, extra ...string) []string {
	env := make([]string, 0, len(environ)+len(extra))
	for _, entry := range environ {
		if key, _, _ := strings.Cut(entry, "="); !strings.HasPrefix(key, "PG") {
			env = append(env, entry)
		}
	}
	return append(env, extra...)
}

// pgOutput runs cmd and returns its stdout without the surrounding white space. A
// failure has what, the error and both outputs, but no arguments of the command.
func pgOutput(what string, cmd *exec.Cmd) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %w: %s %s", what, err,
			bytes.TrimSpace(stdout.Bytes()), bytes.TrimSpace(stderr.Bytes()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// pgRedact returns s with every non-empty secret replaced by pgSecretMask.
func pgRedact(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, pgSecretMask)
		}
	}
	return s
}

// pgIdent returns name as a quoted identifier of SQL.
func pgIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// pgDBName returns the keyword of a connection string for the database name, quoted so
// that libpq takes spaces, '=', quotes and backslashes of the name as they are.
func pgDBName(name string) string {
	return "dbname='" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(name) + "'"
}

// validPgRun reports whether run is a value of MEGA_DOUB_IT_PG_RUN: empty, or up to
// pgRunMax ASCII letters, digits, '.', '_' and '-'.
func validPgRun(run string) bool {
	return len(run) <= pgRunMax && strings.Trim(run,
		"abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-") == ""
}

// lastLines returns the last n lines of s.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// pgTiming is how long podman run of a new cluster took, with the pull of its image,
// and how long its server took to become ready after that.
type pgTiming struct {
	run   time.Duration
	ready time.Duration
}

// pgTimings keeps, for every version, the times of the new cluster whose podman run
// took longest: the run that pulled the image, whichever cluster became ready first.
// Copies of clusters are not noted. New clusters of a version run in parallel
// subtests, so note and times hold the lock.
type pgTimings struct {
	mu      sync.Mutex
	slowest map[int]pgTiming
}

// note keeps the times of a new cluster of the version when its podman run took
// longer than that of every new cluster of the version noted before.
func (p *pgTimings) note(version int, timing pgTiming) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if kept, ok := p.slowest[version]; !ok || timing.run > kept.run {
		p.slowest[version] = timing
	}
}

// times returns a copy of the kept times.
func (p *pgTimings) times() map[int]pgTiming {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.slowest)
}

// pgSummaryLine returns the line of the summary of scripts/tests/integration.sh: the
// major version of the client and, for every version in its order, the times of podman
// run and of the readiness of its kept new cluster, or "-" when no cluster became ready.
func pgSummaryLine(client int, versions []int, times map[int]pgTiming) string {
	parts := make([]string, 0, len(versions))
	for _, version := range versions {
		timing, ok := times[version]
		if !ok {
			parts = append(parts, fmt.Sprintf("pg%d -", version))
			continue
		}
		parts = append(parts, fmt.Sprintf("pg%d %s + %s", version,
			timing.run.Round(time.Millisecond), timing.ready.Round(time.Millisecond)))
	}
	return fmt.Sprintf("postgres client %d: %s", client, strings.Join(parts, ", "))
}

// writePgSummary writes the line into the log of the test and appends it to the file
// path that scripts/tests/integration.sh prints; with path "" only into the log.
func writePgSummary(t *testing.T, path, line string) {
	t.Helper()
	t.Log(line)
	if path == "" {
		return
	}
	if err := appendLine(path, line); err != nil {
		t.Errorf("summary: %v", err)
	}
}

// appendLine appends the line to the file path, creating the file when it is absent.
func appendLine(path, line string) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	_, err = fmt.Fprintln(f, line)
	return err
}
