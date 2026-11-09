package debugserver

import (
	"context"
	"io"
	"net"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"
)

// The device's debugserver, behind its debug proxy: it answers the GDB remote protocol at
// once, with no handshake before it (debugserver 1700.2 on iPhone18,2, iOS 27.0.1 24A446:
// QStartNoAckMode answers +$OK#9a as the first bytes). The older name is the one
// pymobiledevice3 dials; iOS 27 lists both and they answer alike.
const (
	ServiceName      = "com.apple.internal.dt.remote.debugproxy"
	serviceNameNewer = "com.apple.coredevice.debugserverproxy"
)

// DialProxy connects to the device's debugserver.
func DialProxy(ctx context.Context, device *coredevice.Device) (net.Conn, error) {
	name := ServiceName
	if !device.HasService(name) {
		name = serviceNameNewer
	}
	if !device.HasService(name) {
		return nil, E.New("debugserver: the device offers no debug proxy; its developer disk image may not be mounted")
	}
	return device.DialService(ctx, name)
}

// Bridge listens on a loopback port of this computer and passes each connection to the
// device's debugserver, so a debugger here, such as LLDB's `process connect
// connect://127.0.0.1:PORT`, can debug a process on the device. Each connection gets a
// debugserver of its own.
type Bridge struct {
	listener net.Listener
	dial     func(ctx context.Context) (net.Conn, error)
	// Tap, when set before Serve, sees what passes: toDevice tells the direction.
	Tap func(toDevice bool, data []byte)

	access   sync.Mutex
	sessions map[net.Conn]struct{}
	closed   bool
}

// Listen opens a bridge on a free loopback port.
func Listen(dial func(ctx context.Context) (net.Conn, error)) (*Bridge, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, E.Cause(err, "debugserver: listen for a debugger")
	}
	return &Bridge{listener: listener, dial: dial, sessions: make(map[net.Conn]struct{})}, nil
}

// Port is the loopback port a debugger connects to.
func (b *Bridge) Port() int {
	return b.listener.Addr().(*net.TCPAddr).Port
}

// Serve passes connections on until the bridge closes or ctx ends.
func (b *Bridge) Serve(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() { b.Close() })
	defer stop()
	for {
		local, err := b.listener.Accept()
		if err != nil {
			if b.isClosed() {
				return nil
			}
			return err
		}
		go b.pass(ctx, local)
	}
}

func (b *Bridge) isClosed() bool {
	b.access.Lock()
	defer b.access.Unlock()
	return b.closed
}

func (b *Bridge) pass(ctx context.Context, local net.Conn) {
	defer local.Close()
	dialContext, cancel := context.WithTimeout(ctx, 20*time.Second)
	remote, err := b.dial(dialContext)
	cancel()
	if err != nil {
		return
	}
	defer remote.Close()
	b.access.Lock()
	if b.closed {
		b.access.Unlock()
		return
	}
	b.sessions[local], b.sessions[remote] = struct{}{}, struct{}{}
	b.access.Unlock()
	defer func() {
		b.access.Lock()
		delete(b.sessions, local)
		delete(b.sessions, remote)
		b.access.Unlock()
	}()
	if tcp, ok := local.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
	}
	done := make(chan struct{}, 2)
	go func() {
		b.copy(remote, local, true)
		remote.Close()
		done <- struct{}{}
	}()
	go func() {
		b.copy(local, remote, false)
		local.Close()
		done <- struct{}{}
	}()
	<-done
	<-done
}

func (b *Bridge) copy(to io.Writer, from io.Reader, toDevice bool) {
	buffer := make([]byte, 64<<10)
	for {
		n, err := from.Read(buffer)
		if n > 0 {
			if b.Tap != nil {
				b.Tap(toDevice, buffer[:n])
			}
			if _, writeErr := to.Write(buffer[:n]); writeErr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// Close stops listening and ends the sessions under way.
func (b *Bridge) Close() error {
	b.access.Lock()
	b.closed = true
	sessions := make([]net.Conn, 0, len(b.sessions))
	for conn := range b.sessions {
		sessions = append(sessions, conn)
	}
	b.access.Unlock()
	for _, conn := range sessions {
		conn.Close()
	}
	return b.listener.Close()
}
