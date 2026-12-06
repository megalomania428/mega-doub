package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// tunnelLog collects the JSON records of a tunnel logger.
type tunnelLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *tunnelLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *tunnelLog) logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// records returns the records with the message msg.
func (l *tunnelLog) records(t *testing.T, msg string) []map[string]any {
	t.Helper()
	l.mu.Lock()
	data := l.buf.String()
	l.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(data, "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("parse record %q: %v", line, err)
		}
		if rec["msg"] == msg {
			out = append(out, rec)
		}
	}
	return out
}

// tunnelPathTail is the longest part of a socket path in the tests after the short
// directory: the directory of the tunnel and the socket name.
const tunnelPathTail = len("/mega-doub-tunnel-1234567890/" + DefaultSocketName)

// tunnelResolve returns the absolute path of dir without symbolic links.
func tunnelResolve(t *testing.T, dir string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(dir)
	if err == nil {
		dir, err = filepath.Abs(dir)
	}
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// tunnelShortDir returns a short absolute directory without symbolic links, removed
// after the test: t.TempDir may exceed the limit of the socket path.
func tunnelShortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "t")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	dir = tunnelResolve(t, dir)
	if err := checkSocketParent(filepath.Dir(dir)); err != nil {
		t.Fatalf("the temporary directory of the tests is not safe for sockets: %v, "+
			"set TMPDIR to a directory of the current user that others cannot write to",
			err)
	}
	if len(dir)+tunnelPathTail > maxSocketPath {
		t.Fatalf("temporary directory %q is too long for socket paths of %d bytes, "+
			"set a shorter TMPDIR", dir, maxSocketPath)
	}
	return dir
}

// tunnelEcho serves an echo on ln: each connection gets its input back, then its
// writing side is closed. The listener and the connections are closed after the test.
func tunnelEcho(t *testing.T, ln net.Listener) {
	t.Helper()
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		conns []net.Conn
	)
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer c.Close()
				_, _ = io.Copy(c, c)
				if cw, ok := c.(interface{ CloseWrite() error }); ok {
					_ = cw.CloseWrite()
				}
			}()
		}
	}()
}

// tunnelEchoTCP starts an echo on 127.0.0.1 and returns its address.
func tunnelEchoTCP(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tunnelEcho(t, ln)
	return ln.Addr().String()
}

// tunnelEchoUnix starts an echo on the unix socket path.
func tunnelEchoUnix(t *testing.T, path string) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	tunnelEcho(t, ln)
}

// tunnelData returns every byte value several times.
func tunnelData(seed byte) []byte {
	data := make([]byte, 1024)
	for i := range data {
		data[i] = byte(i) + seed
	}
	return data
}

// tunnelExchange connects to the tunnel, sends data, closes the writing side and
// returns everything read back.
func tunnelExchange(network, addr string, data []byte) ([]byte, error) {
	c, err := net.Dial(network, addr)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(waitForTestStep)); err != nil {
		return nil, err
	}
	if _, err := c.Write(data); err != nil {
		return nil, err
	}
	if err := c.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		return nil, err
	}
	return io.ReadAll(c)
}

// tunnelWaitGoroutines waits until no more than want goroutines run.
func tunnelWaitGoroutines(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(waitForTestStep)
	for {
		got := runtime.NumGoroutine()
		if got <= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutines = %d, want at most %d", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// tunnelCodeFrame matches a frame of a (*Tunnel) method or of forward.
var tunnelCodeFrame = regexp.MustCompile(
	`transport\.(?:\(\*Tunnel\)\.(\w+)|(forward))[.(]`,
)

// tunnelNoCodeRunning fails the test if goroutines of the process execute the code of
// the tunnel in every snapshot taken for tunnelCodeWait: a goroutine may still be
// leaving its frames after the call that Close waits for has returned. The frames of
// Close are skipped: the goroutine of the context cancellation may still be leaving its
// own Close after a repeated Close has returned.
func tunnelNoCodeRunning(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(tunnelCodeWait)
	for {
		stack := tunnelCodeStack()
		if stack == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("tunnel code still runs after Close returned:\n%s", stack)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// tunnelCodeWait is the longest wait of tunnelNoCodeRunning, well below slowCloseDelay.
const tunnelCodeWait = 100 * time.Millisecond

// tunnelCodeStack returns the stack of a goroutine that executes the code of the
// tunnel, empty if there is none.
func tunnelCodeStack() string {
	buf := make([]byte, 1<<16)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	for _, g := range strings.Split(string(buf), "\n\n") {
		for _, line := range strings.Split(g, "\n") {
			if strings.HasPrefix(line, "created by ") {
				continue
			}
			m := tunnelCodeFrame.FindStringSubmatch(line)
			if m != nil && m[1] != "Close" {
				return g
			}
		}
	}
	return ""
}

// slowCloseTransport wraps the connections it dials so that every Close after the
// first one lingers, which keeps the goroutines of a tunnel running for a while after
// the tunnel starts to close. With hang, its second Dial reports to entered, waits for
// the cancellation of ctx and then lingers for twice as long.
type slowCloseTransport struct {
	Transport
	hang    bool
	dials   *atomic.Int32
	entered chan struct{}
}

func (s slowCloseTransport) Dial(
	ctx context.Context, network, address string,
) (net.Conn, error) {
	if s.dials.Add(1) == 2 && s.hang {
		s.entered <- struct{}{}
		<-ctx.Done()
		time.Sleep(2 * slowCloseDelay)
		return nil, ctx.Err()
	}
	c, err := s.Transport.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &slowCloseConn{Conn: c}, nil
}

// slowCloseConn is a connection whose repeated Close takes slowCloseDelay.
type slowCloseConn struct {
	net.Conn
	calls atomic.Int32
}

const slowCloseDelay = 300 * time.Millisecond

func (c *slowCloseConn) Close() error {
	err := c.Conn.Close()
	if c.calls.Add(1) > 1 {
		time.Sleep(slowCloseDelay)
	}
	return err
}

// tunnelOpen opens a tunnel closed after the test.
func tunnelOpen(
	t *testing.T, tr Transport, network, address string, opts ...TunnelOption,
) *Tunnel {
	t.Helper()
	tun, err := OpenTunnel(context.Background(), tr, network, address, opts...)
	if err != nil {
		t.Fatalf("OpenTunnel() error = %v", err)
	}
	t.Cleanup(func() { _ = tun.Close() })
	return tun
}

// tunnelNest creates a directory with the mode 0755 in ancestor, sets the mode of
// ancestor and returns the new directory.
func tunnelNest(t *testing.T, ancestor string, mode os.FileMode) string {
	t.Helper()
	dir := filepath.Join(ancestor, "p")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ancestor, mode); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestOpenTunnel(t *testing.T) {
	type args struct {
		tr       Transport
		network  string
		address  string
		opts     []TunnelOption
		canceled bool
		// parentMode is set on the directory given to WithSocketDir when non-zero.
		parentMode os.FileMode
		// ancestorMode is set on the directory that holds the parent, whose mode is
		// 0755, when non-zero.
		ancestorMode os.FileMode
	}
	long := strings.Repeat("d", 80)
	tests := []struct {
		name    string
		args    args
		wantErr error
	}{
		{
			name: "nil transport",
			args: args{network: "tcp", address: "127.0.0.1:1"},
		},
		{
			name: "unsupported network",
			args: args{tr: NewLocal(), network: "udp", address: "127.0.0.1:1"},
		},
		{
			name: "empty address",
			args: args{tr: NewLocal(), network: "tcp"},
		},
		{
			name: "empty socket name",
			args: args{
				tr: NewLocal(), network: "tcp", address: "127.0.0.1:1",
				opts: []TunnelOption{WithSocketName("")},
			},
		},
		{
			name: "socket name with a slash",
			args: args{
				tr: NewLocal(), network: "tcp", address: "127.0.0.1:1",
				opts: []TunnelOption{WithSocketName("a/b")},
			},
		},
		{
			name: "empty socket name with the tcp listener",
			args: args{
				tr: NewLocal(), network: "tcp", address: "127.0.0.1:1",
				opts: []TunnelOption{WithTCPListener(), WithSocketName("")},
			},
		},
		{
			name: "socket name with a slash with the tcp listener",
			args: args{
				tr: NewLocal(), network: "tcp", address: "127.0.0.1:1",
				opts: []TunnelOption{WithTCPListener(), WithSocketName("a/b")},
			},
		},
		{
			name: "parent socket name",
			args: args{
				tr: NewLocal(), network: "tcp", address: "127.0.0.1:1",
				opts: []TunnelOption{WithSocketName("..")},
			},
		},
		{
			name: "long socket path",
			args: args{
				tr: NewLocal(), network: "tcp", address: "127.0.0.1:1",
				opts: []TunnelOption{WithSocketName(long)},
			},
			wantErr: errSocketPathTooLong,
		},
		{
			name: "parent writable by everybody without the sticky bit",
			args: args{
				tr: NewLocal(), network: "tcp", address: "127.0.0.1:1",
				parentMode: 0o777,
			},
			wantErr: errSocketParentWritable,
		},
		{
			name: "parent writable by the group without the sticky bit",
			args: args{
				tr: NewLocal(), network: "tcp", address: "127.0.0.1:1",
				parentMode: 0o770,
			},
			wantErr: errSocketParentWritable,
		},
		{
			name: "ancestor writable by everybody without the sticky bit",
			args: args{
				tr: NewLocal(), network: "tcp", address: "127.0.0.1:1",
				ancestorMode: 0o777,
			},
			wantErr: errSocketParentWritable,
		},
		{
			name: "canceled context",
			args: args{
				tr: NewLocal(), network: "tcp", address: "127.0.0.1:1", canceled: true,
			},
			wantErr: context.Canceled,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := tunnelShortDir(t)
			wantPath := dir
			if tt.args.ancestorMode != 0 {
				ancestor := dir
				dir = tunnelNest(t, ancestor, tt.args.ancestorMode)
				wantPath = ancestor
			}
			if tt.args.parentMode != 0 {
				if err := os.Chmod(dir, tt.args.parentMode); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.args.canceled {
				cancel()
			}
			opts := append([]TunnelOption{WithSocketDir(dir)}, tt.args.opts...)
			a := tt.args
			got, err := OpenTunnel(ctx, a.tr, a.network, a.address, opts...)
			if err == nil {
				_ = got.Close()
				t.Fatal("OpenTunnel() error = nil, want an error")
			}
			if got != nil {
				t.Errorf("OpenTunnel() = %v, want nil", got)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("OpenTunnel() error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == errSocketParentWritable &&
				!strings.Contains(err.Error(), wantPath) {
				t.Errorf("OpenTunnel() error = %v, want the path %q", err, wantPath)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("socket directory left %d entries, want none", len(entries))
			}
		})
	}
}

func TestTunnel_local(t *testing.T) {
	type args struct {
		network string
		tcp     bool
	}
	tests := []struct {
		name string
		args args
	}{
		{name: "tcp target, unix listener", args: args{network: "tcp"}},
		{name: "unix target, unix listener", args: args{network: "unix"}},
		{name: "tcp target, tcp listener", args: args{network: "tcp", tcp: true}},
		{name: "unix target, tcp listener", args: args{network: "unix", tcp: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			address := filepath.Join(tunnelShortDir(t), "echo.sock")
			if tt.args.network == "tcp" {
				address = tunnelEchoTCP(t)
			} else {
				tunnelEchoUnix(t, address)
			}
			opts := []TunnelOption{WithSocketDir(tunnelShortDir(t))}
			if tt.args.tcp {
				opts = append(opts, WithTCPListener())
			}
			tun := tunnelOpen(t, NewLocal(), tt.args.network, address, opts...)
			if tt.args.tcp {
				host, port, err := net.SplitHostPort(tun.Addr())
				if err != nil || host != "127.0.0.1" || port == "0" {
					t.Errorf("Addr() = %q, want 127.0.0.1 with a free port", tun.Addr())
				}
				if tun.Network() != "tcp" || tun.Dir() != "" {
					t.Errorf("Network(), Dir() = %q, %q, want tcp and empty",
						tun.Network(), tun.Dir())
				}
			} else if tun.Network() != "unix" {
				t.Errorf("Network() = %q, want unix", tun.Network())
			}
			data := tunnelData(7)
			got, err := tunnelExchange(tun.Network(), tun.Addr(), data)
			if err != nil {
				t.Fatalf("exchange error = %v", err)
			}
			if !bytes.Equal(got, data) {
				t.Errorf("echo = %d bytes, want the %d bytes sent", len(got), len(data))
			}
		})
	}
}

func TestTunnel_ssh(t *testing.T) {
	tests := []struct {
		name string
	}{
		{name: "tcp target over direct-tcpip"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t)
			s, _ := newTestSSH(t, srv.target(t))
			address := tunnelEchoTCP(t)
			tun := tunnelOpen(t, s, "tcp", address, WithSocketDir(tunnelShortDir(t)))
			data := tunnelData(11)
			got, err := tunnelExchange(tun.Network(), tun.Addr(), data)
			if err != nil {
				t.Fatalf("exchange error = %v", err)
			}
			if !bytes.Equal(got, data) {
				t.Errorf("echo = %d bytes, want the %d bytes sent", len(got), len(data))
			}
		})
	}
}

func TestTunnel_Dir(t *testing.T) {
	type args struct {
		opts []TunnelOption
		temp bool
		// parentMode is set on the parent directory when non-zero.
		parentMode os.FileMode
		// link passes the parent to WithSocketDir through a symbolic link.
		link bool
		// ancestorMode is set on the directory that holds the parent, whose mode is
		// 0755, when non-zero.
		ancestorMode os.FileMode
	}
	tests := []struct {
		name     string
		args     args
		wantName string
	}{
		{name: "default name", wantName: DefaultSocketName},
		{
			name:     "name from the option",
			args:     args{opts: []TunnelOption{WithSocketName("custom.sock")}},
			wantName: "custom.sock",
		},
		{
			name:     "system temporary directory",
			args:     args{temp: true},
			wantName: DefaultSocketName,
		},
		{
			name:     "parent writable by everybody with the sticky bit",
			args:     args{parentMode: 0o777 | os.ModeSticky},
			wantName: DefaultSocketName,
		},
		{
			name:     "ancestor writable by everybody with the sticky bit",
			args:     args{ancestorMode: 0o777 | os.ModeSticky},
			wantName: DefaultSocketName,
		},
		{
			name:     "parent behind a symbolic link",
			args:     args{link: true},
			wantName: DefaultSocketName,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := tt.args.opts
			var parent string
			if tt.args.temp {
				parent = tunnelResolve(t, os.TempDir())
			} else {
				parent = tunnelShortDir(t)
				if tt.args.ancestorMode != 0 {
					parent = tunnelNest(t, parent, tt.args.ancestorMode)
				}
				if tt.args.parentMode != 0 {
					if err := os.Chmod(parent, tt.args.parentMode); err != nil {
						t.Fatal(err)
					}
				}
				socketDir := parent
				if tt.args.link {
					socketDir = filepath.Join(tunnelShortDir(t), "link")
					if err := os.Symlink(parent, socketDir); err != nil {
						t.Fatal(err)
					}
				}
				opts = append([]TunnelOption{WithSocketDir(socketDir)}, opts...)
			}
			tun, err := OpenTunnel(context.Background(), NewLocal(), "tcp",
				tunnelEchoTCP(t), opts...)
			if err != nil {
				if tt.args.temp && errors.Is(err, errSocketParentWritable) {
					t.Skipf("the system temporary directory is not safe: %v", err)
				}
				t.Fatalf("OpenTunnel() error = %v", err)
			}
			t.Cleanup(func() { _ = tun.Close() })
			dir := tun.Dir()
			if filepath.Dir(dir) != parent {
				t.Errorf("Dir() = %q, want a directory in %q", dir, parent)
			}
			if !strings.HasPrefix(filepath.Base(dir), "mega-doub-tunnel-") {
				t.Errorf("Dir() = %q, want the prefix mega-doub-tunnel-", dir)
			}
			info, err := os.Stat(dir)
			if err != nil {
				t.Fatal(err)
			}
			if perm := info.Mode().Perm(); perm != 0o700 {
				t.Errorf("mode of Dir() = %o, want 700", perm)
			}
			if want := filepath.Join(dir, tt.wantName); tun.Addr() != want {
				t.Errorf("Addr() = %q, want %q", tun.Addr(), want)
			}
			info, err = os.Stat(tun.Addr())
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode()&os.ModeSocket == 0 {
				t.Errorf("Addr() = %q is not a socket", tun.Addr())
			}
			if err := tun.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}
			if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("Dir() after Close: stat error = %v, want not exist", err)
			}
		})
	}
}

func TestTunnel_concurrent(t *testing.T) {
	tests := []struct {
		name  string
		conns int
	}{
		{name: "eight connections at once", conns: 8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tun := tunnelOpen(t, NewLocal(), "tcp", tunnelEchoTCP(t),
				WithSocketDir(tunnelShortDir(t)))
			clients := make([]net.Conn, tt.conns)
			for i := range clients {
				c, err := net.Dial(tun.Network(), tun.Addr())
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				if err := c.SetDeadline(time.Now().Add(waitForTestStep)); err != nil {
					t.Fatal(err)
				}
				if _, err := c.Write(tunnelData(byte(i))); err != nil {
					t.Fatal(err)
				}
				clients[i] = c
			}
			for i, c := range clients {
				want := tunnelData(byte(i))
				got := make([]byte, len(want))
				if _, err := io.ReadFull(c, got); err != nil {
					t.Fatalf("connection %d: read error = %v", i, err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("connection %d: echo differs from the data sent", i)
				}
			}
			for i, c := range clients {
				if err := c.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
					t.Fatal(err)
				}
				if rest, err := io.ReadAll(c); err != nil || len(rest) != 0 {
					t.Errorf("connection %d: read after the echo = %d bytes, %v, want EOF",
						i, len(rest), err)
				}
			}
		})
	}
}

func TestTunnel_dialFailure(t *testing.T) {
	tests := []struct {
		name string
	}{
		{name: "missing unix target, then the target appears"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			address := filepath.Join(tunnelShortDir(t), "echo.sock")
			var logs tunnelLog
			tun := tunnelOpen(t, NewLocal(), "unix", address,
				WithSocketDir(tunnelShortDir(t)), WithTunnelLogger(logs.logger()))
			c, err := net.Dial(tun.Network(), tun.Addr())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if err := c.SetDeadline(time.Now().Add(waitForTestStep)); err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(c)
			if err != nil || len(got) != 0 {
				t.Fatalf("read without the target = %q, %v, want EOF", got, err)
			}
			records := logs.records(t, "tunnel connection failed")
			if len(records) != 1 {
				t.Fatalf("records tunnel connection failed = %d, want 1", len(records))
			}
			rec := records[0]
			if rec["level"] != "WARN" || rec["network"] != "unix" ||
				rec["address"] != address {
				t.Errorf("record = %v, want WARN, network unix, address %q", rec, address)
			}
			if text, _ := rec["error"].(string); text == "" {
				t.Errorf("record = %v, want a non-empty error", rec)
			}
			tunnelEchoUnix(t, address)
			data := tunnelData(3)
			got, err = tunnelExchange(tun.Network(), tun.Addr(), data)
			if err != nil {
				t.Fatalf("exchange after the target appeared error = %v", err)
			}
			if !bytes.Equal(got, data) {
				t.Errorf("echo = %d bytes, want the %d bytes sent", len(got), len(data))
			}
			if n := len(logs.records(t, "tunnel connection failed")); n != 1 {
				t.Errorf("records tunnel connection failed = %d, want 1", n)
			}
		})
	}
}

func TestTunnel_Close(t *testing.T) {
	tests := []struct {
		name   string
		cancel bool
		hang   bool
	}{
		{name: "close during the transfer"},
		{name: "cancel during the transfer", cancel: true},
		{name: "close during a dial", hang: true},
		{name: "cancel during a dial", cancel: true, hang: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			address := tunnelEchoTCP(t)
			parent := tunnelShortDir(t)
			before := runtime.NumGoroutine()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tr := slowCloseTransport{
				Transport: NewLocal(),
				hang:      tt.hang,
				dials:     new(atomic.Int32),
				entered:   make(chan struct{}, 1),
			}
			tun, err := OpenTunnel(ctx, tr, "tcp", address, WithSocketDir(parent))
			if err != nil {
				t.Fatalf("OpenTunnel() error = %v", err)
			}
			c, err := net.Dial(tun.Network(), tun.Addr())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if err := c.SetDeadline(time.Now().Add(waitForTestStep)); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Write([]byte("ping")); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 4)
			if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ping" {
				t.Fatalf("echo = %q, %v, want ping", buf, err)
			}
			if tt.hang {
				c2, err := net.Dial(tun.Network(), tun.Addr())
				if err != nil {
					t.Fatal(err)
				}
				defer c2.Close()
				select {
				case <-tr.entered:
				case <-time.After(waitForTestStep):
					t.Fatal("the second connection did not reach Dial")
				}
			}
			if tt.cancel {
				cancel()
				tunnelWaitClosed(t, tun)
			} else if err := tun.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}
			if !tt.cancel {
				tunnelNoCodeRunning(t)
			}
			_, err = c.Read(buf)
			if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("read after the end of the tunnel error = %v, want closed", err)
			}
			if err := tun.Close(); err != nil {
				t.Errorf("repeated Close() error = %v", err)
			}
			tunnelNoCodeRunning(t)
			if _, err := os.Stat(tun.Dir()); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("Dir() after Close: stat error = %v, want not exist", err)
			}
			if c3, err := net.Dial(tun.Network(), tun.Addr()); err == nil {
				_ = c3.Close()
				t.Error("dial after Close succeeded, want an error")
			}
			_ = c.Close()
			tunnelWaitGoroutines(t, before)
		})
	}
}

// tunnelClosedErr waits until the directory of the tunnel is removed and no connection
// to its address succeeds, as the cancellation of the context alone must achieve. It
// returns an error if that does not happen within waitForTestStep.
func tunnelClosedErr(tun *Tunnel) error {
	deadline := time.Now().Add(waitForTestStep)
	for {
		_, err := os.Stat(tun.Dir())
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("Dir() after the cancellation: stat error = %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	c, err := net.Dial(tun.Network(), tun.Addr())
	if err == nil {
		_ = c.Close()
		return errors.New("dial after the cancellation succeeded")
	}
	return nil
}

// tunnelWaitClosed fails the test unless tunnelClosedErr succeeds.
func tunnelWaitClosed(t *testing.T, tun *Tunnel) {
	t.Helper()
	if err := tunnelClosedErr(tun); err != nil {
		t.Fatal(err)
	}
}

// stuckTransport wraps the connections it dials so that, after stall is closed, Read,
// Write, Close and CloseWrite wait for release, as an ssh channel does while its peer
// does not answer.
type stuckTransport struct {
	Transport
	stall   chan struct{}
	release chan struct{}
}

func (s stuckTransport) Dial(
	ctx context.Context, network, address string,
) (net.Conn, error) {
	c, err := s.Transport.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &stuckConn{Conn: c, tr: s}, nil
}

type stuckConn struct {
	net.Conn
	tr stuckTransport
}

func (c *stuckConn) wait() {
	select {
	case <-c.tr.stall:
		<-c.tr.release
	default:
	}
}

func (c *stuckConn) Read(p []byte) (int, error) {
	c.wait()
	return c.Conn.Read(p)
}

func (c *stuckConn) Write(p []byte) (int, error) {
	c.wait()
	return c.Conn.Write(p)
}

func (c *stuckConn) Close() error {
	c.wait()
	return c.Conn.Close()
}

func (c *stuckConn) CloseWrite() error {
	c.wait()
	return c.Conn.(interface{ CloseWrite() error }).CloseWrite()
}

func TestTunnel_closeStuck(t *testing.T) {
	const slack = time.Second
	tests := []struct {
		name   string
		cancel bool
	}{
		{name: "close"},
		{name: "cancel", cancel: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			address := tunnelEchoTCP(t)
			parent := tunnelShortDir(t)
			before := runtime.NumGoroutine()
			tr := stuckTransport{
				Transport: NewLocal(),
				stall:     make(chan struct{}),
				release:   make(chan struct{}),
			}
			var once sync.Once
			free := func() { once.Do(func() { close(tr.release) }) }
			defer free()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tun, err := OpenTunnel(ctx, tr, "tcp", address, WithSocketDir(parent))
			if err != nil {
				t.Fatalf("OpenTunnel() error = %v", err)
			}
			c, err := net.Dial(tun.Network(), tun.Addr())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if err := c.SetDeadline(time.Now().Add(waitForTestStep)); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Write([]byte("ping")); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 4)
			if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ping" {
				t.Fatalf("echo = %q, %v, want ping", buf, err)
			}
			close(tr.stall)
			if _, err := c.Write(tunnelData(5)); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			closed := make(chan error, 1)
			if tt.cancel {
				cancel()
				go func() { closed <- tunnelClosedErr(tun) }()
			} else {
				go func() { closed <- tun.Close() }()
			}
			select {
			case err := <-closed:
				if err != nil {
					t.Errorf("Close() error = %v", err)
				}
			case <-time.After(waitForTestStep):
				free()
				t.Fatal("the tunnel did not close while its connection is stuck")
			}
			if elapsed := time.Since(start); elapsed > closeWaitLimit+slack {
				t.Errorf("closing took %v, want at most %v", elapsed, closeWaitLimit+slack)
			}
			if _, err := os.Stat(tun.Dir()); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("Dir() after Close: stat error = %v, want not exist", err)
			}
			free()
			if err := tun.Close(); err != nil {
				t.Errorf("repeated Close() error = %v", err)
			}
			_ = c.Close()
			tunnelNoCodeRunning(t)
			tunnelWaitGoroutines(t, before)
		})
	}
}

// sliceTransport returns connections that are values with a slice: their dynamic type
// is not comparable and cannot be a map key.
type sliceTransport struct {
	Transport
}

func (s sliceTransport) Dial(
	ctx context.Context, network, address string,
) (net.Conn, error) {
	c, err := s.Transport.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return sliceConn{Conn: c, pad: make([]byte, 1)}, nil
}

type sliceConn struct {
	net.Conn
	pad []byte
}

func (c sliceConn) CloseWrite() error {
	return c.Conn.(interface{ CloseWrite() error }).CloseWrite()
}

func TestTunnel_incomparableConn(t *testing.T) {
	tests := []struct {
		name string
	}{
		{name: "connection of a type that is not comparable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tun := tunnelOpen(t, sliceTransport{NewLocal()}, "tcp", tunnelEchoTCP(t),
				WithSocketDir(tunnelShortDir(t)))
			data := tunnelData(9)
			got, err := tunnelExchange(tun.Network(), tun.Addr(), data)
			if err != nil {
				t.Fatalf("exchange error = %v", err)
			}
			if !bytes.Equal(got, data) {
				t.Errorf("echo = %d bytes, want the %d bytes sent", len(got), len(data))
			}
		})
	}
}

func TestTunnel_umask(t *testing.T) {
	tests := []struct {
		name  string
		umask int
	}{
		{name: "umask 0177 removes the search bit", umask: 0o177},
		{name: "umask 0777 removes every bit", umask: 0o777},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parent := tunnelShortDir(t)
			address := tunnelEchoTCP(t)
			old := syscall.Umask(tt.umask)
			t.Cleanup(func() { syscall.Umask(old) })
			tun, err := OpenTunnel(context.Background(), NewLocal(), "tcp", address,
				WithSocketDir(parent))
			if err != nil {
				t.Fatalf("OpenTunnel() error = %v", err)
			}
			t.Cleanup(func() { _ = tun.Close() })
			info, err := os.Stat(tun.Dir())
			if err != nil {
				t.Fatal(err)
			}
			if perm := info.Mode().Perm(); perm != 0o700 {
				t.Errorf("mode of Dir() = %o, want 700", perm)
			}
			info, err = os.Stat(tun.Addr())
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode()&os.ModeSocket == 0 {
				t.Errorf("Addr() = %q is not a socket", tun.Addr())
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Errorf("mode of Addr() = %o, want 600", perm)
			}
			data := []byte("through the socket")
			got, err := tunnelExchange("unix", tun.Addr(), data)
			if err != nil {
				t.Fatalf("exchange error = %v", err)
			}
			if !bytes.Equal(got, data) {
				t.Errorf("echo = %q, want %q", got, data)
			}
		})
	}
}

func TestCheckSocketParentAs(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directories of root are allowed for every user")
	}
	dir := tunnelShortDir(t)
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("owner of the directory is unknown")
	}
	tests := []struct {
		name    string
		uid     uint32
		wantErr bool
	}{
		{name: "owner of the directory", uid: st.Uid},
		{name: "another user", uid: st.Uid + 1, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkSocketParentAs(dir, tt.uid)
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("checkSocketParentAs() error = %v", err)
				}
				return
			}
			if !errors.Is(err, errSocketParentWritable) {
				t.Fatalf("checkSocketParentAs() error = %v, want %v",
					err, errSocketParentWritable)
			}
			for _, want := range []string{dir, "owned by"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

// tunnelLateCancel is canceled while the tunnel opens: Done is closed, but Err
// reports the cancellation from its second call.
type tunnelLateCancel struct {
	context.Context
	done  chan struct{}
	calls atomic.Int32
}

func (c *tunnelLateCancel) Done() <-chan struct{} { return c.done }

func (c *tunnelLateCancel) Err() error {
	if c.calls.Add(1) > 1 {
		return context.Canceled
	}
	return nil
}

func TestOpenTunnel_canceledWhileOpening(t *testing.T) {
	parent := tunnelShortDir(t)
	ctx := &tunnelLateCancel{Context: context.Background(), done: make(chan struct{})}
	close(ctx.done)
	tun, err := OpenTunnel(ctx, NewLocal(), "tcp", tunnelEchoTCP(t),
		WithSocketDir(parent))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("OpenTunnel() error = %v, want %v", err, context.Canceled)
	}
	if tun != nil {
		_ = tun.Close()
		t.Errorf("OpenTunnel() = %v, want nil", tun)
	}
	left, err := filepath.Glob(filepath.Join(parent, "mega-doub-tunnel-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("directories left in the parent: %q", left)
	}
}

func TestOpenTunnel_relativeSocketDir(t *testing.T) {
	parent := tunnelShortDir(t)
	elsewhere := tunnelShortDir(t)
	t.Chdir(parent)
	tun := tunnelOpen(t, NewLocal(), "tcp", tunnelEchoTCP(t), WithSocketDir("."))
	if !filepath.IsAbs(tun.Dir()) {
		t.Errorf("Dir() = %q, want an absolute path", tun.Dir())
	}
	if !filepath.IsAbs(tun.Addr()) {
		t.Errorf("Addr() = %q, want an absolute path", tun.Addr())
	}
	t.Chdir(elsewhere)
	data := []byte("after the change of the working directory")
	got, err := tunnelExchange(tun.Network(), tun.Addr(), data)
	if err != nil {
		t.Fatalf("exchange error = %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("echo = %q, want %q", got, data)
	}
}

// tunnelAccept is one result of tunnelListener.Accept.
type tunnelAccept struct {
	conn net.Conn
	err  error
}

// tunnelListener returns the prepared results, then net.ErrClosed.
type tunnelListener struct {
	results chan tunnelAccept
}

func (l *tunnelListener) Accept() (net.Conn, error) {
	r, ok := <-l.results
	if !ok {
		return nil, net.ErrClosed
	}
	return r.conn, r.err
}

func (l *tunnelListener) Close() error { return nil }

func (l *tunnelListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestTunnel_accept(t *testing.T) {
	failure := errors.New("accept failure")
	tests := []struct {
		name        string
		results     func() []tunnelAccept
		wantRecords int
		// wantMin is the sum of the pauses after the failures that no connection resets.
		wantMin time.Duration
	}{
		{
			name: "one record for a series",
			results: func() []tunnelAccept {
				return []tunnelAccept{{err: failure}, {err: failure}, {err: failure}}
			},
			wantRecords: 1,
			wantMin:     (5 + 10 + 20) * time.Millisecond,
		},
		{
			name: "new series after a connection",
			results: func() []tunnelAccept {
				c, peer := net.Pipe()
				t.Cleanup(func() { _ = peer.Close() })
				return []tunnelAccept{{err: failure}, {conn: c}, {err: failure}}
			},
			wantRecords: 2,
			wantMin:     (5 + 5) * time.Millisecond,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results := tt.results()
			l := &tunnelListener{results: make(chan tunnelAccept, len(results))}
			for _, r := range results {
				l.results <- r
			}
			close(l.results)
			var logs tunnelLog
			tun := &Tunnel{
				tr:       NewLocal(),
				network:  "unix",
				address:  filepath.Join(tunnelShortDir(t), "missing.sock"),
				logger:   logs.logger(),
				listener: l,
				conns:    make(map[*tunnelConn]struct{}),
			}
			tun.life, tun.cancel = context.WithCancel(context.Background())
			defer tun.cancel()
			tun.wg.Add(1)
			start := time.Now()
			tun.accept()
			elapsed := time.Since(start)
			tun.wg.Wait()
			if elapsed < tt.wantMin {
				t.Errorf("accept took %v, want at least %v of pauses", elapsed, tt.wantMin)
			}
			records := logs.records(t, "tunnel accept failed")
			if len(records) != tt.wantRecords {
				t.Fatalf("records tunnel accept failed = %d, want %d",
					len(records), tt.wantRecords)
			}
			for _, rec := range records {
				if rec["level"] != "WARN" || rec["error"] != failure.Error() {
					t.Errorf("record = %v, want WARN with error %q", rec, failure)
				}
			}
		})
	}
}
