// cspell:ignore mysqlconn

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import "errors"

// triggerPrivilege shows the triggers of the tables of its target.
const triggerPrivilege = "TRIGGER"

// partialQuery asks whether the server has partial_revokes on, which SHOW GRANTS does not
// tell.
const partialQuery = "SELECT @@GLOBAL.partial_revokes" + allRows

// partialRevokes returns the value of the first row, which is that of partialQuery.
func partialRevokes(rows []string) (bool, error) {
	if len(rows) == 0 || rows[0] != "0" && rows[0] != "1" {
		return false, errUnexpected
	}
	return rows[0] == "1", nil
}

// CheckTriggers returns nil when the grants show every trigger of the database, otherwise
// an error with the privilege to grant. A database without triggers gets the error too,
// as the server does not tell about the hidden ones.
//
// Privileges on tables do not count, even on all of them: a table created after the check
// would lose its triggers without an error.
func (a RoutineAccess) CheckTriggers(database string) error {
	if !a.revoked(database, triggerPrivilege, allPrivileges) &&
		(a.onServer(triggerPrivilege, allPrivileges) ||
			a.onDatabase(database, triggerPrivilege, allPrivileges)) {
		return nil
	}
	return errors.New("the account may not see every trigger: grant TRIGGER ON " +
		a.hintTarget(database, triggerPrivilege, allPrivileges))
}
