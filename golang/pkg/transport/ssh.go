// cspell:ignore knownhosts keepalive openssh chans RSASHA

// Package transport is documented in transport.go.
package transport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// keepaliveInterval is the time between the keepalive requests; a request without an
// answer until the next one fails the connection. Internal tests shorten it.
var keepaliveInterval = 30 * time.Second

// keepaliveRequest is the global request of the keepalive. OpenSSH answers it with a
// failure, which still shows that the server is alive.
const keepaliveRequest = "keepalive@openssh.com"

// Default numbers of the places of sessions; their sum is the default MaxSessions of
// OpenSSH.
const (
	defaultDataSessions    = 9
	defaultControlSessions = 1
)

// Errors of the ssh transport without the address of the target.
var (
	errDir              = errors.New("working directory is not supported by ssh")
	errTransportClosed  = errors.New("transport is closed")
	errKeepaliveTimeout = errors.New("no answer to the keepalive request")
)

// SSHOption sets up NewSSH.
type SSHOption func(*sshOptions)

// sshOptions holds the settings of NewSSH.
type sshOptions struct {
	target          *config.TargetSettings
	resolver        secret.Resolver
	logger          *slog.Logger
	dataSessions    int
	controlSessions int
}

// WithTarget sets the target to connect to; NewSSH fails without it.
func WithTarget(t config.TargetSettings) SSHOption {
	// The copy is made here and again at each use: the option is read by many NewSSH.
	t.Auth = slices.Clone(t.Auth)
	return func(o *sshOptions) {
		target := t
		target.Auth = slices.Clone(t.Auth)
		o.target = &target
	}
}

// WithResolver sets the resolver of the key, key_passphrase and password references; it
// is required when auth has key or password.
func WithResolver(r secret.Resolver) SSHOption {
	return func(o *sshOptions) {
		o.resolver = r
	}
}

// WithLogger sets the logger; nil or no option discards the records.
func WithLogger(l *slog.Logger) SSHOption {
	return func(o *sshOptions) {
		o.logger = l
	}
}

// WithDataSessions sets the number of the sessions that the data commands run in at
// once, 9 by default.
func WithDataSessions(n int) SSHOption {
	return func(o *sshOptions) {
		o.dataSessions = n
	}
}

// WithControlSessions sets the number of the sessions that the commands with
// Cmd.Control run in at once, 1 by default.
func WithControlSessions(n int) SSHOption {
	return func(o *sshOptions) {
		o.controlSessions = n
	}
}

// validate checks the options as config.Validate checks an ssh target; the zero values
// get no defaults.
func (o *sshOptions) validate() error {
	if o.target == nil {
		return errors.New("ssh target is required")
	}
	t := o.target
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}
	if t.Transport != KindSSH {
		add("transport must be %s", KindSSH)
	}
	if t.Host == "" {
		add("host is required")
	}
	if t.Port < 1 || t.Port > 65535 {
		add("port must be from 1 to 65535")
	}
	if t.User == "" {
		add("user is required")
	}
	if len(t.Auth) == 0 {
		add("auth must not be empty")
	}
	for i, method := range t.Auth {
		switch {
		case !slices.Contains([]string{"agent", "key", "password"}, method):
			add("auth method %q is unknown", method)
		case slices.Contains(t.Auth[:i], method):
			add("auth method %q is repeated", method)
		}
	}
	if slices.Contains(t.Auth, "key") {
		if t.Key == "" {
			add("key is required for the key method")
		}
	} else if t.KeyPassphrase != "" {
		add("key_passphrase is set without the key method")
	}
	if slices.Contains(t.Auth, "password") && t.Password == "" {
		add("password is required for the password method")
	}
	switch {
	case t.KnownHosts == "":
		add("known_hosts is required")
	case !filepath.IsAbs(t.KnownHosts):
		add("known_hosts must be an absolute path")
	}
	if t.ConnectTimeout <= 0 {
		add("connect_timeout must be greater than zero")
	}
	needSecrets := slices.Contains(t.Auth, "key") || slices.Contains(t.Auth, "password")
	if needSecrets && o.resolver == nil {
		add("secret resolver is required for the key and password methods")
	}
	if o.dataSessions < 1 {
		add("data sessions must be at least 1")
	}
	if o.controlSessions < 1 {
		add("control sessions must be at least 1")
	}
	if len(problems) > 0 {
		return fmt.Errorf("ssh target %q: %s", t.Name, strings.Join(problems, "; "))
	}
	return nil
}

// SSH runs programs on a target over one ssh connection. The connection is made by the
// first command, under connect_timeout and not under the context of the command; its
// failure is the error of that and every next command, and a lost connection is never
// made again. The host key is always checked against known_hosts.
//
// The methods of auth are tried in their order, a method that is not ready is skipped.
// The agent and the key share one publickey method at the place of the first of them in
// auth, also when that one is not ready, so with auth [agent, password, key] the key goes
// before the password.
//
// The command line is parsed by the login shell of the user on the target, which must
// understand the quoting of POSIX sh. Cmd.Dir is refused before the start. The
// cancellation sends SIGTERM to the remote program, and killDelay later SIGKILL and the
// close of the session, also for a program that starts after the call has returned; the
// descendants of the program are not followed. A program that has ended before the
// cancellation keeps its result while its output closes within killDelay; the close cuts
// the output and gives the error of the context. As with the local transport, a stream
// of the caller that blocks forever holds Run.
//
// The data commands share the data places, the commands with Cmd.Control share the
// control places. A place is taken from the opening of the session until the server has
// handled the close of its channel, also when the caller has left an opening or a start
// without an answer: sshd counts the session in MaxSessions until then. Dial takes no
// place, ReadFile takes a data place.
//
// A command whose session has ended together with the connection returns the error of
// the lost connection, even if the exit code of the program has come.
type SSH struct {
	target   config.TargetSettings
	addr     string // host:port for dialing, errors and known_hosts
	resolver secret.Resolver
	log      *slog.Logger
	// data and control are the places of sessions: a command holds one element.
	data, control chan struct{}
	keepalive     time.Duration
	// replies counts the answers of the server to the global requests of the transport.
	replies atomic.Uint64
	// life ends with Close; its cause is errTransportClosed.
	life context.Context
	stop context.CancelCauseFunc
	// connected is closed when the attempt to connect has ended, lost when the
	// connection is gone or the transport is closed.
	connected, lost chan struct{}
	mu              sync.Mutex
	started, closed bool
	client          *ssh.Client
	connErr         error // failure of the attempt to connect
	lostErr         error // reason of the loss of the connection
}

var _ Transport = (*SSH)(nil)

// NewSSH returns the ssh transport of the target set by WithTarget. It checks the options
// and connects nothing.
func NewSSH(opts ...SSHOption) (*SSH, error) {
	o := sshOptions{
		dataSessions:    defaultDataSessions,
		controlSessions: defaultControlSessions,
	}
	for _, opt := range opts {
		opt(&o)
	}
	if err := o.validate(); err != nil {
		return nil, err
	}
	logger := o.logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	life, stop := context.WithCancelCause(context.Background())
	return &SSH{
		target:    *o.target,
		addr:      net.JoinHostPort(o.target.Host, strconv.Itoa(o.target.Port)),
		resolver:  o.resolver,
		log:       logger,
		data:      make(chan struct{}, o.dataSessions),
		control:   make(chan struct{}, o.controlSessions),
		keepalive: keepaliveInterval,
		life:      life,
		stop:      stop,
		connected: make(chan struct{}),
		lost:      make(chan struct{}),
	}, nil
}

// Kind returns KindSSH.
func (*SSH) Kind() string {
	return KindSSH
}

// Run runs c in a new session and waits for it. A program that a signal has ended gives
// *ExitError with the code -1; a session that ends without an exit status gives an error
// with the command.
func (s *SSH) Run(ctx context.Context, c Cmd) error {
	r, err := s.newRemote(ctx, c)
	if err != nil {
		return err
	}
	b, err := s.begin(r, c.Control, false)
	if err != nil {
		return err
	}
	defer b.release()
	r.watch(b.sess)
	// Own copy of stdin: the copy of x/crypto is not awaited by Session.Wait.
	stdinDone := make(chan struct{})
	if b.stdin == nil {
		close(stdinDone)
	} else {
		go func() {
			defer close(stdinDone)
			_, _ = io.Copy(b.stdin, r.stdin)
			_ = b.stdin.Close()
		}()
	}
	err = b.sess.Wait()
	r.finish()
	lost := s.settle(b.client, b.sess)
	<-stdinDone
	return r.result(err, lost)
}

// Pipe starts c in a new session with its stdin and stdout as the returned stream. The
// place of the session is free again as soon as the session ends and the server has
// handled its close, also before the wait function is called. The session ends when the
// remote program has ended and its output is closed: a background child that holds the
// output keeps the place, as sshd counts the session until then.
func (s *SSH) Pipe(ctx context.Context, c Cmd) (io.ReadWriteCloser, func() error, error) {
	if c.Stdin != nil || c.Stdout != nil {
		return nil, nil, callError(c, errPipeStream)
	}
	r, err := s.newRemote(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	if r.wrapped {
		return nil, nil, fmt.Errorf("%s: %w", r.text(), errEnvStdin)
	}
	b, err := s.begin(r, c.Control, true)
	if err != nil {
		return nil, nil, err
	}
	r.watch(b.sess)
	done := make(chan error, 1)
	go func() {
		err := b.sess.Wait()
		r.finish()
		lost := s.settle(b.client, b.sess)
		b.release()
		done <- r.result(err, lost)
	}()
	closeStdin := sync.OnceValue(b.stdin.Close)
	wait := sync.OnceValue(func() error {
		_ = closeStdin()
		return <-done
	})
	return stream{Reader: b.stdout, Writer: b.stdin, closeStdin: closeStdin}, wait, nil
}

// Dial opens a connection from the target side through the direct-tcpip channel of the
// ssh connection; ctx bounds only the opening.
func (s *SSH) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	client, err := s.connection(ctx)
	if err == nil {
		var conn net.Conn
		if conn, err = client.DialContext(ctx, network, address); err == nil {
			return conn, nil
		}
		if lost := s.lostError(); lost != nil {
			err = lost
		}
	}
	return nil, fmt.Errorf("dial %s %s: %w", network, address, err)
}

// ReadFile reads the file with cat through Run, under sudo with WithSudo.
func (s *SSH) ReadFile(ctx context.Context, path string, opts ...ReadOption) (
	[]byte, error,
) {
	var out bytes.Buffer
	// The path "-" would make cat read stdin, so it goes as the file "./-".
	if path == "-" {
		path = "./-"
	}
	c := Cmd{
		Path:   "cat",
		Args:   []string{"--", path},
		Sudo:   newReadOptions(opts...).sudo,
		Stdout: &out,
	}
	if err := s.Run(ctx, c); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Close stops an attempt to connect without waiting for its end, closes the connection
// and stops the keepalive. The commands after Close fail; a repeated call does nothing.
func (s *SSH) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	// The attempt to connect is not awaited: a step that blocks would hold Close, and a
	// client made after Close is closed by connect.
	s.stop(errTransportClosed)
	s.lose(s.closedError())
	s.mu.Lock()
	client := s.client
	s.mu.Unlock()
	if client != nil {
		_ = client.Close()
	}
	return nil
}

// closedError is the error of the use of the closed transport.
func (s *SSH) closedError() error {
	return fmt.Errorf("ssh %s: %w", s.addr, errTransportClosed)
}

// acquire waits for a data or control place and returns its release.
func (s *SSH) acquire(ctx context.Context, control bool) (func(), error) {
	places := s.data
	if control {
		places = s.control
	}
	select {
	case places <- struct{}{}:
		return sync.OnceFunc(func() { <-places }), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.lost:
		// A place held by a command that waits for a stream of the caller would never
		// come after the loss of the connection.
		if s.life.Err() != nil {
			return nil, s.closedError()
		}
		return nil, s.lostError()
	}
}

// settle closes the session and waits until the server has handled the close, so that
// the place of the session may be freed. The keepalive request after the close of the
// channel is answered after the close is handled, as the server reads the packets in
// order; the answer itself is not looked at, but it shows the keepalive that the server
// is alive. It returns the error of the lost connection if the connection is gone before
// or during the wait: the keepalive closes it when the server answers nothing for its
// interval, so the wait is bounded.
func (s *SSH) settle(client *ssh.Client, sess *ssh.Session) error {
	_ = sess.Close()
	if lost := s.lostError(); lost != nil {
		return lost
	}
	answer := make(chan error, 1)
	go func() {
		answer <- s.request(client)
	}()
	select {
	case err := <-answer:
		if err == nil {
			return nil
		}
		s.lose(fmt.Errorf("ssh %s: connection lost: %w", s.addr, err))
	case <-s.lost:
	}
	return s.lostError()
}

// request sends the keepalive request and waits for the answer. x/crypto keeps one
// global request with an answer at a time, so the call may wait in the queue of the
// client; each answer of the server, also a negative one, is counted for the keepalive.
func (s *SSH) request(client *ssh.Client) error {
	_, _, err := client.SendRequest(keepaliveRequest, true, nil)
	if err == nil {
		s.replies.Add(1)
	}
	return err
}

// connection returns the client and starts the attempt to connect on the first call. A
// caller waits for the attempt until the cancellation of its ctx.
func (s *SSH) connection(ctx context.Context) (*ssh.Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, s.closedError()
	}
	if !s.started {
		s.started = true
		go s.connect()
	}
	s.mu.Unlock()
	select {
	case <-s.connected:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.life.Done():
		return nil, s.closedError()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.connErr != nil {
		return nil, s.connErr
	}
	if s.lostErr != nil {
		return nil, s.lostErr
	}
	return s.client, nil
}

// began is a session with the started command of a remote.
type began struct {
	client  *ssh.Client
	sess    *ssh.Session
	stdin   io.WriteCloser // nil when the command gets no input
	stdout  io.Reader      // stdout of a Pipe command
	release func()         // frees the place of the session
	err     error          // error of the start for the caller
}

// begin takes a place, opens a session and starts r in it; pipe gives the stdin and the
// stdout of the session to the caller. The cancellation of the context of r ends the
// wait at once; the place stays taken until the late session has ended and the server
// has handled its close.
// A program that the late session has started is stopped as the cancellation of a
// running command does, and its output no longer reaches the streams of the caller.
func (s *SSH) begin(r *remote, control, pipe bool) (*began, error) {
	release, err := s.acquire(r.ctx, control)
	if err != nil {
		return nil, r.startError(err)
	}
	client, err := s.connection(r.ctx)
	if err != nil {
		release()
		return nil, r.startError(err)
	}
	result := make(chan *began, 1)
	go func() {
		result <- s.open(client, r, pipe)
	}()
	select {
	case b := <-result:
		if b.err != nil {
			release()
			return nil, b.err
		}
		b.release = release
		return b, nil
	case <-r.ctx.Done():
		// The streams are cut off before the return: the late program may write at once.
		r.abandon()
		go func() {
			defer release()
			b := <-result
			if b.err != nil {
				return
			}
			s.endLate(r, b)
		}()
		return nil, r.startError(r.ctx.Err())
	}
}

// endLate waits for the end of a session that has started after the cancellation of r.
// The cancellation of r has already come, so the watch stops the program at once.
func (s *SSH) endLate(r *remote, b *began) {
	r.watch(b.sess)
	if b.stdout != nil {
		// The output is read so that the program does not stop at a full window.
		go func() { _, _ = io.Copy(io.Discard, b.stdout) }()
	}
	_ = b.sess.Wait()
	r.finish()
	_ = s.settle(b.client, b.sess)
}

// open opens a session on client and starts r in it. The error of the context of r
// canceled before the start is an error of the start: no signal has been sent.
func (s *SSH) open(client *ssh.Client, r *remote, pipe bool) *began {
	sess, err := client.NewSession()
	if err != nil {
		if lost := s.lostError(); lost != nil {
			return &began{err: r.startError(lost)}
		}
		err = fmt.Errorf("ssh %s: open session: %w", s.addr, err)
		return &began{err: r.startError(err)}
	}
	b := &began{client: client, sess: sess}
	sess.Stderr = r.stderr
	if pipe {
		b.stdout, err = sess.StdoutPipe()
	} else if r.stdout != nil {
		sess.Stdout = r.stdout
	}
	if err == nil && (pipe || r.stdin != nil) {
		b.stdin, err = sess.StdinPipe()
	}
	if err == nil {
		err = r.ctx.Err()
	}
	if err == nil {
		err = sess.Start(r.line)
	}
	if err != nil {
		// The channel is open, so its place is not free until the close is handled.
		_ = s.settle(client, sess)
		return &began{err: r.startError(err)}
	}
	return b
}

// connect makes the one attempt to connect and starts the watch of the connection.
func (s *SSH) connect() {
	timeout := time.Duration(s.target.ConnectTimeout)
	ctx, cancel := context.WithTimeoutCause(s.life, timeout,
		fmt.Errorf("connect timeout %s exceeded", timeout))
	defer cancel()
	type dialed struct {
		client *ssh.Client
		err    error
	}
	result := make(chan dialed, 1)
	go func() {
		client, err := s.dial(ctx)
		result <- dialed{client: client, err: err}
	}()
	// A step that ignores ctx, such as the read of known_hosts on a hung NFS, does not
	// hold the attempt: its late client is closed.
	var client *ssh.Client
	var err error
	select {
	case d := <-result:
		client, err = d.client, d.err
	case <-ctx.Done():
		err = fmt.Errorf("ssh %s: %w", s.addr, context.Cause(ctx))
		go func() {
			if d := <-result; d.client != nil {
				_ = d.client.Close()
			}
		}()
	}
	s.mu.Lock()
	if err == nil && s.closed {
		_ = client.Close()
		client, err = nil, s.closedError()
	}
	s.client, s.connErr = client, err
	s.mu.Unlock()
	close(s.connected)
	if client == nil {
		return
	}
	s.log.Info("ssh connected", "host", s.target.Host, "port", s.target.Port,
		"user", s.target.User)
	go s.watch(client)
	go s.keepaliveLoop(client)
}

// dial prepares the host key check and the auth methods, then dials the target and makes
// the handshake; ctx ends the attempt at connect_timeout or Close.
func (s *SSH) dial(ctx context.Context) (*ssh.Client, error) {
	// The read of a FIFO or a device would block beyond any timeout.
	info, err := os.Stat(s.target.KnownHosts)
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("known_hosts %s is not a regular file", s.target.KnownHosts)
	}
	if err != nil {
		return nil, fmt.Errorf("ssh %s: %w", s.addr, err)
	}
	check, err := knownhosts.New(s.target.KnownHosts)
	if err != nil {
		return nil, fmt.Errorf("ssh %s: %w", s.addr, err)
	}
	algorithms, err := hostKeyAlgorithms(check, s.addr)
	if err != nil {
		return nil, fmt.Errorf("ssh %s: %w", s.addr, err)
	}
	auth := s.prepareAuth(ctx)
	defer auth.close()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("ssh %s: %w", s.addr, context.Cause(ctx))
	}
	if len(auth.methods) == 0 {
		return nil, fmt.Errorf("ssh %s: no auth method is ready: %s", s.addr,
			strings.Join(auth.skipped, "; "))
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", s.addr)
	if err != nil {
		if ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		return nil, fmt.Errorf("ssh %s: %w", s.addr, err)
	}
	// The handshake of x/crypto has no deadline of its own: the close ends it.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	hostKey := &hostKeyCheck{check: check}
	cfg := &ssh.ClientConfig{
		User:              s.target.User,
		Auth:              auth.methods,
		HostKeyCallback:   hostKey.callback,
		HostKeyAlgorithms: algorithms,
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, s.addr, cfg)
	if !stop() {
		if err == nil {
			_ = c.Close()
		}
		return nil, fmt.Errorf("ssh %s: %w", s.addr, context.Cause(ctx))
	}
	if err != nil {
		_ = conn.Close()
		if hostKeyErr := hostKey.failure(); hostKeyErr != nil {
			return nil, fmt.Errorf("ssh %s: %w", s.addr, hostKeyErr)
		}
		if len(auth.skipped) > 0 {
			return nil, fmt.Errorf("ssh %s: %w; skipped auth methods: %s", s.addr, err,
				strings.Join(auth.skipped, "; "))
		}
		return nil, fmt.Errorf("ssh %s: %w", s.addr, err)
	}
	return ssh.NewClient(c, chans, reqs), nil
}

// watch records the loss of the connection when the client ends.
func (s *SSH) watch(client *ssh.Client) {
	err := client.Wait()
	if err == nil {
		err = io.EOF
	}
	s.lose(fmt.Errorf("ssh %s: connection lost: %w", s.addr, err))
}

// keepaliveLoop sends the keepalive request every s.keepalive. An error of the request
// closes the connection; a negative answer is fine. A request that has no answer at the
// next tick is a failure only if the server has answered no global request of the
// transport, the keepalive or the request of settle, during the whole interval: the
// request may wait in the queue of the client behind the requests of settle.
func (s *SSH) keepaliveLoop(client *ssh.Client) {
	ticker := time.NewTicker(s.keepalive)
	defer ticker.Stop()
	var answer chan error
	seen := s.replies.Load()
	for {
		select {
		case <-s.lost:
			return
		case err := <-answer:
			answer = nil
			if err != nil {
				s.keepaliveFailed(client, err)
				return
			}
		case <-ticker.C:
			replies := s.replies.Load()
			progress := replies != seen
			seen = replies
			if answer != nil {
				// The answer may have come together with the tick.
				select {
				case err := <-answer:
					if err != nil {
						s.keepaliveFailed(client, err)
						return
					}
				default:
					if !progress {
						s.keepaliveFailed(client, errKeepaliveTimeout)
						return
					}
					continue
				}
			}
			answer = make(chan error, 1)
			go func(answer chan<- error) {
				answer <- s.request(client)
			}(answer)
		}
	}
}

// keepaliveFailed records the failure of the keepalive and closes the connection. An
// error after the loss of the connection or Close is its consequence, not a failure.
func (s *SSH) keepaliveFailed(client *ssh.Client, err error) {
	select {
	case <-s.lost:
		return
	default:
	}
	s.log.Debug("ssh keepalive failed", "host", s.target.Host, "port", s.target.Port,
		"error", err.Error())
	s.lose(fmt.Errorf("ssh %s: keepalive: %w", s.addr, err))
	_ = client.Close()
}

// lose records the first reason why the connection is gone.
func (s *SSH) lose(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lostErr == nil {
		s.lostErr = err
		close(s.lost)
	}
}

// lostError returns the reason why the connection is gone, nil while it works.
func (s *SSH) lostError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lostErr
}

// hostKeyAlgorithms puts the key types that known_hosts has for addr before the other
// default host key algorithms. A probe key that cannot match gives the known keys in the
// error of the check; without them only the defaults stay.
func hostKeyAlgorithms(check ssh.HostKeyCallback, addr string) ([]string, error) {
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	probe, err := ssh.NewPublicKey(public)
	if err != nil {
		return nil, err
	}
	defaults := defaultHostKeyAlgorithms()
	var keyErr *knownhosts.KeyError
	if !errors.As(check(addr, &net.TCPAddr{}, probe), &keyErr) || len(keyErr.Want) == 0 {
		return defaults, nil
	}
	var algorithms []string
	for _, known := range keyErr.Want {
		for _, algorithm := range keyAlgorithms(known.Key.Type()) {
			if slices.Contains(defaults, algorithm) &&
				!slices.Contains(algorithms, algorithm) {
				algorithms = append(algorithms, algorithm)
			}
		}
	}
	for _, algorithm := range defaults {
		if !slices.Contains(algorithms, algorithm) {
			algorithms = append(algorithms, algorithm)
		}
	}
	return algorithms, nil
}

// defaultHostKeyAlgorithms returns the host key algorithms of x/crypto without the
// certificates, which known_hosts lines do not check, and without ssh-rsa with SHA-1.
func defaultHostKeyAlgorithms() []string {
	var algorithms []string
	for _, algorithm := range ssh.SupportedAlgorithms().HostKeys {
		if algorithm != ssh.KeyAlgoRSA && !strings.Contains(algorithm, "-cert-") {
			algorithms = append(algorithms, algorithm)
		}
	}
	return algorithms
}

// keyAlgorithms returns the algorithms of a key type: an RSA key signs with SHA-2.
func keyAlgorithms(keyType string) []string {
	if keyType == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	return []string{keyType}
}

// hostKeyCheck checks the host key against known_hosts and keeps the first failure.
type hostKeyCheck struct {
	check ssh.HostKeyCallback
	mu    sync.Mutex
	err   error
}

// callback is ssh.HostKeyCallback.
func (h *hostKeyCheck) callback(hostname string, addr net.Addr, key ssh.PublicKey) error {
	err := h.check(hostname, addr, key)
	if err == nil {
		return nil
	}
	err = hostKeyError(key, err)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err == nil {
		h.err = err
	}
	return err
}

// failure returns the first failure of the check.
func (h *hostKeyCheck) failure() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.err
}

// hostKeyError names the rejected key by its SHA256 fingerprint and type.
func hostKeyError(key ssh.PublicKey, err error) error {
	name := ssh.FingerprintSHA256(key) + " (" + key.Type() + ")"
	var keyErr *knownhosts.KeyError
	var revokedErr *knownhosts.RevokedError
	switch {
	case errors.As(err, &revokedErr):
		return fmt.Errorf("revoked host key %s: %w", name, err)
	case errors.As(err, &keyErr) && len(keyErr.Want) == 0:
		return fmt.Errorf("unknown host key %s: %w", name, err)
	case errors.As(err, &keyErr):
		return fmt.Errorf("host key mismatch %s: %w", name, err)
	default:
		return fmt.Errorf("host key %s: %w", name, err)
	}
}

// authSet holds the prepared auth methods and the agent connection that the publickey
// method signs through.
type authSet struct {
	methods   []ssh.AuthMethod
	skipped   []string // "<method>: <reason>" of the methods that are not ready
	agentConn net.Conn
	// stopAgent stops the close of the agent connection at the end of the context.
	stopAgent func() bool
}

// close closes the agent connection.
func (a *authSet) close() {
	if a.agentConn != nil {
		a.stopAgent()
		_ = a.agentConn.Close()
	}
}

// prepareAuth prepares the methods of auth in their order. The signers of the agent and
// of the key make one publickey method at the place of the first of them in auth; the
// place goes away when neither is ready.
func (s *SSH) prepareAuth(ctx context.Context) *authSet {
	a := &authSet{}
	var signers []ssh.Signer
	publicKey := -1
	for _, name := range s.target.Auth {
		if publicKey < 0 && (name == "agent" || name == "key") {
			publicKey = len(a.methods)
			a.methods = append(a.methods, nil)
		}
		var methodSigners []ssh.Signer
		var method ssh.AuthMethod
		var err error
		level := slog.LevelWarn
		switch name {
		case "agent":
			level = slog.LevelDebug
			methodSigners, err = a.agentSigners(ctx)
		case "key":
			methodSigners, err = s.keySigners(ctx)
		case "password":
			method, err = s.passwordMethod(ctx)
		}
		if err != nil {
			s.log.Log(ctx, level, "ssh auth method skipped", "method", name,
				"reason", err.Error())
			a.skipped = append(a.skipped, name+": "+err.Error())
			continue
		}
		if method != nil {
			a.methods = append(a.methods, method)
			continue
		}
		signers = append(signers, methodSigners...)
	}
	switch {
	case publicKey < 0:
	case len(signers) == 0:
		a.methods = slices.Delete(a.methods, publicKey, publicKey+1)
	default:
		a.methods[publicKey] = ssh.PublicKeys(signers...)
	}
	return a
}

// agentSigners connects to the agent of SSH_AUTH_SOCK and returns its keys. The
// connection stays open for the signatures of the handshake; the end of ctx closes it,
// so a silent agent does not hold the attempt to connect.
func (a *authSet) agentSigners(ctx context.Context) ([]ssh.Signer, error) {
	path := os.Getenv("SSH_AUTH_SOCK")
	if path == "" {
		return nil, errors.New("SSH_AUTH_SOCK is not set")
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	signers, err := agent.NewClient(conn).Signers()
	if err == nil && len(signers) == 0 {
		err = errors.New("the agent has no keys")
	}
	if err != nil {
		stop()
		_ = conn.Close()
		return nil, err
	}
	a.agentConn, a.stopAgent = conn, stop
	return signers, nil
}

// keySigners parses the key, with key_passphrase when it is set.
func (s *SSH) keySigners(ctx context.Context) ([]ssh.Signer, error) {
	key, err := s.resolver.Resolve(ctx, s.target.Key)
	if err != nil {
		return nil, fmt.Errorf("key: %w", err)
	}
	var signer ssh.Signer
	if s.target.KeyPassphrase == "" {
		signer, err = ssh.ParsePrivateKey([]byte(key.Reveal()))
	} else {
		var passphrase secret.Value
		if passphrase, err = s.resolver.Resolve(ctx, s.target.KeyPassphrase); err != nil {
			return nil, fmt.Errorf("key_passphrase: %w", err)
		}
		signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(key.Reveal()),
			[]byte(passphrase.Reveal()))
	}
	if err != nil {
		return nil, err
	}
	return []ssh.Signer{signer}, nil
}

// passwordMethod returns the password method with the resolved password.
func (s *SSH) passwordMethod(ctx context.Context) (ssh.AuthMethod, error) {
	password, err := s.resolver.Resolve(ctx, s.target.Password)
	if err != nil {
		return nil, fmt.Errorf("password: %w", err)
	}
	return ssh.Password(password.Reveal()), nil
}

// newRemote checks c and prepares its command line without opening anything.
func (s *SSH) newRemote(ctx context.Context, c Cmd) (*remote, error) {
	// The copy keeps the text of the errors of a started command when the caller changes
	// its slice.
	c.Args = slices.Clone(c.Args)
	if c.Dir != "" {
		return nil, callError(c, errDir)
	}
	inv, err := prepare(c, true)
	if err != nil {
		return nil, callError(c, err)
	}
	r := &remote{
		ctx:       ctx,
		cmd:       c,
		line:      CommandLine(inv.argv[0], inv.argv[1:]...),
		stdin:     inv.stdin,
		wrapped:   inv.wrapped,
		killDelay: killDelay,
		lostError: s.lostError,
		exited:    make(chan struct{}),
	}
	if c.Stdin != nil {
		r.source = &sourceReader{r: c.Stdin}
		r.stdin = r.source
	}
	stdout, stderr := c.Stdout, c.Stderr
	if stdout != nil && stderr != nil {
		mu := &sync.Mutex{}
		stdout = lockedWriter{mu: mu, w: stdout}
		stderr = lockedWriter{mu: mu, w: stderr}
	}
	if stdout != nil {
		r.stdout = &keepWriter{w: stdout}
	}
	r.stderr = &r.tail
	if stderr != nil {
		r.errOut = &keepWriter{w: stderr}
		r.stderr = io.MultiWriter(&r.tail, r.errOut)
	}
	return r, nil
}

// remote is one command of the ssh transport from the preparation to the result.
type remote struct {
	ctx     context.Context
	cmd     Cmd
	line    string    // command line for the exec request
	stdin   io.Reader // input of the session, nil for none
	source  *sourceReader
	wrapped bool // the environment wrapper takes stdin
	tail    tailBuffer
	// stdout and errOut wrap the writers of the caller, stderr also keeps the tail.
	stdout, errOut *keepWriter
	stderr         io.Writer
	// killDelay is the value of the package variable at the preparation.
	killDelay time.Duration
	// lostError is SSH.lostError of the transport.
	lostError func() error
	sess      *ssh.Session
	// stopWatch stops the reaction to the cancellation of ctx; exited is closed when the
	// session has ended.
	stopWatch func() bool
	exited    chan struct{}
	mu        sync.Mutex
	// signaling and closing are closed when the answer to SIGTERM and the close by the
	// cancellation are over; signaled tells that the server has accepted SIGTERM, cut
	// that the close has come before the close by the server and so has cut the output.
	signaling, closing      chan struct{}
	signaled, cut, finished bool
	// interrupted is set by finish: the cancellation has ended the program.
	interrupted bool
}

// text is the command for errors.
func (r *remote) text() string {
	return commandText(r.cmd.Path, r.cmd.Args)
}

// startError is err of a command that has not started.
func (r *remote) startError(err error) error {
	return fmt.Errorf("start %s: %w", r.text(), err)
}

// abandon cuts the streams of the caller off from the session: none of its bytes reaches
// them after the return, and the session is still read.
func (r *remote) abandon() {
	r.stdout.abandon()
	r.errOut.abandon()
}

// watch reacts to the cancellation of ctx in the started session until finish.
func (r *remote) watch(sess *ssh.Session) {
	r.sess = sess
	r.stopWatch = context.AfterFunc(r.ctx, r.cancel)
}

// cancel sends SIGTERM to the remote program, and killDelay later SIGKILL and the close
// of the session unless the session has ended. SIGTERM asks for an answer: sshd refuses
// it when the program has ended, also while a background child keeps the channel open
// through the output, and then the command keeps the result of the program.
func (r *remote) cancel() {
	r.mu.Lock()
	if r.finished {
		r.mu.Unlock()
		return
	}
	answered := make(chan struct{})
	r.signaling = answered
	r.mu.Unlock()
	// The answer is awaited aside: a server that never answers must not hold SIGKILL.
	go func() {
		defer close(answered)
		ok, err := r.sess.SendRequest("signal", true,
			ssh.Marshal(struct{ Signal string }{Signal: string(ssh.SIGTERM)}))
		r.mu.Lock()
		r.signaled = ok && err == nil
		r.mu.Unlock()
	}()
	timer := time.NewTimer(r.killDelay)
	defer timer.Stop()
	select {
	case <-timer.C:
		r.mu.Lock()
		if r.finished {
			r.mu.Unlock()
			return
		}
		closing := make(chan struct{})
		r.closing = closing
		r.mu.Unlock()
		_ = r.sess.Signal(ssh.SIGKILL)
		// The close fails when the server has closed the channel first: then the output
		// is whole, even if a slow stream of the caller still holds Session.Wait.
		cut := r.sess.Close() == nil
		r.mu.Lock()
		r.cut = cut
		r.mu.Unlock()
		close(closing)
	case <-r.exited:
	}
}

// finish records the end of the session. The cancellation has interrupted the command
// when the server has accepted SIGTERM or when the close by the cancellation has cut the
// output, also of a program that has ended. The answer to SIGTERM comes at the latest
// with the close of the channel, which Session.Wait has seen.
func (r *remote) finish() {
	r.mu.Lock()
	r.finished = true
	answered, closing := r.signaling, r.closing
	r.mu.Unlock()
	for _, over := range []chan struct{}{answered, closing} {
		if over != nil {
			<-over
		}
	}
	r.mu.Lock()
	r.interrupted = r.signaled || r.cut
	r.mu.Unlock()
	close(r.exited)
	r.stopWatch()
}

// result turns the outcome of Session.Wait into the error of the transport; lost is the
// loss of the connection found after the end of the session. Session.Wait gives nil for
// the exit status 0 that comes before the loss, so lost wins over the code and the nil.
func (r *remote) result(err, lost error) error {
	if r.interrupted {
		return fmt.Errorf("%s: %w", r.text(), r.ctx.Err())
	}
	if lost != nil {
		return fmt.Errorf("%s: %w", r.text(), lost)
	}
	var exitErr *ssh.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitStatus()
		if exitErr.Signal() != "" {
			code = -1
		}
		return &ExitError{
			Path:   r.cmd.Path,
			Args:   slices.Clone(r.cmd.Args),
			Code:   code,
			Stderr: r.tail.String(),
		}
	}
	if err != nil {
		if lost := r.lostError(); lost != nil {
			err = lost
		}
		return fmt.Errorf("%s: %w", r.text(), err)
	}
	for _, failed := range []error{
		r.stdout.failure(), r.errOut.failure(), r.source.failure(),
	} {
		if failed != nil {
			return fmt.Errorf("%s: %w", r.text(), failed)
		}
	}
	return nil
}

// keepWriter passes the writes on until the first failure, keeps it and then drops the
// data, so the session is still read and the remote program does not block.
type keepWriter struct {
	w   io.Writer
	mu  sync.Mutex
	err error
	off bool // set by abandon
}

// Write never fails.
func (k *keepWriter) Write(b []byte) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.err == nil && !k.off {
		if _, err := k.w.Write(b); err != nil {
			k.err = err
		}
	}
	return len(b), nil
}

// failure returns the first failure of the writer; nil receiver gives nil.
func (k *keepWriter) failure() error {
	if k == nil {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.err
}

// abandon drops the next data and waits for a write in progress; nil receiver does
// nothing.
func (k *keepWriter) abandon() {
	if k == nil {
		return
	}
	k.mu.Lock()
	k.off = true
	k.mu.Unlock()
}

// sourceReader keeps the error of a read from the stdin of the caller other than io.EOF.
type sourceReader struct {
	r   io.Reader
	err error
}

// Read reads from the stdin of the caller.
func (s *sourceReader) Read(b []byte) (int, error) {
	n, err := s.r.Read(b)
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = err
	}
	return n, err
}

// failure returns the read error; nil receiver gives nil.
func (s *sourceReader) failure() error {
	if s == nil {
		return nil
	}
	return s.err
}
