// cspell:ignore mariadb mysqlconn

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Privileges of the rows of SHOW GRANTS that RoutineAccess looks for.
const (
	allPrivileges     = "ALL PRIVILEGES"
	selectPrivilege   = "SELECT"
	showRoutine       = "SHOW_ROUTINE"
	showCreateRoutine = "SHOW CREATE ROUTINE"
)

// quotedNames makes the server quote every name in the rows of SHOW GRANTS.
const quotedNames = "SET SESSION sql_quote_show_create = ON"

// userQuery asks for the user and the host of the session.
const userQuery = "SELECT HEX(USER())" + allRows

// noInitCommand replaces the init-command of the option files, which the dump program
// does not read: a role that it turns on would add rights to the check only.
const noInitCommand = "--init-command=DO 0"

// errNoUser is the error of a session without a user name, such as an anonymous one: the
// dump program takes an empty --user in its own way.
var errNoUser = errors.New("the session has no user name: set user")

// routineSeries is the oldest checked series of MariaDB with SHOW CREATE ROUTINE.
var routineSeries = Version{Family: FamilyMariaDB, Major: 11, Minor: 4}

// RoutineAccess tells in which databases the account of a place sees every routine and
// every trigger, see CheckTriggers. The dump programs skip the others without an error,
// and no query tells about them.
type RoutineAccess struct {
	version Version
	grants  []grant
	literal bool   // MySQL with partial_revokes, whose grants hold names, not patterns
	user    string // user of the session, read only when user is unset or empty
}

// User returns the user of the session whose grants a holds, empty when it is not read.
func (a RoutineAccess) User() string {
	return a.user
}

// RoutineAccess reads the grants of the account of the place and its active roles. The
// rows of SHOW GRANTS may hold the hash of the password: they go to no record or error.
//
// Without user or with an empty one the dump program may log in as another user than the
// client, so the user of the session is read too.
func (p *Place) RoutineAccess(ctx context.Context) (RoutineAccess, error) {
	version, err := p.client.Version(ctx)
	if err != nil {
		return RoutineAccess{}, err
	}
	ask := p.cfg.User == nil || *p.cfg.User == ""
	var queries []string
	if ask {
		queries = append(queries, userQuery)
	}
	if version.Family == FamilyMySQL {
		queries = append(queries, partialQuery)
	}
	rows, err := p.rightsRows(ctx, append(queries, "SHOW GRANTS")...)
	if err != nil {
		return RoutineAccess{}, fmt.Errorf("query grants: %w", err)
	}
	access := RoutineAccess{version: version}
	if ask {
		if access.user, err = sessionUser(rows); err != nil {
			return RoutineAccess{}, err
		}
		rows = rows[1:]
	}
	if version.Family == FamilyMySQL {
		if access.literal, err = partialRevokes(rows); err != nil {
			return RoutineAccess{}, fmt.Errorf("query grants: %w", err)
		}
		rows = rows[1:]
	}
	access.grants = parseGrants(rows)
	return access, nil
}

// sessionUser returns the user of the first row, which is that of userQuery.
func sessionUser(rows []string) (string, error) {
	if len(rows) == 0 {
		return "", fmt.Errorf("query grants: %w", errUnexpected)
	}
	account, err := hex.DecodeString(rows[0])
	at := bytes.LastIndexByte(account, '@')
	switch {
	case err != nil || at < 0:
		return "", fmt.Errorf("query grants: %w", errUnexpected)
	case at == 0:
		return "", errNoUser
	}
	return string(account[:at]), nil
}

// Check returns nil when the grants show every routine of the database, otherwise an
// error with the privileges to grant. The definer of all the routines gets the error too,
// as the grants do not tell that there are no others.
func (a RoutineAccess) Check(database string) error {
	if a.version.Family == FamilyMariaDB {
		return a.checkMariaDB(database)
	}
	if a.onServer(showRoutine) || a.onServer(selectPrivilege, allPrivileges) &&
		!a.revoked(database, selectPrivilege, allPrivileges) {
		return nil
	}
	return errors.New("the account may not see every routine: grant SHOW_ROUTINE ON *.* " +
		"or SELECT ON *.*")
}

// checkMariaDB is Check for MariaDB, whose routines are the rows of mysql.proc.
func (a RoutineAccess) checkMariaDB(database string) error {
	for _, g := range a.grants {
		if g.target == "*.*" && g.has(selectPrivilege, showCreateRoutine, allPrivileges) ||
			g.target == "`mysql`.`proc`" && g.has(selectPrivilege, allPrivileges) {
			return nil
		}
	}
	if a.onDatabase("mysql", selectPrivilege, allPrivileges) {
		return nil
	}
	hint := "grant SELECT ON mysql.proc"
	if !a.version.before(routineSeries) {
		if a.onDatabase(database, showCreateRoutine, allPrivileges) {
			return nil
		}
		hint += " or SHOW CREATE ROUTINE ON " +
			a.hintTarget(database, showCreateRoutine, allPrivileges)
	}
	return errors.New("the account may not see every routine: " + hint)
}

// databaseTarget returns the target of a statement GRANT for the database only. Unless
// the names are literal, GRANT takes a pattern: a name as it is would match others.
func (a RoutineAccess) databaseTarget(database string) string {
	if !a.literal {
		database = strings.NewReplacer(`\`, `\\`, "_", `\_`, "%", `\%`).Replace(database)
	}
	return quoteName(database) + ".*"
}

// hintTarget returns the target of GRANT for the hint. The server applies one matching
// grant, so a new one would hide the old rights: the matching grants of the account that
// lack the privileges are named verbatim.
func (a RoutineAccess) hintTarget(database string, privileges ...string) string {
	var targets []string
	if !a.literal {
		for _, g := range a.grants {
			if !g.revoke && g.ofAccount() && g.matches(database) && !g.has(privileges...) {
				targets = append(targets, g.target)
			}
		}
	}
	if len(targets) == 0 {
		return a.databaseTarget(database)
	}
	return strings.Join(targets, " and ON ")
}

// onServer tells whether the grants give one of the privileges on the whole server.
func (a RoutineAccess) onServer(privileges ...string) bool {
	return slices.ContainsFunc(a.grants, func(g grant) bool {
		return !g.revoke && g.target == "*.*" && g.has(privileges...)
	})
}

// revoked tells whether MySQL takes one of the privileges back on the database. It does
// so only with partial_revokes, so the name in the row is never a pattern.
func (a RoutineAccess) revoked(database string, privileges ...string) bool {
	return slices.ContainsFunc(a.grants, func(g grant) bool {
		return g.revoke && g.has(privileges...) &&
			(g.target == "" || g.target == quoteName(database)+".*")
	})
}

// onDatabase tells whether the grants give one of the privileges on the database. The
// server applies one matching grant of a grantee, so all of them must have it. The
// grantees add up.
func (a RoutineAccess) onDatabase(database string, privileges ...string) bool {
	given := map[string]bool{}
	merged := slices.ContainsFunc(a.grants, func(g grant) bool { return g.roleToPublic })
	for _, g := range a.grants {
		matches := g.matches(database)
		if a.literal {
			matches = g.target == quoteName(database)+".*"
		}
		if g.revoke || !matches {
			continue
		}
		grantee := g.grantee(merged)
		before, seen := given[grantee]
		given[grantee] = g.has(privileges...) && (before || !seen)
	}
	for _, ok := range given {
		if ok {
			return true
		}
	}
	return false
}

// grant is a row GRANT or REVOKE of SHOW GRANTS about privileges on an object, or the
// row of a role that PUBLIC has.
type grant struct {
	revoke     bool
	privileges []string
	target     string // text after ON, such as `db`.* or PROCEDURE `db`.`p`
	account    string // quoted account or role that has the grant
	// roleToPublic is set alone, for the row GRANT of a role to PUBLIC.
	roleToPublic bool
}

// parseGrants returns the grants of the rows without those of another shape, such as a
// role of an account. Another REVOKE row takes SELECT and TRIGGER back for any database:
// its target is empty.
func parseGrants(rows []string) []grant {
	var grants []grant
	for _, row := range rows {
		if g, ok := parseGrant(row); ok {
			grants = append(grants, g)
		} else if strings.HasPrefix(row, "REVOKE ") {
			grants = append(grants, grant{revoke: true,
				privileges: []string{selectPrivilege, triggerPrivilege}})
		} else if grantsToPublic(row) {
			grants = append(grants, grant{roleToPublic: true})
		}
	}
	return grants
}

// grantsToPublic tells whether the row, which is not a grant on an object, gives PUBLIC
// a role.
func grantsToPublic(row string) bool {
	rest, ok := strings.CutPrefix(row, "GRANT ")
	_, rest, to := cutUnquoted(rest, " TO ")
	grantee, _, _ := cutUnquoted(rest, " ")
	return ok && to && grantee == publicRole
}

// parseGrant returns the grant of the row, false for a row of another shape.
func parseGrant(row string) (grant, bool) {
	g := grant{}
	rest, ok := strings.CutPrefix(row, "GRANT ")
	end := " TO "
	if !ok {
		if rest, ok = strings.CutPrefix(row, "REVOKE "); !ok {
			return grant{}, false
		}
		g.revoke, end = true, " FROM "
	}
	list, rest, ok := cutUnquoted(rest, " ON ")
	if !ok {
		return grant{}, false
	}
	if g.target, rest, ok = cutUnquoted(rest, end); !ok {
		return grant{}, false
	}
	g.account, _, _ = cutUnquoted(rest, " ")
	for more := true; more; {
		var privilege string
		// MySQL separates its dynamic privileges with a comma without a space.
		privilege, list, more = cutUnquoted(list, ",")
		g.privileges = append(g.privileges, strings.TrimSpace(privilege))
	}
	return g, true
}

// ofAccount tells whether an account has the grant, not a role or PUBLIC.
func (g grant) ofAccount() bool {
	_, _, account := cutUnquoted(g.account, "@")
	return account
}

// grantee returns whose grants the server takes one of: the account, PUBLIC or "" for all
// the roles, as their rows do not tell the nesting. MariaDB merges a role of PUBLIC into
// it, so publicRoles joins PUBLIC to the roles.
func (g grant) grantee(publicRoles bool) string {
	if g.ofAccount() || g.account == publicRole && !publicRoles {
		return g.account
	}
	return ""
}

// has tells whether the grant has one of the privileges on the whole target: a privilege
// on columns has their list after its name.
func (g grant) has(privileges ...string) bool {
	return slices.ContainsFunc(g.privileges, func(p string) bool {
		return slices.Contains(privileges, p)
	})
}

// matches tells whether the target is a pattern of databases that the database matches.
// The server compares bytes: % is any bytes, _ is one byte, and a backslash takes the
// next byte as it is.
func (g grant) matches(database string) bool {
	pattern, ok := strings.CutSuffix(g.target, "`.*")
	if !ok || !strings.HasPrefix(pattern, "`") {
		return false
	}
	var re strings.Builder
	escaped := false
	for _, r := range byteRunes(strings.ReplaceAll(pattern[1:], "``", "`")) {
		switch {
		case escaped:
			re.WriteString(regexp.QuoteMeta(string(r)))
			escaped = false
		case r == '\\':
			escaped = true
		case r == '%':
			re.WriteString(".*")
		case r == '_':
			re.WriteString(".")
		default:
			re.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	match, err := regexp.MatchString("^(?s:"+re.String()+")$", string(byteRunes(database)))
	return err == nil && match
}

// byteRunes returns a character for each byte of s, as regexp matches characters.
func byteRunes(s string) []rune {
	runes := make([]rune, len(s))
	for i := range len(s) {
		runes[i] = rune(s[i])
	}
	return runes
}

// cutUnquoted is strings.Cut around the first sep outside the names in backticks.
func cutUnquoted(s, sep string) (before, after string, found bool) {
	quoted := false
	for i := range len(s) {
		if s[i] == '`' {
			quoted = !quoted
		}
		if !quoted && strings.HasPrefix(s[i:], sep) {
			return s[:i], s[i+len(sep):], true
		}
	}
	return s, "", false
}

// rightsRows is sessionRows for the check of the rights: the session of the client
// program runs no init-command of the option files, and a row keeps the line breaks of
// its names.
func (p *Place) rightsRows(ctx context.Context, queries ...string) ([]string, error) {
	if *p.cfg.Effective().Client == ClientDriver {
		return p.sessionRows(ctx, queries...)
	}
	var out bytes.Buffer
	err := p.runScript(ctx, clientProgram(p.family), sessionScript(queries), &out,
		noInitCommand)
	if err != nil {
		return nil, err
	}
	return quotedRows(out.String())
}

// quotedRows splits the output of the client into rows. A line break inside backticks
// belongs to the name, carriage return included. A backtick in a single-quoted string
// starts no name.
func quotedRows(out string) ([]string, error) {
	var rows []string
	start, quote := 0, byte(0)
	for i := 0; i < len(out); i++ {
		switch c := out[i]; {
		case quote == '\'' && c == '\\':
			i++
		case c == quote:
			quote = 0
		case quote == 0 && (c == '`' || c == '\''):
			quote = c
		case c == '\n' && quote != '`':
			if i > start {
				rows = append(rows, out[start:i])
			}
			start, quote = i+1, 0
		}
	}
	if quote == '`' {
		return nil, errUnexpected
	}
	if start < len(out) {
		rows = append(rows, out[start:])
	}
	return rows, nil
}

// sessionScript returns the statements of the session of the client program.
func sessionScript(queries []string) string {
	statements := append([]string{plainMode, quotedNames}, queries...)
	return strings.Join(statements, ";\n") + ";\n"
}

// sessionRows returns the rows of the only column of the queries, which run in one
// session of the client of the place after plainMode and quotedNames. The rows go to no
// record.
func (p *Place) sessionRows(ctx context.Context, queries ...string) ([]string, error) {
	if *p.cfg.Effective().Client != ClientDriver {
		return p.runBatch(ctx, clientProgram(p.family), sessionScript(queries))
	}
	var rows []string
	err := p.driverSession(ctx, func(run queryFunc) error {
		for _, setting := range []string{plainMode, quotedNames} {
			if _, err := run(ctx, setting); err != nil {
				return err
			}
		}
		for _, query := range queries {
			values, err := run(ctx, query)
			if err != nil {
				return err
			}
			rows = append(rows, values...)
		}
		return nil
	})
	return rows, err
}

// driverSession calls work with the function that runs a query on one new connection of
// the driver, which lives until work returns.
func (p *Place) driverSession(ctx context.Context, work func(run queryFunc) error) error {
	connector, err := p.driverConnector(ctx, p.target)
	if err != nil {
		return err
	}
	db := sql.OpenDB(connector)
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	return work(func(ctx context.Context, query string) ([]string, error) {
		return queryColumn(ctx, conn, query)
	})
}
