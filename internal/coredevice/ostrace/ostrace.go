// Package ostrace streams the device's unified log through the lockdown
// service com.apple.os_trace_relay, the way Console and idevicesyslog read
// it.
package ostrace

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"path"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/rsd"

	"howett.net/plist"
)

// Service is the lockdown service as RSD lists it; lockdownd itself names it
// com.apple.os_trace_relay (pymobiledevice3 776d601,
// pymobiledevice3/services/os_trace.py:280-281).
const Service = "com.apple.os_trace_relay.shim.remote"

// The request's fields are those pymobiledevice3 sends (pymobiledevice3
// 776d601, pymobiledevice3/services/os_trace.py:352-357): MessageFilter is a
// mask of the message types to deliver, and StreamFlags the
// os_activity_stream_flag_t bits Console sets with info and debug messages
// on: payload, historical, callstack and debug (os_trace.py:35-49, 70-76).
const (
	messageFilterAll = 0xFFFF
	streamFlags      = 0x04 | 0x08 | 0x10 | 0x20

	// AllProcesses is the Pid that leaves the stream unfiltered.
	AllProcesses = -1

	// The reply to a request is a marker byte 0x01, then the plist's length as
	// a big-endian uint32, then the plist; a log record is a marker byte 0x02,
	// its length as a little-endian uint32, then the record (pymobiledevice3
	// 776d601, pymobiledevice3/services/os_trace.py:291-298, 359-371).
	markerReply  = 0x01
	markerRecord = 0x02

	// headerLength is the fixed part of a record (os_trace.py:166-190); the
	// strings follow it.
	headerLength = 129

	longestReply  = 1 << 20
	longestRecord = 1 << 20

	statusSuccessful = "RequestSuccessful"
)

// Level is the os_log type of an entry, as the record's level byte carries
// it (pymobiledevice3 776d601, pymobiledevice3/services/os_trace.py:79-88,
// which took the values from Console): OS_LOG_TYPE_DEFAULT, INFO, DEBUG,
// ERROR and FAULT of <os/log.h>.
type Level uint8

const (
	LevelDefault Level = 0x00
	LevelInfo    Level = 0x01
	LevelDebug   Level = 0x02
	LevelError   Level = 0x10
	LevelFault   Level = 0x11
)

// String names the level as <os/log.h> and the log command do.
func (l Level) String() string {
	switch l {
	case LevelDefault:
		return "default"
	case LevelInfo:
		return "info"
	case LevelDebug:
		return "debug"
	case LevelError:
		return "error"
	case LevelFault:
		return "fault"
	}
	return fmt.Sprintf("0x%02x", uint8(l))
}

// ParseLevel reads a level's name; an unknown name answers false.
func ParseLevel(name string) (Level, bool) {
	switch strings.ToLower(name) {
	case "default", "notice":
		return LevelDefault, true
	case "info":
		return LevelInfo, true
	case "debug":
		return LevelDebug, true
	case "error":
		return LevelError, true
	case "fault":
		return LevelFault, true
	}
	return 0, false
}

// Rank orders the levels by severity: debug, info, default, error, fault.
// An unknown level ranks with default.
func (l Level) Rank() int {
	switch l {
	case LevelDebug:
		return 0
	case LevelInfo:
		return 1
	case LevelError:
		return 3
	case LevelFault:
		return 4
	}
	return 2
}

// Entry is one log record.
type Entry struct {
	Time time.Time
	PID  uint32
	// Process is the name of the process's executable, and Executable its
	// path.
	Process    string
	Executable string
	// ProcessUUID is the build of the executable.
	ProcessUUID UUID
	// Image is the path of the library or executable that logged, ImageUUID its build, and
	// ImageOffset how far in it the call returns.
	Image       string
	ImageUUID   UUID
	ImageOffset uint32
	Thread      uint64
	// Activity is the activity it was logged in, and Parent the one that was begun in.
	Activity, Parent uint64
	Level            Level
	Subsystem        string
	Category         string
	Message          string
}

// UUID names a build of a binary.
type UUID [16]byte

// String writes the UUID as tools of Apple's do.
func (u UUID) String() string {
	return fmt.Sprintf("%X-%X-%X-%X-%X", u[:4], u[4:6], u[6:8], u[8:10], u[10:])
}

// A ParseError is a record ParseEntry could not read, with its bytes.
type ParseError struct {
	Data []byte
	Err  error
}

func (e *ParseError) Error() string {
	return e.Err.Error()
}

func (e *ParseError) Unwrap() error {
	return e.Err
}

// ParseEntry decodes one record, the bytes after a record's marker and
// length. The layout follows pymobiledevice3 776d601,
// pymobiledevice3/services/os_trace.py:166-230: a fixed header, then the
// executable path ended by NUL, then the image path, the message, and when
// both sizes are set the subsystem and category, each of the size the header
// gives, which counts its NUL.
//
// That layout fit the records whose first field is 8, with and without a
// label. The os_trace lines of locationd ("CL: ...") came with 2 there, their
// sender's offset six bytes later, at 119, and nothing after the message, so
// the sizes read at 117 and 121 are the offset's bytes; a label that would
// run past the record's end is taken as absent (iPhone18,2, iOS 27.0.1
// 24A446).
func ParseEntry(data []byte) (Entry, error) {
	entry, err := parseEntry(data)
	if err != nil {
		return Entry{}, &ParseError{Data: data, Err: err}
	}
	return entry, nil
}

func parseEntry(data []byte) (Entry, error) {
	if len(data) < headerLength {
		return Entry{}, E.New("ostrace: record of ", len(data), " bytes is shorter than its header")
	}
	var entry Entry
	entry.PID = binary.LittleEndian.Uint32(data[9:])
	seconds := binary.LittleEndian.Uint32(data[55:])
	microseconds := binary.LittleEndian.Uint32(data[63:])
	entry.Time = time.Unix(int64(seconds), int64(microseconds)*int64(time.Microsecond))
	entry.Level = Level(data[68])
	entry.Thread = binary.LittleEndian.Uint64(data[83:])
	// These fields were compared with those of 1,728 entries that the device's own archive has too.
	// The highest bit of an activity is no part of it.
	entry.ProcessUUID, entry.ImageUUID = UUID(data[21:37]), UUID(data[91:107])
	entry.Activity = binary.LittleEndian.Uint64(data[39:]) &^ (1 << 63)
	entry.Parent = binary.LittleEndian.Uint64(data[47:]) &^ (1 << 63)
	entry.ImageOffset = binary.LittleEndian.Uint32(data[113:])
	imageSize := int(binary.LittleEndian.Uint16(data[107:]))
	messageSize := int(binary.LittleEndian.Uint16(data[109:]))
	subsystemSize := int(binary.LittleEndian.Uint32(data[117:]))
	categorySize := int(binary.LittleEndian.Uint32(data[121:]))
	executable, rest, found := bytes.Cut(data[headerLength:], []byte{0})
	if !found {
		return Entry{}, E.New("ostrace: record has no executable path")
	}
	entry.Executable = string(executable)
	entry.Process = path.Base(entry.Executable)
	take := func(size int, what string) (string, error) {
		if size > len(rest) {
			return "", E.New("ostrace: record's ", what, " of ", size, " bytes runs past its end")
		}
		text := rest[:size]
		rest = rest[size:]
		return string(bytes.TrimSuffix(text, []byte{0})), nil
	}
	var err error
	if entry.Image, err = take(imageSize, "image path"); err != nil {
		return Entry{}, err
	}
	if entry.Message, err = take(messageSize, "message"); err != nil {
		return Entry{}, err
	}
	if subsystemSize > 0 && categorySize > 0 && subsystemSize+categorySize <= len(rest) {
		if entry.Subsystem, err = take(subsystemSize, "subsystem"); err != nil {
			return Entry{}, err
		}
		if entry.Category, err = take(categorySize, "category"); err != nil {
			return Entry{}, err
		}
	}
	return entry, nil
}

// Stream is a started activity stream.
type Stream struct {
	conn net.Conn
}

// Start opens the service and starts a stream of the log of one process, or
// of every process for AllProcesses. Close ends it.
func Start(ctx context.Context, device *coredevice.Device, pid int) (*Stream, error) {
	conn, err := device.DialShim(ctx, Service)
	if err != nil {
		return nil, E.Cause(err, "ostrace: connect")
	}
	stream, err := start(ctx, conn, pid)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return stream, nil
}

func start(ctx context.Context, conn *rsd.PlistConn, pid int) (stream *Stream, err error) {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer func() {
		if !stop() {
			err = ctx.Err()
		}
	}()
	err = conn.Send(map[string]any{
		"Request":       "StartActivity",
		"MessageFilter": messageFilterAll,
		"Pid":           pid,
		"StreamFlags":   streamFlags,
	})
	if err != nil {
		return nil, E.Cause(err, "ostrace: start the stream")
	}
	raw := conn.Conn()
	reply, err := readReply(raw)
	if err != nil {
		return nil, E.Cause(err, "ostrace: start the stream")
	}
	if reply["Status"] != statusSuccessful {
		return nil, E.New("ostrace: the device refused the stream: ", fmt.Sprint(reply))
	}
	return &Stream{conn: raw}, nil
}

func readReply(conn io.Reader) (map[string]any, error) {
	var header [5]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return nil, err
	}
	if header[0] != markerReply {
		return nil, E.New("unexpected reply marker ", fmt.Sprintf("%#x", header[0]))
	}
	length := binary.BigEndian.Uint32(header[1:])
	if length > longestReply {
		return nil, E.New("reply of ", length, " bytes is too long")
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(conn, data); err != nil {
		return nil, err
	}
	var reply map[string]any
	if _, err := plist.Unmarshal(data, &reply); err != nil {
		return nil, E.Cause(err, "decode the reply")
	}
	return reply, nil
}

// Next reads the next record, blocking until one arrives. It answers the
// connection's error once the stream ends, and ParseEntry's for a record it
// cannot read.
func (s *Stream) Next() (Entry, error) {
	var header [5]byte
	if _, err := io.ReadFull(s.conn, header[:]); err != nil {
		return Entry{}, err
	}
	if header[0] != markerRecord {
		return Entry{}, E.New("ostrace: unexpected record marker ", fmt.Sprintf("%#x", header[0]))
	}
	length := binary.LittleEndian.Uint32(header[1:])
	if length > longestRecord {
		return Entry{}, E.New("ostrace: record of ", length, " bytes is too long")
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(s.conn, data); err != nil {
		return Entry{}, err
	}
	return ParseEntry(data)
}

// Close ends the stream.
func (s *Stream) Close() error {
	return s.conn.Close()
}
