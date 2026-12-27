// Package afc is a client of the Apple File Conduit, the file service of
// com.apple.afc and of the services that vend a directory the same way:
// crash reports and app containers.
package afc

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

// The packet format, operations and file modes follow go-ios 6910f3b,
// ios/afc/afc.go:4-22 and ios/afc/client.go:494-499, and pymobiledevice3
// 776d601, pymobiledevice3/services/afc.py:86-165 for the rest.
const (
	magic        = "CFA6LPAA"
	headerLength = 40
	chunkLength  = 1 << 20

	operationStatus                = 0x01
	operationData                  = 0x02
	operationReadDirectory         = 0x03
	operationRemovePath            = 0x08
	operationMakeDirectory         = 0x09
	operationGetFileInfo           = 0x0A
	operationOpen                  = 0x0D
	operationRead                  = 0x0F
	operationWrite                 = 0x10
	operationClose                 = 0x14
	operationRenamePath            = 0x18
	operationRemovePathAndContents = 0x22

	modeRead  = 1
	modeWrite = 3

	longestReply = 64 << 20
)

// A Code is a status the service answers.
type Code uint64

const (
	CodeObjectNotFound Code = 8
	CodeObjectIsDir    Code = 9
	CodePermDenied     Code = 10
	CodeObjectExists   Code = 16
	CodeDirNotEmpty    Code = 33
)

var codeNames = map[Code]string{
	1: "unknown error", 2: "invalid header", 3: "no resources", 4: "read error", 5: "write error",
	6: "unknown packet type", 7: "invalid argument", CodeObjectNotFound: "not found", CodeObjectIsDir: "is a directory",
	CodePermDenied: "permission denied", 11: "service not connected", 12: "timed out", 13: "too much data",
	14: "end of data", 15: "not supported", CodeObjectExists: "exists", 17: "busy", 18: "no space left",
	19: "would block", 20: "I/O error", 21: "interrupted", 22: "in progress", 23: "internal error",
	30: "mux error", 31: "out of memory", 32: "not enough data", CodeDirNotEmpty: "directory not empty",
}

func (c Code) String() string {
	if name, known := codeNames[c]; known {
		return name
	}
	return "status " + strconv.FormatUint(uint64(c), 10)
}

// An Error is a status other than success, with the path it was answered
// for.
type Error struct {
	Code Code
	Path string
}

func (e *Error) Error() string {
	if e.Path == "" {
		return "afc: " + e.Code.String()
	}
	return "afc: " + strconv.Quote(e.Path) + ": " + e.Code.String()
}

// IsNotFound reports whether err says a path does not exist.
func IsNotFound(err error) bool {
	afcError, isAFC := errors.AsType[*Error](err)
	return isAFC && afcError.Code == CodeObjectNotFound
}

// Info describes a file, as GetFileInfo answers it.
type Info struct {
	Size      int64
	Directory bool
	// Link is set for a symbolic link, to LinkTarget.
	Link       bool
	LinkTarget string
	Modified   time.Time
	Created    time.Time
}

type Client struct {
	conn   net.Conn
	access sync.Mutex
	packet uint64
	err    error
}

func New(conn net.Conn) *Client {
	return &Client{conn: conn}
}

// Err is the failure that ended the connection, if one did.
func (c *Client) Err() error {
	c.access.Lock()
	defer c.access.Unlock()
	return c.err
}

func (c *Client) Close() error {
	return c.conn.Close()
}

// request sends one packet and reads its reply: the body of a Data reply, or
// nothing for a successful Status. A failure to read or write ends the
// connection.
func (c *Client) request(operation uint64, path string, arguments, payload []byte) ([]byte, error) {
	c.access.Lock()
	defer c.access.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	body, err := c.exchange(operation, arguments, payload)
	if err != nil {
		c.err = err
		c.conn.Close()
		return nil, err
	}
	if len(body) == 0 {
		return nil, nil
	}
	if body[0] == operationStatus {
		status := Code(binary.LittleEndian.Uint64(body[1:]))
		if status != 0 {
			return nil, &Error{Code: status, Path: path}
		}
		return nil, nil
	}
	return body[1:], nil
}

// exchange answers the reply's operation in its first byte, then the body.
func (c *Client) exchange(operation uint64, arguments, payload []byte) ([]byte, error) {
	packet := make([]byte, headerLength, headerLength+len(arguments)+len(payload))
	copy(packet, magic)
	binary.LittleEndian.PutUint64(packet[8:], uint64(headerLength+len(arguments)+len(payload)))
	binary.LittleEndian.PutUint64(packet[16:], uint64(headerLength+len(arguments)))
	binary.LittleEndian.PutUint64(packet[24:], c.packet)
	binary.LittleEndian.PutUint64(packet[32:], operation)
	c.packet++
	packet = append(append(packet, arguments...), payload...)
	if _, err := c.conn.Write(packet); err != nil {
		return nil, E.Cause(err, "afc: write")
	}
	header := packet[:headerLength]
	if _, err := io.ReadFull(c.conn, header); err != nil {
		return nil, E.Cause(err, "afc: read")
	}
	if string(header[:8]) != magic {
		return nil, E.New("afc: reply without the magic")
	}
	length := binary.LittleEndian.Uint64(header[8:])
	if length < headerLength || length > longestReply {
		return nil, E.New("afc: reply of ", length, " bytes")
	}
	body := make([]byte, 1+length-headerLength)
	body[0] = byte(binary.LittleEndian.Uint64(header[32:]))
	if _, err := io.ReadFull(c.conn, body[1:]); err != nil {
		return nil, E.Cause(err, "afc: read")
	}
	if body[0] == operationStatus && len(body) < 9 {
		return nil, E.New("afc: short status")
	}
	return body, nil
}

func cString(path string) []byte {
	return append([]byte(path), 0)
}

func (c *Client) MakeDirectory(path string) error {
	_, err := c.request(operationMakeDirectory, path, cString(path), nil)
	return err
}

// ReadDirectory lists the names in a directory, without . and .. (go-ios
// 6910f3b, ios/afc/client.go:142-170).
func (c *Client) ReadDirectory(path string) ([]string, error) {
	body, err := c.request(operationReadDirectory, path, cString(path), nil)
	if err != nil {
		return nil, err
	}
	var names []string
	for name := range strings.SplitSeq(string(body), "\x00") {
		if name != "" && name != "." && name != ".." {
			names = append(names, name)
		}
	}
	return names, nil
}

// Stat reads a file's info: GetFileInfo answers keys and values each ended
// by NUL, with st_size, st_ifmt (S_IFDIR, S_IFREG, S_IFLNK and the rest),
// st_mtime and st_birthtime in nanoseconds, and LinkTarget for a link
// (go-ios 6910f3b, ios/afc/client.go:172-220).
func (c *Client) Stat(path string) (Info, error) {
	body, err := c.request(operationGetFileInfo, path, cString(path), nil)
	if err != nil {
		return Info{}, err
	}
	fields := strings.Split(string(body), "\x00")
	var info Info
	for index := 0; index+1 < len(fields); index += 2 {
		key, value := fields[index], fields[index+1]
		switch key {
		case "st_size":
			info.Size, _ = strconv.ParseInt(value, 10, 64)
		case "st_ifmt":
			info.Directory = value == "S_IFDIR"
			info.Link = value == "S_IFLNK"
		case "LinkTarget":
			info.LinkTarget = value
		case "st_mtime":
			info.Modified = nanoseconds(value)
		case "st_birthtime":
			info.Created = nanoseconds(value)
		}
	}
	return info, nil
}

func nanoseconds(value string) time.Time {
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed == 0 {
		return time.Time{}
	}
	return time.Unix(0, parsed)
}

// Remove deletes a file or an empty directory.
func (c *Client) Remove(path string) error {
	_, err := c.request(operationRemovePath, path, cString(path), nil)
	return err
}

// RemoveAll deletes a file, or a directory with its contents.
func (c *Client) RemoveAll(path string) error {
	_, err := c.request(operationRemovePathAndContents, path, cString(path), nil)
	return err
}

// Rename moves a file or directory within the vended directory.
func (c *Client) Rename(from, to string) error {
	_, err := c.request(operationRenamePath, from, append(cString(from), cString(to)...), nil)
	return err
}

// A File is an open file; Read and Write go through the service.
type File struct {
	client *Client
	path   string
	handle []byte
	// Read asks the service for chunk bytes at a time and hands them out
	// from buffer, so a small Read does not cost a round trip each.
	chunk  int
	buffer []byte
	ended  bool
}

func (c *Client) open(path string, mode uint64) (*File, error) {
	arguments := make([]byte, 8, 8+len(path)+1)
	binary.LittleEndian.PutUint64(arguments, mode)
	handle, err := c.request(operationOpen, path, append(arguments, cString(path)...), nil)
	if err != nil {
		return nil, err
	}
	if len(handle) < 8 {
		return nil, E.New("afc: open ", path, ": short handle")
	}
	return &File{client: c, path: path, handle: handle[:8], chunk: chunkLength}, nil
}

// Open opens a file for reading.
func (c *Client) Open(path string) (*File, error) {
	return c.open(path, modeRead)
}

// Create opens a file for writing, created or truncated.
func (c *Client) Create(path string) (*File, error) {
	return c.open(path, modeWrite)
}

// Read reads up to len(buffer) bytes. A request asks for a chunk, and the
// device answers an empty Data reply at the end (go-ios 6910f3b,
// ios/afc/client.go:361-393).
func (f *File) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	if len(f.buffer) == 0 {
		if f.ended {
			return 0, io.EOF
		}
		arguments := make([]byte, 16)
		copy(arguments, f.handle)
		binary.LittleEndian.PutUint64(arguments[8:], uint64(max(len(buffer), f.chunk)))
		data, err := f.client.request(operationRead, f.path, arguments, nil)
		if err != nil {
			return 0, err
		}
		if len(data) == 0 {
			f.ended = true
			return 0, io.EOF
		}
		f.buffer = data
	}
	read := copy(buffer, f.buffer)
	f.buffer = f.buffer[read:]
	return read, nil
}

// writeChunk is how many bytes a Write sends in one request. A request of
// 1 MB took 0.5-0.7 s over a tunnel to a device on Wi-Fi, and 20 MB went at
// 1.6-2.5 MB/s, where requests of 128 KB went at 1-2 MB/s. Before the tunnel
// kept its packets to the device short and nudged a device that fell silent,
// one request of 200 KB or more stalled the connection for good (iPhone18,2,
// iOS 27.0.1 24A446, com.apple.afc.shim.remote; see maxSendPacket in the
// tunnel package).
var writeChunk = 1 << 20

func (f *File) Write(data []byte) (int, error) {
	for written := 0; written < len(data); {
		end := min(written+writeChunk, len(data))
		if _, err := f.client.request(operationWrite, f.path, f.handle, data[written:end]); err != nil {
			return written, err
		}
		written = end
	}
	return len(data), nil
}

func (f *File) Close() error {
	_, err := f.client.request(operationClose, f.path, f.handle, nil)
	return err
}

// Path is the path the file was opened at.
func (f *File) Path() string {
	return f.path
}

// ReadFile reads a whole file.
func (c *Client) ReadFile(path string) ([]byte, error) {
	file, err := c.Open(path)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(file)
	return data, E.Errors(err, file.Close())
}

// ReadHead reads up to limit bytes from the start of a file, in one request.
func (c *Client) ReadHead(path string, limit int) ([]byte, error) {
	file, err := c.Open(path)
	if err != nil {
		return nil, err
	}
	file.chunk = limit
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)))
	return data, E.Errors(err, file.Close())
}

// WriteFile writes a whole file.
func (c *Client) WriteFile(path string, data []byte) error {
	file, err := c.Create(path)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return E.Errors(err, file.Close())
}

// Upload writes a file from source.
func (c *Client) Upload(path string, source io.Reader) error {
	file, err := c.Create(path)
	if err != nil {
		return err
	}
	// The source is hidden behind a plain reader: a file's own WriteTo would be used in place
	// of the buffer, and writes 32 KiB a request where this writes a chunk.
	_, err = io.CopyBuffer(file, struct{ io.Reader }{source}, make([]byte, chunkLength))
	if err = E.Errors(err, file.Close()); err != nil {
		// A part of a file is of no use to anyone; on a connection that died this fails too.
		_ = c.Remove(path)
	}
	return err
}
