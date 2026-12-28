package api

import (
	"bufio"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/swipt-automation/swipt/internal/lldb"
)

// sniffListener hands the connections of editors that speak the Debug Adapter Protocol to
// their own server, and every other to the web server it listens for. A message of that
// protocol starts with a header, which no request of HTTP does: a page in a browser, which
// can send what it likes to a port of this computer but a request line first, is never taken
// for an editor.
type sniffListener struct {
	net.Listener
	editor func(net.Conn)

	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
	err   error
}

func newSniffListener(listener net.Listener, editor func(net.Conn)) *sniffListener {
	l := &sniffListener{Listener: listener, editor: editor, conns: make(chan net.Conn), done: make(chan struct{})}
	go l.accept()
	return l
}

func (l *sniffListener) accept() {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			var failure net.Error
			if errors.As(err, &failure) && failure.Timeout() {
				continue
			}
			l.finish(err)
			return
		}
		go l.sort(conn)
	}
}

func (l *sniffListener) finish(err error) {
	l.once.Do(func() {
		l.err = err
		close(l.done)
	})
}

// sort looks at the first bytes of a connection, which the web server gets back with it.
func (l *sniffListener) sort(conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(headerTimeout))
	reader := bufio.NewReader(conn)
	first, err := reader.Peek(1)
	isEditor := false
	if err == nil && first[0] == lldb.Preamble[0] {
		if start, err := reader.Peek(len(lldb.Preamble)); err == nil {
			isEditor = string(start) == lldb.Preamble
		}
	}
	if err != nil && reader.Buffered() == 0 {
		_ = conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	sorted := &sniffedConn{Conn: conn, reader: reader}
	if isEditor {
		if !loopbackConn(conn) {
			_ = conn.Close()
			return
		}
		l.editor(sorted)
		return
	}
	select {
	case l.conns <- sorted:
	case <-l.done:
		_ = conn.Close()
	}
}

func (l *sniffListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, l.err
	}
}

func (l *sniffListener) Close() error {
	err := l.Listener.Close()
	l.finish(net.ErrClosed)
	return err
}

// loopbackConn tells whether both ends of a connection are this computer's.
func loopbackConn(conn net.Conn) bool {
	for _, address := range []net.Addr{conn.LocalAddr(), conn.RemoteAddr()} {
		tcp, isTCP := address.(*net.TCPAddr)
		if !isTCP || !tcp.IP.IsLoopback() {
			return false
		}
	}
	return true
}

type sniffedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *sniffedConn) Read(p []byte) (int, error) {
	return c.reader.Read(p)
}
