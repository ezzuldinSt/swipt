package debugger

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
	"github.com/swipt-automation/swipt/internal/symbols"
)

// A system library in the process names only the symbols it exports; the rest, most of
// the functions a stack passes through, read "<redacted>", and their names are in a file
// beside the shared cache on the device, a gigabyte that a development environment copies
// to the computer before it names a frame. The session reads it in place instead: it has
// the process map the file, which an app's sandbox allows, and reads through the debugger
// only the parts a stack asks for, which are kept on this computer by the cache's
// identifier. A copy of the whole file on this computer serves the same when there is one.

const (
	// cacheSymbolsSuffix is what the symbols file's name adds to the cache's.
	cacheSymbolsSuffix = ".symbols"
	// cacheFilesFolder holds whole symbols files, each named by its identifier.
	cacheFilesFolder = "files"
	// cacheHeaderRead is how much of the cache's header is searched for the identifier of
	// its symbols file.
	cacheHeaderRead = 0x400

	openReadOnly  = 0
	seekEnd       = 2
	protectRead   = 1
	mapPrivate    = 2
	unmapWithin   = 3
	symbolsAtMost = 8 << 30
)

// CacheSymbolsPath is where a whole symbols file is kept under the folder of the system's
// symbols: named by the file's identifier, 32 hexadecimal digits.
func CacheSymbolsPath(folder, identifier string) string {
	return filepath.Join(folder, cacheFilesFolder, identifier+cacheSymbolsSuffix)
}

// cacheState is what the session knows of the process's shared cache.
type cacheState struct {
	// folder is where the parts read of caches' symbols files are kept; empty leaves the
	// libraries' local symbols unnamed.
	folder string
	// checked tells that the process was asked for its cache, and present that it has one.
	checked, present bool
	base, size       uint64
	path             string
	uuid             string
	symbols          *symbols.CacheSymbols
	// local is a whole symbols file on this computer, when there is one for the cache.
	local       *os.File
	localLooked bool
	// mapping is where the process maps the symbols file, and mapped how many bytes.
	mapping, mapped uint64
	// denied tells that the process may not open the file, and refused that mapping it
	// failed at this stop, so it is not tried again before the process has run.
	denied, refused bool
	// naming tells that a stack is being named for its reader, which is when the process
	// may be called into to map the file.
	naming bool
	// looking tells that a name is being looked up: mapping the file calls into the
	// process, and a call that fails names where it stopped, which must not look again.
	looking bool
}

// SetSystemSymbols names the local symbols of the system's libraries, keeping what is read
// of their names in a folder.
func (s *Session) SetSystemSymbols(folder string) {
	s.cache.folder = folder
}

// sharedCache asks debugserver for the process's shared cache, once.
func (s *Session) sharedCache(ctx context.Context) bool {
	if s.cache.checked {
		return s.cache.present
	}
	s.cache.checked = true
	// A process that has not started yet tells none: it is asked again after it ran.
	info, found, err := readSharedCache(ctx, s.client)
	if err != nil || !found {
		return false
	}
	s.cache.base, s.cache.size, s.cache.path, s.cache.uuid = info.base, info.size, info.path, info.uuid
	s.cache.symbols = symbols.NewCacheSymbols(filepath.Join(s.cache.folder, info.uuid))
	s.cache.present = true
	return true
}

type sharedCacheInfo struct {
	base, size uint64
	path, uuid string
}

// readSharedCache asks debugserver where a process's shared cache is and which it is.
func readSharedCache(ctx context.Context, process debugserver.Process) (cache sharedCacheInfo, found bool, err error) {
	reply, err := process.Ask(ctx, "jGetSharedCacheInfo:{}")
	if err != nil {
		return cache, false, err
	}
	var info struct {
		Base    uint64 `json:"shared_cache_base_address"`
		UUID    string `json:"shared_cache_uuid"`
		Path    string `json:"shared_cache_path"`
		Size    uint64 `json:"shared_cache_size"`
		None    bool   `json:"no_shared_cache"`
		Private bool   `json:"shared_cache_private_cache"`
	}
	if reads := json.Unmarshal([]byte(reply), &info) == nil; !reads || info.None || info.Base == 0 || info.UUID == "" {
		return cache, false, nil
	}
	if info.Size == 0 {
		// Older debugservers tell no size: every library above the base is tried.
		info.Size = ^uint64(0) - info.Base
	}
	return sharedCacheInfo{base: info.Base, size: info.Size, path: info.Path, uuid: strings.ToUpper(info.UUID)}, true, nil
}

// systemName names the local symbol of a shared cache library an address is in: address is
// the address less the image's slide.
func (s *Session) systemName(ctx context.Context, image *debugserver.Image, address uint64) (name string, start uint64, found bool) {
	if s.cache.folder == "" || s.cache.looking || !s.sharedCache(ctx) {
		return "", 0, false
	}
	if image.LoadAddress < s.cache.base || image.LoadAddress-s.cache.base >= s.cache.size {
		return "", 0, false
	}
	s.cache.looking = true
	defer func() { s.cache.looking = false }()
	// The file is mapped only for a stack shown to its reader, and never from within a
	// call into the process, whose thread is not where it stopped.
	var source symbols.CacheSource
	if s.cache.naming && s.calls.depth == 0 && !s.cache.denied && !s.cache.refused {
		source = func() (io.ReaderAt, error) { return s.cacheSymbolsFile(ctx) }
	}
	return s.cache.symbols.Lookup(source, image.LoadAddress-s.cache.base, address)
}

// cacheSymbolsFile answers the symbols file for reading: the copy on this computer, else
// the process's mapping of it, made when there is none yet.
func (s *Session) cacheSymbolsFile(ctx context.Context) (io.ReaderAt, error) {
	if !s.cache.localLooked {
		s.cache.localLooked = true
		s.cache.local = s.localCacheSymbols(ctx)
	}
	if s.cache.local != nil {
		return s.cache.local, nil
	}
	if s.cache.mapping == 0 {
		if err := s.mapCacheSymbols(ctx); err != nil {
			s.cache.refused = true
			return nil, err
		}
	}
	return processFile{ctx: ctx, client: s.client, base: s.cache.mapping, size: s.cache.mapped}, nil
}

// localCacheSymbols finds a whole symbols file on this computer that belongs to the
// process's cache: the cache's header, which the process maps at the cache's start, holds
// the identifier of its symbols file, and the files are named by theirs.
func (s *Session) localCacheSymbols(ctx context.Context) *os.File {
	files, _ := filepath.Glob(CacheSymbolsPath(s.cache.folder, "*"))
	if len(files) == 0 {
		return nil
	}
	header, err := s.client.ReadMemory(ctx, s.cache.base, cacheHeaderRead)
	if err != nil {
		return nil
	}
	for _, path := range files {
		identifier, err := hex.DecodeString(strings.ReplaceAll(strings.TrimSuffix(filepath.Base(path), cacheSymbolsSuffix), "-", ""))
		if err != nil || len(identifier) != 16 || !bytes.Contains(header, identifier) {
			continue
		}
		if file, err := os.Open(path); err == nil {
			return file
		}
	}
	return nil
}

// callThread is the thread a call into the process runs on: the stopped one, or the main
// thread of a process paused as it ran, which stopped on no thread in particular.
func (s *Session) callThread(ctx context.Context) (uint64, error) {
	thread := s.LastStop().Thread
	if !s.Interrupted() && thread != 0 {
		return thread, nil
	}
	threads, err := s.client.Threads(ctx)
	if err != nil {
		return 0, err
	}
	for _, candidate := range threads {
		if thread == 0 || candidate.ID < thread {
			thread = candidate.ID
		}
	}
	if thread == 0 {
		return 0, E.New("the process has no thread to call on")
	}
	return thread, nil
}

// mapCacheSymbols has the process map the cache's symbols file for reading.
func (s *Session) mapCacheSymbols(ctx context.Context) error {
	if s.cache.path == "" {
		return E.New("the process does not tell where its shared cache is")
	}
	thread, err := s.callThread(ctx)
	if err != nil {
		return err
	}
	descriptor, err := s.CallNamed(ctx, thread, "open", Text(s.cache.path+cacheSymbolsSuffix), Value(openReadOnly))
	if err != nil {
		return err
	}
	if int32(descriptor) < 0 {
		s.cache.denied = true
		return E.New("the process may not open its shared cache's symbols file")
	}
	size, err := s.CallNamed(ctx, thread, "lseek", Value(descriptor), Value(0), Value(seekEnd))
	if err == nil && (int64(size) <= 0 || size > symbolsAtMost) {
		err = E.New("the symbols file's size reads ", int64(size))
	}
	var address uint64
	if err == nil {
		address, err = s.CallNamed(ctx, thread, "mmap", Value(0), Value(size), Value(protectRead), Value(mapPrivate), Value(descriptor), Value(0))
		if err == nil && (address == 0 || int64(address) == -1) {
			err = E.New("the process could not map the symbols file")
		}
	}
	_, _ = s.CallNamed(ctx, thread, "close", Value(descriptor))
	if err != nil {
		return err
	}
	s.cache.mapping, s.cache.mapped = address, size
	return nil
}

// closeCache lets go of the files that keep the names on this computer.
func (s *Session) closeCache() {
	if s.cache.symbols != nil {
		s.cache.symbols.Close()
	}
	if s.cache.local != nil {
		s.cache.local.Close()
		s.cache.local = nil
	}
}

// releaseCache undoes the mapping in a stopped process before the session lets it go.
func (s *Session) releaseCache(ctx context.Context) {
	s.closeCache()
	if s.cache.mapping == 0 || s.Ended() || s.checkStopped() != nil {
		return
	}
	address, size := s.cache.mapping, s.cache.mapped
	s.cache.mapping, s.cache.mapped = 0, 0
	ctx, cancel := context.WithTimeout(ctx, unmapWithin*time.Second)
	defer cancel()
	if thread, err := s.callThread(ctx); err == nil {
		_, _ = s.CallNamed(ctx, thread, "munmap", Value(address), Value(size))
	}
}

// processFile reads a file the process maps through the debugger.
type processFile struct {
	ctx    context.Context
	client *debugserver.Client
	base   uint64
	size   uint64
}

func (f processFile) ReadAt(p []byte, offset int64) (int, error) {
	if offset < 0 || uint64(offset)+uint64(len(p)) > f.size {
		return 0, io.ErrUnexpectedEOF
	}
	data, err := f.client.ReadMemory(f.ctx, f.base+uint64(offset), len(p))
	n := copy(p, data)
	if err == nil && n < len(p) {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}
