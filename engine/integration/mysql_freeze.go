//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore duplicacy ftwrl mariadb processlist

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

const (
	// mysqlFreezeDatabase has the table t of MyISAM, whose file changes only by a write:
	// the lock does not stop InnoDB from writing its files in the background.
	mysqlFreezeDatabase = "it_freeze"
	// mysqlFreezeSource is the ID of the source of both targets.
	mysqlFreezeSource = "data"
	// mysqlFreezeMax is max_freeze of the windows that nobody ends: a write has to start
	// and to be seen waiting before it.
	mysqlFreezeMax = "15s"
	// mysqlFreezeSeen is how long a write may take to wait for the lock.
	mysqlFreezeSeen = 30 * time.Second
	// mysqlFreezePassed is how long a waiting write may take to pass: the copy of the
	// data directory comes before Thaw.
	mysqlFreezePassed = 3 * time.Minute
	// mysqlFreezePoll is the pause between two looks at the state of a write.
	mysqlFreezePoll = 20 * time.Millisecond
)

// mysqlFreezeSourceConfig is a source of type files for the data directory of a server
// under the freezer mysql-ftwrl in the configuration of mega-doub.
type mysqlFreezeSourceConfig struct {
	target string // mysqlDumpsHere or mysqlDumpsLoop
	data   string // data directory
	rsync  string // program rsync
	client string // client of the freezer
	flavor string // flavor of the client mysql
	bin    string // bin_dir of the client mysql
	host   string
	port   string
}

// yaml returns the item of the key sources, with max_freeze unless it is "".
func (s mysqlFreezeSourceConfig) yaml(maxFreeze string) string {
	text := "      - id: " + mysqlFreezeSource + "\n        type: files\n" +
		"        paths: " + quoteList([]string{s.data + "/./"}) + "\n" +
		"        rsync: " + strconv.Quote(s.rsync) + "\n" +
		"        exit_codes:\n          24: ok\n        hooks:\n"
	if maxFreeze != "" {
		text += "          max_freeze: " + maxFreeze + "\n"
	}
	text += "          freeze:\n"
	fields := [][2]string{{"provider", "mysql-ftwrl"}, {"client", s.client}}
	if s.client == mysqlconn.ClientMysql {
		fields = append(fields, [2]string{"flavor", s.flavor},
			[2]string{"bin_dir", strconv.Quote(s.bin)})
	}
	fields = append(fields, [2]string{"host", strconv.Quote(s.host)},
		[2]string{"port", s.port}, [2]string{"user", mysqlBackupUser},
		[2]string{"password", strconv.Quote("env:" + mysqlDumpsPasswordVar)})
	for _, field := range fields {
		text += "            " + field[0] + ": " + field[1] + "\n"
	}
	return text
}

// dir returns the directory of the source under root, a copy directory or a restored
// tree.
func (s mysqlFreezeSourceConfig) dir(root string) string {
	return filepath.Join(root, s.target, mysqlFreezeSource)
}

// match returns the fields target and source of the records of the source.
func (s mysqlFreezeSourceConfig) match() map[string]string {
	return map[string]string{"target": s.target, "source": mysqlFreezeSource}
}

// mysqlWrite is one statement of a connection of its own in the background.
type mysqlWrite struct {
	db        *sql.DB
	id        int64 // ID of the connection on the server
	statement string
	done      chan error // gets the error of the statement once
}

// startMysqlWrite runs the statement in the background. The end of the test cancels it.
func startMysqlWrite(t *testing.T, db *sql.DB, statement string) *mysqlWrite {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := db.Conn(ctx)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	w := &mysqlWrite{db: db, statement: statement, done: make(chan error, 1)}
	ended := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-ended
		_ = conn.Close()
	})
	if err := conn.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&w.id); err != nil {
		close(ended)
		t.Fatal(err)
	}
	go func() {
		defer close(ended)
		_, err := conn.ExecContext(ctx, statement)
		w.done <- err
	}()
	return w
}

// waitForLock waits until the server shows the write waiting for the lock of the freezer.
// A write that ends before fails the test.
func (w *mysqlWrite) waitForLock(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), mysqlFreezeSeen)
	defer cancel()
	state := ""
	for {
		select {
		case err := <-w.done:
			t.Fatalf("%s ended in the window, error = %v", w.statement, err)
		default:
		}
		err := w.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(STATE), '') FROM "+
			"information_schema.PROCESSLIST WHERE ID = ?", w.id).Scan(&state)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("%s does not wait for the lock in %s, its state is %q", w.statement,
				mysqlFreezeSeen, state)
		}
		must(t, err)
		// MySQL and MariaDB name the state differently.
		if state == "Waiting for global read lock" || state == "Waiting for backup lock" {
			return
		}
		time.Sleep(mysqlFreezePoll)
	}
}

// finish waits for the end of the write, which must succeed; when names what let it pass.
func (w *mysqlWrite) finish(t *testing.T, when string) {
	t.Helper()
	select {
	case err := <-w.done:
		if err != nil {
			t.Fatalf("%s %s: %v", w.statement, when, err)
		}
	case <-time.After(mysqlFreezePassed):
		t.Fatalf("%s still waits %s %s", w.statement, mysqlFreezePassed, when)
	}
}

// touchTree gives every file under root a new time mongoDumpsGap after since. duplicacy
// does not read a file of the same size within a second of the recorded time, and the
// server writes its files again right after a window.
func touchTree(root string, since time.Time) error {
	time.Sleep(time.Until(since.Add(mongoDumpsGap)))
	now := time.Now()
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			err = os.Chtimes(path, now, now)
		}
		// The server removes its temporary files at any time.
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
}

// recordsInOrder returns an error unless recs have records with the messages and the
// fields of match in the order of the messages.
func recordsInOrder(recs records, match map[string]string, messages ...string) error {
	next := 0
	for i := range recs {
		if next < len(messages) && len(recs[i:i+1].find(messages[next], match)) > 0 {
			next++
		}
	}
	if next < len(messages) {
		return fmt.Errorf("no record %q with %v after %q", messages[next], match,
			messages[:next])
	}
	return nil
}
