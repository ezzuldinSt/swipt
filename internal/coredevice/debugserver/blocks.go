package debugserver

import (
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// Blocks keeps on this computer what was read of the code of a device's shared cache, which
// is the same in every process for as long as the device has its version of the system. A
// block is known by its distance from the cache's start, since the cache is at another
// address after each start of the device.
type Blocks struct {
	access sync.Mutex
	file   *os.File
	// places are where the blocks are in the file, by their distance, and end is its length.
	places map[uint64]int64
	end    int64
}

const (
	blockRecord = 8 + relayConstantBlock
	// blocksMost bounds what is kept of one shared cache.
	blocksMost = 768 << 20
)

// OpenBlocks opens the file that keeps a shared cache's blocks, or makes it.
func OpenBlocks(path string) (*Blocks, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	b := &Blocks{file: file, places: make(map[uint64]int64)}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	var head [8]byte
	// A record that was not written whole is written over.
	for ; b.end+blockRecord <= info.Size(); b.end += blockRecord {
		if _, err = file.ReadAt(head[:], b.end); err != nil {
			file.Close()
			return nil, err
		}
		b.places[binary.LittleEndian.Uint64(head[:])] = b.end + int64(len(head))
	}
	return b, nil
}

// Len counts the blocks.
func (b *Blocks) Len() int {
	b.access.Lock()
	defer b.access.Unlock()
	return len(b.places)
}

func (b *Blocks) load(distance uint64) []byte {
	b.access.Lock()
	defer b.access.Unlock()
	place, have := b.places[distance]
	if !have || b.file == nil {
		return nil
	}
	data := make([]byte, relayConstantBlock)
	if _, err := io.ReadFull(io.NewSectionReader(b.file, place, relayConstantBlock), data); err != nil {
		return nil
	}
	return data
}

func (b *Blocks) store(distance uint64, data []byte) {
	b.access.Lock()
	defer b.access.Unlock()
	if _, have := b.places[distance]; have || b.file == nil || len(data) != relayConstantBlock || b.end+blockRecord > blocksMost {
		return
	}
	record := binary.LittleEndian.AppendUint64(make([]byte, 0, blockRecord), distance)
	if _, err := b.file.WriteAt(append(record, data...), b.end); err != nil {
		return
	}
	b.places[distance] = b.end + 8
	b.end += blockRecord
}

// Close closes the file.
func (b *Blocks) Close() error {
	b.access.Lock()
	defer b.access.Unlock()
	if b.file == nil {
		return nil
	}
	err := b.file.Close()
	b.file = nil
	return err
}
