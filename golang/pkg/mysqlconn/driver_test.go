// cspell:ignore mysqlconn nr

package mysqlconn_test

import (
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// errDial is the error of the failing dialTransport of the tests of the driver.
var errDial = errors.New("dial refused")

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
// It returns the path of the socket and the channel that gets the first accepted
// connection; the listener and the connections close after the test.
func silentServer(t *testing.T, dir string) (string, <-chan net.Conn) {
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
	accepted := make(chan net.Conn, 1)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
			select {
			case accepted <- conn:
			default:
			}
		}
	}()
	return sock, accepted
}

// openDriver opens the place of c with the client driver for MySQL on the transport
// target with opts and the logger of rec; it closes after the test.
func openDriver(t *testing.T, c mysqlconn.Config, target transport.Transport,
	rec *logRecorder, opts ...mysqlconn.Option) *mysqlconn.Place {
	t.Helper()
	c.Client = ptr(mysqlconn.ClientDriver)
	p, err := c.Open(context.Background(), append([]mysqlconn.Option{
		mysqlconn.WithTransport(target), mysqlconn.WithLocalTransport(transport.NewLocal()),
		mysqlconn.WithFamily(mysqlconn.FamilyMySQL), mysqlconn.WithLogger(rec.logger())},
		opts...)...)
	if err != nil {
		t.Fatalf("Config.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func TestDriverClient_dial(t *testing.T) {
	tests := []struct {
		name string
		c    mysqlconn.Config
		want [2]string
	}{
		{name: "default socket", want: [2]string{"unix", mysqlconn.DefaultHost}},
		{
			name: "host and port over tcp",
			c:    mysqlconn.Config{Host: ptr("db.internal"), Port: ptr(3307)},
			want: [2]string{"tcp", "db.internal:3307"},
		},
		{
			name: "run_on local dials through the target",
			c:    mysqlconn.Config{Host: ptr("db.internal"), RunOn: ptr(mysqlconn.RunOnLocal)},
			want: [2]string{"tcp", "db.internal:3306"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shortTempDir(t)
			target := &dialTransport{Transport: transport.NewLocal(), err: errDial}
			rec := &logRecorder{}
			c := tt.c
			c.User, c.Password = ptr("backup"), "test:pw"
			client := openDriver(t, c, target, rec,
				mysqlconn.WithSecrets(mapResolver{"test:pw": testPassword})).Client()
			for i := range 2 {
				_, err := client.Version(context.Background())
				if err == nil || !strings.HasPrefix(err.Error(), "query server version: ") {
					t.Fatalf("call %d: Client.Version() error = %v, want prefix %q", i+1,
						err, "query server version: ")
				}
				if !errors.Is(err, errDial) {
					t.Errorf("call %d: error %v does not wrap the error of Dial", i+1, err)
				}
				if strings.Contains(err.Error(), testPassword) {
					t.Errorf("call %d: the error holds the password: %v", i+1, err)
				}
				want := slices.Repeat([][2]string{tt.want}, i+1)
				if got := target.recorded(); !slices.Equal(got, want) {
					t.Errorf("call %d: Dial calls = %v, want %v", i+1, got, want)
				}
			}
			_, err := client.Databases(context.Background())
			if err == nil || !strings.HasPrefix(err.Error(), "query server version: ") {
				t.Errorf("Client.Databases() error = %v, want prefix %q", err,
					"query server version: ")
			}
			if got := len(rec.records(t, "mysql server")); got != 0 {
				t.Errorf("mysql server records = %d, want 0", got)
			}
		})
	}
}

func TestDriverClient_password(t *testing.T) {
	tests := []struct {
		name    string
		opts    []mysqlconn.Option
		wantErr string
	}{
		{
			name:    "no resolver",
			wantErr: "query server version: secret resolver is required for password",
		},
		{
			name:    "resolver fails",
			opts:    []mysqlconn.Option{mysqlconn.WithSecrets(mapResolver{})},
			wantErr: "query server version: resolve password: unknown reference",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := &dialTransport{Transport: transport.NewLocal(), err: errDial}
			p := openDriver(t, mysqlconn.Config{Password: "test:pw"}, target, &logRecorder{},
				tt.opts...)
			_, err := p.Client().Version(context.Background())
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("Client.Version() error = %v, want %q", err, tt.wantErr)
			}
			if got := target.recorded(); len(got) != 0 {
				t.Errorf("Dial calls = %v, want none", got)
			}
		})
	}
}

func TestDriverClient_log(t *testing.T) {
	server := greetServer(t, shortTempDir(t), "hello")
	target := &dialTransport{Transport: transport.NewLocal(), server: server}
	rec := &logRecorder{}
	p := openDriver(t, mysqlconn.Config{}, target, rec)
	_, err := p.Client().Version(context.Background())
	if err == nil || !strings.HasPrefix(err.Error(), "query server version: ") {
		t.Fatalf("Client.Version() error = %v, want prefix %q", err,
			"query server version: ")
	}
	lines := outputLines(t, rec, "driver", "stderr", "INFO")
	if !slices.ContainsFunc(lines, func(line string) bool {
		return strings.Contains(line, "unexpected sequence nr")
	}) {
		t.Errorf("mysql output lines of the driver = %q, want the broken sequence", lines)
	}
}

func TestDriverClient_cancel(t *testing.T) {
	server, accepted := silentServer(t, shortTempDir(t))
	target := noDeadlineTransport{&dialTransport{Transport: transport.NewLocal(),
		server: server}}
	rec := &logRecorder{}
	p := openDriver(t, mysqlconn.Config{}, target, rec)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := p.Client().Version(ctx)
		done <- err
	}()
	var conn net.Conn
	select {
	case conn = <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not accept the connection of Client.Version() in 5 s")
	}
	// The driver waits for the greeting of the server, which never comes.
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Client.Version() error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Client.Version() did not return 5 s after the cancellation of ctx")
	}
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("read of the server after the cancellation: error = %v, want io.EOF "+
			"of the connection that the client closed", err)
	}
	if got := len(rec.records(t, "mysql server")); got != 0 {
		t.Errorf("mysql server records = %d, want 0", got)
	}
}
