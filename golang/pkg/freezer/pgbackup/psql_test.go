// cspell:ignore dbname hostaddr labelfile pgbackup pgconn PGPASSWORD postgresql psql
// cspell:ignore esac spcmap spcmapfile
// cspell:ignore nsslmode PGREQUIRESSL PGSERVICE PGSERVICEFILE PGSSLMODE PGSSLROOTCERT
// cspell:ignore PGSYSCONFDIR sslmode sslrootcert

package pgbackup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/pipesession"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// testLabel is the label of the freezers of the tests.
const testLabel = "mega-doub-test-1"

// requireSh skips the test without the programs of the fake psql in PATH; in GitHub
// Actions the test fails instead.
func requireSh(t *testing.T) {
	t.Helper()
	for _, name := range []string{"sh", "head", "tr", "sleep"} {
		if _, err := exec.LookPath(name); err != nil {
			if os.Getenv("GITHUB_ACTIONS") == "true" {
				t.Fatalf("%s is not in PATH: %v", name, err)
			}
			t.Skipf("%s is not in PATH: %v", name, err)
		}
	}
}

// recordTransport is the transport of the target in the tests: it records the commands
// of Pipe without their streams and runs them on the local transport without User. With
// hold, Pipe waits for the end of its context instead, as for a busy session of ssh.
type recordTransport struct {
	transport.Transport
	hold bool
	// holdWait, when set, makes the wait of every Pipe wait for its closing first.
	holdWait chan struct{}
	// holdClose, when set, makes Close of the stream of every Pipe wait for its closing
	// first, as the closing of stdin of a session of ssh that cannot write.
	holdClose chan struct{}
	mu        sync.Mutex
	cmds      []transport.Cmd
	ctxs      []context.Context
}

// newRecordTransport returns a recordTransport over transport.NewLocal.
func newRecordTransport() *recordTransport {
	return &recordTransport{Transport: transport.NewLocal()}
}

// record appends cmd without its streams.
func (r *recordTransport) record(cmd transport.Cmd) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	r.cmds = append(r.cmds, cmd)
}

// pipeContext returns the context of the only Pipe call.
func (r *recordTransport) pipeContext(t *testing.T) context.Context {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.ctxs) != 1 {
		t.Fatalf("Pipe was called %d times, want once", len(r.ctxs))
	}
	return r.ctxs[0]
}

// recorded returns the recorded commands.
func (r *recordTransport) recorded() []transport.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]transport.Cmd(nil), r.cmds...)
}

// Pipe records cmd and starts it without User.
func (r *recordTransport) Pipe(ctx context.Context,
	cmd transport.Cmd) (io.ReadWriteCloser, func() error, error) {
	r.record(cmd)
	r.mu.Lock()
	r.ctxs = append(r.ctxs, ctx)
	r.mu.Unlock()
	if r.hold {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	cmd.User = ""
	stream, wait, err := r.Transport.Pipe(ctx, cmd)
	if err == nil && r.holdWait != nil {
		inner := wait
		wait = func() error {
			<-r.holdWait
			return inner()
		}
	}
	if err == nil && r.holdClose != nil {
		stream = heldCloseStream{ReadWriteCloser: stream, release: r.holdClose}
	}
	return stream, wait, err
}

// heldCloseStream is a stream whose Close waits for the closing of release.
type heldCloseStream struct {
	io.ReadWriteCloser
	release <-chan struct{}
}

// Close waits for release and then closes the stream.
func (h heldCloseStream) Close() error {
	<-h.release
	return h.ReadWriteCloser.Close()
}

// dialTransport is the transport of the target whose Dial waits for the closing of
// release and ignores its context, as a connection that the transport cannot
// interrupt; dialing closes at the first call of Dial.
type dialTransport struct {
	transport.Transport
	dialing chan struct{}
	release chan struct{}
	once    sync.Once
}

// Dial signals dialing, waits for release and fails.
func (d *dialTransport) Dial(context.Context, string, string) (net.Conn, error) {
	d.once.Do(func() { close(d.dialing) })
	<-d.release
	return nil, errors.New("dial released")
}

// logBuffer keeps the records of a JSON logger.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write stores the output of the handler.
func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// has tells whether a decoded string of the records holds the text.
func (l *logBuffer) has(t *testing.T, text string) bool {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	scanner := bufio.NewScanner(bytes.NewReader(l.buf.Bytes()))
	for scanner.Scan() {
		var rec map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
			t.Fatalf("decode record %q: %v", scanner.Text(), err)
		}
		if anyHas(rec, text) {
			return true
		}
	}
	return false
}

// anyHas tells whether a string inside the decoded JSON value holds the text.
func anyHas(v any, text string) bool {
	switch v := v.(type) {
	case string:
		return strings.Contains(v, text)
	case map[string]any:
		for k, e := range v {
			if strings.Contains(k, text) || anyHas(e, text) {
				return true
			}
		}
	case []any:
		for _, e := range v {
			if anyHas(e, text) {
				return true
			}
		}
	}
	return false
}

// stderrLines returns the lines of the records postgres output of stderr of psql.
func (l *logBuffer) stderrLines(t *testing.T) []string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var lines []string
	scanner := bufio.NewScanner(bytes.NewReader(l.buf.Bytes()))
	for scanner.Scan() {
		var rec map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
			t.Fatalf("decode record %q: %v", scanner.Text(), err)
		}
		if rec["msg"] == "postgres output" && rec["level"] == "INFO" &&
			rec["program"] == "psql" && rec["stream"] == "stderr" {
			lines = append(lines, fmt.Sprint(rec["line"]))
		}
	}
	return lines
}

// fakePsql writes the program psql into a new directory and returns the directory. The
// program runs begin, with the directory in $dir, and writes every line of stdin to the
// file stdin of the directory. It gathers the lines of a query in $q; at the line
// \echo <marker> it runs answer with the marker in $m, prints the marker and starts the
// next query. It ends at the end of stdin.
func fakePsql(t *testing.T, begin, answer string) string {
	t.Helper()
	dir := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
dir='%s'
%s
q=''
while IFS= read -r line; do
	printf '%%s\n' "$line" >> "$dir/stdin"
	case "$line" in
	'\echo '*)
		m=${line#'\echo '}
		%s
		printf '%%s\n' "$m"
		q=''
		;;
	*)
		q="$q$line
"
		;;
	esac
done
`, dir, begin, answer)
	if err := os.WriteFile(filepath.Join(dir, "psql"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// fakeAnswers are the sh commands of fakePsql that answer the query of the version,
// pg_backup_start and pg_backup_stop.
type fakeAnswers struct {
	version string
	start   string
	stop    string
}

// code returns the answer of fakePsql.
func (a fakeAnswers) code() string {
	return fmt.Sprintf(`case "$q" in
		*'SHOW server_version_num;'*) %s ;;
		*'pg_backup_start('*) %s ;;
		*'pg_backup_stop('*) %s ;;
		esac`, a.version, a.start, a.stop)
}

// okAnswers answers as PostgreSQL of version num with labelFile and mapFile.
func okAnswers(num int, labelFile, mapFile string) fakeAnswers {
	return fakeAnswers{version: fmt.Sprintf("echo %d", num), start: "echo 0/2000028",
		stop: fmt.Sprintf("echo '%s|%s'",
			base64.StdEncoding.EncodeToString([]byte(labelFile)),
			base64.StdEncoding.EncodeToString([]byte(mapFile)))}
}

// testLabelFile is a labelfile longer than 57 bytes, so the base64 of the server would
// span lines.
const testLabelFile = "START WAL LOCATION: 0/2000028 (file 000000010000000000000002)\n" +
	"CHECKPOINT LOCATION: 0/2000060\nBACKUP METHOD: streamed\n" +
	"LABEL: mega-doub-test-1\n"

// psqlFreezer builds the freezer of cfg with the client psql from binDir, tr as the
// transport of the target, the label and the logger of logs.
func psqlFreezer(t *testing.T, cfg Config, binDir, label string, tr *recordTransport,
	logs *logBuffer, extra ...hook.FreezerOption) (*freezer, string) {
	t.Helper()
	cfg.FreezerBase = config.FreezerBase{Provider: Provider}
	cfg.BinDir = &binDir
	dir := t.TempDir()
	opts := append([]hook.FreezerOption{hook.WithFreezerConfig(cfg),
		hook.WithFreezerDir(dir), hook.WithFreezerTransport(tr),
		hook.WithFreezerLabel(label),
		hook.WithFreezerResolver(secret.New(secret.VaultOptions{})),
		hook.WithFreezerLogger(slog.New(slog.NewJSONHandler(logs,
			&slog.HandlerOptions{Level: slog.LevelDebug})))}, extra...)
	f, err := build(opts...)
	if err != nil {
		t.Fatalf("build() error = %v", err)
	}
	return f.(*freezer), dir
}

// stdinLines returns the lines that psql of binDir read, with the marker replaced by
// <marker>; every marker must be the same.
func stdinLines(t *testing.T, binDir string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(binDir, "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	marker := ""
	for i, line := range lines {
		rest, ok := strings.CutPrefix(line, `\echo `)
		if !ok {
			continue
		}
		if marker == "" {
			marker = rest
		}
		if rest != marker || !strings.HasPrefix(rest, pipesession.MarkerPrefix) ||
			len(rest) != len(pipesession.MarkerPrefix)+26 {
			t.Errorf("marker %q, want the same marker %q with prefix %q", rest, marker,
				pipesession.MarkerPrefix)
		}
		lines[i] = `\echo <marker>`
	}
	return lines
}

// startLines are the lines of start with the label and the flag fast.
func startLines(label string, fast bool) []string {
	return []string{"SET idle_session_timeout = 0;", "SET statement_timeout = 0;",
		"SET tcp_keepalives_count = 6;", "SET tcp_keepalives_idle = 60;",
		"SET tcp_keepalives_interval = 10;",
		fmt.Sprintf("SELECT pg_backup_start('%s', %t);", label, fast), `\echo <marker>`}
}

func Test_psqlSession_freezeThaw(t *testing.T) {
	requireSh(t)
	spread := Config{Checkpoint: ptr(checkpointSpread), WaitForArchive: ptr(false)}
	markerData := okAnswers(160004, testLabelFile, "")
	markerData.start = `printf '%s\n' "x$m" "${m}x" "$m$m" 0/2000028`
	tests := []struct {
		name      string
		cfg       Config
		answers   fakeAnswers
		wantStdin []string
		wantMap   string
	}{
		{name: "label only on 16", answers: okAnswers(160004, testLabelFile, ""),
			wantStdin: slices.Concat([]string{`\echo <marker>`,
				"SHOW server_version_num;", `\echo <marker>`},
				startLines(testLabel, true),
				[]string{fmt.Sprintf(psqlStopQuery, true), `\echo <marker>`})},
		{name: "label and map on 17", cfg: spread,
			answers: okAnswers(170004, testLabelFile, "16384 /srv/tbs\n"),
			wantMap: "16384 /srv/tbs\n",
			wantStdin: slices.Concat([]string{`\echo <marker>`,
				"SHOW server_version_num;", `\echo <marker>`,
				"SET transaction_timeout = 0;", `\echo <marker>`},
				startLines(testLabel, false),
				[]string{fmt.Sprintf(psqlStopQuery, false), `\echo <marker>`})},
		{name: "marker inside data", answers: markerData,
			wantStdin: slices.Concat([]string{`\echo <marker>`,
				"SHOW server_version_num;", `\echo <marker>`},
				startLines(testLabel, true),
				[]string{fmt.Sprintf(psqlStopQuery, true), `\echo <marker>`})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			binDir := fakePsql(t, "", tt.answers.code())
			tr := newRecordTransport()
			f, dir := psqlFreezer(t, tt.cfg, binDir, testLabel, tr, &logBuffer{})
			if err := f.Freeze(context.Background()); err != nil {
				t.Fatalf("freezer.Freeze() error = %v", err)
			}
			if err := f.Thaw(context.Background()); err != nil {
				t.Fatalf("freezer.Thaw() error = %v", err)
			}
			if got := stdinLines(t, binDir); !slices.Equal(got, tt.wantStdin) {
				t.Errorf("stdin of psql = %q, want %q", got, tt.wantStdin)
			}
			label, err := os.ReadFile(filepath.Join(dir, labelName))
			if err != nil || string(label) != testLabelFile {
				t.Errorf("%s = %q, %v, want %q", labelName, label, err, testLabelFile)
			}
			spcmap, err := os.ReadFile(filepath.Join(dir, mapName))
			switch {
			case tt.wantMap == "":
				if !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s without a map: error = %v", mapName, err)
				}
			case err != nil || string(spcmap) != tt.wantMap:
				t.Errorf("%s = %q, %v, want %q", mapName, spcmap, err, tt.wantMap)
			}
			want := []transport.Cmd{{Path: filepath.Join(binDir, "psql"),
				Args: append(slices.Clone(psqlArgs), "host='/var/run/postgresql' "+
					"hostaddr='' port='5432' dbname='postgres' "+
					"application_name='mega-doub'"), Control: true}}
			if got := tr.recorded(); !reflect.DeepEqual(got, want) {
				t.Errorf("commands = %#v, want %#v", got, want)
			}
		})
	}
}

func Test_psqlSession_errors(t *testing.T) {
	requireSh(t)
	ok := okAnswers(160004, testLabelFile, "")
	startFails := ok
	startFails.start = "echo 'ERROR:  permission denied for function " +
		"pg_backup_start' >&2; exit 3"
	tooLarge := ok
	tooLarge.version = `head -c 1100000 /dev/zero | tr '\000' a; echo`
	dies := ok
	dies.start = `echo 0/2000028; printf '%s\n' "$m"; ` +
		"echo 'connection to server was lost' >&2; exit 2"
	threeFields := ok
	threeFields.stop = "echo 'a|b|c'"
	tests := []struct {
		name       string
		begin      string
		answers    fakeAnswers
		wantFreeze []string
		wantThaw   []string
		wantStderr []string
	}{
		{name: "connection fails",
			begin:   "echo 'psql: error: connection to server failed' >&2; exit 2",
			answers: ok,
			wantFreeze: []string{"connect: ", "exit code 2",
				"connection to server failed"},
			wantStderr: []string{"psql: error: connection to server failed"}},
		{name: "start fails", answers: startFails,
			wantFreeze: []string{"start backup: ", "exit code 3", "permission denied"},
			wantStderr: []string{
				"ERROR:  permission denied for function pg_backup_start"}},
		{name: "answer too large", answers: tooLarge,
			wantFreeze: []string{"query server version: " + errAnswerTooLarge.Error()}},
		{name: "psql dies between queries", answers: dies,
			wantThaw:   []string{"backup is not usable: stop backup: "},
			wantStderr: []string{"connection to server was lost"}},
		{name: "three fields", answers: threeFields,
			wantThaw: []string{"backup is not usable: stop backup: ",
				"unexpected answer of 3 fields"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			binDir := fakePsql(t, tt.begin, tt.answers.code())
			logs := &logBuffer{}
			f, dir := psqlFreezer(t, Config{}, binDir, testLabel, newRecordTransport(),
				logs)
			err := f.Freeze(context.Background())
			if tt.wantFreeze != nil {
				if err == nil {
					t.Fatal("freezer.Freeze() error = nil, want an error")
				}
				for _, part := range tt.wantFreeze {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("freezer.Freeze() error = %v, want %q in it", err, part)
					}
				}
			} else if err != nil {
				t.Fatalf("freezer.Freeze() error = %v", err)
			}
			err = f.Thaw(context.Background())
			if tt.wantThaw != nil {
				if err == nil {
					t.Fatal("freezer.Thaw() error = nil, want an error")
				}
				for _, part := range tt.wantThaw {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("freezer.Thaw() error = %v, want %q in it", err, part)
					}
				}
			} else if err != nil {
				t.Errorf("freezer.Thaw() error = %v", err)
			}
			if exists(t, dir, labelName) {
				t.Errorf("%s is written after a failure", labelName)
			}
			if got := logs.stderrLines(t); !slices.Equal(got, tt.wantStderr) {
				t.Errorf("stderr records = %q, want %q", got, tt.wantStderr)
			}
		})
	}
}

func Test_psqlSession_password(t *testing.T) {
	requireSh(t)
	keep := `printf '%s\n' "$PGPASSWORD" >"$dir/password"; echo "$PPID" >"$dir/ppid"`
	password := ` pa:ss\word '$x" `
	tests := []struct {
		name     string
		password string
		begin    string
		timeout  time.Duration
		// wantFreeze lists the accepted causes of the error of Freeze, one of them is
		// enough; none means that Freeze passes. wantText is a text of the error.
		wantFreeze []error
		wantText   string
	}{
		{name: "connected", password: password, begin: keep},
		{name: "connection fails", password: password,
			begin:      keep + "; echo 'psql: error: refused' >&2; exit 2",
			wantFreeze: []error{errPsqlEnded, syscall.EPIPE}, wantText: "exit code 2"},
		{name: "psql hangs to the end of ctx", password: password,
			begin: keep + "; sleep 30", timeout: time.Second,
			wantFreeze: []error{context.DeadlineExceeded}},
		{name: "line feed in the password", password: "pa\nss",
			wantFreeze: []error{errBadPassword}},
		{name: "carriage return in the password", password: "pa\rss",
			wantFreeze: []error{errBadPassword}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("FAKE_PGBACKUP_PASSWORD", tt.password)
			t.Setenv("PGPASSWORD", "inherited")
			binDir := fakePsql(t, tt.begin, okAnswers(160004, testLabelFile, "").code())
			tr := newRecordTransport()
			cfg := Config{}
			cfg.Password = "env:FAKE_PGBACKUP_PASSWORD"
			cfg.RunAs = ptr("postgres")
			logs := &logBuffer{}
			f, _ := psqlFreezer(t, cfg, binDir, testLabel, tr, logs)
			ctx := context.Background()
			if tt.timeout != 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.timeout)
				defer cancel()
			}
			err := f.Freeze(ctx)
			if len(tt.wantFreeze) == 0 && err != nil {
				t.Fatalf("freezer.Freeze() error = %v", err)
			}
			if len(tt.wantFreeze) != 0 && !slices.ContainsFunc(tt.wantFreeze,
				func(want error) bool { return errors.Is(err, want) }) {
				t.Fatalf("freezer.Freeze() error = %v, want one of %v", err,
					tt.wantFreeze)
			}
			if tt.wantText != "" && (err == nil ||
				!strings.Contains(err.Error(), tt.wantText)) {
				t.Errorf("freezer.Freeze() error = %v, want %q in it", err, tt.wantText)
			}
			if err != nil && strings.Contains(err.Error(), tt.password) {
				t.Errorf("freezer.Freeze() error %q holds the password", err)
			}
			if len(tt.wantFreeze) == 0 {
				defer func() {
					if err := f.Thaw(context.Background()); err != nil {
						t.Errorf("freezer.Thaw() error = %v", err)
					}
					if logs.has(t, tt.password) {
						t.Errorf("log records hold the password after the thaw")
					}
				}()
			}
			if logs.has(t, tt.password) {
				t.Errorf("log records hold the password")
			}
			got := tr.recorded()
			if slices.Contains(tt.wantFreeze, errBadPassword) {
				if len(got) != 0 {
					t.Errorf("commands = %#v, want none", got)
				}
				return
			}
			data, err := os.ReadFile(filepath.Join(binDir, "password"))
			if err != nil || string(data) != tt.password+"\n" {
				t.Errorf("PGPASSWORD of psql = %q, %v, want %q", data, err, tt.password)
			}
			// exec replaces sh by psql, so the parent of psql is the process that
			// started sh, and the signals of the transport reach psql.
			ppid, err := os.ReadFile(filepath.Join(binDir, "ppid"))
			if wantPpid := fmt.Sprintf("%d\n", os.Getpid()); err != nil ||
				string(ppid) != wantPpid {
				t.Errorf("parent of psql = %q, %v, want %q", ppid, err, wantPpid)
			}
			want := []transport.Cmd{{Path: "sh", User: "postgres",
				Args: slices.Concat([]string{"-c", passwordScript, "sh",
					filepath.Join(binDir, "psql")}, psqlArgs,
					[]string{"host='/var/run/postgresql' hostaddr='' port='5432' " +
						"dbname='postgres' application_name='mega-doub'"}), Control: true}}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("commands = %#v, want %#v", got, want)
			}
			if len(tt.wantFreeze) == 0 {
				wantStdin := slices.Concat([]string{`\echo <marker>`,
					"SHOW server_version_num;", `\echo <marker>`},
					startLines(testLabel, true))
				if got := stdinLines(t, binDir); !slices.Equal(got, wantStdin) {
					t.Errorf("stdin of psql = %q, want %q", got, wantStdin)
				}
			}
		})
	}
}

func Test_psqlSession_openCanceled(t *testing.T) {
	requireSh(t)
	tr := newRecordTransport()
	tr.hold = true
	binDir := fakePsql(t, "", okAnswers(160004, testLabelFile, "").code())
	f, _ := psqlFreezer(t, Config{}, binDir, testLabel, tr, &logBuffer{})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.Freeze(ctx) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("freezer.Freeze() error = %v, want %v", err,
				context.DeadlineExceeded)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("freezer.Freeze() still waits for Pipe 29 s after the end of ctx")
	}
}

func Test_psqlSession_openErrorHung(t *testing.T) {
	requireSh(t)
	limit := shortenClose(t)
	tests := []struct {
		name      string
		begin     string
		timeout   time.Duration
		holdClose bool
		// wantErr are parts of the error of Freeze; wantCause is an error that it holds.
		wantErr   []string
		wantCause error
		wantHung  bool
	}{
		{name: "psql ends before the marker", begin: "echo 'psql: error: no route' >&2; exit 2",
			wantErr: []string{"connect: ", "exit code 2", "no route"}},
		{name: "psql ends before the marker and closing of stdin hangs",
			begin:     "echo 'psql: error: no route' >&2; exit 2",
			holdClose: true, wantHung: true,
			wantErr: []string{"connect: ", "exit code 2", "no route"}},
		{name: "ctx ends while psql is silent", begin: "exec sleep 60",
			timeout: 500 * time.Millisecond, wantCause: context.DeadlineExceeded},
		{name: "ctx ends while psql is silent and closing of stdin hangs",
			begin: "exec sleep 60", timeout: 500 * time.Millisecond, holdClose: true,
			wantHung: true, wantCause: context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			binDir := fakePsql(t, tt.begin, okAnswers(160004, testLabelFile, "").code())
			tr := newRecordTransport()
			if tt.holdClose {
				tr.holdClose = make(chan struct{})
				release := sync.OnceFunc(func() { close(tr.holdClose) })
				t.Cleanup(release)
			}
			f, dir := psqlFreezer(t, Config{}, binDir, testLabel, tr, &logBuffer{})
			ctx := context.Background()
			if tt.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.timeout)
				defer cancel()
			}
			var err error
			elapsed := within(t, "freezer.Freeze()", tt.timeout+limit,
				func() { err = f.Freeze(ctx) })
			if err == nil {
				t.Fatal("freezer.Freeze() error = nil, want an error")
			}
			for _, part := range tt.wantErr {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("freezer.Freeze() error = %v, want %q in it", err, part)
				}
			}
			if tt.wantCause != nil && !errors.Is(err, tt.wantCause) {
				t.Errorf("freezer.Freeze() error = %v, want %v in it", err, tt.wantCause)
			}
			if got := errors.Is(err, errPsqlHung); got != tt.wantHung {
				t.Errorf("errors.Is(freezer.Freeze() error, errPsqlHung) = %t, want %t: %v",
					got, tt.wantHung, err)
			}
			if tt.wantHung && elapsed < tt.timeout+limit/2 {
				t.Errorf("freezer.Freeze() took %v, want the wait for the closing", elapsed)
			}
			if exists(t, dir, labelName) {
				t.Errorf("%s is written after a failure", labelName)
			}
		})
	}
}

func Test_psqlSession_label(t *testing.T) {
	requireSh(t)
	tests := []struct {
		name      string
		label     string
		wantErr   error
		wantStart string
	}{
		{name: "quote", label: "it's",
			wantStart: "SELECT pg_backup_start('it''s', true);"},
		{name: "backslash", label: `a\b`, wantErr: errBadLabel},
		{name: "line feed", label: "a\nb", wantErr: errBadLabel},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			binDir := fakePsql(t, "", okAnswers(160004, testLabelFile, "").code())
			f, _ := psqlFreezer(t, Config{}, binDir, tt.label, newRecordTransport(),
				&logBuffer{})
			err := f.Freeze(context.Background())
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("freezer.Freeze() error = %v, want %v", err, tt.wantErr)
			}
			_ = f.Thaw(context.Background())
			lines := stdinLines(t, binDir)
			started := slices.ContainsFunc(lines, func(line string) bool {
				return strings.HasPrefix(line, "SELECT pg_backup_start(")
			})
			if tt.wantStart == "" && started {
				t.Errorf("stdin of psql = %q, want no pg_backup_start", lines)
			}
			if tt.wantStart != "" && !slices.Contains(lines, tt.wantStart) {
				t.Errorf("stdin of psql = %q, want %q", lines, tt.wantStart)
			}
		})
	}
}

func Test_psqlSession_Thaw_canceled(t *testing.T) {
	requireSh(t)
	answers := okAnswers(160004, testLabelFile, "")
	answers.stop = "while IFS= read -r line; do :; done"
	binDir := fakePsql(t, "", answers.code())
	f, dir := psqlFreezer(t, Config{}, binDir, testLabel, newRecordTransport(),
		&logBuffer{})
	if err := f.Freeze(context.Background()); err != nil {
		t.Fatalf("freezer.Freeze() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := f.Thaw(ctx)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) ||
		!strings.HasPrefix(err.Error(), "backup is not usable: ") {
		t.Fatalf("freezer.Thaw() error = %v, want not usable with the deadline", err)
	}
	if elapsed := time.Since(start); elapsed > closeTimeout {
		t.Errorf("freezer.Thaw() took %v, want less than %v", elapsed, closeTimeout)
	}
	if exists(t, dir, labelName) {
		t.Errorf("%s is written after the cancellation", labelName)
	}
}

// shortenClose sets the limits of end and broken for the test and returns the limit of
// the wait, psqlCloseTimeout; psql is aborted psqlCloseGrace before it.
func shortenClose(t *testing.T) time.Duration {
	t.Helper()
	timeout, grace := psqlCloseTimeout, psqlCloseGrace
	psqlCloseTimeout, psqlCloseGrace = 1500*time.Millisecond, 1000*time.Millisecond
	t.Cleanup(func() { psqlCloseTimeout, psqlCloseGrace = timeout, grace })
	return psqlCloseTimeout
}

// watchAbort starts to watch the context of the only Pipe of tr, which the abort of
// the session cancels; the returned function waits for the cancellation and returns its
// time since the call of watchAbort.
func watchAbort(t *testing.T, tr *recordTransport) func() time.Duration {
	t.Helper()
	ctx := tr.pipeContext(t)
	start := time.Now()
	at := make(chan time.Duration, 1)
	go func() {
		<-ctx.Done()
		at <- time.Since(start)
	}()
	return func() time.Duration {
		select {
		case d := <-at:
			return d
		case <-time.After(30 * time.Second):
			t.Fatal("the context of psql is not canceled")
			return 0
		}
	}
}

// openHeldPsql opens the session of the fake psql of binDir on a transport whose wait
// does not return until the returned function is called.
func openHeldPsql(t *testing.T, binDir string, logs *logBuffer) (*psqlSession,
	*recordTransport, func()) {
	t.Helper()
	tr := newRecordTransport()
	tr.holdWait = make(chan struct{})
	release := sync.OnceFunc(func() { close(tr.holdWait) })
	t.Cleanup(release)
	log := slog.New(slog.NewJSONHandler(logs, nil))
	s, err := psqlOpener(pgconn.Config{BinDir: &binDir}, tr, nil,
		secret.New(secret.VaultOptions{}), log)(context.Background())
	if err != nil {
		t.Fatalf("psqlOpener() error = %v", err)
	}
	return s.(*psqlSession), tr, release
}

// within runs fn and fails the test when it does not return within d plus a margin
// for a slow machine; it returns the time of fn.
func within(t *testing.T, what string, d time.Duration, fn func()) time.Duration {
	t.Helper()
	const margin = 5 * time.Second
	start := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(d + margin):
		t.Fatalf("%s did not return within %v", what, d+margin)
	}
	return time.Since(start)
}

// waitDone fails the test when the goroutine of finish does not end after the release
// of the wait of the transport.
func waitDone(t *testing.T, s *psqlSession) {
	t.Helper()
	select {
	case <-s.Finished():
	case <-time.After(30 * time.Second):
		t.Fatal("the goroutine of the wait of psql does not end after its result")
	}
}

func Test_psqlSession_closeBounded(t *testing.T) {
	requireSh(t)
	limit := shortenClose(t)

	t.Run("close", func(t *testing.T) {
		binDir := fakePsql(t, "", okAnswers(160004, testLabelFile, "").code())
		s, tr, release := openHeldPsql(t, binDir, &logBuffer{})
		if _, err := s.version(context.Background()); err != nil {
			t.Fatalf("version() error = %v", err)
		}
		abortedAt := watchAbort(t, tr)
		var err error
		elapsed := within(t, "close()", limit, func() { err = s.close() })
		if !errors.Is(err, errPsqlHung) {
			t.Errorf("close() error = %v, want %v", err, errPsqlHung)
		}
		if elapsed < limit || elapsed > limit+psqlCloseGrace/2 {
			t.Errorf("close() took %v, want %v with a margin of half of the grace",
				elapsed, limit)
		}
		if at := abortedAt(); at >= limit {
			t.Errorf("psql is aborted after %v, want before the limit %v", at, limit)
		}
		if again := s.close(); again != nil {
			t.Errorf("repeated close() error = %v, want nil", again)
		}
		release()
		waitDone(t, s)
	})

	t.Run("psql ends before the answer", func(t *testing.T) {
		answers := okAnswers(160004, testLabelFile, "")
		answers.version = "echo 'psql: connection lost' >&2; exit 2"
		binDir := fakePsql(t, "", answers.code())
		logs := &logBuffer{}
		s, tr, release := openHeldPsql(t, binDir, logs)
		abortedAt := watchAbort(t, tr)
		var err error
		elapsed := within(t, "version()", limit, func() {
			_, err = s.version(context.Background())
		})
		if at := abortedAt(); at >= limit {
			t.Errorf("psql is aborted after %v, want before the limit %v", at, limit)
		}
		if !errors.Is(err, errPsqlEnded) || !errors.Is(err, errPsqlHung) {
			t.Errorf("version() error = %v, want %v and %v", err, errPsqlEnded,
				errPsqlHung)
		}
		if elapsed < limit || elapsed > limit+psqlCloseGrace/2 {
			t.Errorf("version() took %v, want %v with a margin of half of the grace",
				elapsed, limit)
		}
		var closeErr error
		closeTime := within(t, "close()", 0, func() { closeErr = s.close() })
		if !errors.Is(closeErr, errPsqlHung) || closeTime > limit/2 {
			t.Errorf("close() = %v after %v, want %v at once", closeErr, closeTime,
				errPsqlHung)
		}
		want := []string{"psql: connection lost"}
		if got := logs.stderrLines(t); !slices.Equal(got, want) {
			t.Errorf("stderr records = %q, want %q", got, want)
		}
		release()
		waitDone(t, s)
	})

	t.Run("closing of stdin", func(t *testing.T) {
		binDir := fakePsql(t, "", okAnswers(160004, testLabelFile, "").code())
		tr := newRecordTransport()
		tr.holdClose = make(chan struct{})
		release := sync.OnceFunc(func() { close(tr.holdClose) })
		t.Cleanup(release)
		s, err := psqlOpener(pgconn.Config{BinDir: &binDir}, tr, nil,
			secret.New(secret.VaultOptions{}), slog.New(slog.DiscardHandler))(
			context.Background())
		if err != nil {
			t.Fatalf("psqlOpener() error = %v", err)
		}
		ps := s.(*psqlSession)
		abortedAt := watchAbort(t, tr)
		var closeErr error
		elapsed := within(t, "close()", limit, func() { closeErr = ps.close() })
		if !errors.Is(closeErr, errPsqlHung) {
			t.Errorf("close() error = %v, want %v", closeErr, errPsqlHung)
		}
		if elapsed < limit || elapsed > limit+psqlCloseGrace/2 {
			t.Errorf("close() took %v, want %v with a margin of half of the grace",
				elapsed, limit)
		}
		if at := abortedAt(); at >= limit {
			t.Errorf("psql is aborted after %v, want before the limit %v", at, limit)
		}
		if again := ps.close(); again != nil {
			t.Errorf("repeated close() error = %v, want nil", again)
		}
		release()
		shutdownEndedIn(t, ps)
	})

	t.Run("closing of the place", func(t *testing.T) {
		libpqEnv(t)
		binDir := fakePsql(t, "", okAnswers(160004, testLabelFile, "").code())
		target := &dialTransport{Transport: transport.NewLocal(),
			dialing: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(target.release) })
		t.Cleanup(release)
		local := newRecordTransport()
		cfg := pgconn.Config{BinDir: &binDir, Host: ptr("db.example"),
			RunOn: ptr(pgconn.RunOnLocal), SSLMode: ptr("disable")}
		s, err := psqlOpener(cfg, target, local, secret.New(secret.VaultOptions{}),
			slog.New(slog.DiscardHandler))(context.Background())
		if err != nil {
			t.Fatalf("psqlOpener() error = %v", err)
		}
		ps := s.(*psqlSession)
		cmds := local.recorded()
		if len(cmds) != 1 {
			t.Fatalf("psql commands = %d, want 1", len(cmds))
		}
		match := regexp.MustCompile(`host='([^']+)'`).FindStringSubmatch(
			cmds[0].Args[len(cmds[0].Args)-1])
		if match == nil {
			t.Fatalf("no host in the arguments %q", cmds[0].Args)
		}
		socketDir := match[1]
		conn, err := net.Dial("unix", filepath.Join(socketDir, ".s.PGSQL.5432"))
		if err != nil {
			t.Fatalf("connect to the tunnel: %v", err)
		}
		defer func() { _ = conn.Close() }()
		select {
		case <-target.dialing:
		case <-time.After(30 * time.Second):
			t.Fatal("the tunnel does not dial the target")
		}
		abortedAt := watchAbort(t, local)
		var closeErr error
		elapsed := within(t, "close()", limit, func() { closeErr = ps.close() })
		if !errors.Is(closeErr, errPsqlHung) {
			t.Errorf("close() error = %v, want %v", closeErr, errPsqlHung)
		}
		if elapsed < limit || elapsed > limit+psqlCloseGrace/2 {
			t.Errorf("close() took %v, want %v with a margin of half of the grace",
				elapsed, limit)
		}
		if at := abortedAt(); at >= limit {
			t.Errorf("the session is aborted after %v, want before the limit %v", at,
				limit)
		}
		release()
		shutdownEndedIn(t, ps)
		if _, err := os.Stat(socketDir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the directory of the tunnel after the release: Stat() error = %v, "+
				"want %v", err, fs.ErrNotExist)
		}
	})

	t.Run("thaw", func(t *testing.T) {
		answers := okAnswers(160004, testLabelFile, "")
		answers.stop = "while IFS= read -r line; do :; done"
		binDir := fakePsql(t, "", answers.code())
		tr := newRecordTransport()
		tr.holdWait = make(chan struct{})
		t.Cleanup(sync.OnceFunc(func() { close(tr.holdWait) }))
		f, dir := psqlFreezer(t, Config{}, binDir, testLabel, tr, &logBuffer{})
		if err := f.Freeze(context.Background()); err != nil {
			t.Fatalf("freezer.Freeze() error = %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		var err error
		elapsed := within(t, "freezer.Thaw()", 300*time.Millisecond+limit,
			func() { err = f.Thaw(ctx) })
		if err == nil || !errors.Is(err, context.DeadlineExceeded) ||
			!strings.HasPrefix(err.Error(), "backup is not usable: ") {
			t.Errorf("freezer.Thaw() error = %v, want not usable with the deadline", err)
		}
		if elapsed > 300*time.Millisecond+limit+time.Second {
			t.Errorf("freezer.Thaw() took %v, want about %v", elapsed,
				300*time.Millisecond+limit)
		}
		if exists(t, dir, labelName) {
			t.Errorf("%s is written after the failure", labelName)
		}
	})
}

// shutdownEndedIn fails the test when the work of shutdown of s does not end after the
// release of what it waited for.
func shutdownEndedIn(t *testing.T, s *psqlSession) {
	t.Helper()
	select {
	case <-s.ShutdownDone():
	case <-time.After(30 * time.Second):
		t.Fatal("the work of shutdown does not end after the release")
	}
}

// libpqEnv gives the process an environment of libpq without the service and the
// variables of sslmode, and an empty home directory; it returns the home directory.
func libpqEnv(t *testing.T) string {
	t.Helper()
	for _, key := range []string{"PGSERVICE", "PGSERVICEFILE", "PGSYSCONFDIR",
		"PGSSLMODE", "PGREQUIRESSL", "PGSSLROOTCERT"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unset %s: %v", key, err)
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home
}

// writeFileIn writes text to the file name in dir and returns its path.
func writeFileIn(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func Test_checkLocalSSLMode(t *testing.T) {
	const secretWord = "s3cr3t-word"
	tcp := pgconn.Config{Host: ptr("db.example"), RunOn: ptr(pgconn.RunOnLocal)}
	with := func(f func(c *pgconn.Config)) pgconn.Config {
		c := tcp
		f(&c)
		return c
	}
	svc := func(body string) string {
		return "[other]\nsslmode=verify-full\n\n[svc]\n" + body
	}
	verifyFull := svc("sslmode=verify-full\n")
	long := strings.Repeat("x", 1100)
	tests := []struct {
		name string
		cfg  pgconn.Config
		env  map[string]string
		// files are written to the home directory (.pg_service.conf), to the directory
		// of PGSYSCONFDIR (pg_service.conf) and to a file of PGSERVICEFILE (service.conf).
		home, sysconf, serviceFile string
		// wantErr is a text of the error; empty means no error.
		wantErr string
	}{
		{name: "no variables", cfg: tcp},
		{name: "PGSSLMODE require", cfg: tcp,
			env: map[string]string{"PGSSLMODE": "require"}, wantErr: "PGSSLMODE"},
		{name: "PGSSLMODE verify-ca", cfg: tcp,
			env: map[string]string{"PGSSLMODE": "verify-ca"}, wantErr: "verify-ca"},
		{name: "PGSSLMODE verify-full", cfg: tcp,
			env: map[string]string{"PGSSLMODE": "verify-full"}, wantErr: "verify-full"},
		{name: "PGSSLMODE prefer", cfg: tcp, env: map[string]string{"PGSSLMODE": "prefer"}},
		{name: "PGSSLMODE allow", cfg: tcp, env: map[string]string{"PGSSLMODE": "allow"}},
		{name: "PGSSLMODE disable", cfg: tcp, env: map[string]string{"PGSSLMODE": "disable"}},
		{name: "key disable over PGSSLMODE verify-full",
			cfg: with(func(c *pgconn.Config) { c.SSLMode = ptr("disable") }),
			env: map[string]string{"PGSSLMODE": "verify-full"}},
		{name: "socket directory", cfg: with(func(c *pgconn.Config) {
			c.Host = ptr("/var/run/postgresql")
		}), env: map[string]string{"PGSSLMODE": "verify-full"}},
		{name: "default socket directory", cfg: pgconn.Config{RunOn: ptr(pgconn.RunOnLocal)},
			env: map[string]string{"PGSSLMODE": "verify-full"}},
		{name: "run_on target", cfg: with(func(c *pgconn.Config) {
			c.RunOn = ptr(pgconn.RunOnTarget)
		}), env: map[string]string{"PGSSLMODE": "verify-full"}},
		{name: "run_on by default", cfg: pgconn.Config{Host: ptr("db.example")},
			env: map[string]string{"PGSSLMODE": "verify-full"}},
		{name: "PGREQUIRESSL 1", cfg: tcp, env: map[string]string{"PGREQUIRESSL": "1"},
			wantErr: "PGREQUIRESSL"},
		{name: "PGREQUIRESSL 0", cfg: tcp, env: map[string]string{"PGREQUIRESSL": "0"}},
		{name: "PGSSLMODE over PGREQUIRESSL", cfg: tcp,
			env: map[string]string{"PGREQUIRESSL": "1", "PGSSLMODE": "disable"}},
		{name: "PGSSLROOTCERT system", cfg: tcp,
			env: map[string]string{"PGSSLROOTCERT": "system"}, wantErr: "verify-full"},
		{name: "PGSSLROOTCERT system with PGSSLMODE prefer", cfg: tcp,
			env: map[string]string{"PGSSLROOTCERT": "system", "PGSSLMODE": "prefer"}},
		{name: "PGSSLROOTCERT file", cfg: tcp,
			env: map[string]string{"PGSSLROOTCERT": "/etc/root.crt"}},
		{name: "service verify-full in the file of PGSERVICEFILE", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("host=x\nsslmode=verify-full\n"), wantErr: `service "svc"`},
		{name: "service require in the home directory", cfg: tcp,
			env:  map[string]string{"PGSERVICE": "svc"},
			home: svc("sslmode=require\n"), wantErr: "require"},
		{name: "service verify-ca in the system directory", cfg: tcp,
			env:     map[string]string{"PGSERVICE": "svc"},
			sysconf: svc("sslmode=verify-ca\n"), wantErr: "verify-ca"},
		{name: "service in the system directory after a file without it", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[another]\nsslmode=disable\n",
			sysconf:     svc("sslmode=verify-full\n"), wantErr: "verify-full"},
		{name: "service disable over PGSSLMODE verify-full", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc", "PGSSLMODE": "verify-full"},
			serviceFile: svc("sslmode=disable\n")},
		{name: "service without sslmode with PGSSLMODE verify-full", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc", "PGSSLMODE": "verify-full"},
			serviceFile: svc("host=x\n"), wantErr: "PGSSLMODE"},
		{name: "service sslrootcert system", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("sslrootcert=system\n"), wantErr: "verify-full"},
		{name: "service with the first sslmode", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("sslmode=disable\nsslmode=verify-full\n")},
		{name: "service with comments and spaces", cfg: tcp,
			env: map[string]string{"PGSERVICE": "svc"},
			serviceFile: "# comment\n\n  [svc]  \n\t# comment\n\t host=x \n" +
				"  sslmode=verify-full  \n[next]\nsslmode=disable\n",
			wantErr: "verify-full"},
		{name: "service at the end of the file without a line feed", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[svc]\nsslmode=verify-full", wantErr: "verify-full"},
		{name: "key sslmode over the service", cfg: with(func(c *pgconn.Config) {
			c.SSLMode = ptr("disable")
		}), env: map[string]string{"PGSERVICE": "svc"}, serviceFile: verifyFull},
		{name: "service for a socket directory", cfg: with(func(c *pgconn.Config) {
			c.Host = ptr("/var/run/postgresql")
		}), env: map[string]string{"PGSERVICE": "svc"}, serviceFile: verifyFull},
		{name: "service for run_on target", cfg: with(func(c *pgconn.Config) {
			c.RunOn = ptr(pgconn.RunOnTarget)
		}), env: map[string]string{"PGSERVICE": "svc"}, serviceFile: verifyFull},
		{name: "service that is not found", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[another]\nsslmode=disable\n", sysconf: "[third]\n",
			wantErr: "is not found"},
		{name: "service not in the files of the user and no system directory", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[another]\n", wantErr: "PGSYSCONFDIR"},
		{name: "service with a missing file of PGSERVICEFILE", cfg: tcp,
			env:     map[string]string{"PGSERVICE": "svc", "PGSERVICEFILE": "/nonexistent/s.conf"},
			wantErr: "open the service file"},
		{name: "service with a line without =", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("password=" + secretWord + "\n" + secretWord + "\n"),
			wantErr:     "syntax error in line 6"},
		{name: "service with a space before =", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("sslmode = verify-full\n"), wantErr: "syntax error in line 5"},
		{name: "service with a tab before =", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("sslmode\t=verify-full\n"), wantErr: "syntax error in line 5"},
		{name: "service with a space in the key", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("ssl mode=verify-full\n"), wantErr: "syntax error in line 5"},
		{name: "service with an empty key", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("=verify-full\n"), wantErr: "syntax error in line 5"},
		{name: "service with a space after =", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("sslmode= verify-full\n"), wantErr: `service "svc"`},
		{name: "service with an unknown sslmode", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("sslmode=bogus\n"), wantErr: `service "svc"`},
		{name: "service with an empty sslmode", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("sslmode=\n"), wantErr: `service "svc"`},
		{name: "PGSSLMODE empty", cfg: tcp, env: map[string]string{"PGSSLMODE": ""},
			wantErr: "PGSSLMODE"},
		{name: "PGSSLMODE unknown", cfg: tcp, env: map[string]string{"PGSSLMODE": "bogus"},
			wantErr: "PGSSLMODE"},
		{name: "PGSSLMODE unknown with the key", cfg: with(func(c *pgconn.Config) {
			c.SSLMode = ptr("disable")
		}), env: map[string]string{"PGSSLMODE": "bogus"}},
		{name: "service with a space before = in another group", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[other]\nsslmode = verify-full\n[svc]\nsslmode=disable\n"},
		{name: "service with a nested service", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("service=other\nsslmode=disable\n"), wantErr: "syntax error"},
		{name: "service with an LDAP lookup", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("ldap://x/y\nsslmode=disable\n"), wantErr: "LDAP"},
		{name: "service with a long line", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("password=" + strings.Repeat("x", 1100) + "\nsslmode=disable\n"),
			wantErr:     "too long"},
		{name: "service line of 1022 bytes", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("password=" + strings.Repeat("x", 1012) + "\nsslmode=disable\n")},
		{name: "service line of 1023 bytes", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("password=" + strings.Repeat("x", 1013) + "\nsslmode=disable\n"),
			wantErr:     "too long"},
		{name: "long line after the end of the group", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("sslmode=disable\n[next]\npassword=" + long + "\n")},
		{name: "long comment after the end of the group", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("sslmode=disable\n[next]\n#" + long + "\n")},
		{name: "long line after the group at the end of the file", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("sslmode=disable\n\n[next]\n" + long)},
		{name: "long header of the group after the group", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("sslmode=disable\n[" + long + "]\n"), wantErr: "too long"},
		{name: "long line before the group in another group", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[other]\npassword=" + long + "\n[svc]\nsslmode=disable\n",
			wantErr:     "too long"},
		{name: "long comment before the group", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: "#" + long + "\n[svc]\nsslmode=disable\n",
			wantErr:     "too long"},
		{name: "long line before the group in the file of the user", cfg: tcp,
			env:     map[string]string{"PGSERVICE": "svc"},
			home:    "[other]\npassword=" + long + "\n",
			sysconf: "[svc]\nsslmode=disable\n", wantErr: "too long"},
		{name: "long line in the system file after the group of the user file", cfg: tcp,
			env:         map[string]string{"PGSERVICE": "svc"},
			serviceFile: svc("sslmode=disable\n"),
			sysconf:     "[svc]\npassword=" + long + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := libpqEnv(t)
			for key, value := range tt.env {
				t.Setenv(key, value)
			}
			if tt.home != "" {
				writeFileIn(t, home, ".pg_service.conf", tt.home)
			}
			if tt.sysconf != "" {
				dir := t.TempDir()
				writeFileIn(t, dir, "pg_service.conf", tt.sysconf)
				t.Setenv("PGSYSCONFDIR", dir)
			}
			if tt.serviceFile != "" {
				t.Setenv("PGSERVICEFILE", writeFileIn(t, t.TempDir(), "service.conf",
					tt.serviceFile))
			}
			_, err := checkLocalSSLMode(tt.cfg)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("checkLocalSSLMode() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("checkLocalSSLMode() error = %v, want %q in it", err, tt.wantErr)
			}
			if strings.Contains(err.Error(), secretWord) {
				t.Errorf("checkLocalSSLMode() error %q holds a line of the service file", err)
			}
		})
	}
}

func Test_psqlSession_sslmode(t *testing.T) {
	requireSh(t)
	password := "pa:ss-word-of-sslmode-test"
	tests := []struct {
		name string
		env  map[string]string
		// serviceFile is the file of PGSERVICEFILE.
		serviceFile string
		sslmode     *string
		// wantErr is a text of the error of Freeze; empty means that Freeze passes.
		wantErr string
	}{
		{name: "PGSSLMODE require", env: map[string]string{"PGSSLMODE": "require"},
			wantErr: "PGSSLMODE"},
		{name: "PGSSLMODE verify-ca", env: map[string]string{"PGSSLMODE": "verify-ca"},
			wantErr: "verify-ca"},
		{name: "PGSSLMODE verify-full", env: map[string]string{"PGSSLMODE": "verify-full"},
			wantErr: "verify-full"},
		{name: "service verify-full", env: map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[svc]\nsslmode=verify-full\npassword=" + password + "\n",
			wantErr:     `service "svc"`},
		{name: "service with an unknown sslmode", env: map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[svc]\npassword=" + password + "\nbroken\n",
			wantErr:     "cannot be told"},
		{name: "service with a space before =", env: map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[svc]\nsslmode = verify-full\npassword=" + password + "\n",
			wantErr:     "cannot be told"},
		{name: "PGSSLMODE prefer", env: map[string]string{"PGSSLMODE": "prefer"}},
		{name: "key disable over PGSSLMODE verify-full",
			env: map[string]string{"PGSSLMODE": "verify-full"}, sslmode: ptr("disable")},
		{name: "key disable over the service", env: map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[svc]\nsslmode=verify-full\n", sslmode: ptr("disable")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			libpqEnv(t)
			t.Setenv("FAKE_PGBACKUP_PASSWORD", password)
			for key, value := range tt.env {
				t.Setenv(key, value)
			}
			if tt.serviceFile != "" {
				t.Setenv("PGSERVICEFILE", writeFileIn(t, t.TempDir(), "service.conf",
					tt.serviceFile))
			}
			binDir := fakePsql(t, "", okAnswers(160004, testLabelFile, "").code())
			target, local := newRecordTransport(), newRecordTransport()
			cfg := Config{}
			cfg.Host = ptr("db.example")
			cfg.RunOn = ptr(pgconn.RunOnLocal)
			cfg.SSLMode = tt.sslmode
			cfg.Password = "env:FAKE_PGBACKUP_PASSWORD"
			logs := &logBuffer{}
			f, _ := psqlFreezer(t, cfg, binDir, testLabel, target, logs,
				hook.WithFreezerLocalTransport(local))
			err := f.Freeze(context.Background())
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("freezer.Freeze() error = %v", err)
				}
				if got := local.recorded(); len(got) != 1 {
					t.Errorf("psql commands = %d, want 1", len(got))
				}
				if err := f.Thaw(context.Background()); err != nil {
					t.Errorf("freezer.Thaw() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("freezer.Freeze() error = %v, want %q in it", err, tt.wantErr)
			}
			if strings.Contains(err.Error(), password) || logs.has(t, password) {
				t.Errorf("the error or the log holds the password: %v", err)
			}
			if got := local.recorded(); len(got) != 0 {
				t.Errorf("psql commands = %#v, want none", got)
			}
			if got := target.recorded(); len(got) != 0 {
				t.Errorf("target commands = %#v, want none", got)
			}
			if _, statErr := os.Stat(filepath.Join(binDir, "stdin")); statErr == nil {
				t.Errorf("psql was started: it read its stdin")
			}
		})
	}
}

func Test_psqlSession_sslmodeCanceled(t *testing.T) {
	requireSh(t)
	libpqEnv(t)
	service := filepath.Join(t.TempDir(), "service.conf")
	if err := syscall.Mkfifo(service, 0o600); err != nil {
		t.Skipf("no FIFO on this platform: %v", err)
	}
	t.Setenv("PGSERVICE", "svc")
	t.Setenv("PGSERVICEFILE", service)
	// Opening the FIFO for reading and writing ends the read of the check that waits for a
	// writer; the check then ends in the background.
	t.Cleanup(func() {
		if f, err := os.OpenFile(service, os.O_RDWR, 0); err == nil {
			_ = f.Close()
		}
	})
	binDir := fakePsql(t, "", okAnswers(160004, testLabelFile, "").code())
	target, local := newRecordTransport(), newRecordTransport()
	cfg := Config{}
	cfg.Host = ptr("db.example")
	cfg.RunOn = ptr(pgconn.RunOnLocal)
	f, _ := psqlFreezer(t, cfg, binDir, testLabel, target, &logBuffer{},
		hook.WithFreezerLocalTransport(local))
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	var err error
	within(t, "freezer.Freeze()", 300*time.Millisecond, func() { err = f.Freeze(ctx) })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("freezer.Freeze() error = %v, want %v", err, context.DeadlineExceeded)
	}
	if got := local.recorded(); len(got) != 0 {
		t.Errorf("psql commands = %#v, want none", got)
	}
	if got := target.recorded(); len(got) != 0 {
		t.Errorf("target commands = %#v, want none", got)
	}
	if _, statErr := os.Stat(filepath.Join(binDir, "stdin")); statErr == nil {
		t.Errorf("psql was started: it read its stdin")
	}
}

// connString returns the connection string, the last argument, of the only command that
// tr recorded.
func connString(t *testing.T, tr *recordTransport) string {
	t.Helper()
	cmds := tr.recorded()
	if len(cmds) != 1 {
		t.Fatalf("commands = %#v, want one", cmds)
	}
	return cmds[0].Args[len(cmds[0].Args)-1]
}

// swapTransport is a recordTransport that runs before every Pipe, the point between the
// check of sslmode and the start of psql.
type swapTransport struct {
	*recordTransport
	before func()
}

// Pipe runs before and then Pipe of the recordTransport.
func (s swapTransport) Pipe(ctx context.Context,
	cmd transport.Cmd) (io.ReadWriteCloser, func() error, error) {
	s.before()
	return s.recordTransport.Pipe(ctx, cmd)
}

func Test_psqlSession_sslmodePassed(t *testing.T) {
	requireSh(t)
	tests := []struct {
		name string
		env  map[string]string
		// serviceFile is the file of PGSERVICEFILE.
		serviceFile string
		// wantMode is the sslmode of the connection string of psql.
		wantMode string
	}{
		{name: "default", wantMode: "prefer"},
		{name: "PGREQUIRESSL 0", env: map[string]string{"PGREQUIRESSL": "0"},
			wantMode: "prefer"},
		{name: "PGSSLMODE disable", env: map[string]string{"PGSSLMODE": "disable"},
			wantMode: "disable"},
		{name: "PGSSLMODE allow", env: map[string]string{"PGSSLMODE": "allow"},
			wantMode: "allow"},
		{name: "PGSSLMODE prefer", env: map[string]string{"PGSSLMODE": "prefer"},
			wantMode: "prefer"},
		{name: "PGSSLMODE disable with PGSSLROOTCERT system",
			env:      map[string]string{"PGSSLMODE": "disable", "PGSSLROOTCERT": "system"},
			wantMode: "disable"},
		{name: "PGSSLMODE over PGREQUIRESSL",
			env:      map[string]string{"PGSSLMODE": "allow", "PGREQUIRESSL": "1"},
			wantMode: "allow"},
		{name: "service disable", env: map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[svc]\nsslmode=disable\n", wantMode: "disable"},
		{name: "service disable over PGSSLMODE verify-full",
			env:         map[string]string{"PGSERVICE": "svc", "PGSSLMODE": "verify-full"},
			serviceFile: "[svc]\nsslmode=disable\n", wantMode: "disable"},
		{name: "service without sslmode with PGSSLMODE allow",
			env:         map[string]string{"PGSERVICE": "svc", "PGSSLMODE": "allow"},
			serviceFile: "[svc]\nhost=x\n", wantMode: "allow"},
		{name: "service without sslmode", env: map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[svc]\nhost=x\n", wantMode: "prefer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			libpqEnv(t)
			for key, value := range tt.env {
				t.Setenv(key, value)
			}
			if tt.serviceFile != "" {
				t.Setenv("PGSERVICEFILE", writeFileIn(t, t.TempDir(), "service.conf",
					tt.serviceFile))
			}
			binDir := fakePsql(t, "", okAnswers(160004, testLabelFile, "").code())
			target, local := newRecordTransport(), newRecordTransport()
			cfg := Config{}
			cfg.Host = ptr("db.example")
			cfg.RunOn = ptr(pgconn.RunOnLocal)
			f, _ := psqlFreezer(t, cfg, binDir, testLabel, target, &logBuffer{},
				hook.WithFreezerLocalTransport(local))
			if err := f.Freeze(context.Background()); err != nil {
				t.Fatalf("freezer.Freeze() error = %v", err)
			}
			if err := f.Thaw(context.Background()); err != nil {
				t.Errorf("freezer.Thaw() error = %v", err)
			}
			want := " sslmode='" + tt.wantMode + "' dbname='postgres' "
			if got := connString(t, local); !strings.Contains(got, want) {
				t.Errorf("connection string = %q, want %q in it", got, want)
			}
		})
	}
}

func Test_psqlSession_sslmodeReplaced(t *testing.T) {
	requireSh(t)
	libpqEnv(t)
	service := writeFileIn(t, t.TempDir(), "service.conf", "[svc]\nsslmode=disable\n")
	t.Setenv("PGSERVICE", "svc")
	t.Setenv("PGSERVICEFILE", service)
	t.Setenv("PGSSLMODE", "verify-full")
	binDir := fakePsql(t, "", okAnswers(160004, testLabelFile, "").code())
	target, record := newRecordTransport(), newRecordTransport()
	local := swapTransport{record, func() {
		replaced := writeFileIn(t, filepath.Dir(service), "new.conf",
			"[svc]\nsslmode=verify-full\n")
		if err := os.Rename(replaced, service); err != nil {
			t.Errorf("replace the service file: %v", err)
		}
	}}
	cfg := Config{}
	cfg.Host = ptr("db.example")
	cfg.RunOn = ptr(pgconn.RunOnLocal)
	f, _ := psqlFreezer(t, cfg, binDir, testLabel, target, &logBuffer{},
		hook.WithFreezerLocalTransport(local))
	if err := f.Freeze(context.Background()); err != nil {
		t.Fatalf("freezer.Freeze() error = %v", err)
	}
	if err := f.Thaw(context.Background()); err != nil {
		t.Errorf("freezer.Thaw() error = %v", err)
	}
	if got, err := os.ReadFile(service); err != nil ||
		!strings.Contains(string(got), "verify-full") {
		t.Fatalf("service file = %q, %v, want the replaced one", got, err)
	}
	got := connString(t, record)
	if want := " sslmode='disable' dbname='postgres' "; !strings.Contains(got, want) {
		t.Errorf("connection string = %q, want %q in it", got, want)
	}
}

func Test_psqlSession_sslmodeRefused(t *testing.T) {
	requireSh(t)
	tests := []struct {
		name string
		env  map[string]string
		// serviceFile is the file of PGSERVICEFILE.
		serviceFile string
		wantErr     string
	}{
		{name: "PGSSLMODE empty", env: map[string]string{"PGSSLMODE": ""},
			wantErr: "PGSSLMODE"},
		{name: "PGSSLMODE unknown", env: map[string]string{"PGSSLMODE": "bogus"},
			wantErr: "PGSSLMODE"},
		{name: "PGREQUIRESSL 1", env: map[string]string{"PGREQUIRESSL": "1"},
			wantErr: "PGREQUIRESSL"},
		{name: "service unknown", env: map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[svc]\nsslmode=bogus\npassword=pa-ss-word\n",
			wantErr:     `service "svc"`},
		{name: "service empty", env: map[string]string{"PGSERVICE": "svc"},
			serviceFile: "[svc]\nsslmode=\npassword=pa-ss-word\n", wantErr: `service "svc"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			libpqEnv(t)
			for key, value := range tt.env {
				t.Setenv(key, value)
			}
			if tt.serviceFile != "" {
				t.Setenv("PGSERVICEFILE", writeFileIn(t, t.TempDir(), "service.conf",
					tt.serviceFile))
			}
			binDir := fakePsql(t, "", okAnswers(160004, testLabelFile, "").code())
			target, local := newRecordTransport(), newRecordTransport()
			cfg := Config{}
			cfg.Host = ptr("db.example")
			cfg.RunOn = ptr(pgconn.RunOnLocal)
			f, _ := psqlFreezer(t, cfg, binDir, testLabel, target, &logBuffer{},
				hook.WithFreezerLocalTransport(local))
			err := f.Freeze(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("freezer.Freeze() error = %v, want %q in it", err, tt.wantErr)
			}
			if strings.Contains(err.Error(), "pa-ss-word") {
				t.Errorf("the error holds the password: %v", err)
			}
			if got := local.recorded(); len(got) != 0 {
				t.Errorf("psql commands = %#v, want none", got)
			}
			if _, statErr := os.Stat(filepath.Join(binDir, "stdin")); statErr == nil {
				t.Errorf("psql was started: it read its stdin")
			}
		})
	}
}

func Test_psqlSession_sslmodeNotPassed(t *testing.T) {
	requireSh(t)
	tests := []struct {
		name string
		cfg  func(c *Config)
		// onTarget tells that psql runs on the transport of the target.
		onTarget bool
		// wantSSLMode is the sslmode of the connection string; empty means no key.
		wantSSLMode string
	}{
		{name: "run_on target", cfg: func(c *Config) {
			c.Host = ptr("db.example")
			c.RunOn = ptr(pgconn.RunOnTarget)
		}, onTarget: true},
		{name: "socket directory", cfg: func(c *Config) {
			c.RunOn = ptr(pgconn.RunOnLocal)
		}},
		{name: "key sslmode", cfg: func(c *Config) {
			c.Host = ptr("db.example")
			c.RunOn = ptr(pgconn.RunOnLocal)
			c.SSLMode = ptr("allow")
		}, wantSSLMode: "allow"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			libpqEnv(t)
			t.Setenv("PGSSLMODE", "disable")
			binDir := fakePsql(t, "", okAnswers(160004, testLabelFile, "").code())
			target, local := newRecordTransport(), newRecordTransport()
			cfg := Config{}
			tt.cfg(&cfg)
			f, _ := psqlFreezer(t, cfg, binDir, testLabel, target, &logBuffer{},
				hook.WithFreezerLocalTransport(local))
			if err := f.Freeze(context.Background()); err != nil {
				t.Fatalf("freezer.Freeze() error = %v", err)
			}
			if err := f.Thaw(context.Background()); err != nil {
				t.Errorf("freezer.Thaw() error = %v", err)
			}
			ran, idle := local, target
			if tt.onTarget {
				ran, idle = target, local
			}
			if got := idle.recorded(); len(got) != 0 {
				t.Errorf("commands of the other transport = %#v, want none", got)
			}
			got := connString(t, ran)
			if tt.wantSSLMode == "" {
				if strings.Contains(got, "sslmode") {
					t.Errorf("connection string = %q, want no sslmode", got)
				}
				return
			}
			if want := " sslmode='" + tt.wantSSLMode + "' "; !strings.Contains(got, want) {
				t.Errorf("connection string = %q, want %q in it", got, want)
			}
		})
	}
}

func Test_psqlOpener_sslmodeConfigKept(t *testing.T) {
	requireSh(t)
	libpqEnv(t)
	cfg := pgconn.Config{Host: ptr("db.example"), RunOn: ptr(pgconn.RunOnLocal),
		BinDir: ptr(fakePsql(t, "", okAnswers(160004, testLabelFile, "").code()))}
	var modes []string
	for _, mode := range []string{"disable", "allow"} {
		t.Setenv("PGSSLMODE", mode)
		target, local := newRecordTransport(), newRecordTransport()
		open := psqlOpener(cfg, target, local, secret.New(secret.VaultOptions{}), nil)
		s, err := open(context.Background())
		if err != nil {
			t.Fatalf("opener() error = %v", err)
		}
		if err := s.close(); err != nil {
			t.Errorf("session.close() error = %v", err)
		}
		modes = append(modes, connString(t, local))
	}
	for i, want := range []string{" sslmode='disable' ", " sslmode='allow' "} {
		if !strings.Contains(modes[i], want) {
			t.Errorf("connection string %d = %q, want %q in it", i, modes[i], want)
		}
	}
	if cfg.SSLMode != nil {
		t.Errorf("cfg.SSLMode = %q, want nil", *cfg.SSLMode)
	}
}
