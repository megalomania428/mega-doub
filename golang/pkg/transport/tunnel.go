// Package transport is documented in transport.go.
package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/megalomania428/mega-doub/internal/project"
)

// DefaultSocketName is the file name of the tunnel socket without WithSocketName.
const DefaultSocketName = "tunnel.sock"

// maxSocketPath is the longest socket path that every supported system accepts:
// darwin and freebsd keep 104 bytes for it with the terminating NUL.
const maxSocketPath = 103

// acceptDelayStart and acceptDelayLimit bound the pause after a failed accept: it starts
// at the first value and doubles up to the limit while the failures go on.
const (
	acceptDelayStart = 5 * time.Millisecond
	acceptDelayLimit = time.Second
)

// closeWaitLimit bounds how long Close waits for the copies of data and for the closing
// of the connections.
const closeWaitLimit = time.Second

// errSocketPathTooLong reports a socket path longer than maxSocketPath.
var errSocketPathTooLong = errors.New("tunnel socket path is too long")

// errSocketParentWritable reports a directory on the path to the socket directory that
// another user can change: the owner is neither root nor the current user, or the group
// or others may write to it without the sticky bit. The socket directory could be
// replaced then.
var errSocketParentWritable = errors.New(
	"tunnel socket directory could be replaced by another user",
)

// TunnelOption configures OpenTunnel.
type TunnelOption func(*tunnelOptions)

type tunnelOptions struct {
	logger     *slog.Logger
	socketName string
	socketDir  string
	tcp        bool
}

// WithTunnelLogger sets the logger of the tunnel; nil or no option discards the
// records.
func WithTunnelLogger(l *slog.Logger) TunnelOption {
	return func(o *tunnelOptions) {
		o.logger = l
	}
}

// WithSocketName sets the file name of the socket, DefaultSocketName by default.
func WithSocketName(name string) TunnelOption {
	return func(o *tunnelOptions) {
		o.socketName = name
	}
}

// WithSocketDir sets the directory in which the directory of the socket is created,
// the system temporary directory by default.
func WithSocketDir(dir string) TunnelOption {
	return func(o *tunnelOptions) {
		o.socketDir = dir
	}
}

// WithTCPListener makes the tunnel listen on a free port of 127.0.0.1 instead of a
// unix socket. The socket name and directory are then ignored.
func WithTCPListener() TunnelOption {
	return func(o *tunnelOptions) {
		o.tcp = true
	}
}

// Tunnel passes each connection accepted by its local listener to a connection that
// the transport dials on the side of the target.
type Tunnel struct {
	tr       Transport
	network  string
	address  string
	logger   *slog.Logger
	listener net.Listener
	dir      string

	// life bounds the dials; Close cancels it.
	life   context.Context
	cancel context.CancelFunc
	// wg counts accept and serve; copies counts the copies of data and the closing of
	// the connections, which Close waits for no longer than closeWaitLimit.
	wg     sync.WaitGroup
	copies sync.WaitGroup

	mu     sync.Mutex
	conns  map[*tunnelConn]struct{}
	closed bool
	stop   func() bool

	once sync.Once
	err  error
}

// tunnelConn holds a connection of the tunnel; the pointer is the key of the map, as
// the dynamic type of a net.Conn may be not comparable.
type tunnelConn struct {
	conn net.Conn
}

// OpenTunnel starts a local listener whose every connection is passed to
// tr.Dial(network, address). The network is tcp with host:port or unix with the path
// of a socket. By default the listener is a unix socket with the mode 0600 in a new
// directory with the mode 0700. The directory that holds it and every directory above
// must be owned by root or the current user and not writable by the group and others
// without the sticky bit, otherwise opening fails. The cancellation of ctx closes
// the tunnel as Close does. The tunnel never closes tr, so a connection that the
// transport cannot interrupt outlives Close and ends when the peer answers or the
// transport is closed.
func OpenTunnel(
	ctx context.Context, tr Transport, network, address string, opts ...TunnelOption,
) (*Tunnel, error) {
	o := tunnelOptions{socketName: DefaultSocketName}
	for _, opt := range opts {
		opt(&o)
	}
	if o.logger == nil {
		o.logger = slog.New(slog.DiscardHandler)
	}
	if err := checkTunnel(tr, network, address, o); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("open tunnel: %w", err)
	}
	listener, dir, err := listenTunnel(o)
	if err != nil {
		return nil, err
	}
	t := &Tunnel{
		tr:       tr,
		network:  network,
		address:  address,
		logger:   o.logger,
		listener: listener,
		dir:      dir,
		conns:    make(map[*tunnelConn]struct{}),
	}
	t.life, t.cancel = context.WithCancel(context.Background())
	t.wg.Add(1)
	go t.accept()
	stop := context.AfterFunc(ctx, func() { _ = t.Close() })
	t.mu.Lock()
	t.stop = stop
	t.mu.Unlock()
	// ctx may be canceled while the listener starts: the tunnel is then already closing.
	if err := ctx.Err(); err != nil {
		_ = t.Close()
		return nil, fmt.Errorf("open tunnel: %w", err)
	}
	return t, nil
}

// checkTunnel checks the arguments of OpenTunnel.
func checkTunnel(tr Transport, network, address string, o tunnelOptions) error {
	if tr == nil {
		return errors.New("tunnel transport is required")
	}
	if network != "tcp" && network != "unix" {
		return fmt.Errorf("tunnel network %q is not supported", network)
	}
	if address == "" {
		return errors.New("tunnel address is required")
	}
	name := o.socketName
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return fmt.Errorf("tunnel socket name %q is invalid", name)
	}
	return nil
}

// listenTunnel starts the listener of the tunnel and returns it with the directory of
// the socket, empty for tcp.
func listenTunnel(o tunnelOptions) (net.Listener, string, error) {
	if o.tcp {
		listener, err := net.Listen("tcp", "127.0.0.1:0") // DevSkim: ignore DS162092
		if err != nil {
			return nil, "", fmt.Errorf("listen tunnel: %w", err)
		}
		return listener, "", nil
	}
	parent := o.socketDir
	if parent == "" {
		parent = os.TempDir()
	}
	parent, err := filepath.EvalSymlinks(parent)
	if err == nil {
		parent, err = filepath.Abs(parent)
	}
	if err != nil {
		return nil, "", fmt.Errorf("resolve tunnel directory: %w", err)
	}
	if err := checkSocketParent(parent); err != nil {
		return nil, "", err
	}
	dir, err := os.MkdirTemp(parent, project.Name+"-tunnel-")
	if err != nil {
		return nil, "", fmt.Errorf("create tunnel directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, "", fmt.Errorf("set mode of tunnel directory: %w", err)
	}
	path := filepath.Join(dir, o.socketName)
	if len(path) > maxSocketPath {
		_ = os.RemoveAll(dir)
		return nil, "", fmt.Errorf("%w: %s has %d bytes, at most %d",
			errSocketPathTooLong, path, len(path), maxSocketPath)
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, "", fmt.Errorf("listen tunnel: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		_ = os.RemoveAll(dir)
		return nil, "", fmt.Errorf("set mode of tunnel socket: %w", err)
	}
	return listener, dir, nil
}

// checkSocketParent checks parent and every directory above it up to the root like
// StrictModes of OpenSSH: the owner is root or the current user, and the group and
// others cannot write to it unless the sticky bit is set. Access control lists are not
// checked. The path must be resolved already.
func checkSocketParent(parent string) error {
	return checkSocketParentAs(parent, uint32(os.Geteuid()))
}

// checkSocketParentAs is checkSocketParent for the user uid instead of the current one.
func checkSocketParentAs(parent string, uid uint32) error {
	for dir := parent; ; {
		info, err := os.Stat(dir)
		if err != nil {
			return fmt.Errorf("check tunnel directory: %w", err)
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("check tunnel directory: owner of %s is unknown", dir)
		}
		if st.Uid != 0 && st.Uid != uid {
			return fmt.Errorf("%w: %s is owned by user %d",
				errSocketParentWritable, dir, st.Uid)
		}
		if info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return fmt.Errorf("%w: %s has mode %o without the sticky bit",
				errSocketParentWritable, dir, info.Mode().Perm())
		}
		up := filepath.Dir(dir)
		if up == dir {
			return nil
		}
		dir = up
	}
}

// Network returns the network of the listener: unix or tcp.
func (t *Tunnel) Network() string {
	if t.dir == "" {
		return "tcp"
	}
	return "unix"
}

// Addr returns the path of the socket or host:port of the listener.
func (t *Tunnel) Addr() string {
	return t.listener.Addr().String()
}

// Dir returns the directory of the socket, empty for the tcp listener.
func (t *Tunnel) Dir() string {
	return t.dir
}

// Close closes the listener and the open connections, waits for the goroutines of
// the tunnel and removes the directory of the socket. The wait for the copies of data
// and for the closing of the connections takes at most a second: a connection that the
// transport cannot interrupt, such as an ssh channel whose peer does not answer, is
// left to end when the peer answers or the transport is closed. It returns the errors
// of closing the listener and removing the directory; a repeated call returns the same
// result.
func (t *Tunnel) Close() error {
	t.once.Do(func() {
		t.mu.Lock()
		stop := t.stop
		t.mu.Unlock()
		if stop != nil {
			stop()
		}
		t.cancel()
		err := t.listener.Close()
		if errors.Is(err, net.ErrClosed) {
			err = nil
		}
		if err != nil {
			err = fmt.Errorf("close tunnel listener: %w", err)
		}
		t.closeConns()
		t.wg.Wait()
		t.waitCopies()
		if t.dir != "" {
			if rmErr := os.RemoveAll(t.dir); rmErr != nil {
				err = errors.Join(err, fmt.Errorf("remove tunnel directory: %w", rmErr))
			}
		}
		t.err = err
	})
	return t.err
}

// accept serves the listener until it is closed. After a failed accept it pauses and
// logs only the first failure of a series.
func (t *Tunnel) accept() {
	defer t.wg.Done()
	var delay time.Duration
	for {
		c, err := t.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || t.life.Err() != nil {
				return
			}
			if delay == 0 {
				t.logger.Warn("tunnel accept failed", slog.Any("error", err))
				delay = acceptDelayStart
			} else {
				delay = min(2*delay, acceptDelayLimit)
			}
			timer := time.NewTimer(delay)
			select {
			case <-t.life.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}
		delay = 0
		tc := &tunnelConn{conn: c}
		if !t.track(tc) {
			_ = c.Close()
			return
		}
		t.wg.Add(1)
		go t.serve(tc)
	}
}

// serve dials the target for the accepted connection c and copies the data both ways.
// Once the tunnel closes it leaves the copies and the connections to Close.
func (t *Tunnel) serve(c *tunnelConn) {
	defer t.wg.Done()
	remote, err := t.tr.Dial(t.life, t.network, t.address)
	if err != nil {
		if t.life.Err() != nil {
			return
		}
		t.logger.Warn("tunnel connection failed",
			slog.String("network", t.network),
			slog.String("address", t.address),
			slog.Any("error", err))
		t.release(c)
		return
	}
	rc := &tunnelConn{conn: remote}
	if !t.track(rc) {
		t.release(rc)
		return
	}
	done := make(chan struct{}, 2)
	t.copies.Add(2)
	go t.pump(rc.conn, c.conn, done)
	go t.pump(c.conn, rc.conn, done)
	for range 2 {
		select {
		case <-done:
		case <-t.life.Done():
			return
		}
	}
	t.release(c, rc)
}

// pump runs forward and reports its end to done, which has room for it.
func (t *Tunnel) pump(dst, src net.Conn, done chan<- struct{}) {
	defer t.copies.Done()
	forward(dst, src)
	done <- struct{}{}
}

// forward copies src to dst. At the end of src it closes the writing side of dst where
// the type of dst allows; a failed copy or close of the writing side closes both
// connections.
func forward(dst, src net.Conn) {
	_, err := io.Copy(dst, src)
	if err == nil {
		cw, ok := dst.(interface{ CloseWrite() error })
		if !ok {
			return
		}
		if err = cw.CloseWrite(); err == nil {
			return
		}
	}
	_ = dst.Close()
	_ = src.Close()
}

// track remembers c to close it with the tunnel; false means the tunnel is closed.
func (t *Tunnel) track(c *tunnelConn) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	t.conns[c] = struct{}{}
	return true
}

// untrack forgets c.
func (t *Tunnel) untrack(c *tunnelConn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.conns, c)
}

// release closes the connections and forgets them, each in its own goroutine: closing
// an ssh channel may wait for the peer.
func (t *Tunnel) release(conns ...*tunnelConn) {
	for _, c := range conns {
		t.copies.Add(1)
		go func() {
			defer t.copies.Done()
			_ = c.conn.Close()
			t.untrack(c)
		}()
	}
}

// closeConns starts closing the open connections and makes track refuse new ones.
func (t *Tunnel) closeConns() {
	t.mu.Lock()
	t.closed = true
	conns := make([]*tunnelConn, 0, len(t.conns))
	for c := range t.conns {
		conns = append(conns, c)
	}
	t.mu.Unlock()
	t.release(conns...)
}

// waitCopies waits for the copies and the closing of the connections for at most
// closeWaitLimit.
func (t *Tunnel) waitCopies() {
	done := make(chan struct{})
	go func() {
		t.copies.Wait()
		close(done)
	}()
	timer := time.NewTimer(closeWaitLimit)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}
