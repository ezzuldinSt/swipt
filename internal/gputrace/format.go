// Package gputrace reads captures of what an app had the GPU do: the .gputrace folders that
// Metal writes and Xcode's Metal debugger opens.
//
// A capture is a folder of files. Those that begin with MTSP are the calls of Metal the app
// made, one after another with their arguments; index names everything that is stored beside
// them, and store0 holds the smaller of those contents, compressed. The general layout is
// described by https://github.com/tmc/gputrace (MIT); how a call's arguments and stack are
// written, and what the numbers of the calls mean, was read from captures of an iPhone with
// iOS 27 and from the table of names the phone has in MTLToolsDeviceSupport.
package gputrace

import (
	"bytes"
	"compress/zlib"
	_ "embed"
	"encoding/binary"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	E "github.com/sagernet/sing/common/exceptions"
)

// The kinds of a value.
const (
	KindObject  = 'o'
	KindInteger = 'i'
	KindNatural = 'u'
	KindNumber  = 'f'
	KindBool    = 'b'
	KindText    = 's'
	// KindContents is what is stored beside the calls, by its name.
	KindContents = 'c'
	KindList     = 'l'
)

// Value is an argument of a call or its result.
type Value struct {
	Kind   byte
	Bits   uint64
	Number float64
	Text   string
	Items  []Value
	// Object is the object of KindObject, if the capture tells of it. Metal 4 has numbers that
	// stand for one, the addresses of buffers among them: then Offset is how far into it.
	Object *Object
	Offset uint64
}

// Call is one call the app made.
type Call struct {
	// Index is the call's place among the capture's.
	Index int
	// Function is the call as Apple's tools name it: MTLRenderCommandEncoder_setCullMode.
	Function string
	Receiver *Object
	// Arguments leaves the receiver out. It is nil and Unread set when the call was written
	// in a way that is not known.
	Arguments []Value
	Unread    bool
	Result    *Value
	// number is what the object it made is known by to Apple's replaying engine.
	number uint64
	// Bytes are what is given to the GPU by its value, in hex and as numbers.
	Bytes string
	// Stack are the return addresses of the functions that led to the call.
	Stack []uint64

	receiver uint64
}

//go:embed calls.txt
var callNames string

var functions = sync.OnceValue(func() map[uint32]string {
	names := make(map[uint32]string)
	for line := range strings.Lines(callNames) {
		number, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		if value, err := strconv.ParseUint(number, 16, 32); err == nil {
			names[0xffff0000|uint32(value)] = name
		}
	}
	return names
})

const (
	callsMagic = "MTSP"
	indexMagic = "xdic"
	// recordHead is what a call has before its signature, and firstRecord where the calls
	// begin.
	recordHead  = 0x24
	firstRecord = 8

	flagResult = 1
	flagStack  = 8

	// fileMost bounds the files that are read whole.
	fileMost     = 1 << 30
	contentsMost = 256 << 20
)

// readCalls answers the calls in a file of them.
func readCalls(data []byte) ([]*Call, error) {
	if len(data) < firstRecord || string(data[:4]) != callsMagic {
		return nil, E.New("not a file of calls")
	}
	var calls []*Call
	for at := firstRecord; at+4 <= len(data); {
		size := int(binary.LittleEndian.Uint32(data[at:]))
		if size < recordHead+1 || size > len(data)-at {
			return calls, E.New("the calls end in the middle, at ", at, " of ", len(data), " bytes")
		}
		calls = append(calls, readCall(data[at:at+size]))
		at += size
	}
	return calls, nil
}

func readCall(record []byte) *Call { return readRecord(record, nil) }

// readRecord does it, and keeps where in the record its numbers of eight bytes are.
func readRecord(record []byte, wide *[]int) *Call {
	number := binary.LittleEndian.Uint32(record[4:])
	flags := binary.LittleEndian.Uint32(record[0x20:])
	call := &Call{Function: functions()[number]}
	if call.Function == "" {
		call.Function = "call 0x" + strconv.FormatUint(uint64(number), 16)
	}
	r := &recordReader{data: record, at: recordHead, wide: wide}
	values := r.values(r.text())
	r.align(4)
	if len(values) > 0 && !r.failed && values[0].Kind == KindObject {
		call.receiver = values[0].Bits
		call.Arguments = values[1:]
	} else {
		call.Unread = true
		return call
	}
	if flags&flagResult != 0 {
		results := r.values(r.text())
		r.align(4)
		if len(results) > 0 && !r.failed {
			call.Result = &results[0]
		}
	}
	if flags&flagStack != 0 && !r.failed {
		count, size := r.number(4), r.number(4)
		if !r.failed && size == 8 && count <= uint64(len(record)-r.at)/8 {
			call.Stack = make([]uint64, count)
			for index := range call.Stack {
				call.Stack[index] = r.number(8)
			}
		}
	}
	call.Unread = r.failed
	return call
}

// recordReader reads the parts of a call. Numbers of four bytes and more begin at a multiple
// of four; texts and truths wherever the last part ended.
type recordReader struct {
	data   []byte
	at     int
	failed bool
	wide   *[]int
}

func (r *recordReader) align(to int) { r.at = (r.at + to - 1) / to * to }

func (r *recordReader) number(size int) uint64 {
	if size >= 2 {
		r.align(min(size, 4))
	}
	if r.failed || r.at+size > len(r.data) {
		r.failed = true
		return 0
	}
	var value uint64
	for index := size - 1; index >= 0; index-- {
		value = value<<8 | uint64(r.data[r.at+index])
	}
	r.at += size
	return value
}

func (r *recordReader) text() string {
	if r.failed || r.at > len(r.data) {
		r.failed = true
		return ""
	}
	length := bytes.IndexByte(r.data[r.at:], 0)
	if length < 0 {
		r.failed = true
		return ""
	}
	text := string(r.data[r.at : r.at+length])
	r.at += length + 1
	return text
}

// values reads what a signature tells of: a letter for each value, as in C's type encodings
// but for u, which makes the next one natural, and @, which with a number before it makes a
// list of the next.
func (r *recordReader) values(signature string) []Value {
	var values []Value
	if signature != "" && r.failed {
		return nil
	}
	r.align(4)
	for signature != "" && !r.failed {
		list := -1
		if signature[0] == '@' {
			digits := 1
			for digits < len(signature) && signature[digits] >= '0' && signature[digits] <= '9' {
				digits++
			}
			count, err := strconv.Atoi(signature[1:digits])
			if err != nil || count > len(r.data) || digits == len(signature) {
				r.failed = true
				return nil
			}
			list, signature = count, signature[digits:]
		}
		kind := signature[:1]
		if kind == "u" && len(signature) > 1 {
			kind = signature[:2]
		}
		signature = signature[len(kind):]
		// What a text stands for may be said behind it: <b> for bytes.
		if strings.HasPrefix(signature, "<") {
			_, after, closed := strings.Cut(signature, ">")
			if !closed {
				r.failed = true
				return nil
			}
			signature = after
		}
		if list < 0 {
			values = append(values, r.value(kind))
			continue
		}
		items := make([]Value, 0, min(list, 64))
		for range list {
			if r.failed {
				return nil
			}
			items = append(items, r.value(kind))
		}
		values = append(values, Value{Kind: KindList, Items: items})
	}
	return values
}

func (r *recordReader) value(kind string) Value {
	long := func() uint64 {
		bits := r.number(8)
		if r.wide != nil && !r.failed {
			*r.wide = append(*r.wide, r.at-8)
		}
		return bits
	}
	integer := func(size int) Value {
		bits := uint64(0)
		if size == 8 {
			bits = long()
		} else {
			bits = r.number(size)
		}
		shift := 64 - 8*size
		return Value{Kind: KindInteger, Bits: uint64(int64(bits<<shift) >> shift)}
	}
	switch kind {
	case "C", "p", "t":
		return Value{Kind: KindObject, Bits: r.number(8)}
	case "ul", "uw", "uq":
		return Value{Kind: KindNatural, Bits: long()}
	case "ui":
		return Value{Kind: KindNatural, Bits: r.number(4)}
	case "us":
		return Value{Kind: KindNatural, Bits: r.number(2)}
	case "uc":
		return Value{Kind: KindNatural, Bits: r.number(1)}
	case "l", "w", "q":
		return integer(8)
	case "i":
		return integer(4)
	case "s":
		return integer(2)
	case "c":
		return integer(1)
	case "b":
		return Value{Kind: KindBool, Bits: r.number(1)}
	case "d":
		return Value{Kind: KindNumber, Number: math.Float64frombits(r.number(8))}
	case "f":
		return Value{Kind: KindNumber, Number: float64(math.Float32frombits(uint32(r.number(4))))}
	case "S":
		return Value{Kind: KindText, Text: r.text()}
	case "U":
		// One that is nil is -1, in as many bytes as an address has.
		if r.at+8 <= len(r.data) && bytes.Equal(r.data[r.at:r.at+8], []byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0}) {
			r.at += 8
			return Value{Kind: KindContents}
		}
		return Value{Kind: KindContents, Text: r.text()}
	}
	r.failed = true
	return Value{}
}

// stored is where something named lies: in store0, compressed, or in a file of its name.
type stored struct {
	size, compressed uint32
	offset           uint64
	inStore          bool
}

const (
	indexHead    = 20
	indexBucket  = 12
	indexEntry   = 24
	entryInStore = 1
)

// readIndex answers what index names.
func readIndex(data []byte) (map[string]stored, error) {
	result := make(map[string]stored)
	return result, eachStored(data, func(name string, entry []byte) error {
		result[name] = storedAt(entry)
		return nil
	})
}

// storedAt reads an entry of index.
func storedAt(entry []byte) stored {
	return stored{
		size: binary.LittleEndian.Uint32(entry), compressed: binary.LittleEndian.Uint32(entry[4:]),
		offset: binary.LittleEndian.Uint64(entry[8:]), inStore: binary.LittleEndian.Uint32(entry[16:]) == entryInStore,
	}
}

// eachStored goes through what index names, with the entry of each.
func eachStored(data []byte, do func(name string, entry []byte) error) error {
	bad := E.New("the capture's index is damaged")
	if len(data) < indexHead || string(data[:4]) != indexMagic {
		return bad
	}
	buckets, count := uint64(binary.LittleEndian.Uint32(data[8:])), uint64(binary.LittleEndian.Uint32(data[12:]))
	entries := indexHead + buckets*indexBucket
	lengths := entries + count*indexEntry
	names := lengths + count*2
	if names > uint64(len(data)) {
		return bad
	}
	for index := range count {
		length := uint64(binary.LittleEndian.Uint16(data[lengths+index*2:]))
		if length > uint64(len(data))-names {
			return bad
		}
		name := strings.TrimRight(string(data[names:names+length]), "\x00")
		names += length
		if err := do(name, data[entries+index*indexEntry:][:indexEntry]); err != nil {
			return err
		}
	}
	return nil
}

// readWhole reads a file of the capture that should not be larger than it can be.
func readWhole(file string, most int64) ([]byte, error) {
	info, err := os.Stat(file)
	if err != nil {
		return nil, err
	}
	if info.Size() > most {
		return nil, E.New(filepath.Base(file), " is too large: ", info.Size(), " bytes")
	}
	return os.ReadFile(file)
}

// Contents answers what is stored under a name: a buffer's or a texture's bytes, a shader's
// source, a descriptor.
func (t *Trace) Contents(name string) ([]byte, error) {
	where, named := t.index[name]
	if !named {
		return nil, E.New("the capture has nothing named ", strconv.Quote(name))
	}
	if !where.inStore {
		if !filepath.IsLocal(name) || strings.ContainsAny(name, `/\:`) {
			return nil, E.New("the capture names a file ", strconv.Quote(name))
		}
		return readWhole(filepath.Join(t.Folder, name), contentsMost)
	}
	if where.size > contentsMost {
		return nil, E.New(name, " is too large")
	}
	store, err := t.store()
	if err != nil {
		return nil, err
	}
	if where.offset > uint64(len(store)) || uint64(where.compressed) > uint64(len(store))-where.offset {
		return nil, E.New("the capture's store is damaged at ", name)
	}
	reader, err := zlib.NewReader(bytes.NewReader(store[where.offset : where.offset+uint64(where.compressed)]))
	if err != nil {
		return nil, E.Cause(err, "read ", name)
	}
	defer reader.Close()
	return io.ReadAll(io.LimitReader(reader, int64(where.size)))
}

// Number answers the number of a call by its name, for tests that write captures.
func Number(function string) uint32 {
	for number, name := range functions() {
		if name == function {
			return number & 0xffff
		}
	}
	return 0
}
