package gputrace

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	E "github.com/sagernet/sing/common/exceptions"
)

// Trace is a capture that was read.
type Trace struct {
	Folder string
	// Device is the GPU's name.
	Device string
	// Calls are what the app called during the capture, and Buffers the same by the command
	// buffers it filled.
	Calls   []*Call
	Buffers []*CommandBuffer
	// Objects are the buffers, textures, pipelines and so on the capture tells of, in the
	// order they were made.
	Objects []*Object
	// Places say where the addresses of the calls' stacks are, if that was found out.
	Places map[uint64]Place

	index  map[string]stored
	store  func() ([]byte, error)
	latest map[uint64]*Object
	// now is the call that is taken, -1 before the capture. placed and numbered are what Metal 4
	// has instead of the objects themselves: the buffers by address, and the rest by number. gone
	// are buffers in whose place another was made, and parents what the device cut buffers out of.
	now      int
	gone     []*Object
	parents  []stretch
	placed   []*Object
	numbered map[resourceID]*Object
}

// Object is an object of Metal.
type Object struct {
	Address uint64
	// Class is the protocol of Metal's it conforms to, such as MTLTexture.
	Class string
	Label string
	// Made is the call that made it, if the capture has that.
	Made *Call
	// Size is how much memory it takes.
	Size uint64
	// Contents are its bytes at moments of the capture.
	Contents []Contents
	// statistics names what the compiler tells of a pipeline's functions.
	statistics string
	// arguments are what the functions of a pipeline take, by their names.
	arguments []Argument
	// number is what Apple's replaying engine knows it by, 0 if it does not.
	number uint64
	// handed are the numbers it is given later: the texture of a picture for the screen is
	// another to the engine each time the picture hands it out.
	handed []handedOut
	// gpu is a buffer's address on the GPU, table what is put into an argument table, and again
	// the command buffer that this is one filling of.
	gpu   uint64
	table []tableEntry
	again *Object
}

// handedOut is a number that an object has from a call on.
type handedOut struct {
	call   int
	number uint64
}

// NumberAt answers what the engine knows an object by once so many calls are made.
func (o *Object) NumberAt(calls int) uint64 {
	number := o.number
	for _, later := range o.handed {
		if later.call < calls {
			number = later.number
		}
	}
	return number
}

// has tells whether the engine knows an object by a number.
func (o *Object) has(number uint64) bool {
	return o.number == number || slices.ContainsFunc(o.handed, func(later handedOut) bool { return later.number == number })
}

// Argument is something a function of a pipeline takes.
type Argument struct {
	// Stage is vertex, fragment, kernel or a number for another.
	Stage string
	// Kind is buffer, texture, sampler, threadgroup memory or a number for another.
	Kind  string
	Name  string
	Index uint64
}

// Contents are the bytes of a buffer, or of a level of a texture, under a name.
type Contents struct {
	Name                   string
	Level, Slice           uint64
	Width, Height          uint64
	BytesPerRow, ByteCount uint64
	// Offset is where the bytes begin, behind what the file says of itself.
	Offset uint64
}

// CommandBuffer is a command buffer and what was put into it.
type CommandBuffer struct {
	Object *Object
	Queue  *Object
	// Encoders are its passes. Calls are the ones on the buffer itself.
	Encoders []*Encoder
	Calls    []*Call
	// Presents tells that it shows a picture on the screen.
	Presents bool
}

// Encoder is a pass of a command buffer.
type Encoder struct {
	Object *Object
	Buffer *CommandBuffer
	// Pass is what a render pass draws into.
	Pass  *Pass
	Calls []*Call
	// Draws, Dispatches and Copies are the calls that have the GPU do something.
	Draws, Dispatches, Copies int
}

// Place is where an address of the app's code is.
type Place struct {
	Module   string `json:"module,omitempty"`
	Function string `json:"function,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
}

// PlacesFile is where the places of a capture's addresses are kept: beside its folder, which
// stays as Metal wrote it.
func PlacesFile(folder string) string { return filepath.Clean(folder) + ".places.json" }

// Open reads a capture.
func Open(folder string) (*Trace, error) {
	index, err := readWhole(filepath.Join(folder, "index"), fileMost)
	if err != nil {
		return nil, E.Cause(err, "read the capture's index")
	}
	t := &Trace{Folder: folder, latest: make(map[uint64]*Object), numbered: make(map[resourceID]*Object), now: -1}
	t.store = sync.OnceValues(func() ([]byte, error) { return readWhole(filepath.Join(folder, "store0"), fileMost) })
	if t.index, err = readIndex(index); err != nil {
		return nil, err
	}
	// What was there before the capture.
	before := make(map[string][]*Call)
	for _, pattern := range []string{"startup-*", "device-resources-*", "unused-device-resources-*"} {
		files, err := filepath.Glob(filepath.Join(escapeGlob(folder), pattern))
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			calls, err := t.callsOf(file)
			if err != nil {
				return nil, err
			}
			before[pattern] = append(before[pattern], calls...)
		}
	}
	if t.Calls, err = t.callsOf(filepath.Join(folder, "capture")); err != nil {
		return nil, err
	}
	numberObjects(before["startup-*"], before["device-resources-*"], before["unused-device-resources-*"], t.Calls)
	// First what the capture does not use, as some of what it uses is only told there.
	for _, calls := range [][]*Call{before["unused-device-resources-*"], before["device-resources-*"]} {
		for _, call := range calls {
			t.take(call)
		}
	}
	encoders := make(map[*Object]*Encoder)
	buffers := make(map[*Object]*CommandBuffer)
	all := t.Calls
	t.Calls = make([]*Call, 0, len(all))
	for _, call := range all {
		// Where a pipeline is made there are notes on what it takes. They are no calls: whoever
		// counts them asks the replaying engine for others than are meant.
		if call.Function == reflection {
			t.take(call)
			continue
		}
		call.Index, t.now = len(t.Calls), len(t.Calls)
		t.Calls = append(t.Calls, call)
		t.take(call)
		t.arrange(call, buffers, encoders)
	}
	// What the capture changed of the contents.
	after, _ := filepath.Glob(filepath.Join(escapeGlob(folder), "delta-device-resources-*"))
	for _, file := range after {
		if calls, err := t.callsOf(file); err == nil {
			for _, call := range calls {
				t.take(call)
			}
		}
	}
	t.versions()
	t.Device = t.deviceName()
	if data, err := readWhole(PlacesFile(folder), fileMost); err == nil {
		_ = json.Unmarshal(data, &t.Places)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return t, nil
}

// escapeGlob keeps a folder's own brackets from being a pattern's. Windows has no way to, and
// takes them as they are where no pattern can be meant.
func escapeGlob(folder string) string {
	if os.PathSeparator == '\\' {
		return folder
	}
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(folder)
}

func (t *Trace) callsOf(file string) ([]*Call, error) {
	data, err := readWhole(file, fileMost)
	if err != nil {
		return nil, err
	}
	calls, err := readCalls(data)
	if err != nil {
		return nil, E.Cause(err, filepath.Base(file))
	}
	return calls, nil
}

// madeClasses are the classes of what a call answers, by what its name has in it. The first
// that fits is meant.
var madeClasses = [][2]string{
	{"newCommandQueue", "MTLCommandQueue"},
	{"newMTL4CommandQueue", "MTL4CommandQueue"},
	{"newCommandAllocator", "MTL4CommandAllocator"},
	{"newArgumentTable", "MTL4ArgumentTable"},
	{"newCompiler", "MTL4Compiler"},
	{"newCounterHeap", "MTL4CounterHeap"},
	{"newTextureViewPool", "MTLTextureViewPool"},
	{"newTensor", "MTLTensor"},
	{"machineLearningCommandEncoder", "MTLMachineLearningCommandEncoder"},
	{"newRenderPipelineState", "MTLRenderPipelineState"},
	{"newComputePipelineState", "MTLComputePipelineState"},
	{"newDepthStencilState", "MTLDepthStencilState"},
	{"newSamplerState", "MTLSamplerState"},
	{"newTexture", "MTLTexture"},
	{"newSharedTexture", "MTLTexture"},
	{"newBuffer", "MTLBuffer"},
	{"newDefaultLibrary", "MTLLibrary"},
	{"newLibrary", "MTLLibrary"},
	{"newFunction", "MTLFunction"},
	{"newHeap", "MTLHeap"},
	{"newFence", "MTLFence"},
	{"newSharedEvent", "MTLSharedEvent"},
	{"newEvent", "MTLEvent"},
	{"newIndirectCommandBuffer", "MTLIndirectCommandBuffer"},
	{"newAccelerationStructure", "MTLAccelerationStructure"},
	{"newArgumentEncoder", "MTLArgumentEncoder"},
	{"newResidencySet", "MTLResidencySet"},
	{"newDynamicLibrary", "MTLDynamicLibrary"},
	{"newBinaryArchive", "MTLBinaryArchive"},
	{"newVisibleFunctionTable", "MTLVisibleFunctionTable"},
	{"newIntersectionFunctionTable", "MTLIntersectionFunctionTable"},
	{"newRasterizationRateMap", "MTLRasterizationRateMap"},
	{"arallelRenderCommandEncoderWith", "MTLParallelRenderCommandEncoder"},
	{"enderCommandEncoder", "MTLRenderCommandEncoder"},
	{"omputeCommandEncoder", "MTLComputeCommandEncoder"},
	{"blitCommandEncoder", "MTLBlitCommandEncoder"},
	{"accelerationStructureCommandEncoder", "MTLAccelerationStructureCommandEncoder"},
	{"resourceStateCommandEncoder", "MTLResourceStateCommandEncoder"},
	{"ommandBuffer", "MTLCommandBuffer"},
	{"nextDrawable", "CAMetalDrawable"},
	{"CAMetalDrawable_texture", "MTLTexture"},
}

// object answers the object that is at an address at this point of the capture.
func (t *Trace) object(address uint64, class string) *Object {
	if address == 0 {
		return nil
	}
	known := t.latest[address]
	if known == nil {
		known = &Object{Address: address, Class: class}
		t.latest[address] = known
		t.Objects = append(t.Objects, known)
	}
	if known.Class == "" {
		known.Class = class
	}
	return known
}

// take learns from a call what it tells of the objects, and names them in it.
func (t *Trace) take(call *Call) {
	class, method, _ := strings.Cut(call.Function, "_")
	if !strings.HasPrefix(class, "MTL") && !strings.HasPrefix(class, "CA") {
		class = ""
	}
	call.Receiver = t.object(call.receiver, class)
	for index := range call.Arguments {
		t.name(&call.Arguments[index])
	}
	if call.Result != nil && call.Result.Kind == KindObject && call.Result.Bits != 0 {
		var made string
		for _, entry := range madeClasses {
			if strings.Contains(call.Function, entry[0]) {
				made = entry[1]
				break
			}
		}
		// An address is used again once what was there is gone.
		if known := t.latest[call.Result.Bits]; known == nil || made != "" && call.Function != "CAMetalDrawable_texture" {
			object := &Object{Address: call.Result.Bits, Class: made, Made: call, number: call.number}
			t.latest[object.Address] = object
			t.Objects = append(t.Objects, object)
		}
		call.Result.Object = t.latest[call.Result.Bits]
		if call.Function == "CAMetalDrawable_texture" && call.Result.Object.Made != call && call.number != 0 {
			call.Result.Object.handed = append(call.Result.Object.handed, handedOut{call.Index, call.number})
		}
		if call.Result.Object.Label == "" {
			call.Result.Object.Label = t.label(call.Result.Object)
		}
	}
	receiver := call.Receiver
	if receiver == nil || call.Unread {
		return
	}
	if isMetal4(call.Function) {
		t.resolve(call)
	}
	t.takeMetal4(call)
	argument := func(index int) Value {
		if index < len(call.Arguments) {
			return call.Arguments[index]
		}
		return Value{}
	}
	switch {
	case strings.HasPrefix(method, "set") && strings.Contains(method, "Bytes_length_atIndex"):
		if data, err := t.Contents(argument(0).Text); err == nil && len(data) > 0 {
			call.Bytes = bytesText(data[:min(uint64(len(data)), argument(1).Bits)], bytesMost)
		}
	case method == "setLabel":
		receiver.Label = argument(0).Text
		if receiver.again != nil {
			receiver.again.Label = receiver.Label
		}
	case method == "allocatedSize":
		receiver.Size = argument(0).Bits
	case strings.HasPrefix(method, "newBuffer") && call.Result != nil && call.Result.Object != nil:
		for index, value := range call.Arguments {
			if value.Kind == KindContents {
				call.Result.Object.Contents = append(call.Result.Object.Contents, Contents{Name: value.Text, ByteCount: argument(index + 1).Bits})
				break
			}
		}
	case strings.HasPrefix(method, "harvested_replaceRegion"):
		region := argument(0).Items
		if len(region) == 6 {
			level := Contents{
				Name: argument(3).Text, Level: argument(1).Bits, Slice: argument(2).Bits,
				Width: region[3].Bits, Height: region[4].Bits, BytesPerRow: argument(4).Bits, ByteCount: argument(5).Bits,
			}
			if total := argument(6).Bits; total > level.ByteCount {
				level.Offset = total - level.ByteCount
			}
			if !slices.Contains(receiver.Contents, level) {
				receiver.Contents = append(receiver.Contents, level)
			}
		}
	case call.Function == reflection:
		t.reflect(receiver, call.Arguments)
	}
}

func (t *Trace) name(value *Value) {
	switch value.Kind {
	case KindObject:
		value.Object = t.object(value.Bits, "")
	case KindList:
		for index := range value.Items {
			t.name(&value.Items[index])
		}
	}
}

// reflection is what the capture notes of functions and pipelines, by a number for what it is.
const reflection = "call 0xffffd010"

const (
	noteVertex     = 103
	noteFragment   = 104
	noteKernel     = 106
	noteStatistics = 116
)

func (t *Trace) reflect(object *Object, arguments []Value) {
	if len(arguments) < 2 {
		return
	}
	stages := map[uint64]string{noteVertex: "vertex", noteFragment: "fragment", noteKernel: "kernel"}
	kinds := []string{"buffer", "threadgroup memory", "texture", "sampler"}
	note := arguments[0].Bits
	if note == noteStatistics && arguments[1].Kind == KindContents {
		object.statistics = arguments[1].Text
		return
	}
	stage, known := stages[note]
	// A name, then as MTLArgument has them: the type, the access, whether it is used, the index.
	if !known || len(arguments) < 6 || arguments[1].Kind != KindText {
		return
	}
	argument := Argument{Stage: stage, Name: arguments[1].Text, Index: arguments[5].Bits, Kind: "kind " + strconv.FormatUint(arguments[2].Bits, 10)}
	if arguments[2].Bits < uint64(len(kinds)) {
		argument.Kind = kinds[arguments[2].Bits]
	}
	object.arguments = append(object.arguments, argument)
}

// arrange puts a call where it belongs among the command buffers.
func (t *Trace) arrange(call *Call, buffers map[*Object]*CommandBuffer, encoders map[*Object]*Encoder) {
	receiver := call.Receiver
	if receiver == nil || t.commits(call, buffers) {
		return
	}
	made := func() *Object {
		if call.Result == nil {
			return nil
		}
		return call.Result.Object
	}
	if encoder := encoders[receiver]; encoder != nil {
		encoder.Calls = append(encoder.Calls, call)
		switch work(call.Function) {
		case workDraw:
			encoder.Draws++
		case workDispatch:
			encoder.Dispatches++
		case workCopy:
			encoder.Copies++
		}
		// The threads of a parallel pass each have an encoder of their own.
		if inner := made(); inner != nil && strings.HasSuffix(inner.Class, "CommandEncoder") {
			part := &Encoder{Object: inner, Buffer: encoder.Buffer, Pass: encoder.Pass}
			encoders[inner] = part
			encoder.Buffer.Encoders = append(encoder.Buffer.Encoders, part)
		}
		return
	}
	if object := made(); object != nil && object.Class == "MTLCommandBuffer" {
		buffer := &CommandBuffer{Object: object, Queue: receiver}
		if isMetal4(call.Function) {
			// The queue is only told at the end.
			buffer.Queue = nil
		}
		buffers[object] = buffer
		t.Buffers = append(t.Buffers, buffer)
		return
	}
	buffer := buffers[receiver]
	if buffer == nil {
		if receiver.Class != "MTLCommandBuffer" || call.Function == "MTLCommandBuffer_indirectArgumentBufferData" {
			return
		}
		// It was made before the capture began.
		buffer = &CommandBuffer{Object: receiver}
		buffers[receiver] = buffer
		t.Buffers = append(t.Buffers, buffer)
	}
	if object := made(); object != nil && strings.HasSuffix(object.Class, "CommandEncoder") {
		encoder := &Encoder{Object: object, Buffer: buffer}
		if len(call.Arguments) > 0 && strings.HasSuffix(object.Class, "RenderCommandEncoder") {
			encoder.Pass = t.pass(call.Arguments[0], isMetal4(call.Function))
		}
		encoders[object] = encoder
		buffer.Encoders = append(buffer.Encoders, encoder)
		return
	}
	if strings.Contains(call.Function, "_present") {
		buffer.Presents = true
	}
	buffer.Calls = append(buffer.Calls, call)
}

type workKind int

const (
	workNone workKind = iota
	workDraw
	workDispatch
	workCopy
)

// work tells whether a call has the GPU do something, rather than set how.
func work(function string) workKind {
	class, method, _ := strings.Cut(function, "_")
	switch {
	case strings.HasPrefix(method, "draw"), strings.HasPrefix(method, "executeCommandsInBuffer"):
		return workDraw
	case strings.HasPrefix(method, "dispatch"):
		return workDispatch
	case (class == "MTLBlitCommandEncoder" || class == "MTL4ComputeCommandEncoder") && (strings.HasPrefix(method, "copy") || strings.HasPrefix(method, "fill") || strings.HasPrefix(method, "generateMipmaps")),
		(class == "MTLAccelerationStructureCommandEncoder" || class == "MTL4ComputeCommandEncoder") && (strings.HasPrefix(method, "build") || strings.HasPrefix(method, "refit") || strings.HasPrefix(method, "copy")):
		return workCopy
	}
	return workNone
}

// versions adds the contents that an object had at other moments: their names differ only in
// a number, as in MTLBuffer-11-0 and MTLBuffer-11-1.
func (t *Trace) versions() {
	names := make([]string, 0, len(t.index))
	for name := range t.index {
		if strings.HasPrefix(name, "MTLBuffer-") || strings.HasPrefix(name, "MTLTexture-") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	key := func(name string) string {
		parts := strings.SplitN(name, "-", 4)
		if len(parts) < 3 {
			return name
		}
		parts[2] = ""
		return strings.Join(parts, "-")
	}
	byKey := make(map[string][]string)
	for _, name := range names {
		byKey[key(name)] = append(byKey[key(name)], name)
	}
	for _, object := range t.Objects {
		var all []Contents
		for _, contents := range object.Contents {
			for _, name := range byKey[key(contents.Name)] {
				version := contents
				version.Name = name
				if !slices.Contains(all, version) {
					all = append(all, version)
				}
			}
		}
		object.Contents = all
	}
}

// FindObject answers the object at an address: the last that was there.
func (t *Trace) FindObject(address uint64) (*Object, bool) {
	object := t.latest[address]
	return object, object != nil
}

// Named answers the object at an address, or the one with a label.
func (t *Trace) Named(name string) (*Object, error) {
	if number, isAddress := strings.CutPrefix(strings.ToLower(name), "0x"); isAddress {
		if address, err := strconv.ParseUint(number, 16, 64); err == nil {
			if object, found := t.FindObject(address); found {
				return object, nil
			}
			return nil, E.New("the capture tells of nothing at ", name)
		}
	}
	for _, object := range slices.Backward(t.Objects) {
		if object.Label == name || object.Title() == name {
			return object, nil
		}
	}
	return nil, E.New("no object of the capture is labeled ", strconv.Quote(name))
}

// Encoder answers the pass a call is in.
func (t *Trace) Encoder(call *Call) (*Encoder, bool) {
	for _, buffer := range t.Buffers {
		for _, encoder := range buffer.Encoders {
			if encoder.Object == call.Receiver && slices.Contains(encoder.Calls, call) {
				return encoder, true
			}
		}
	}
	return nil, false
}

// descriptorVersion is how the descriptors begin whose layout is known.
const descriptorVersion = 0xe1

// words answers a descriptor as the numbers it consists of.
func (t *Trace) words(value Value) []uint64 {
	if value.Kind != KindContents {
		return nil
	}
	data, err := t.Contents(value.Text)
	if err != nil || len(data) < 8 || binary.LittleEndian.Uint64(data) != descriptorVersion {
		return nil
	}
	words := make([]uint64, len(data)/8)
	for index := range words {
		words[index] = binary.LittleEndian.Uint64(data[8*index:])
	}
	return words
}

// label answers the label in an object's descriptor, for the objects that are only given one
// there.
func (t *Trace) label(object *Object) string {
	data, words := t.descriptor(object)
	if words == nil {
		return ""
	}
	// The word it is at, and how many others there are.
	type place struct{ at, others int }
	places := map[string][]place{
		"MTLRenderPipelineState": {{pipelineLabel, 475}, {1, 214}}, "MTLDepthStencilState": {{3, 17}}, "MTLSamplerState": {{11, 26}}, "MTL4ArgumentTable": {{2, 6}},
	}
	for _, one := range places[object.Class] {
		if label, length := textAt(data, one.at); length > 0 && len(words) == length+one.others {
			return label
		}
	}
	if strings.HasSuffix(object.Class, "PipelineState") && isMetal4(object.Made.Function) {
		label, _ := textAt(data, 1)
		return label
	}
	return ""
}

// pipelineLabel is the word of a render pipeline's descriptor that its label is at.
const pipelineLabel = 272

// descriptor answers what an object was made by, as bytes and as numbers.
func (t *Trace) descriptor(object *Object) (data []byte, words []uint64) {
	if object == nil || object.Made == nil {
		return nil, nil
	}
	for _, value := range object.Made.Arguments {
		if words = t.words(value); words != nil {
			data, _ = t.Contents(value.Text)
			return data, words
		}
	}
	return nil, nil
}

// textAt answers the text that a descriptor has at a word, and how many words it takes: it ends with
// a 0 and is filled up.
func textAt(data []byte, word int) (text string, length int) {
	if word < 0 || 8*word >= len(data) {
		return "", 0
	}
	end := bytes.IndexByte(data[8*word:], 0)
	if end < 0 || !utf8.Valid(data[8*word:8*word+end]) {
		return "", 0
	}
	return string(data[8*word : 8*word+end]), end/8 + 1
}

// Pass is what a render pass draws into.
type Pass struct {
	Colors         map[int]Attachment
	Depth, Stencil *Attachment
}

// Attachment is one of a pass's targets.
type Attachment struct {
	Texture *Object
	Resolve *Object
	// Level, Slice and Plane say which part of the texture it is.
	Level, Slice, Plane uint64

	Load  uint64
	Store uint64
	// Clear is the color, or the depth, it is cleared with.
	Clear []float64
}

// A pass's descriptor has the color attachments that are set, each behind its index, then -1,
// then depth and stencil. One of Metal 4 begins a word earlier, has more behind the depth, and
// tells what the stencil is cleared to.
const (
	passFirst        = 2
	passFirst4       = 1
	attachmentLength = 17
	attachmentLoad   = 8
	attachmentClear  = 11
)

func (t *Trace) pass(descriptor Value, metal4 bool) *Pass {
	words := t.words(descriptor)
	if words == nil {
		return nil
	}
	read := func(at, clear int) *Attachment {
		if at+attachmentLength > len(words) || words[at] == 0 {
			return nil
		}
		attachment := &Attachment{Texture: t.object(words[at], "MTLTexture"), Level: words[at+1], Slice: words[at+2], Plane: words[at+3], Resolve: t.object(words[at+4], "MTLTexture"), Load: words[at+attachmentLoad], Store: words[at+attachmentLoad+1]}
		for index := range clear {
			attachment.Clear = append(attachment.Clear, math.Float64frombits(words[at+attachmentClear+index]))
		}
		return attachment
	}
	pass := &Pass{Colors: make(map[int]Attachment)}
	at := passFirst
	if metal4 {
		at = passFirst4
	}
	for at < len(words) && words[at] != math.MaxUint64 {
		if words[at] > 7 {
			return nil
		}
		if attachment := read(at+1, 4); attachment != nil {
			pass.Colors[int(words[at])] = *attachment
		}
		at += attachmentLength
	}
	if metal4 {
		pass.Depth, pass.Stencil = read(at+2, 1), read(at+24, 1)
		return pass
	}
	pass.Depth = read(at+1, 1)
	pass.Stencil = read(at+1+attachmentLength, 0)
	return pass
}

// Addresses are the addresses of all the calls' stacks, each once.
func (t *Trace) Addresses() []uint64 {
	seen := make(map[uint64]bool)
	var addresses []uint64
	for _, call := range t.Calls {
		for _, address := range call.Stack {
			if !seen[address] {
				seen[address] = true
				addresses = append(addresses, address)
			}
		}
	}
	return addresses
}

// SavePlaces keeps where the addresses of the stacks are with the capture.
func (t *Trace) SavePlaces(places map[uint64]Place) error {
	data, err := json.Marshal(places)
	if err != nil {
		return err
	}
	t.Places = places
	return os.WriteFile(PlacesFile(t.Folder), data, 0o600)
}
