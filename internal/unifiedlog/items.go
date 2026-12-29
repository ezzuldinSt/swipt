package unifiedlog

import "encoding/binary"

// item is a value that a format is filled with.
type item struct {
	// kind is what it is in the upper four bits, and who may see it in the lower.
	kind byte
	data []byte
	// withheld tells that the log does not have it, as it is private.
	withheld bool
}

// Kinds of values, as <os/log.h>'s format encoder in clang names them.
const (
	itemScalar  = 0x0
	itemCount   = 0x1
	itemString  = 0x2
	itemPointer = 0x3
	itemObject  = 0x4
	itemWide    = 0x5
	itemErrno   = 0x6
	itemMask    = 0x7
	// itemRedacted is an object that is private and tells itself how it may be shown: that is what
	// the log has of it.
	itemRedacted = 0x8
	itemHash     = 0xf

	itemIsPrivate   = 0x1
	itemIsPublic    = 0x2
	itemIsSensitive = 0x4
)

// items reads the values of an entry: a list of what they are, then what they hold. Those that are
// private are in private, if the log has them.
func items(r *reader, private []byte, backtraced bool) (list []item, backtrace []Frame) {
	r.u8()
	count := int(r.u8())
	type part struct {
		kind         byte
		data         []byte
		offset, size int
		apart        bool
	}
	parts := make([]part, 0, count)
	for range count {
		one := part{kind: r.u8()}
		one.data = r.take(int(r.u8()))
		if r.failed {
			return nil, nil
		}
		switch one.kind >> 4 {
		case itemString, itemPointer, itemObject, itemWide, itemHash, itemRedacted:
			if len(one.data) == 4 {
				one.offset, one.size, one.apart = int(binary.LittleEndian.Uint16(one.data)), int(binary.LittleEndian.Uint16(one.data[2:])), true
			}
		}
		parts = append(parts, one)
	}
	if backtraced {
		backtrace = frames(r)
	}
	values := r.data
	r.data = nil
	for _, one := range parts {
		value := item{kind: one.kind, data: one.data}
		hidden := one.kind&(itemIsPrivate|itemIsSensitive) != 0 && one.kind>>4 != itemCount
		switch {
		case one.apart:
			from := values
			if hidden {
				from = private
			}
			switch {
			case one.offset+one.size <= len(from):
				value.data = from[one.offset : one.offset+one.size]
			default:
				value.data = nil
			}
			value.withheld = hidden && one.offset+one.size > len(from) || hidden && private == nil
		case hidden:
			value.withheld = true
		}
		list = append(list, value)
	}
	return list, backtrace
}

// frames reads the stack that an entry was logged from, innermost first.
func frames(r *reader) []Frame {
	r.take(3)
	images, count := int(r.u8()), int(r.u16())
	ids := make([]UUID, 0, images)
	for range images {
		ids = append(ids, r.uuid())
	}
	stack := make([]Frame, 0, min(count, 512))
	for range count {
		stack = append(stack, Frame{Offset: uint64(r.u32())})
		if r.failed {
			return nil
		}
	}
	for index := range stack {
		if image := int(r.u8()); image < len(ids) {
			stack[index].UUID = ids[image]
		}
	}
	if odd := count & 3; odd != 0 {
		r.take(min(4-odd, len(r.data)))
	}
	return stack
}
