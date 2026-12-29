package gputrace

import (
	"cmp"
	"encoding/binary"
	"slices"
	"strconv"
	"strings"
)

// Metal 4 has classes of its own beside those of Metal: a command buffer is filled again for each
// frame and a queue is told of it, what shaders take lies in tables, and buffers are named by their
// addresses on the GPU, textures and samplers by numbers.

// isMetal4 tells whether a call is of one of those classes.
func isMetal4(function string) bool { return strings.HasPrefix(function, "MTL4") }

// Metal4 tells whether the call is one of Metal 4.
func (c *Call) Metal4() bool { return isMetal4(c.Function) }

// tableEntry is a call that puts something into an argument table, and when: -1 is before the
// capture.
type tableEntry struct {
	at   int
	call *Call
}

// Bound is what a table has for the shaders at a place.
type Bound struct {
	// Kind is buffer, texture or sampler.
	Kind   string
	Index  uint64
	Value  Value
	Object *Object
}

// place keeps the buffers by their addresses on the GPU.
func (t *Trace) place(buffer *Object, address uint64) {
	buffer.gpu = address
	at, found := slices.BinarySearchFunc(t.placed, address, func(one *Object, address uint64) int { return cmp.Compare(one.gpu, address) })
	if found {
		// What was there before is gone.
		t.gone = append(t.gone, t.placed[at])
		t.placed[at] = buffer
		return
	}
	t.placed = slices.Insert(t.placed, at, buffer)
}

// placedLook is how many buffers before an address are looked at: a heap's lie over one another.
const placedLook = 16

// at answers the buffer that has an address of the GPU, and how far into it that is.
func (t *Trace) at(address uint64) (*Object, uint64) {
	index, found := slices.BinarySearchFunc(t.placed, address, func(one *Object, address uint64) int { return cmp.Compare(one.gpu, address) })
	if found {
		return t.placed[index], 0
	}
	for back := index - 1; back >= 0 && back >= index-placedLook; back-- {
		if buffer := t.placed[back]; address-buffer.gpu < buffer.length() {
			return buffer, address - buffer.gpu
		}
	}
	return nil, 0
}

// resolve names what a call of Metal 4 gives by an address or a number.
func (t *Trace) resolve(call *Call) {
	numbered := func(value *Value, class string) {
		if value.Kind == KindNatural && value.Bits != 0 {
			value.Object = t.numbered[resourceID{class, value.Bits}]
		}
	}
	for index, name := range strings.Split(call.Method(), "_") {
		if index >= len(call.Arguments) {
			return
		}
		value := &call.Arguments[index]
		switch name {
		case "setTexture":
			numbered(value, "MTLTexture")
		case "setSamplerState":
			numbered(value, "MTLSamplerState")
		case "setAddress", "indexBuffer", "indirectBuffer", "scratchBuffer", "toBuffer",
			"dispatchThreadgroupsWithIndirectBuffer", "dispatchThreadsWithIndirectBuffer", "drawMeshThreadgroupsWithIndirectBuffer":
			// A range is the address and the length.
			if value.Kind == KindList && len(value.Items) == 2 {
				value = &value.Items[0]
			}
			if value.Kind == KindNatural && value.Bits != 0 {
				value.Object, value.Offset = t.at(value.Bits)
			}
		}
	}
}

// resourceID is what Metal 4 names a texture or a sampler by. Each class counts for itself.
type resourceID struct {
	class  string
	number uint64
}

// heapAt answers where a heap is, by its descriptor, and how large it is.
func heapAt(descriptor []byte, err error) (from, size uint64) {
	const sizeWord, addressWord = 1, 9
	if err != nil || len(descriptor) < 8*(addressWord+1) {
		return 0, 0
	}
	return binary.LittleEndian.Uint64(descriptor[8*addressWord:]), binary.LittleEndian.Uint64(descriptor[8*sizeWord:])
}

// takeMetal4 learns from a call what matters for Metal 4 only.
func (t *Trace) takeMetal4(call *Call) {
	first := func() Value {
		if len(call.Arguments) == 0 {
			return Value{}
		}
		return call.Arguments[0]
	}
	switch method := call.Method(); {
	case method == "gpuVirtualAddress" && first().Bits != 0:
		t.place(call.Receiver, first().Bits)
	case method == "parentGPUAddress_parentGPUSize" && len(call.Arguments) == 2 && first().Bits != 0:
		// The device cuts small buffers out of larger ones.
		t.parents = append(t.parents, stretch{first().Bits, first().Bits + call.Arguments[1].Bits})
	case strings.HasPrefix(method, "newHeapWithDescriptor") && first().Kind == KindContents:
		if from, size := heapAt(t.Contents(first().Text)); from != 0 {
			t.parents = append(t.parents, stretch{from, from + size})
		}
	case method == "gpuResourceID" && first().Bits != 0:
		t.numbered[resourceID{call.Receiver.Class, first().Bits}] = call.Receiver
	case strings.HasPrefix(call.Function, "MTL4ArgumentTable_set") && method != "setLabel":
		call.Receiver.table = append(call.Receiver.table, tableEntry{t.now, call})
	case strings.HasPrefix(call.Function, "MTL4CommandBuffer_begin") && call.Result != nil && call.Result.Object != nil:
		// Filled again, a command buffer has the label it had, until it is given another.
		call.Result.Object.again = call.Receiver
		if call.Result.Object.Label == "" {
			call.Result.Object.Label = call.Receiver.Label
		}
	}
}

// Bound answers what an argument table holds for a call.
func (t *Trace) Bound(table *Object, call *Call) []Bound {
	type place struct {
		kind  string
		index uint64
	}
	holds := make(map[place]Bound)
	for _, entry := range table.table {
		if entry.at >= call.Index {
			break
		}
		if entry.call.Unread || len(entry.call.Arguments) < 2 {
			continue
		}
		kind := "buffer"
		switch method := entry.call.Method(); {
		case strings.HasPrefix(method, "setTexture"):
			kind = "texture"
		case strings.HasPrefix(method, "setSamplerState"):
			kind = "sampler"
		}
		value := entry.call.Arguments[0]
		at := place{kind, entry.call.Arguments[len(entry.call.Arguments)-1].Bits}
		if value.Bits == 0 {
			delete(holds, at)
			continue
		}
		holds[at] = Bound{Kind: kind, Index: at.index, Value: value, Object: value.Object}
	}
	all := make([]Bound, 0, len(holds))
	for _, one := range holds {
		all = append(all, one)
	}
	slices.SortFunc(all, func(a, b Bound) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), cmp.Compare(a.Index, b.Index))
	})
	return all
}

func (b Bound) text() string {
	return b.Kind + " " + strconv.FormatUint(b.Index, 10) + ": " + b.Value.text(nil)
}

// commits notes the queue that command buffers of Metal 4 are given to, and answers whether the
// call does that.
func (t *Trace) commits(call *Call, buffers map[*Object]*CommandBuffer) bool {
	if !strings.HasPrefix(call.Function, "MTL4CommandQueue_") {
		return false
	}
	switch method := call.Method(); {
	case strings.HasPrefix(method, "commit") && len(call.Arguments) > 0:
		given := call.Arguments[0].Items
		if call.Arguments[0].Kind != KindList {
			given = call.Arguments[:1]
		}
		for _, value := range given {
			if buffer := buffers[value.Object]; buffer != nil {
				buffer.Queue = call.Receiver
			}
		}
	case method == "signalDrawable":
		// The picture is shown once what was given to the queue before is done.
		for _, buffer := range slices.Backward(t.Buffers) {
			if buffer.Queue == call.Receiver {
				buffer.Presents = true
				break
			}
		}
	}
	return true
}

// functionOfLibrary is the kind of a function in Metal 4's descriptors that a library has as it is.
const functionOfLibrary = 2

// function answers what a pipeline runs in a stage: the library and the function's name.
func (t *Trace) function(pipeline *Object, stage string) (library *Object, name string) {
	if pipeline == nil || pipeline.Made == nil {
		return nil, ""
	}
	data, words := t.descriptor(pipeline)
	if isMetal4(pipeline.Made.Function) {
		return t.function4(data, words, stage)
	}
	var function *Object
	at := map[string]int{"vertex": 1, "fragment": 2}[stage]
	switch {
	case stage == "kernel":
		for _, value := range slices.Backward(pipeline.Made.Arguments) {
			if value.Object != nil && value.Object.Class == "MTLFunction" {
				function = value.Object
				break
			}
		}
	case strings.Contains(pipeline.Made.Function, "MeshDescriptor"):
		_, label := textAt(data, 1)
		at = map[string]int{"object": 1, "mesh": 2, "fragment": 3}[stage]
		if at > 0 && label > 0 && at+label < len(words) {
			function = t.latest[words[at+label]]
		}
	case at > 0 && at < len(words):
		function = t.latest[words[at]]
	}
	if function == nil || function.Class != "MTLFunction" || function.Made == nil || function.Made.Receiver == nil {
		return nil, ""
	}
	for _, value := range function.Made.Arguments {
		if value.Kind == KindText && value.Text != "" {
			return function.Made.Receiver, value.Text
		}
	}
	return function.Made.Receiver, ""
}

// function4 finds it in a descriptor of Metal 4, where a function is told by its kind, the library
// and the name, or by a 0 alone if there is none. How long the label and the names before are
// decides where; the length of all tells that it was read right.
func (t *Trace) function4(data []byte, words []uint64, stage string) (library *Object, name string) {
	_, label := textAt(data, 1)
	if label == 0 {
		return nil, ""
	}
	type place struct {
		stage string
		// before is how many words are between the one before and this one.
		before int
	}
	for _, kind := range []struct {
		first  int
		places []place
		after  int
	}{
		{first: 13, places: []place{{"kernel", 0}}, after: 16},
		{first: 89, places: []place{{"fragment", 0}, {"vertex", 194}}, after: 12},
		{first: 89, places: []place{{"fragment", 0}, {"mesh", 4}, {"object", 1}}, after: 29},
	} {
		at := kind.first + label
		library, name = nil, ""
		for _, place := range kind.places {
			if at += place.before; at >= len(words) {
				break
			}
			if words[at] == 0 {
				at++
				continue
			}
			text, length := textAt(data, at+2)
			if words[at] != functionOfLibrary || length == 0 {
				at = len(words)
				break
			}
			if place.stage == stage {
				library, name = t.latest[words[at+1]], text
			}
			at += 2 + length
		}
		if at+kind.after == len(words) {
			return library, name
		}
	}
	return nil, ""
}

// stageNames are the bits of MTLStages.
var stageNames = map[int]string{
	0: "vertex", 1: "fragment", 2: "tile", 3: "object", 4: "mesh", 26: "resource state", 27: "dispatch", 28: "blit",
	29: "acceleration structure", 30: "machine learning",
}

// stagesText names stages by their bits, if the part of a call tells such.
func stagesText(part string, bits uint64) (string, bool) {
	if !strings.HasSuffix(part, "Stages") {
		return "", false
	}
	if bits == 1<<63-1 {
		return "all", true
	}
	var names []string
	for bit := range 64 {
		if bits&(1<<bit) == 0 {
			continue
		}
		name, known := stageNames[bit]
		if !known {
			return "", false
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return "none", true
	}
	return strings.Join(names, " and "), true
}
