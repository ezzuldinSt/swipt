package gputrace

import (
	"bytes"
	"cmp"
	"compress/zlib"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// Buffers may hold addresses of others, and what a shader does with them is right only where each
// buffer lies at the address it had. The replaying engine can have the device put them there, but in
// an app that has buffers of its own at those addresses it gets none. So a capture is moved, as a
// program is that is loaded elsewhere than where it was built for: every address in it, in the calls
// and in what is stored, goes up by the same.

// stretch is a part of the GPU's memory, from an address up to another.
type stretch struct{ from, to uint64 }

// Move is a capture that is moved.
type Move struct {
	trace *Trace
	by    uint64
	// taken is what the capture's buffers take of the GPU's memory, in order and without overlaps.
	taken []stretch
	// reached tells that shaders get to resources through addresses that the app has put somewhere.
	reached bool
	// without are the names of contents that hold no addresses, whatever they look like.
	without map[string]bool
}

// What is told of what a shader gets to without its being bound, which Metal asks for.
var reaches = []string{"_useResource", "_useHeap", "_useResidencySet", "_addResidencySet"}

// The calls that are given code, pixels or a color space.
var withoutAddresses = []string{"newLibrary", "newDynamicLibrary", "inaryArchive", "replaceRegion", "setColorspace"}

func containsAny(text string, parts []string) bool {
	return slices.ContainsFunc(parts, func(part string) bool { return strings.Contains(text, part) })
}

// Moved is the capture with its addresses higher by so much. There is none if it tells of no
// addresses.
func (t *Trace) Moved(by uint64) (*Move, bool) {
	taken := slices.Clone(t.parents)
	for _, buffer := range slices.Concat(t.gone, t.placed) {
		// One whose length is not told is still where it begins.
		taken = append(taken, stretch{buffer.gpu, buffer.gpu + max(buffer.length(), buffer.Size, 1)})
	}
	slices.SortFunc(taken, func(a, b stretch) int { return cmp.Compare(a.from, b.from) })
	m := &Move{trace: t, by: by, without: make(map[string]bool)}
	m.reached = slices.ContainsFunc(t.Calls, func(call *Call) bool { return containsAny(call.Function, reaches) })
	for _, one := range taken {
		if last := len(m.taken) - 1; last >= 0 && one.from <= m.taken[last].to {
			m.taken[last].to = max(m.taken[last].to, one.to)
			continue
		}
		m.taken = append(m.taken, one)
	}
	return m, len(m.taken) > 0
}

// Span is from where to where the capture's buffers are as they were made.
func (m *Move) Span() (from, to uint64) { return m.taken[0].from, m.taken[len(m.taken)-1].to }

// has tells whether an address is one of the capture's. The end of a buffer counts, as that is what
// a loop goes up to.
func (m *Move) has(address uint64) bool {
	index, found := slices.BinarySearchFunc(m.taken, address, func(one stretch, address uint64) int { return cmp.Compare(one.from, address) })
	return found || index > 0 && address <= m.taken[index-1].to
}

// words moves the addresses among the words of what a buffer holds.
func (m *Move) words(data []byte) (moved bool) {
	for at := 0; at+8 <= len(data); at += 8 {
		if address := binary.LittleEndian.Uint64(data[at:]); m.has(address) {
			binary.LittleEndian.PutUint64(data[at:], address+m.by)
			moved = true
		}
	}
	return moved
}

// Back puts the addresses that a buffer of the moved capture holds back to what they were.
func (m *Move) Back(data []byte) {
	if !m.reached {
		return
	}
	for at := 0; at+8 <= len(data); at += 8 {
		if address := binary.LittleEndian.Uint64(data[at:]); address >= m.by && m.has(address-m.by) {
			binary.LittleEndian.PutUint64(data[at:], address-m.by)
		}
	}
}

// calls moves the addresses in a file of calls, and notes which contents have none.
func (m *Move) calls(data []byte) (moved bool, err error) {
	for at := firstRecord; at+4 <= len(data); {
		size := int(binary.LittleEndian.Uint32(data[at:]))
		if size < recordHead+1 || size > len(data)-at {
			return moved, E.New("the calls end in the middle, at ", at, " of ", len(data), " bytes")
		}
		var wide []int
		record := data[at : at+size]
		call := readRecord(record, &wide)
		if containsAny(call.Function, withoutAddresses) {
			for _, value := range call.Arguments {
				if value.Kind == KindContents {
					m.without[value.Text] = true
				}
			}
		}
		for _, number := range wide {
			if address := binary.LittleEndian.Uint64(record[number:]); m.has(address) {
				binary.LittleEndian.PutUint64(record[number:], address+m.by)
				moved = true
			}
		}
		at += size
	}
	return moved, nil
}

// Files are the files of the moved capture that are others than the capture's own, by their names.
func (m *Move) Files() (map[string][]byte, error) {
	files := make(map[string][]byte)
	entries, err := os.ReadDir(m.trace.Folder)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), "MTL") || entry.Name() == "store0" {
			continue
		}
		data, err := readWhole(filepath.Join(m.trace.Folder, entry.Name()), fileMost)
		if err != nil {
			return nil, err
		}
		if len(data) < firstRecord || string(data[:4]) != callsMagic {
			continue
		}
		moved, err := m.calls(data)
		if err != nil {
			return nil, E.Cause(err, entry.Name())
		}
		if moved {
			files[entry.Name()] = data
		}
	}
	index, err := readWhole(filepath.Join(m.trace.Folder, "index"), fileMost)
	if err != nil {
		return nil, err
	}
	var store []byte
	err = eachStored(index, func(name string, entry []byte) error {
		if files[name] != nil || strings.HasPrefix(name, "MTLTexture-") || m.without[name] {
			return nil
		}
		where := storedAt(entry)
		// The index names files that a capture was not given, as of what was not used.
		if !where.inStore && !slices.ContainsFunc(entries, func(file os.DirEntry) bool { return file.Name() == name }) {
			return nil
		}
		data, err := m.trace.Contents(name)
		if err != nil {
			return err
		}
		// What the app has put somewhere may look like an address and be two numbers, so it is left
		// where no shader follows any. Metal's own descriptors have them as such.
		if len(data) < 8 || string(data[:4]) == callsMagic || !m.reached && binary.LittleEndian.Uint32(data) != descriptorVersion || !m.words(data) {
			return nil
		}
		if !where.inStore {
			files[name] = data
			return nil
		}
		// It takes other room once it is compressed again, so it comes behind the rest.
		if store == nil {
			own, err := m.trace.store()
			if err != nil {
				return err
			}
			store = slices.Clone(own)
		}
		var packed bytes.Buffer
		writer := zlib.NewWriter(&packed)
		_, err = writer.Write(data)
		if err = E.Errors(err, writer.Close()); err != nil {
			return err
		}
		binary.LittleEndian.PutUint32(entry[4:], uint32(packed.Len()))
		binary.LittleEndian.PutUint64(entry[8:], uint64(len(store)))
		store = append(store, packed.Bytes()...)
		return nil
	})
	if err != nil {
		return nil, E.Cause(err, "move the capture's contents")
	}
	if store != nil {
		files["store0"], files["index"] = store, index
	}
	return files, nil
}
