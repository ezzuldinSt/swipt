package xpc

import (
	"context"
	"encoding/binary"
	"io"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

// FlagFileTransferResponse marks the wrapper that accepts a file the service offers on a
// stream of its own (pymobiledevice3 9c33842, pymobiledevice3/remote/xpc_message.py:63-71).
const FlagFileTransferResponse = 0x00200000

// receiveGrant is how many bytes of a file are taken before the service is granted as many
// more: often enough that it never waits, seldom enough that the grants cost nothing.
const receiveGrant = 1 << 20

// offerWait is how long ReceiveFile waits for the service to open a transfer's stream.
const offerWait = 10 * time.Second

// ReceiveFile reads a file the service offered in a message, as a FileTransfer, and writes
// its bytes into a writer.
//
// The service opens a stream of its own for the file, with a wrapper flagged as a file
// transfer request that carries the transfer's identifier, and sends the bytes once this
// side has opened the stream too and answered with a wrapper flagged as the response
// (pymobiledevice3 9c33842, pymobiledevice3/remote/remotexpc.py:367-411, 597-600; the
// identifiers seen on iPhone18,2, iOS 27.0.1). The bytes are acknowledged as they are
// written out, so a slow writer holds the service back and at most one window of the file
// waits in memory.
func (c *Conn) ReceiveFile(ctx context.Context, transfer FileTransfer, into io.Writer, progress func(received int64)) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	size := int64(transfer.Size)
	stop := c.wakeOnDone(ctx)
	defer stop()
	offered := time.AfterFunc(offerWait, func() {
		c.access.Lock()
		c.changed.Broadcast()
		c.access.Unlock()
	})
	defer offered.Stop()
	waiting := time.Now()
	c.access.Lock()
	for c.offers[transfer.ID] == 0 && c.err == nil && ctx.Err() == nil && time.Since(waiting) < offerWait {
		c.changed.Wait()
	}
	streamID := c.offers[transfer.ID]
	switch {
	case c.err != nil:
		err = c.err
	case ctx.Err() != nil:
		err = ctx.Err()
	case streamID == 0:
		err = E.New("xpc: the service opened no stream for file ", transfer.ID)
	case c.streams[streamID] != nil:
		err = E.New("xpc: file ", transfer.ID, " is being read")
	}
	if err != nil {
		c.access.Unlock()
		return err
	}
	delete(c.offers, transfer.ID)
	s := &stream{sendWindow: c.peerInitialWindow, receiving: true}
	c.streams[streamID] = s
	c.access.Unlock()
	var ungranted int64
	defer func() {
		c.access.Lock()
		delete(c.streams, streamID)
		ungranted += s.held
		c.access.Unlock()
		if err != nil && c.Err() == nil {
			// The service would send the rest of the file otherwise.
			c.writeFrame(frameRSTStream, 0, streamID, binary.BigEndian.AppendUint32(nil, errorCodeCancel))
		}
		// What was taken counts against the connection's window, which other messages share.
		if ungranted > 0 && c.Err() == nil {
			c.grant(streamID, ungranted, 0)
		}
	}()
	err = c.writeFrame(frameHeaders, flagEndHeaders, streamID, nil)
	if err != nil {
		return err
	}
	opening, err := Marshal(Message{Flags: FlagAlwaysSet | FlagFileTransferResponse})
	if err != nil {
		return err
	}
	err = c.writeData(ctx, streamID, opening, false)
	if err != nil {
		return E.Cause(err, "accept the file on stream ", streamID)
	}

	var received int64
	// The stream's bytes arrive in two buffers by turns: the stream fills one while the
	// other is written out, so the two are never the same memory.
	var spare []byte
	for received < size {
		c.access.Lock()
		for len(s.incoming) == 0 && !s.ended && !s.reset && c.err == nil && ctx.Err() == nil {
			c.changed.Wait()
		}
		taken, held := s.incoming, s.held
		s.incoming, s.held = spare, 0
		ended, reset, failure := s.ended, s.reset, c.err
		c.access.Unlock()
		ungranted += held
		chunk := taken
		if left := size - received; int64(len(chunk)) > left {
			chunk = chunk[:left]
		}
		if len(chunk) > 0 {
			if _, err = into.Write(chunk); err != nil {
				return err
			}
			received += int64(len(chunk))
			if progress != nil {
				progress(received)
			}
		}
		spare = taken[:0]
		if ungranted >= receiveGrant && !ended {
			c.grant(streamID, ungranted, ungranted)
			ungranted = 0
		}
		switch {
		case received >= size:
		case failure != nil:
			return failure
		case ctx.Err() != nil:
			return ctx.Err()
		case reset:
			return E.New("xpc: the service reset the file's stream after ", received, " of ", size, " bytes")
		case ended:
			return E.New("xpc: the file ended after ", received, " of ", size, " bytes")
		}
	}
	return nil
}
