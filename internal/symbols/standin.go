package symbols

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"slices"

	E "github.com/sagernet/sing/common/exceptions"
)

// Load commands a stand-in rewrites (mach-o/loader.h).
const (
	loadDynamicSymtab  = 0xb
	loadDyldInfo       = 0x22
	loadDyldInfoOnly   = 0x80000022
	loadCodeSignature  = 0x1d
	loadSplitInfo      = 0x1e
	loadDataInCode     = 0x29
	loadSignatureInfo  = 0x2b
	loadLinkerHint     = 0x2e
	loadExportsTrie    = 0x80000033
	loadChainedFixups  = 0x80000034
	loadAtomInfo       = 0x36
	loadFunctionVars   = 0x37
	loadFunctionFixups = 0x38
	loadBuildVersion   = 0x32

	flagInSharedCache = 0x80000000
	symbolExternal    = 0x01

	sectionZeroFill       = 0x1
	sectionGigaZeroFill   = 0xc
	sectionThreadZeroFill = 0x12
	sectionTypeMask       = 0xff
)

// StandIn writes a file that stands for a library of a device's shared cache, for a debugger
// that looks for the library on this computer: the library's own header, which gives its
// identity, segments and sections, and the names of its symbols. The sections hold no bytes,
// so the debugger reads code and data from the process, as it would for a library it found no
// file of; what it is spared is reading each library's symbols from the device's memory.
//
// header is the library's Mach-O header with its load commands, as the process maps them;
// exported and local are its symbols at the addresses the header uses, and starts the bytes
// of its LC_FUNCTION_STARTS.
func StandIn(header []byte, exported, local []Symbol, starts []byte) ([]byte, error) {
	if len(header) < headerSize || binary.LittleEndian.Uint32(header) != magic64 {
		return nil, E.New("not the header of a 64-bit Mach-O binary")
	}
	count, size := binary.LittleEndian.Uint32(header[16:]), binary.LittleEndian.Uint32(header[20:])
	if int(size)+headerSize > len(header) {
		return nil, E.New("the load commands take ", size, " bytes, of which ", len(header)-headerSize, " are there")
	}
	out := slices.Clone(header[:headerSize+size])
	// A file of its own is read by its file offsets; one marked as part of the shared cache
	// would be read by the cache's.
	binary.LittleEndian.PutUint32(out[24:], binary.LittleEndian.Uint32(out[24:])&^flagInSharedCache)
	binaryLayout, err := openThin(bytes.NewReader(out), 0, nil)
	if err != nil {
		return nil, err
	}
	pad := func() {
		for len(out)%16 != 0 {
			out = append(out, 0)
		}
	}
	pad()
	linkEdit := uint64(len(out))
	names := []byte{0}
	addSymbols := func(list []Symbol, kind byte) uint32 {
		list = slices.Clone(list)
		slices.SortStableFunc(list, func(a, b Symbol) int { return cmp.Compare(a.Address, b.Address) })
		written := uint32(0)
		for _, symbol := range list {
			section := binaryLayout.sectionNumber(symbol.Address)
			if section == 0 || symbol.Name == "" || symbol.Name == redactedName {
				continue
			}
			out = binary.LittleEndian.AppendUint32(out, uint32(len(names)))
			out = append(out, nlistInSect|kind, section, 0, 0)
			out = binary.LittleEndian.AppendUint64(out, symbol.Address)
			names = append(append(names, symbol.Name...), 0)
			written++
		}
		return written
	}
	symbolsAt := uint32(len(out))
	locals := addSymbols(local, 0)
	exports := addSymbols(exported, symbolExternal)
	namesAt := uint32(len(out))
	out = append(out, names...)
	pad()
	startsAt := uint32(len(out))
	out = append(out, starts...)
	pad()
	at := headerSize
	for range count {
		if at+8 > headerSize+int(size) {
			return nil, E.New("the load commands are cut short")
		}
		command, length := binary.LittleEndian.Uint32(out[at:]), int(binary.LittleEndian.Uint32(out[at+4:]))
		if length < 8 || at+length > headerSize+int(size) {
			return nil, E.New("a load command of ", length, " bytes")
		}
		body := out[at : at+length]
		at += length
		words := func(from int, values ...uint32) {
			for index, value := range values {
				if from+4*index+4 <= len(body) {
					binary.LittleEndian.PutUint32(body[from+4*index:], value)
				}
			}
		}
		switch command {
		case loadSegment64:
			if len(body) < 72 {
				return nil, E.New("a segment command of ", len(body), " bytes")
			}
			offset, length := uint64(0), uint64(0)
			switch cString(body[8:24]) {
			case "__TEXT":
				length = linkEdit
			case "__LINKEDIT":
				offset, length = linkEdit, uint64(len(out))-linkEdit
			}
			binary.LittleEndian.PutUint64(body[40:], offset)
			binary.LittleEndian.PutUint64(body[48:], length)
			for section := 72; section+80 <= len(body); section += 80 {
				// Without an offset in the file, a section is one whose bytes are not in it. One
				// that is filled with zeros would read as zeros though, whatever the process has
				// there, so it becomes an ordinary one.
				clear(body[section+48 : section+52])
				clear(body[section+56 : section+64])
				flags := binary.LittleEndian.Uint32(body[section+64:])
				switch flags & sectionTypeMask {
				case sectionZeroFill, sectionGigaZeroFill, sectionThreadZeroFill:
					binary.LittleEndian.PutUint32(body[section+64:], flags&^sectionTypeMask)
				}
			}
		case loadBuildVersion:
			// LLDB compiles a Swift expression for the architecture of the library the process
			// stands in when that tells the oldest system it runs on. The system's are of arm64e,
			// which an app is not: with none told it takes the app's.
			words(12, 0)
		case loadSymtab:
			words(8, symbolsAt, locals+exports, namesAt, uint32(len(names)))
		case loadDynamicSymtab:
			clear(body[8:])
			words(8, 0, locals, locals, exports, locals+exports, 0)
		case loadFunctionStarts:
			words(8, startsAt, uint32(len(starts)))
		case loadDyldInfo, loadDyldInfoOnly, loadCodeSignature, loadSplitInfo, loadDataInCode, loadSignatureInfo, loadLinkerHint,
			loadExportsTrie, loadChainedFixups, loadAtomInfo, loadFunctionVars, loadFunctionFixups:
			clear(body[8:])
		}
	}
	return out, nil
}

// sectionNumber is the number, from 1, of the section an address is in, or 0.
func (b *Binary) sectionNumber(address uint64) byte {
	for index, section := range b.Sections {
		if address >= section.Address && address < section.Address+section.Size && index < 255 {
			return byte(index + 1)
		}
	}
	return 0
}

// FilePart is a run of bytes of a binary's file.
type FilePart struct {
	Offset, Size uint32
}

// Parts are where a binary keeps what names its addresses.
type Parts struct {
	// Symbols are the entries of its symbol table, Names the string table they name symbols
	// in, and Starts its LC_FUNCTION_STARTS.
	Symbols, Names, Starts FilePart
}

// OpenHeader reads the layout of a binary from its header and load commands alone.
func OpenHeader(header []byte) (*Binary, error) {
	return openThin(bytes.NewReader(header), 0, nil)
}

// HeaderSize is how long the header at the start of data is, with its load commands.
func HeaderSize(data []byte) (int, error) {
	if len(data) < headerSize || binary.LittleEndian.Uint32(data) != magic64 {
		return 0, E.New("not the header of a 64-bit Mach-O binary")
	}
	size := binary.LittleEndian.Uint32(data[20:])
	if size > commandsLimit {
		return 0, E.New("Mach-O load commands of ", size, " bytes")
	}
	return headerSize + int(size), nil
}

// Parts tells where the binary's symbols are.
func (b *Binary) Parts() Parts {
	return Parts{
		Symbols: FilePart{b.symbolOffset, b.symbolCount * nlistSize}, Names: FilePart{b.stringOffset, b.stringSize}, Starts: FilePart{b.startsOffset, b.startsSize},
	}
}

// AddressOf is where a part of the binary's file is mapped, at the addresses the file asks for.
func (b *Binary) AddressOf(offset uint64) (address uint64, found bool) {
	for _, segment := range b.Segments {
		if segment.FileSize != 0 && offset >= segment.FileOff && offset < segment.FileOff+segment.FileSize {
			return segment.Address + offset - segment.FileOff, true
		}
	}
	return 0, false
}

// NameSpan is the part of the string table that holds the names of symbols read without them.
func (b *Binary) NameSpan(symbols []Symbol) FilePart {
	low, high := ^uint32(0), uint32(0)
	for _, symbol := range symbols {
		if symbol.Name == "" && symbol.nameOffset < b.stringSize {
			low, high = min(low, symbol.nameOffset), max(high, symbol.nameOffset)
		}
	}
	if low > high {
		return FilePart{}
	}
	// The last name runs past its offset; a mangled name is a few hundred bytes at most.
	return FilePart{low, uint32(min(uint64(high)+1024, uint64(b.stringSize)) - uint64(low))}
}

const (
	// nameGap is how far apart names may be and still be read at once, and nameRun the longest
	// such read.
	nameGap = 2 << 10
	nameRun = 512 << 10
	// nameUsual is a length nearly every name stays under, and nameLongest one that all do:
	// SwiftUI has mangled names of thousands of bytes.
	nameUsual   = 512
	nameLongest = 16 << 10
)

// nameParts are the parts of a string table that hold the names symbols lack, each name read
// up to a length. A library of the shared cache has most of its names together, and a few
// that it shares with others anywhere in the cache's one table: from the first to the last
// they span nearly all of it.
func nameParts(symbols []Symbol, tableSize int64, length int) []FileRange {
	offsets := make([]uint32, 0, len(symbols))
	for _, symbol := range symbols {
		if symbol.Name == "" && int64(symbol.nameOffset) < tableSize {
			offsets = append(offsets, symbol.nameOffset)
		}
	}
	slices.Sort(offsets)
	offsets = slices.Compact(offsets)
	var parts []FileRange
	for start := 0; start < len(offsets); {
		end := start + 1
		for end < len(offsets) && offsets[end]-offsets[end-1] < nameGap && offsets[end]-offsets[start] < nameRun {
			end++
		}
		parts = append(parts, FileRange{int64(offsets[start]), int(min(int64(offsets[end-1]-offsets[start])+int64(length), tableSize-int64(offsets[start])))})
		start = end
	}
	return parts
}

// NameAll reads the names several lists of symbols lack. tables are where the string table of
// each list is in the file read reads, in one part for each.
func NameAll(lists [][]Symbol, tables []FileRange, read PartsReader) error {
	for _, length := range []int{nameUsual, nameLongest} {
		var parts []FileRange
		var owners []int
		for index, symbols := range lists {
			for _, part := range nameParts(symbols, int64(tables[index].Length), length) {
				parts = append(parts, FileRange{tables[index].Offset + part.Offset, part.Length})
				owners = append(owners, index)
			}
		}
		if len(parts) == 0 {
			return nil
		}
		data, err := read(parts)
		if err != nil {
			return err
		}
		for index, part := range parts {
			NameSymbols(lists[owners[index]], data[index], uint32(part.Offset-tables[owners[index]].Offset))
		}
	}
	return nil
}

// NameSymbols gives symbols their names from a part of the string table that starts at offset.
// A name the part ends in the middle of is left for another.
func NameSymbols(symbols []Symbol, names []byte, offset uint32) {
	for index := range symbols {
		symbol := &symbols[index]
		if symbol.Name != "" || symbol.nameOffset < offset || symbol.nameOffset-offset >= uint32(len(names)) {
			continue
		}
		if name, _, ends := bytes.Cut(names[symbol.nameOffset-offset:], []byte{0}); ends {
			symbol.Name = string(name)
		}
	}
}
