package unifiedlog

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// CacheLibraries answers where each library of the shared caches is on the device, by its UUID, from
// the files of texts in the folder that Collect keeps. Their texts themselves are not read.
func CacheLibraries(texts string) map[string]string {
	found := make(map[string]string)
	names, _ := filepath.Glob(filepath.Join(texts, "dsc", "*"))
	for _, name := range names {
		if file, err := os.Open(name); err == nil {
			listLibraries(file, found)
			_ = file.Close()
		}
	}
	return found
}

func listLibraries(file io.ReaderAt, found map[string]string) {
	var head [16]byte
	if _, err := file.ReadAt(head[:], 0); err != nil || string(head[:4]) != cacheMagic {
		return
	}
	major, ranges, images := binary.LittleEndian.Uint16(head[4:]), int64(binary.LittleEndian.Uint32(head[8:])), int64(binary.LittleEndian.Uint32(head[12:]))
	rangeSize, imageSize := int64(24), int64(32)
	if major == 1 {
		rangeSize, imageSize = 16, 28
	}
	const imagesMost = 1 << 16
	if images > imagesMost {
		return
	}
	table := make([]byte, images*imageSize)
	if _, err := file.ReadAt(table, int64(len(head))+ranges*rangeSize); err != nil {
		return
	}
	// The paths follow each other.
	first := ^uint32(0)
	for at := int64(0); at < int64(len(table)); at += imageSize {
		first = min(first, binary.LittleEndian.Uint32(table[at+imageSize-4:]))
	}
	const pathsMost = 16 << 20
	paths, _ := io.ReadAll(io.NewSectionReader(file, int64(first), pathsMost))
	for at := int64(0); at < int64(len(table)); at += imageSize {
		start := binary.LittleEndian.Uint32(table[at+imageSize-4:]) - first
		if uint64(start) >= uint64(len(paths)) {
			continue
		}
		where, _, _ := bytes.Cut(paths[start:], []byte{0})
		uuid := UUID(table[at+imageSize-20 : at+imageSize-4])
		found[strings.ToUpper(uuid.String())] = string(where)
	}
}

// BinaryPath answers where the binary of a UUID was on the device, from its file of texts in the folder
// that Collect keeps: there is one of each that has logged what the device kept.
func BinaryPath(texts, uuid string) string {
	digits := strings.ToUpper(strings.ReplaceAll(uuid, "-", ""))
	if len(digits) != 32 || strings.Trim(digits, "0123456789ABCDEF") != "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(texts, digits[:2], digits[2:]))
	if err != nil {
		return ""
	}
	found, err := parseTexts(data)
	if err != nil {
		return ""
	}
	return found.path
}
