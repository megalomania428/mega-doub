// cspell:ignore keepalives labelfile pgbackup pgconn PGPASSWORD psql psqlrc spcmapfile
// cspell:ignore conninfo PGREQUIRESSL PGSERVICE PGSERVICEFILE PGSSLMODE PGSSLROOTCERT
// cspell:ignore PGSYSCONFDIR sslmode sslrootcert

// Package pgbackup is documented in pgbackup.go.
package pgbackup

import (
	"bufio"
	"context"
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
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/megalomania428/mega-doub/pkg/lines"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/pipesession"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// psqlProgram is the program of the session and the field program of its records.
const psqlProgram = "psql"

// psqlArgs are the options of psql before the connection string: no psqlrc, no prompt
// for a password, unaligned output without headers, no command tags, and the end of
// psql at the first failed query.
var psqlArgs = []string{"-X", "-w", "-A", "-t", "-q", "-v", "ON_ERROR_STOP=1"}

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

// psqlCloseTimeout and psqlCloseGrace are Timeout and Grace of the pipesession of psql,
// which a session takes when it opens: close and the wait after a broken exchange
// return at psqlCloseTimeout at the latest, and psql is aborted psqlCloseGrace before
// it. They are variables so that the tests can shorten them.
var (
	psqlCloseTimeout = closeTimeout
	psqlCloseGrace   = 2 * time.Second
)

// Errors of the session of psql.
var (
	errPsqlHung       = errors.New("psql did not end in time")
	errAnswerTooLarge = fmt.Errorf("the answer of psql is larger than %d bytes",
		pipesession.MaxAnswer)
	errPsqlEnded = errors.New("psql ended before the end of the answer")
	errBadLabel  = errors.New(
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
// session outlives ctx. On an error Discard aborts the session and closes it within
// psqlCloseTimeout.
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
		return nil, pipesession.WithContextError(ctx, err)
	}
	s := &psqlSession{Session: pipesession.New(pipesession.Config{Program: psqlProgram,
		Request: psqlRequest,
		Stderr:  lines.NewWriter(pgconn.Output(log, slog.LevelInfo, psqlProgram, "stderr")),
		Cancel:  cancel, Cleanup: place.Close, Timeout: psqlCloseTimeout,
		Grace: psqlCloseGrace, Hung: errPsqlHung, TooLarge: errAnswerTooLarge,
		Ended: errPsqlEnded, Control: true})}
	err = s.launch(ctx, life, place, cfg.Password, secrets)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, s.Discard(pipesession.WithContextError(ctx, err))
	}
	return s, nil
}

// psqlRequest returns the text of sql, which may be empty, and the \echo of the marker;
// psql flushes stdout after \echo.
func psqlRequest(sql, marker string) string {
	text := "\\echo " + marker + "\n"
	if sql != "" {
		text = sql + "\n" + text
	}
	return text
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

// psqlSession is a session in a process of psql. Its queries go to stdin of psql, each
// one followed by the \echo of the marker, and its answer is the lines of stdout up to
// the line that equals the marker. psql ends at the first failed query, so a failure
// gives the end of stdout and the result of psql with the tail of its stderr.
type psqlSession struct {
	*pipesession.Session
}

// launch starts psql of place, wrapped in passwordScript when ref is set, writes the
// password of ref as the first line of stdin and waits for the first marker. The errors
// never hold the password.
func (s *psqlSession) launch(ctx, life context.Context, place *pgconn.Place,
	ref secret.Ref, secrets secret.Resolver) error {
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
	cmd, err := place.PipeCommand(life, psqlProgram, pgconn.WithArgs(psqlArgs...),
		pgconn.WithDatabase("postgres"))
	if err != nil {
		return err
	}
	if line != "" {
		cmd.Args = slices.Concat([]string{"-c", passwordScript, "sh", cmd.Path}, cmd.Args)
		cmd.Path = "sh"
	}
	return s.Launch(ctx, life, place.Transport(), cmd, line)
}

// version implements session.
func (s *psqlSession) version(ctx context.Context) (int, error) {
	lines, err := s.Query(ctx, versionQuery+";")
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
	_, err := s.Query(ctx, transactionTimeoutQuery+";")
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
	_, err := s.Query(ctx, b.String())
	return err
}

// stop implements session: the answer is one line of two fields in base64.
func (s *psqlSession) stop(ctx context.Context, wait bool) (string, string, error) {
	lines, err := s.Query(ctx, fmt.Sprintf(psqlStopQuery, wait))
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
	s.Abort()
}

// close implements session: it ends psql, which also ends the sh of passwordScript, and
// closes the place within psqlCloseTimeout of its call, even when the closing of stdin,
// the transport or the closing of the place does not return; the rest of the work then
// ends in the background.
func (s *psqlSession) close() error {
	return s.Close()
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
