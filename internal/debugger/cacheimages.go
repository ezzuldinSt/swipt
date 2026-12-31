package debugger

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
)

// CacheImage is a library of the shared cache.
type CacheImage struct {
	UUID string `json:"uuid"`
	Path string `json:"path"`
	// Offset is how far its header is from the cache's start, and Size that of its code.
	Offset uint64 `json:"offset"`
	Size   uint64 `json:"size"`
}

// Where the header of a shared cache (dyld_cache_header of dyld's dyld_cache_format.h) has what tells
// of its libraries, and how long an entry of that list is.
const (
	cacheMappingAt    = 0x10
	cacheImagesTextAt = 0x88
	cacheImageText    = 32
	cacheImagesAtMost = 1 << 16
	cachePathAtMost   = 1024
	// cachePathsAtMost is how long all of their paths are together.
	cachePathsAtMost = 16 << 20
)

// CacheImages lists the libraries of the process's shared cache, also those the process has not loaded:
// a process has all of the cache in its memory.
func (s *Session) CacheImages(ctx context.Context) (uuid string, images []CacheImage, err error) {
	if !s.sharedCache(ctx) {
		return "", nil, E.New("the process has no shared cache of system libraries yet")
	}
	read := func(offset uint64, length int) ([]byte, error) {
		parts, err := s.client.ReadMany(ctx, []debugserver.MemoryRange{{Address: s.cache.base + offset, Length: length}})
		if err != nil {
			return nil, err
		}
		if len(parts[0]) < length {
			return parts[0], E.New("the shared cache's header does not read to its end")
		}
		return parts[0], nil
	}
	images, err = cacheImages(read)
	return s.cache.uuid, images, err
}

func cacheImages(read func(offset uint64, length int) ([]byte, error)) ([]CacheImage, error) {
	header, err := read(0, cacheImagesTextAt+16)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(header, []byte("dyld_v1")) {
		return nil, E.New("this is no shared cache")
	}
	mapping, err := read(uint64(binary.LittleEndian.Uint32(header[cacheMappingAt:])), 16)
	if err != nil {
		return nil, err
	}
	start, length := binary.LittleEndian.Uint64(mapping), binary.LittleEndian.Uint64(mapping[8:])
	at, count := binary.LittleEndian.Uint64(header[cacheImagesTextAt:]), binary.LittleEndian.Uint64(header[cacheImagesTextAt+8:])
	if count == 0 || count > cacheImagesAtMost || at > length || at+count*cacheImageText > length {
		return nil, E.New("the shared cache lists ", count, " libraries at ", at)
	}
	entries, err := read(at, int(count*cacheImageText))
	if err != nil {
		return nil, err
	}
	first, last := ^uint32(0), uint32(0)
	for index := range int(count) {
		path := binary.LittleEndian.Uint32(entries[index*cacheImageText+28:])
		first, last = min(first, path), max(last, path)
	}
	if last-first > cachePathsAtMost {
		return nil, E.New("the shared cache's paths are ", last-first, " bytes apart")
	}
	// The last one ends somewhere before the cache's code goes on.
	paths, err := read(uint64(first), int(last-first)+cachePathAtMost)
	if err != nil && len(paths) <= int(last-first) {
		return nil, err
	}
	images := make([]CacheImage, 0, count)
	for index := range int(count) {
		entry := entries[index*cacheImageText:]
		address := binary.LittleEndian.Uint64(entry[16:])
		path, _, ends := bytes.Cut(paths[binary.LittleEndian.Uint32(entry[28:])-first:], []byte{0})
		if !ends || address < start {
			continue
		}
		images = append(images, CacheImage{UUID: formatUUID(entry[:16]), Path: string(path), Offset: address - start, Size: uint64(binary.LittleEndian.Uint32(entry[24:]))})
	}
	return images, nil
}

func formatUUID(raw []byte) string {
	text := strings.ToUpper(hex.EncodeToString(raw))
	return text[:8] + "-" + text[8:12] + "-" + text[12:16] + "-" + text[16:20] + "-" + text[20:]
}

// PrepareNames writes stand-ins, with the names of their local symbols, for libraries of the cache that
// the process need not have loaded, as far as they lack one.
func (l *Libraries) PrepareNames(ctx context.Context, process debugserver.Process, images []CacheImage) error {
	l.Local = func(string) bool { return true }
	wanted := make([]debugserver.Image, len(images))
	for index, image := range images {
		wanted[index] = debugserver.Image{LoadAddress: l.base + image.Offset, Path: image.Path, UUID: image.UUID}
	}
	return l.Prepare(ctx, process, wanted)
}

// Complete tells whether all the names that the device has of a library are kept.
func (l *Libraries) Complete(library string) bool { return l.index.Libraries[library].Named }

// Forget has what is kept read anew, after more was added.
func (n *LibraryNames) Forget() {
	if n == nil {
		return
	}
	n.access.Lock()
	defer n.access.Unlock()
	clear(n.caches)
	clear(n.tables)
}
