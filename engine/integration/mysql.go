//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore awk binlog CLOEXEC fds gcr gtid gtids innodb mariadb memfd mysqld
// cspell:ignore mysqldump percona readlink subtests userns xtrabackup
// cspell:ignore apparmor attr basedir mariadbd mbstream sbin xbstream

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
	"golang.org/x/sys/unix"
)

const (
	// mysqlImage, mariadbImage and xtrabackupImage are the images of the servers of MySQL
	// and MariaDB and of xtrabackup; a version or xtrabackupTags gives the tag.
	mysqlImage      = "mirror.gcr.io/library/mysql"
	mariadbImage    = "mirror.gcr.io/library/mariadb"
	xtrabackupImage = "mirror.gcr.io/percona/percona-xtrabackup"
	// mysqlPort is the port of a server in its container.
	mysqlPort = "3306"
	// mysqlSocketFile is the name of the socket file in the socket directory of a server.
	mysqlSocketFile = "mysqld.sock"
	// mysqlDataMount is the data directory of a server in its container and in the
	// container of xtrabackup, which takes the path from the server.
	mysqlDataMount = "/var/lib/mysql"
	// mysqlBackupUser is the user with a password and the rights of the dumps, the
	// physical copies and FLUSH TABLES WITH READ LOCK, see mysqlFamily.grants.
	mysqlBackupUser = "backup"
	// mysqlServerUser is the user of the server in the images of MySQL and MariaDB: the
	// client programs run as this user, so that the files that they write into the
	// directories of the test belong to the user of the host, see mysqlUserns.
	mysqlServerUser = "999:999"
	// mysqlUserns maps the user of the host to mysqlServerUser of the image.
	mysqlUserns = "--userns=keep-id:uid=999,gid=999"
	// xtrabackupUserns maps the user of the host to the user of the image of xtrabackup,
	// 1001, which then reads the data directory of the server and writes the copies.
	xtrabackupUserns = "--userns=keep-id:uid=1001,gid=1001"
	// mysqlNoNativeAIO turns native AIO of InnoDB off: with it a server of MySQL takes
	// 8193 slots of fs.aio-max-nr of the host, MariaDB 2048, and does not start when
	// the containers of other tests have taken them.
	mysqlNoNativeAIO = "--innodb-use-native-aio=0"
	// mysqlReadyTimeout is how long a server has to become ready after podman run.
	mysqlReadyTimeout = 120 * time.Second
	// mysqlStopTimeout is how long podman stop waits for a clean shutdown of a server
	// before it kills the server.
	mysqlStopTimeout = 5 * time.Minute
	// mysqlCommandTimeout is how long one call of a client program may take.
	mysqlCommandTimeout = 5 * time.Minute
	// mysqlInsertBatch is how many rows one INSERT of createDatabase writes.
	mysqlInsertBatch = 1000
	// mysqlGreetingMax is the longest greeting of a server that probePublished reads.
	mysqlGreetingMax = 1 << 16
	// mysqlProtocol is the version of the protocol in the greeting of a server.
	mysqlProtocol = 10
	// mysqlEnvPrefix starts the names of the variables of the client programs that the
	// wrappers pass into the containers, such as MYSQL_PWD; others, such as
	// MYSQLD_EXPORTER_PASSWORD, stay out.
	mysqlEnvPrefix = "MYSQL_"
	// mysqlServerScript is the sh script of the entrypoint of a container of a server:
	// it copies the program $2 of the server from /usr/sbin into the directory $1 and
	// runs the entrypoint of the image with the directory first in PATH and the
	// arguments after $1. An AppArmor profile of the host attaches by the path of the
	// program, such as usr.sbin.mysqld of the package mysql-server of Ubuntu, and
	// confines the server of the image to the files of the host: the server misses the
	// configuration of the image and listens on another socket. The copy has another
	// path, so no profile attaches; a symbolic link or a bind mount keeps the path.
	mysqlServerScript = `cp "/usr/sbin/$2" "$1/$2" || exit
PATH=$1:$PATH
export PATH
shift
exec docker-entrypoint.sh "$@"`
)

// The variables of the stand: the versions of the servers of MySQL and of MariaDB and
// the label of the run.
var (
	mysqlVersionsVar   = project.EnvPrefix + "IT_MYSQL_VERSIONS"
	mariadbVersionsVar = project.EnvPrefix + "IT_MARIADB_VERSIONS"
	mysqlRunVar        = project.EnvPrefix + "IT_MYSQL_RUN"
)

// xtrabackupTags are the tags of xtrabackupImage by the version of MySQL; 9.7 has only
// a release candidate. A version without a tag has no physical copies.
var xtrabackupTags = map[string]string{"8.4": "8.4", "9.7": "9.7.1-rc1.1"}

// mysqlFamily is MySQL or MariaDB with what the stand needs to know about it.
type mysqlFamily struct {
	name        string   // prefix of the subtests and the containers, such as mysql
	title       string   // name in the messages, such as MySQL
	mariadb     bool     // VERSION() of the servers has -MariaDB
	image       string   // image without the tag
	versionsVar string   // variable with the versions of the servers
	versions    string   // versions without versionsVar
	minMajor    int      // major of the oldest version that mega-doub supports
	minMinor    int      // minor of the oldest version that mega-doub supports
	passwordVar string   // variable of the entrypoint with the password of root
	server      string   // program of the server in /usr/sbin, run from a copy
	serverArgs  []string // options of the copy of the server besides mysqlNoNativeAIO
	bootstrap   string   // variable of the initialization with the path of the copy
	socketMount string   // socket directory of the image
	client      string   // client program of the helpers of the stand
	dump        string   // program of the logical dumps
	backup      string   // program of the physical copies in the container of the server
	programs    []string // programs of the image that get a wrapper when present
	dumpArgs    []string // options of dump in TestMysqlStand
	grants      []string // statements GRANT of mysqlBackupUser without TO
}

// mysqlFamilies are the families of the servers, in the order of the subtests.
var mysqlFamilies = []*mysqlFamily{
	{
		name:        "mysql",
		title:       "MySQL",
		image:       mysqlImage,
		versionsVar: mysqlVersionsVar,
		versions:    "8.4 9.7",
		minMajor:    8,
		minMinor:    4,
		passwordVar: "MYSQL_ROOT_PASSWORD",
		server:      "mysqld",
		// The copy takes the base directory from its own path and then misses the
		// messages, the plugins and the data of ICU of the image.
		serverArgs:  []string{"--basedir=/usr"},
		socketMount: "/var/run/mysqld",
		client:      "mysql",
		dump:        "mysqldump",
		programs:    []string{"mysql", "mysqldump"},
		// The servers of 9.7 run with GTIDs, and GTID_PURGED of a dump does not go into
		// the server that has these transactions.
		dumpArgs: []string{"--set-gtid-purged=OFF"},
		grants: []string{
			"GRANT SELECT, SHOW VIEW, TRIGGER, EVENT, SHOW_ROUTINE, SHOW DATABASES, " +
				"PROCESS, RELOAD, LOCK TABLES, REPLICATION CLIENT, BACKUP_ADMIN ON *.*",
			"GRANT SELECT ON performance_schema.log_status",
			"GRANT SELECT ON performance_schema.keyring_component_status",
			"GRANT SELECT ON performance_schema.replication_group_members",
		},
	},
	{
		name:        "mariadb",
		title:       "MariaDB",
		mariadb:     true,
		image:       mariadbImage,
		versionsVar: mariadbVersionsVar,
		versions:    "10.11 11.4 11.8",
		minMajor:    10,
		minMinor:    11,
		passwordVar: "MARIADB_ROOT_PASSWORD",
		server:      "mariadbd",
		// mariadb-install-db starts the server of the initialization from this variable,
		// not from PATH.
		bootstrap:   "MYSQLD_BOOTSTRAP",
		socketMount: "/run/mysqld",
		client:      "mariadb",
		dump:        "mariadb-dump",
		backup:      "mariadb-backup",
		programs: []string{"mysql", "mysqldump", "mariadb", "mariadb-dump",
			"mariadb-backup", "mbstream"},
		grants: []string{
			"GRANT SELECT, SHOW VIEW, TRIGGER, EVENT, SHOW DATABASES, PROCESS, RELOAD, " +
				"LOCK TABLES, BINLOG MONITOR ON *.*",
		},
	},
}

// mysqlKind is a family with one of its versions.
type mysqlKind struct {
	family  *mysqlFamily
	version string // such as 8.4
}

// key returns the name of the subtest of k and of k in the summary, such as mysql8.4.
func (k mysqlKind) key() string {
	return k.family.name + k.version
}

// mysqlStand runs servers of MySQL and MariaDB in containers of rootless podman; the
// client programs of a server run in its container, xtrabackup in a container of its
// own next to it.
type mysqlStand struct {
	wrap      envWrapper             // the wrappers of the client programs
	podman    string                 // the program podman
	servers   []mysqlKind            // families and versions of the servers
	pid       int                    // process ID of the test binary
	startTime uint64                 // start time of the test binary in clock ticks
	tmp       string                 // temporary directory, mounted into the containers
	run       string                 // value of mysqlRunVar, "" without it
	ready     time.Duration          // how long a server has to become ready
	timings   *serverTimings[string] // times of the new servers by key, or nil
}

// mysqlServer is a server of MySQL or MariaDB in a container: its data directory and
// socket directory are directories of the test on the host.
type mysqlServer struct {
	stand *mysqlStand
	mysqlKind
	name         string // name of the container
	xtrabackup   string // name of the container of xtrabackup, "" without it
	bin          string // directory of the wrappers of the programs on the host
	localBin     string // directory of the wrappers of run_on: local, see startLocal
	data         string // data directory on the host
	socket       string // path of the socket file on the host and in the containers
	port         int    // port of the host that the container publishes on loopback
	rootPassword string // password of root
	password     string // password of mysqlBackupUser
	removed      bool   // podman has confirmed the removal of the container
	logged       bool   // the end of the log was printed
}

// newMysqlStand returns the stand of the test: podman, awk and readlink from PATH and
// the versions of mysqlVersionsVar and mariadbVersionsVar. Without a program the test
// is skipped, and fails in GitHub Actions. Any other failure fails the test.
func newMysqlStand(t *testing.T) *mysqlStand {
	t.Helper()
	s := &mysqlStand{ready: mysqlReadyTimeout}
	for _, family := range mysqlFamilies {
		// A variable set to an empty list is an error, not the default, also without
		// podman.
		list, set := os.LookupEnv(family.versionsVar)
		if !set {
			list = family.versions
		}
		versions, err := parseMinorVersions(list, family.minMajor, family.minMinor)
		if err != nil {
			t.Fatalf("%s: %v", family.versionsVar, err)
		}
		for _, version := range versions {
			s.servers = append(s.servers, mysqlKind{family: family, version: version})
		}
	}
	s.run = os.Getenv(mysqlRunVar)
	if !validStandRun(s.run) {
		t.Fatalf("%s: want up to %d letters, digits, '.', '_' or '-'", mysqlRunVar,
			standRunMax)
	}
	s.podman = requireProgram(t, "podman")
	runtimeDir, runtimeSet := os.LookupEnv("XDG_RUNTIME_DIR")
	s.wrap = envWrapper{podman: s.podman, awk: requireProgram(t, "awk"),
		runtimeDir: runtimeDir, runtimeSet: runtimeSet, prefix: mysqlEnvPrefix, fds: true}
	// The wrappers count the descriptors that they pass with readlink.
	requireProgram(t, "readlink")
	var err error
	if s.tmp, err = filepath.Abs(os.TempDir()); err != nil {
		t.Fatalf("temporary directory: %v", err)
	}
	self, err := readStat(os.Getpid())
	must(t, err)
	s.pid, s.startTime = self.pid, self.start
	return s
}

// start runs a new server of kind with new passwords of root and of mysqlBackupUser,
// creates mysqlBackupUser with its rights and, for a version of MySQL with an image of
// xtrabackup, starts the container of xtrabackup. The containers go away when the test
// ends.
func (s *mysqlStand) start(t *testing.T, kind mysqlKind) *mysqlServer {
	t.Helper()
	m, err := s.startServer(t, kind)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// startServer is start that returns its failure.
func (s *mysqlStand) startServer(t *testing.T, kind mysqlKind) (*mysqlServer, error) {
	t.Helper()
	data := t.TempDir()
	m, started, err := s.launch(t, func(port int) *mysqlServer {
		return &mysqlServer{stand: s, mysqlKind: kind, data: data, port: port,
			rootPassword: rand.Text(), password: rand.Text()}
	}, true)
	if err != nil {
		return nil, err
	}
	if err := m.finish(t, true, started); err != nil {
		return nil, err
	}
	if err := m.createBackupUser(); err != nil {
		return nil, err
	}
	return m, nil
}

// launch runs the container of the server that attempt returns for a free port of
// loopback, see runOnLoopbackPort, initialized as a new server when fresh, and returns
// the server with how long its podman run took.
func (s *mysqlStand) launch(t *testing.T, attempt func(port int) *mysqlServer,
	fresh bool, opts ...loopbackPortOption) (*mysqlServer, time.Duration, error) {
	t.Helper()
	var m *mysqlServer
	var took time.Duration
	err := runOnLoopbackPort(t, func(port int) (func() error, error) {
		m = attempt(port)
		var err error
		took, err = m.run(t, fresh)
		return m.discard, err
	}, opts...)
	return m, took, err
}

// labels returns the options of podman run with the labels of the containers of s.
func (s *mysqlStand) labels() []string {
	labels := []string{"--label", standLabel,
		"--label", fmt.Sprintf("%s=%d", standLabelPID, s.pid),
		"--label", fmt.Sprintf("%s=%d", standLabelStart, s.startTime)}
	if s.run != "" {
		labels = append(labels, "--label", standLabelRun+"="+s.run)
	}
	return labels
}

// startCopy runs a server of the kind and the passwords of m on the data directory
// data, the data directory of a stopped server or a prepared physical copy of m, with
// the container of xtrabackup like start. The port of the host of the copy differs
// from the port of m. The containers go away when the test ends.
func (m *mysqlServer) startCopy(t *testing.T, data string) *mysqlServer {
	t.Helper()
	c, started, err := m.stand.launch(t, func(port int) *mysqlServer {
		return &mysqlServer{stand: m.stand, mysqlKind: m.mysqlKind, data: data,
			port: port, rootPassword: m.rootPassword, password: m.password}
	}, false, withExcludedPort(m.port))
	if err != nil {
		t.Fatalf("copy of %s: %v", m.name, err)
	}
	if err := c.finish(t, false, started); err != nil {
		t.Fatal(err)
	}
	return c
}

// run starts the container of m on its port with its data directory and a new socket
// directory, initialized as a new server with the password of root when fresh, and
// returns how long podman run took. The temporary directory of the test is mounted
// into the container under the same path, so that the programs see the socket, the
// dumps and the copies at the paths of the host. The container goes away when the test
// ends. The server runs from a copy of its program in a new directory of the test, see
// mysqlServerScript.
func (m *mysqlServer) run(t *testing.T, fresh bool) (time.Duration, error) {
	t.Helper()
	s := m.stand
	dir := socketDir(t, m.family.name, mysqlSocketFile)
	m.socket = filepath.Join(dir, mysqlSocketFile)
	m.name = fmt.Sprintf("%s-%s-%s", standLabel, m.key(),
		strings.ToLower(rand.Text()[:10]))
	m.bin = t.TempDir()
	// Under the temporary directory, which the container sees at the same path.
	serverDir := t.TempDir()
	// Straight to the output of the test binary: go test keeps t.Logf of a test until
	// the test ends without -v, and loses it when the binary is killed.
	fmt.Fprintf(os.Stderr, "%s: starting %s %s for test process %d\n", m.name,
		m.family.title, m.version, s.pid)
	// Registered after the directories, so the container goes before them.
	t.Cleanup(func() { m.remove(t) })
	args := append([]string{"run", "-d", "--name", m.name}, s.labels()...)
	args = append(args,
		// containers.conf can make host the default network, where -p does nothing.
		"--network=pasta", "-p", loopback+":"+strconv.Itoa(m.port)+":"+mysqlPort,
		mysqlUserns, "--security-opt", "label=disable",
		"-v", m.data+":"+mysqlDataMount, "-v", dir+":"+m.family.socketMount,
		"-v", s.tmp+":"+s.tmp, "--entrypoint", "sh")
	if m.family.bootstrap != "" {
		args = append(args, "-e", m.family.bootstrap+"="+filepath.Join(serverDir,
			m.family.server))
	}
	cmd := podmanCommand(context.Background(), s.podman)
	if fresh {
		// The value comes from the environment of podman and stays out of its argv.
		args = append(args, "-e", m.family.passwordVar)
		cmd.Env = append(os.Environ(), m.family.passwordVar+"="+m.rootPassword)
	}
	args = append(args, m.family.image+":"+m.version, "-c", mysqlServerScript, "sh",
		serverDir, m.family.server)
	args = append(append(args, m.family.serverArgs...), mysqlNoNativeAIO)
	cmd.Args = append(cmd.Args, args...)
	begin := time.Now()
	if _, err := commandOutput("podman run "+m.name, cmd); err != nil {
		return 0, err
	}
	return time.Since(begin), nil
}

// finish writes the wrappers of the programs of the container of m, waits until the
// server is ready, checks its version, its socket and the port that it publishes and
// starts the container of xtrabackup; started is how long podman run took. A new
// server notes its times for the summary when fresh.
func (m *mysqlServer) finish(t *testing.T, fresh bool, started time.Duration) error {
	t.Helper()
	s := m.stand
	begin := time.Now()
	required := []string{m.family.client, m.family.dump}
	if m.family.backup != "" {
		required = append(required, m.family.backup)
	}
	if err := m.wrapPrograms(m.bin, m.name, mysqlServerUser, m.family.programs,
		required); err != nil {
		return err
	}
	version, err := m.waitReady()
	if err != nil {
		return err
	}
	ready := time.Since(begin)
	t.Logf("%s: podman run %s, ready %s later", m.name, started.Round(time.Millisecond),
		ready.Round(time.Millisecond))
	if !strings.HasPrefix(version, m.version+".") ||
		strings.Contains(version, "-MariaDB") != m.family.mariadb {
		return fmt.Errorf("%s: version %q is not of %s %s", m.name, version,
			m.family.title, m.version)
	}
	if err := m.checkSocket(); err != nil {
		return err
	}
	if err := m.probePublished(); err != nil {
		return err
	}
	if fresh && s.timings != nil {
		// VERSION() of MariaDB is such as 11.8.10-MariaDB-ubu2404.
		server, _, _ := strings.Cut(version, "-")
		s.timings.note(m.key(), serverTiming{server: server, run: started, ready: ready})
	}
	return m.startXtrabackup(t)
}

// startXtrabackup starts the container of xtrabackup when m is a server of MySQL of a
// version with an image of xtrabackup, see xtrabackupTags, and writes the wrappers
// xtrabackup and xbstream of the container into the directory of those of m. The
// container has no network and sees the data and socket directories of m at their paths
// in the server container, and the test's temporary directory at its path. It goes away
// when the test ends, before the container of m.
func (m *mysqlServer) startXtrabackup(t *testing.T) error {
	t.Helper()
	tag, ok := xtrabackupTags[m.version]
	if m.family.mariadb || !ok {
		return nil
	}
	s := m.stand
	name := m.name + "-xtrabackup"
	fmt.Fprintf(os.Stderr, "%s: starting xtrabackup %s for test process %d\n", name, tag,
		s.pid)
	if err := m.startHelper(t, name, "--network=none", xtrabackupUserns,
		"--security-opt", "label=disable", "-v", m.data+":"+mysqlDataMount,
		"-v", filepath.Dir(m.socket)+":"+m.family.socketMount, "-v", s.tmp+":"+s.tmp,
		"-e", "PERCONA_TELEMETRY_DISABLE=1", "--entrypoint", "sleep",
		xtrabackupImage+":"+tag, "infinity"); err != nil {
		return err
	}
	m.xtrabackup = name
	programs := []string{"xtrabackup", "xbstream"}
	return m.wrapPrograms(m.bin, name, "", programs, programs)
}

// startLocal starts the container of run_on: local of m with its image and writes the
// wrappers of its programs into localBin. It reaches the tunnels over the network of
// the host and the temporary directory of the test.
func (m *mysqlServer) startLocal(t *testing.T) error {
	t.Helper()
	s := m.stand
	name := m.name + "-local"
	if err := m.startHelper(t, name, "--network=host", mysqlUserns,
		"--security-opt", "label=disable", "-v", s.tmp+":"+s.tmp, "--entrypoint", "sleep",
		m.family.image+":"+m.version, "infinity"); err != nil {
		return err
	}
	m.localBin = t.TempDir()
	return m.wrapPrograms(m.localBin, name, "", m.family.programs,
		[]string{m.family.client, m.family.dump})
}

// startHelper starts the helper container name of m with the arguments of podman run.
// It goes away when the test ends, before the container of m, see removeLogged.
func (m *mysqlServer) startHelper(t *testing.T, name string, args ...string) error {
	t.Helper()
	s := m.stand
	var removed, logged bool
	discard := func() error {
		if err := removeContainer(s.podman, name); err != nil {
			return err
		}
		removed = true
		return nil
	}
	t.Cleanup(func() {
		removeLogged(t, name, removed, &logged, func() string {
			return containerLogs(s.podman, name, m.rootPassword, m.password)
		}, discard)
	})
	run := append([]string{"run", "-d", "--name", name}, s.labels()...)
	_, err := commandOutput("podman run "+name, podmanCommand(context.Background(),
		s.podman, append(run, args...)...))
	return err
}

// clientCmd returns the command of the wrapper of the program name of m that the
// context ends. The environment of the command has no variable MYSQL_*, so that the
// program connects only where its arguments say; a caller adds the variables that it
// needs, and the wrapper passes them into the container.
func (m *mysqlServer) clientCmd(ctx context.Context, name string,
	args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, filepath.Join(m.bin, name), args...)
	cmd.Env = envWithout(mysqlEnvPrefix, os.Environ())
	cmd.WaitDelay = waitDelay
	return cmd
}

// waitReady waits up to the time of the stand until the server of m answers SELECT
// VERSION() as root over TCP of the loopback of its container, see waitContainer, and
// returns the answer. The temporary server of the entrypoint of the image, which
// initializes a new data directory, listens only on the socket.
func (m *mysqlServer) waitReady() (string, error) {
	var version string
	err := waitContainer(m.stand.podman, m.name, m.stand.ready,
		func(ctx context.Context) error {
			out, err := m.query(ctx, "root", m.rootPassword, "", "SELECT VERSION();\n",
				"--protocol=TCP", "--host="+loopback, "--port="+mysqlPort)
			version = out
			return err
		}, m.logs)
	return version, err
}

// checkSocket checks that the server of m listens on the socket of its image, which
// the stand mounts from the host. A server that an AppArmor profile of the host
// confines misses the configuration of the image and listens elsewhere, and the
// clients then fail with ERROR 2002; the error says so with the label of the process 1
// of the container, when podman can read it.
func (m *mysqlServer) checkSocket() error {
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	got, err := m.query(ctx, "root", m.rootPassword, "", "SELECT @@socket;\n",
		"--protocol=TCP", "--host="+loopback, "--port="+mysqlPort)
	if err != nil {
		return err
	}
	want := filepath.Join(m.family.socketMount, mysqlSocketFile)
	if got == want {
		return nil
	}
	label := "unknown"
	labelCtx, labelCancel := context.WithTimeout(context.Background(), podmanCallTimeout)
	defer labelCancel()
	if out, err := commandOutput("label of "+m.name, podmanCommand(labelCtx,
		m.stand.podman, "exec", m.name, "cat", "/proc/1/attr/current")); err == nil {
		label = out
	}
	return fmt.Errorf("%s listens on the socket %q, not on %q of its image: an AppArmor "+
		"profile of the host may confine it, label of process 1 %q; see the profiles "+
		"with sudo aa-status | grep -E 'mysqld|mariadbd'", m.name, got, want, label)
}

// query runs the script with the client program of m in its container as user with
// the password, which goes in MYSQL_PWD, in the database db, none for "", and returns
// the rows of stdout separated by tabs, without the names of the columns; connection
// are the options of the connection, the socket of m without them. The client stops at
// the first error. Neither the output nor the error has a password of m.
func (m *mysqlServer) query(ctx context.Context, user, password, db, script string,
	connection ...string) (string, error) {
	if len(connection) == 0 {
		connection = []string{"--socket=" + m.socket}
	}
	args := slices.Concat(connection, []string{"--user=" + user, "--batch",
		"--skip-column-names"})
	if db != "" {
		args = append(args, "--database="+db)
	}
	cmd := m.clientCmd(ctx, m.family.client, args...)
	cmd.Env = append(cmd.Env, "MYSQL_PWD="+password)
	cmd.Stdin = strings.NewReader(script)
	out, err := commandOutput(fmt.Sprintf("%s as %s in %s", m.family.client, user,
		m.name), cmd)
	if err != nil {
		return "", errors.New(m.redact(err.Error()))
	}
	return m.redact(out), nil
}

// sql runs the script as root over the socket in the database db, none for "", see
// query, and stops the test at a failure.
func (m *mysqlServer) sql(t *testing.T, db, script string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	out, err := m.query(ctx, "root", m.rootPassword, db, script)
	must(t, err)
	return out
}

// createBackupUser creates mysqlBackupUser at localhost, for the socket, and at %, for
// TCP, with the password of m and the rights of the family of m. The password goes in
// the script on stdin, not in an argv.
func (m *mysqlServer) createBackupUser() error {
	var script strings.Builder
	for _, host := range []string{"localhost", "%"} { // DevSkim: ignore DS162092
		account := mysqlString(mysqlBackupUser) + "@" + mysqlString(host)
		fmt.Fprintf(&script, "CREATE USER %s IDENTIFIED BY %s;\n", account,
			mysqlString(m.password))
		for _, grant := range m.family.grants {
			fmt.Fprintf(&script, "%s TO %s;\n", grant, account)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), mysqlCommandTimeout)
	defer cancel()
	if _, err := m.query(ctx, "root", m.rootPassword, "", script.String()); err != nil {
		return fmt.Errorf("user %s of %s: %w", mysqlBackupUser, m.name, err)
	}
	return nil
}

// probePublished reads the greeting that the server of m sends on the port that its
// container publishes on the loopback of the host and checks the version of the server
// in it. The clients run in the container, so only this probe of the test goes through
// the published port.
func (m *mysqlServer) probePublished() error {
	return probePort(m.name, m.port, func(conn net.Conn) error {
		version, err := readMysqlGreeting(conn)
		if err != nil {
			return err
		}
		// MariaDB 10.11 greets with such as 5.5.5-10.11.20-MariaDB.
		if !strings.Contains(version, m.version+".") {
			return fmt.Errorf("greeting of %s %q", m.family.title, version)
		}
		return nil
	})
}

// createDatabase creates the database name with the tables t1…t<tables> of rows rows
// each.
func (m *mysqlServer) createDatabase(t *testing.T, name string, tables, rows int) {
	t.Helper()
	m.sql(t, "", "CREATE DATABASE "+mysqlIdent(name)+";\n")
	var script strings.Builder
	for i := 1; i <= tables; i++ {
		fmt.Fprintf(&script,
			"CREATE TABLE t%d (id BIGINT PRIMARY KEY, payload TEXT NOT NULL);\n", i)
		for first := 1; first <= rows; first += mysqlInsertBatch {
			values := make([]string, 0, mysqlInsertBatch)
			for id := first; id < first+mysqlInsertBatch && id <= rows; id++ {
				values = append(values, fmt.Sprintf("(%d, REPEAT('%d', 3))", id, id))
			}
			fmt.Fprintf(&script, "INSERT INTO t%d VALUES %s;\n", i,
				strings.Join(values, ", "))
		}
	}
	m.sql(t, name, script.String())
}

// rowCounts returns the number of rows of every base table of the database db by the
// name of the table; the names have no tab, line feed or backslash, which the client
// escapes in its output.
func (m *mysqlServer) rowCounts(t *testing.T, db string) map[string]int64 {
	t.Helper()
	tables := m.sql(t, "", "SELECT table_name FROM information_schema.tables "+
		"WHERE table_schema = "+mysqlString(db)+
		" AND table_type = 'BASE TABLE' ORDER BY table_name;\n")
	if tables == "" {
		return map[string]int64{}
	}
	var counts []string
	for table := range strings.SplitSeq(tables, "\n") {
		counts = append(counts, fmt.Sprintf("SELECT %s, COUNT(*) FROM %s.%s",
			mysqlString(table), mysqlIdent(db), mysqlIdent(table)))
	}
	out := m.sql(t, "", strings.Join(counts, " UNION ALL ")+";\n")
	parsed, err := parseMysqlCounts(out)
	if err != nil {
		t.Fatalf("row counts of %s in %s: %v", db, m.name, err)
	}
	return parsed
}

// stop stops the container of m with a clean shutdown of the server; its data
// directory can then be copied or taken by startCopy.
func (m *mysqlServer) stop(t *testing.T) {
	t.Helper()
	if err := m.shutdown(); err != nil {
		t.Fatal(err)
	}
}

// shutdown stops the container of m; a server that has not exited with code 0 is an
// error: podman stop kills a server that outlives mysqlStopTimeout and still succeeds.
func (m *mysqlServer) shutdown() error {
	ctx, cancel := context.WithTimeout(context.Background(),
		mysqlStopTimeout+podmanCallTimeout)
	defer cancel()
	if _, err := commandOutput("podman stop "+m.name, podmanCommand(ctx, m.stand.podman,
		"stop", "-t", strconv.Itoa(int(mysqlStopTimeout/time.Second)), m.name)); err != nil {
		return err
	}
	code, err := commandOutput("exit code of "+m.name, podmanCommand(ctx, m.stand.podman,
		"inspect", "--format", "{{.State.ExitCode}}", m.name))
	if err != nil {
		return err
	}
	if code != "0" {
		return fmt.Errorf("server %s exited with code %s, not after a clean shutdown",
			m.name, code)
	}
	return nil
}

// logs returns the last logLines lines of the log of the container of m without the
// passwords of m, see containerLogs.
func (m *mysqlServer) logs() string {
	return containerLogs(m.stand.podman, m.name, m.rootPassword, m.password)
}

// redact returns s without the passwords of m.
func (m *mysqlServer) redact(s string) string {
	return redactSecrets(s, m.rootPassword, m.password)
}

// discard removes the container of m with its anonymous volumes; only a podman that
// reports success counts as the removal.
func (m *mysqlServer) discard() error {
	if err := removeContainer(m.stand.podman, m.name); err != nil {
		return err
	}
	m.removed = true
	return nil
}

// remove removes the container of m, see removeLogged.
func (m *mysqlServer) remove(t *testing.T) {
	t.Helper()
	removeLogged(t, m.name, m.removed, &m.logged, m.logs, m.discard)
}

// optionsFile returns a file of options of the client programs with the section
// [client] of the user and the password, for a descriptor of a wrapper such as
// --defaults-extra-file=/proc/self/fd/3: a memfd, so that the password is on no disk,
// with mode 0600, since the programs ignore a file that others can write, and its
// offset at the start. xtrabackup opens the file by the path more than once, and each
// open reads it from the start. The file is closed when the test ends.
func optionsFile(t *testing.T, user, password string) *os.File {
	t.Helper()
	fd, err := unix.MemfdCreate("client.cnf", unix.MFD_CLOEXEC)
	must(t, err)
	f := os.NewFile(uintptr(fd), "client.cnf")
	t.Cleanup(func() { _ = f.Close() })
	must(t, f.Chmod(0o600))
	_, err = f.WriteString("[client]\nuser=" + user + "\npassword=" + password + "\n")
	must(t, err)
	_, err = f.Seek(0, io.SeekStart)
	must(t, err)
	return f
}

// parseMysqlCounts returns the counts of the lines <table><tab><count> of the output of
// rowCounts by the table; a repeated table is an error.
func parseMysqlCounts(out string) (map[string]int64, error) {
	counts := map[string]int64{}
	for line := range strings.SplitSeq(out, "\n") {
		if line == "" {
			continue
		}
		i := strings.LastIndexByte(line, '\t')
		if i < 0 {
			return nil, fmt.Errorf("line %q has no count", line)
		}
		count, err := strconv.ParseInt(line[i+1:], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("line %q: %w", line, err)
		}
		if _, found := counts[line[:i]]; found {
			return nil, fmt.Errorf("table %q is repeated", line[:i])
		}
		counts[line[:i]] = count
	}
	return counts, nil
}

// readMysqlGreeting reads the first packet of a server of MySQL or MariaDB from r, the
// greeting of mysqlProtocol, and returns the version of the server in it.
func readMysqlGreeting(r io.Reader) (string, error) {
	head := make([]byte, 4)
	if _, err := io.ReadFull(r, head); err != nil {
		return "", fmt.Errorf("no greeting: %w", err)
	}
	length := int(head[0]) | int(head[1])<<8 | int(head[2])<<16
	if length < 2 || length > mysqlGreetingMax {
		return "", fmt.Errorf("greeting of %d bytes", length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return "", fmt.Errorf("greeting: %w", err)
	}
	if payload[0] != mysqlProtocol {
		return "", fmt.Errorf("greeting of the protocol %d", payload[0])
	}
	version, _, found := bytes.Cut(payload[1:], []byte{0})
	if !found {
		return "", errors.New("greeting without the end of the version")
	}
	return string(version), nil
}

// mysqlIdent returns name as a quoted identifier of SQL of MySQL and MariaDB.
func mysqlIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

// mysqlString returns s as a string literal of SQL of MySQL and MariaDB, whose servers
// run without NO_BACKSLASH_ESCAPES.
func mysqlString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}
