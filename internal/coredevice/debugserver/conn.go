package debugserver

import (
	"bufio"
	"context"
	"io"
	"net"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

// Conn exchanges packets with debugserver. A request is answered by one packet, except the
// ones that resume the process, which are answered when it stops, after any output packets.
type Conn struct {
	conn   net.Conn
	reader *bufio.Reader
	// acknowledged holds until QStartNoAckMode: each packet is then answered `+` before its
	// reply, and each reply is acknowledged in turn.
	acknowledged bool
	// access is held by the exchange under way. It is a channel so that waiting for it ends
	// with a context: while the process runs, the resume holds it until the process stops.
	access chan struct{}
	buffer []byte
	// owed counts the replies of requests that gave up waiting for them. debugserver still
	// sends them, and they are read and dropped before the next reply: left in the stream,
	// each later request was answered with the reply of the one before it.
	owed int
}

// NewConn wraps a connection to debugserver that has exchanged nothing yet.
func NewConn(conn net.Conn) *Conn {
	return &Conn{conn: conn, reader: bufio.NewReaderSize(conn, 64<<10), acknowledged: true, access: make(chan struct{}, 1)}
}

// lock waits for the exchange under way to end, for as long as ctx lasts.
func (c *Conn) lock(ctx context.Context) error {
	select {
	case c.access <- struct{}{}:
		return nil
	default:
	}
	select {
	case c.access <- struct{}{}:
		return nil
	case <-ctx.Done():
		return E.Cause(ctx.Err(), "debugserver: wait for the request before this one")
	}
}

func (c *Conn) unlock() {
	<-c.access
}

// Close ends the connection; a process debugserver launched or attached to is then killed or
// let go as debugserver decides, so Detach or Kill comes first.
func (c *Conn) Close() error {
	return c.conn.Close()
}

// watch closes the connection when ctx ends, which unblocks a read under way; the returned
// function stops watching and reports ctx's error when it ended the exchange.
func (c *Conn) watch(ctx context.Context) func(err error) error {
	// A context that ends just as the exchange does may run its function after the deadline
	// was taken off again, which would fail every later request at once: over is checked
	// under the lock the function sets the deadline under.
	var access sync.Mutex
	over := false
	stop := context.AfterFunc(ctx, func() {
		access.Lock()
		defer access.Unlock()
		if !over {
			_ = c.conn.SetDeadline(time.Now())
		}
	})
	return func(err error) error {
		fired := !stop()
		access.Lock()
		over = true
		access.Unlock()
		if fired {
			_ = c.conn.SetDeadline(time.Time{})
			if ctxErr := ctx.Err(); ctxErr != nil && err != nil {
				return ctxErr
			}
		}
		return err
	}
}

// Send writes one packet.
func (c *Conn) Send(payload string) error {
	c.buffer = appendPacket(c.buffer[:0], []byte(payload))
	_, err := c.conn.Write(c.buffer)
	return err
}

// Receive reads the next packet, acknowledging it while acknowledgements are on.
func (c *Conn) Receive() (string, error) {
	reply, _, err := c.receive()
	return reply, err
}

// receive is Receive, and tells whether a failed read had begun a packet: what is left of
// that packet is skipped by the next read, so its reply is not owed any more.
func (c *Conn) receive() (reply string, begun bool, err error) {
	payload, begun, err := readPacket(c.reader, c.acknowledged)
	if err != nil {
		return "", begun, err
	}
	if c.acknowledged {
		if _, err = c.conn.Write([]byte{acknowledge}); err != nil {
			return "", true, err
		}
	}
	return string(payload), true, nil
}

// settle reads and drops the replies owed to requests that gave up waiting.
func (c *Conn) settle() error {
	for c.owed > 0 {
		_, begun, err := c.receive()
		if err != nil {
			if begun {
				c.owed--
			}
			return E.Cause(err, "debugserver: read the reply to a request given up before")
		}
		c.owed--
	}
	return nil
}

// Request sends a packet and answers its reply, or the error an `E` reply reports.
func (c *Conn) Request(ctx context.Context, payload string) (reply string, err error) {
	if err = c.lock(ctx); err != nil {
		return "", err
	}
	defer c.unlock()
	if err = ctx.Err(); err != nil {
		return "", err
	}
	done := c.watch(ctx)
	defer func() { err = done(err) }()
	if err = c.settle(); err != nil {
		return "", err
	}
	if err = c.Send(payload); err != nil {
		return "", E.Cause(err, "debugserver: send ", requestName(payload))
	}
	var begun bool
	if reply, begun, err = c.receive(); err != nil {
		if !begun {
			c.owed++
		}
		return "", E.Cause(err, "debugserver: read the reply to ", requestName(payload))
	}
	if failure := replyError(payload, reply); failure != nil {
		return "", failure
	}
	return reply, nil
}

// Batch sends several packets at once and answers their replies in order: debugserver
// answers each in turn, so the round trips of a run of small requests become one. A reply
// that reports an error is answered as it is, for the caller to read.
func (c *Conn) Batch(ctx context.Context, payloads []string) (replies []string, err error) {
	if err = c.lock(ctx); err != nil {
		return nil, err
	}
	defer c.unlock()
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if c.acknowledged {
		return nil, E.New("debugserver: requests are batched once acknowledgements are off")
	}
	done := c.watch(ctx)
	defer func() { err = done(err) }()
	if err = c.settle(); err != nil {
		return nil, err
	}
	c.buffer = c.buffer[:0]
	for _, payload := range payloads {
		c.buffer = appendPacket(c.buffer, []byte(payload))
	}
	if _, err = c.conn.Write(c.buffer); err != nil {
		return nil, E.Cause(err, "debugserver: send ", len(payloads), " packets")
	}
	replies = make([]string, 0, len(payloads))
	for index, payload := range payloads {
		reply, begun, err := c.receive()
		if err != nil {
			c.owed += len(payloads) - index
			if begun {
				c.owed--
			}
			return nil, E.Cause(err, "debugserver: read the reply to ", requestName(payload))
		}
		replies = append(replies, reply)
	}
	return replies, nil
}

// expectOK is Request for the packets debugserver answers OK.
func (c *Conn) expectOK(ctx context.Context, payload string) error {
	reply, err := c.Request(ctx, payload)
	if err != nil {
		return err
	}
	if reply != "OK" {
		return E.New("debugserver: ", requestName(payload), " answered ", truncate(reply, 80))
	}
	return nil
}

// StartNoAckMode ends the acknowledgements, which a reliable connection does not need.
func (c *Conn) StartNoAckMode(ctx context.Context) error {
	if !c.acknowledged {
		return nil
	}
	if err := c.expectOK(ctx, "QStartNoAckMode"); err != nil {
		return err
	}
	c.acknowledged = false
	return nil
}

// Interrupt asks debugserver to stop the running process; the stop reply follows.
func (c *Conn) Interrupt() error {
	_, err := c.conn.Write([]byte{interruptByte})
	return err
}

// Release hands the connection on as it is, for a debugger to take over: what was read ahead
// comes first. The Conn must not be used after it.
func (c *Conn) Release() net.Conn {
	if c.reader.Buffered() == 0 {
		return c.conn
	}
	return &readAhead{Conn: c.conn, reader: io.MultiReader(io.LimitReader(c.reader, int64(c.reader.Buffered())), c.conn)}
}

type readAhead struct {
	net.Conn
	reader io.Reader
}

func (r *readAhead) Read(p []byte) (int, error) {
	return r.reader.Read(p)
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "…"
}
