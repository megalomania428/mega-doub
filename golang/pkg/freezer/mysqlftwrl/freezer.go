// cspell:ignore binlog ftwrl gtid mariadb mysqlconn mysqlftwrl

// Package mysqlftwrl is documented in mysqlftwrl.go.
package mysqlftwrl

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// statusName is the name of the result file in the directory of the source.
const statusName = "binlog_status.yaml"

// waitTimeout is wait_timeout of the session, the largest one of the server: an idle
// session in the window must not end, max_freeze bounds the window.
const waitTimeout = 31536000

// lockWaitTimeoutError is the number of the error of the server after lock_wait_timeout.
const lockWaitTimeoutError = 1205

// The statements and queries of the session and the columns of their rows.
const (
	lockQuery          = "FLUSH TABLES WITH READ LOCK"
	unlockQuery        = "UNLOCK TABLES"
	mysqlStatusQuery   = "SHOW BINARY LOG STATUS"
	mariadbStatusQuery = "SHOW BINLOG STATUS"
	mariadbGTIDQuery   = "SELECT @@GLOBAL.gtid_binlog_pos AS gtid"
	fileColumn         = "File"
	positionColumn     = "Position"
	mysqlGTIDColumn    = "Executed_Gtid_Set"
	mariadbGTIDColumn  = "gtid"
)

// errLost is the error of Thaw when the session of the lock is gone: the window was not
// protected.
var errLost = errors.New("global read lock was lost before thaw")

// session is the session of the server that holds the lock, a *mysqlconn.Session; see
// its methods. The methods except Abort run one at a time.
type session interface {
	Version() mysqlconn.Version
	Exec(ctx context.Context, query string) error
	Query(ctx context.Context, query string) ([]map[string]string, error)
	Abort()
	Close() error
}

// opener opens a session.
type opener func(ctx context.Context) (session, error)

// status is the content of the result file: binlog is on or off, the coordinates and
// GTID only with the binary log, GTID only when it is not empty.
type status struct {
	Binlog   string `yaml:"binlog"`
	File     string `yaml:"file,omitempty"`
	Position uint64 `yaml:"position,omitempty"`
	GTID     string `yaml:"gtid,omitempty"`
}

// freezer is the provider of a configuration. The mutex is held for a whole call, so a
// concurrent Thaw waits for the first one and returns its result.
type freezer struct {
	dir      string
	lockWait time.Duration
	// open opens the session; the tests replace it.
	open opener

	mu sync.Mutex
	// frozen is set by a successful Freeze, which leaves the session in sess.
	frozen bool
	sess   session
	// watched is the context of the successful Freeze; unwatch stops the abort of the
	// session at its end.
	watched context.Context
	unwatch func() bool
	// thawed is set by the first Thaw after a successful Freeze, thawErr is its result.
	thawed  bool
	thawErr error
}

// Name implements hook.Freezer.
func (f *freezer) Name() string {
	return Provider
}

// Freeze closes the session of a previous Freeze without Thaw, removes the result file,
// opens the session and takes the lock. On an error it closes the session, which drops
// a lock that the server may keep after the error, such as MySQL after
// lock_wait_timeout. After the lock, the end of ctx aborts the session and the server
// drops the lock.
func (f *freezer) Freeze(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sess != nil {
		f.unwatch()
		_ = f.sess.Close()
	}
	f.frozen, f.sess, f.watched, f.unwatch = false, nil, nil, nil
	f.thawed, f.thawErr = false, nil
	if err := removeStatus(f.dir); err != nil {
		return err
	}
	s, err := f.open(ctx)
	if err != nil {
		return err
	}
	if err := f.lock(ctx, s); err != nil {
		_ = s.Close()
		return err
	}
	f.frozen, f.sess, f.watched = true, s, ctx
	f.unwatch = context.AfterFunc(ctx, s.Abort)
	return nil
}

// lock sets the timeouts of the session and takes FLUSH TABLES WITH READ LOCK.
func (f *freezer) lock(ctx context.Context, s session) error {
	query := fmt.Sprintf("SET SESSION wait_timeout = %d, lock_wait_timeout = %d",
		waitTimeout, int64(f.lockWait/time.Second))
	if err := s.Exec(ctx, query); err != nil {
		return fmt.Errorf("set session timeouts: %w", err)
	}
	err := s.Exec(ctx, lockQuery)
	var me *mysql.MySQLError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &me) && me.Number == lockWaitTimeoutError:
		return fmt.Errorf("take global read lock: lock_wait_timeout of %s exceeded: %w",
			f.lockWait, err)
	default:
		return fmt.Errorf("take global read lock: %w", err)
	}
}

// Thaw reads the coordinates in the session of Freeze, releases the lock, closes the
// session and writes the result file. It does nothing after a failed Freeze or without
// a Freeze, and a repeated Thaw returns the result of the first one. A failed Thaw
// leaves no result file, even one that the work of the window has put in the directory,
// for example with a copy of a restored data directory.
func (f *freezer) Thaw(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.frozen && !f.thawed {
		f.thawed, f.thawErr = true, f.release(ctx)
		if f.thawErr != nil {
			if err := removeStatus(f.dir); err != nil {
				f.thawErr = errors.Join(f.thawErr, err)
			}
		}
	}
	return f.thawErr
}

// release closes the session in any case. The coordinates come from the session that
// held the lock, so their query proves that the lock lasted the window; a failed query
// leaves no result file. The end of ctx of Freeze aborts the session until the query
// and UNLOCK TABLES end, so a hung query does not keep the lock. A failed UNLOCK TABLES
// fails Thaw without the result file: the session may be gone without a close, and the
// server then keeps the lock until it detects that.
func (f *freezer) release(ctx context.Context) error {
	s := f.sess
	f.sess = nil
	var (
		st        status
		err       error
		unlockErr error
	)
	lost := f.watched.Err() != nil
	if !lost {
		if st, err = readStatus(ctx, s); err == nil {
			unlockErr = s.Exec(ctx, unlockQuery)
		}
	}
	if !f.unwatch() || lost {
		_ = s.Close()
		return fmt.Errorf("%w: the session was closed: %w", errLost, f.watched.Err())
	}
	_ = s.Close()
	if err != nil {
		return fmt.Errorf("%w: %w", errLost, err)
	}
	if unlockErr != nil {
		return fmt.Errorf("unlock tables: %w", unlockErr)
	}
	return writeStatus(ctx, f.dir, st)
}

// readStatus reads the coordinates of the binary log by the family of the server: no
// row means that the binary log is off. MySQL gives GTID in the same row with line
// breaks between the servers, which are dropped; MariaDB gives it in gtid_binlog_pos.
func readStatus(ctx context.Context, s session) (status, error) {
	statusQuery, mariadb := mysqlStatusQuery, false
	if s.Version().Family == mysqlconn.FamilyMariaDB {
		statusQuery, mariadb = mariadbStatusQuery, true
	}
	rows, err := s.Query(ctx, statusQuery)
	switch {
	case err != nil:
		return status{}, fmt.Errorf("read binary log status: %w", err)
	case len(rows) == 0:
		return status{Binlog: "off"}, nil
	case len(rows) > 1:
		return status{}, fmt.Errorf("read binary log status: %d rows", len(rows))
	}
	row := rows[0]
	st := status{Binlog: "on", File: row[fileColumn]}
	position, err := strconv.ParseUint(row[positionColumn], 10, 64)
	if st.File == "" || err != nil {
		return status{}, fmt.Errorf("read binary log status: unexpected row %q", row)
	}
	st.Position = position
	gtid := row[mysqlGTIDColumn]
	if mariadb {
		gtidRows, err := s.Query(ctx, mariadbGTIDQuery)
		if err != nil {
			return status{}, fmt.Errorf("read gtid_binlog_pos: %w", err)
		}
		if len(gtidRows) != 1 {
			return status{}, fmt.Errorf("read gtid_binlog_pos: %d rows", len(gtidRows))
		}
		gtid = gtidRows[0][mariadbGTIDColumn]
	}
	st.GTID = strings.NewReplacer("\n", "", "\r", "").Replace(gtid)
	return st, nil
}

// removeStatus removes the result file from dir; a missing file is not an error.
func removeStatus(dir string) error {
	err := os.Remove(filepath.Join(dir, statusName))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", statusName, err)
	}
	return nil
}

// writeStatus writes the result file atomically; on an error the file does not stay.
func writeStatus(ctx context.Context, dir string, st status) error {
	if err := commitStatus(ctx, filepath.Join(dir, statusName), st); err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", statusName, err), removeStatus(dir))
	}
	return nil
}

// commitStatus writes st to path through a part file of pkg/dump.
func commitStatus(ctx context.Context, path string, st status) error {
	text, err := yaml.Dump(st)
	if err != nil {
		return err
	}
	w, err := dump.Create(path, dump.WithKind(source.KindStream))
	if err != nil {
		return err
	}
	_, err = w.Write(text)
	if err == nil {
		_, err = w.Commit(ctx)
	}
	if err != nil {
		_ = w.Abort()
	}
	return err
}
