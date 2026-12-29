package ostrace

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/rsd"
)

// markerArchive comes before each part of an archive, with the part's length as a little-endian
// uint32 (pymobiledevice3 776d601, pymobiledevice3/services/os_trace.py, create_archive).
const markerArchive = 0x03

// longestPart bounds a part of an archive.
const longestPart = 64 << 20

// ArchiveOptions bounds what an archive holds.
type ArchiveOptions struct {
	// Since leaves out what was logged before.
	Since time.Time
	// SizeLimit is about how many bytes of entries it may hold; 0 sets no limit.
	SizeLimit int64
}

// Archive has the device collect its log, as `log collect --device` does, and answers the archive
// as a tar file. It holds what was logged before anybody listened, and takes the device some
// seconds before the first byte comes.
func Archive(ctx context.Context, device *coredevice.Device, options ArchiveOptions) (io.ReadCloser, error) {
	conn, err := device.DialShim(ctx, Service)
	if err != nil {
		return nil, E.Cause(err, "ostrace: connect")
	}
	archive, err := startArchive(ctx, conn, options)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return archive, nil
}

func startArchive(ctx context.Context, conn *rsd.PlistConn, options ArchiveOptions) (*archiveReader, error) {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	fail := func(err error) error {
		if stop(); ctx.Err() != nil {
			return ctx.Err()
		}
		return E.Cause(err, "ostrace: ask for an archive")
	}
	request := map[string]any{"Request": "CreateArchive"}
	if !options.Since.IsZero() {
		request["StartTime"] = options.Since.Unix()
	}
	if options.SizeLimit > 0 {
		request["SizeLimit"] = options.SizeLimit
	}
	if err := conn.Send(request); err != nil {
		return nil, fail(err)
	}
	reply, err := readReply(conn.Conn())
	if err != nil {
		return nil, fail(err)
	}
	if reply["Status"] != statusSuccessful {
		return nil, fail(E.New("the device refused: ", fmt.Sprint(reply)))
	}
	return &archiveReader{ctx: ctx, conn: conn, stop: stop}, nil
}

// archiveReader puts the parts of an archive together.
type archiveReader struct {
	ctx  context.Context
	conn *rsd.PlistConn
	stop func() bool
	left uint32
	err  error
}

func (r *archiveReader) Read(data []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	for r.left == 0 {
		var header [5]byte
		n, err := io.ReadFull(r.conn.Conn(), header[:])
		if n == 0 && err != nil {
			// The device ends the connection behind the last part.
			return 0, r.end(io.EOF)
		}
		if err != nil {
			return 0, r.end(err)
		}
		if header[0] != markerArchive {
			return 0, r.end(E.New("ostrace: unexpected marker ", fmt.Sprintf("%#x", header[0]), " in an archive"))
		}
		if r.left = binary.LittleEndian.Uint32(header[1:]); r.left > longestPart {
			return 0, r.end(E.New("ostrace: a part of ", r.left, " bytes of an archive"))
		}
	}
	n, err := r.conn.Conn().Read(data[:min(len(data), int(r.left))])
	r.left -= uint32(n)
	if err != nil && r.left > 0 {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return n, r.end(err)
	}
	return n, nil
}

func (r *archiveReader) end(err error) error {
	if r.ctx.Err() != nil {
		err = r.ctx.Err()
	}
	r.err = err
	return err
}

func (r *archiveReader) Close() error {
	r.stop()
	return r.conn.Close()
}
