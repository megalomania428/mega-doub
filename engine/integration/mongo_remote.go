//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore configdb dbpath keyfile logpath mongod norc nounixsocket userns esac
// cspell:ignore nreturned getmore tcpip sshd duplicacy wtimeout opid

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/executable"
)

// The three servers share a network and key, not data directories. Keep the primary
// in the foreground so the container exits when it dies.
const mongoSetScript = `set -eu
umask 077
head -c 756 /dev/urandom | base64 -w 0 > /data/configdb/keyfile
member() {
	port=$1
	shift
	mkdir "/data/db/$port"
	mongod --replSet rs0 --keyFile /data/configdb/keyfile --bind_ip_all \
		--port "$port" --dbpath "/data/db/$port" --nounixsocket "$@"
}
member "$2" --fork --logpath /data/configdb/b.log
member "$3" --fork --logpath /data/configdb/c.log
member "$1"`

func mongoMemberPorts(ports [3]int) bool {
	for i, p := range ports {
		if p < 1 || p > 65535 {
			return false
		}
		for _, other := range ports[:i] {
			if p == other {
				return false
			}
		}
	}
	return true
}

// A port collision on any publish retries the entire container, not one member.
func (m *mongoServer) setArgs(t *testing.T, args []string) []string {
	t.Helper()
	for range 10 {
		m.members = [3]int{m.port, freePort(t), freePort(t)}
		if mongoMemberPorts(m.members) {
			for _, p := range m.members[1:] {
				args = append(args, "-p", fmt.Sprintf("%s:%d:%d", loopback, p, p))
			}
			return append(args, "--entrypoint", "sh", mongoImage+":"+m.version,
				"-c", mongoSetScript, "sh", strconv.Itoa(m.port),
				strconv.Itoa(m.members[1]), strconv.Itoa(m.members[2]))
		}
	}
	t.Fatal("could not select three distinct ports")
	return nil
}

func (m *mongoServer) memberList() string {
	members := []string{fmt.Sprintf(`{_id:0,host:"%s:%d"}`, loopback, m.port)}
	if m.stand.triple {
		for i, p := range m.members[1:] {
			members = append(members, fmt.Sprintf(`{_id:%d,host:"%s:%d",priority:0}`,
				i+1, loopback, p))
		}
	}
	return strings.Join(members, ",")
}

// A successful create establishes ownership even if start later fails to publish a
// port. A rejected name never gives permission to remove the existing container.
func (m *mongoServer) createAndStart(t *testing.T, args []string) error {
	t.Helper()
	s := m.stand
	create := []string{"create", "--name", m.name, "--label", standLabel,
		"--label", fmt.Sprintf("%s=%d", standLabelPID, s.pid),
		"--label", fmt.Sprintf("%s=%d", standLabelStart, s.startTime),
		"--security-opt", "label=disable"}
	cmd := podmanCommand(context.Background(), s.podman, append(create, args...)...)
	if _, err := commandOutput("create "+m.name, cmd); err != nil {
		return err
	}
	t.Cleanup(func() { m.remove(t) })
	cmd = podmanCommand(context.Background(), s.podman, "start", m.name)
	_, err := commandOutput("start "+m.name, cmd)
	return err
}

func (m *mongoServer) auxiliary(t *testing.T, args []string) *mongoServer {
	t.Helper()
	c := &mongoServer{stand: m.stand, version: m.version, port: 27017,
		name: fmt.Sprintf("%s-mongo%s-%s", standLabel, m.version,
			strings.ToLower(rand.Text()[:10]))}
	fmt.Fprintf(os.Stderr, "%s: starting container for test process %d\n", c.name,
		c.stand.pid)
	must(t, c.createAndStart(t, args))
	return c
}

func mongoSSHTarget(b *strings.Builder, ssh *sshServer) {
	var scenario dumpsScenario
	scenario.sshd = ssh
	scenario.loopTarget(b)
}

func (m *mongoServer) ports() []int {
	if m.stand.triple {
		return m.members[:]
	}
	return []int{m.port}
}

// The probes and the backup run in the same container. A missing shell feature or
// a timeout must not pass for a refused connection.
const mongoProbeScript = `set -eu
export LC_ALL=C
host=$1
shift
probe() {
	timeout 5 bash -c 'exec 3<>/dev/tcp/"$1"/"$2"' bash "$host" "$1"
}
probe "$1"
shift
for port do
	if reason=$(probe "$port" 2>&1); then
		echo "direct access to member $port" >&2
		exit 1
	fi
	case "$reason" in
		*'Connection refused'*) ;;
		*) echo "probe $port: $reason" >&2; exit 1 ;;
	esac
done`

type mongoRemote struct {
	bin     string
	patched duplicacyCLI
	ssh     *sshServer
	server  *mongoServer
}

func (r mongoRemote) isolated(t *testing.T, s *megaScenario) {
	t.Helper()
	m := r.server
	port := strconv.Itoa(r.ssh.port)
	bin, err := filepath.Abs(s.bin)
	must(t, err)
	args := []string{"--network=pasta:--no-map-gw,-T," + port, "--userns=keep-id",
		"-v", s.base.dir + ":" + s.base.dir, "-v", bin + ":/client:ro"}
	for _, path := range []string{r.ssh.clientKey, r.ssh.knownHosts} {
		args = append(args, "-v", path+":"+path+":ro")
	}
	c := m.auxiliary(t, append(args, "--entrypoint", "sleep", mongoImage+":"+m.version,
		"infinity"))
	s.client = c
	probe := []string{"-c", mongoProbeScript, "bash", loopback, port}
	for _, p := range m.ports() {
		probe = append(probe, strconv.Itoa(p))
	}
	ctx, cancel := context.WithTimeout(context.Background(), mongoCommandTimeout)
	defer cancel()
	_, err = commandOutput("isolated TCP probes", c.command(ctx, nil, "bash", probe...))
	must(t, err)
	// Use the same command runner and secret checks as the local scenarios. Podman
	// forwards only named variables, never their values in argv.
	s.bin = filepath.Join(t.TempDir(), "client")
	s.env = append(s.env, "IT_PODMAN="+m.stand.podman, "IT_CLIENT="+c.name)
	script := `#!/bin/sh
exec "$IT_PODMAN" exec -e ` + passwordVariable + ` -e ` + mongoDumpsPasswordVariable +
		` "$IT_CLIENT" /client "$@"
`
	must(t, executable.Write(s.bin, script))
}

// A monitoring connection to a secondary is not a read of the collection.
func mongoProfileOK(hits [3]int, returned [3]int) bool {
	return hits[0] == 0 && returned[0] == 0 &&
		(hits[1] > 0 && returned[1] > 0 || hits[2] > 0 && returned[2] > 0)
}

const mongoProfileScript = `
const d = db.getSiblingDB('proof');
const h = db.hello();
const primary = %t;
if (h.me !== %q || h.primary !== %q || h.isWritablePrimary !== primary ||
		h.secondary !== !primary || h.setName !== 'rs0') throw Error('unexpected role');
db.getMongo().setReadPref(primary ? 'primary' : 'secondary');
const filter = {op:'query', ns:'proof.items', 'command.find':'items', appName:%q};
if (%t) {
	if (d.items.countDocuments({}) !== 128) throw Error('replication');
	if (d.runCommand({profile:2, filter}).ok !== 1) throw Error('profile');
}
const status = d.getProfilingStatus();
if (status.was !== 2 || !status.filter) throw Error('profiling is off');
const reads = d.system.profile.find(filter).toArray();
print(JSON.stringify([reads.length, reads.reduce((n, r) => n + r.nreturned, 0)]));`

func (m *mongoServer) profile(t *testing.T, start bool) {
	t.Helper()
	var hits, returned [3]int
	for i, p := range m.members {
		member := *m
		member.port = p
		script := fmt.Sprintf(mongoProfileScript, i == 0, fmt.Sprintf("%s:%d", loopback, p),
			fmt.Sprintf("%s:%d", loopback, m.port), project.Name, start)
		out, err := member.mongosh(mongoAdmin, script)
		must(t, err)
		var pair []int
		must(t, json.Unmarshal([]byte(out), &pair))
		if len(pair) != 2 || start && (pair[0] != 0 || pair[1] != 0) {
			t.Fatalf("unexpected profile on %d: %s", p, out)
		}
		hits[i], returned[i] = pair[0], pair[1]
	}
	if !start && !mongoProfileOK(hits, returned) {
		t.Fatalf("find counts %v and returned %v, want reads only from secondaries",
			hits, returned)
	}
}

func (r mongoRemote) channels(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(r.ssh.log)
	must(t, err)
	for _, p := range r.server.ports() {
		target := net.JoinHostPort(loopback, strconv.Itoa(p))
		for _, problem := range channelProblems(string(data), tcpipRequest,
			strings.Replace(target, ":", " port ", 1), 1) {
			t.Error(problem)
		}
	}
}

// A marker in the regular BSON collection alone is not evidence of replay.
func mongoReplayMarker(fields [4]string, namespace string) bool {
	return fields[0] == "i" && fields[1] == namespace && fields[3] == "inside" &&
		(fields[2] == "mark-0" || fields[2] == "mark-1" || fields[2] == "mark-2")
}
