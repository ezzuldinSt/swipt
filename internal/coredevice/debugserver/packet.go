// Package debugserver speaks the GDB remote serial protocol to the debugserver a device runs
// behind its debug proxy service, as LLDB does: it launches or attaches to a process that
// allows debugging, reads its threads, registers and memory, sets breakpoints and resumes it.
package debugserver

import (
	"bufio"
	"encoding/hex"
	"errors"
	"io"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// A packet is `$` payload `#` and the payload's bytes summed modulo 256 as two hex digits.
// In a payload `}` escapes the byte after it, which is sent XORed with 0x20, for the bytes
// `#`, `$`, `}` and `*` (GDB's remote protocol, "Overview"; lldb/docs/resources/lldbgdbremote.md).
// debugserver never run-length encodes what it sends, so a `*` it sends is a byte of the
// payload, as in the JSON and the memory it answers, and is not expanded.
const (
	packetStart   = '$'
	packetEnd     = '#'
	packetEscape  = '}'
	packetRepeat  = '*'
	packetNotify  = '%'
	acknowledge   = '+'
	retransmit    = '-'
	interruptByte = 0x03
	// packetLimit bounds a packet read from the server, which announces PacketSize=20000
	// (hex) for the ones it sends; an image list in JSON is larger.
	packetLimit = 64 << 20
)

// appendPacket frames a payload, escaping the bytes that would end or alter it.
func appendPacket(out []byte, payload []byte) []byte {
	out = append(out, packetStart)
	sum := byte(0)
	for _, b := range payload {
		switch b {
		case packetStart, packetEnd, packetEscape, packetRepeat:
			out = append(out, packetEscape, b^0x20)
			sum += packetEscape + b ^ 0x20
		default:
			out = append(out, b)
			sum += b
		}
	}
	out = append(out, packetEnd)
	return append(out, hexDigits[sum>>4], hexDigits[sum&0xf])
}

const hexDigits = "0123456789abcdef"

// readPacket reads the next packet's payload with its escapes undone, skipping
// acknowledgements and notifications. checked tells whether the checksum is verified, which
// it is until the no-acknowledgement mode starts.
//
// begun tells whether a read that failed had taken the start of a packet: what is left of that
// packet in the stream is then skipped by the next read, up to the packet after it.
func readPacket(reader *bufio.Reader, checked bool) (payload []byte, begun bool, err error) {
	for {
		b, err := reader.ReadByte()
		if err != nil {
			return nil, false, err
		}
		switch b {
		case acknowledge, retransmit:
			continue
		case packetStart, packetNotify:
			payload, err := readPayload(reader, checked)
			if err != nil {
				return nil, b == packetStart, err
			}
			if b == packetNotify {
				continue
			}
			return payload, true, nil
		}
	}
}

func readPayload(reader *bufio.Reader, checked bool) ([]byte, error) {
	var payload []byte
	sum := byte(0)
	for {
		b, err := reader.ReadByte()
		if err != nil {
			return nil, unexpectedEnd(err)
		}
		if b == packetEnd {
			break
		}
		sum += b
		switch b {
		case packetEscape:
			escaped, err := reader.ReadByte()
			if err != nil {
				return nil, unexpectedEnd(err)
			}
			sum += escaped
			payload = append(payload, escaped^0x20)
		default:
			payload = append(payload, b)
		}
		if len(payload) > packetLimit {
			return nil, E.New("debugserver: a packet over ", packetLimit, " bytes")
		}
	}
	var digits [2]byte
	if _, err := io.ReadFull(reader, digits[:]); err != nil {
		return nil, unexpectedEnd(err)
	}
	if checked {
		want, err := strconv.ParseUint(string(digits[:]), 16, 8)
		if err != nil || byte(want) != sum {
			return nil, E.New("debugserver: a packet's checksum is ", string(digits[:]), ", its bytes sum to ", strconv.FormatUint(uint64(sum), 16))
		}
	}
	return payload, nil
}

func unexpectedEnd(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// ReplyError is an `E` reply: a two-digit code and, once QEnableErrorStrings is on, a message.
type ReplyError struct {
	Packet  string
	Code    int
	Message string
}

func (e *ReplyError) Error() string {
	text := "debugserver: " + requestName(e.Packet) + " failed with E" + strconv.FormatInt(int64(e.Code), 16)
	if e.Message != "" {
		text += ": " + e.Message
	}
	return text
}

// requestName is a request's leading name, without its arguments.
func requestName(packet string) string {
	end := strings.IndexAny(packet, ":;,")
	if end < 0 || end > 40 {
		end = min(len(packet), 40)
	}
	return packet[:end]
}

// replyError answers the error a reply reports, or nil: `E` and two hex digits, then
// optionally `;` and a message in hex.
func replyError(request, reply string) error {
	if len(reply) < 3 || reply[0] != 'E' || !isHex(reply[1]) || !isHex(reply[2]) || (len(reply) > 3 && reply[3] != ';') {
		return nil
	}
	// Memory read as bytes may begin with these very characters: for it only the three
	// alone are an error, as for LLDB.
	if strings.HasPrefix(request, "x") && len(reply) != 3 {
		return nil
	}
	code, _ := strconv.ParseUint(reply[1:3], 16, 8)
	failure := &ReplyError{Packet: request, Code: int(code)}
	if len(reply) > 4 {
		if message, err := hex.DecodeString(reply[4:]); err == nil {
			failure.Message = string(message)
		} else {
			failure.Message = reply[4:]
		}
	}
	return failure
}

func isHex(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
}

// fields splits a reply of `key:value;` pairs, as qHostInfo's and a stop reply's are; a key
// that repeats keeps every value.
func fields(reply string) map[string][]string {
	out := make(map[string][]string)
	for pair := range strings.SplitSeq(reply, ";") {
		key, value, found := strings.Cut(pair, ":")
		if !found || key == "" {
			continue
		}
		out[key] = append(out[key], value)
	}
	return out
}

func firstField(all map[string][]string, key string) string {
	if values := all[key]; len(values) > 0 {
		return values[0]
	}
	return ""
}
