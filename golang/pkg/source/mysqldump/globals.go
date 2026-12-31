// cspell:ignore infoschema mariadb mysqlconn mysqldump

// Package mysqldump is documented in mysqldump.go.
package mysqldump

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// userHost is an account by its user and host.
type userHost struct {
	user string
	host string
}

// internalHost is the host of all the internal accounts.
const internalHost = "localhost" // DevSkim: ignore DS162092

// internalAccounts are the accounts that a server of the family creates for itself:
// every server has them, and their restore would break the server, so _globals.sql
// leaves them out with all their grants.
var internalAccounts = map[mysqlconn.Family][]userHost{
	mysqlconn.FamilyMySQL: {{user: "mysql.infoschema", host: internalHost},
		{user: "mysql.session", host: internalHost},
		{user: "mysql.sys", host: internalHost}},
	mysqlconn.FamilyMariaDB: {{user: "mariadb.sys", host: internalHost}},
}

// globalsHead is the start of _globals.sql.
const globalsHead = "-- Accounts, grants and default roles of the server.\n" +
	"-- Load this file after the dumps of the databases: a grant on a table, a column\n" +
	"-- or a routine needs the object. The rows below load with utf8mb4 and an empty\n" +
	"-- sql_mode.\n" +
	"SET NAMES utf8mb4;\n" +
	"SET SESSION sql_mode = '';\n"

// Prefixes of the rows of the servers that globalsSQL changes or moves.
const (
	createUser     = "CREATE USER "
	createUserNew  = "CREATE USER IF NOT EXISTS "
	setDefaultRole = "SET DEFAULT ROLE "
)

// defaultRoleClause is the clause of the default roles in SHOW CREATE USER of MySQL.
const defaultRoleClause = " DEFAULT ROLE "

// errCreateRow is the error of globalsSQL on a row of SHOW CREATE USER that does not
// start with CREATE USER; the row is not in the error, as it may hold a hash.
var errCreateRow = errors.New("the row of SHOW CREATE USER does not start with " +
	strings.TrimSpace(createUser))

// dumpGlobals queries the accounts of the server of the place and writes them into file
// by globalsSQL. A failed query or write keeps the previous file.
func (s *Source) dumpGlobals(ctx context.Context, place *mysqlconn.Place,
	file string) (source.Artifact, error) {
	accounts, err := place.Accounts(ctx)
	if err != nil {
		return source.Artifact{}, err
	}
	if err := place.FixRoutineGrants(ctx, accounts); err != nil {
		return source.Artifact{}, err
	}
	text, err := globalsSQL(s.family, accounts)
	if err != nil {
		return source.Artifact{}, err
	}
	w, err := dump.Create(file, dump.WithKind(source.KindSQL), dump.WithTail(marker))
	if err != nil {
		return source.Artifact{}, err
	}
	if _, err := w.Write(text); err != nil {
		_ = w.Abort()
		return source.Artifact{}, err
	}
	return w.Commit(ctx)
}

// globalsSQL returns _globals.sql of the accounts without internalAccounts: the accounts,
// the grants and the default roles, the roles of MariaDB first. A default role needs the
// role and its grant, so it goes last.
func globalsSQL(f mysqlconn.Family, accounts []mysqlconn.Account) ([]byte, error) {
	var roleCreates, creates, roleGrants, grants, defaults []string
	for _, a := range accounts {
		if slices.Contains(internalAccounts[f], userHost{user: a.User, host: a.Host}) {
			continue
		}
		if a.Role {
			// PUBLIC exists on every server of MariaDB.
			if a.Name() != "PUBLIC" {
				roleCreates = append(roleCreates, "CREATE ROLE IF NOT EXISTS "+a.Name())
			}
			roleGrants = append(roleGrants, a.Grants...)
			continue
		}
		create, ok := strings.CutPrefix(a.Create, createUser)
		if !ok {
			return nil, fmt.Errorf("account %s: %w", a.Name(), errCreateRow)
		}
		create, roles := cutDefaultRole(create)
		creates = append(creates, createUserNew+create)
		if roles != "" {
			defaults = append(defaults, setDefaultRole+roles+" TO "+a.Name())
		}
		for _, row := range a.Grants {
			if strings.HasPrefix(row, setDefaultRole) {
				defaults = append(defaults, row)
				continue
			}
			grants = append(grants, row)
		}
	}
	var b strings.Builder
	b.WriteString(globalsHead)
	section(&b, "Accounts", slices.Concat(roleCreates, creates))
	section(&b, "Grants", slices.Concat(roleGrants, grants))
	section(&b, "Default roles", defaults)
	b.Write(marker)
	return []byte(b.String()), nil
}

// section writes an empty line, the comment with the title and the statements, each
// with a semicolon on its own line.
func section(b *strings.Builder, title string, statements []string) {
	b.WriteString("\n-- " + title + "\n")
	for _, s := range statements {
		b.WriteString(s + ";\n")
	}
}

// cutDefaultRole cuts the clause DEFAULT ROLE from the rest of SHOW CREATE USER of MySQL
// and returns the rest and the roles of the clause, "" without one. The quoted strings
// and names are skipped.
func cutDefaultRole(create string) (string, string) {
	for i := 0; i < len(create); i++ {
		switch {
		case isQuote(create[i]):
			i = closingQuote(create, i)
		case strings.HasPrefix(create[i:], defaultRoleClause):
			start := i + len(defaultRoleClause)
			end := start
			for end < len(create) && create[end] != ' ' {
				if isQuote(create[end]) {
					end = closingQuote(create, end)
				}
				end++
			}
			return create[:i] + create[end:], create[start:min(end, len(create))]
		}
	}
	return create, ""
}

// isQuote tells whether c starts a quoted string or name.
func isQuote(c byte) bool {
	return c == '\'' || c == '"' || c == '`'
}

// closingQuote returns the index of the quote that ends the quoted text that starts at
// i, the last index without one: a doubled quote stays inside, and so does a character
// after a backslash in a string.
func closingQuote(s string, i int) int {
	q := s[i]
	for j := i + 1; j < len(s); j++ {
		switch {
		case s[j] == '\\' && q != '`':
			j++
		case s[j] == q && j+1 < len(s) && s[j+1] == q:
			j++
		case s[j] == q:
			return j
		}
	}
	return len(s) - 1
}
