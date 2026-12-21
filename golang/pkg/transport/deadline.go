// cspell:ignore pgx

// Package transport is documented in transport.go.
package transport

import (
	"net"
	"os"
	"slices"
	"sync"
	"time"
)

// readAheadSize is the size of one read of the reading ahead of DeadlineConn.
const readAheadSize = 32 * 1024

// DeadlineConn is a net.Conn that passes deadlines to a connection that takes them and
// keeps them itself for a connection that refuses them, such as a channel of ssh. The
// first call finds out which one Conn is by setting the zero deadline.
//
// For a connection that refuses deadlines, a goroutine reads from it ahead, so a Read
// waits for the data until the read deadline, then fails with a timeout error and leaves
// the connection open, as on a connection with deadlines: the driver of MongoDB checks
// an idle connection with such a read. After the read deadline a Read fails at once,
// even with data read ahead, and a Read into an empty buffer returns at once. A write
// deadline that has come, whether its timer has run or not, fails the next Write with a
// timeout error until it is moved or reset, and the connection stays open.
// A Write that is blocked when its deadline comes is ended by closing the connection,
// and every Read or Write that fails after that returns a timeout error as well, so that
// a client such as pgx or the driver of MongoDB reports the cancellation of its context.
// The write deadline is checked and the connection is closed under one lock, so a
// deadline that was reset or moved never closes it afterwards. Conn must be set.
type DeadlineConn struct {
	net.Conn
	once sync.Once
	// keep tells that Conn refuses deadlines and the fields below keep them.
	keep bool
	// chunks hands the reads of the reading ahead to Read; done closes with Close.
	chunks chan chunk
	done   chan struct{}

	// readMu serializes the Reads, which own rest, the unread part of the last chunk,
	// and err, the error that ended the reading ahead.
	readMu sync.Mutex
	rest   []byte
	err    error

	mu sync.Mutex
	// readDeadline is the read deadline; readMoved closes when it changes.
	readDeadline time.Time
	readMoved    chan struct{}
	write        writeDeadline
	expired      bool
	closed       bool
}

// chunk is the result of one read of the reading ahead.
type chunk struct {
	data []byte
	err  error
}

// writeDeadline is the kept write deadline: its time, its timer, the number that tells a
// stale call of the timer from the current one, whether the deadline has come and the
// number of the Writes under way.
type writeDeadline struct {
	deadline time.Time
	timer    *time.Timer
	n        uint64
	passed   bool
	active   int
}

// init finds out once whether Conn takes deadlines and, when it refuses them, starts
// the reading ahead.
func (c *DeadlineConn) init() {
	c.once.Do(func() {
		if c.Conn.SetDeadline(time.Time{}) == nil {
			return
		}
		c.keep = true
		c.chunks = make(chan chunk)
		c.done = make(chan struct{})
		c.readMoved = make(chan struct{})
		go c.readAhead()
	})
}

// readAhead reads from Conn and hands every read to Read until an error or Close.
func (c *DeadlineConn) readAhead() {
	buf := make([]byte, readAheadSize)
	for {
		n, err := c.Conn.Read(buf)
		select {
		case c.chunks <- chunk{data: slices.Clone(buf[:n]), err: err}:
		case <-c.done:
			return
		}
		if err != nil {
			return
		}
	}
}

// Read reads from Conn or, when Conn refuses deadlines, from the reading ahead until
// the read deadline.
func (c *DeadlineConn) Read(b []byte) (int, error) {
	c.init()
	if !c.keep {
		return c.Conn.Read(b)
	}
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if len(b) == 0 {
		return 0, nil
	}
	for len(c.rest) == 0 && c.err == nil {
		if err := c.next(); err != nil {
			return 0, err
		}
	}
	// The deadline may come while next waits and the data comes with it.
	if c.readPassed() {
		return 0, timeoutError("read")
	}
	if len(c.rest) == 0 {
		return 0, c.timeout("read", c.err)
	}
	n := copy(b, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

// readPassed tells whether the read deadline has come.
func (c *DeadlineConn) readPassed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.readDeadline.IsZero() && !time.Now().Before(c.readDeadline)
}

// next waits for the next read of the reading ahead until the read deadline, its
// change or Close. The caller holds c.readMu.
func (c *DeadlineConn) next() error {
	c.mu.Lock()
	deadline, moved := c.readDeadline, c.readMoved
	c.mu.Unlock()
	var timeout <-chan time.Time
	if !deadline.IsZero() {
		left := time.Until(deadline)
		if left <= 0 {
			return timeoutError("read")
		}
		timer := time.NewTimer(left)
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case ch := <-c.chunks:
		c.rest, c.err = ch.data, ch.err
		return nil
	case <-timeout:
		return timeoutError("read")
	case <-moved:
		return nil
	case <-c.done:
		return net.ErrClosed
	}
}

// Write writes to Conn. When Conn refuses deadlines, a write deadline that has come
// fails it at once.
func (c *DeadlineConn) Write(b []byte) (int, error) {
	c.init()
	if !c.keep {
		return c.Conn.Write(b)
	}
	c.mu.Lock()
	d := &c.write
	if d.passed || (!d.deadline.IsZero() && !time.Now().Before(d.deadline)) {
		c.mu.Unlock()
		return 0, timeoutError("write")
	}
	c.write.active++
	c.mu.Unlock()
	n, err := c.Conn.Write(b)
	c.mu.Lock()
	c.write.active--
	c.mu.Unlock()
	return n, c.timeout("write", err)
}

// timeout replaces the error of op by a timeout error when a deadline closed Conn.
func (c *DeadlineConn) timeout(op string, err error) error {
	if err == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.expired {
		return err
	}
	return timeoutError(op)
}

// timeoutError is the error of op after its deadline, as on a connection with
// deadlines.
func timeoutError(op string) error {
	return &net.OpError{Op: op, Err: os.ErrDeadlineExceeded}
}

// SetDeadline sets the deadline of reads and writes.
func (c *DeadlineConn) SetDeadline(t time.Time) error {
	c.init()
	if !c.keep {
		return c.Conn.SetDeadline(t)
	}
	c.setRead(t)
	c.setWrite(t)
	return nil
}

// SetReadDeadline sets the deadline of reads.
func (c *DeadlineConn) SetReadDeadline(t time.Time) error {
	c.init()
	if !c.keep {
		return c.Conn.SetReadDeadline(t)
	}
	c.setRead(t)
	return nil
}

// SetWriteDeadline sets the deadline of writes.
func (c *DeadlineConn) SetWriteDeadline(t time.Time) error {
	c.init()
	if !c.keep {
		return c.Conn.SetWriteDeadline(t)
	}
	c.setWrite(t)
	return nil
}

// setRead keeps t as the read deadline and wakes a Read that waits.
func (c *DeadlineConn) setRead(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readDeadline = t
	close(c.readMoved)
	c.readMoved = make(chan struct{})
}

// setWrite keeps t as the write deadline: a time that has come takes effect at once, a
// later one by a timer, and the zero time stops the timer.
func (c *DeadlineConn) setWrite(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d := &c.write
	d.n++
	d.deadline = t
	d.passed = false
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	if t.IsZero() || c.closed {
		return
	}
	left := time.Until(t)
	if left <= 0 {
		c.come()
		return
	}
	n := d.n
	d.timer = time.AfterFunc(left, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if d.n == n {
			c.come()
		}
	})
}

// come marks the write deadline as come and closes Conn when a Write is under way,
// since only the closing ends it. The caller holds c.mu.
func (c *DeadlineConn) come() {
	c.write.passed = true
	if c.write.active > 0 {
		c.expired = true
		_ = c.Conn.Close()
	}
}

// Close stops the reading ahead and the timer and closes Conn.
func (c *DeadlineConn) Close() error {
	c.init()
	if c.keep {
		c.mu.Lock()
		if !c.closed {
			c.closed = true
			close(c.done)
		}
		c.write.n++
		if c.write.timer != nil {
			c.write.timer.Stop()
			c.write.timer = nil
		}
		c.mu.Unlock()
	}
	return c.Conn.Close()
}
