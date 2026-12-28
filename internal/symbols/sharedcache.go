package symbols

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	E "github.com/sagernet/sing/common/exceptions"
)

// The dyld shared cache holds every system library in one file, and keeps the names of
// their local symbols, the functions they do not export, apart in a file of its own beside
// it, the cache's name with ".symbols": a library in memory names those "<redacted>". That
// file is a cache file whose header tells where its local symbols are: a table of the
// libraries by the offset of each one's header from the cache's start, one array of symbol
// entries for all of them, and one pool of names (dyld, cache-builder/dyld_cache_format.h:
// dyld_cache_header.localSymbolsOffset, dyld_cache_local_symbols_info,
// dyld_cache_local_symbols_entry_64; the layout read from the file of iPhone18,2, iOS 27.0.1).
const (
	cacheMagic               = "dyld_v"
	cacheHeaderLength        = 0x70
	cacheLocalSymbolsOffset  = 0x48
	cacheUUIDOffset          = 0x58
	cacheLocalInfoLength     = 24
	cacheLocalEntryLength    = 16
	cacheLibrariesMost       = 1 << 16
	cacheSymbolsOfALibrary   = 4 << 20
	cacheNameFirstRead       = 256
	cacheNameMost            = 4096
	cacheIndexFile           = "index"
	cacheIndexMagic          = "swipt cache symbols 1\n"
	cacheSymbolsExtension    = ".nlist"
	cacheNamesExtension      = ".names"
	cacheNameRecordHeader    = 6
	cacheSectionSymbol       = 0x0e
	cacheSymbolTypeMask      = 0x0e
	cacheDebuggingSymbolMask = 0xe0
)

// CacheSource opens a shared cache's symbols file for reading: a copy on this computer, or
// the file as a process of the device maps it.
type CacheSource func() (io.ReaderAt, error)

// CacheSymbols names the local symbols of a shared cache's libraries. The parts of the
// symbols file it reads are kept in a folder: the table of libraries, each library's symbol
// entries when one of its addresses is first asked for, and each name as it is read. So a
// library costs one read of its entries, a name one small read, and both only once.
type CacheSymbols struct {
	folder string

	access    sync.Mutex
	loaded    bool
	uuid      string
	symbols   int64
	names     int64
	namesSize int64
	libraries []cacheLibrary
	tables    map[uint64]*cacheTable
}

// cacheLibrary is a library's part of the symbol entries.
type cacheLibrary struct {
	// offset is the library's header's distance from the cache's start.
	offset uint64
	start  uint32
	count  uint32
}

// cacheTable is a library's local symbols sorted by address, with the names read so far.
type cacheTable struct {
	addresses []uint64
	names     []uint32
	known     map[uint32]string
	file      *os.File
	err       error
}

// NewCacheSymbols keeps what is read of a cache's symbols file in a folder, one per cache.
func NewCacheSymbols(folder string) *CacheSymbols {
	return &CacheSymbols{folder: folder, tables: make(map[uint64]*cacheTable)}
}

// UUID is the symbols file's identifier, empty until its table of libraries was read.
func (c *CacheSymbols) UUID() string {
	c.access.Lock()
	defer c.access.Unlock()
	return c.uuid
}

// Close lets the folder's files go.
func (c *CacheSymbols) Close() {
	c.access.Lock()
	defer c.access.Unlock()
	for _, table := range c.tables {
		if table.file != nil {
			table.file.Close()
			table.file = nil
		}
	}
}

// Lookup names the local symbol an address is in: library is the offset of the library's
// header from the cache's start, and address the address as the cache's file has it, before
// the cache was slid. The symbols file is opened through source only for what the folder
// lacks; with a nil source only what the folder holds answers.
func (c *CacheSymbols) Lookup(source CacheSource, library, address uint64) (name string, start uint64, found bool) {
	c.access.Lock()
	defer c.access.Unlock()
	var file io.ReaderAt
	open := func() (io.ReaderAt, error) {
		if file != nil {
			return file, nil
		}
		if source == nil {
			return nil, os.ErrNotExist
		}
		opened, err := source()
		if err != nil {
			return nil, err
		}
		file = opened
		return file, nil
	}
	if err := c.load(open); err != nil {
		return "", 0, false
	}
	table := c.table(open, library)
	if table == nil || table.err != nil {
		return "", 0, false
	}
	index := sort.Search(len(table.addresses), func(i int) bool { return table.addresses[i] > address })
	if index == 0 {
		return "", 0, false
	}
	// Several symbols may share an address; the first one is taken.
	index--
	for index > 0 && table.addresses[index-1] == table.addresses[index] {
		index--
	}
	start = table.addresses[index]
	offset := table.names[index]
	name, known := table.known[offset]
	if !known {
		var err error
		if name, err = c.readName(open, offset); err != nil {
			return "", 0, false
		}
		table.known[offset] = name
		table.keep(offset, name)
	}
	if name == "" || name == redactedName {
		return "", 0, false
	}
	return displayName(name), start, true
}

// FileRange is a run of bytes of a file.
type FileRange struct {
	Offset int64
	Length int
}

// PartsReader reads several parts of a file at once, which over a slow link takes as long as
// one. A part that cannot be read whole is answered as far as it was.
type PartsReader func(parts []FileRange) ([][]byte, error)

func (r PartsReader) ReadAt(p []byte, offset int64) (int, error) {
	parts, err := r([]FileRange{{offset, len(p)}})
	if err != nil {
		return 0, err
	}
	n := copy(p, parts[0])
	if n < len(p) {
		return n, io.ErrUnexpectedEOF
	}
	return n, nil
}

// AllOf reads every local symbol of several libraries with its name, for a debugger that
// wants them in files. A library is named by the offset of its header, as for Lookup, and
// the names it has are nearly all together in the pool.
func (c *CacheSymbols) AllOf(read PartsReader, libraries []uint64) (map[uint64][]Symbol, error) {
	c.access.Lock()
	defer c.access.Unlock()
	if err := c.load(func() (io.ReaderAt, error) { return read, nil }); err != nil {
		return nil, err
	}
	out := make(map[uint64][]Symbol, len(libraries))
	var present []uint64
	var parts []FileRange
	for _, library := range libraries {
		// A library the file does not list has no local symbols.
		out[library] = nil
		if entry, found := c.entry(library); found && entry.count > 0 && entry.count <= cacheSymbolsOfALibrary {
			present = append(present, library)
			parts = append(parts, FileRange{c.symbols + int64(entry.start)*nlistSize, int(entry.count) * nlistSize})
		}
	}
	tables, err := read(parts)
	if err != nil {
		return nil, err
	}
	lists := make([][]Symbol, len(present))
	pools := make([]FileRange, len(present))
	for index := range present {
		if len(tables[index]) == 0 {
			return nil, E.New("a library's local symbols could not be read")
		}
		lists[index], pools[index] = SymbolEntries(tables[index]), FileRange{c.names, int(c.namesSize)}
	}
	if err = NameAll(lists, pools, read); err != nil {
		return nil, err
	}
	for index, library := range present {
		out[library] = slices.DeleteFunc(lists[index], func(symbol Symbol) bool { return symbol.Name == "" || symbol.Name == redactedName })
	}
	return out, nil
}

// entry finds a library in the table of libraries.
func (c *CacheSymbols) entry(library uint64) (cacheLibrary, bool) {
	index := sort.Search(len(c.libraries), func(i int) bool { return c.libraries[i].offset >= library })
	if index == len(c.libraries) || c.libraries[index].offset != library {
		return cacheLibrary{}, false
	}
	return c.libraries[index], true
}

// load reads the table of libraries: from the folder, else from the symbols file, which is
// then written to the folder.
func (c *CacheSymbols) load(open CacheSource) error {
	if c.loaded {
		return nil
	}
	path := filepath.Join(c.folder, cacheIndexFile)
	data, err := os.ReadFile(path)
	if err == nil && c.parseIndex(data) == nil {
		c.loaded = true
		return nil
	}
	file, err := open()
	if err != nil {
		return err
	}
	header := make([]byte, cacheHeaderLength)
	if _, err = file.ReadAt(header, 0); err != nil {
		return E.Cause(err, "read the symbols file's header")
	}
	if !bytes.HasPrefix(header, []byte(cacheMagic)) {
		return E.New("not a shared cache file")
	}
	local := int64(binary.LittleEndian.Uint64(header[cacheLocalSymbolsOffset:]))
	localSize := int64(binary.LittleEndian.Uint64(header[cacheLocalSymbolsOffset+8:]))
	if local <= 0 || localSize < cacheLocalInfoLength {
		return E.New("the cache file holds no local symbols")
	}
	info := make([]byte, cacheLocalInfoLength)
	if _, err = file.ReadAt(info, local); err != nil {
		return E.Cause(err, "read the local symbols' description")
	}
	symbolsOffset, namesOffset := binary.LittleEndian.Uint32(info), binary.LittleEndian.Uint32(info[8:])
	namesSize := binary.LittleEndian.Uint32(info[12:])
	entriesOffset, entriesCount := binary.LittleEndian.Uint32(info[16:]), binary.LittleEndian.Uint32(info[20:])
	if entriesCount == 0 || entriesCount > cacheLibrariesMost {
		return E.New("the cache file lists ", entriesCount, " libraries")
	}
	entries := make([]byte, int(entriesCount)*cacheLocalEntryLength)
	if _, err = file.ReadAt(entries, local+int64(entriesOffset)); err != nil {
		return E.Cause(err, "read the libraries of the symbols file")
	}
	index := []byte(cacheIndexMagic)
	index = append(index, header[cacheUUIDOffset:cacheUUIDOffset+16]...)
	index = binary.LittleEndian.AppendUint64(index, uint64(local)+uint64(symbolsOffset))
	index = binary.LittleEndian.AppendUint64(index, uint64(local)+uint64(namesOffset))
	index = binary.LittleEndian.AppendUint64(index, uint64(namesSize))
	index = binary.LittleEndian.AppendUint32(index, entriesCount)
	index = append(index, entries...)
	if err = c.parseIndex(index); err != nil {
		return err
	}
	c.loaded = true
	// Kept for the next time; a folder that cannot be written costs the read again.
	if os.MkdirAll(c.folder, 0o755) == nil {
		_ = writeWhole(path, index)
	}
	return nil
}

func (c *CacheSymbols) parseIndex(data []byte) error {
	fixed := len(cacheIndexMagic) + 16 + 8 + 8 + 8 + 4
	if len(data) < fixed || string(data[:len(cacheIndexMagic)]) != cacheIndexMagic {
		return E.New("not a table of a cache's libraries")
	}
	data = data[len(cacheIndexMagic):]
	identifier := strings.ToUpper(hex.EncodeToString(data[:16]))
	c.uuid = identifier[:8] + "-" + identifier[8:12] + "-" + identifier[12:16] + "-" + identifier[16:20] + "-" + identifier[20:]
	c.symbols = int64(binary.LittleEndian.Uint64(data[16:]))
	c.names = int64(binary.LittleEndian.Uint64(data[24:]))
	c.namesSize = int64(binary.LittleEndian.Uint64(data[32:]))
	count := int(binary.LittleEndian.Uint32(data[40:]))
	data = data[44:]
	if count > cacheLibrariesMost || len(data) < count*cacheLocalEntryLength {
		return E.New("the table of a cache's libraries is cut short")
	}
	c.libraries = make([]cacheLibrary, count)
	for index := range c.libraries {
		entry := data[index*cacheLocalEntryLength:]
		c.libraries[index] = cacheLibrary{
			offset: binary.LittleEndian.Uint64(entry),
			start:  binary.LittleEndian.Uint32(entry[8:]),
			count:  binary.LittleEndian.Uint32(entry[12:]),
		}
	}
	sort.Slice(c.libraries, func(i, j int) bool { return c.libraries[i].offset < c.libraries[j].offset })
	return nil
}

// table answers a library's symbols, read from the folder or the symbols file; nil for a
// library the file does not list.
func (c *CacheSymbols) table(open CacheSource, library uint64) *cacheTable {
	if table, found := c.tables[library]; found {
		return table
	}
	entry, found := c.entry(library)
	if !found {
		return nil
	}
	table := &cacheTable{known: make(map[uint32]string)}
	base := filepath.Join(c.folder, strconv.FormatUint(library, 16))
	wanted := int(entry.count) * nlistSize
	data, err := os.ReadFile(base + cacheSymbolsExtension)
	if err != nil || len(data) != wanted {
		if entry.count > cacheSymbolsOfALibrary {
			table.err = E.New("a library with ", entry.count, " local symbols")
			c.tables[library] = table
			return table
		}
		var file io.ReaderAt
		if file, err = open(); err != nil {
			// Not kept: the file may open the next time.
			table.err = err
			return table
		}
		data = make([]byte, wanted)
		if _, err = file.ReadAt(data, c.symbols+int64(entry.start)*nlistSize); err != nil {
			table.err = E.Cause(err, "read a library's local symbols")
			return table
		}
		if os.MkdirAll(c.folder, 0o755) == nil {
			_ = writeWhole(base+cacheSymbolsExtension, data)
		}
	}
	type symbol struct {
		address uint64
		name    uint32
	}
	symbols := make([]symbol, 0, entry.count)
	for offset := 0; offset+nlistSize <= len(data); offset += nlistSize {
		kind := data[offset+4]
		if kind&cacheDebuggingSymbolMask != 0 || kind&cacheSymbolTypeMask != cacheSectionSymbol {
			continue
		}
		symbols = append(symbols, symbol{binary.LittleEndian.Uint64(data[offset+8:]), binary.LittleEndian.Uint32(data[offset:])})
	}
	sort.SliceStable(symbols, func(i, j int) bool { return symbols[i].address < symbols[j].address })
	table.addresses, table.names = make([]uint64, len(symbols)), make([]uint32, len(symbols))
	for index, symbol := range symbols {
		table.addresses[index], table.names[index] = symbol.address, symbol.name
	}
	// The names read before, each a record of its offset in the pool, its length and its bytes.
	if kept, err := os.ReadFile(base + cacheNamesExtension); err == nil {
		for len(kept) >= cacheNameRecordHeader {
			length := int(binary.LittleEndian.Uint16(kept[4:]))
			if len(kept) < cacheNameRecordHeader+length {
				break
			}
			table.known[binary.LittleEndian.Uint32(kept)] = string(kept[cacheNameRecordHeader : cacheNameRecordHeader+length])
			kept = kept[cacheNameRecordHeader+length:]
		}
	}
	table.file, _ = os.OpenFile(base+cacheNamesExtension, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	c.tables[library] = table
	return table
}

// keep adds a name to the library's file of names.
func (t *cacheTable) keep(offset uint32, name string) {
	if t.file == nil || len(name) > cacheNameMost {
		return
	}
	record := binary.LittleEndian.AppendUint32(nil, offset)
	record = binary.LittleEndian.AppendUint16(record, uint16(len(name)))
	record = append(record, name...)
	if _, err := t.file.Write(record); err != nil {
		t.file.Close()
		t.file = nil
	}
}

// readName reads a name of the pool: a short read first, which holds nearly every name, and
// a longer one for the rest.
func (c *CacheSymbols) readName(open CacheSource, offset uint32) (string, error) {
	if int64(offset) >= c.namesSize {
		return "", E.New("a name beyond the pool")
	}
	file, err := open()
	if err != nil {
		return "", err
	}
	for _, length := range []int64{cacheNameFirstRead, cacheNameMost} {
		length = min(length, c.namesSize-int64(offset))
		data := make([]byte, length)
		if _, err = file.ReadAt(data, c.names+int64(offset)); err != nil {
			return "", E.Cause(err, "read a symbol's name")
		}
		if name, _, ended := bytes.Cut(data, []byte{0}); ended {
			return string(name), nil
		}
		if length == cacheNameMost || length == c.namesSize-int64(offset) {
			return string(data), nil
		}
	}
	return "", nil
}

// writeWhole writes a file under another name first, so a reader never finds half of it.
func writeWhole(path string, data []byte) error {
	partial := path + ".partial"
	if err := os.WriteFile(partial, data, 0o644); err != nil {
		return err
	}
	return os.Rename(partial, path)
}
