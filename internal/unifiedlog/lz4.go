package unifiedlog

import (
	"encoding/binary"

	E "github.com/sagernet/sing/common/exceptions"
)

// The blocks of a compressed chunk set, as Apple's compression library frames LZ4: a block that
// is compressed, one that is not, and the end.
const (
	blockCompressed = "bv41"
	blockPlain      = "bv4-"
	blockEnd        = "bv4$"

	// inflatedMost bounds what a chunk set may grow to; those of a device are some 64 KB.
	inflatedMost = 64 << 20
)

var errCutShort = E.New("unifiedlog: the data is cut short")

// inflate undoes the compression of a chunk set.
func inflate(data []byte) ([]byte, error) {
	if len(data) >= 4 && string(data[:3]) == bitmapMagic {
		return inflateBitmap(data)
	}
	var out []byte
	for len(data) >= 4 {
		switch string(data[:4]) {
		case blockEnd:
			return out, nil
		case blockPlain:
			if len(data) < 8 {
				return out, errCutShort
			}
			size := int(binary.LittleEndian.Uint32(data[4:]))
			if size > len(data)-8 {
				return out, errCutShort
			}
			out = append(out, data[8:8+size]...)
			data = data[8+size:]
		case blockCompressed:
			if len(data) < 12 {
				return out, errCutShort
			}
			size, packed := int(binary.LittleEndian.Uint32(data[4:])), int(binary.LittleEndian.Uint32(data[8:]))
			if packed > len(data)-12 {
				return out, errCutShort
			}
			if size > inflatedMost-len(out) {
				return out, E.New("unifiedlog: a block of ", size, " bytes")
			}
			var err error
			if out, err = inflateBlock(out, data[12:12+packed], size); err != nil {
				return out, err
			}
			data = data[12+packed:]
		default:
			return out, E.New("unifiedlog: an unknown block ", string(data[:4]))
		}
	}
	return out, nil
}

// inflateBlock appends what an LZ4 block holds to out, which it may refer back to.
func inflateBlock(out, data []byte, size int) ([]byte, error) {
	end := len(out) + size
	length := func(nibble byte) (int, bool) {
		total := int(nibble)
		if nibble != 15 {
			return total, true
		}
		for len(data) > 0 {
			next := data[0]
			data = data[1:]
			total += int(next)
			if next != 255 {
				return total, true
			}
			if total > inflatedMost {
				return 0, false
			}
		}
		return 0, false
	}
	for len(data) > 0 {
		token := data[0]
		data = data[1:]
		literals, ok := length(token >> 4)
		if !ok || literals > len(data) || len(out)+literals > end {
			return out, errCutShort
		}
		out = append(out, data[:literals]...)
		if data = data[literals:]; len(data) == 0 {
			break
		}
		if len(data) < 2 {
			return out, errCutShort
		}
		distance := int(binary.LittleEndian.Uint16(data))
		data = data[2:]
		match, ok := length(token & 15)
		match += 4
		if !ok || distance == 0 || distance > len(out) || len(out)+match > end {
			return out, errCutShort
		}
		for from := len(out) - distance; match > 0; match-- {
			out = append(out, out[from])
			from++
		}
	}
	if len(out) != end {
		return out, errCutShort
	}
	return out, nil
}
