package transport

import (
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"testing"
	"time"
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

// loopbackServer listens on a free port of loopback and runs serve for every accepted
// connection in its own goroutine. It returns the address; the listener and the
// connections close after the test.
func loopbackServer(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0") // DevSkim: ignore DS162092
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
			go serve(conn)
		}
	}()
	return ln.Addr().String()
}

// dialNoDeadlines returns a DeadlineConn over a connection to address that refuses
// deadlines; it closes after the test.
func dialNoDeadlines(t *testing.T, address string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := &DeadlineConn{Conn: noDeadlineConn{conn}}
	t.Cleanup(func() { _ = wrapped.Close() })
	return wrapped
}

// roundTrip writes a byte and reads it back.
func roundTrip(conn net.Conn) error {
	if _, err := conn.Write([]byte{'x'}); err != nil {
		return err
	}
	_, err := conn.Read(make([]byte, 1))
	return err
}

func TestDeadlineConn(t *testing.T) {
	echo := loopbackServer(t, func(conn net.Conn) { _, _ = io.Copy(conn, conn) })
	silent := loopbackServer(t, func(net.Conn) {})
	// pair sends two bytes in one write, so one read ahead gets both.
	pair := loopbackServer(t, func(conn net.Conn) {
		_, _ = conn.Write([]byte("xy"))
		_, _ = io.Copy(io.Discard, conn)
	})
	// later sends a byte when send gets a value.
	send := make(chan struct{}, 1)
	later := loopbackServer(t, func(conn net.Conn) {
		<-send
		_, _ = conn.Write([]byte{'x'})
		_, _ = io.Copy(io.Discard, conn)
	})

	t.Run("future deadline stops a blocked read", func(t *testing.T) {
		conn := dialNoDeadlines(t, silent)
		if err := conn.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
			t.Fatalf("SetDeadline() error = %v", err)
		}
		start := time.Now()
		_, err := conn.Read(make([]byte, 1))
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("Read() error = %v, want os.ErrDeadlineExceeded", err)
		}
		if d := time.Since(start); d < 50*time.Millisecond || d > 5*time.Second {
			t.Errorf("Read() ended after %v, want about 100ms", d)
		}
	})

	t.Run("reset deadline keeps the connection open", func(t *testing.T) {
		conn := dialNoDeadlines(t, echo)
		if err := conn.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
			t.Fatalf("SetDeadline() error = %v", err)
		}
		if err := conn.SetDeadline(time.Time{}); err != nil {
			t.Fatalf("SetDeadline(zero) error = %v", err)
		}
		time.Sleep(300 * time.Millisecond)
		if err := roundTrip(conn); err != nil {
			t.Errorf("Write and Read after the reset error = %v, want nil", err)
		}
	})

	t.Run("reset deadline never closes the connection later", func(t *testing.T) {
		const count = 300
		var wg sync.WaitGroup
		for i := range count {
			conn := dialNoDeadlines(t, echo)
			wg.Add(1)
			go func() {
				defer wg.Done()
				err := conn.SetDeadline(time.Now().Add(time.Millisecond))
				if err != nil {
					t.Errorf("SetDeadline() error = %v", err)
					return
				}
				time.Sleep(time.Duration(800+i%40*10) * time.Microsecond)
				if err := conn.SetDeadline(time.Time{}); err != nil {
					t.Errorf("SetDeadline(zero) error = %v", err)
					return
				}
				_, errBefore := conn.Write([]byte{'x'})
				time.Sleep(50 * time.Millisecond)
				_, errAfter := conn.Write([]byte{'x'})
				if errBefore == nil && errAfter != nil {
					t.Errorf("the connection was open after the reset and closed "+
						"later: Write() error = %v", errAfter)
				}
			}()
		}
		wg.Wait()
	})

	t.Run("read deadline that has come keeps the connection open", func(t *testing.T) {
		conn := dialNoDeadlines(t, echo)
		if err := conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			t.Fatalf("SetReadDeadline() error = %v", err)
		}
		_, err := conn.Read(make([]byte, 1))
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("Read() error = %v, want os.ErrDeadlineExceeded", err)
		}
		if err := conn.SetReadDeadline(time.Time{}); err != nil {
			t.Fatalf("SetReadDeadline(zero) error = %v", err)
		}
		if err := roundTrip(conn); err != nil {
			t.Errorf("Write and Read after the timeout error = %v, want nil", err)
		}
	})

	t.Run("deadline that comes while idle keeps the connection open", func(t *testing.T) {
		conn := dialNoDeadlines(t, echo)
		if err := conn.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			t.Fatalf("SetDeadline() error = %v", err)
		}
		time.Sleep(200 * time.Millisecond)
		_, errWrite := conn.Write([]byte{'x'})
		_, errRead := conn.Read(make([]byte, 1))
		if !errors.Is(errWrite, os.ErrDeadlineExceeded) ||
			!errors.Is(errRead, os.ErrDeadlineExceeded) {
			t.Errorf("Write() and Read() errors = %v, %v, want os.ErrDeadlineExceeded",
				errWrite, errRead)
		}
		if err := conn.SetDeadline(time.Time{}); err != nil {
			t.Fatalf("SetDeadline(zero) error = %v", err)
		}
		if err := roundTrip(conn); err != nil {
			t.Errorf("Write and Read after the reset error = %v, want nil", err)
		}
	})

	t.Run("close ends a blocked read", func(t *testing.T) {
		conn := dialNoDeadlines(t, silent)
		errs := make(chan error, 1)
		go func() {
			_, err := conn.Read(make([]byte, 1))
			errs <- err
		}()
		time.Sleep(50 * time.Millisecond)
		if err := conn.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
		select {
		case err := <-errs:
			if err == nil {
				t.Error("Read() after Close error = nil, want an error")
			}
		case <-time.After(5 * time.Second):
			t.Error("Read() still blocked 5s after Close")
		}
	})

	t.Run("read deadline that has come stops the data read ahead", func(t *testing.T) {
		conn := dialNoDeadlines(t, pair)
		if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
			t.Fatalf("Read() of the first byte error = %v", err)
		}
		if err := conn.SetReadDeadline(time.Now().Add(-time.Second)); err != nil {
			t.Fatalf("SetReadDeadline() error = %v", err)
		}
		_, err := conn.Read(make([]byte, 1))
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("Read() after the deadline error = %v, want os.ErrDeadlineExceeded",
				err)
		}
		if err := conn.SetReadDeadline(time.Time{}); err != nil {
			t.Fatalf("SetReadDeadline(zero) error = %v", err)
		}
		buf := make([]byte, 1)
		if _, err := io.ReadFull(conn, buf); err != nil || buf[0] != 'y' {
			t.Errorf("Read() after the reset = %q, %v, want y", buf, err)
		}
	})

	t.Run("read deadline that comes while the data comes stops it", func(t *testing.T) {
		conn := dialNoDeadlines(t, later)
		if err := conn.SetReadDeadline(time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("SetReadDeadline() error = %v", err)
		}
		errs := make(chan error, 1)
		go func() {
			_, err := conn.Read(make([]byte, 1))
			errs <- err
		}()
		// Once the Read waits, its deadline moves to the past without waking it, as if
		// the time of the deadline came together with the data.
		time.Sleep(50 * time.Millisecond)
		dc := conn.(*DeadlineConn)
		dc.mu.Lock()
		dc.readDeadline = time.Now().Add(-time.Second)
		dc.mu.Unlock()
		send <- struct{}{}
		select {
		case err := <-errs:
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("Read() error = %v, want os.ErrDeadlineExceeded", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Read() still blocked after 5s")
		}
		if err := conn.SetReadDeadline(time.Time{}); err != nil {
			t.Fatalf("SetReadDeadline(zero) error = %v", err)
		}
		buf := make([]byte, 1)
		if _, err := io.ReadFull(conn, buf); err != nil || buf[0] != 'x' {
			t.Errorf("Read() after the reset = %q, %v, want x", buf, err)
		}
	})

	t.Run("read into an empty buffer returns at once", func(t *testing.T) {
		conn := dialNoDeadlines(t, silent)
		errs := make(chan error, 1)
		go func() {
			_, err := conn.Read(nil)
			errs <- err
		}()
		select {
		case err := <-errs:
			if err != nil {
				t.Errorf("Read(nil) error = %v, want nil", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Read(nil) still blocked after 5s")
		}
	})

	t.Run("write deadline that has come before its timer fails Write", func(t *testing.T) {
		conn := dialNoDeadlines(t, echo)
		if err := conn.SetWriteDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
			t.Fatalf("SetWriteDeadline() error = %v", err)
		}
		// The timer is stopped as if it ran late under load, so only the time of the
		// deadline tells that it has come.
		dc := conn.(*DeadlineConn)
		dc.mu.Lock()
		dc.write.timer.Stop()
		dc.mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		_, err := conn.Write([]byte{'x'})
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("Write() after the deadline error = %v, want os.ErrDeadlineExceeded",
				err)
		}
	})

	t.Run("connection that takes deadlines gets them", func(t *testing.T) {
		raw, err := net.Dial("tcp", echo)
		if err != nil {
			t.Fatal(err)
		}
		conn := &DeadlineConn{Conn: raw}
		t.Cleanup(func() { _ = conn.Close() })
		if err := conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			t.Fatalf("SetReadDeadline() error = %v", err)
		}
		_, err = conn.Read(make([]byte, 1))
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("Read() error = %v, want os.ErrDeadlineExceeded", err)
		}
		if err := conn.SetReadDeadline(time.Time{}); err != nil {
			t.Fatalf("SetReadDeadline(zero) error = %v", err)
		}
		if err := roundTrip(conn); err != nil {
			t.Errorf("Write and Read after the timeout error = %v, want nil", err)
		}
	})
}
