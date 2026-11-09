// Package symbolfiles reads the files of the device's dyld shared cache, the one file that
// holds every system library, from the service a development environment copies them with
// to name the frames of system libraries.
package symbolfiles

import (
	"context"
	"fmt"
	"io"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/xpc"

	"github.com/google/uuid"
)

const serviceName = "com.apple.dt.remoteFetchSymbols"

// File is a file of the shared cache the service offers.
type File struct {
	// Path is where the file is on the device.
	Path string
	Size int64
	// transfer is the transfer the service announced the file with.
	transfer xpc.FileTransfer
}

// Symbols tells whether the file is the one that holds the names of the libraries' local
// symbols, which the libraries in memory lack.
func (f File) Symbols() bool {
	return strings.HasSuffix(f.Path, ".symbols")
}

// Session is a connection to the service with the files it offers. A file is read at most
// once in a session, and the session serves one read at a time.
type Session struct {
	conn  *xpc.Conn
	Files []File
}

// Available tells whether the device offers the service.
func Available(device *coredevice.Device) bool {
	return device.HasService(serviceName)
}

// Open connects to the service and lists the files.
//
// The request names no paths and carries a side channel's identifier; the service answers
// the number of files and then, for each, a message with its path and its transfer
// (pymobiledevice3 9c33842, pymobiledevice3/services/remote_fetch_symbols.py:54-67). The
// transfer is a dictionary of the expected length and the transfer object itself (seen on
// iPhone18,2, iOS 27.0.1).
func Open(ctx context.Context, device *coredevice.Device) (*Session, error) {
	conn, err := device.DialXPC(ctx, serviceName)
	if err != nil {
		return nil, err
	}
	session := &Session{conn: conn}
	err = conn.SendContext(ctx, map[string]any{
		"XPCDictionary_sideChannel": uuid.New(),
		"DSCFilePaths":              []any{},
	}, true)
	if err != nil {
		conn.Close()
		return nil, E.Cause(err, "ask for the shared cache's files")
	}
	count := -1
	for count < 0 || len(session.Files) < count {
		message, err := conn.ReceiveMessage(ctx)
		if err != nil {
			conn.Close()
			return nil, E.Cause(err, "list the shared cache's files")
		}
		switch value := message.Body["DSCFilePaths"].(type) {
		case int64:
			count = int(value)
		case uint64:
			count = int(value)
		case map[string]any:
			path, _ := value["filePath"].(string)
			description, _ := value["fileTransfer"].(map[string]any)
			transfer, isTransfer := description["xpcFileTransfer"].(xpc.FileTransfer)
			if path == "" || !isTransfer {
				conn.Close()
				return nil, E.New("symbolfiles: a file was announced without its path or its transfer: ", fmt.Sprint(value))
			}
			session.Files = append(session.Files, File{Path: path, Size: int64(transfer.Size), transfer: transfer})
		}
		if count > 4096 {
			conn.Close()
			return nil, E.New("symbolfiles: the service announced ", count, " files")
		}
	}
	return session, nil
}

// Fetch reads a file into a writer, reporting the bytes received as they arrive.
func (s *Session) Fetch(ctx context.Context, file File, into io.Writer, progress func(received int64)) error {
	if file.transfer.ID == 0 {
		return E.New("symbolfiles: the file is not one the session listed")
	}
	err := s.conn.ReceiveFile(ctx, file.transfer, into, progress)
	if err != nil {
		return E.Cause(err, "read ", file.Path)
	}
	return nil
}

func (s *Session) Close() error {
	return s.conn.Close()
}
