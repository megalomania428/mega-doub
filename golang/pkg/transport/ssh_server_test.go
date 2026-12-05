// cspell:ignore knownhosts keepalive tcpip Setpgid ecdsa sconn chans

package transport

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// The user and the password that the test server accepts, and the references of the test
// secrets.
const (
	testUser        = "tester"
	testPassword    = "test-password"
	passwordRef     = secret.Ref("test:password")
	keyRef          = secret.Ref("test:key")
	passphraseRef   = secret.Ref("test:passphrase")
	testPassphrase  = "test-passphrase"
	waitForTestStep = 10 * time.Second
)

// mapResolver resolves the test references from the map.
type mapResolver map[secret.Ref]string

// Resolve returns the value of ref or an error for an unknown reference.
func (m mapResolver) Resolve(_ context.Context, ref secret.Ref) (secret.Value, error) {
	value, ok := m[ref]
	if !ok {
		return secret.Value{}, fmt.Errorf("unknown reference %s", ref)
	}
	return secret.NewValue(value), nil
}

// blockingResolver ignores the context and answers only after the channel is closed.
type blockingResolver <-chan struct{}

// Resolve waits for the close of the channel and fails.
func (b blockingResolver) Resolve(context.Context, secret.Ref) (secret.Value, error) {
	<-b
	return secret.Value{}, errors.New("resolver is released")
}

// syncBuffer is a buffer that the logger and the test use at once.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends b under the lock.
func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns the content under the lock.
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// testServer is an ssh server of the tests on 127.0.0.1. It runs the command line of an
// exec request with sh -c in its directory, as sshd does through the login shell, and
// records the command lines, the stdin, the signals, the auth methods and the offered
// public keys.
type testServer struct {
	listener net.Listener
	config   *ssh.ServerConfig
	hostKeys []ssh.Signer
	dir      string
	// silent makes the server keep the global requests without an answer.
	silent atomic.Bool
	// replyDelay is the time in nanoseconds that the server waits before the answer to
	// a global request; the requests are answered one after another.
	replyDelay atomic.Int64
	// dropAtExit makes the server cut the TCP connection after the exit status and the
	// output of a program, without the close of the channel.
	dropAtExit atomic.Bool
	wg         sync.WaitGroup
	mu         sync.Mutex
	conns      []net.Conn
	keys       []ssh.PublicKey // keys that the publickey method accepts
	lines      []string
	stdin      []*syncBuffer
	signal     []string
	// signalAt has the arrival of each signal request, before signalGate.
	signalAt []signalArrival
	// execAt has the time of the answer to the last exec request of a command line.
	execAt map[string]time.Time
	// requestTypes has the types of the global requests in their order.
	requestTypes []string
	auth         []string
	// offered has the SHA256 fingerprints of the public keys in the order of the offers.
	offered []string
	// openGate and execGate hold the answers to the session channels and to the exec
	// requests until they are closed; nil holds nothing.
	openGate, execGate chan struct{}
	// signalGate holds the signal requests in the same way.
	signalGate chan struct{}
	sessions   int // number of the session channels that the clients have asked for
	ended      int // number of the programs that have ended
	closed     int // number of the session channels that the server has closed
	// limit is the number of the sessions of a connection at once, as MaxSessions of
	// sshd; 0 is no limit. With lazyClose a session counts until the next global request
	// after the close of its channel by the client.
	limit     int
	lazyClose bool
	refused   int // number of the session channels refused over the limit
}

// signalArrival is the arrival of a signal request.
type signalArrival struct {
	name string
	at   time.Time
}

// connState counts the sessions of one connection against the limit of the server.
type connState struct {
	mu      sync.Mutex
	active  int // sessions that count against the limit
	pending int // sessions closed by the client and not yet handled
	pumps   []*pump
}

// pump forwards the requests of a session channel. It never waits for the session, so a
// probe sees the close that the connection has already dispatched.
type pump struct {
	probe chan chan struct{}
	gone  chan struct{} // closed after the close is counted
}

// newTestServer starts the server with the host keys, a new ed25519 key without them.
func newTestServer(t *testing.T, hostKeys ...ssh.Signer) *testServer {
	t.Helper()
	requirePrograms(t, "sh")
	if len(hostKeys) == 0 {
		hostKeys = []ssh.Signer{newSigner(t, newEd25519Key(t))}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &testServer{listener: listener, hostKeys: hostKeys, dir: t.TempDir()}
	s.config = &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if c.User() == testUser && string(password) == testPassword {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("password rejected")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (
			*ssh.Permissions, error,
		) {
			s.mu.Lock()
			s.offered = append(s.offered, ssh.FingerprintSHA256(key))
			s.mu.Unlock()
			if c.User() == testUser && s.accepts(key) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("key rejected")
		},
		AuthLogCallback: func(_ ssh.ConnMetadata, method string, _ error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if method != "none" && (len(s.auth) == 0 || s.auth[len(s.auth)-1] != method) {
				s.auth = append(s.auth, method)
			}
		},
	}
	for _, key := range hostKeys {
		s.config.AddHostKey(key)
	}
	s.wg.Add(1)
	go s.accept()
	t.Cleanup(func() {
		_ = listener.Close()
		s.drop()
		s.wg.Wait()
	})
	return s
}

// port returns the port of the server.
func (s *testServer) port() int {
	return s.listener.Addr().(*net.TCPAddr).Port
}

// addr returns host:port of the server.
func (s *testServer) addr() string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(s.port()))
}

// authorize makes the publickey method accept the key.
func (s *testServer) authorize(key ssh.PublicKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = append(s.keys, key)
}

// accepts tells whether the publickey method accepts the key.
func (s *testServer) accepts(key ssh.PublicKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.keys, func(k ssh.PublicKey) bool {
		return bytes.Equal(k.Marshal(), key.Marshal())
	})
}

// knownHosts writes a known_hosts file with the host keys of the server and returns its
// path.
func (s *testServer) knownHosts(t *testing.T) string {
	t.Helper()
	var lines []string
	for _, key := range s.hostKeys {
		lines = append(lines, knownHostsLine(s.addr(), key.PublicKey()))
	}
	return writeKnownHosts(t, lines...)
}

// target returns the settings of a target with the password method and the host keys
// of the server in known_hosts.
func (s *testServer) target(t *testing.T) config.TargetSettings {
	t.Helper()
	return config.TargetSettings{
		Name:           "test",
		Transport:      KindSSH,
		Host:           "127.0.0.1",
		Port:           s.port(),
		User:           testUser,
		Auth:           []string{"password"},
		Password:       passwordRef,
		KnownHosts:     s.knownHosts(t),
		ConnectTimeout: config.Duration(waitForTestStep),
	}
}

// takeLines returns the command lines of the exec requests and forgets them.
func (s *testServer) takeLines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	lines := s.lines
	s.lines = nil
	return lines
}

// takeStdin returns the stdin of the commands since the last call and forgets it.
func (s *testServer) takeStdin() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var stdin []string
	for _, b := range s.stdin {
		stdin = append(stdin, b.String())
	}
	s.stdin = nil
	return stdin
}

// signals returns the names of the signals that the server has got.
func (s *testServer) signals() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.signal)
}

// waitSignals waits until the signals are want, for waitForTestStep, and returns the
// signals that the server has got.
func (s *testServer) waitSignals(want []string) []string {
	deadline := time.Now().Add(waitForTestStep)
	for time.Now().Before(deadline) && !slices.Equal(s.signals(), want) {
		time.Sleep(10 * time.Millisecond)
	}
	return s.signals()
}

// signalArrivedAt returns the arrival of the first signal request with the name.
func (s *testServer) signalArrivedAt(name string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, arrival := range s.signalAt {
		if arrival.name == name {
			return arrival.at, true
		}
	}
	return time.Time{}, false
}

// execAnsweredAt returns the time of the answer to the exec request of the line.
func (s *testServer) execAnsweredAt(line string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.execAt[line]
	return at, ok
}

// globalRequestTypes returns the types of the global requests in their order.
func (s *testServer) globalRequestTypes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requestTypes)
}

// refusedSessions returns the number of the session channels refused over the limit.
func (s *testServer) refusedSessions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused
}

// limitSessions limits the sessions of a connection to n as MaxSessions of sshd does,
// and makes the server handle the close of a channel by the client only at the next
// global request, so a client that frees its place earlier is refused at once.
func (s *testServer) limitSessions(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limit, s.lazyClose = n, true
}

// authMethods returns the auth methods that the clients have tried, without none and
// without repeats in a row.
func (s *testServer) authMethods() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.auth)
}

// offeredKeys returns the SHA256 fingerprints of the offered public keys in their order.
func (s *testServer) offeredKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.offered)
}

// askedSessions returns the number of the session channels that the clients have asked
// for.
func (s *testServer) askedSessions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions
}

// endedPrograms returns the number of the programs that have ended.
func (s *testServer) endedPrograms() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended
}

// closedChannels returns the number of the session channels that the server has closed
// after the output.
func (s *testServer) closedChannels() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// holdOpen keeps the answers to the session channels until the returned release.
func (s *testServer) holdOpen() func() {
	return s.hold(&s.openGate)
}

// holdExec keeps the answers to the exec requests until the returned release.
func (s *testServer) holdExec() func() {
	return s.hold(&s.execGate)
}

// holdSignal keeps the signals to the programs until the returned release.
func (s *testServer) holdSignal() func() {
	return s.hold(&s.signalGate)
}

// hold opens the gate and returns its release.
func (s *testServer) hold(gate *chan struct{}) func() {
	held := make(chan struct{})
	s.mu.Lock()
	*gate = held
	s.mu.Unlock()
	return sync.OnceFunc(func() {
		s.mu.Lock()
		*gate = nil
		s.mu.Unlock()
		close(held)
	})
}

// pass waits while the gate is held.
func (s *testServer) pass(gate *chan struct{}) {
	s.mu.Lock()
	held := *gate
	s.mu.Unlock()
	if held != nil {
		<-held
	}
}

// connections returns the number of the accepted connections.
func (s *testServer) connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

// cutConnections ends the sending of all the connections without the close of the
// channels. The reading goes on, so the data that the server has sent is not lost to a
// reset of the connection.
func (s *testServer) cutConnections() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, conn := range s.conns {
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
	}
}

// drop closes all the connections of the server.
func (s *testServer) drop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, conn := range s.conns {
		_ = conn.Close()
	}
}

// accept serves the connections until the listener is closed.
func (s *testServer) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns = append(s.conns, conn)
		s.mu.Unlock()
		s.wg.Add(1)
		go s.serve(conn)
	}
}

// serve makes the handshake and serves the channels of one connection.
func (s *testServer) serve(conn net.Conn) {
	defer s.wg.Done()
	sconn, chans, reqs, err := ssh.NewServerConn(conn, s.config)
	if err != nil {
		_ = conn.Close()
		return
	}
	defer func() { _ = sconn.Close() }()
	state := &connState{}
	s.wg.Add(1)
	go s.globalRequests(reqs, state)
	for newChannel := range chans {
		switch newChannel.ChannelType() {
		case "session":
			if !s.admit(state) {
				_ = newChannel.Reject(ssh.ResourceShortage, "open failed")
				continue
			}
			s.wg.Add(1)
			go s.session(newChannel, state)
		case "direct-tcpip":
			s.wg.Add(1)
			go s.directTCPIP(newChannel)
		default:
			_ = newChannel.Reject(ssh.UnknownChannelType, "unknown channel type")
		}
	}
}

// admit counts a new session of the connection and tells whether it is within the limit.
func (s *testServer) admit(state *connState) bool {
	s.mu.Lock()
	limit := s.limit
	s.mu.Unlock()
	state.mu.Lock()
	defer state.mu.Unlock()
	if limit > 0 && state.active >= limit {
		s.mu.Lock()
		s.refused++
		s.mu.Unlock()
		return false
	}
	state.active++
	return true
}

// closedByClient counts the close of a channel by the client: at once, or at the next
// barrier of the connection with lazyClose.
func (s *testServer) closedByClient(state *connState) {
	s.mu.Lock()
	lazy := s.lazyClose
	s.mu.Unlock()
	state.mu.Lock()
	defer state.mu.Unlock()
	if lazy {
		state.pending++
	} else {
		state.active--
	}
}

// forward passes the requests of a session channel on to the returned channel, which is
// closed after the last of them. Each probe makes it take the requests and the close that
// the connection has dispatched before the probe.
func (s *testServer) forward(
	state *connState, requests <-chan *ssh.Request,
) <-chan *ssh.Request {
	forwarded := make(chan *ssh.Request, 64)
	p := &pump{probe: make(chan chan struct{}), gone: make(chan struct{})}
	state.mu.Lock()
	state.pumps = append(state.pumps, p)
	state.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(p.gone)
		defer close(forwarded)
		for open := true; open; {
			select {
			case req, ok := <-requests:
				if !ok {
					open = false
					break
				}
				forwarded <- req
			case ack := <-p.probe:
				for drained := false; open && !drained; {
					select {
					case req, ok := <-requests:
						if ok {
							forwarded <- req
						}
						open = ok
					default:
						drained = true
					}
				}
				if !open {
					s.closedByClient(state)
					close(ack)
					return
				}
				close(ack)
			}
		}
		s.closedByClient(state)
	}()
	return forwarded
}

// barrier makes the server handle everything that the client has sent before, as sshd
// does in the order of the packets, before it answers a global request.
func (s *testServer) barrier(state *connState) {
	state.mu.Lock()
	pumps := slices.Clone(state.pumps)
	state.mu.Unlock()
	for _, p := range pumps {
		ack := make(chan struct{})
		select {
		case p.probe <- ack:
			<-ack
		case <-p.gone:
		}
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.active -= state.pending
	state.pending = 0
}

// globalRequests answers the keepalive requests with a failure as OpenSSH does, after
// replyDelay, or keeps them without an answer when the server is silent. The answer
// comes after the close of the channels that the client has closed before the request.
func (s *testServer) globalRequests(reqs <-chan *ssh.Request, state *connState) {
	defer s.wg.Done()
	for req := range reqs {
		s.mu.Lock()
		s.requestTypes = append(s.requestTypes, req.Type)
		s.mu.Unlock()
		s.barrier(state)
		if delay := time.Duration(s.replyDelay.Load()); delay > 0 {
			time.Sleep(delay)
		}
		if !s.silent.Load() && req.WantReply {
			_ = req.Reply(false, nil)
		}
	}
}

// session serves one session: the exec request runs sh -c, the signal request goes to
// the process group, the close of the channel kills the group.
func (s *testServer) session(newChannel ssh.NewChannel, state *connState) {
	defer s.wg.Done()
	s.mu.Lock()
	s.sessions++
	s.mu.Unlock()
	s.pass(&s.openGate)
	ch, requests, err := newChannel.Accept()
	if err != nil {
		s.closedByClient(state)
		return
	}
	defer func() { _ = ch.Close() }()
	var cmd *exec.Cmd
	exited := make(chan struct{})
	for req := range s.forward(state, requests) {
		ok := false
		switch req.Type {
		case "exec":
			var payload struct{ Command string }
			if cmd == nil && ssh.Unmarshal(req.Payload, &payload) == nil {
				s.pass(&s.execGate)
				// The answer goes before the start: a quick program would close the
				// channel before it.
				// The time goes before the answer: the client starts its timers after it.
				s.mu.Lock()
				if s.execAt == nil {
					s.execAt = map[string]time.Time{}
				}
				s.execAt[payload.Command] = time.Now()
				s.mu.Unlock()
				if req.WantReply {
					_ = req.Reply(true, nil)
				}
				cmd = s.start(ch, payload.Command, exited)
				continue
			}
		case "signal":
			var payload struct{ Signal string }
			if ssh.Unmarshal(req.Payload, &payload) == nil {
				s.mu.Lock()
				s.signalAt = append(s.signalAt, signalArrival{
					name: payload.Signal, at: time.Now(),
				})
				s.mu.Unlock()
				s.pass(&s.signalGate)
				s.mu.Lock()
				s.signal = append(s.signal, payload.Signal)
				s.mu.Unlock()
				signal := map[string]syscall.Signal{
					"TERM": syscall.SIGTERM,
					"KILL": syscall.SIGKILL,
				}[payload.Signal]
				ok = signal != 0 && cmd != nil && kill(cmd, exited, signal)
			}
		}
		if req.WantReply {
			_ = req.Reply(ok, nil)
		}
	}
	if cmd != nil {
		// The group goes also after the end of the program: a background child may hold
		// the output.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-exited
	}
}

// kill sends the signal to the process group of cmd unless the process has exited.
func kill(cmd *exec.Cmd, exited <-chan struct{}, signal syscall.Signal) bool {
	select {
	case <-exited:
		return false
	default:
		return syscall.Kill(-cmd.Process.Pid, signal) == nil
	}
}

// start runs the command line with sh -c in its own process group. As sshd does, it
// sends the exit status or signal at the end of the program and closes the channel when
// the output is closed, so a background child that holds the output keeps the channel
// open after the exit status. When the start fails, it sends the exit status 127, closes
// the channel and returns nil. The lines of the transport are simple commands, so exec
// makes the program the process that the server waits for, as bash does by itself; dash
// would report a program killed by a signal as 128+N.
func (s *testServer) start(ch ssh.Channel, line string, done chan<- struct{}) *exec.Cmd {
	cmd := exec.Command("sh", "-c", "exec "+line)
	cmd.Dir = s.dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		failStart(ch)
		return nil
	}
	// The output goes through the pipes of files, so cmd.Wait does not wait for it.
	var output sync.WaitGroup
	var readers []*os.File
	for _, w := range []io.Writer{ch, ch.Stderr()} {
		reader, writer, err := os.Pipe()
		if err != nil {
			for _, reader := range readers {
				_ = reader.Close()
			}
			failStart(ch)
			return nil
		}
		defer func() { _ = writer.Close() }()
		readers = append(readers, reader)
		if cmd.Stdout == nil {
			cmd.Stdout = writer
		} else {
			cmd.Stderr = writer
		}
		output.Go(func() {
			_, _ = io.Copy(w, reader)
		})
	}
	record := &syncBuffer{}
	s.mu.Lock()
	s.lines = append(s.lines, line)
	s.stdin = append(s.stdin, record)
	s.mu.Unlock()
	if err := cmd.Start(); err != nil {
		for _, reader := range readers {
			_ = reader.Close()
		}
		failStart(ch)
		return nil
	}
	go func() {
		_, _ = io.Copy(stdin, io.TeeReader(ch, record))
		_ = stdin.Close()
	}()
	go func() {
		name, payload := exitRequest(cmd.Wait())
		close(done)
		s.mu.Lock()
		s.ended++
		s.mu.Unlock()
		_, _ = ch.SendRequest(name, false, payload)
		output.Wait()
		for _, reader := range readers {
			_ = reader.Close()
		}
		if s.dropAtExit.Load() {
			s.cutConnections()
			return
		}
		_ = ch.Close()
		s.mu.Lock()
		s.closed++
		s.mu.Unlock()
	}()
	return cmd
}

// failStart reports the exit status 127 of a program that has not started.
func failStart(ch ssh.Channel) {
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{
		Status: 127,
	}))
	_ = ch.Close()
}

// exitRequest returns the exit-status or exit-signal request of the result of a process.
func exitRequest(err error) (string, []byte) {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return "exit-status", ssh.Marshal(struct{ Status uint32 }{})
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	if ok && status.Signaled() {
		name := map[syscall.Signal]string{
			syscall.SIGTERM: "TERM",
			syscall.SIGKILL: "KILL",
		}[status.Signal()]
		if name == "" {
			name = "HUP"
		}
		return "exit-signal", ssh.Marshal(struct {
			Signal     string
			CoreDumped bool
			Error      string
			Lang       string
		}{Signal: name})
	}
	return "exit-status", ssh.Marshal(struct{ Status uint32 }{
		Status: uint32(exitErr.ExitCode() & 0xff),
	})
}

// directTCPIP connects to the address of a direct-tcpip channel and copies the data in
// both directions.
func (s *testServer) directTCPIP(newChannel ssh.NewChannel) {
	defer s.wg.Done()
	var payload struct {
		Host     string
		Port     uint32
		OrigHost string
		OrigPort uint32
	}
	if err := ssh.Unmarshal(newChannel.ExtraData(), &payload); err != nil {
		_ = newChannel.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	address := net.JoinHostPort(payload.Host, strconv.FormatUint(uint64(payload.Port), 10))
	conn, err := net.Dial("tcp", address)
	if err != nil {
		_ = newChannel.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	defer func() { _ = conn.Close() }()
	ch, reqs, err := newChannel.Accept()
	if err != nil {
		return
	}
	defer func() { _ = ch.Close() }()
	go ssh.DiscardRequests(reqs)
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(ch, conn)
		_ = ch.CloseWrite()
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(conn, ch)
		_ = conn.(*net.TCPConn).CloseWrite()
		done <- struct{}{}
	}()
	<-done
	<-done
}

// newEd25519Key generates an ed25519 key.
func newEd25519Key(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// newECDSAKey generates an ECDSA P-256 key.
func newECDSAKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// newRSAKey generates an RSA key of 2048 bits.
func newRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// newSigner returns the signer of a private key.
func newSigner(t *testing.T, key any) ssh.Signer {
	t.Helper()
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// privateKeyPEM returns the key in the OpenSSH format, encrypted with a non-empty
// passphrase.
func privateKeyPEM(t *testing.T, key ed25519.PrivateKey, passphrase string) string {
	t.Helper()
	var block *pem.Block
	var err error
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(key, "")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(key, "", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(block))
}

// knownHostsLine returns the known_hosts line of the key for host:port.
func knownHostsLine(addr string, key ssh.PublicKey) string {
	return knownhosts.Line([]string{knownhosts.Normalize(addr)}, key)
}

// writeKnownHosts writes the lines to a new known_hosts file and returns its path.
func writeKnownHosts(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "known_hosts")
	var content string
	if len(lines) > 0 {
		content = strings.Join(lines, "\n") + "\n"
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// startAgent serves an agent with the keys on a unix socket and returns its path. The
// socket lies in a short directory: t.TempDir may exceed the limit of the socket path.
func startAgent(t *testing.T, keys ...ed25519.PrivateKey) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "agent")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	keyring := agent.NewKeyring()
	for _, key := range keys {
		if err := keyring.Add(agent.AddedKey{PrivateKey: key}); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = agent.ServeAgent(keyring, conn)
				_ = conn.Close()
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		wg.Wait()
	})
	return path
}

// startSilentAgent serves a unix socket that accepts the connections and never answers,
// and returns its path and a channel that gets an element for each connection.
func startSilentAgent(t *testing.T) (string, <-chan struct{}) {
	t.Helper()
	dir, err := os.MkdirTemp("", "agent")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan struct{}, 16)
	var mu sync.Mutex
	var conns []net.Conn
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
			select {
			case accepted <- struct{}{}:
			default:
			}
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	return path, accepted
}

// newTestSSH returns the transport of the target with the password of the test server,
// a debug logger and opts, and closes it at the end of the test.
func newTestSSH(t *testing.T, target config.TargetSettings, opts ...SSHOption) (
	*SSH, *syncBuffer,
) {
	t.Helper()
	logs := &syncBuffer{}
	handler := slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})
	logger := slog.New(handler)
	all := append([]SSHOption{
		WithTarget(target),
		WithResolver(mapResolver{passwordRef: testPassword}),
		WithLogger(logger),
	}, opts...)
	s, err := NewSSH(all...)
	if err != nil {
		t.Fatalf("NewSSH() error = %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, logs
}

// setKeepaliveInterval shortens keepaliveInterval for one test; NewSSH reads it.
func setKeepaliveInterval(t *testing.T, d time.Duration) {
	t.Helper()
	saved := keepaliveInterval
	keepaliveInterval = d
	t.Cleanup(func() { keepaliveInterval = saved })
}

// onFirstWrite is a writer that calls f once at the first write and discards the data.
type onFirstWrite struct {
	once sync.Once
	f    func()
}

// Write calls f on the first call.
func (w *onFirstWrite) Write(p []byte) (int, error) {
	w.once.Do(w.f)
	return len(p), nil
}

// splitNUL splits the output of printArgs into the arguments.
func splitNUL(out string) []string {
	if out == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
}

// rawServer accepts TCP connections without ssh: it counts them and closes them at once
// or keeps them silent until the end of the test.
type rawServer struct {
	listener net.Listener
	accepted chan struct{} // gets an element for each connection while it has room
	count    atomic.Int32
}

// newRawServer starts the server on 127.0.0.1.
func newRawServer(t *testing.T, closeAtOnce bool) *rawServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &rawServer{listener: listener, accepted: make(chan struct{}, 16)}
	var mu sync.Mutex
	var conns []net.Conn
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			r.count.Add(1)
			if closeAtOnce {
				_ = conn.Close()
			} else {
				mu.Lock()
				conns = append(conns, conn)
				mu.Unlock()
			}
			select {
			case r.accepted <- struct{}{}:
			default:
			}
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	return r
}

// target returns the settings of a target at the server with the password method, an
// empty known_hosts and the timeout.
func (r *rawServer) target(t *testing.T, timeout time.Duration) config.TargetSettings {
	t.Helper()
	return config.TargetSettings{
		Name:           "test",
		Transport:      KindSSH,
		Host:           "127.0.0.1",
		Port:           r.listener.Addr().(*net.TCPAddr).Port,
		User:           testUser,
		Auth:           []string{"password"},
		Password:       passwordRef,
		KnownHosts:     writeKnownHosts(t),
		ConnectTimeout: config.Duration(timeout),
	}
}
