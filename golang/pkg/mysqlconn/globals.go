// cspell:ignore mariadb mysqlconn procs

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/lines"
)

// Account is an account of the server with the rows of SHOW CREATE USER and SHOW GRANTS
// about it. The rows hold the hash of the password: they go to no record and no error.
type Account struct {
	User string
	Host string
	// Role is a role of MariaDB: its Host is empty, and it has no SHOW CREATE USER. A
	// role of MySQL is an account like the others.
	Role bool
	// Create is the row of SHOW CREATE USER, empty for a role of MariaDB, with the values
	// of REQUIRE of MySQL quoted as strings.
	Create string
	// Grants are the rows of SHOW GRANTS in the order of the server.
	Grants []string
}

// publicRole is the role of MariaDB whose grants every account has.
const publicRole = "PUBLIC"

// Name returns the account as SQL: the quoted user and host, the quoted name of a role
// of MariaDB, PUBLIC as it is.
func (a Account) Name() string {
	switch {
	case a.Role && a.User == publicRole:
		return publicRole
	case a.Role:
		return quoteName(a.User)
	}
	return quoteName(a.User) + "@" + quoteName(a.Host)
}

// quoteName returns name as a quoted identifier: a backtick in it is doubled.
func quoteName(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

// separator is the row that the batch of programAccounts prints between the results of
// its statements: a row of SHOW CREATE USER or SHOW GRANTS starts with a keyword, and a
// row of the list holds no space.
const separator = "--- separator ---"

// plainMode clears sql_mode for the SHOW statements: ANSI_QUOTES would quote the names
// with double quotes, and NO_BACKSLASH_ESCAPES would leave backslashes unescaped.
const plainMode = "SET SESSION sql_mode = ''"

// hexHashes makes SHOW CREATE USER of MySQL print a hash of a password with bytes that
// are not printable, such as a tab or a carriage return, as a hex literal.
const hexHashes = "SET SESSION print_identified_with_as_hex = ON"

// errAccountsChanged is the error of Accounts when the list of the accounts of the
// second run of the client program differs from that of the first one.
var errAccountsChanged = errors.New("the accounts changed during the query")

// errUnexpected is the error of Accounts on an output of another shape than that of its
// statements; it holds no output, which may hold a hash.
var errUnexpected = errors.New("unexpected output")

// Accounts returns every account of the server sorted by the bytes of user and host,
// with its rows of SHOW CREATE USER and SHOW GRANTS. An error of the server, such as a
// missing privilege or a dropped account, fails it.
func (p *Place) Accounts(ctx context.Context) ([]Account, error) {
	if _, err := p.client.Version(ctx); err != nil {
		return nil, err
	}
	var (
		accounts []Account
		err      error
	)
	if *p.cfg.Effective().Client == ClientDriver {
		accounts, err = p.driverAccounts(ctx)
	} else {
		accounts, err = p.programAccounts(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("query accounts: %w", err)
	}
	return accounts, nil
}

// accountsQuery returns the query of the list of the accounts of the family sorted by
// the bytes of user and host: user and host in hex, Y for a role of MariaDB and the
// values of REQUIRE of MySQL in hex, in one column.
func accountsQuery(f Family) string {
	tail := "'N', ':', HEX(x509_subject), ':', HEX(x509_issuer), ':', HEX(ssl_cipher)"
	if f == FamilyMariaDB {
		tail = "is_role, ':::'"
	}
	return "SELECT CONCAT(HEX(User), ':', HEX(Host), ':', " + tail + ") FROM mysql.user " +
		"ORDER BY HEX(User), HEX(Host)" + allRows
}

// objectNames are the tables of the grants with their columns of the names of the
// databases, tables, columns and routines, which the rows of SHOW GRANTS quote.
var objectNames = [][2]string{{"db", "Db"}, {"tables_priv", "Db"},
	{"tables_priv", "Table_name"}, {"columns_priv", "Db"}, {"columns_priv", "Table_name"},
	{"columns_priv", "Column_name"}, {"procs_priv", "Db"}, {"procs_priv", "Routine_name"}}

// objectsQuery returns the query of the first name of objectNames with a line break, in
// hex: the program prints a row of SHOW GRANTS with it as two lines.
func objectsQuery() string {
	parts := make([]string, 0, len(objectNames))
	for _, n := range objectNames {
		parts = append(parts, fmt.Sprintf("SELECT HEX(%[2]s) FROM mysql.%[1]s WHERE "+
			"LOCATE(CHAR(10), %[2]s) > 0 OR LOCATE(CHAR(13), %[2]s) > 0", n[0], n[1]))
	}
	return strings.Join(parts, " UNION ALL ") + " LIMIT 1"
}

// checkObjects returns the error of the name in the rows of objectsQuery or nil.
func checkObjects(rows []string) error {
	if len(rows) == 0 {
		return nil
	}
	name, err := hex.DecodeString(rows[0])
	if err != nil {
		return errUnexpected
	}
	return fmt.Errorf("object %q: a line break in the name is not supported", name)
}

// requireValues are the values of REQUIRE of an account of MySQL; MariaDB quotes them in
// SHOW CREATE USER itself.
type requireValues struct {
	subject, issuer, cipher string
}

// escapeRequire quotes the values of r in create, a row of SHOW CREATE USER of MySQL: the
// server prints them as they are, so a quote breaks the row and a backslash changes.
func escapeRequire(create string, r requireValues) (string, error) {
	var raw, quoted string
	for _, v := range [][2]string{{"SUBJECT", r.subject}, {"ISSUER", r.issuer},
		{"CIPHER", r.cipher}} {
		if v[1] != "" {
			raw += " " + v[0] + " '" + v[1] + "'"
			quoted += " " + v[0] + " " + quoteString(v[1])
		}
	}
	if raw == "" {
		return create, nil
	}
	if strings.Count(create, " REQUIRE"+raw) != 1 {
		return "", errUnexpected
	}
	return strings.Replace(create, " REQUIRE"+raw, " REQUIRE"+quoted, 1), nil
}

// quoteString returns s as a string of SQL with an empty sql_mode.
func quoteString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, "'", "''", "\x00", `\0`).Replace(s) + "'"
}

// showCreate returns the statement SHOW CREATE USER of the account.
func showCreate(a Account) string {
	return "SHOW CREATE USER " + a.Name()
}

// showGrants returns the statement SHOW GRANTS of the account.
func showGrants(a Account) string {
	return "SHOW GRANTS FOR " + a.Name()
}

// parseAccounts returns the accounts of the rows of accountsQuery and their values of
// REQUIRE. A line break in a name or a value is an error for both clients: the lines of
// the output of the program cannot hold it.
func parseAccounts(rows []string) ([]Account, []requireValues, error) {
	accounts := make([]Account, 0, len(rows))
	requires := make([]requireValues, 0, len(rows))
	for _, row := range rows {
		fields := strings.Split(row, ":")
		if len(fields) != 6 {
			return nil, nil, errUnexpected
		}
		values := make([]string, len(fields))
		for i, field := range fields {
			if i == 2 {
				continue
			}
			value, err := hex.DecodeString(field)
			if err != nil {
				return nil, nil, errUnexpected
			}
			values[i] = string(value)
		}
		a := Account{User: values[0], Host: values[1], Role: fields[2] == "Y"}
		r := requireValues{subject: values[3], issuer: values[4], cipher: values[5]}
		if strings.ContainsAny(a.User+a.Host, "\n\r") {
			return nil, nil, fmt.Errorf("account %q@%q: a line break in the name is not "+
				"supported", a.User, a.Host)
		}
		if strings.ContainsAny(r.subject+r.issuer+r.cipher, "\n\r") {
			return nil, nil, fmt.Errorf("account %q@%q: a line break in REQUIRE is not "+
				"supported", a.User, a.Host)
		}
		accounts, requires = append(accounts, a), append(requires, r)
	}
	return accounts, requires, nil
}

// sameAccounts tells whether both lists name the same accounts in the same order.
func sameAccounts(a, b []Account) bool {
	return slices.EqualFunc(a, b, func(x, y Account) bool {
		return x.User == y.User && x.Host == y.Host && x.Role == y.Role
	})
}

// driverAccounts runs collectAccounts on one connection of the driver.
func (p *Place) driverAccounts(ctx context.Context) ([]Account, error) {
	var accounts []Account
	err := p.driverSession(ctx, func(run queryFunc) error {
		var err error
		accounts, err = collectAccounts(ctx, p.family, run)
		return err
	})
	return accounts, err
}

// collectAccounts runs the settings, objectsQuery, the list and the SHOW statements of
// every account with query. A failed SHOW is an error with the name of the account,
// which the error of the server lacks.
func collectAccounts(ctx context.Context, f Family, query queryFunc) ([]Account, error) {
	settings := []string{plainMode}
	if f == FamilyMySQL {
		settings = append(settings, hexHashes)
	}
	for _, setting := range settings {
		if _, err := query(ctx, setting); err != nil {
			return nil, err
		}
	}
	rows, err := query(ctx, objectsQuery())
	if err != nil {
		return nil, err
	}
	if err := checkObjects(rows); err != nil {
		return nil, err
	}
	if rows, err = query(ctx, accountsQuery(f)); err != nil {
		return nil, err
	}
	accounts, requires, err := parseAccounts(rows)
	if err != nil {
		return nil, err
	}
	for i := range accounts {
		a := &accounts[i]
		if !a.Role {
			rows, err := query(ctx, showCreate(*a))
			if err != nil {
				return nil, fmt.Errorf("show create user %s: %w", a.Name(), err)
			}
			if len(rows) != 1 {
				return nil, fmt.Errorf("show create user %s: %w", a.Name(), errUnexpected)
			}
			if a.Create, err = escapeRequire(rows[0], requires[i]); err != nil {
				return nil, fmt.Errorf("show create user %s: %w", a.Name(), err)
			}
		}
		if a.Grants, err = query(ctx, showGrants(*a)); err != nil {
			return nil, fmt.Errorf("show grants for %s: %w", a.Name(), err)
		}
	}
	return accounts, nil
}

// programAccounts lists the accounts in one run of the program and repeats the list
// before the SHOW statements in a second run: a changed list fails, so all the rows come
// from one connection.
func (p *Place) programAccounts(ctx context.Context) ([]Account, error) {
	program := clientProgram(p.family)
	rows, err := p.runBatch(ctx, program, plainMode+";\n"+accountsQuery(p.family)+";\n")
	if err != nil {
		return nil, err
	}
	accounts, requires, err := parseAccounts(rows)
	if err != nil {
		return nil, err
	}
	rows, err = p.runBatch(ctx, program, accountsBatch(p.family, accounts))
	if err != nil {
		return nil, err
	}
	return splitBatch(rows, accounts, requires)
}

// accountsBatch returns the statements of the second run of programAccounts, one per
// line, with separator after objectsQuery, the list and each SHOW.
func accountsBatch(f Family, accounts []Account) string {
	var b strings.Builder
	b.WriteString(plainMode + ";\n")
	if f == FamilyMySQL {
		b.WriteString(hexHashes + ";\n")
	}
	sep := "SELECT '" + separator + "';\n"
	b.WriteString(objectsQuery() + ";\n" + sep + accountsQuery(f) + ";\n" + sep)
	for _, a := range accounts {
		if !a.Role {
			b.WriteString(showCreate(a) + ";\n" + sep)
		}
		b.WriteString(showGrants(a) + ";\n" + sep)
	}
	return b.String()
}

// splitBatch fills in the accounts from the rows of the batch of accountsBatch with the
// values of REQUIRE of requires; a list that differs from accounts or requires is
// errAccountsChanged.
func splitBatch(rows []string, accounts []Account, requires []requireValues) ([]Account,
	error) {
	var (
		chunks [][]string
		chunk  []string
	)
	for _, row := range rows {
		if row == separator {
			chunks, chunk = append(chunks, chunk), nil
			continue
		}
		chunk = append(chunk, row)
	}
	if chunk != nil || len(chunks) < 2 {
		return nil, errUnexpected
	}
	if err := checkObjects(chunks[0]); err != nil {
		return nil, err
	}
	again, againRequires, err := parseAccounts(chunks[1])
	if err != nil {
		return nil, err
	}
	if !sameAccounts(again, accounts) || !slices.Equal(againRequires, requires) {
		return nil, errAccountsChanged
	}
	chunks = chunks[2:]
	for i := range accounts {
		a := &accounts[i]
		if !a.Role {
			if len(chunks) == 0 || len(chunks[0]) != 1 {
				return nil, errUnexpected
			}
			create, err := escapeRequire(chunks[0][0], requires[i])
			if err != nil {
				return nil, fmt.Errorf("show create user %s: %w", a.Name(), err)
			}
			a.Create, chunks = create, chunks[1:]
		}
		if len(chunks) == 0 {
			return nil, errUnexpected
		}
		a.Grants, chunks = chunks[0], chunks[1:]
	}
	if len(chunks) != 0 {
		return nil, errUnexpected
	}
	return accounts, nil
}

// batchOptions keep the rows as they are: --raw keeps tabs and backslashes, --binary-mode
// reads a backslash as text, utf8mb4 keeps names beyond ASCII; --skip-force stops at a
// failed SHOW despite force in option files.
var batchOptions = []string{"--raw", "--binary-mode", "--default-character-set=utf8mb4",
	"--skip-force"}

// runBatch runs program with script on stdin and returns the lines of its stdout. They
// hold the hashes and go to no record; stderr goes to mysql output at the level info.
func (p *Place) runBatch(ctx context.Context, program, script string) ([]string, error) {
	var out []string
	stdout := lines.NewWriter(func(line string) { out = append(out, line) })
	err := p.runScript(ctx, program, script, stdout)
	stdout.Flush()
	if err != nil {
		return nil, err
	}
	return out, nil
}

// runScript is runBatch with the output of the program into stdout as it is and with args
// after those of the batch.
func (p *Place) runScript(ctx context.Context, program, script string, stdout io.Writer,
	args ...string) error {
	cmd, err := p.Command(ctx, program, append(p.familyOptions(),
		WithArgs(slices.Concat(batchArgs(), batchOptions, args)...),
		WithStdin(strings.NewReader(script)))...)
	if err != nil {
		return err
	}
	var failed string
	output := Output(p.Logger(), slog.LevelInfo, program, "stderr")
	stderr := lines.NewWriter(func(line string) {
		if failedRow.MatchString(line) {
			failed = line
		}
		output(line)
	})
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = p.Transport().Run(ctx, cmd)
	stderr.Flush()
	if err != nil {
		return batchError(script, failed, err)
	}
	return nil
}

// failedRow matches the row of stderr of the program about a failed statement of stdin.
var failedRow = regexp.MustCompile(`^ERROR \d+ \(\w+\) at line (\d+): `)

// batchError adds to err of runBatch the statement of script at the line of failed, a
// row of failedRow: the row names the account that runs the program and not the one of
// the statement. The statements hold no hash.
func batchError(script, failed string, err error) error {
	m := failedRow.FindStringSubmatch(failed)
	if m == nil {
		return err
	}
	statements := strings.Split(script, "\n")
	n, _ := strconv.Atoi(m[1])
	if n < 1 || n > len(statements) {
		return fmt.Errorf("%s: %w", failed, err)
	}
	return fmt.Errorf("%s: %s: %w", strings.TrimSuffix(statements[n-1], ";"), failed, err)
}
