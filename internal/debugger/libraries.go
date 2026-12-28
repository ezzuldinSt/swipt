package debugger

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
	"github.com/swipt-automation/swipt/internal/symbols"
)

// LLDB opens each library a process has loaded from this computer when it finds it there,
// and otherwise reads its symbols from the process's memory, name by name: minutes over
// Wi-Fi for the hundreds an app loads. Xcode copies the device's shared cache for that when
// it first sees a version of iOS. Libraries writes a file for each library instead that
// holds what a debugger looks for, from the few parts of the process's memory that hold it,
// and only for the libraries a process loads, as it loads them.

const (
	// librariesFolder is the folder of a cache's symbols the stand-ins are in, each by the
	// name of its library's file. LLDB looks for a library in the folders of its setting
	// target.exec-search-paths by that name; the root of the device's files, which its
	// platform takes as --sysroot, its builds for Windows do not look at.
	librariesFolder = "Libraries"
	// librariesOfAName is how many libraries of one name there may be: the others of it are
	// in folders of their own beside the first.
	librariesOfAName = 8
	// librariesIndexName is the file in it that lists them.
	librariesIndexName = "libraries.json"
	// headerFirstRead is how much of a library is read for its header, which holds nearly
	// every library's load commands.
	headerFirstRead = 0x2000
	// librariesAtOnce is how many libraries are read together.
	librariesAtOnce   = 128
	symbolsAtMostRead = 32 << 20
	dynamicLinker     = "/usr/lib/dyld"
)

// LibrariesFolder is where the stand-ins for the libraries of a shared cache are, under the
// folder of the system's symbols.
func LibrariesFolder(folder, cacheUUID string) string {
	return filepath.Join(folder, strings.ToUpper(cacheUUID), librariesFolder)
}

// Libraries writes stand-ins for the libraries of a device's shared cache.
type Libraries struct {
	// Local tells the libraries whose local symbols are wanted with their names too, by path:
	// they are most of what a stack passes through in UIKit or SwiftUI. Nil wants none.
	Local func(path string) bool
	// Progress is told as libraries are done.
	Progress func(done, total int)

	folder     string
	uuid       string
	base, size uint64
	index      librariesIndex
	// taken are the files that are some library's, in lower case.
	taken map[string]bool
	names *symbols.CacheSymbols
	// file is a copy of the cache's symbols file on this computer, and mapping where the
	// process maps it, mapped bytes of it; with neither, local symbols stay unnamed.
	file            *os.File
	mapping, mapped uint64
}

// librariesIndex tells what is kept of a cache.
type librariesIndex struct {
	// Libraries are the ones with a stand-in, by their path on the device.
	Libraries map[string]libraryEntry `json:"libraries"`
}

type libraryEntry struct {
	// File is the stand-in, from the folder of them all.
	File string `json:"file"`
	// Named tells that it has the names of the library's local symbols too, or that the
	// library has none.
	Named bool `json:"named,omitempty"`
}

// OpenLibraries opens what is kept of the libraries of a shared cache, by its identifier.
func OpenLibraries(folder, cacheUUID string) *Libraries {
	l := &Libraries{folder: folder, uuid: strings.ToUpper(cacheUUID)}
	if data, err := os.ReadFile(filepath.Join(l.root(), librariesIndexName)); err == nil {
		_ = json.Unmarshal(data, &l.index)
	}
	if l.index.Libraries == nil {
		l.index.Libraries = make(map[string]libraryEntry)
	}
	return l
}

func (l *Libraries) root() string {
	return LibrariesFolder(l.folder, l.uuid)
}

// SearchPaths are the folders a debugger finds the stand-ins in by the names of their files,
// those the process has still to load among them.
func (l *Libraries) SearchPaths() []string {
	paths := []string{l.root()}
	for number := 2; number <= librariesOfAName; number++ {
		paths = append(paths, filepath.Join(l.root(), strconv.Itoa(number)))
	}
	return paths
}

// fileOf is where a library's stand-in goes: the folder of them all, or one beside it when
// another library has its name.
func (l *Libraries) fileOf(library string) (string, bool) {
	if entry, have := l.index.Libraries[library]; have {
		return entry.File, true
	}
	if l.taken == nil {
		l.taken = make(map[string]bool)
		for _, entry := range l.index.Libraries {
			l.taken[strings.ToLower(entry.File)] = true
		}
	}
	name := path.Base(library)
	// A framework's file is in the framework's folder. LLDB finds it there too, and only by
	// that folder does it know that a framework a Swift module links is loaded: otherwise it
	// has the process load each again, for some seconds of every import.
	if parent := path.Base(path.Dir(library)); parent == name+".framework" {
		name = parent + "/" + name
	}
	for number := 1; number <= librariesOfAName; number++ {
		file := name
		if number > 1 {
			file = strconv.Itoa(number) + "/" + name
		}
		if !l.taken[strings.ToLower(file)] {
			l.taken[strings.ToLower(file)] = true
			return file, true
		}
	}
	return "", false
}

// UUID identifies the shared cache.
func (l *Libraries) UUID() string {
	return l.uuid
}

// Len counts the libraries that have a stand-in.
func (l *Libraries) Len() int {
	return len(l.index.Libraries)
}

// LackNames tells whether a library whose local symbols are wanted is there without them.
func (l *Libraries) LackNames() bool {
	for library, entry := range l.index.Libraries {
		if !entry.Named && l.Local != nil && l.Local(library) {
			return true
		}
	}
	return false
}

// ErrOtherCache is answered for a process whose shared cache is not the one of the Libraries,
// as after an update of iOS.
var ErrOtherCache = E.New("the device's system libraries are not the ones kept")

type cachedLibrary struct {
	path   string
	base   uint64
	header []byte
	layout *symbols.Binary
}

// Prepare writes stand-ins for the libraries among a stopped process's images that lack one.
func (l *Libraries) Prepare(ctx context.Context, process debugserver.Process, images []debugserver.Image) error {
	var missing []cachedLibrary
	for _, image := range images {
		entry, have := l.index.Libraries[image.Path]
		upgrade := have && !entry.Named && l.canName() && l.Local != nil && l.Local(image.Path)
		if image.Path != "" && !strings.Contains(image.Path, ".app/") && (!have || upgrade) {
			missing = append(missing, cachedLibrary{path: image.Path, base: image.LoadAddress})
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if l.base == 0 {
		cache, found, err := readSharedCache(ctx, process)
		if err != nil || !found {
			return err
		}
		if cache.uuid != l.uuid {
			return ErrOtherCache
		}
		l.base, l.size = cache.base, cache.size
	}
	missing = slices.DeleteFunc(missing, func(library cachedLibrary) bool { return library.base < l.base || library.base-l.base >= l.size })
	total := len(missing)
	for done := 0; done < total; done += librariesAtOnce {
		if l.Progress != nil {
			l.Progress(done, total)
		}
		part := missing[done:min(done+librariesAtOnce, total)]
		if err := readHeaders(ctx, process, part); err != nil {
			return err
		}
		part = slices.DeleteFunc(slices.Clone(part), func(library cachedLibrary) bool { return library.layout == nil })
		if err := l.write(ctx, process, part); err != nil {
			return err
		}
		// What is written is kept when the rest is not.
		if err := l.writeIndex(); err != nil {
			return err
		}
	}
	if l.Progress != nil && total > 0 {
		l.Progress(total, total)
	}
	return nil
}

func (l *Libraries) writeIndex() error {
	data, err := json.Marshal(l.index)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(l.root(), 0o755); err != nil {
		return err
	}
	file := filepath.Join(l.root(), librariesIndexName)
	if err = os.WriteFile(file+".partial", data, 0o644); err != nil {
		return err
	}
	return os.Rename(file+".partial", file)
}

// canName tells whether the cache's symbols file can be read, which names local symbols.
func (l *Libraries) canName() bool {
	return l.file != nil || l.mapping != 0
}

// readNames reads parts of the cache's symbols file.
func (l *Libraries) readNames(ctx context.Context, process debugserver.Process) symbols.PartsReader {
	return func(parts []symbols.FileRange) ([][]byte, error) {
		if l.file != nil {
			out := make([][]byte, len(parts))
			for index, part := range parts {
				out[index] = make([]byte, part.Length)
				n, err := l.file.ReadAt(out[index], part.Offset)
				if out[index] = out[index][:n]; err != nil && err != io.EOF {
					return nil, err
				}
			}
			return out, nil
		}
		ranges := make([]debugserver.MemoryRange, len(parts))
		for index, part := range parts {
			if part.Offset < 0 || uint64(part.Offset) >= l.mapped {
				return nil, io.ErrUnexpectedEOF
			}
			ranges[index] = debugserver.MemoryRange{Address: l.mapping + uint64(part.Offset), Length: int(min(uint64(part.Length), l.mapped-uint64(part.Offset)))}
		}
		return process.ReadMany(ctx, ranges)
	}
}

// readHeaders reads the headers of libraries. One whose header does not read is left without.
func readHeaders(ctx context.Context, process debugserver.Process, libraries []cachedLibrary) error {
	ranges := make([]debugserver.MemoryRange, len(libraries))
	for index, library := range libraries {
		ranges[index] = debugserver.MemoryRange{Address: library.base, Length: headerFirstRead}
	}
	headers, err := process.ReadMany(ctx, ranges)
	if err != nil {
		return err
	}
	// The few with more load commands than that are read on.
	var longer []int
	ranges = ranges[:0]
	for index, header := range headers {
		if size, err := symbols.HeaderSize(header); err == nil && size > len(header) && len(header) == headerFirstRead {
			longer = append(longer, index)
			ranges = append(ranges, debugserver.MemoryRange{Address: libraries[index].base + headerFirstRead, Length: size - headerFirstRead})
		}
	}
	rest, err := process.ReadMany(ctx, ranges)
	if err != nil {
		return err
	}
	for at, index := range longer {
		headers[index] = append(headers[index], rest[at]...)
	}
	for index := range libraries {
		size, err := symbols.HeaderSize(headers[index])
		if err != nil || size > len(headers[index]) {
			continue
		}
		libraries[index].header = headers[index][:size]
		libraries[index].layout, _ = symbols.OpenHeader(libraries[index].header)
	}
	return nil
}

// write reads what names the addresses of libraries and writes their stand-ins.
func (l *Libraries) write(ctx context.Context, process debugserver.Process, libraries []cachedLibrary) error {
	part := func(library cachedLibrary, offset, size uint32) debugserver.MemoryRange {
		address, found := library.layout.AddressOf(uint64(offset))
		if !found || size == 0 || size > symbolsAtMostRead {
			return debugserver.MemoryRange{}
		}
		return debugserver.MemoryRange{Address: address + library.base - library.layout.TextAddress(), Length: int(size)}
	}
	ranges := make([]debugserver.MemoryRange, 0, 2*len(libraries))
	for _, library := range libraries {
		parts := library.layout.Parts()
		ranges = append(ranges, part(library, parts.Symbols.Offset, parts.Symbols.Size), part(library, parts.Starts.Offset, parts.Starts.Size))
	}
	tables, err := process.ReadMany(ctx, ranges)
	if err != nil {
		return err
	}
	exported := make([][]symbols.Symbol, len(libraries))
	pools := make([]symbols.FileRange, len(libraries))
	for index, library := range libraries {
		exported[index] = symbols.SymbolEntries(tables[2*index])
		names := library.layout.Parts().Names
		if address, found := library.layout.AddressOf(uint64(names.Offset)); found {
			pools[index] = symbols.FileRange{Offset: int64(address + library.base - library.layout.TextAddress()), Length: int(names.Size)}
		}
	}
	// The names are read by their addresses in the process.
	if err = symbols.NameAll(exported, pools, func(parts []symbols.FileRange) ([][]byte, error) {
		ranges := make([]debugserver.MemoryRange, len(parts))
		for index, part := range parts {
			ranges[index] = debugserver.MemoryRange{Address: uint64(part.Offset), Length: part.Length}
		}
		return process.ReadMany(ctx, ranges)
	}); err != nil {
		return err
	}
	var local map[uint64][]symbols.Symbol
	if l.canName() && l.Local != nil {
		var wanted []uint64
		for _, library := range libraries {
			if l.Local(library.path) {
				wanted = append(wanted, library.base-l.base)
			}
		}
		if l.names == nil {
			l.names = symbols.NewCacheSymbols(filepath.Join(l.folder, l.uuid))
		}
		if len(wanted) > 0 {
			// Without them the libraries still have the names they export.
			local, _ = l.names.AllOf(l.readNames(ctx, process), wanted)
			if err = ctx.Err(); err != nil {
				return err
			}
		}
	}
	for index, library := range libraries {
		own, named := local[library.base-l.base]
		data, err := symbols.StandIn(library.header, exported[index], own, tables[2*index+1])
		if err != nil {
			continue
		}
		name, free := l.fileOf(library.path)
		if !free {
			continue
		}
		file := filepath.Join(l.root(), filepath.FromSlash(name))
		if err = os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err = os.WriteFile(file+".partial", data, 0o644); err != nil {
			return err
		}
		if err = os.Rename(file+".partial", file); err != nil {
			return err
		}
		l.index.Libraries[library.path] = libraryEntry{File: name, Named: named}
	}
	return nil
}

// Close lets go of the files it reads.
func (l *Libraries) Close() {
	if l.names != nil {
		l.names.Close()
	}
	if l.file != nil {
		l.file.Close()
	}
}

// Starting tells whether the process is held before its libraries are loaded: none of the
// images is a library then, the dynamic linker aside.
func (s *Session) Starting(ctx context.Context) (bool, error) {
	images, err := s.Images(ctx)
	if err != nil {
		return false, err
	}
	for _, image := range images {
		if (strings.HasPrefix(image.Path, "/usr/lib/") || strings.HasPrefix(image.Path, "/System/")) && image.Path != dynamicLinker {
			return false, nil
		}
	}
	return true, nil
}

// Libraries opens what is kept of the libraries of the stopped process's shared cache. With
// names, the process, which has run already, maps the cache's symbols file for as long as it
// lives, so that the local symbols of the libraries it loads later are named too.
func (s *Session) Libraries(ctx context.Context, names bool) (*Libraries, error) {
	if s.cache.folder == "" {
		return nil, E.New("no folder keeps the system's symbols")
	}
	if !s.sharedCache(ctx) {
		return nil, E.New("the process has no shared cache of system libraries yet")
	}
	l := OpenLibraries(s.cache.folder, s.cache.uuid)
	l.base, l.size = s.cache.base, s.cache.size
	if names {
		// Without the file the libraries still have the names they export.
		if _, err := s.cacheSymbolsFile(ctx); err == nil {
			l.file, l.mapping, l.mapped = s.cache.local, s.cache.mapping, s.cache.mapped
			// They are the libraries' from now on.
			s.cache.local, s.cache.mapping, s.cache.mapped = nil, 0, 0
		}
	}
	return l, nil
}

// Release ends the session and hands its connection on, with the process as it is stopped and
// without the session's breakpoints, for another debugger to take over.
func (s *Session) Release(ctx context.Context) (*debugserver.Client, error) {
	if err := s.checkStopped(); err != nil {
		return nil, err
	}
	s.releaseCache(ctx)
	for address := range s.sites {
		if err := s.client.RemoveBreakpoint(ctx, address); err != nil {
			return nil, E.Cause(err, "take a breakpoint out")
		}
	}
	clear(s.sites)
	s.returnTrap = 0
	s.access.Lock()
	s.ended = true
	s.access.Unlock()
	return s.client, nil
}

// RunToEntry lets a process held at its start run to its executable's entry point, where
// every library it links against is loaded and it can be called into. reached is false when
// it stopped somewhere else first, or ended.
func (s *Session) RunToEntry(ctx context.Context) (event debugserver.StopEvent, reached bool, err error) {
	entry, err := s.EntryAddress(ctx)
	if err != nil {
		return event, false, err
	}
	marker, err := s.AddBreakpoint(ctx, 0, "0x"+strconv.FormatUint(entry, 16))
	if err != nil {
		return event, false, err
	}
	// An app that never reaches its entry point, as one the system holds back, is stopped
	// when the caller gives up: the wait had no end otherwise.
	gaveUp := context.AfterFunc(ctx, func() { _ = s.Interrupt() })
	event, err = s.Continue(ctx)
	gaveUp()
	_ = s.RemoveBreakpoint(context.WithoutCancel(ctx), marker.ID)
	return event, err == nil && event.Kind == debugserver.StopStopped && event.Registers[debugserver.RegisterPC] == entry, err
}

// MainImage is the process's executable.
func (s *Session) MainImage(ctx context.Context) (debugserver.Image, error) {
	image, err := s.mainImage(ctx)
	if err != nil {
		return debugserver.Image{}, err
	}
	return *image, nil
}
