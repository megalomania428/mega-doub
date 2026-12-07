// cspell:ignore jackc pgconn PGAPPNAME PGDATABASE pgx pgxconn psql sslmode

package pgconn_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	pgxconn "github.com/jackc/pgx/v5/pgconn"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// errNoDeadline is the error of the deadlines of noDeadlineConn, as of a channel of ssh.
var errNoDeadline = errors.New("deadlines are not supported")

// noDeadlineConn is a connection that refuses every deadline.
type noDeadlineConn struct {
	net.Conn
}

func (noDeadlineConn) SetDeadline(time.Time) error      { return errNoDeadline }
func (noDeadlineConn) SetReadDeadline(time.Time) error  { return errNoDeadline }
func (noDeadlineConn) SetWriteDeadline(time.Time) error { return errNoDeadline }

// noDeadlineTransport is a dialTransport whose connections refuse deadlines.
type noDeadlineTransport struct {
	*dialTransport
}

// Dial returns the connection of the dialTransport without deadlines.
func (n noDeadlineTransport) Dial(ctx context.Context, network,
	address string) (net.Conn, error) {
	conn, err := n.dialTransport.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return noDeadlineConn{conn}, nil
}

// silentServer listens on a unix socket in dir, accepts connections and writes nothing.
// It returns the path of the socket; the listener and the connections close after the
// test.
func silentServer(t *testing.T, dir string) string {
	t.Helper()
	sock := filepath.Join(dir, "silent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	}()
	return sock
}

func TestClient_Version(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	const unsupported = "postgres server version 140013 is not supported: " +
		"15 or newer is required"
	tests := []struct {
		name        string
		versionBody string
		calls       int
		want        int
		wantErr     string
		wantExact   bool
		wantRuns    int
		wantServer  int
	}{
		{
			name: "below the minimum is kept", versionBody: `printf '140013\n'`,
			calls: 2, want: 140013, wantErr: unsupported, wantExact: true, wantRuns: 1,
			wantServer: 1,
		},
		{
			name: "supported is kept", versionBody: `printf '170004\n'`, calls: 2,
			want: 170004, wantRuns: 1, wantServer: 1,
		},
		{
			name: "failed query is not kept", versionBody: `echo boom >&2; exit 1`,
			calls: 2, wantErr: "query server version:", wantRuns: 2,
		},
		{
			name: "output that is no number", versionBody: `printf 'abc\n'`, calls: 1,
			wantErr: "query server version:", wantRuns: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakePsql(t, tt.versionBody, ":")
			rec := &logRecorder{}
			c := openPsql(t, f, rec).Client()
			for i := range tt.calls {
				got, err := c.Version(context.Background())
				if got != tt.want {
					t.Errorf("call %d: Client.Version() = %d, want %d", i+1, got, tt.want)
				}
				switch {
				case tt.wantErr == "" && err != nil:
					t.Errorf("call %d: Client.Version() error = %v", i+1, err)
				case tt.wantExact && (err == nil || err.Error() != tt.wantErr):
					t.Errorf("call %d: error = %v, want %q", i+1, err, tt.wantErr)
				case tt.wantErr != "" && !tt.wantExact &&
					(err == nil || !strings.HasPrefix(err.Error(), tt.wantErr)):
					t.Errorf("call %d: error = %v, want prefix %q", i+1, err, tt.wantErr)
				}
			}
			if runs := f.versionRuns(t); runs != tt.wantRuns {
				t.Errorf("runs of psql = %d, want %d", runs, tt.wantRuns)
			}
			if tt.wantRuns > 0 {
				wantArgs := []string{"-X", "-w", "-A", "-t", "-v", "ON_ERROR_STOP=1",
					"-c", "SHOW server_version_num"}
				if args := f.versionArgs(t); !slices.Equal(args, wantArgs) {
					t.Errorf("arguments of the version = %q, want %q", args, wantArgs)
				}
				env, err := os.ReadFile(f.file("version-env"))
				if err != nil || string(env) != "postgres\nmega-doub\n" {
					t.Errorf("PGDATABASE and PGAPPNAME of the version = %q, %v, want "+
						"postgres and mega-doub", env, err)
				}
			}
			records := rec.records(t, "postgres server")
			if len(records) != tt.wantServer {
				t.Fatalf("postgres server records = %d, want %d", len(records), tt.wantServer)
			}
			if tt.wantServer == 1 && records[0]["version"] != float64(tt.want) {
				t.Errorf("version of the record = %v, want %d", records[0]["version"],
					tt.want)
			}
		})
	}

	t.Run("concurrent calls query once", func(t *testing.T) {
		f := newFakePsql(t, `sleep 0.2; printf '170004\n'`, ":")
		rec := &logRecorder{}
		c := openPsql(t, f, rec).Client()
		const callers = 8
		results := make([]int, callers)
		errs := make([]error, callers)
		var wg sync.WaitGroup
		for i := range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results[i], errs[i] = c.Version(context.Background())
			}()
		}
		wg.Wait()
		for i := range callers {
			if results[i] != 170004 || errs[i] != nil {
				t.Errorf("caller %d: Client.Version() = %d, %v, want 170004", i,
					results[i], errs[i])
			}
		}
		if runs := f.versionRuns(t); runs != 1 {
			t.Errorf("runs of psql = %d, want 1", runs)
		}
		if got := len(rec.records(t, "postgres server")); got != 1 {
			t.Errorf("postgres server records = %d, want 1", got)
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		f := newFakePsql(t, `printf '170004\n'`, ":")
		rec := &logRecorder{}
		c := openPsql(t, f, rec).Client()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := c.Version(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("Client.Version() error = %v, want context.Canceled", err)
		}
		if runs := f.versionRuns(t); runs != 0 {
			t.Errorf("runs of psql = %d, want 0", runs)
		}
		if got := len(rec.records(t, "postgres server")); got != 0 {
			t.Errorf("postgres server records = %d, want 0", got)
		}
	})

	t.Run("pgx without a server", func(t *testing.T) {
		neutralizePGEnv(t)
		target := newDialTransport("", errDial)
		rec := &logRecorder{}
		c := pgconn.Config{Host: ptr("db.internal"), Client: ptr("pgx"),
			SSLMode: ptr("disable"), Password: "test:pw"}
		p, err := c.Open(context.Background(), pgconn.WithTransport(target),
			pgconn.WithSecrets(mapResolver{"test:pw": testPassword}),
			pgconn.WithLogger(rec.logger()))
		if err != nil {
			t.Fatalf("Config.Open() error = %v", err)
		}
		t.Cleanup(func() { _ = p.Close() })
		client := p.Client()
		want := [][2]string{{"tcp", "db.internal:5432"}}
		for i := range 2 {
			_, err := client.Version(context.Background())
			if err == nil {
				t.Fatalf("call %d: Client.Version() error = nil", i+1)
			}
			if got := target.recorded(); !slices.Equal(got, slices.Repeat(want, i+1)) {
				t.Errorf("call %d: Dial calls = %v, want %d of %v", i+1, got, i+1, want)
			}
			if !errors.Is(err, errDial) {
				t.Errorf("call %d: error %v does not wrap the error of Dial", i+1, err)
			}
			var ce *pgxconn.ConnectError
			if errors.As(err, &ce) {
				t.Errorf("call %d: error %v holds *pgconn.ConnectError", i+1, err)
			}
			if strings.Contains(err.Error(), testPassword) {
				t.Errorf("call %d: the error holds the password: %v", i+1, err)
			}
		}
		if got := len(rec.records(t, "postgres server")); got != 0 {
			t.Errorf("postgres server records = %d, want 0", got)
		}
		_, err = client.Databases(context.Background())
		if err == nil || !strings.HasPrefix(err.Error(), "query server version:") {
			t.Errorf("Client.Databases() error = %v, want prefix %q", err,
				"query server version:")
		}
		if err != nil && strings.Contains(err.Error(), testPassword) {
			t.Errorf("the error of Databases holds the password: %v", err)
		}
		if strings.Contains(rec.text(), testPassword) {
			t.Errorf("the log holds the password: %q", rec.text())
		}
	})

	t.Run("pgx with run_on local dials through the target", func(t *testing.T) {
		neutralizePGEnv(t)
		shortTempDir(t)
		target := newDialTransport("", errDial)
		c := pgconn.Config{RunOn: ptr("local"), Host: ptr("db.internal"),
			Client: ptr("pgx"), SSLMode: ptr("disable")}
		p, err := c.Open(context.Background(), pgconn.WithTransport(target),
			pgconn.WithLocalTransport(transport.NewLocal()))
		if err != nil {
			t.Fatalf("Config.Open() error = %v", err)
		}
		t.Cleanup(func() { _ = p.Close() })
		if _, err := p.Client().Version(context.Background()); !errors.Is(err, errDial) {
			t.Errorf("Client.Version() error = %v, want the error of Dial", err)
		}
		want := [][2]string{{"tcp", "db.internal:5432"}}
		if got := target.recorded(); !slices.Equal(got, want) {
			t.Errorf("Dial calls = %v, want %v", got, want)
		}
	})

	t.Run("pgx stops on the cancellation without deadlines", func(t *testing.T) {
		neutralizePGEnv(t)
		tmp := shortTempDir(t)
		target := noDeadlineTransport{newDialTransport(silentServer(t, tmp), nil)}
		rec := &logRecorder{}
		c := pgconn.Config{Host: ptr("db.internal"), Client: ptr("pgx"),
			SSLMode: ptr("disable")}
		p, err := c.Open(context.Background(), pgconn.WithTransport(target),
			pgconn.WithLogger(rec.logger()))
		if err != nil {
			t.Fatalf("Config.Open() error = %v", err)
		}
		t.Cleanup(func() { _ = p.Close() })
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		time.AfterFunc(200*time.Millisecond, cancel)
		done := make(chan error, 1)
		go func() {
			_, err := p.Client().Version(ctx)
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Client.Version() error = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Client.Version() did not return 5 s after the cancellation of ctx")
		}
		if got := len(rec.records(t, "postgres server")); got != 0 {
			t.Errorf("postgres server records = %d, want 0", got)
		}
	})
}
