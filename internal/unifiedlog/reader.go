package unifiedlog

import (
	"bytes"
	"encoding/binary"
)

// reader takes numbers off the front of data. Past its end it answers zeros and has failed.
type reader struct {
	data   []byte
	failed bool
}

func (r *reader) take(count int) []byte {
	if count < 0 || count > len(r.data) {
		r.failed, r.data = true, nil
		return nil
	}
	taken := r.data[:count]
	r.data = r.data[count:]
	return taken
}

func (r *reader) u8() uint8 {
	if data := r.take(1); data != nil {
		return data[0]
	}
	return 0
}

func (r *reader) u16() uint16 {
	if data := r.take(2); data != nil {
		return binary.LittleEndian.Uint16(data)
	}
	return 0
}

func (r *reader) u32() uint32 {
	if data := r.take(4); data != nil {
		return binary.LittleEndian.Uint32(data)
	}
	return 0
}

func (r *reader) u64() uint64 {
	if data := r.take(8); data != nil {
		return binary.LittleEndian.Uint64(data)
	}
	return 0
}

func (r *reader) uuid() (id UUID) {
	copy(id[:], r.take(16))
	return id
}

// text is what comes before the first NUL.
func text(data []byte) string {
	before, _, _ := bytes.Cut(data, []byte{0})
	return string(before)
}

// textAt is the text that begins somewhere in data.
func textAt(data []byte, offset uint64) (string, bool) {
	if offset >= uint64(len(data)) {
		return "", false
	}
	before, _, ends := bytes.Cut(data[offset:], []byte{0})
	return string(before), ends
}
