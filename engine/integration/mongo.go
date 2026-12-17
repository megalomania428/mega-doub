//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore configdb ejson keyfile mongoimport norc nounixsocket urandom

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
)

const (
	// mongoVersionsDefault are the versions of the servers without the variable
	// mongoVersionsVar.
	mongoVersionsDefault = "7.0 8.0"
	// mongoImage is the image of the servers, which gets the version as its tag.
	mongoImage = "mirror.gcr.io/library/mongo"
	// mongoMinMajor is the oldest major version of MongoDB that mega-doub supports.
	mongoMinMajor = 7
	// mongoReplicaSet is the name of the replica set of one member of every server.
	mongoReplicaSet = "rs0"
	// mongoAdmin is the user with the role root of every server.
	mongoAdmin = "admin"
	// mongoBackup is the user with the role backup of every server, for the sources.
	mongoBackup = "backup"
	// mongoKeyFile is the key file of the replica set in the volume of the container: the
	// entrypoint of the image hands the volume to the user of the server.
	mongoKeyFile = "/data/configdb/keyfile"
	// mongoReadyTimeout is how long a server has to start and then to become the
	// writable primary of its replica set.
	mongoReadyTimeout = 120 * time.Second
	// mongoCommandTimeout is how long one call of mongosh or of a database tool may take.
	mongoCommandTimeout = 5 * time.Minute
	// mongoPortAttempts is how many containers start, each on a new free port, while
	// podman cannot publish the port.
	mongoPortAttempts = 3
	// mongoBatch is how many documents one insertMany of fill writes.
	mongoBatch = 1000
	// mongoReplyMax is the longest reply to hello that probePublished reads.
	mongoReplyMax = 1 << 20
	// mongoOpMsg is the code of OP_MSG of the wire protocol of MongoDB.
	mongoOpMsg = 2013
	// mongoPasswordVar is the variable of the environment of podman exec that carries
	// the password of a user into mongosh.
	mongoPasswordVar = "IT_MONGO_PASSWORD"
)

// mongoVersionsVar is the variable with the versions of the servers of the stand.
var mongoVersionsVar = project.EnvPrefix + "IT_MONGO_VERSIONS"

// mongoVersionPattern is a version of a server: the major and the minor version, decimal
// numbers without leading zeros.
var mongoVersionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// mongoKeyScript writes a new random key of the replica set into mongoKeyFile, readable
// only by its owner, and runs the entrypoint of the image with the arguments of the
// container: the key never leaves the container.
const mongoKeyScript = `umask 077 && head -c 756 /dev/urandom | base64 -w 0 > ` +
	mongoKeyFile + ` && exec docker-entrypoint.sh "$@"`

// mongoHello is the message OP_MSG with the request ID 1 and the document
// {hello: 1, $db: "admin"}, which a server answers before any login.
var mongoHello = []byte{
	52, 0, 0, 0, // length of the message
	1, 0, 0, 0, // request ID
	0, 0, 0, 0, // ID of the request of a reply
	0xdd, 0x07, 0, 0, // mongoOpMsg
	0, 0, 0, 0, // flags
	0,           // section of kind 0, the body
	31, 0, 0, 0, // length of the document
	0x10, 'h', 'e', 'l', 'l', 'o', 0, 1, 0, 0, 0, // hello: int32 1
	0x02, '$', 'd', 'b', 0, 6, 0, 0, 0, 'a', 'd', 'm', 'i', 'n', 0, // $db: "admin"
	0, // end of the document
}

// mongoWritablePrimary is the element isWritablePrimary: true of a document of BSON.
var mongoWritablePrimary = []byte("\x08isWritablePrimary\x00\x01")

// mongoCount is a collection with its number of documents in the scripts of fill and
// counts.
type mongoCount struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

// mongoStand runs servers of MongoDB in containers of rootless podman; the client
// programs of a server run in its container.
type mongoStand struct {
	podman    string                 // the program podman
	versions  []string               // versions of the servers, such as 7.0
	pid       int                    // process ID of the test binary
	startTime uint64                 // start time of the test binary in clock ticks
	tmp       string                 // temporary directory, read-only in containers
	ready     time.Duration          // how long a server has to start and to become primary
	timings   *serverTimings[string] // times of the new servers for the summary, or nil
}

// mongoServer is a server of MongoDB in a container: a replica set of one member at
// loopback and the port of the host that the container publishes, which is also the
// port of the server in the container.
type mongoServer struct {
	stand          *mongoStand
	version        string
	name           string // name of the container
	port           int    // port of the server and of the host on loopback
	adminPassword  string // password of mongoAdmin
	backupPassword string // password of mongoBackup
	removed        bool   // podman has confirmed the removal of the container
	logged         bool   // the end of the log was printed
}

// newMongoStand returns the stand of the test: podman from PATH and the versions of
// mongoVersionsVar. Without podman the test is skipped, and fails in GitHub Actions.
// Any other failure fails the test.
func newMongoStand(t *testing.T) *mongoStand {
	t.Helper()
	// A variable set to an empty list is an error, not the default, also without podman.
	list, set := os.LookupEnv(mongoVersionsVar)
	if !set {
		list = mongoVersionsDefault
	}
	versions, err := parseMongoVersions(list)
	if err != nil {
		t.Fatalf("%s: %v", mongoVersionsVar, err)
	}
	s := &mongoStand{podman: requireProgram(t, "podman"), versions: versions,
		ready: mongoReadyTimeout}
	self, err := readStat(os.Getpid())
	must(t, err)
	s.pid, s.startTime = self.pid, self.start
	if s.tmp, err = filepath.Abs(os.TempDir()); err != nil {
		t.Fatalf("temporary directory: %v", err)
	}
	return s
}

// start runs a new server of the version with new passwords and returns it as the
// writable primary on its published loopback port. The container goes away with the
// test.
func (s *mongoStand) start(t *testing.T, version string) *mongoServer {
	t.Helper()
	m, err := s.startServer(t, version)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// startServer is start that returns its failure.
func (s *mongoStand) startServer(t *testing.T, version string) (*mongoServer, error) {
	t.Helper()
	var m *mongoServer
	var started time.Duration
	for attempt := 1; ; attempt++ {
		m = &mongoServer{
			stand:          s,
			version:        version,
			port:           freePort(t),
			adminPassword:  rand.Text(),
			backupPassword: rand.Text(),
		}
		var err error
		started, err = m.run(t)
		if err == nil {
			break
		}
		if attempt == mongoPortAttempts || !portBusy(err) {
			return nil, err
		}
		// The port was free a moment before podman run; the container of the attempt
		// goes away before the next one starts on another port.
		if err := m.discard(); err != nil {
			return nil, err
		}
	}
	ready, err := m.becomePrimary()
	if err != nil {
		return nil, err
	}
	t.Logf("%s: podman run %s, primary %s later", m.name, started.Round(time.Millisecond),
		ready.Round(time.Millisecond))
	if err := m.createUsers(); err != nil {
		return nil, err
	}
	server, err := m.mongosh(mongoAdmin, "print(db.version())")
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(server, version+".") {
		return nil, fmt.Errorf("%s: version %q is not of MongoDB %s", m.name, server,
			version)
	}
	if err := m.probePublished(); err != nil {
		return nil, err
	}
	if s.timings != nil {
		s.timings.note(version, serverTiming{server: server, run: started, ready: ready})
	}
	return m, nil
}

// run starts the container of m on its port and checks that podman publishes only this
// port on loopback. It returns how long podman run took. The container goes away when
// the test ends.
func (m *mongoServer) run(t *testing.T) (time.Duration, error) {
	t.Helper()
	s := m.stand
	m.name = fmt.Sprintf("%s-mongo%s-%s", standLabel, m.version,
		strings.ToLower(rand.Text()[:10]))
	// Straight to the output of the test binary: go test keeps t.Logf of a test until
	// the test ends without -v, and loses it when the binary is killed.
	fmt.Fprintf(os.Stderr, "%s: starting MongoDB %s for test process %d\n", m.name,
		m.version, s.pid)
	t.Cleanup(func() { m.remove(t) })
	port := strconv.Itoa(m.port)
	cmd := podmanCommand(context.Background(), s.podman, "run", "-d", "--name", m.name,
		"--label", standLabel,
		"--label", fmt.Sprintf("%s=%d", standLabelPID, s.pid),
		"--label", fmt.Sprintf("%s=%d", standLabelStart, s.startTime),
		// containers.conf can make host the default network, where -p does nothing.
		"--network=pasta", "-p", loopback+":"+port+":"+port,
		// The directory belongs to the test: with SELinux enforcing the container would
		// not read its labels, and relabeling it is not wanted.
		"--security-opt", "label=disable",
		"-v", s.tmp+":"+s.tmp+":ro",
		"--entrypoint", "sh", mongoImage+":"+m.version, "-c", mongoKeyScript, "sh",
		"mongod", "--replSet", mongoReplicaSet, "--keyFile", mongoKeyFile, "--bind_ip_all",
		"--port", port, "--nounixsocket")
	begin := time.Now()
	if _, err := commandOutput("podman run "+m.name, cmd); err != nil {
		return 0, err
	}
	started := time.Since(begin)
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	ports, err := commandOutput("podman port "+m.name, podmanCommand(ctx, s.podman, "port",
		m.name))
	if err != nil {
		return 0, err
	}
	if err := checkMongoPorts(ports, m.port); err != nil {
		return 0, fmt.Errorf("podman port %s: %w", m.name, err)
	}
	return started, nil
}

// becomePrimary waits until the server of m answers ping, initiates its replica set and
// waits until the server is the writable primary, all within mongoStand.ready. It
// returns how long it took.
func (m *mongoServer) becomePrimary() (time.Duration, error) {
	begin := time.Now()
	deadline := begin.Add(m.stand.ready)
	if err := m.waitPing(deadline); err != nil {
		return 0, err
	}
	if err := m.initiate(deadline); err != nil {
		return 0, err
	}
	return time.Since(begin), nil
}

// waitPing waits until the server of m answers ping or the moment deadline, see
// waitContainerUntil.
func (m *mongoServer) waitPing(deadline time.Time) error {
	return waitContainerUntil(m.stand.podman, m.name, deadline, m.stand.ready,
		func(ctx context.Context) error {
			_, err := commandOutput("ping of "+m.name, m.command(ctx, nil, "mongosh",
				"--quiet", "--norc", m.localURI(), "--eval",
				"quit(db.runCommand({ping: 1}).ok === 1 ? 0 : 1)"))
			return err
		}, m.logs)
}

// initiate initiates the replica set of m through the localhost exception, which works
// only before the first user exists, and waits for the writable primary until deadline.
func (m *mongoServer) initiate(deadline time.Time) error {
	member, err := json.Marshal(net.JoinHostPort(loopback, strconv.Itoa(m.port)))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(),
		min(mongoCommandTimeout, time.Until(deadline)))
	defer cancel()
	_, err = commandOutput("rs.initiate of "+m.name, m.command(ctx, nil, "mongosh",
		"--quiet", "--norc", m.localURI(), "--eval",
		fmt.Sprintf(`rs.initiate({_id: %q, members: [{_id: 0, host: %s}]})`,
			mongoReplicaSet, member)))
	if err != nil {
		if time.Now().Before(deadline) {
			return err
		}
		return fmt.Errorf("server of %s is not ready after %s (%v):\n%s", m.name,
			m.stand.ready, err, m.logs())
	}
	return waitContainerUntil(m.stand.podman, m.name, deadline, m.stand.ready,
		func(ctx context.Context) error {
			_, err := commandOutput("hello of "+m.name, m.command(ctx, nil, "mongosh",
				"--quiet", "--norc", m.localURI(), "--eval",
				"quit(db.hello().isWritablePrimary ? 0 : 1)"))
			return err
		}, m.logs)
}

// createUsers creates mongoAdmin with the role root through the localhost exception,
// which closes with the first user, then mongoBackup with the role backup as
// mongoAdmin. The passwords come from the environment of mongosh.
func (m *mongoServer) createUsers() error {
	ctx, cancel := context.WithTimeout(context.Background(), mongoCommandTimeout)
	defer cancel()
	_, err := commandOutput("users of "+m.name, m.command(ctx,
		[]string{mongoPasswordVar + "=" + m.adminPassword, "IT_MONGO_BACKUP=" +
			m.backupPassword}, "mongosh", "--quiet", "--norc", m.localURI(), "--eval",
		fmt.Sprintf(`const admin = db.getSiblingDB("admin");
admin.createUser({user: %q, pwd: process.env.%s, roles: ["root"]});
admin.auth(%[1]q, process.env.%[2]s);
admin.createUser({user: %q, pwd: process.env.IT_MONGO_BACKUP, roles: ["backup"]});`,
			mongoAdmin, mongoPasswordVar, mongoBackup)))
	if err != nil {
		return errors.New(m.redact(err.Error()))
	}
	return nil
}

// localURI returns the connection string of mongosh in the container of m: straight to
// its server without a user, since the replica set has no primary before initiate.
func (m *mongoServer) localURI() string {
	return "mongodb://" + net.JoinHostPort(loopback, strconv.Itoa(m.port)) +
		"/?directConnection=true"
}

// command returns podman exec -i of the program in the container of m. Podman gets only
// the names of the variables env (NAME=value) in its arguments and the values in its
// environment, so no secret is in an argv.
func (m *mongoServer) command(ctx context.Context, env []string, program string,
	args ...string) *exec.Cmd {
	podmanArgs := []string{"exec", "-i"}
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		podmanArgs = append(podmanArgs, "--env", name)
	}
	podmanArgs = append(append(podmanArgs, m.name, program), args...)
	cmd := podmanCommand(ctx, m.stand.podman, podmanArgs...)
	cmd.Env = append(os.Environ(), env...)
	return cmd
}

// password returns the password of the user of m.
func (m *mongoServer) password(user string) string {
	if user == mongoBackup {
		return m.backupPassword
	}
	return m.adminPassword
}

// mongosh runs the script in the container of m after the login of the user and
// returns its trimmed stdout. A failed login or a script that throws is an error. Both
// the output and the error are without the passwords of m.
func (m *mongoServer) mongosh(user, script string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), mongoCommandTimeout)
	defer cancel()
	login := fmt.Sprintf("db.getSiblingDB(\"admin\").auth(%q, process.env.%s);\n", user,
		mongoPasswordVar)
	out, err := commandOutput("mongosh as "+user+" in "+m.name, m.command(ctx,
		[]string{mongoPasswordVar + "=" + m.password(user)}, "mongosh", "--quiet",
		"--norc", m.localURI(), "--eval", login+script))
	if err != nil {
		return "", errors.New(m.redact(err.Error()))
	}
	return m.redact(out), nil
}

// tool runs the database tool program as mongoAdmin in the container of m. The password
// comes on stdin through --config, not in an argv. stdout of the tool goes to out, or is
// dropped when out is nil.
func (m *mongoServer) tool(out io.Writer, program string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), mongoCommandTimeout)
	defer cancel()
	password, err := json.Marshal(m.adminPassword)
	if err != nil {
		return err
	}
	uri := "mongodb://" + mongoAdmin + "@" + net.JoinHostPort(loopback,
		strconv.Itoa(m.port)) + "/?replicaSet=" + mongoReplicaSet + "&authSource=admin"
	cmd := m.command(ctx, nil, program, append([]string{"--config=/dev/stdin",
		"--uri=" + uri}, args...)...)
	cmd.Stdin = strings.NewReader("password: " + string(password) + "\n")
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = out, &stderr
	if err := cmd.Run(); err != nil {
		return errors.New(m.redact(fmt.Sprintf("%s in %s: %v: %s", program, m.name, err,
			bytes.TrimSpace(stderr.Bytes()))))
	}
	return nil
}

// mongorestore runs mongorestore in the container of m, see tool.
func (m *mongoServer) mongorestore(args ...string) error {
	return m.tool(nil, "mongorestore", args...)
}

// mongoimport runs mongoimport in the container of m, see tool.
func (m *mongoServer) mongoimport(args ...string) error {
	return m.tool(nil, "mongoimport", args...)
}

// fill creates the database db with the collections of counts, each with that many
// documents; 0 gives an empty collection. They go to mongosh as an array, since
// __proto__ is not a plain key of a JavaScript object.
func (m *mongoServer) fill(t *testing.T, db string, counts map[string]int) {
	t.Helper()
	collections := make([]mongoCount, 0, len(counts))
	for _, name := range slices.Sorted(maps.Keys(counts)) {
		collections = append(collections,
			mongoCount{Name: name, Count: int64(counts[name])})
	}
	spec, err := json.Marshal(collections)
	must(t, err)
	name, err := json.Marshal(db)
	must(t, err)
	_, err = m.mongosh(mongoAdmin, fmt.Sprintf(`const d = db.getSiblingDB(%s);
for (const {name, count} of %s) {
	d.createCollection(name);
	for (let first = 1; first <= count; first += %d) {
		const size = Math.min(%[3]d, count - first + 1);
		d.getCollection(name).insertMany(Array.from({length: size},
			(_, i) => ({_id: first + i, payload: String(first + i).repeat(3)})));
	}
}`, name, spec, mongoBatch))
	must(t, err)
}

// counts returns the number of documents of every collection of the database db by its
// name, except system.profile, system.views and system.buckets.* that the server keeps.
// A user collection such as system.js is counted.
func (m *mongoServer) counts(t *testing.T, db string) map[string]int64 {
	t.Helper()
	name, err := json.Marshal(db)
	must(t, err)
	out, err := m.mongosh(mongoAdmin, fmt.Sprintf(`const d = db.getSiblingDB(%s);
const serverOwned = /^system\.(profile|views|buckets\..*)$/;
const counts = [];
for (const c of d.getCollectionInfos({type: "collection"}, {nameOnly: true})) {
	if (!serverOwned.test(c.name)) {
		counts.push({name: c.name, count: d.getCollection(c.name).countDocuments({})});
	}
}
print(EJSON.stringify(counts));`, name))
	must(t, err)
	counts, err := parseMongoCounts(out)
	if err != nil {
		t.Fatalf("counts of %s in %s: %v", db, m.name, err)
	}
	return counts
}

// probePublished sends hello to the port that the container of m publishes on the
// loopback of the host and checks that the server answers as the writable primary at
// the address of its member.
func (m *mongoServer) probePublished() error {
	return probePort(m.name, m.port, func(conn net.Conn) error {
		if _, err := conn.Write(mongoHello); err != nil {
			return err
		}
		reply, err := readMongoReply(conn)
		if err != nil {
			return err
		}
		return checkMongoHello(reply, net.JoinHostPort(loopback, strconv.Itoa(m.port)))
	})
}

// logs returns the last logLines lines of the log of the container of m without the
// passwords of its users, see containerLogs.
func (m *mongoServer) logs() string {
	return containerLogs(m.stand.podman, m.name, m.adminPassword, m.backupPassword)
}

// redact returns s without the passwords of m.
func (m *mongoServer) redact(s string) string {
	return redactSecrets(s, m.adminPassword, m.backupPassword)
}

// discard removes the container of m with its anonymous volumes; only a podman that
// reports success counts as the removal.
func (m *mongoServer) discard() error {
	if err := removeContainer(m.stand.podman, m.name); err != nil {
		return err
	}
	m.removed = true
	return nil
}

// remove discards the container of m unless it is gone, and prints the end of its log
// once if the test has failed. A failed removal fails the test; the next call retries.
func (m *mongoServer) remove(t *testing.T) {
	t.Helper()
	if m.removed {
		return
	}
	if t.Failed() && !m.logged {
		m.logged = true
		t.Logf("end of the log of %s:\n%s", m.name, m.logs())
	}
	if err := m.discard(); err != nil {
		t.Errorf("%v", err)
	}
}

// portBusy reports whether err of podman run says that the published port is taken: the
// port was free when freePort picked it, but another process has bound it since.
func portBusy(err error) bool {
	return err != nil &&
		strings.Contains(strings.ToLower(err.Error()), "address already in use")
}

// parseMongoVersions returns the versions of a list separated by white space, each a
// major and a minor version such as 7.0; a major version under mongoMinMajor, a
// repeated version and an empty list are errors.
func parseMongoVersions(list string) ([]string, error) {
	var versions []string
	for field := range strings.FieldsSeq(list) {
		match := mongoVersionPattern.FindStringSubmatch(field)
		if match == nil {
			return nil, fmt.Errorf("version %q is not <major>.<minor> of decimal numbers "+
				"without leading zeros", field)
		}
		if major, err := strconv.Atoi(match[1]); err != nil || major < mongoMinMajor {
			return nil, fmt.Errorf("version %q is older than %d.0", field, mongoMinMajor)
		}
		if slices.Contains(versions, field) {
			return nil, fmt.Errorf("version %q is repeated", field)
		}
		versions = append(versions, field)
	}
	if len(versions) == 0 {
		return nil, errors.New("no versions")
	}
	return versions, nil
}

// checkMongoPorts returns the error for an output of podman port with a line other
// than the port on loopback, or without lines.
func checkMongoPorts(out string, port int) error {
	want := net.JoinHostPort(loopback, strconv.Itoa(port))
	lines := 0
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// A line is such as "27017/tcp -> <loopback>:27017" without the port argument.
		_, address, found := strings.Cut(line, " -> ")
		if !found {
			address = line
		}
		if address != want {
			return fmt.Errorf("published %q, want only %s", line, want)
		}
		lines++
	}
	if lines == 0 {
		return errors.New("no published port")
	}
	return nil
}

// readMongoReply reads one message of the wire protocol from r: its length first, up
// to mongoReplyMax.
func readMongoReply(r io.Reader) ([]byte, error) {
	head := make([]byte, 4)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil, fmt.Errorf("no reply to hello: %w", err)
	}
	length := int(binary.LittleEndian.Uint32(head))
	if length < 21 || length > mongoReplyMax {
		return nil, fmt.Errorf("reply to hello of %d bytes", length)
	}
	reply := make([]byte, length)
	copy(reply, head)
	if _, err := io.ReadFull(r, reply[4:]); err != nil {
		return nil, fmt.Errorf("reply to hello: %w", err)
	}
	return reply, nil
}

// checkMongoHello returns the error for a reply to mongoHello that is not OP_MSG to the
// request 1, or whose body does not say isWritablePrimary: true and the member address
// me.
func checkMongoHello(reply []byte, me string) error {
	if len(reply) < 21 {
		return fmt.Errorf("reply to hello of %d bytes", len(reply))
	}
	if code := binary.LittleEndian.Uint32(reply[12:16]); code != mongoOpMsg {
		return fmt.Errorf("reply to hello with the code %d", code)
	}
	if to := binary.LittleEndian.Uint32(reply[8:12]); to != 1 {
		return fmt.Errorf("reply to the request %d instead of hello", to)
	}
	body := reply[21:]
	if !bytes.Contains(body, mongoWritablePrimary) {
		return errors.New("the server is not the writable primary")
	}
	if !bytes.Contains(body, bsonString("me", me)) {
		return fmt.Errorf("the member is not %s", me)
	}
	return nil
}

// bsonString returns the element of BSON with the name and the string value.
func bsonString(name, value string) []byte {
	element := append([]byte{0x02}, name...)
	element = append(element, 0)
	element = binary.LittleEndian.AppendUint32(element, uint32(len(value)+1))
	element = append(element, value...)
	return append(element, 0)
}

// parseMongoCounts returns the counts of the output of counts, an array of JSON of
// mongoCount, by the name of the collection; a repeated name is an error.
func parseMongoCounts(out string) (map[string]int64, error) {
	var list []mongoCount
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("output %q: %w", out, err)
	}
	if list == nil {
		return nil, fmt.Errorf("output %q is not an array", out)
	}
	counts := make(map[string]int64, len(list))
	for _, c := range list {
		if _, found := counts[c.Name]; found {
			return nil, fmt.Errorf("output %q repeats the collection %q", out, c.Name)
		}
		counts[c.Name] = c.Count
	}
	return counts, nil
}
