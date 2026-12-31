//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore mariadb processlist xbstream XBSTCK

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/megalomania428/mega-doub/internal/project"
)

const (
	// mysqlPhysicalStatic is the database that does not change during a copy.
	mysqlPhysicalStatic = "it_static"
	// mysqlPhysicalLoad is the database of the table load_rows, which the writer fills
	// during the copies.
	mysqlPhysicalLoad = "it_load"
	// mysqlPhysicalDDL is the database whose tables are renamed and dropped during a
	// copy of MariaDB.
	mysqlPhysicalDDL = "it_ddl"
	// mysqlPhysicalLock is the user lock that holds a copy of MariaDB, see holdMysqlCopy,
	// and the database of the table that waits for it.
	mysqlPhysicalLock = "it_hold"
	// mysqlPhysicalFirstRow is how long the writer may take to confirm its first row.
	mysqlPhysicalFirstRow = time.Minute
	// mysqlPhysicalWait is how long a copy may take to reach the state that a test waits
	// for.
	mysqlPhysicalWait = 3 * time.Minute
	// mysqlPhysicalPoll is the pause between two looks at that state.
	mysqlPhysicalPoll = 20 * time.Millisecond
	// mysqlPhysicalKillBytes is the size of the directory of target_dir at which
	// mega-doub is killed: the program copies the data files by then.
	mysqlPhysicalKillBytes = 1 << 20
	// mysqlPhysicalGlobal are the keys of global that run the sources one by one: a copy
	// of MariaDB holds the backup lock, which another copy waits for.
	mysqlPhysicalGlobal = "  parallel_targets: 1\n  parallel_sources: 1\n"
)

// mysqlPhysicalPasswordVar is the variable with the password of mysqlBackupUser for the
// env: reference of the sources of the physical copies.
var mysqlPhysicalPasswordVar = project.EnvPrefix + "IT_MYSQL_PHYSICAL_PASSWORD"

// mysqlPhysicalSource is a source of a physical copy in the configuration of mega-doub.
type mysqlPhysicalSource struct {
	target    string // mysqlDumpsHere or mysqlDumpsLoop
	id        string // ID and directory of the source in the copy of the target
	typ       string // type of the source, the name of its program
	bin       string // bin_dir
	host      string // path of the socket
	port      int
	mode      string
	unpack    bool
	prepare   bool
	remoteTmp string // remote_tmp, left out for ""
	args      []string
}

// yaml returns the item of the key sources.
func (s mysqlPhysicalSource) yaml() string {
	fields := [][2]string{{"type", s.typ}, {"bin_dir", strconv.Quote(s.bin)},
		{"host", strconv.Quote(s.host)}, {"port", strconv.Itoa(s.port)},
		{"user", mysqlBackupUser},
		{"password", strconv.Quote("env:" + mysqlPhysicalPasswordVar)}, {"mode", s.mode}}
	if s.unpack {
		fields = append(fields, [2]string{"unpack", "true"})
	}
	if s.prepare {
		fields = append(fields, [2]string{"prepare", "true"})
	}
	if s.remoteTmp != "" {
		fields = append(fields, [2]string{"remote_tmp", strconv.Quote(s.remoteTmp)})
	}
	if len(s.args) > 0 {
		fields = append(fields, [2]string{"args", quoteList(s.args)})
	}
	text := "      - id: " + s.id + "\n"
	for _, field := range fields {
		text += "        " + field[0] + ": " + field[1] + "\n"
	}
	return text
}

// match returns the fields target and source of the records of the source.
func (s mysqlPhysicalSource) match() map[string]string {
	return map[string]string{"target": s.target, "source": s.id}
}

// mysqlPhysicalTargets returns the YAML of the key targets with the sources.
func mysqlPhysicalTargets(ssh *sshServer, sources ...mysqlPhysicalSource) string {
	items := map[string]string{}
	for _, s := range sources {
		items[s.target] += s.yaml()
	}
	return mysqlTargets(ssh, items[mysqlDumpsHere], items[mysqlDumpsLoop])
}

// setSSHTemp runs the commands of the sessions of s through a forced command with the
// TMPDIR of the test, which sshd does not pass on: the containers see only this
// directory, and the wrapper of xtrabackup makes one in it.
func setSSHTemp(t *testing.T, s *sshServer) {
	t.Helper()
	file := filepath.Join(filepath.Dir(s.clientKey), "authorized_keys")
	key, err := os.ReadFile(file)
	must(t, err)
	command := "TMPDIR=" + shellQuote(os.TempDir()) +
		`; export TMPDIR; exec sh -c "$SSH_ORIGINAL_COMMAND"`
	line := `command="` + strings.ReplaceAll(command, `"`, `\"`) + `" ` + string(key)
	must(t, os.WriteFile(file, []byte(line), 0o600))
}

// openMysql returns a pool of connections of the test to m as root over the socket. The
// end of the test closes it.
func openMysql(t *testing.T, m *mysqlServer) *sql.DB {
	t.Helper()
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd = "root", m.rootPassword
	cfg.Net, cfg.Addr = "unix", m.socket
	cfg.Logger = &mysql.NopLogger{}
	connector, err := mysql.NewConnector(cfg)
	must(t, err)
	db := sql.OpenDB(connector)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// startMysqlWriter creates mysqlPhysicalLoad on m and starts the writer, which inserts
// rows with the numbers from 1 without gaps, each in its own transaction, until stop or
// the end of the test.
func startMysqlWriter(t *testing.T, m *mysqlServer) *basebackupWriter {
	t.Helper()
	m.sql(t, "", "CREATE DATABASE "+mysqlPhysicalLoad+";\nCREATE TABLE "+
		mysqlPhysicalLoad+".load_rows (id BIGINT AUTO_INCREMENT PRIMARY KEY, "+
		"payload VARCHAR(100) NOT NULL);\n")
	db := openMysql(t, m)
	ctx, cancel := context.WithCancel(context.Background())
	w := &basebackupWriter{cancel: cancel, done: make(chan struct{}),
		first: make(chan struct{})}
	insert := "INSERT INTO " + mysqlPhysicalLoad + ".load_rows (payload) VALUES ('row')"
	go func() {
		defer close(w.done)
		pause := time.NewTicker(basebackupPause)
		defer pause.Stop()
		for ctx.Err() == nil {
			row := basebackupWrite{began: time.Now()}
			_, err := db.ExecContext(ctx, insert)
			row.confirmed = time.Now()
			if ctx.Err() != nil || !noteMysqlWrite(w, row, err) {
				return
			}
			<-pause.C
		}
	}()
	t.Cleanup(func() { _, _ = w.stop() })
	return w
}

// noteMysqlWrite keeps the row, or the error that ends the writer, and reports whether
// the writer goes on.
func noteMysqlWrite(w *basebackupWriter, row basebackupWrite, err error) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		w.err = err
		return false
	}
	if w.writes = append(w.writes, row); len(w.writes) == 1 {
		close(w.first)
	}
	return true
}

// mysqlCopyWindow returns the times of the first line of --backup after the version and
// of its completed OK! in the records mysql output of a source. The lines of --version
// come before them, those of --prepare after.
func mysqlCopyWindow(output []map[string]any) (time.Time, time.Time, error) {
	var start, end time.Time
	next := false
	for _, rec := range output {
		line, _ := rec["line"].(string)
		text, _ := rec["time"].(string)
		at, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			return start, end, fmt.Errorf("time of the line %q: %w", line, err)
		}
		if next {
			start, next = at, false
		}
		if strings.Contains(line, "based on M") {
			next = true
		}
		if strings.HasSuffix(strings.TrimSpace(line), "completed OK!") {
			end = at
			break
		}
	}
	if start.IsZero() || end.IsZero() {
		return start, end, errors.New("no lines of --backup from the version to " +
			`"completed OK!"`)
	}
	return start, end, nil
}

// leastRows returns the least number of rows of the writer in a copy whose window begins
// at start: those confirmed before it, and at least atBackup of the start of backup.
func leastRows(writes []basebackupWrite, start time.Time, atBackup int64) int64 {
	var n int64
	for _, w := range writes {
		if w.confirmed.Before(start) {
			n++
		}
	}
	return max(n, atBackup)
}

// mysqlBlock is a block of a stream of mariadb-backup.
type mysqlBlock struct {
	kind    byte
	path    string
	to      string // new path of R
	rewrite bool   // P that replaces the file
	length  uint64 // length of the data of P
}

// mysqlStreamBlocks returns the blocks of a stream of mariadb-backup that end, rename,
// remove or rewrite a file, in their order: "E <path>", "R <path> <new path>", "D <path>"
// and "W <path>".
func mysqlStreamBlocks(stream io.Reader) ([]string, error) {
	var blocks []string
	err := walkMysqlStream(stream, func(b mysqlBlock) {
		switch {
		case b.rewrite:
			blocks = append(blocks, "W "+b.path)
		case b.kind == 'R':
			blocks = append(blocks, "R "+b.path+" "+b.to)
		case b.kind == 'E', b.kind == 'D':
			blocks = append(blocks, string(b.kind)+" "+b.path)
		}
	})
	if err != nil {
		return nil, err
	}
	return blocks, nil
}

// walkMysqlStream calls visit for every whole block of a stream of mariadb-backup.
func walkMysqlStream(stream io.Reader, visit func(b mysqlBlock)) error {
	const rewrite = 0x02 // the flag of P that replaces the file
	in := bufio.NewReader(stream)
	text := func() (string, error) {
		var size uint32
		if err := binary.Read(in, binary.LittleEndian, &size); err != nil {
			return "", err
		}
		if size > 4096 {
			return "", fmt.Errorf("path of %d bytes", size)
		}
		path := make([]byte, size)
		_, err := io.ReadFull(in, path)
		return string(path), err
	}
	for n := 0; ; n++ {
		head := make([]byte, 10)
		if _, err := io.ReadFull(in, head); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("block %d: %w", n, err)
		}
		if string(head[:8]) != "XBSTCK01" {
			return fmt.Errorf("signature %q", head[:8])
		}
		path, err := text()
		if err != nil {
			return fmt.Errorf("path: %w", err)
		}
		b := mysqlBlock{kind: head[9], path: path}
		skip := int64(0)
		switch b.kind {
		case 'P':
			var data struct {
				Length, Offset uint64
				Sum            uint32
			}
			err = binary.Read(in, binary.LittleEndian, &data)
			skip = int64(data.Length)
			b.length, b.rewrite = data.Length, head[8]&rewrite != 0
		case 'S':
			skip = 8
		case 'E', 'D':
		case 'R':
			b.to, err = text()
		default:
			err = fmt.Errorf("type %q", b.kind)
		}
		if err == nil {
			_, err = io.CopyN(io.Discard, in, skip)
		}
		if err != nil {
			return fmt.Errorf("block %c of %s: %w", b.kind, path, err)
		}
		visit(b)
	}
}

// mysqlStreamData returns the offset of the data of the first block P with data that
// begins at from or later in the stream of either family, -1 for none.
func mysqlStreamData(stream []byte, from int) int {
	signature := []byte("XBSTCK01")
	for {
		i := bytes.Index(stream[from:], signature)
		if i < 0 {
			return -1
		}
		head := from + i
		from = head + len(signature)
		if len(stream) < head+14 || stream[head+9] != 'P' {
			continue
		}
		// The flags, the type, the size of the path and the path, then the length, the
		// offset and the checksum of the data.
		data := head + 14 + int(binary.LittleEndian.Uint32(stream[head+10:])) + 20
		if data < len(stream) && binary.LittleEndian.Uint64(stream[data-20:]) > 0 {
			return data
		}
	}
}

// mysqlBlockProblems returns what the blocks lack of the rename of the table moved to
// renamed and the drop of the table dropped, both MyISAM: a block R or D counts only
// after the end of its file.
func mysqlBlockProblems(blocks []string) []string {
	const db = mysqlPhysicalDDL + "/"
	var problems []string
	after := func(first, second string) {
		i, j := slices.Index(blocks, first), slices.Index(blocks, second)
		if i < 0 || j < i {
			problems = append(problems, fmt.Sprintf("no %q after %q", second, first))
		}
	}
	for _, ext := range []string{".MYD", ".MYI"} {
		after("E "+db+"moved"+ext, "R "+db+"moved"+ext+" "+db+"renamed"+ext)
		after("E "+db+"dropped"+ext, "D "+db+"dropped"+ext)
	}
	if !slices.Contains(blocks, "W "+db+"renamed.frm") {
		problems = append(problems, "no rewritten "+db+"renamed.frm")
	}
	return problems
}

// mysqlHold is what holds a copy of MariaDB, see holdMysqlCopy.
type mysqlHold struct {
	db   *sql.DB
	conn *sql.Conn  // the session with the lock mysqlPhysicalLock
	done chan error // the result of the INSERT that waits for the lock
}

// holdMysqlCopy makes the next copy wait at BACKUP STAGE BLOCK_DDL, after the data files:
// an INSERT into a table of MyISAM waits for a user lock of another session, and the
// stage waits for the INSERT. release ends it.
func holdMysqlCopy(ctx context.Context, db *sql.DB) (*mysqlHold, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	h := &mysqlHold{db: db, conn: conn, done: make(chan error, 1)}
	lock := "GET_LOCK(" + mysqlString(mysqlPhysicalLock) + ", 600)"
	var got int
	if err = conn.QueryRowContext(ctx, "SELECT "+lock).Scan(&got); err == nil && got != 1 {
		err = fmt.Errorf("GET_LOCK returned %d", got)
	}
	if err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	insert := "INSERT INTO " + mysqlPhysicalLock + ".hold SELECT " + lock
	go func() {
		_, err := db.ExecContext(ctx, insert)
		h.done <- err
	}()
	if err := awaitMysqlSession(ctx, h.conn, insert, "User lock"); err != nil {
		return nil, errors.Join(err, h.release(ctx))
	}
	return h, nil
}

// awaitMysqlSession waits until a session of the server of conn runs a statement like the
// pattern of LIKE in the state.
func awaitMysqlSession(ctx context.Context, conn *sql.Conn, statement,
	state string) error {
	deadline := time.Now().Add(mysqlPhysicalWait)
	for {
		var n int
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+
			"information_schema.processlist WHERE info LIKE ? AND state = ?", statement,
			state).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("no session in the state %q of %q in %s", state, statement,
				mysqlPhysicalWait)
		}
		time.Sleep(mysqlPhysicalPoll)
	}
}

// change waits for the copy at its stage and runs the statements.
func (h *mysqlHold) change(ctx context.Context, statements ...string) error {
	if err := awaitMysqlSession(ctx, h.conn, "BACKUP STAGE BLOCK_DDL",
		"Waiting for backup lock"); err != nil {
		return err
	}
	// The statements do not wait for the stage forever when they come too late.
	for _, statement := range append([]string{"SET SESSION lock_wait_timeout = 10"},
		statements...) {
		if _, err := h.conn.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

// release releases the lock and with it the copy, and returns the error of the INSERT.
func (h *mysqlHold) release(ctx context.Context) error {
	_, err := h.conn.ExecContext(ctx, "DO RELEASE_LOCK("+
		mysqlString(mysqlPhysicalLock)+")")
	if err != nil {
		// The end of the session releases the lock too.
		err = errors.Join(err, h.conn.Close(), h.db.Close())
	} else {
		err = h.conn.Close()
	}
	return errors.Join(err, <-h.done)
}

// firstPhysicalKinds returns the first of kinds of every family that has a physical copy.
func firstPhysicalKinds(kinds []mysqlKind) []mysqlKind {
	var first []mysqlKind
	for _, kind := range kinds {
		_, tagged := xtrabackupTags[kind.version]
		if (kind.family.mariadb || tagged) && !slices.ContainsFunc(first,
			func(k mysqlKind) bool { return k.family == kind.family }) {
			first = append(first, kind)
		}
	}
	return first
}

// treeSize returns the size of the regular files under root; what goes away meanwhile
// is left out.
func treeSize(root string) (int64, error) {
	var size int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			var info fs.FileInfo
			if info, err = d.Info(); err == nil {
				size += info.Size()
			}
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
	return size, err
}

// matchProcesses returns the processes of stats whose arguments match; a process that
// ends meanwhile is left out.
func matchProcesses(stats []procStat, match func(args []string) bool) []procStat {
	var found []procStat
	for _, st := range stats {
		data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(st.pid), "cmdline"))
		if err != nil {
			continue
		}
		if match(strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")) {
			found = append(found, st)
		}
	}
	return found
}

// copyArgs matches the arguments of the program that copies into dir in a rootless
// container. The wrappers of the stand have the same arguments, but sh or podman as the
// program.
func copyArgs(program, dir string) func(args []string) bool {
	return func(args []string) bool {
		return filepath.Base(args[0]) == program &&
			slices.Contains(args, "--target-dir="+dir)
	}
}

// copyProcess returns the process on the host of the program that copies into dir.
func copyProcess(program, dir string) (procStat, error) {
	stats, err := processes()
	if err != nil {
		return procStat{}, err
	}
	found := matchProcesses(stats, copyArgs(program, dir))
	if len(found) == 0 {
		return procStat{}, fmt.Errorf("no process %s of %s", program, dir)
	}
	return found[0], nil
}

// holderProblem checks that stats have one holder, the sh of target_dir with remoteTmp,
// and that it runs on the transport of the target: below mega-doub for local, below sshd
// and not below mega-doub for ssh.
func holderProblem(stats []procStat, remoteTmp string, mega, sshd int, ssh bool) error {
	holders := matchProcesses(stats, func(args []string) bool {
		return len(args) == 5 && filepath.Base(args[0]) == "sh" && args[1] == "-c" &&
			args[3] == "sh" && args[4] == remoteTmp
	})
	if len(holders) != 1 {
		return fmt.Errorf("%d holders of %s, want 1: %+v", len(holders), remoteTmp, holders)
	}
	below := func(root int) bool {
		return slices.Contains(descendants(stats, root), holders[0])
	}
	switch {
	case !ssh && !below(mega):
		return fmt.Errorf("holder %d of the local transport is not below mega-doub %d",
			holders[0].pid, mega)
	case ssh && (!below(sshd) || below(mega)):
		return fmt.Errorf("holder %d of the ssh transport is not below sshd %d only, "+
			"below mega-doub %d: %t", holders[0].pid, sshd, mega, below(mega))
	}
	return nil
}

// freezeProcess stops the process p with SIGSTOP and waits until it has stopped.
func freezeProcess(p procStat) error {
	if err := syscall.Kill(p.pid, syscall.SIGSTOP); err != nil {
		return err
	}
	for deadline := time.Now().Add(callTimeout); ; time.Sleep(mysqlPhysicalPoll) {
		st, err := readStat(p.pid)
		if err != nil {
			return err
		}
		if st.start == p.start && st.state == "T" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("process %d (%s) is in the state %s, not stopped", p.pid,
				p.name, st.state)
		}
	}
}
