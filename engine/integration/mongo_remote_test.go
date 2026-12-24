//go:build integration && linux

package integration

// cspell:ignore duplicacy mongorestore nreturned getmore sshd dbpath wtimeout opid
// cspell:ignore nsFrom nsTo norc CLOEXEC Getsockname Sockaddr

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// TestMongoRemote checks the binary, including discovery through SSH and writes
// during each kind of whole-server dump. Only restored revisions feed the loaders.
func TestMongoRemote(t *testing.T) {
	stand := newMongoStand(t)
	// The client image need not have the host's dynamic loader.
	if os.Getenv("MEGA_DOUB_BIN") == "" {
		t.Setenv("CGO_ENABLED", "0")
	}
	bin := megaDoubBinary(t)
	patched := duplicacyCLI{name: "patched", bin: requireEnv(t, "MEGA_DOUB_IT_PATCHED")}
	sshd, keygen := sshdProgram(t), requireProgram(t, "ssh-keygen")
	for _, v := range stand.versions {
		t.Run("mongo"+v, func(t *testing.T) {
			t.Parallel()
			r := mongoRemote{bin: bin, patched: patched}
			t.Run("ssh", func(t *testing.T) {
				s := newMongoDumpsScenario(t, stand, v, bin, patched)
				r.server, r.ssh = s.server, startSSHD(t, sshd, keygen)
				r.isolated(t, s.megaScenario)
				s.configure(t, s.dumpTargets(r.ssh))
				s.wait(t, s.start(t, "init"), 0)
				s.checkSkipped(t, s.backup(t, 1))
				r.channels(t)
				root := s.restore(t, 1)
				s.checkFiles(t, root)
				s.load(t, root)
				t.Run("unreachable", func(t *testing.T) {
					r.ssh = startSSHD(t, sshd, keygen)
					r.readItems(t, true)
				})
			})
			t.Run("secondary", func(t *testing.T) {
				set := *stand
				set.triple = true
				r.server, r.ssh = set.start(t, v), startSSHD(t, sshd, keygen)
				r.readItems(t, false)
			})
			for _, archive := range []bool{false, true} {
				t.Run(fmt.Sprintf("oplog/archive=%t", archive), func(t *testing.T) {
					one := *stand
					one.gate = true
					r.server = one.start(t, v)
					r.replay(t, archive)
				})
			}
		})
	}
}

func (r mongoRemote) scenario(t *testing.T) *megaScenario {
	t.Helper()
	m := r.server
	return newMegaScenario(t, "remote", r.bin, r.patched,
		[]string{mongoDumpsPasswordVariable + "=" + m.backupPassword},
		[]string{m.adminPassword, m.backupPassword})
}

// The only seed of the three-member set is its primary. A direct dial or a fallback
// to the seed cannot pass both the isolation and profile checks.
func (r mongoRemote) readItems(t *testing.T, down bool) {
	t.Helper()
	m := r.server
	seed := `const d = db.getSiblingDB('proof');
d.items.insertMany(Array.from({length:128}, (_,i) => ({_id:i, value:'item-'+i})),
	{writeConcern:{w:%d, wtimeout:60000}});`
	want, members := 0, 3
	var b strings.Builder
	b.WriteString("targets:\n")
	s := r.scenario(t)
	if down {
		want, members = 1, 1
		s.closedTarget(t, &b)
	} else {
		r.isolated(t, s)
	}
	_, err := m.mongosh(mongoAdmin, fmt.Sprintf(seed, members))
	must(t, err)
	mongoSSHTarget(&b, r.ssh)
	// editorconfig-checker-disable
	fmt.Fprintf(&b, `      - id: good
        type: mongodb
        hosts: ['%s:%d']
        through: tunnel
        user: %s
        password: 'env:%s'
        databases_include: ['proof']
`, loopback, m.port, mongoBackup, mongoDumpsPasswordVariable)
	// editorconfig-checker-enable
	if !down {
		b.WriteString("        replica_set: rs0\n        read_preference: secondary\n")
	}
	s.configure(t, b.String())
	s.wait(t, s.start(t, "init"), 0)
	if !down {
		m.profile(t, true)
	}
	recs, rev := s.finishBackup(t, s.start(t, "backup"), want)
	wantRecord(t, recs, "source completed", map[string]string{
		"target": "loop", "source": "good"})
	r.channels(t)
	if down {
		failed := recs.find("source failed", map[string]string{
			"target": "here", "source": "bad"})
		if len(failed) != 1 || len(recs.find("source failed", nil)) != 1 {
			t.Fatal("expected only here/bad to fail")
		}
		msg, _ := failed[0]["error"].(string)
		for _, part := range []string{"mongo connect", "through direct", "server selection"} {
			if !strings.Contains(msg, part) {
				t.Fatalf("connection failure lacks %q: %s", part, s.redact(msg))
			}
		}
	} else {
		m.profile(t, false)
	}
	if rev != 1 {
		t.Fatalf("revision %d, want 1", rev)
	}
	root := s.restore(t, rev)
	bad := filepath.Join(root, "here", "bad")
	if entries, err := os.ReadDir(bad); len(entries) != 0 ||
		err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected bad source contents: %v, %v", entries, err)
	}
	must(t, m.mongorestore("--dir="+filepath.Join(root, "loop", "good"),
		"--nsFrom=proof.*", "--nsTo=loaded.*", "--stopOnError"))
	_, err = m.mongosh(mongoAdmin, `const d = db.getSiblingDB('loaded');
const items = d.items.find().sort({_id:1}).toArray();
if (items.length !== 128 || items.some((x,i) => x._id !== i || x.value !== 'item-'+i))
	throw Error('restored items differ');`)
	must(t, err)
}

func (s *megaScenario) closedTarget(t *testing.T, b *strings.Builder) {
	t.Helper()
	// Bind without listening so no other process can take the port during backup.
	flags := syscall.SOCK_STREAM | syscall.SOCK_CLOEXEC
	fd, err := syscall.Socket(syscall.AF_INET, flags, 0)
	must(t, err)
	t.Cleanup(func() { must(t, syscall.Close(fd)) })
	ip := [4]byte(net.ParseIP(loopback).To4())
	must(t, syscall.Bind(fd, &syscall.SockaddrInet4{Addr: ip}))
	bound, err := syscall.Getsockname(fd)
	must(t, err)
	local, ok := bound.(*syscall.SockaddrInet4)
	if !ok || local.Port == 0 {
		t.Fatalf("unexpected bound address: %v", bound)
	}
	addr := net.JoinHostPort(loopback, strconv.Itoa(local.Port))
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err == nil {
		must(t, conn.Close())
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("expected a closed port at %s: %v", addr, err)
	}
	secret := rand.Text()
	password := secret + "@/"
	user := url.UserPassword(mongoBackup, password)
	uri := "mongodb://" + user.String() + "@" + addr + "/?serverSelectionTimeoutMS=3000"
	s.env = append(s.env, "IT_CLOSED="+uri)
	s.secrets = append(s.secrets, password, url.QueryEscape(password), uri, secret)
	// editorconfig-checker-disable
	b.WriteString(`  - name: here
    transport: local
    sources:
      - id: bad
        type: mongodb
        through: direct
        uri: 'env:IT_CLOSED'
`)
	// editorconfig-checker-enable
}

// Choose the roles after creating the profile collection. Neither names nor creation
// order predict the order in which the server lists its collections.
const mongoGateSetup = `const d = db.getSiblingDB('proof');
for (const name of ['left','right']) d.getCollection(name).insertOne({_id:'base'});
if (d.setProfilingLevel(2).ok !== 1) throw Error('profile');
const names = d.getCollectionInfos({type:'collection'}).map(x => x.name)
	.filter(x => x === 'left' || x === 'right');
if (names.length !== 2) throw Error('collection list');
const gate = db.adminCommand({configureFailPoint:'failCommand', mode:{times:1},
	data:{failCommands:['find'], namespace:'proof.'+names[1], appName:%q,
		blockConnection:true, blockTimeMS:20000}});
if (gate.ok !== 1) throw Error('configure gate');
print(JSON.stringify({first:names[0], second:names[1], entered:Number(gate.count)+1}));`

const mongoGateWrite = `const d = db.getSiblingDB('proof');
const first = %q, second = %q, app = %q;
const wait = db.adminCommand({waitForFailPoint:'failCommand', timesEntered:%d,
	maxTimeMS:60000});
if (wait.ok !== 1) throw Error('gate not entered');
const done = d.system.profile.find({op:'query', ns:'proof.'+first, appName:app,
	'command.find':first, nreturned:1}).toArray();
if (done.length !== 1) throw Error('first collection not read before gate');
const active = () => db.getSiblingDB('admin').aggregate([
	{$currentOp:{allUsers:true, localOps:true}},
	{$match:{'command.find':second, 'command.$db':'proof', appName:app}}
]).toArray();
const before = active();
if (before.length !== 1 || before[0].opid == null) throw Error('no find before insert');
const result = d.getCollection(first).insertMany(Array.from({length:3},
	(_,i) => ({_id:'mark-'+i, phase:'inside'})), {writeConcern:{w:'majority'}});
const after = active();
if (!result.acknowledged || after.length !== 1 ||
		String(before[0].opid) !== String(after[0].opid)) throw Error('missed gate');`

func (r mongoRemote) replay(t *testing.T, archive bool) {
	t.Helper()
	m := r.server
	s := r.scenario(t)
	// editorconfig-checker-disable
	s.configure(t, fmt.Sprintf(`targets:
  - name: here
    transport: local
    sources:
      - id: full
        type: mongodb
        hosts: ['%s:%d']
        through: direct
        user: %s
        password: 'env:%s'
        replica_set: rs0
        read_preference: primary
        parallel_collections: 1
        oplog: true
        archive: %t
`, loopback, m.port, mongoBackup, mongoDumpsPasswordVariable, archive))
	// editorconfig-checker-enable
	s.wait(t, s.start(t, "init"), 0)
	out, err := m.mongosh(mongoAdmin, fmt.Sprintf(mongoGateSetup, project.Name))
	must(t, err)
	var gate struct {
		First, Second string
		Entered       int
	}
	must(t, json.Unmarshal([]byte(out), &gate))
	run := s.start(t, "backup")
	_, writeErr := m.mongosh(mongoAdmin, fmt.Sprintf(mongoGateWrite, gate.First,
		gate.Second, project.Name, gate.Entered))
	// Always reap the backup, including when a server-side assertion failed.
	if writeErr != nil {
		t.Error(writeErr)
	}
	_, rev := s.finishBackup(t, run, 0)
	if writeErr != nil {
		t.FailNow()
	}
	if rev != 1 {
		t.Fatalf("revision %d, want 1", rev)
	}
	root := filepath.Join(s.restore(t, rev), "here", "full")
	var entries []bson.Raw
	option := "--dir=" + root
	if archive {
		path := filepath.Join(root, "dump.archive")
		option = "--archive=" + path
		entries = archiveOplog(t, path)
	} else {
		entries = readBSON(t, filepath.Join(root, "oplog.bson"))
	}
	found := make(map[string]bool)
	for _, entry := range entries {
		for _, op := range oplogOps(entry) {
			kind, _ := op.Lookup("op").StringValueOK()
			ns, _ := op.Lookup("ns").StringValueOK()
			id, _ := op.Lookup("o", "_id").StringValueOK()
			phase, _ := op.Lookup("o", "phase").StringValueOK()
			if mongoReplayMarker([4]string{kind, ns, id, phase}, "proof."+gate.First) {
				found[id] = true
			}
		}
	}
	if len(found) != 3 {
		t.Fatalf("oplog markers: %v, want all three", found)
	}
	for _, replay := range []bool{false, true} {
		t.Run(fmt.Sprintf("replay=%t", replay), func(t *testing.T) {
			args := []string{option, "--stopOnError"}
			if replay {
				args = append(args, "--oplogReplay")
			}
			c := m.restoreStandalone(t, args)
			verify := fmt.Sprintf(`const d = db.getSiblingDB('proof');
const rows = d.getCollection(%q).find().sort({_id:1}).toArray();
const other = d.getCollection(%q).find().toArray();
if (other.length !== 1 || other[0]._id !== 'base' || rows.length !== (%t ? 4 : 1) ||
		rows[0]._id !== 'base' || rows.slice(1).some((x,i) =>
			x._id !== 'mark-'+i || x.phase !== 'inside')) throw Error('replay mismatch');`,
				gate.First, gate.Second, replay)
			ctx, cancel := context.WithTimeout(context.Background(), mongoCommandTimeout)
			defer cancel()
			_, err := commandOutput("verify replay", c.command(ctx, nil, "mongosh",
				"--quiet", "--norc", c.localURI(), "--eval", verify))
			must(t, err)
		})
	}
}

// Replay restores admin too, so both controls need an empty, private server without
// the credentials of a preexisting administrator.
func (m *mongoServer) restoreStandalone(t *testing.T, args []string) *mongoServer {
	t.Helper()
	tmp := m.stand.tmp
	c := m.auxiliary(t, []string{"--network=pasta", "-v", tmp + ":" + tmp + ":ro",
		mongoImage + ":" + m.version, "mongod", "--bind_ip", loopback})
	must(t, c.waitPing(time.Now().Add(c.stand.ready)))
	ctx, cancel := context.WithTimeout(context.Background(), mongoCommandTimeout)
	defer cancel()
	_, err := commandOutput("load revision", c.command(ctx, nil, "mongorestore", args...))
	must(t, err)
	return c
}

func Test_mongoProfileOK(t *testing.T) {
	type args struct {
		hits     [3]int
		returned [3]int
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{"first", args{[3]int{0, 1, 0}, [3]int{0, 1, 0}}, true},
		{"second", args{[3]int{0, 0, 1}, [3]int{0, 0, 101}}, true},
		{"primary", args{[3]int{1, 1, 0}, [3]int{0, 5, 0}}, false},
		{"empty", args{hits: [3]int{0, 1, 0}}, false},
		{"missing", args{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mongoProfileOK(tt.args.hits, tt.args.returned); got != tt.want {
				t.Errorf("mongoProfileOK() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_mongoMemberPorts(t *testing.T) {
	type args struct {
		ports [3]int
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{"ok", args{[3]int{1, 2, 65535}}, true},
		{"zero", args{[3]int{0, 2, 3}}, false},
		{"large", args{[3]int{1, 65536, 3}}, false},
		{"same", args{[3]int{5, 3, 5}}, false},
		{"two", args{[3]int{5, 3, 3}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mongoMemberPorts(tt.args.ports); got != tt.want {
				t.Errorf("mongoMemberPorts() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_mongoReplayMarker(t *testing.T) {
	type args struct {
		fields    [4]string
		namespace string
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{"insert", args{[4]string{"i", "a.b", "mark-1", "inside"}, "a.b"}, true},
		{"update", args{[4]string{"u", "a.b", "mark-1", "inside"}, "a.b"}, false},
		{"other", args{[4]string{"i", "a.c", "mark-2", "inside"}, "a.b"}, false},
		{"phase", args{[4]string{"i", "a.b", "mark-0", "after"}, "a.b"}, false},
		{"id", args{[4]string{"i", "a.b", "mark-3", "inside"}, "a.b"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mongoReplayMarker(tt.args.fields, tt.args.namespace); got != tt.want {
				t.Errorf("mongoReplayMarker() = %v, want %v", got, tt.want)
			}
		})
	}
}
