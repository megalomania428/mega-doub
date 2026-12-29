// cspell:ignore mariadb mysqlconn procs

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import (
	"context"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// nameColumn is a column of mysql.procs_priv with a name and its width in characters.
type nameColumn struct {
	name           string
	mysql, mariadb int
	// margin is how far below the width a cut name may end: the server does not store
	// a space at the end.
	margin int
}

// width returns the width of the column on a server of the family.
func (c nameColumn) width(f Family) int {
	if f == FamilyMariaDB {
		return c.mariadb
	}
	return c.mysql
}

// nameColumns are the columns of the names in the order of the fields of a row of
// routineGrantsQuery.
var nameColumns = []nameColumn{{"User", 32, 128, 0}, {"Host", 255, 255, 0},
	{"Db", 64, 64, 1}, {"Routine_name", 64, 64, 1}}

// routineTypes are the words before the name of a routine in the rows of SHOW GRANTS.
var routineTypes = []string{"PROCEDURE", "FUNCTION", "PACKAGE", "PACKAGE BODY", "LIBRARY"}

// routineGrantsQuery returns the query of the rows of mysql.procs_priv with a name beyond
// ASCII. A row has for each name its hex, the hex of its latin1 bytes, empty if latin1
// lacks a character, and its length, then the type, the privileges and
// lower_case_table_names.
func routineGrantsQuery() string {
	var fields, beyond []string
	for _, c := range nameColumns {
		fields = append(fields, fmt.Sprintf("HEX(%[1]s), IF(HEX(CONVERT(CONVERT(%[1]s "+
			"USING latin1) USING utf8mb4)) = HEX(%[1]s), HEX(CONVERT(%[1]s USING latin1)), "+
			"''), CHAR_LENGTH(%[1]s)", c.name))
		beyond = append(beyond, fmt.Sprintf("LENGTH(%[1]s) <> CHAR_LENGTH(%[1]s)", c.name))
	}
	return "SELECT CONCAT_WS(':', " + strings.Join(fields, ", ") +
		", Routine_type, Proc_priv, @@lower_case_table_names) " +
		"FROM mysql.procs_priv WHERE " +
		strings.Join(beyond, " OR ") +
		" ORDER BY HEX(User), HEX(Host), HEX(Db), HEX(Routine_name), HEX(Routine_type)" +
		allRows
}

// FixRoutineGrants replaces the grants on routines with a name beyond ASCII by those of
// mysql.procs_priv. The servers store these names as latin1, so SHOW GRANTS damages or
// loses them after FLUSH PRIVILEGES or a restart.
//
// A name that the server may have cut off is an error, see nameColumn. So is a
// grant of SHOW GRANTS without its row: the table merges some names, such as ъ and њ.
// Rows and grants are matched as the server tells the objects apart.
func (p *Place) FixRoutineGrants(ctx context.Context, accounts []Account) error {
	rows, err := p.sessionRows(ctx, routineGrantsQuery())
	if err == nil {
		err = fixRoutineGrants(p.family, accounts, rows)
	}
	if err != nil {
		return fmt.Errorf("query routine grants: %w", err)
	}
	return nil
}

// fixRoutineGrants is FixRoutineGrants with the rows of routineGrantsQuery. A row without
// its account is left from a dropped one, unless its user may be cut off.
func fixRoutineGrants(f Family, accounts []Account, rows []string) error {
	fixed := make([][]routineGrant, len(accounts))
	for _, row := range rows {
		g, err := parseRoutineGrant(f, row)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(accounts, func(a Account) bool {
			return a.User == g.user && strings.EqualFold(a.Host, g.host)
		})
		switch {
		case i >= 0:
			fixed[i] = append(fixed[i], g)
		case g.userCut:
			return cutOffError(nameColumns[0], g.user)
		}
	}
	for i := range accounts {
		a := &accounts[i]
		grants := make([]string, 0, len(a.Grants)+len(fixed[i]))
		for _, row := range a.Grants {
			if !damagedGrant(row) {
				grants = append(grants, row)
				continue
			}
			if !slices.ContainsFunc(fixed[i], func(g routineGrant) bool {
				return g.shownAs(row)
			}) {
				return fmt.Errorf("%s: mysql.procs_priv lacks a grant of SHOW GRANTS",
					a.Name())
			}
		}
		for _, g := range fixed[i] {
			grants = append(grants, g.statement(*a))
		}
		a.Grants = grants
	}
	return nil
}

// damagedGrant tells whether the row of SHOW GRANTS is a grant on a routine with a name
// beyond ASCII, which mysql.procs_priv holds too.
func damagedGrant(row string) bool {
	g, ok := parseGrant(row)
	return ok && slices.ContainsFunc(routineTypes, func(typ string) bool {
		return strings.HasPrefix(g.target, typ+" ")
	}) && !isASCII(row)
}

// isASCII tells whether s has only bytes of ASCII.
func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf })
}

// routineGrant is a row of mysql.procs_priv.
type routineGrant struct {
	user, host, database, routine string
	rawDatabase, rawRoutine       string // names as the table holds them
	typ                           string
	privileges                    []string // in upper case, without Grant
	grantOption                   bool
	foldDatabase                  bool // the server ignores the case of database names
	userCut                       bool // user is whole only if its account exists
}

// parseRoutineGrant returns the grant of a row of routineGrantsQuery.
func parseRoutineGrant(f Family, row string) (routineGrant, error) {
	fields := strings.Split(row, ":")
	if len(fields) != 3*len(nameColumns)+3 {
		return routineGrant{}, errUnexpected
	}
	names, raws := make([]string, len(nameColumns)), make([]string, len(nameColumns))
	for i, c := range nameColumns {
		raw, err := hex.DecodeString(fields[3*i])
		if err != nil {
			return routineGrant{}, errUnexpected
		}
		raws[i] = string(raw)
		if names[i], err = c.decode(f, raws[i], fields[3*i+1], fields[3*i+2]); err != nil {
			return routineGrant{}, err
		}
	}
	g := routineGrant{user: names[0], host: names[1], database: names[2],
		routine: names[3], rawDatabase: raws[2], rawRoutine: raws[3],
		typ: fields[len(fields)-3]}
	// The length of User is the third field.
	g.userCut = !isASCII(raws[0]) && fields[2] == strconv.Itoa(nameColumns[0].width(f)-1)
	if !slices.Contains(routineTypes, g.typ) {
		return routineGrant{}, errUnexpected
	}
	switch fields[len(fields)-1] {
	case "0":
	case "1", "2":
		g.foldDatabase = true
	default:
		return routineGrant{}, errUnexpected
	}
	for privilege := range strings.SplitSeq(fields[len(fields)-2], ",") {
		switch privilege {
		case "":
		case "Grant":
			g.grantOption = true
		default:
			g.privileges = append(g.privileges, strings.ToUpper(privilege))
		}
	}
	return g, nil
}

// decode returns the name of the column for its text in the table and the other fields of
// routineGrantsQuery. Its bytes as latin1 are the name when they are UTF-8; otherwise the
// table holds the name as it is, such as after a repair by hand.
func (c nameColumn) decode(f Family, name, latin, length string) (string, error) {
	decoded, err := hex.DecodeString(latin)
	if err != nil {
		return "", errUnexpected
	}
	n, err := strconv.Atoi(length)
	if err != nil {
		return "", errUnexpected
	}
	if isASCII(name) {
		return name, nil
	}
	if len(decoded) > 0 && utf8.Valid(decoded) {
		name = string(decoded)
	}
	if n >= c.width(f)-c.margin {
		return "", cutOffError(c, name)
	}
	return name, nil
}

// cutOffError is the error of a name of the column that the server may have cut off.
func cutOffError(c nameColumn, name string) error {
	return fmt.Errorf("%s %q of mysql.procs_priv: the server may have cut the name off",
		c.name, name)
}

// target returns the text after ON in a row of SHOW GRANTS for a routine of g.typ.
func (g routineGrant) target(database, routine string) string {
	return g.typ + " " + quoteName(database) + "." + quoteName(routine)
}

// shownAs tells whether the row of SHOW GRANTS is about the routine of g, with its names
// as they are or as the table holds them.
func (g routineGrant) shownAs(row string) bool {
	shown, _ := parseGrant(row)
	object, ok := parseRoutineObject(shown.target)
	return ok && object.typ == g.typ && (g.names(object, g.database, g.routine) ||
		g.names(object, g.rawDatabase, g.rawRoutine))
}

// names tells whether object has the database and the routine. The server prints a
// routine in lower case, and a database too unless it tells the case of its name apart.
func (g routineGrant) names(object routineObject, database, routine string) bool {
	return (object.database == database ||
		g.foldDatabase && sameFold(object.database, database)) &&
		sameFold(object.routine, routine)
}

// sameFold tells whether the names differ in case only. The server prints İ as i, which
// strings.EqualFold tells apart.
func sameFold(a, b string) bool {
	return strings.EqualFold(strings.ToLower(a), strings.ToLower(b))
}

// routineObject is the object of a grant on a routine in a row of SHOW GRANTS.
type routineObject struct {
	typ, database, routine string
}

// parseRoutineObject returns the object of the target of a grant, false for another
// shape. MariaDB with sql_quote_show_create off quotes only the names that need it.
func parseRoutineObject(target string) (routineObject, bool) {
	var object routineObject
	var names string
	// PACKAGE BODY follows PACKAGE in routineTypes, so it wins over it.
	for _, typ := range routineTypes {
		if rest, ok := strings.CutPrefix(target, typ+" "); ok {
			object.typ, names = typ, rest
		}
	}
	database, rest, databaseOK := cutName(names)
	rest, dot := strings.CutPrefix(rest, ".")
	routine, rest, routineOK := cutName(rest)
	object.database, object.routine = database, routine
	return object, databaseOK && dot && routineOK && rest == ""
}

// cutName cuts the name, quoted by backticks or not, from the start of s.
func cutName(s string) (name, rest string, ok bool) {
	rest, quoted := strings.CutPrefix(s, "`")
	if !quoted {
		end := strings.IndexAny(s, ".` ")
		if end < 0 {
			end = len(s)
		}
		return s[:end], s[end:], end > 0
	}
	var b strings.Builder
	for {
		part, after, found := strings.Cut(rest, "`")
		if !found {
			return "", "", false
		}
		b.WriteString(part)
		if rest, found = strings.CutPrefix(after, "`"); !found {
			return b.String(), after, true
		}
		b.WriteByte('`')
	}
}

// statement returns the row GRANT of g for the account.
func (g routineGrant) statement(a Account) string {
	privileges := "USAGE"
	if len(g.privileges) > 0 {
		privileges = strings.Join(g.privileges, ", ")
	}
	row := "GRANT " + privileges + " ON " + g.target(g.database, g.routine) + " TO " +
		a.Name()
	if g.grantOption {
		row += " WITH GRANT OPTION"
	}
	return row
}
