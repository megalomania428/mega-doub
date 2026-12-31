// cspell:ignore esac mariadb mysqlconn procs

package mysqlconn_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// fakeHash is the hash of the password in the rows of the tests: it must reach the
// accounts and no record or error.
const fakeHash = "0xFA4E5EC4E7"

// accountsOutput is what the fake client of Place.Accounts prints: list for the first
// run, batch with stderr and code for the second one, which has SHOW on stdin.
type accountsOutput struct {
	list   string
	batch  string
	stderr string
	code   int
}

// newAccountsClient writes the fake client of the family into a new bin_dir: it prints
// version for SELECT VERSION(), records its arguments and stdin and prints out.
func newAccountsClient(t *testing.T, family mysqlconn.Family, version string,
	out accountsOutput) *fakeClient {
	t.Helper()
	requirePrograms(t, "sh", "cat")
	f := &fakeClient{dir: t.TempDir()}
	for name, content := range map[string]string{"list": out.list, "batch": out.batch} {
		if err := os.WriteFile(filepath.Join(f.dir, name), []byte(content),
			0o600); err != nil {
			t.Fatal(err)
		}
	}
	dir := transport.Quote(f.dir)
	writeProgram(t, f.dir, clientName(family),
		fmt.Sprintf(`printf '%%s\0' "$@" >> %[1]s/calls
printf '\n' >> %[1]s/calls
for a in "$@"; do
	case $a in
	'--execute=SELECT VERSION() LIMIT 18446744073709551615') printf '%%s\n' %[2]s; exit ;;
	--execute=*) exit 9 ;;
	esac
done
in=$(cat)
printf '%%s\0' "$in" >> %[1]s/stdin
case $in in
*'SHOW '*)
	printf '%%s' %[3]s >&2
	cat %[1]s/batch
	exit %[4]d
	;;
esac
cat %[1]s/list
`, dir, transport.Quote(version), transport.Quote(out.stderr), out.code))
	return f
}

// stdinRuns returns the stdin of every run of the fake client that read it, without the
// line feeds at its end.
func (f *fakeClient) stdinRuns(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "stdin"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

func TestPlace_Accounts(t *testing.T) {
	const sep = "--- separator ---\n"
	mysqlList := "SELECT CONCAT(HEX(User), ':', HEX(Host), ':', 'N', ':', " +
		"HEX(x509_subject), ':', HEX(x509_issuer), ':', HEX(ssl_cipher)) FROM mysql.user " +
		"ORDER BY HEX(User), HEX(Host) LIMIT 18446744073709551615;"
	mariadbList := "SELECT CONCAT(HEX(User), ':', HEX(Host), ':', is_role, ':::') FROM " +
		"mysql.user ORDER BY HEX(User), HEX(Host) LIMIT 18446744073709551615;"
	objects := "SELECT HEX(Db) FROM mysql.db WHERE " +
		"LOCATE(CHAR(10), Db) > 0 OR LOCATE(CHAR(13), Db) > 0 UNION ALL " +
		"SELECT HEX(Db) FROM mysql.tables_priv WHERE " +
		"LOCATE(CHAR(10), Db) > 0 OR LOCATE(CHAR(13), Db) > 0 UNION ALL " +
		"SELECT HEX(Table_name) FROM mysql.tables_priv WHERE " +
		"LOCATE(CHAR(10), Table_name) > 0 OR LOCATE(CHAR(13), Table_name) > 0 UNION ALL " +
		"SELECT HEX(Db) FROM mysql.columns_priv WHERE " +
		"LOCATE(CHAR(10), Db) > 0 OR LOCATE(CHAR(13), Db) > 0 UNION ALL " +
		"SELECT HEX(Table_name) FROM mysql.columns_priv WHERE " +
		"LOCATE(CHAR(10), Table_name) > 0 OR LOCATE(CHAR(13), Table_name) > 0 UNION ALL " +
		"SELECT HEX(Column_name) FROM mysql.columns_priv WHERE " +
		"LOCATE(CHAR(10), Column_name) > 0 OR LOCATE(CHAR(13), Column_name) > 0 UNION ALL " +
		"SELECT HEX(Db) FROM mysql.procs_priv WHERE " +
		"LOCATE(CHAR(10), Db) > 0 OR LOCATE(CHAR(13), Db) > 0 UNION ALL " +
		"SELECT HEX(Routine_name) FROM mysql.procs_priv WHERE " +
		"LOCATE(CHAR(10), Routine_name) > 0 OR LOCATE(CHAR(13), Routine_name) > 0 LIMIT 1;\n"
	selectSep := "SELECT '--- separator ---';\n"
	appCreate := "CREATE USER `app`@`%` IDENTIFIED WITH 'caching_sha2_password' AS " +
		fakeHash + " REQUIRE NONE"
	rootCreate := "CREATE USER `root`@`localhost` IDENTIFIED WITH 'caching_sha2_password'"
	mysqlRows := "617070:25:N:::\n726F6F74:6C6F63616C686F7374:N:::\n"
	mysqlBatch := sep + mysqlRows + sep + appCreate + "\n" + sep + "GRANT USAGE ON *.* TO " +
		"`app`@`%`\nGRANT `r`@`%` TO `app`@`%`\n" + sep + rootCreate + "\n" + sep +
		"GRANT ALL PRIVILEGES ON *.* TO `root`@`localhost`\n" + sep
	mysqlAccounts := []mysqlconn.Account{
		{User: "app", Host: "%", Create: appCreate,
			Grants: []string{"GRANT USAGE ON *.* TO `app`@`%`", "GRANT `r`@`%` TO `app`@`%`"}},
		{User: "root", Host: "localhost", Create: rootCreate,
			Grants: []string{"GRANT ALL PRIVILEGES ON *.* TO `root`@`localhost`"}},
	}
	plainMode := "SET SESSION sql_mode = '';\n"
	mysqlStdin := plainMode + "SET SESSION print_identified_with_as_hex = ON;\n" +
		objects + selectSep + mysqlList + "\n" + selectSep + "SHOW CREATE USER `app`@`%`;\n" +
		selectSep +
		"SHOW GRANTS FOR `app`@`%`;\n" + selectSep +
		"SHOW CREATE USER `root`@`localhost`;\n" + selectSep +
		"SHOW GRANTS FOR `root`@`localhost`;\n" + selectSep
	mariaCreate := "CREATE USER `app`@`%` IDENTIFIED BY PASSWORD '*" + fakeHash + "'"
	mariadbRows := "617070:25:N:::\n5055424C4943::Y:::\n726561646572::Y:::\n"
	mariadbBatch := sep + mariadbRows + sep + mariaCreate + "\n" + sep +
		"GRANT `reader` TO `app`@`%`\nSET DEFAULT ROLE `reader` FOR `app`@`%`\n" + sep +
		"GRANT SELECT ON `db`.`t` TO PUBLIC\n" + sep + "GRANT USAGE ON *.* TO `reader`\n" +
		sep
	mariadbAccounts := []mysqlconn.Account{
		{User: "app", Host: "%", Create: mariaCreate,
			Grants: []string{"GRANT `reader` TO `app`@`%`",
				"SET DEFAULT ROLE `reader` FOR `app`@`%`"}},
		{User: "PUBLIC", Role: true, Grants: []string{"GRANT SELECT ON `db`.`t` TO PUBLIC"}},
		{User: "reader", Role: true, Grants: []string{"GRANT USAGE ON *.* TO `reader`"}},
	}
	mariadbStdin := plainMode + objects + selectSep + mariadbList + "\n" + selectSep +
		"SHOW CREATE USER `app`@`%`;\n" + selectSep + "SHOW GRANTS FOR `app`@`%`;\n" +
		selectSep +
		"SHOW GRANTS FOR PUBLIC;\n" + selectSep + "SHOW GRANTS FOR `reader`;\n" + selectSep
	denied := "ERROR 1142 (42000) at line 2: SELECT command denied to user " +
		"'backup'@'localhost' for table 'user'\n"
	deniedShow := "ERROR 1044 (42000) at line 7: Access denied for user " +
		"'backup'@'localhost' to database 'mysql'\n"
	dropped := "ERROR 1141 (42000) at line 9: There is no such grant defined for user " +
		"'app' on host '%'\n"
	requireRow := "617070:25:N:2F4F3D4C65742773204DC3BC:2F434E3D615C62:58\n"
	requireCreate := "CREATE USER `app`@`%` IDENTIFIED WITH 'caching_sha2_password' AS " +
		fakeHash + " REQUIRE SUBJECT '/O=Let's Mü' ISSUER '/CN=a\\b' CIPHER 'X' PASSWORD " +
		"EXPIRE DEFAULT"
	tests := []struct {
		name       string
		family     mysqlconn.Family
		version    string
		out        accountsOutput
		want       []mysqlconn.Account
		wantStdin  []string
		wantErr    string
		wantStderr []string
	}{
		{name: "mysql", family: mysqlconn.FamilyMySQL, version: "8.4.13",
			out:  accountsOutput{list: mysqlRows, batch: mysqlBatch},
			want: mysqlAccounts,
			wantStdin: []string{plainMode + mysqlList,
				strings.TrimSuffix(mysqlStdin, "\n")}},
		{name: "mariadb roles", family: mysqlconn.FamilyMariaDB,
			version: "11.8.10-MariaDB-ubu2404",
			out:     accountsOutput{list: mariadbRows, batch: mariadbBatch},
			want:    mariadbAccounts,
			wantStdin: []string{plainMode + mariadbList,
				strings.TrimSuffix(mariadbStdin, "\n")}},
		{name: "changed list", family: mysqlconn.FamilyMySQL, version: "9.7.4",
			out: accountsOutput{list: mysqlRows,
				batch: sep + "617070:25:N:::\n" + sep + appCreate + "\n" + sep + "GRANT USAGE ON " +
					"*.* TO `app`@`%`\n" + sep},
			wantErr: "query accounts: the accounts changed during the query"},
		{name: "changed require", family: mysqlconn.FamilyMySQL, version: "8.4.13",
			out: accountsOutput{list: "617070:25:N:::\n", batch: sep + requireRow + sep +
				requireCreate + "\n" + sep + "GRANT USAGE ON *.* TO `app`@`%`\n" + sep},
			wantErr: "query accounts: the accounts changed during the query"},
		{name: "server error", family: mysqlconn.FamilyMySQL, version: "9.7.4",
			out:     accountsOutput{list: mysqlRows, stderr: denied, code: 1},
			wantErr: "1142", wantStderr: []string{strings.TrimSuffix(denied, "\n")}},
		{name: "line break in a name", family: mysqlconn.FamilyMariaDB,
			version: "10.11.20-MariaDB-ubu2204", out: accountsOutput{list: "610A62:25:N:::\n"},
			wantErr: `query accounts: account "a\nb"@"%": a line break in the name is ` +
				"not supported"},
		{name: "denied show create user", family: mysqlconn.FamilyMySQL, version: "8.4.13",
			out: accountsOutput{list: mysqlRows, stderr: deniedShow, code: 1},
			wantErr: "query accounts: SHOW CREATE USER `app`@`%`: " +
				strings.TrimSuffix(deniedShow, "\n"),
			wantStderr: []string{strings.TrimSuffix(deniedShow, "\n")}},
		{name: "dropped account", family: mysqlconn.FamilyMySQL, version: "9.7.4",
			out: accountsOutput{list: mysqlRows,
				batch: sep + mysqlRows + sep + appCreate + "\n" + sep, stderr: dropped,
				code: 1},
			wantErr: "query accounts: SHOW GRANTS FOR `app`@`%`: " +
				strings.TrimSuffix(dropped, "\n"),
			wantStderr: []string{strings.TrimSuffix(dropped, "\n")}},
		{name: "line break in an object", family: mysqlconn.FamilyMySQL, version: "8.4.13",
			out: accountsOutput{list: mysqlRows, batch: "610A62\n" + sep + mysqlRows + sep},
			wantErr: `query accounts: object "a\nb": a line break in the name is not ` +
				"supported"},
		{name: "require", family: mysqlconn.FamilyMySQL, version: "8.4.13",
			out: accountsOutput{list: requireRow, batch: sep + requireRow + sep +
				requireCreate + "\n" + sep + "GRANT USAGE ON *.* TO `app`@`%`\n" + sep},
			want: []mysqlconn.Account{{User: "app", Host: "%",
				Create: strings.NewReplacer("Let's", "Let''s", `a\b`, `a\\b`).Replace(
					requireCreate),
				Grants: []string{"GRANT USAGE ON *.* TO `app`@`%`"}}}},
		{name: "missing separator", family: mysqlconn.FamilyMySQL, version: "8.4.13",
			out: accountsOutput{list: mysqlRows,
				batch: strings.TrimSuffix(mysqlBatch, sep)},
			wantErr: "query accounts: unexpected output"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAccountsClient(t, tt.family, tt.version, tt.out)
			rec := &logRecorder{}
			port := 3306
			p := openPlace(t, mysqlconn.Config{BinDir: &f.dir, Host: ptr(testSocket),
				Port: &port}, tt.family, rec)
			got, err := p.Accounts(context.Background())
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Place.Accounts() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("Place.Accounts() error = %v, want it to hold %q", err, tt.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), fakeHash) {
				t.Errorf("Place.Accounts() error = %v, want no hash in it", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Place.Accounts() = %#v, want %#v", got, tt.want)
			}
			if strings.Contains(rec.buf.String(), fakeHash) {
				t.Errorf("records hold the hash: %s", rec.buf.String())
			}
			program := clientName(tt.family)
			if got := outputLines(t, rec, program, "stderr", "INFO"); !slices.Equal(got,
				tt.wantStderr) {
				t.Errorf("records of stderr = %q, want %q", got, tt.wantStderr)
			}
			if tt.wantStdin != nil && !slices.Equal(f.stdinRuns(t), tt.wantStdin) {
				t.Errorf("stdin of the runs = %q, want %q", f.stdinRuns(t), tt.wantStdin)
			}
			query := queryArgs("")
			wantArgs := slices.Concat(socketArgs, query[:len(query)-1], []string{"--raw",
				"--binary-mode", "--default-character-set=utf8mb4", "--skip-force"})
			for _, call := range f.calls(t)[1:] {
				if !slices.Equal(call, wantArgs) {
					t.Errorf("arguments of a run of the batch = %q, want %q", call, wantArgs)
				}
			}
		})
	}
}
