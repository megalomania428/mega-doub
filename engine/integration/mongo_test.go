//go:build integration && linux

package integration

// cspell:ignore ejson esac jsonl mongoimport subtests база коллекция копия

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// mongoStandDatabase is the database of TestMongoStand, with letters outside ASCII in
// its name; a name of a database of MongoDB cannot have a space.
const mongoStandDatabase = "it_база"

// mongoStandCounts are the collections of mongoStandDatabase with their numbers of
// documents: more than one batch of fill, odd names, an empty collection and the user
// collection system.js.
var mongoStandCounts = map[string]int{"коллекция 1": 1500, "c2": 7, "__proto__": 2,
	"empty": 0, "system.js": 3}

// TestMongoStand runs a server of every version in parallel: start, the rights of the
// user backup, fill, mongoimport, mongodump, mongorestore into another database and the
// removal. Times go into the summary.
func TestMongoStand(t *testing.T) {
	s := newMongoStand(t)
	s.timings = &serverTimings[string]{slowest: map[string]serverTiming{}}
	summary := os.Getenv("MEGA_DOUB_IT_SUMMARY")
	// A cleanup of the test runs after its parallel subtests have ended.
	t.Cleanup(func() {
		writeSummary(t, summary, summaryLine("mongo servers", "mongo", s.versions,
			s.timings.times()))
	})
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			t.Parallel()
			testMongoStand(t, s, version)
		})
	}
}

// testMongoStand checks a server of the version, see TestMongoStand.
func testMongoStand(t *testing.T, s *mongoStand, version string) {
	m := s.start(t, version)
	m.fill(t, mongoStandDatabase, mongoStandCounts)
	want := map[string]int64{}
	for name, count := range mongoStandCounts {
		want[name] = int64(count)
	}
	if got := m.counts(t, mongoStandDatabase); !maps.Equal(got, want) {
		t.Errorf("counts() = %v, want %v", got, want)
	}
	testMongoBackupUser(t, m)
	dir := t.TempDir()
	imported := filepath.Join(dir, "import.jsonl")
	must(t, os.WriteFile(imported, []byte("{\"n\": 1}\n{\"n\": 2}\n{\"n\": 3}\n"), 0o600))
	if err := m.mongoimport("--db", mongoStandDatabase, "--collection", "imported",
		"--file", imported); err != nil {
		t.Fatal(err)
	}
	want["imported"] = 3
	if got := m.counts(t, mongoStandDatabase); !maps.Equal(got, want) {
		t.Errorf("counts() after mongoimport = %v, want %v", got, want)
	}
	// The temporary directory is read-only in the container: the archive comes on
	// stdout of podman exec, and the test writes it.
	archive := filepath.Join(dir, "dump.archive")
	f, err := os.OpenFile(archive, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	must(t, err)
	err = m.tool(f, "mongodump", "--db", mongoStandDatabase, "--archive")
	must(t, f.Close())
	if err != nil {
		t.Fatal(err)
	}
	restored := "it_копия"
	if err := m.mongorestore("--archive="+archive, "--nsFrom",
		mongoStandDatabase+".*", "--nsTo", restored+".*"); err != nil {
		t.Fatal(err)
	}
	if got := m.counts(t, restored); !maps.Equal(got, want) {
		t.Errorf("counts() of the restored database = %v, want %v", got, want)
	}
	m.remove(t)
	exists, err := containerExists(s.podman, m.name)
	if err != nil {
		t.Errorf("removal of %s: %v", m.name, err)
	} else if exists {
		t.Errorf("container %s exists after its removal", m.name)
	}
}

// testMongoBackupUser checks that mongoBackup lists the databases and counts the
// documents, but cannot write.
func testMongoBackupUser(t *testing.T, m *mongoServer) {
	t.Helper()
	out, err := m.mongosh(mongoBackup, `print(EJSON.stringify(
	db.adminCommand({listDatabases: 1, nameOnly: true}).databases.map(d => d.name)));`)
	if err != nil || !strings.Contains(out, `"`+mongoStandDatabase+`"`) {
		t.Errorf("databases of %s = %q, %v, want %s among them", mongoBackup, out, err,
			mongoStandDatabase)
	}
	out, err = m.mongosh(mongoBackup, `print(db.getSiblingDB("`+mongoStandDatabase+
		`").getCollection("c2").countDocuments({}));`)
	if err != nil || out != "7" {
		t.Errorf("count of %s = %q, %v, want 7", mongoBackup, out, err)
	}
	_, err = m.mongosh(mongoBackup, `db.getSiblingDB("`+mongoStandDatabase+
		`").getCollection("c2").insertOne({_id: 0});`)
	if err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Errorf("insert of %s: %v, want not authorized", mongoBackup, err)
	}
}

func Test_parseMongoVersions(t *testing.T) {
	type args struct {
		list string
	}
	tests := []struct {
		name    string
		args    args
		want    []string
		wantErr bool
	}{
		{
			name: "default",
			args: args{list: mongoVersionsDefault},
			want: []string{"7.0", "8.0"},
		},
		{
			name: "any white space",
			args: args{list: " 8.0\t7.0\n"},
			want: []string{"8.0", "7.0"},
		},
		{
			name:    "empty",
			args:    args{list: " "},
			wantErr: true,
		},
		{
			name:    "major only",
			args:    args{list: "7.0 8"},
			wantErr: true,
		},
		{
			name:    "patch version",
			args:    args{list: "7.0.50"},
			wantErr: true,
		},
		{
			name:    "sign",
			args:    args{list: "+8.0"},
			wantErr: true,
		},
		{
			name:    "leading zero in major",
			args:    args{list: "07.0"},
			wantErr: true,
		},
		{
			name:    "leading zero in minor",
			args:    args{list: "7.00"},
			wantErr: true,
		},
		{
			name:    "older than 7",
			args:    args{list: "6.0 7.0"},
			wantErr: true,
		},
		{
			name:    "repeated",
			args:    args{list: "7.0 8.0 7.0"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseMongoVersions(tt.args.list)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseMongoVersions() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseMongoVersions() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_portBusy(t *testing.T) {
	type args struct {
		err error
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "published port taken",
			args: args{err: errors.New("podman run c: exit status 126: Error: pasta " +
				"failed with exit code 1:\nFailed to bind port 39891 (Address already " +
				"in use) for option '-t 127.0.0.1/39891-39891:39891-39891'")},
			want: true,
		},
		{
			name: "other case",
			args: args{err: errors.New("podman run c: ADDRESS ALREADY IN USE")},
			want: true,
		},
		{
			name: "missing image",
			args: args{err: errors.New("podman run c: exit status 125: Error: " +
				"initializing source docker://mirror.gcr.io/library/mongo:7.0: manifest unknown")},
		},
		{
			name: "empty text",
			args: args{err: errors.New("")},
		},
		{
			name: "no error",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := portBusy(tt.args.err); got != tt.want {
				t.Errorf("portBusy() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_checkMongoPorts(t *testing.T) {
	type args struct {
		out  string
		port int
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "loopback",
			args: args{out: "41234/tcp -> " + loopback + ":41234\n", port: 41234},
		},
		{
			name: "address only",
			args: args{out: loopback + ":41234", port: 41234},
		},
		{
			name:    "no lines",
			args:    args{out: "\n", port: 41234},
			wantErr: true,
		},
		{
			name: "all addresses",
			args: args{out: "41234/tcp -> " + loopback + ":41234\n41234/tcp -> 0.0.0.0:41234\n",
				port: 41234},
			wantErr: true,
		},
		{
			name:    "other port",
			args:    args{out: "27017/tcp -> " + loopback + ":41235\n", port: 41234},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := checkMongoPorts(tt.args.out, tt.args.port); (err != nil) != tt.wantErr {
				t.Errorf("checkMongoPorts() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// mongoReply returns a reply OP_MSG to the request to with the body.
func mongoReply(to uint32, code uint32, body []byte) []byte {
	reply := binary.LittleEndian.AppendUint32(nil, uint32(21+len(body)))
	reply = binary.LittleEndian.AppendUint32(reply, 7)
	reply = binary.LittleEndian.AppendUint32(reply, to)
	reply = binary.LittleEndian.AppendUint32(reply, code)
	reply = binary.LittleEndian.AppendUint32(reply, 0)
	reply = append(reply, 0)
	return append(reply, body...)
}

func Test_checkMongoHello(t *testing.T) {
	me := loopback + ":41234"
	primary := slices.Concat(mongoWritablePrimary, bsonString("me", me))
	type args struct {
		reply []byte
		me    string
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "writable primary",
			args: args{reply: mongoReply(1, mongoOpMsg, primary), me: me},
		},
		{
			name:    "short",
			args:    args{reply: mongoReply(1, mongoOpMsg, nil)[:20], me: me},
			wantErr: true,
		},
		{
			name:    "other code",
			args:    args{reply: mongoReply(1, 1, primary), me: me},
			wantErr: true,
		},
		{
			name:    "other request",
			args:    args{reply: mongoReply(2, mongoOpMsg, primary), me: me},
			wantErr: true,
		},
		{
			name: "secondary",
			args: args{reply: mongoReply(1, mongoOpMsg, slices.Concat(
				[]byte("\x08isWritablePrimary\x00\x00"), bsonString("me", me))), me: me},
			wantErr: true,
		},
		{
			name:    "other member",
			args:    args{reply: mongoReply(1, mongoOpMsg, primary), me: loopback + ":27017"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := checkMongoHello(tt.args.reply, tt.args.me); (err != nil) != tt.wantErr {
				t.Errorf("checkMongoHello() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func Test_readMongoReply(t *testing.T) {
	whole := mongoReply(1, mongoOpMsg, []byte("body"))
	type args struct {
		r []byte
	}
	tests := []struct {
		name    string
		args    args
		want    []byte
		wantErr bool
	}{
		{
			name: "one message",
			args: args{r: append(slices.Clone(whole), "next"...)},
			want: whole,
		},
		{
			name:    "cut",
			args:    args{r: whole[:len(whole)-1]},
			wantErr: true,
		},
		{
			name:    "too short a length",
			args:    args{r: []byte{20, 0, 0, 0}},
			wantErr: true,
		},
		{
			name:    "too long a length",
			args:    args{r: binary.LittleEndian.AppendUint32(nil, mongoReplyMax+1)},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readMongoReply(bytes.NewReader(tt.args.r))
			if (err != nil) != tt.wantErr {
				t.Errorf("readMongoReply() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !bytes.Equal(got, tt.want) {
				t.Errorf("readMongoReply() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_parseMongoCounts(t *testing.T) {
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
			name: "counts",
			args: args{out: `[{"name":"c2","count":7},{"name":"коллекция 1","count":1500},` +
				`{"name":"__proto__","count":0}]`},
			want: map[string]int64{"c2": 7, "коллекция 1": 1500, "__proto__": 0},
		},
		{
			name: "no collections",
			args: args{out: `[]`},
			want: map[string]int64{},
		},
		{
			name:    "repeated",
			args:    args{out: `[{"name":"c2","count":7},{"name":"c2","count":1}]`},
			wantErr: true,
		},
		{
			name:    "null",
			args:    args{out: `null`},
			wantErr: true,
		},
		{
			name:    "not a number",
			args:    args{out: `[{"name":"c2","count":"7"}]`},
			wantErr: true,
		},
		{
			name:    "noise",
			args:    args{out: "warning\n[]"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseMongoCounts(tt.args.out)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseMongoCounts() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseMongoCounts() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_mongoServer_command(t *testing.T) {
	m := &mongoServer{stand: &mongoStand{podman: "/usr/bin/podman"}, name: "c"}
	type args struct {
		env     []string
		program string
		args    []string
	}
	tests := []struct {
		name     string
		args     args
		wantArgs []string
		wantEnv  []string
	}{
		{
			name:     "no variables",
			args:     args{program: "mongosh", args: []string{"--quiet"}},
			wantArgs: []string{"/usr/bin/podman", "exec", "-i", "c", "mongosh", "--quiet"},
		},
		{
			name: "variables by name",
			args: args{env: []string{"A=secret one", "B=x=y"}, program: "mongosh",
				args: []string{"--eval", "1"}},
			wantArgs: []string{"/usr/bin/podman", "exec", "-i", "--env", "A", "--env", "B",
				"c", "mongosh", "--eval", "1"},
			wantEnv: []string{"A=secret one", "B=x=y"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := m.command(context.Background(), tt.args.env, tt.args.program,
				tt.args.args...)
			if !reflect.DeepEqual(got.Args, tt.wantArgs) {
				t.Errorf("command().Args = %q, want %q", got.Args, tt.wantArgs)
			}
			if env := got.Env[len(got.Env)-len(tt.wantEnv):]; !slices.Equal(env,
				tt.wantEnv) && len(tt.wantEnv) > 0 {
				t.Errorf("command().Env ends with %q, want %q", env, tt.wantEnv)
			}
		})
	}
}

func Test_mongoServer_becomePrimary(t *testing.T) {
	type args struct {
		ping     string
		initiate string
		hello    string
		ready    time.Duration
	}
	hang := "exec sleep 60"
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{
			name: "everything at once",
			args: args{ping: "exit 0", initiate: "exit 0", hello: "exit 0",
				ready: time.Second},
		},
		{
			name: "server never answers ping",
			args: args{ping: "exit 1", initiate: "exit 0", hello: "exit 0",
				ready: 2 * time.Second},
			wantErr: "not ready after 2s:\nthe log of the server",
		},
		{
			name: "ping hangs",
			args: args{ping: hang, initiate: "exit 0", hello: "exit 0",
				ready: 2 * time.Second},
			wantErr: "not ready after 2s",
		},
		{
			name: "rs.initiate hangs",
			args: args{ping: "exit 0", initiate: hang, hello: "exit 0",
				ready: 2 * time.Second},
			wantErr: "not ready after 2s",
		},
		{
			name: "no primary",
			args: args{ping: "exit 0", initiate: "exit 0", hello: "exit 1",
				ready: 2 * time.Second},
			wantErr: "not ready after 2s:\nthe log of the server",
		},
		{
			name: "slow ping and rs.initiate, then no primary",
			args: args{ping: "exec sleep 2", initiate: "exec sleep 2", hello: "exit 1",
				ready: 3 * time.Second},
			wantErr: "not ready after 3s",
		},
		{
			name: "slow ping, rs.initiate hangs",
			args: args{ping: "exec sleep 2", initiate: hang, hello: "exit 0",
				ready: 3 * time.Second},
			wantErr: "not ready after 3s",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			podman := fakeProgram(t, t.TempDir(), "podman", fmt.Sprintf(`case $1 in
inspect) echo true;;
logs) echo 'the log of the server';;
exec) case $9 in
*ping*) %s;;
*rs.initiate*) %s;;
*isWritablePrimary*) %s;;
esac;;
esac`, tt.args.ping, tt.args.initiate, tt.args.hello))
			m := &mongoServer{stand: &mongoStand{podman: podman, ready: tt.args.ready},
				name: "c"}
			begin := time.Now()
			_, err := m.becomePrimary()
			limit := tt.args.ready + 2*time.Second
			if took := time.Since(begin); took > limit {
				t.Errorf("becomePrimary() took %s, want up to %s", took, limit)
			}
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("becomePrimary() error = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("becomePrimary() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}
