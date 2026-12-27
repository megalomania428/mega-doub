// cspell:ignore binlog ftwrl gtid mariadb mysqlconn mysqlftwrl

package mysqlftwrl

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

// setQuery is the statement of the timeouts with lock_wait_timeout 1m0s.
const setQuery = "SET SESSION wait_timeout = 31536000, lock_wait_timeout = 60"

// errFake is an error of a statement in the tests.
var errFake = errors.New("fake failure")

// lockWaitError is the error of the server after lock_wait_timeout.
var lockWaitError = &mysql.MySQLError{Number: lockWaitTimeoutError,
	SQLState: [5]byte{'H', 'Y', '0', '0', '0'},
	Message:  "Lock wait timeout exceeded; try restarting transaction"}

// The rows of the queries of the coordinates in the tests.
var (
	mysqlRows = map[string][]map[string]string{mysqlStatusQuery: {{
		fileColumn: "binlog.000003", positionColumn: "157", "Binlog_Do_DB": "",
		"Binlog_Ignore_DB": "", mysqlGTIDColumn: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5,\n" +
			"5a2b7c10-71ca-11e1-9e33-c80aa9429562:1-3"}}}
	mariadbRows = map[string][]map[string]string{
		mariadbStatusQuery: {{fileColumn: "mysql-bin.000002", positionColumn: "1042",
			"Binlog_Do_DB": "", "Binlog_Ignore_DB": ""}},
		mariadbGTIDQuery: {{mariadbGTIDColumn: "0-1-8"}},
	}
)

// fakeSession is the session of the tests: it records the calls and answers by its
// fields; a query or a statement fails with the error of ctx after its end.
type fakeSession struct {
	family  mysqlconn.Family
	errs    map[string]error
	rows    map[string][]map[string]string
	mu      sync.Mutex
	calls   []string
	once    sync.Once
	aborted chan struct{}
	// hang is a query that waits for Abort or the end of ctx and then fails; hanging is
	// closed when it starts.
	hang    string
	hanging chan struct{}
}

// newFake returns a session of a server of family with rows.
func newFake(family mysqlconn.Family, rows map[string][]map[string]string) *fakeSession {
	return &fakeSession{family: family, rows: rows, errs: map[string]error{},
		aborted: make(chan struct{}), hanging: make(chan struct{})}
}

func (s *fakeSession) record(call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
}

// Calls returns the recorded calls.
func (s *fakeSession) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

func (s *fakeSession) Version() mysqlconn.Version {
	return mysqlconn.Version{Family: s.family, Major: 8, Minor: 4, Patch: 13}
}

func (s *fakeSession) Exec(ctx context.Context, query string) error {
	s.record("exec " + query)
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.errs[query]
}

func (s *fakeSession) Query(ctx context.Context,
	query string) ([]map[string]string, error) {
	s.record("query " + query)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if query == s.hang {
		close(s.hanging)
		select {
		case <-s.aborted:
			return nil, errFake
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := s.errs[query]; err != nil {
		return nil, err
	}
	return s.rows[query], nil
}

func (s *fakeSession) Abort() {
	s.record("abort")
	s.once.Do(func() { close(s.aborted) })
}

func (s *fakeSession) Close() error {
	s.record("close")
	return nil
}

// newTestFreezer returns the freezer of a temporary directory with lock_wait_timeout
// 1m0s whose opener returns s or fails with openErr.
func newTestFreezer(t *testing.T, s *fakeSession, openErr error) *freezer {
	t.Helper()
	return &freezer{dir: t.TempDir(), lockWait: time.Minute,
		open: func(context.Context) (session, error) {
			if openErr != nil {
				return nil, openErr
			}
			return s, nil
		}}
}

// statusText returns the content of the result file and whether it exists.
func statusText(t *testing.T, dir string) (string, bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, statusName))
	if errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data), true
}

// putStale puts a result file in dir as the work of the window may do, for example with
// a copy of a restored data directory.
func putStale(t *testing.T, dir string) {
	t.Helper()
	err := os.WriteFile(filepath.Join(dir, statusName), []byte("binlog: 'off'\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}
}

// frozenCalls are the calls of a successful Freeze.
var frozenCalls = []string{"exec " + setQuery, "exec " + lockQuery}

func Test_freezer_Freeze(t *testing.T) {
	tests := []struct {
		name      string
		openErr   error
		errs      map[string]error
		wantErr   string
		wantCalls []string
	}{
		{name: "lock", wantCalls: frozenCalls},
		{name: "open fails", openErr: errFake, wantErr: "fake failure"},
		{name: "timeouts fail", errs: map[string]error{setQuery: errFake},
			wantErr:   "set session timeouts: fake failure",
			wantCalls: []string{"exec " + setQuery, "close"}},
		{name: "lock wait timeout", errs: map[string]error{lockQuery: lockWaitError},
			wantErr:   "take global read lock: lock_wait_timeout of 1m0s exceeded: ",
			wantCalls: append(slices.Clone(frozenCalls), "close")},
		{name: "lock fails", errs: map[string]error{lockQuery: errFake},
			wantErr:   "take global read lock: fake failure",
			wantCalls: append(slices.Clone(frozenCalls), "close")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newFake(mysqlconn.FamilyMySQL, mysqlRows)
			for query, err := range tt.errs {
				s.errs[query] = err
			}
			f := newTestFreezer(t, s, tt.openErr)
			old := filepath.Join(f.dir, statusName)
			if err := os.WriteFile(old, []byte("binlog: 'off'\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			err := f.Freeze(context.Background())
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("freezer.Freeze() error = %v", err)
			case tt.wantErr != "" && (err == nil || !strings.HasPrefix(err.Error(),
				tt.wantErr)):
				t.Fatalf("freezer.Freeze() error = %v, want prefix %q", err, tt.wantErr)
			}
			if _, ok := statusText(t, f.dir); ok {
				t.Errorf("%s after freezer.Freeze() exists, want it removed", statusName)
			}
			if got := s.Calls(); !slices.Equal(got, tt.wantCalls) {
				t.Errorf("calls of freezer.Freeze() = %q, want %q", got, tt.wantCalls)
			}
			if tt.wantErr == "" {
				return
			}
			if err := f.Thaw(context.Background()); err != nil {
				t.Errorf("freezer.Thaw() after a failed Freeze error = %v, want nil", err)
			}
			if got := s.Calls(); !slices.Equal(got, tt.wantCalls) {
				t.Errorf("calls after freezer.Thaw() = %q, want %q", got, tt.wantCalls)
			}
		})
	}
}

func Test_freezer_Freeze_lockWaitError(t *testing.T) {
	s := newFake(mysqlconn.FamilyMySQL, nil)
	s.errs[lockQuery] = lockWaitError
	err := newTestFreezer(t, s, nil).Freeze(context.Background())
	var me *mysql.MySQLError
	if !errors.As(err, &me) || me.Number != lockWaitTimeoutError {
		t.Errorf("freezer.Freeze() error = %v, want the server error 1205 in it", err)
	}
}

func Test_freezer_Thaw(t *testing.T) {
	mysqlStatus := status{Binlog: "on", File: "binlog.000003", Position: 157,
		GTID: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5," +
			"5a2b7c10-71ca-11e1-9e33-c80aa9429562:1-3"}
	noGTID := map[string][]map[string]string{mysqlStatusQuery: {{fileColumn: "binlog.000003",
		positionColumn: "157", mysqlGTIDColumn: ""}}}
	mariadbNoGTID := map[string][]map[string]string{
		mariadbStatusQuery: mariadbRows[mariadbStatusQuery],
		mariadbGTIDQuery:   {{mariadbGTIDColumn: ""}},
	}
	twoRows := map[string][]map[string]string{mysqlStatusQuery: {
		mysqlRows[mysqlStatusQuery][0], mysqlRows[mysqlStatusQuery][0]}}
	badPosition := map[string][]map[string]string{mysqlStatusQuery: {{
		fileColumn: "binlog.000003", positionColumn: "x"}}}
	mysqlThawed := []string{"query " + mysqlStatusQuery, "exec " + unlockQuery, "close"}
	mariadbThawed := []string{"query " + mariadbStatusQuery, "query " + mariadbGTIDQuery,
		"exec " + unlockQuery, "close"}
	mysqlLost := []string{"query " + mysqlStatusQuery, "close"}
	tests := []struct {
		name      string
		family    mysqlconn.Family
		rows      map[string][]map[string]string
		errs      map[string]error
		wantText  string // the exact file, "" to compare wantStatus
		want      status
		wantErr   string
		wantLost  error // a cause that the error of a lost session must hold
		wantCalls []string
	}{
		{name: "mysql with gtid", family: mysqlconn.FamilyMySQL, rows: mysqlRows,
			want: mysqlStatus, wantCalls: mysqlThawed},
		{name: "mysql without gtid", family: mysqlconn.FamilyMySQL, rows: noGTID,
			wantText:  "binlog: 'on'\nfile: binlog.000003\nposition: 157\n",
			wantCalls: mysqlThawed},
		{name: "mysql binlog off", family: mysqlconn.FamilyMySQL,
			wantText: "binlog: 'off'\n", wantCalls: mysqlThawed},
		{name: "mariadb with gtid", family: mysqlconn.FamilyMariaDB, rows: mariadbRows,
			want: status{Binlog: "on", File: "mysql-bin.000002", Position: 1042,
				GTID: "0-1-8"}, wantCalls: mariadbThawed},
		{name: "mariadb without gtid", family: mysqlconn.FamilyMariaDB, rows: mariadbNoGTID,
			want:      status{Binlog: "on", File: "mysql-bin.000002", Position: 1042},
			wantCalls: mariadbThawed},
		{name: "mariadb binlog off", family: mysqlconn.FamilyMariaDB,
			wantText:  "binlog: 'off'\n",
			wantCalls: []string{"query " + mariadbStatusQuery, "exec " + unlockQuery, "close"}},
		{name: "lost session", family: mysqlconn.FamilyMySQL, rows: mysqlRows,
			errs: map[string]error{mysqlStatusQuery: mysql.ErrInvalidConn},
			wantErr: "global read lock was lost before thaw: read binary log status: " +
				"invalid connection", wantLost: mysql.ErrInvalidConn, wantCalls: mysqlLost},
		{name: "gtid of mariadb fails", family: mysqlconn.FamilyMariaDB, rows: mariadbRows,
			errs: map[string]error{mariadbGTIDQuery: errFake},
			wantErr: "global read lock was lost before thaw: read gtid_binlog_pos: " +
				"fake failure", wantLost: errFake, wantCalls: []string{
				"query " + mariadbStatusQuery, "query " + mariadbGTIDQuery, "close"}},
		{name: "two rows", family: mysqlconn.FamilyMySQL, rows: twoRows,
			wantErr:   "global read lock was lost before thaw: read binary log status: 2 rows",
			wantCalls: mysqlLost},
		{name: "unexpected position", family: mysqlconn.FamilyMySQL, rows: badPosition,
			wantErr: "global read lock was lost before thaw: read binary log status: " +
				"unexpected row", wantCalls: mysqlLost},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newFake(tt.family, tt.rows)
			for query, err := range tt.errs {
				s.errs[query] = err
			}
			f := newTestFreezer(t, s, nil)
			if err := f.Freeze(context.Background()); err != nil {
				t.Fatalf("freezer.Freeze() error = %v", err)
			}
			if tt.wantErr != "" {
				putStale(t, f.dir)
			}
			wantCalls := slices.Concat(frozenCalls, tt.wantCalls)
			for i := range 2 {
				err := f.Thaw(context.Background())
				switch {
				case tt.wantErr == "" && err != nil:
					t.Fatalf("freezer.Thaw() call %d error = %v", i+1, err)
				case tt.wantErr != "" && (err == nil || !strings.HasPrefix(err.Error(),
					tt.wantErr)):
					t.Fatalf("freezer.Thaw() call %d error = %v, want prefix %q", i+1, err,
						tt.wantErr)
				case tt.wantErr != "" && !errors.Is(err, errLost):
					t.Errorf("freezer.Thaw() error = %v, want errLost in it", err)
				case tt.wantLost != nil && !errors.Is(err, tt.wantLost):
					t.Errorf("freezer.Thaw() error = %v, want %v in it", err, tt.wantLost)
				}
				if got := s.Calls(); !slices.Equal(got, wantCalls) {
					t.Errorf("calls after freezer.Thaw() call %d = %q, want %q", i+1, got,
						wantCalls)
				}
			}
			text, ok := statusText(t, f.dir)
			switch {
			case tt.wantErr != "":
				if ok {
					t.Errorf("%s = %q after a failed Thaw, want none", statusName, text)
				}
			case tt.wantText != "":
				if text != tt.wantText {
					t.Errorf("%s = %q, want %q", statusName, text, tt.wantText)
				}
			default:
				var got status
				if err := yaml.Load([]byte(text), &got); err != nil {
					t.Fatalf("load %s %q: %v", statusName, text, err)
				}
				if !reflect.DeepEqual(got, tt.want) {
					t.Errorf("%s = %+v, want %+v", statusName, got, tt.want)
				}
			}
		})
	}
}

func Test_freezer_Freeze_canceled(t *testing.T) {
	s := newFake(mysqlconn.FamilyMySQL, mysqlRows)
	f := newTestFreezer(t, s, nil)
	ctx, cancel := context.WithCancel(context.Background())
	if err := f.Freeze(ctx); err != nil {
		t.Fatalf("freezer.Freeze() error = %v", err)
	}
	putStale(t, f.dir)
	cancel()
	select {
	case <-s.aborted:
	case <-time.After(5 * time.Second):
		t.Fatal("the end of ctx of Freeze did not abort the session in 5 s")
	}
	err := f.Thaw(context.Background())
	if !errors.Is(err, errLost) || !errors.Is(err, context.Canceled) {
		t.Errorf("freezer.Thaw() error = %v, want errLost and context.Canceled", err)
	}
	want := slices.Concat(frozenCalls, []string{"abort", "close"})
	if got := s.Calls(); !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
	if text, ok := statusText(t, f.dir); ok {
		t.Errorf("%s = %q, want none", statusName, text)
	}
}

func Test_freezer_Thaw_canceled(t *testing.T) {
	s := newFake(mysqlconn.FamilyMySQL, mysqlRows)
	f := newTestFreezer(t, s, nil)
	if err := f.Freeze(context.Background()); err != nil {
		t.Fatalf("freezer.Freeze() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := f.Thaw(ctx)
	if !errors.Is(err, errLost) || !errors.Is(err, context.Canceled) {
		t.Errorf("freezer.Thaw() error = %v, want errLost and context.Canceled", err)
	}
	if got := s.Calls(); !slices.Contains(got, "close") {
		t.Errorf("calls = %q, want the session closed", got)
	}
	if text, ok := statusText(t, f.dir); ok {
		t.Errorf("%s = %q, want none", statusName, text)
	}
}

func Test_freezer_Thaw_freezeEnds(t *testing.T) {
	s := newFake(mysqlconn.FamilyMySQL, mysqlRows)
	s.hang = mysqlStatusQuery
	f := newTestFreezer(t, s, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := f.Freeze(ctx); err != nil {
		t.Fatalf("freezer.Freeze() error = %v", err)
	}
	thawCtx, thawCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer thawCancel()
	done := make(chan error, 1)
	go func() { done <- f.Thaw(thawCtx) }()
	<-s.hanging
	// The end of ctx of Freeze during the query of Thaw must abort the session.
	cancel()
	err := <-done
	if !errors.Is(err, errLost) || !errors.Is(err, context.Canceled) {
		t.Errorf("freezer.Thaw() error = %v, want errLost and context.Canceled", err)
	}
	want := slices.Concat(frozenCalls,
		[]string{"query " + mysqlStatusQuery, "abort", "close"})
	if got := s.Calls(); !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
	if text, ok := statusText(t, f.dir); ok {
		t.Errorf("%s = %q, want none", statusName, text)
	}
}

func Test_freezer_Freeze_again(t *testing.T) {
	s := newFake(mysqlconn.FamilyMySQL, mysqlRows)
	f := newTestFreezer(t, s, nil)
	first, cancel := context.WithCancel(context.Background())
	if err := f.Freeze(first); err != nil {
		t.Fatalf("first freezer.Freeze() error = %v", err)
	}
	if err := f.Freeze(context.Background()); err != nil {
		t.Fatalf("second freezer.Freeze() error = %v", err)
	}
	// The end of the context of the first Freeze must not abort the second session.
	cancel()
	if err := f.Thaw(context.Background()); err != nil {
		t.Fatalf("freezer.Thaw() error = %v", err)
	}
	want := slices.Concat(frozenCalls, []string{"close"}, frozenCalls,
		[]string{"query " + mysqlStatusQuery, "exec " + unlockQuery, "close"})
	if got := s.Calls(); !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

func Test_freezer_Thaw_unlockFails(t *testing.T) {
	// A lost connection, an error of the server and any other error fail Thaw alike.
	for _, unlockErr := range []error{mysql.ErrInvalidConn, errFake,
		&mysql.MySQLError{Number: 1105, SQLState: [5]byte{'H', 'Y', '0', '0', '0'},
			Message: "unknown error"}} {
		t.Run(unlockErr.Error(), func(t *testing.T) {
			s := newFake(mysqlconn.FamilyMySQL, mysqlRows)
			s.errs[unlockQuery] = unlockErr
			f := newTestFreezer(t, s, nil)
			if err := f.Freeze(context.Background()); err != nil {
				t.Fatalf("freezer.Freeze() error = %v", err)
			}
			putStale(t, f.dir)
			for i := range 2 {
				err := f.Thaw(context.Background())
				if err == nil || !strings.HasPrefix(err.Error(), "unlock tables: ") ||
					!errors.Is(err, unlockErr) || errors.Is(err, errLost) {
					t.Errorf("freezer.Thaw() call %d error = %v, want prefix %q with %v "+
						"and without errLost", i+1, err, "unlock tables: ", unlockErr)
				}
			}
			want := slices.Concat(frozenCalls,
				[]string{"query " + mysqlStatusQuery, "exec " + unlockQuery, "close"})
			if got := s.Calls(); !slices.Equal(got, want) {
				t.Errorf("calls = %q, want %q", got, want)
			}
			if text, ok := statusText(t, f.dir); ok {
				t.Errorf("%s = %q after a failed Thaw, want none", statusName, text)
			}
		})
	}
}

func Test_freezer_Thaw_writeFails(t *testing.T) {
	s := newFake(mysqlconn.FamilyMySQL, mysqlRows)
	f := newTestFreezer(t, s, nil)
	if err := f.Freeze(context.Background()); err != nil {
		t.Fatalf("freezer.Freeze() error = %v", err)
	}
	// A directory that is not empty takes the place of the result file.
	blocker := filepath.Join(f.dir, statusName, "x")
	if err := os.MkdirAll(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	err := f.Thaw(context.Background())
	if err == nil || !strings.HasPrefix(err.Error(), "write "+statusName+": ") {
		t.Errorf("freezer.Thaw() error = %v, want prefix %q", err, "write "+statusName+": ")
	}
	if errors.Is(err, errLost) {
		t.Errorf("freezer.Thaw() error = %v, want no errLost: the lock lasted", err)
	}
	if got := s.Calls(); !slices.Contains(got, "close") {
		t.Errorf("calls = %q, want the session closed", got)
	}
}

func Test_freezer_Thaw_withoutFreeze(t *testing.T) {
	s := newFake(mysqlconn.FamilyMySQL, mysqlRows)
	f := newTestFreezer(t, s, nil)
	if err := f.Thaw(context.Background()); err != nil {
		t.Errorf("freezer.Thaw() error = %v, want nil", err)
	}
	if got := s.Calls(); len(got) != 0 {
		t.Errorf("calls = %q, want none", got)
	}
}
