package apps

import (
	"context"
	"io"
	"net"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"

	"github.com/google/uuid"
)

const stdioService = "com.apple.coredevice.openstdiosocket"

// Stdio is a socket the device names with an identifier: a process launched with that
// identifier as its standard streams writes its standard output and error to the socket,
// merged, and reads its standard input from it. The device speaks raw bytes on it, no XPC:
// it sends the 16 bytes of the identifier first, and closes the socket when the process
// ends (pymobiledevice3 eed1fde, pymobiledevice3/remote/core_device/open_stdio_socket.py:48-50;
// go-ios 63c0d57, ios/openstdio/service.go:33-47). The streams go through a pseudoterminal,
// so lines end in CR LF.
type Stdio struct {
	ID   uuid.UUID
	conn net.Conn
}

// OpenStdio opens a socket for the standard streams of a process to launch.
func OpenStdio(ctx context.Context, device *coredevice.Device) (*Stdio, error) {
	if !device.HasService(stdioService) {
		return nil, E.New("apps: the device offers no standard stream socket; its developer disk image may not be mounted")
	}
	conn, err := device.DialService(ctx, stdioService)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	var identifier [16]byte
	_, err = io.ReadFull(conn, identifier[:])
	if !stop() && err != nil {
		err = context.Cause(ctx)
	}
	if err != nil {
		conn.Close()
		return nil, E.Cause(err, "apps: read the standard stream socket's identifier")
	}
	return &Stdio{ID: uuid.UUID(identifier), conn: conn}, nil
}

// Read reads what the process wrote; it answers io.EOF once the process has ended.
func (s *Stdio) Read(p []byte) (int, error) {
	return s.conn.Read(p)
}

// Write feeds the process's standard input.
func (s *Stdio) Write(p []byte) (int, error) {
	return s.conn.Write(p)
}

func (s *Stdio) Close() error {
	return s.conn.Close()
}
