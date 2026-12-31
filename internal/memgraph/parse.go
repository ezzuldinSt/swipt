// Package memgraph reads the memory graphs Apple's tools write of a process, the .memgraph
// files of Xcode and leaks: every block of its heap with the class of what is in it, what
// refers to what and through which field, and what nothing refers to any more.
//
// The format is not documented. It was worked out on graphs an iPhone wrote (iPhone18,2, iOS
// 27.0.1, encoding version 2, 2026-12-28), each table to its last byte: see parse_test.go for
// what holds for every graph.
package memgraph

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/binary"
	"io"
	"math/bits"
	"slices"
	"sort"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"

	"howett.net/plist"
)

// Kind is what a node of the graph is.
type Kind uint8

const (
	// KindBlock is a block of the heap.
	KindBlock Kind = 1
	// KindGlobals is a stretch of a library's or the app's global variables.
	KindGlobals Kind = 2
	// KindSpecial and KindThread are no memory: a thread stands for its registers and stack.
	KindSpecial Kind = 3
	KindThread  Kind = 4
	// KindRegion is a region of memory that is not the heap's.
	KindRegion Kind = 5
)

// Node is a block of memory, or what else may refer to one.
type Node struct {
	Kind    Kind
	Address uint64
	Size    uint64
	// Class is the class of what is in it, as an index of Graph.Classes, or 0 when it is not
	// known: memory of C, mostly.
	Class uint32
	// dead marks what a graph of leaks leaves out.
	dead bool
}

// Class is the class of an object, or what is known of a block's content otherwise.
type Class struct {
	Name string
	// Library is the path of the file it comes from.
	Library string
	// Size is the size of an instance, or 0.
	Size uint32
	// Super is the class it is made from, as an index of Graph.Classes, or 0.
	Super uint32
	// Object tells that it is a class of Objective-C or Swift, rather than a struct or
	// memory that belongs to an object.
	Object bool
	fields []uint32
}

// Field is a variable of a class.
type field struct {
	offset, size uint32
	name         string
	fields       []uint32
}

// Strength is what is known of a reference.
type Strength uint8

const (
	// StrengthUnknown is a value that is the address of a block, in memory whose layout is
	// not known: it may be no reference at all.
	StrengthUnknown Strength = 1
	// StrengthStrong is a reference that keeps an object alive.
	StrengthStrong Strength = 2
)

// Reference is one from a node to another.
type Reference struct {
	From, To int
	// Offset is where in From it stands, and Within where in To it points.
	Offset, Within uint64
	Strength       Strength
}

// Graph is the memory of a process at a moment.
type Graph struct {
	Process   string
	PID       int64
	Taken     time.Time
	Footprint uint64
	Peak      uint64
	// Description is what Apple's tools say of the process.
	Description string
	Nodes       []Node
	// Classes are the classes, from index 1.
	Classes []Class
	// References are sorted by what they come from.
	References []Reference

	fields []field
	// first is, by node, the index of its first reference, and into the references to a
	// node, in that order, firstInto the index of the first.
	first, firstInto, into []int32
	symbols, threads       []namedRange
}

type namedRange struct {
	start, size uint64
	name        string
}

const (
	// encodingVersion is the version of the format this reads.
	encodingVersion = 2
	// tableMost bounds a table of the file once it is unpacked.
	tableMost = 1 << 30
	// longRecord marks a record that is written out in full.
	longRecord = 1 << 31
)

// withinBits are how many bits of a reference's detail tell where in its target it points, by
// the two bits above the detail; the rest tell the pointer of the source it is, counted in
// pointers.
var withinBits = [4]uint{3, 8, 12, 15}

type archive struct {
	Version       int   `plist:"graphEncodingVersion"`
	Compatibility int   `plist:"graphCompatibilityVersion"`
	Is64Bit       bool  `plist:"graphIs64bit"`
	NodeSpace     int   `plist:"nodeNamespaceSize"`
	EdgeSpace     int   `plist:"edgeNamespaceSize"`
	Edges         int   `plist:"edges"`
	Details       parts `plist:"details"`
}

type parts struct {
	Process struct {
		Name        string    `plist:"processName"`
		PID         int64     `plist:"pid"`
		Description string    `plist:"processDescriptionString"`
		Footprint   uint64    `plist:"physFootprint"`
		Peak        uint64    `plist:"physFootprintPeak"`
		Taken       time.Time `plist:"snapshotDate"`
		Symbols     []byte    `plist:"regionSymbolNameRanges"`
		Threads     []byte    `plist:"threadNameRanges"`
	} `plist:"processGraphInfo"`
	Edges struct {
		Inverted bool   `plist:"inverted"`
		Compact  []byte `plist:"compactEdgeList"`
		Sparse   []byte `plist:"sparseEdgeList"`
	} `plist:"directedGraphInfo"`
	Objects struct {
		Nodes        []byte `plist:"objectDetails"`
		Classes      []byte `plist:"archivedClassInfos"`
		Details      []byte `plist:"referenceDetails"`
		LargeDetails []byte `plist:"referenceDetailsLarge"`
	} `plist:"objectGraphInfo"`
}

// Parse reads a memory graph.
func Parse(data []byte) (*Graph, error) {
	var file archive
	if _, err := plist.Unmarshal(data, &file); err != nil {
		return nil, E.Cause(err, "read the memory graph")
	}
	if file.Compatibility > encodingVersion || file.Version == 0 {
		return nil, E.New("the memory graph is of version ", file.Version, ", which is not known")
	}
	if !file.Is64Bit || file.Details.Edges.Inverted {
		return nil, E.New("the memory graph is of a kind that is not known")
	}
	process := file.Details.Process
	g := &Graph{Process: process.Name, PID: process.PID, Taken: process.Taken, Footprint: process.Footprint, Peak: process.Peak, Description: strings.TrimSpace(process.Description)}
	for _, step := range []struct {
		name string
		read func() error
	}{
		{"objects", func() error { return g.readNodes(file.Details.Objects.Nodes, file.NodeSpace) }},
		{"classes", func() error { return g.readClasses(file.Details.Objects.Classes) }},
		{"references", func() error { return g.readReferences(file) }},
		{"symbols", func() (err error) { g.symbols, err = readRanges(process.Symbols); return }},
		{"threads", func() (err error) { g.threads, err = readRanges(process.Threads); return }},
	} {
		if err := step.read(); err != nil {
			return nil, E.Cause(err, "read the memory graph's ", step.name)
		}
	}
	g.index()
	if err := g.check(); err != nil {
		return nil, err
	}
	return g, nil
}

// check holds the graph against what is so of every process's memory. The format is Apple's
// own and may change: what is read wrongly is better refused than shown.
func (g *Graph) check() error {
	// A process that is not held quite still may leave a few.
	const tolerated = 100
	overlaps, small, outside := g.misfits()
	if wrong := overlaps + small + outside; wrong > 0 && wrong > (len(g.Nodes)+len(g.References))/tolerated {
		return E.New("the memory graph does not read as one: ", overlaps, " blocks overlap, ", small, " are smaller than an object of their class and ", outside, " references stand outside their object; the device may write it in a newer format")
	}
	return nil
}

// misfits counts the blocks that overlap, the ones too small for their class, and the
// references that stand outside what they come from.
func (g *Graph) misfits() (overlaps, small, outside int) {
	var last Node
	for _, node := range g.Nodes {
		if node.Kind != KindBlock || node.dead {
			continue
		}
		if node.Address < last.Address+last.Size {
			overlaps++
		}
		last = node
		if class := g.class(node.Class); class != nil && class.Object && uint64(class.Size) > node.Size {
			small++
		}
	}
	for _, reference := range g.References {
		if from := g.Nodes[reference.From]; from.Kind == KindBlock && from.Size > 0 && reference.Offset >= from.Size {
			outside++
		}
	}
	return overlaps, small, outside
}

// unpack reads a table: a header with its sizes, and the table compressed.
func unpack(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, nil
	}
	const header = 16
	if len(data) < header {
		return nil, E.New("a table is cut short")
	}
	start, packed, size := binary.LittleEndian.Uint32(data), binary.LittleEndian.Uint32(data[4:]), binary.LittleEndian.Uint32(data[8:])
	if start < header || uint64(start)+uint64(packed) > uint64(len(data)) || size > tableMost {
		return nil, E.New("a table's header does not read")
	}
	reader, err := gzip.NewReader(bytes.NewReader(data[start : start+packed]))
	if err != nil {
		return nil, err
	}
	table := make([]byte, size)
	if _, err = io.ReadFull(reader, table); err != nil {
		return nil, err
	}
	return table, nil
}

// words reads a table of 32-bit numbers.
type words struct {
	data []byte
	err  error
}

func (w *words) next() uint32 {
	if len(w.data) < 4 {
		if w.err == nil {
			w.err = E.New("it is cut short")
		}
		w.data = nil
		return 0
	}
	value := binary.LittleEndian.Uint32(w.data)
	w.data = w.data[4:]
	return value
}

func (w *words) more() bool { return len(w.data) > 0 && w.err == nil }

// readNodes reads the nodes. One is four words: the high part of its address, with the mark
// of a long record, the low part, the class, and the size with the kind. A block close to the
// one before it, of a class with a small number, is a single word: how far it is, how large,
// and the class, with the exponent the first two are counted in.
func (g *Graph) readNodes(packed []byte, space int) error {
	table, err := unpack(packed)
	if err != nil {
		return err
	}
	if space < 0 || space > len(table)/4 {
		return E.New("there are fewer than the ", space, " that are told")
	}
	g.Nodes = make([]Node, 0, space)
	read := words{data: table}
	var node Node
	for read.more() {
		if word := read.next(); word&longRecord != 0 {
			low, class, size := read.next(), read.next(), read.next()
			node = Node{Kind: Kind(size & 31), Address: uint64(word&^longRecord)<<32 | uint64(low), Class: class >> 9, Size: uint64(size >> 5)}
			node.dead = word == longRecord && low|class|size == 0
		} else {
			exponent := word & 15
			// Only blocks are written this way, whatever the one before is: a region that would fit
			// is a long record all the same.
			node.Kind = KindBlock
			node.Address += uint64(word>>4&0x3ff) << exponent
			node.Size, node.Class, node.dead = uint64(word>>14&31)<<exponent, word>>19, false
		}
		g.Nodes = append(g.Nodes, node)
	}
	if read.err == nil && len(g.Nodes) != space {
		return E.New("there are ", len(g.Nodes), ", not ", space)
	}
	return read.err
}

// serialized opens the data of an archived object that its class writes by itself: a header
// with the sizes, words, and then the texts the words refer to by their places.
func serialized(packed []byte) (read *words, text func(uint32) string, err error) {
	table, err := unpack(packed)
	if err != nil || table == nil {
		return nil, nil, err
	}
	var file struct {
		Objects []any `plist:"$objects"`
	}
	if _, err = plist.Unmarshal(table, &file); err != nil {
		return nil, nil, err
	}
	for _, object := range file.Objects {
		fields, _ := object.(map[string]any)
		data, _ := fields["NS.data"].([]byte)
		if data == nil {
			continue
		}
		const header = 16
		if len(data) < header {
			return nil, nil, E.New("it is cut short")
		}
		end, size := binary.LittleEndian.Uint32(data[8:]), binary.LittleEndian.Uint32(data[12:])
		if end < header || end > size || uint64(size) > uint64(len(data)) {
			return nil, nil, E.New("its header does not read")
		}
		texts := data[end:size]
		return &words{data: data[header:end]}, func(at uint32) string {
			if uint64(at) >= uint64(len(texts)) {
				return ""
			}
			name, _, _ := bytes.Cut(texts[at:], []byte{0})
			return string(name)
		}, nil
	}
	return nil, nil, E.New("it holds no data")
}

// readClasses reads the classes' fields and then the classes, which refer to them. Fields and
// classes are counted from 1.
func (g *Graph) readClasses(packed []byte) error {
	read, text, err := serialized(packed)
	if err != nil || read == nil {
		return err
	}
	fields, classes, _ := read.next(), read.next(), read.next()
	if uint64(fields)*40+uint64(classes)*52 > uint64(len(read.data)) {
		return E.New("there are fewer than are told")
	}
	list := func(count uint32) []uint32 {
		if uint64(count)*4 > uint64(len(read.data)) {
			read.data, read.err = nil, E.New("it is cut short")
			return nil
		}
		if count == 0 {
			return nil
		}
		out := make([]uint32, count)
		for index := range out {
			out[index] = read.next()
		}
		return out
	}
	g.fields = make([]field, fields+1)
	for index := range g.fields[1:] {
		into := &g.fields[index+1]
		into.offset, into.size = read.next(), read.next()
		for range 5 {
			// How it is scanned, what it is, its sizes, and the class of what it refers to.
			read.next()
		}
		into.name = text(read.next())
		// The name of its type.
		read.next()
		into.fields = list(read.next())
	}
	g.Classes = make([]Class, classes+1)
	for index := range g.Classes[1:] {
		into := &g.Classes[index+1]
		// The class's address in the process, and how large a pointer is.
		read.next()
		read.next()
		read.next()
		count := read.next()
		// Where the superclass's variables end.
		read.next()
		into.Size = read.next()
		// Flags.
		read.next()
		read.next()
		kind := read.next()
		into.Object = kind == classObjectiveC || kind == classSwift
		into.fields = list(count)
		into.Name = text(read.next())
		// What the language calls it, where that is another name.
		read.next()
		into.Library = text(read.next())
		if super := read.next(); super <= classes {
			into.Super = super
		}
	}
	if read.err == nil && len(read.data) != 0 {
		return E.New("there is more than was told")
	}
	return read.err
}

// The kinds of classes that are objects.
const (
	classObjectiveC = 1
	classSwift      = 2
)

func (g *Graph) readReferences(file archive) error {
	details, err := unpack(file.Details.Objects.Details)
	if err != nil {
		return err
	}
	large, err := unpack(file.Details.Objects.LargeDetails)
	if err != nil {
		return err
	}
	add := func(name int, from, to uint32) error {
		if uint64(from) >= uint64(len(g.Nodes)) || uint64(to) >= uint64(len(g.Nodes)) {
			return E.New("one is of an object that is not there")
		}
		reference := Reference{From: int(from), To: int(to), Strength: StrengthUnknown}
		if at := name * 4; at+4 <= len(details) {
			detail := binary.LittleEndian.Uint32(details[at:])
			if detail&longRecord == 0 {
				split := withinBits[detail>>24&3]
				reference.Within = uint64(detail & (1<<split - 1))
				reference.Offset = uint64(detail&0xffffff>>split) * 8
				reference.Strength = Strength(detail >> 26)
			} else if at = int(detail&^longRecord) * 16; at+16 <= len(large) {
				reference.Offset = uint64(binary.LittleEndian.Uint32(large[at:]))
				reference.Strength = Strength(large[at+7])
				reference.Within = binary.LittleEndian.Uint64(large[at+8:])
			}
		}
		g.References = append(g.References, reference)
		return nil
	}
	// All of them: a word is the step from the last source and the target, and two when the
	// step is too large for that or goes back, as it does thousands of times in a graph.
	if table, err := unpack(file.Details.Edges.Compact); err != nil {
		return err
	} else if len(table) > 0 {
		targetBits := bits.Len(uint(max(len(g.Nodes), 2) - 1))
		g.References = make([]Reference, 0, len(table)/4)
		read := words{data: table}
		var from uint32
		for read.more() {
			word := read.next()
			to := word & (1<<targetBits - 1)
			if word&longRecord != 0 {
				from, to = word&^longRecord, read.next()&^longRecord
			} else {
				from += word >> targetBits
			}
			if err = add(len(g.References), from, to); err != nil {
				return err
			}
		}
		if read.err == nil && len(g.References) != file.Edges {
			return E.New("there are ", len(g.References), ", not ", file.Edges)
		}
		g.sortReferences()
		return read.err
	}
	// Some of them, each with its number among all, its source and its target.
	table, err := unpack(file.Details.Edges.Sparse)
	if err != nil {
		return err
	}
	read := words{data: table}
	for read.more() {
		name, from, to := read.next(), read.next(), read.next()
		if err = add(int(name), from, to); err != nil {
			return err
		}
	}
	g.sortReferences()
	return read.err
}

// sortReferences puts the references in the order their index needs: by their source, and
// those of one source by where in it they stand.
func (g *Graph) sortReferences() {
	slices.SortStableFunc(g.References, func(a, b Reference) int {
		return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.Offset, b.Offset))
	})
}

// readRanges reads names of stretches of memory.
func readRanges(packed []byte) ([]namedRange, error) {
	read, text, err := serialized(packed)
	if err != nil || read == nil {
		return nil, err
	}
	count := read.next()
	if uint64(count)*20 > uint64(len(read.data)) {
		return nil, E.New("there are fewer than are told")
	}
	ranges, names := make([]namedRange, count), make([]uint32, count)
	for index := range ranges {
		high, low := read.next(), read.next()
		ranges[index].start = uint64(high)<<32 | uint64(low)
		high, low = read.next(), read.next()
		ranges[index].size = uint64(high)<<32 | uint64(low)
		names[index] = read.next()
	}
	// The names are numbered, and a second list tells where each is.
	places := make([]uint32, min(read.next(), uint32(len(read.data)/4)))
	for index := range places {
		places[index] = read.next()
	}
	for index := range ranges {
		if number := names[index]; uint64(number) < uint64(len(places)) {
			ranges[index].name = text(places[number])
		}
	}
	slices.SortStableFunc(ranges, func(a, b namedRange) int {
		switch {
		case a.start < b.start:
			return -1
		case a.start > b.start:
			return 1
		}
		return 0
	})
	return ranges, read.err
}

// nameOf is the name of the memory at an address, or empty.
func nameOf(ranges []namedRange, address uint64) string {
	index := sort.Search(len(ranges), func(index int) bool { return ranges[index].start > address }) - 1
	if index < 0 || address-ranges[index].start >= max(ranges[index].size, 1) {
		return ""
	}
	return ranges[index].name
}

// index prepares the lookup of the references by their ends.
func (g *Graph) index() {
	g.first, g.firstInto = make([]int32, len(g.Nodes)+1), make([]int32, len(g.Nodes)+1)
	for _, reference := range g.References {
		g.first[reference.From+1]++
		g.firstInto[reference.To+1]++
	}
	for index := range g.Nodes {
		g.first[index+1] += g.first[index]
		g.firstInto[index+1] += g.firstInto[index]
	}
	g.into = make([]int32, len(g.References))
	next := slices.Clone(g.firstInto)
	for index, reference := range g.References {
		g.into[next[reference.To]] = int32(index)
		next[reference.To]++
	}
}
