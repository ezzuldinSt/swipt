// Package symbols reads the symbols of Mach-O binaries, from files on this computer, from
// dSYM bundles and from the memory of a process on the device, and names the addresses of a
// stopped process or a crash report with them: the function, and with debug information the
// source file and line.
package symbols

import (
	"encoding/binary"
	"encoding/hex"
	"io"
	"math"
	"sort"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// Mach-O constants (mach-o/loader.h, mach-o/fat.h, mach-o/nlist.h).
const (
	magic64      = 0xfeedfacf
	fatMagic     = 0xcafebabe
	fatMagic64   = 0xcafebabf
	cpuTypeARM64 = 0x0100000c

	loadSegment64      = 0x19
	loadSymtab         = 0x2
	loadUUID           = 0x1b
	loadMain           = 0x80000028
	loadFunctionStarts = 0x26

	nlistSize   = 16
	nlistStab   = 0xe0
	nlistType   = 0x0e
	nlistInSect = 0x0e

	headerSize = 32
	// commandsLimit bounds the load commands read, which a few kilobytes hold.
	commandsLimit = 1 << 20
)

// Segment is a segment of a binary, at the addresses its file asks for.
type Segment struct {
	Name     string
	Address  uint64
	Size     uint64
	FileOff  uint64
	FileSize uint64
}

// Section is a section of a binary.
type Section struct {
	Segment string
	Name    string
	Address uint64
	Size    uint64
	Offset  uint32
	Flags   uint32
}

// Binary is a Mach-O binary's layout: its identity, segments and where its symbols are.
type Binary struct {
	// UUID identifies the build, as a crash report and a debugger name it: upper-case with dashes.
	UUID     string
	FileType uint32
	Segments []Segment
	Sections []Section
	// Entry is the address of the entry point an executable names, 0 otherwise.
	Entry uint64

	symbolOffset, symbolCount uint32
	stringOffset, stringSize  uint32
	startsOffset, startsSize  uint32
	// reader reads the binary by file offset.
	reader io.ReaderAt
}

// TextAddress is the address the file asks for its __TEXT segment, which the load address
// of a running image replaces.
func (b *Binary) TextAddress() uint64 {
	for _, segment := range b.Segments {
		if segment.Name == "__TEXT" {
			return segment.Address
		}
	}
	return 0
}

// Section finds a section by its segment and name.
func (b *Binary) Section(segment, name string) *Section {
	for index := range b.Sections {
		if b.Sections[index].Segment == segment && b.Sections[index].Name == name {
			return &b.Sections[index]
		}
	}
	return nil
}

// SectionData reads a section's bytes.
func (b *Binary) SectionData(section *Section) ([]byte, error) {
	// The section's last byte is read first: its size is the file's own word, and memory is
	// taken by it.
	if section.Size == 0 {
		return nil, nil
	}
	if section.Size > math.MaxInt64/2 {
		return nil, E.New("the section ", section.Segment, ",", section.Name, " claims ", section.Size, " bytes")
	}
	var last [1]byte
	if _, err := b.reader.ReadAt(last[:], int64(section.Offset)+int64(section.Size)-1); err != nil {
		return nil, E.Cause(err, "read the end of the section ", section.Segment, ",", section.Name, " of ", section.Size, " bytes")
	}
	data := make([]byte, section.Size)
	if _, err := b.reader.ReadAt(data, int64(section.Offset)); err != nil {
		return nil, E.Cause(err, "read the section ", section.Segment, ",", section.Name)
	}
	return data, nil
}

// OpenBinary reads the layout of a Mach-O binary by its file offsets. A universal file's
// arm64 slice is taken.
func OpenBinary(reader io.ReaderAt) (*Binary, error) {
	var magic [8]byte
	if _, err := reader.ReadAt(magic[:], 0); err != nil {
		return nil, E.Cause(err, "read the Mach-O header")
	}
	switch binary.BigEndian.Uint32(magic[:]) {
	case fatMagic, fatMagic64:
		wide := binary.BigEndian.Uint32(magic[:]) == fatMagic64
		count := int(binary.BigEndian.Uint32(magic[4:]))
		if count > 64 {
			return nil, E.New("a universal file of ", count, " slices")
		}
		entrySize := 20
		if wide {
			entrySize = 32
		}
		entries := make([]byte, count*entrySize)
		if _, err := reader.ReadAt(entries, 8); err != nil {
			return nil, E.Cause(err, "read the universal header")
		}
		for index := range count {
			entry := entries[index*entrySize:]
			if binary.BigEndian.Uint32(entry) != cpuTypeARM64 {
				continue
			}
			offset, size := uint64(binary.BigEndian.Uint32(entry[8:])), uint64(binary.BigEndian.Uint32(entry[12:]))
			if wide {
				offset, size = binary.BigEndian.Uint64(entry[8:]), binary.BigEndian.Uint64(entry[16:])
			}
			return openThin(io.NewSectionReader(reader, int64(offset), int64(size)), 0, nil)
		}
		return nil, E.New("the universal file has no arm64 slice")
	}
	return openThin(reader, 0, nil)
}

// openThin parses the header and load commands at headerOffset of headers, which is the
// reader of file offsets unless the image is read from memory, where the header is read at
// its load address and the rest through the segments.
func openThin(reader io.ReaderAt, headerOffset int64, headers io.ReaderAt) (*Binary, error) {
	if headers == nil {
		headers = reader
	}
	var header [headerSize]byte
	if _, err := headers.ReadAt(header[:], headerOffset); err != nil {
		return nil, E.Cause(err, "read the Mach-O header")
	}
	if binary.LittleEndian.Uint32(header[:]) != magic64 {
		return nil, E.New("not a 64-bit Mach-O binary: magic ", hex.EncodeToString(header[:4]))
	}
	commandCount, commandsSize := binary.LittleEndian.Uint32(header[16:]), binary.LittleEndian.Uint32(header[20:])
	if commandsSize > commandsLimit {
		return nil, E.New("Mach-O load commands of ", commandsSize, " bytes")
	}
	commands := make([]byte, commandsSize)
	if _, err := headers.ReadAt(commands, headerOffset+headerSize); err != nil {
		return nil, E.Cause(err, "read the Mach-O load commands")
	}
	b := &Binary{FileType: binary.LittleEndian.Uint32(header[12:]), reader: reader}
	var entryOffset uint64
	hasEntry := false
	for range commandCount {
		if len(commands) < 8 {
			return nil, E.New("the Mach-O load commands are cut short")
		}
		command, size := binary.LittleEndian.Uint32(commands), binary.LittleEndian.Uint32(commands[4:])
		if size < 8 || int(size) > len(commands) {
			return nil, E.New("a Mach-O load command of ", size, " bytes")
		}
		body := commands[:size]
		commands = commands[size:]
		switch command {
		case loadSegment64:
			if len(body) < 72 {
				continue
			}
			segment := Segment{
				Name: cString(body[8:24]), Address: binary.LittleEndian.Uint64(body[24:]), Size: binary.LittleEndian.Uint64(body[32:]),
				FileOff: binary.LittleEndian.Uint64(body[40:]), FileSize: binary.LittleEndian.Uint64(body[48:]),
			}
			b.Segments = append(b.Segments, segment)
			sections := int(binary.LittleEndian.Uint32(body[64:]))
			for index := range sections {
				at := 72 + index*80
				if at+80 > len(body) {
					break
				}
				raw := body[at:]
				b.Sections = append(b.Sections, Section{
					Name: cString(raw[:16]), Segment: cString(raw[16:32]), Address: binary.LittleEndian.Uint64(raw[32:]),
					Size: binary.LittleEndian.Uint64(raw[40:]), Offset: binary.LittleEndian.Uint32(raw[48:]), Flags: binary.LittleEndian.Uint32(raw[64:]),
				})
			}
		case loadSymtab:
			if len(body) >= 24 {
				b.symbolOffset, b.symbolCount = binary.LittleEndian.Uint32(body[8:]), binary.LittleEndian.Uint32(body[12:])
				b.stringOffset, b.stringSize = binary.LittleEndian.Uint32(body[16:]), binary.LittleEndian.Uint32(body[20:])
			}
		case loadUUID:
			if len(body) >= 24 {
				b.UUID = formatUUID(body[8:24])
			}
		case loadMain:
			if len(body) >= 16 {
				entryOffset, hasEntry = binary.LittleEndian.Uint64(body[8:]), true
			}
		case loadFunctionStarts:
			if len(body) >= 16 {
				b.startsOffset, b.startsSize = binary.LittleEndian.Uint32(body[8:]), binary.LittleEndian.Uint32(body[12:])
			}
		}
	}
	if hasEntry {
		b.Entry = b.TextAddress() + entryOffset
	}
	return b, nil
}

func cString(raw []byte) string {
	if end := strings.IndexByte(string(raw), 0); end >= 0 {
		return string(raw[:end])
	}
	return string(raw)
}

func formatUUID(raw []byte) string {
	text := strings.ToUpper(hex.EncodeToString(raw))
	return text[:8] + "-" + text[8:12] + "-" + text[12:16] + "-" + text[16:20] + "-" + text[20:]
}

// Symbol is a function or a datum a binary names, at the address its file asks for.
type Symbol struct {
	Address uint64
	Name    string
	// nameOffset is where the name is in the string table, for a name not read yet.
	nameOffset uint32
}

// symbolTableLimit bounds the symbol and string tables read whole: a binary of the shared
// cache names one string table for every library, hundreds of megabytes of it.
const symbolTableLimit = 64 << 20

// Symbols reads the binary's defined symbols, sorted by address. names tells whether their
// names are read too, with the whole string table; without, Name reads each on demand, which
// suits an image read from a device's memory.
func (b *Binary) Symbols(names bool) ([]Symbol, error) {
	if b.symbolCount == 0 {
		return nil, nil
	}
	size := int64(b.symbolCount) * nlistSize
	if size > symbolTableLimit {
		return nil, E.New("a symbol table of ", b.symbolCount, " symbols")
	}
	table := make([]byte, size)
	if _, err := b.reader.ReadAt(table, int64(b.symbolOffset)); err != nil {
		return nil, E.Cause(err, "read the symbol table")
	}
	var stringTable []byte
	if names {
		if b.stringSize > symbolTableLimit {
			return nil, E.New("a string table of ", b.stringSize, " bytes")
		}
		stringTable = make([]byte, b.stringSize)
		if _, err := b.reader.ReadAt(stringTable, int64(b.stringOffset)); err != nil {
			return nil, E.Cause(err, "read the string table")
		}
	}
	out := make([]Symbol, 0, b.symbolCount)
	for index := range int(b.symbolCount) {
		entry := table[index*nlistSize:]
		nameOffset, kind, address := binary.LittleEndian.Uint32(entry), entry[4], binary.LittleEndian.Uint64(entry[8:])
		// Debugging entries and the ones defined elsewhere name no address of this binary.
		if kind&nlistStab != 0 || kind&nlistType != nlistInSect || address == 0 {
			continue
		}
		symbol := Symbol{Address: address, nameOffset: nameOffset}
		if names && int(nameOffset) < len(stringTable) {
			symbol.Name = cString(stringTable[nameOffset:])
		}
		out = append(out, symbol)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Address < out[j].Address })
	return out, nil
}

// namesLimit bounds the part of the string table LoadNames reads at once.
const namesLimit = 24 << 20

// LoadNames reads the names of symbols read without them, in one read of the part of the
// string table they span: a library of the shared cache keeps its names together in the
// cache's one table.
func (b *Binary) LoadNames(symbols []Symbol) error {
	low, high := ^uint32(0), uint32(0)
	for _, symbol := range symbols {
		if symbol.Name != "" || symbol.nameOffset >= b.stringSize {
			continue
		}
		low, high = min(low, symbol.nameOffset), max(high, symbol.nameOffset)
	}
	if low > high {
		return nil
	}
	// The last name runs past its offset; a mangled name is a few hundred bytes at most.
	end := min(uint64(high)+1024, uint64(b.stringSize))
	if end-uint64(low) > namesLimit {
		return E.New("the symbol names span ", end-uint64(low), " bytes of the string table")
	}
	data := make([]byte, end-uint64(low))
	if n, err := b.reader.ReadAt(data, int64(b.stringOffset)+int64(low)); err != nil && n < len(data)-1024 {
		return E.Cause(err, "read the symbol names")
	}
	for index := range symbols {
		symbol := &symbols[index]
		if symbol.Name != "" || symbol.nameOffset < low || symbol.nameOffset > high {
			continue
		}
		symbol.Name = cString(data[symbol.nameOffset-low:])
	}
	return nil
}

// SymbolName reads the name of a symbol whose name was not read with the table.
func (b *Binary) SymbolName(symbol Symbol) (string, error) {
	if symbol.Name != "" {
		return symbol.Name, nil
	}
	if symbol.nameOffset >= b.stringSize {
		return "", E.New("a symbol name outside the string table")
	}
	// A name is short; a mangled Swift one runs to a few hundred bytes.
	var name []byte
	for chunk := 128; len(name) < 4096; chunk *= 2 {
		length := min(chunk, int(b.stringSize-symbol.nameOffset)-len(name))
		if length <= 0 {
			break
		}
		part := make([]byte, length)
		n, err := b.reader.ReadAt(part, int64(b.stringOffset)+int64(symbol.nameOffset)+int64(len(name)))
		if n == 0 && err != nil {
			return "", E.Cause(err, "read a symbol's name")
		}
		part = part[:n]
		if end := strings.IndexByte(string(part), 0); end >= 0 {
			return string(append(name, part[:end]...)), nil
		}
		name = append(name, part...)
		if n < length {
			break
		}
	}
	return string(name), nil
}

// FunctionStarts reads the addresses at which the binary's functions start, sorted: the
// LC_FUNCTION_STARTS data is the offset of the first from __TEXT, then each one's distance
// from the one before, as ULEB128 numbers ending at a zero.
func (b *Binary) FunctionStarts() ([]uint64, error) {
	if b.startsSize == 0 {
		return nil, nil
	}
	if b.startsSize > symbolTableLimit {
		return nil, E.New("function starts of ", b.startsSize, " bytes")
	}
	data := make([]byte, b.startsSize)
	if _, err := b.reader.ReadAt(data, int64(b.startsOffset)); err != nil {
		return nil, E.Cause(err, "read the function starts")
	}
	var starts []uint64
	address := b.TextAddress()
	for len(data) > 0 {
		delta, n := binary.Uvarint(data)
		if n <= 0 || delta == 0 {
			break
		}
		data = data[n:]
		address += delta
		starts = append(starts, address)
	}
	return starts, nil
}

// memoryImage reads an image loaded in a process by the file offsets its load commands
// use: each segment's bytes are at its address moved by the image's slide.
type memoryImage struct {
	read     func(address uint64, length int) ([]byte, error)
	segments []Segment
	slide    uint64
}

func (m *memoryImage) ReadAt(p []byte, offset int64) (int, error) {
	for _, segment := range m.segments {
		if segment.FileSize == 0 || uint64(offset) < segment.FileOff || uint64(offset) >= segment.FileOff+segment.FileSize {
			continue
		}
		address := segment.Address + m.slide + uint64(offset) - segment.FileOff
		data, err := m.read(address, len(p))
		n := copy(p, data)
		if err == nil && n < len(p) {
			err = io.ErrUnexpectedEOF
		}
		return n, err
	}
	return 0, E.New("file offset ", offset, " is in no segment of the image")
}

// headerReader reads an image's header and load commands at its load address.
type headerReader struct {
	read func(address uint64, length int) ([]byte, error)
}

func (h headerReader) ReadAt(p []byte, address int64) (int, error) {
	data, err := h.read(uint64(address), len(p))
	n := copy(p, data)
	if err == nil && n < len(p) {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// OpenMemory reads the layout of an image loaded in a process at loadAddress, through read,
// which reads the process's memory. Its symbols are then read from the process too.
func OpenMemory(read func(address uint64, length int) ([]byte, error), loadAddress uint64) (*Binary, error) {
	image := &memoryImage{read: read}
	b, err := openThin(image, int64(loadAddress), headerReader{read})
	if err != nil {
		return nil, err
	}
	image.segments = b.Segments
	image.slide = loadAddress - b.TextAddress()
	return b, nil
}
