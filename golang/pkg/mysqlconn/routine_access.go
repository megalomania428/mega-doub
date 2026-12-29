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

// errNoUser is the error of a session without a user name, such as an anonymous one: the
// dump program takes an empty --user in its own way.
var errNoUser = errors.New("the session has no user name: set user")

// routineSeries is the oldest checked series of MariaDB with SHOW CREATE ROUTINE.
var routineSeries = Version{Family: FamilyMariaDB, Major: 11, Minor: 4}

// RoutineAccess tells in which databases the account of a place sees every routine. The
// dump programs skip the others without an error, and no query tells about them.
type RoutineAccess struct {
	version Version
	grants  []grant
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
	queries := []string{"SHOW GRANTS"}
	if ask {
		queries = []string{userQuery, "SHOW GRANTS"}
	}
	rows, err := p.sessionRows(ctx, queries...)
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
	selects, revoked := false, false
	for _, g := range a.grants {
		switch {
		case g.revoke:
			// partial_revokes takes a privilege on *.* back for one database. A name that
			// matches only as a pattern counts too: a false error is better than a loss.
			revoked = revoked || g.has(selectPrivilege, allPrivileges) &&
				(g.target == "" || g.target == quoteName(database)+".*" || g.matches(database))
		case g.target == "*.*":
			if g.has(showRoutine) {
				return nil
			}
			selects = selects || g.has(selectPrivilege, allPrivileges)
		}
	}
	if selects && !revoked {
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
		// GRANT takes the name as a pattern: a name as it is would match other databases.
		pattern := strings.NewReplacer(`\`, `\\`, "_", `\_`, "%", `\%`).Replace(database)
		hint += " or SHOW CREATE ROUTINE ON " + quoteName(pattern) + ".*"
	}
	return errors.New("the account may not see every routine: " + hint)
}

// onDatabase tells whether the grants give one of the privileges on the database. The
// server applies one matching grant of an account, so all of them must have it. The
// grants of the account, its roles and PUBLIC add up.
func (a RoutineAccess) onDatabase(database string, privileges ...string) bool {
	given := map[string]bool{}
	for _, g := range a.grants {
		if g.revoke || !g.matches(database) {
			continue
		}
		before, seen := given[g.account]
		given[g.account] = g.has(privileges...) && (before || !seen)
	}
	for _, ok := range given {
		if ok {
			return true
		}
	}
	return false
}

// grant is a row GRANT or REVOKE of SHOW GRANTS about privileges on an object.
type grant struct {
	revoke     bool
	privileges []string
	target     string // text after ON, such as `db`.* or PROCEDURE `db`.`p`
	account    string // quoted account or role that has the grant
}

// parseGrants returns the grants of the rows without the rows of another shape, such as
// the grant of a role. A row REVOKE of another shape takes SELECT back for any database:
// its target is empty.
func parseGrants(rows []string) []grant {
	var grants []grant
	for _, row := range rows {
		if g, ok := parseGrant(row); ok {
			grants = append(grants, g)
		} else if strings.HasPrefix(row, "REVOKE ") {
			grants = append(grants, grant{revoke: true, privileges: []string{selectPrivilege}})
		}
	}
	return grants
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

// sessionRows returns the rows of the only column of the queries, which run in one
// session of the client of the place after plainMode and quotedNames. The rows go to no
// record.
func (p *Place) sessionRows(ctx context.Context, queries ...string) ([]string, error) {
	if *p.cfg.Effective().Client != ClientDriver {
		return p.runBatch(ctx, clientProgram(p.family),
			strings.Join(append([]string{plainMode, quotedNames}, queries...), ";\n")+";\n")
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
