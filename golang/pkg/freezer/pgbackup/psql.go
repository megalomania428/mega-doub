// cspell:ignore keepalives labelfile pgbackup pgconn PGPASSWORD psql psqlrc spcmapfile
// cspell:ignore conninfo PGREQUIRESSL PGSERVICE PGSERVICEFILE PGSSLMODE PGSSLROOTCERT
// cspell:ignore PGSYSCONFDIR sslmode sslrootcert

// Package pgbackup is documented in pgbackup.go.
package pgbackup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// psqlProgram is the program of the session and the field program of its records.
const psqlProgram = "psql"

// psqlArgs are the options of psql before the connection string: no psqlrc, no prompt
// for a password, unaligned output without headers, no command tags, and the end of
// psql at the first failed query.
var psqlArgs = []string{"-X", "-w", "-A", "-t", "-q", "-v", "ON_ERROR_STOP=1"}

// markerPrefix starts the marker that ends every answer of psql. A dash is outside the
// alphabet of base64 and of the digits, so no line of data equals the marker.
const markerPrefix = "mega-doub-end-"

// maxAnswer bounds the lines of one answer of psql before its marker, in bytes with
// their line feeds, as the limits of the configuration and of Vault.
const maxAnswer = 1 << 20

// passwordScript wraps psql, its "$@", when the password is set: as the user of psql
// it reads the first line of stdin and replaces itself by psql with the line in
// PGPASSWORD, so the signals of sudo and of the transport reach psql itself. The read
// of the sh takes stdin byte by byte, so psql gets the rest of stdin. The command line
// holds no secret and is the same for every run of a configuration, so a rule of
// sudoers allows exactly it.
const passwordScript = `IFS= read -r p || exit 1; PGPASSWORD=$p exec "$@"`

// psqlStopQuery runs pg_backup_stop with wait_for_archive and prints labelfile and
// spcmapfile in base64 without line feeds, separated by |.
const psqlStopQuery = "SELECT " +
	"replace(encode(convert_to(labelfile, 'UTF8'), 'base64'), chr(10), ''), " +
	"replace(encode(convert_to(spcmapfile, 'UTF8'), 'base64'), chr(10), '') " +
	"FROM pg_backup_stop(%t);"

// psqlCloseTimeout bounds the whole work of close and of broken, from the start of the
// call, and psqlCloseGrace is the reserve inside it: the session is aborted
// psqlCloseGrace before psqlCloseTimeout, and the call returns at psqlCloseTimeout at
// the latest, whichever part of its work blocks. They are variables so that the tests
// can shorten them.
var (
	psqlCloseTimeout = closeTimeout
	psqlCloseGrace   = 2 * time.Second
)

// Errors of the session of psql.
var (
	errPsqlHung       = errors.New("psql did not end in time")
	errAnswerTooLarge = fmt.Errorf("the answer of psql is larger than %d bytes", maxAnswer)
	errPsqlEnded      = errors.New("psql ended before the end of the answer")
	errBadLabel       = errors.New(
		"the label is not valid UTF-8 or has a backslash or a control character")
	errBadPassword = errors.New("the password has a line break or a NUL byte, " +
		"which the line of passwordScript cannot hold")
)

// psqlOpener returns the opener of sessions in psql in the database postgres. psql runs
// at the place of run_on, on target or, through the tunnel of pgconn, on local, as the
// user run_as. Every line of its stderr goes to the record postgres output of log; nil
// discards the records.
func psqlOpener(cfg pgconn.Config, target, local transport.Transport,
	secrets secret.Resolver, log *slog.Logger) opener {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return func(ctx context.Context) (session, error) {
		return openPsql(ctx, cfg, target, local, secrets, log)
	}
}

// openPsql first checks the sslmode of psql with checkLocalSSLMode, which the end of ctx
// cuts, and passes the checked value to psql in its connection string, so that a change
// of the service or the environment after the check does not change it. It then opens
// the place on a context of its own, which abort cancels, starts psql in the pipe of the
// place, with passwordScript when the password is set, and waits for the first marker,
// which proves the connection. Until then the end of ctx cancels the context too, so
// that a wait of Open or Pipe, such as for a session of ssh, ends with ctx; the open
// session outlives ctx. On an error it aborts the session and closes it within
// psqlCloseTimeout, and the error of the cleanup joins the error, with errPsqlHung when
// the closing did not end in time and psql and the place end in the background; the exit
// code of psql after the abort does not join it.
func openPsql(ctx context.Context, cfg pgconn.Config, target, local transport.Transport,
	secrets secret.Resolver, log *slog.Logger) (session, error) {
	checked, err := checkLocalSSLModeCtx(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if checked != nil {
		cfg.SSLMode = checked
	}
	life, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, cancel)
	place, err := cfg.Open(life, pgconn.WithTransport(target),
		pgconn.WithLocalTransport(local), pgconn.WithSecrets(secrets),
		pgconn.WithLogger(log))
	if err != nil {
		stop()
		cancel()
		return nil, withCtxErr(ctx, err)
	}
	s := &psqlSession{cancel: cancel, place: place, marker: markerPrefix + rand.Text(),
		stderr: &lineWriter{fn: func(line string) {
			log.Info("postgres output", "program", psqlProgram, "stream", "stderr",
				"line", line)
		}}}
	err = s.launch(ctx, life, cfg.Password, secrets)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		s.abort()
		s.closed = true
		endErr, cleanupErr := s.shutdown()
		if !errors.Is(endErr, errPsqlHung) {
			endErr = nil
		}
		return nil, errors.Join(withCtxErr(ctx, err), endErr, cleanupErr)
	}
	return s, nil
}

// checkLocalSSLModeCtx runs checkLocalSSLMode and returns when it ends or when ctx
// does, with the error of ctx. The check may wait for a service file on a hung network
// file system; the read that ctx cut ends in the background when the file system
// answers.
func checkLocalSSLModeCtx(ctx context.Context, cfg pgconn.Config) (*string, error) {
	type checked struct {
		mode *string
		err  error
	}
	result := make(chan checked, 1)
	go func() {
		mode, err := checkLocalSSLMode(cfg)
		result <- checked{mode, err}
	}()
	select {
	case r := <-result:
		return r.mode, r.err
	case <-ctx.Done():
		return nil, fmt.Errorf("check sslmode of psql: %w", ctx.Err())
	}
}

// withCtxErr returns err with the error of ctx when ctx has ended and err does not hold
// it, so that errors.Is finds the cause of a wait that the end of ctx cut.
func withCtxErr(ctx context.Context, err error) error {
	if cause := ctx.Err(); cause != nil && !errors.Is(err, cause) {
		return fmt.Errorf("%w: %w", cause, err)
	}
	return err
}

// psqlSession is a session in a process of psql. Its queries go to stdin of psql, each
// one followed by the \echo of the marker, and its answer is the lines of stdout up to
// the line that equals the marker. psql ends at the first failed query, so a failure
// gives the end of stdout and the result of psql with the tail of its stderr.
type psqlSession struct {
	// cancel cancels the context of the place and of psql: abort.
	cancel context.CancelFunc
	place  *pgconn.Place
	marker string
	stderr *lineWriter
	// stream, wait and lines are set once psql is started.
	stream io.ReadWriteCloser
	wait   func() error
	lines  *bufio.Scanner
	closed bool
	// finishOnce starts the goroutine of finish; done closes when it ends and result
	// is set before that.
	finishOnce sync.Once
	done       chan struct{}
	result     error
	// hung is set when bounded gave up on the work of close or of broken.
	hung atomic.Bool
	// shutdownDone closes when the work of shutdown, which may outlive close, ends.
	shutdownDone chan struct{}
}

// launch starts psql, wrapped in passwordScript when ref is set, writes the password of
// ref as the first line of stdin and waits for the first marker. The errors never hold
// the password.
func (s *psqlSession) launch(ctx, life context.Context, ref secret.Ref,
	secrets secret.Resolver) error {
	line := ""
	if ref != "" {
		v, err := secrets.Resolve(ctx, ref)
		if err != nil {
			return fmt.Errorf("resolve password: %w", err)
		}
		password := v.Reveal()
		// read of sh ends the line at a line break and drops a NUL byte.
		if strings.ContainsAny(password, "\r\n\x00") {
			return errBadPassword
		}
		line = password + "\n"
	}
	cmd, err := s.place.PipeCommand(life, psqlProgram, pgconn.WithArgs(psqlArgs...),
		pgconn.WithDatabase("postgres"))
	if err != nil {
		return err
	}
	if line != "" {
		cmd.Args = slices.Concat([]string{"-c", passwordScript, "sh", cmd.Path}, cmd.Args)
		cmd.Path = "sh"
	}
	cmd.Stderr = s.stderr
	stream, wait, err := s.place.Transport().Pipe(life, cmd)
	if err != nil {
		return fmt.Errorf("start psql: %w", err)
	}
	s.stream, s.wait = stream, wait
	s.lines = bufio.NewScanner(stream)
	s.lines.Buffer(make([]byte, 0, 64<<10), maxAnswer)
	if line != "" {
		if _, err := io.WriteString(s.stream, line); err != nil {
			return s.broken(fmt.Errorf("write password to sh: %w", err))
		}
	}
	if _, err := s.query(ctx, ""); err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	return nil
}

// query sends sql, which may be empty, and returns the lines of its answer. The end of
// ctx aborts the session, and query then returns the error of ctx.
func (s *psqlSession) query(ctx context.Context, sql string) ([]string, error) {
	stop := context.AfterFunc(ctx, s.abort)
	lines, err := s.exchange(sql)
	if !stop() {
		return nil, fmt.Errorf("psql session: %w", ctx.Err())
	}
	return lines, err
}

// exchange writes sql and the \echo of the marker to psql and reads the lines up to the
// marker, at most maxAnswer bytes of them; a line that holds the marker with other text
// is not the end. A failed write means that psql has ended or is ending, so its result
// is awaited as at the end of stdout.
func (s *psqlSession) exchange(sql string) ([]string, error) {
	text := "\\echo " + s.marker + "\n"
	if sql != "" {
		text = sql + "\n" + text
	}
	if _, err := io.WriteString(s.stream, text); err != nil {
		return nil, s.broken(fmt.Errorf("write to psql: %w", err))
	}
	var lines []string
	size := 0
	for s.lines.Scan() {
		line := s.lines.Text()
		if line == s.marker {
			return lines, nil
		}
		size += len(line) + 1
		if size > maxAnswer {
			s.abort()
			return nil, s.broken(errAnswerTooLarge)
		}
		lines = append(lines, line)
	}
	err := s.lines.Err()
	switch {
	case errors.Is(err, bufio.ErrTooLong):
		s.abort()
		return nil, s.broken(errAnswerTooLarge)
	case err != nil:
		s.abort()
		return nil, s.broken(fmt.Errorf("read from psql: %w", err))
	}
	return nil, s.broken(errPsqlEnded)
}

// broken awaits the end of psql with await, within psqlCloseTimeout of bounded, and
// returns err with its result, which holds the tail of stderr. A psql that does not end
// within psqlCloseTimeout less psqlCloseGrace is aborted, and one that has not ended
// within psqlCloseTimeout gives errPsqlHung in the result.
func (s *psqlSession) broken(err error) error {
	if result := s.bounded(s.await); result != nil {
		return fmt.Errorf("%w: %w", err, result)
	}
	return err
}

// bounded runs work in a goroutine and returns its result, or errPsqlHung when work has
// not returned psqlCloseTimeout after the call. At psqlCloseTimeout less psqlCloseGrace
// it aborts the session, so the transport and the place can end. The stderr that psql
// wrote until then goes to the log. A work that outlives the call ends in the
// background when what it waits for returns, and its result is dropped; later calls
// that wait for the result of psql then do not wait again.
func (s *psqlSession) bounded(work func() error) error {
	timer := time.AfterFunc(psqlCloseTimeout-psqlCloseGrace, s.abort)
	defer timer.Stop()
	defer s.stderr.flush()
	result := make(chan error, 1)
	go func() { result <- work() }()
	limit := time.NewTimer(psqlCloseTimeout)
	defer limit.Stop()
	select {
	case err := <-result:
		return err
	case <-limit.C:
		s.hung.Store(true)
		return errPsqlHung
	}
}

// finish reads stdout of psql to the end, at most maxAnswer bytes before the abort, and
// waits for the transport, once in a goroutine that ends with the result of wait; later
// calls return the same channel.
func (s *psqlSession) finish() <-chan struct{} {
	s.finishOnce.Do(func() {
		s.done = make(chan struct{})
		go func() {
			defer close(s.done)
			n, _ := io.Copy(io.Discard, io.LimitReader(s.stream, maxAnswer))
			if n == maxAnswer {
				s.abort()
				_, _ = io.Copy(io.Discard, s.stream)
			}
			s.result = s.wait()
		}()
	})
	return s.done
}

// await returns the result of psql from finish. It has no limit of its own, bounded
// limits it; once bounded has given up, await returns the result only when it is there
// already and errPsqlHung otherwise, so a later call does not wait again. The goroutine
// of finish ends when the transport returns, and its result is dropped then.
func (s *psqlSession) await() error {
	if s.hung.Load() {
		select {
		case <-s.finish():
			return s.result
		default:
			return errPsqlHung
		}
	}
	<-s.finish()
	return s.result
}

// version implements session.
func (s *psqlSession) version(ctx context.Context) (int, error) {
	lines, err := s.query(ctx, versionQuery+";")
	if err != nil {
		return 0, err
	}
	if len(lines) != 1 {
		return 0, fmt.Errorf("unexpected answer of %d lines to %s", len(lines),
			versionQuery)
	}
	num, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil {
		return 0, fmt.Errorf("unexpected server_version_num %q", lines[0])
	}
	return num, nil
}

// noTransactionTimeout implements session.
func (s *psqlSession) noTransactionTimeout(ctx context.Context) error {
	_, err := s.query(ctx, transactionTimeoutQuery+";")
	return err
}

// start implements session: it sets sessionParams in the order of their names and runs
// pg_backup_start in one exchange. The label goes in single quotes with each quote
// doubled, so a label with a backslash, which standard_conforming_strings off would
// read as an escape, or a control character fails before the query.
func (s *psqlSession) start(ctx context.Context, label string, fast bool) error {
	if !utf8.ValidString(label) || strings.ContainsFunc(label, func(r rune) bool {
		return r == '\\' || unicode.IsControl(r)
	}) {
		return errBadLabel
	}
	var b strings.Builder
	for _, key := range slices.Sorted(maps.Keys(sessionParams)) {
		fmt.Fprintf(&b, "SET %s = %s;\n", key, sessionParams[key])
	}
	fmt.Fprintf(&b, "SELECT pg_backup_start('%s', %t);",
		strings.ReplaceAll(label, "'", "''"), fast)
	_, err := s.query(ctx, b.String())
	return err
}

// stop implements session: the answer is one line of two fields in base64.
func (s *psqlSession) stop(ctx context.Context, wait bool) (string, string, error) {
	lines, err := s.query(ctx, fmt.Sprintf(psqlStopQuery, wait))
	if err != nil {
		return "", "", err
	}
	if len(lines) != 1 {
		return "", "", fmt.Errorf("unexpected answer of %d lines to pg_backup_stop",
			len(lines))
	}
	fields := strings.Split(lines[0], "|")
	if len(fields) != 2 {
		return "", "", fmt.Errorf("unexpected answer of %d fields to pg_backup_stop",
			len(fields))
	}
	labelFile, err := base64.StdEncoding.DecodeString(fields[0])
	if err != nil {
		return "", "", fmt.Errorf("decode labelfile: %w", err)
	}
	mapFile, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		return "", "", fmt.Errorf("decode spcmapfile: %w", err)
	}
	return string(labelFile), string(mapFile), nil
}

// abort implements session: the cancellation of the context of the session makes the
// transport end psql and closes the tunnel of run_on: local.
func (s *psqlSession) abort() {
	s.cancel()
}

// close implements session: it ends psql with end, which also ends the sh of
// passwordScript, and closes the place with cleanup, both inside shutdown. It returns
// within psqlCloseTimeout of its call, even when the closing of stdin, the transport or
// the closing of the place does not return; the rest of the work then ends in the
// background.
func (s *psqlSession) close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return errors.Join(s.shutdown())
}

// shutdown runs end and then cleanup in bounded and returns their errors; when bounded
// gives up it returns errPsqlHung as the first one. The work goes on in the background,
// and shutdownDone closes when it ends.
func (s *psqlSession) shutdown() (endErr, cleanupErr error) {
	s.shutdownDone = make(chan struct{})
	var cleanup error
	endErr = s.bounded(func() error {
		defer close(s.shutdownDone)
		err := s.end()
		cleanup = s.cleanup()
		return err
	})
	if errors.Is(endErr, errPsqlHung) && !s.shutdownEnded() {
		return endErr, nil
	}
	return endErr, cleanup
}

// shutdownEnded tells whether the work of shutdown has ended.
func (s *psqlSession) shutdownEnded() bool {
	select {
	case <-s.shutdownDone:
		return true
	default:
		return false
	}
}

// end closes stdin of psql and returns the result of psql after await. bounded aborts
// the session at its time, and finish aborts it after maxAnswer bytes of stdout.
func (s *psqlSession) end() error {
	if s.stream == nil {
		return nil
	}
	_ = s.stream.Close()
	return s.await()
}

// sslModeSource is the service or the variable that gave the sslmode of psql.
type sslModeSource struct {
	mode, from string
}

// maxServiceLine is the size of the line buffer of libpq for a service file; a line of
// maxServiceLine-1 bytes or more is an error there.
const maxServiceLine = 1024

// checkLocalSSLMode rejects the sslmode that psql takes by itself and that needs TLS
// with run_on: local and a TCP host. psql then reaches the tunnel through a unix socket,
// where libpq ignores sslmode, so the leg from the target to the server would go
// without TLS or without the check of its certificate. Without the key sslmode libpq
// takes the value from the service PGSERVICE, then from PGSSLMODE (fe-connect.c,
// conninfo_add_defaults) of the environment of mega-doub, which psql inherits. A service
// whose sslmode cannot be told is an error too, and so is a value outside the sslmode
// list of libpq, with its source named. The errors never hold the lines of a service
// file, which may hold a password. When the check applies and passes, it returns the
// checked sslmode, which openPsql puts into the connection string: libpq reads the
// service file and the environment again at the connection, and a key of the connection
// string wins over both. Otherwise it returns nil.
func checkLocalSSLMode(cfg pgconn.Config) (*string, error) {
	e := cfg.Effective()
	if *e.RunOn != pgconn.RunOnLocal || strings.HasPrefix(*e.Host, "/") ||
		cfg.SSLMode != nil {
		return nil, nil
	}
	got, err := libpqSSLMode()
	if err != nil {
		return nil, fmt.Errorf("the sslmode that psql takes from its environment cannot be "+
			"told: %w; set sslmode in the configuration, or use client: pgx or "+
			"run_on: target", err)
	}
	if !slices.Contains(libpqSSLModes, got.mode) {
		return nil, fmt.Errorf("sslmode from %s is not one of %s", got.from,
			strings.Join(libpqSSLModes, ", "))
	}
	if slices.Contains(tlsSSLModes, got.mode) {
		return nil, fmt.Errorf("sslmode %s from %s is not applied by psql with "+
			"run_on: local and a TCP host: use client: pgx or run_on: target, or set "+
			"sslmode in the configuration to a value without TLS", got.mode, got.from)
	}
	return &got.mode, nil
}

// libpqSSLMode returns the sslmode that libpq takes for a connection string without
// sslmode and sslrootcert: the key of the service PGSERVICE, then PGSSLMODE, then
// PGREQUIRESSL starting with 1 (require), then prefer, or verify-full when sslrootcert
// from the service or PGSSLROOTCERT is system (fe-connect.c, conninfo_add_defaults).
func libpqSSLMode() (sslModeSource, error) {
	var service map[string]string
	name, ok := os.LookupEnv("PGSERVICE")
	if ok {
		var err error
		if service, err = lookupService(name); err != nil {
			return sslModeSource{}, err
		}
	}
	if mode, ok := service["sslmode"]; ok {
		return sslModeSource{mode, fmt.Sprintf("the service %q", name)}, nil
	}
	if mode, ok := os.LookupEnv("PGSSLMODE"); ok {
		return sslModeSource{mode, "PGSSLMODE"}, nil
	}
	if strings.HasPrefix(os.Getenv("PGREQUIRESSL"), "1") {
		return sslModeSource{"require", "PGREQUIRESSL"}, nil
	}
	rootCert, ok := service["sslrootcert"]
	if !ok {
		rootCert = os.Getenv("PGSSLROOTCERT")
	}
	if rootCert == "system" {
		return sslModeSource{"verify-full", "sslrootcert system"}, nil
	}
	return sslModeSource{"prefer", "the default"}, nil
}

// lookupService returns the keys sslmode and sslrootcert of the service in the order of
// libpq (fe-connect.c, parseServiceInfo): the file PGSERVICEFILE, or ~/.pg_service.conf
// when it exists, then pg_service.conf in PGSYSCONFDIR. libpq takes the last directory
// from a path compiled into it, which cannot be told, so a service that is not in the
// files of the user is an error without PGSYSCONFDIR.
func lookupService(name string) (map[string]string, error) {
	file, ok := os.LookupEnv("PGSERVICEFILE")
	if !ok {
		if home := homeDirectory(); home != "" {
			path := filepath.Join(home, ".pg_service.conf")
			if _, err := os.Stat(path); err == nil {
				file, ok = path, true
			}
		}
	}
	if ok {
		values, found, err := parseServiceFile(file, name)
		if found || err != nil {
			return values, err
		}
	}
	dir, ok := os.LookupEnv("PGSYSCONFDIR")
	if !ok {
		return nil, fmt.Errorf("the service %q is not in the files of the user, and "+
			"libpq reads the system pg_service.conf from a directory compiled into it: "+
			"set PGSYSCONFDIR", name)
	}
	file = filepath.Join(dir, "pg_service.conf")
	if _, err := os.Stat(file); err == nil {
		values, found, err := parseServiceFile(file, name)
		if found || err != nil {
			return values, err
		}
	}
	return nil, fmt.Errorf("the definition of the service %q is not found", name)
}

// homeDirectory returns the home directory as libpq does: HOME, else the directory of
// the user; it is empty when neither is known.
func homeDirectory() string {
	if home := os.Getenv("HOME"); home != "" {
		return home
	}
	if u, err := user.Current(); err == nil {
		return u.HomeDir
	}
	return ""
}

// parseServiceFile reads the group of service from the service file as libpq does
// (fe-connect.c, parseServiceFile) and returns the first value of sslmode and of
// sslrootcert in it and whether the group exists. A long line, a line without = or with
// the key service, a line of an LDAP lookup, and a line whose key is empty or has a
// white space, such as "sslmode = verify-full", are errors: no key of libpq has one, so
// libpq rejects the line as an unknown key (the list of its keys differs between
// versions, so other unknown keys are left to psql, which then does not connect).
func parseServiceFile(file, service string) (map[string]string, bool, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, false, fmt.Errorf("open the service file: %w", err)
	}
	defer func() { _ = f.Close() }()
	const space = " \t\n\v\f\r"
	values := map[string]string{}
	found := false
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		raw, err := r.ReadString('\n')
		if err != nil && (!errors.Is(err, io.EOF) || raw == "") {
			if errors.Is(err, io.EOF) {
				return values, found, nil
			}
			return nil, false, fmt.Errorf("read the service file %q: %w", file, err)
		}
		if len(raw) >= maxServiceLine-1 {
			return nil, false, fmt.Errorf("line %d is too long in the service file %q",
				n, file)
		}
		line := strings.Trim(raw, space)
		switch {
		case line == "" || line[0] == '#':
			continue
		case line[0] == '[':
			if found {
				return values, true, nil
			}
			found = len(line) > len(service)+1 && line[1:len(service)+1] == service &&
				line[len(service)+1] == ']'
			continue
		case !found:
			continue
		case strings.HasPrefix(line, "ldap"):
			return nil, false, fmt.Errorf("the LDAP lookup in line %d of the service "+
				"file %q is not supported", n, file)
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "service" || key == "" || strings.ContainsAny(key, space) {
			return nil, false, fmt.Errorf("syntax error in line %d of the service file %q",
				n, file)
		}
		if _, set := values[key]; !set && (key == "sslmode" || key == "sslrootcert") {
			values[key] = value
		}
	}
}

// cleanup closes the place and cancels the context of the session.
func (s *psqlSession) cleanup() error {
	err := s.place.Close()
	s.cancel()
	return err
}

// jscpd:ignore-start

// lineWriter passes every non-empty line written to it to fn without its end; a line
// feed and a carriage return both end a line. It is the lineWriter of pkg/pgconn.
type lineWriter struct {
	fn func(line string)
	// mu guards buf: the transport writes while bounded flushes after a timeout.
	mu  sync.Mutex
	buf []byte
}

// Write passes the complete lines of p, the rest waits for the next write or flush.
func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexAny(w.buf, "\r\n")
		if i < 0 {
			break
		}
		if i > 0 {
			w.fn(string(w.buf[:i]))
		}
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

// flush passes the rest without a line end as the last line.
func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.fn(string(w.buf))
		w.buf = nil
	}
}

// jscpd:ignore-end
