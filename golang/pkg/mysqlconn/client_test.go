// cspell:ignore esac mariadb mysqlconn mysqld SCHEMATA ubu

package mysqlconn_test

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// testSocket is the socket of the fields of the client tests.
const testSocket = "/run/mysqld/test.sock"

// databasesQuery and versionQuery are the queries of the schemas and of the version
// that the client runs.
const (
	databasesQuery = "SELECT HEX(SCHEMA_NAME) FROM information_schema.SCHEMATA " +
		"ORDER BY HEX(SCHEMA_NAME) LIMIT 18446744073709551615"
	versionQuery = "SELECT VERSION() LIMIT 18446744073709551615"
)

// socketArgs are the arguments of the address of testSocket.
var socketArgs = []string{"--socket=" + testSocket, "--host=localhost", "--port=3306",
	"--protocol=SOCKET"}

// fakeBodies are the sh bodies of the fake client: server prints the version of SELECT
// VERSION(), list the schemas of the other queries and version the output of --version.
type fakeBodies struct {
	server  string
	list    string
	version string
}

// fakeClient is the directory of the fake client of a test, its bin_dir.
type fakeClient struct {
	dir string
}

// newFakeClient writes the fake client program of the family, mysql or mariadb, into a
// new directory. Every call appends its arguments to the file calls: each ends with NUL
// and the call with a line feed.
func newFakeClient(t *testing.T, family mysqlconn.Family, b fakeBodies) *fakeClient {
	t.Helper()
	requirePrograms(t, "sh")
	f := &fakeClient{dir: t.TempDir()}
	body := func(s string) string {
		if s == "" {
			return ":"
		}
		return s
	}
	program := "mysql"
	if family == mysqlconn.FamilyMariaDB {
		program = "mariadb"
	}
	writeProgram(t, f.dir, program, fmt.Sprintf(`printf '%%s\0' "$@" >> '%[1]s'
printf '\n' >> '%[1]s'
for a in "$@"; do
	case $a in
	--version) %[2]s; exit ;;
	'--execute=SELECT VERSION() LIMIT 18446744073709551615') %[3]s; exit ;;
	--execute=*) %[4]s; exit ;;
	esac
done
exit 9
`, filepath.Join(f.dir, "calls"), body(b.version), body(b.server), body(b.list)))
	return f
}

// calls returns the arguments of every call of the fake client.
func (f *fakeClient) calls(t *testing.T) [][]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
		calls = append(calls, strings.Split(strings.TrimSuffix(line, "\x00"), "\x00"))
	}
	return calls
}

// openPlace opens the place of c on the local transport for the family with the
// resolver of test:plain and the logger of rec; it closes after the test.
func openPlace(t *testing.T, c mysqlconn.Config, family mysqlconn.Family,
	rec *logRecorder) *mysqlconn.Place {
	t.Helper()
	p, err := c.Open(context.Background(), mysqlconn.WithTransport(transport.NewLocal()),
		mysqlconn.WithSecrets(mapResolver{"test:plain": testPassword}),
		mysqlconn.WithFamily(family), mysqlconn.WithLogger(rec.logger()))
	if err != nil {
		t.Fatalf("Config.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// queryArgs returns the arguments of the client after the address for the query.
func queryArgs(query string) []string {
	return []string{"--batch", "--skip-column-names", "--skip-safe-updates",
		"--skip-vertical", "--skip-auto-vertical-output", "--skip-html", "--skip-xml",
		"--skip-table", "--skip-show-warnings", "--execute=" + query}
}

func TestClient_Version(t *testing.T) {
	passwordMySQL := []string{"--defaults-file=/dev/fd/3", "--no-login-paths"}
	passwordMariaDB := []string{"--defaults-file=/dev/fd/3"}
	// mysql of MariaDB fails on --no-login-paths, which a password or defaults_file adds.
	backupFile := "/etc/mysql/backup.cnf"
	optionError := "mysql: unknown option '--no-login-paths'"
	mariadbServer := `printf '%s\n' "` + optionError + `" >&2; exit 2`
	mariadbVersion := `printf '%s\n' ` +
		`'mysql  Ver 15.1 Distrib 10.11.20-MariaDB, for debian-linux-gnu'`
	mariadbErr := "query server version: mysql is a program of mariadb version " +
		"10.11.20, a program of mysql is required: "
	tests := []struct {
		name       string
		family     mysqlconn.Family
		password   bool     // password and user are set
		defaults   string   // defaults_file
		server     string   // body of the fake client for SELECT VERSION()
		version    string   // body of the fake client for --version
		wantPrefix []string // arguments before the address
		want       mysqlconn.Version
		wantErr    string
		wantCalls  int  // calls of the client after two calls of Version
		wantRecord bool // one record mysql server
		wantStderr []string
	}{
		{
			name:       "mysql",
			family:     mysqlconn.FamilyMySQL,
			server:     `printf '8.4.13\n'`,
			want:       mysqlV(8, 4, 13),
			wantCalls:  1,
			wantRecord: true,
		},
		{
			name:       "mysql with password",
			family:     mysqlconn.FamilyMySQL,
			password:   true,
			server:     `printf '9.7.4\n'`,
			wantPrefix: passwordMySQL,
			want:       mysqlV(9, 7, 4),
			wantCalls:  1,
			wantRecord: true,
		},
		{
			name:       "mariadb with password",
			family:     mysqlconn.FamilyMariaDB,
			password:   true,
			server:     `printf '10.11.20-MariaDB-ubu2204\n'`,
			wantPrefix: passwordMariaDB,
			want:       mariadbV(10, 11, 20),
			wantCalls:  1,
			wantRecord: true,
		},
		{
			name:       "mariadb",
			family:     mysqlconn.FamilyMariaDB,
			server:     `printf '11.8.10-MariaDB-ubu2404\n'`,
			want:       mariadbV(11, 8, 10),
			wantCalls:  1,
			wantRecord: true,
		},
		{
			name:   "mysql below the minimum",
			family: mysqlconn.FamilyMySQL,
			server: `printf '8.0.40\n'`,
			want:   mysqlV(8, 0, 40),
			wantErr: "mysql server version 8.0.40 is not supported: " +
				"8.4 or newer is required",
			wantCalls:  1,
			wantRecord: true,
		},
		{
			name:   "mariadb below the minimum",
			family: mysqlconn.FamilyMariaDB,
			server: `printf '10.6.21-MariaDB\n'`,
			want:   mariadbV(10, 6, 21),
			wantErr: "mariadb server version 10.6.21 is not supported: " +
				"10.11 or newer is required",
			wantCalls:  1,
			wantRecord: true,
		},
		{
			name:   "mariadb server for mysql",
			family: mysqlconn.FamilyMySQL,
			server: `printf '11.8.10-MariaDB-ubu2404\n'`,
			want:   mariadbV(11, 8, 10),
			wantErr: "mariadb server version 11.8.10 is not supported: " +
				"mysql is required",
			wantCalls:  1,
			wantRecord: true,
		},
		{
			name:   "mysql server for mariadb",
			family: mysqlconn.FamilyMariaDB,
			server: `printf '8.4.13\n'`,
			want:   mysqlV(8, 4, 13),
			wantErr: "mysql server version 8.4.13 is not supported: " +
				"mariadb is required",
			wantCalls:  1,
			wantRecord: true,
		},
		{
			name:      "unexpected output",
			family:    mysqlconn.FamilyMySQL,
			server:    `printf 'oops\n'`,
			wantErr:   `query server version: unexpected server version "oops"`,
			wantCalls: 2,
		},
		{
			name:      "two lines",
			family:    mysqlconn.FamilyMySQL,
			server:    `printf '8.4.13\n8.4.13\n'`,
			wantErr:   `query server version: unexpected output ["8.4.13" "8.4.13"]`,
			wantCalls: 2,
		},
		{
			name:      "failed client",
			family:    mysqlconn.FamilyMariaDB,
			server:    `printf 'ERROR 2002 (HY000): no server\n' >&2; exit 1`,
			wantErr:   "exit code 1",
			wantCalls: 4,
			wantStderr: []string{"ERROR 2002 (HY000): no server",
				"ERROR 2002 (HY000): no server"},
		},
		{
			name:       "mariadb program for mysql",
			family:     mysqlconn.FamilyMySQL,
			password:   true,
			server:     mariadbServer,
			version:    mariadbVersion,
			wantPrefix: passwordMySQL,
			wantErr:    mariadbErr,
			wantCalls:  4,
			wantStderr: []string{optionError, optionError},
		},
		{
			name:       "mariadb program for mysql with defaults_file",
			family:     mysqlconn.FamilyMySQL,
			defaults:   backupFile,
			server:     mariadbServer,
			version:    mariadbVersion,
			wantPrefix: []string{"--defaults-file=" + backupFile, "--no-login-paths"},
			wantErr:    mariadbErr,
			wantCalls:  4,
			wantStderr: []string{optionError, optionError},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeClient(t, tt.family, fakeBodies{server: tt.server,
				version: tt.version})
			c := mysqlconn.Config{BinDir: &f.dir, Host: ptr(testSocket)}
			if tt.password {
				c.User, c.Password = ptr("backup"), "test:plain"
			}
			if tt.defaults != "" {
				c.DefaultsFile = &tt.defaults
			}
			rec := &logRecorder{}
			client := openPlace(t, c, tt.family, rec).Client()
			var got mysqlconn.Version
			var err error
			for range 2 {
				got, err = client.Version(context.Background())
			}
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("Client.Version() error = %v", err)
			case tt.wantErr != "" &&
				(err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("Client.Version() error = %v, want %q", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("Client.Version() = %+v, want %+v", got, tt.want)
			}
			calls := f.calls(t)
			if len(calls) != tt.wantCalls {
				t.Fatalf("calls of the client = %q, want %d", calls, tt.wantCalls)
			}
			want := slices.Concat(tt.wantPrefix, socketArgs)
			if tt.password {
				want = append(want, "--user=backup")
			}
			want = append(want, queryArgs(versionQuery)...)
			if !slices.Equal(calls[0], want) {
				t.Errorf("arguments of the client = %q, want %q", calls[0], want)
			}
			records := rec.records(t, "mysql server")
			switch {
			case !tt.wantRecord && len(records) != 0:
				t.Errorf("records mysql server = %v, want none", records)
			case tt.wantRecord && (len(records) != 1 ||
				records[0]["version"] != tt.want.String() ||
				records[0]["flavor"] != string(tt.want.Family) ||
				records[0]["level"] != "INFO"):
				t.Errorf("records mysql server = %v, want one with version %s, flavor %s",
					records, tt.want, tt.want.Family)
			}
			if got := outputLines(t, rec, clientName(tt.family), "stderr",
				"INFO"); !slices.Equal(got, tt.wantStderr) {
				t.Errorf("stderr records = %q, want %q", got, tt.wantStderr)
			}
		})
	}
}

// clientName returns the client program of the family.
func clientName(family mysqlconn.Family) string {
	if family == mysqlconn.FamilyMariaDB {
		return "mariadb"
	}
	return "mysql"
}

// hexNames returns the body of the fake client that prints the names as HEX does.
func hexNames(names ...string) string {
	body := "printf '%s\\n'"
	for _, name := range names {
		body += " " + strings.ToUpper(hex.EncodeToString([]byte(name)))
	}
	return body
}

func TestClient_Databases(t *testing.T) {
	special := []string{"app", "tab\tname", "line\nname", `back\slash`, "sp ace",
		"юникод", "tick`", "x'y\"z"}
	tests := []struct {
		name       string
		family     mysqlconn.Family
		server     string // body of the fake client for SELECT VERSION()
		list       string // body of the fake client for the schemas
		want       []string
		wantErr    string
		wantCalls  int
		wantStderr []string
	}{
		{
			name:      "special names of mysql",
			family:    mysqlconn.FamilyMySQL,
			server:    `printf '8.4.13\n'`,
			list:      hexNames(special...),
			want:      special,
			wantCalls: 2,
		},
		{
			name:      "names of mariadb",
			family:    mysqlconn.FamilyMariaDB,
			server:    `printf '11.4.14-MariaDB-ubu2404\n'`,
			list:      hexNames("information_schema", "mysql", "app"),
			want:      []string{"information_schema", "mysql", "app"},
			wantCalls: 2,
		},
		{
			name:      "no schemas",
			family:    mysqlconn.FamilyMySQL,
			server:    `printf '8.4.13\n'`,
			list:      ":",
			wantCalls: 2,
		},
		{
			name:      "not hex",
			family:    mysqlconn.FamilyMySQL,
			server:    `printf '8.4.13\n'`,
			list:      `printf 'ZZ\n'`,
			wantErr:   `list databases: unexpected output "ZZ"`,
			wantCalls: 2,
		},
		{
			name:      "odd number of digits",
			family:    mysqlconn.FamilyMySQL,
			server:    `printf '8.4.13\n'`,
			list:      `printf 'ABC\n'`,
			wantErr:   `list databases: unexpected output "ABC"`,
			wantCalls: 2,
		},
		{
			name:       "failed client",
			family:     mysqlconn.FamilyMariaDB,
			server:     `printf '11.8.10-MariaDB\n'`,
			list:       `printf 'ERROR 1045 (28000): Access denied\n' >&2; exit 1`,
			wantErr:    "list databases: ",
			wantCalls:  2,
			wantStderr: []string{"ERROR 1045 (28000): Access denied"},
		},
		{
			name:      "server below the minimum",
			family:    mysqlconn.FamilyMySQL,
			server:    `printf '8.0.40\n'`,
			list:      hexNames("app"),
			wantErr:   "mysql server version 8.0.40 is not supported",
			wantCalls: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeClient(t, tt.family, fakeBodies{server: tt.server, list: tt.list})
			rec := &logRecorder{}
			c := mysqlconn.Config{BinDir: &f.dir, Host: ptr(testSocket)}
			got, err := openPlace(t, c, tt.family, rec).Client().Databases(
				context.Background())
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("Client.Databases() error = %v", err)
			case tt.wantErr != "" &&
				(err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("Client.Databases() error = %v, want %q", err, tt.wantErr)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("Client.Databases() = %q, want %q", got, tt.want)
			}
			calls := f.calls(t)
			if len(calls) != tt.wantCalls {
				t.Fatalf("calls of the client = %q, want %d", calls, tt.wantCalls)
			}
			if tt.wantCalls == 2 {
				want := slices.Concat(socketArgs, queryArgs(databasesQuery))
				if !slices.Equal(calls[1], want) {
					t.Errorf("arguments of the list = %q, want %q", calls[1], want)
				}
			}
			if got := outputLines(t, rec, clientName(tt.family), "stderr",
				"INFO"); !slices.Equal(got, tt.wantStderr) {
				t.Errorf("stderr records = %q, want %q", got, tt.wantStderr)
			}
		})
	}
}
