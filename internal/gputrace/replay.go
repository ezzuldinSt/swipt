package gputrace

import (
	"cmp"
	"encoding/binary"
	"image"
	"slices"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/dtx"
)

// What is asked of Apple's engine that replays captures on the device, GPUToolsReplay, and what
// it answers.

// numberObjects numbers the objects as the engine does, which goes through the files in this order:
// each object that a call makes is given the next number, and so is one that is only called.
// The device is the first.
func numberObjects(files ...[]*Call) {
	known := make(map[uint64]bool)
	last := uint64(0)
	for _, calls := range files {
		for _, call := range calls {
			// What a capture notes for itself has no name, and the screen is none of Metal's.
			if !strings.HasPrefix(call.Function, "MTL") && !strings.HasPrefix(call.Function, "CA") {
				continue
			}
			// A command buffer's arguments are told before the call that makes it.
			if strings.HasSuffix(call.Function, "_indirectArgumentBufferData") {
				continue
			}
			if call.receiver != 0 && !known[call.receiver] {
				last++
				known[call.receiver] = true
			}
			// A handle that another process takes an event by is none of Metal's objects.
			if strings.HasSuffix(call.Function, "_newSharedEventHandle") {
				continue
			}
			if call.Result != nil && call.Result.Kind == KindObject && call.Result.Bits != 0 {
				last++
				known[call.Result.Bits] = true
				call.number = last
			}
		}
	}
}

// Target is a texture, or a part of one, that work of the GPU writes to.
type Target struct {
	// Name is what it is to the pass: color 0, depth and so on.
	Name                string
	Object              *Object
	Level, Slice, Depth uint64
	// Stencil tells that it is the stencil of a texture that has both.
	Stencil bool
}

// size answers how large a level of a texture is, as its descriptor tells.
func (t *Trace) size(texture *Object, level uint64) (width, height uint64) {
	if texture.Made == nil {
		return 0, 0
	}
	for _, value := range texture.Made.Arguments {
		if words := t.words(value); len(words) > 13 {
			return max(words[3]>>min(level, 63), 1), max(words[4]>>min(level, 63), 1)
		}
	}
	return 0, 0
}

// Size is how large a target is, 0 where the capture does not tell.
func (t *Trace) Size(target Target) (width, height uint64) {
	return t.size(target.Object, target.Level)
}

// Targets are what a call may have changed: the targets of its render pass, what is copied to,
// or the textures and buffers a kernel is given.
func (t *Trace) Targets(call *Call) []Target {
	var targets []Target
	add := func(name string, object *Object, level, slice, depth uint64) {
		if object == nil || object.number == 0 || object.Class != "MTLTexture" && object.Class != "MTLBuffer" {
			return
		}
		target := Target{Name: name, Object: object, Level: level, Slice: slice, Depth: depth, Stencil: name == "stencil"}
		for _, other := range targets {
			if other.Object == object && other.Level == level && other.Slice == slice && other.Depth == depth && other.Stencil == target.Stencil {
				return
			}
		}
		targets = append(targets, target)
	}
	encoder, found := t.Encoder(call)
	if !found {
		return nil
	}
	if encoder.Pass != nil {
		for index := range 8 {
			if color, set := encoder.Pass.Colors[index]; set {
				add("color "+strconv.Itoa(index), color.Texture, color.Level, color.Slice, color.Plane)
			}
		}
		if depth := encoder.Pass.Depth; depth != nil {
			add("depth", depth.Texture, depth.Level, depth.Slice, depth.Plane)
		}
		if stencil := encoder.Pass.Stencil; stencil != nil {
			add("stencil", stencil.Texture, stencil.Level, stencil.Slice, stencil.Plane)
		}
		return targets
	}
	switch _, method, _ := strings.Cut(call.Function, "_"); {
	case work(call.Function) == workCopy:
		// The parts of the name are what the arguments are: toTexture, destinationSlice.
		var to *Object
		var level, slice uint64
		for index, name := range strings.Split(method, "_") {
			if index >= len(call.Arguments) {
				break
			}
			switch value := call.Arguments[index]; {
			case value.Kind == KindObject && (to == nil && index == 0 || strings.HasPrefix(name, "to")):
				to = value.Object
			case name == "destinationLevel":
				level = value.Bits
			case name == "destinationSlice":
				slice = value.Bits
			}
		}
		add("copied to", to, level, slice, 0)
	case work(call.Function) == workDispatch:
		bound := make(map[string]*Object)
		var order []string
		for _, earlier := range encoder.Calls {
			if earlier.Index >= call.Index {
				break
			}
			if strings.HasPrefix(earlier.Method(), "setArgumentTable") && len(earlier.Arguments) > 0 && earlier.Arguments[0].Object != nil {
				// What it holds counts as it is at the call. Another table takes its place.
				clear(bound)
				order = order[:0]
				for _, one := range t.Bound(earlier.Arguments[0].Object, call) {
					name := one.Kind + " " + strconv.FormatUint(one.Index, 10)
					order, bound[name] = append(order, name), one.Object
				}
				continue
			}
			name, isTexture := "buffer ", strings.Contains(earlier.Function, "_setTexture_")
			if isTexture {
				name = "texture "
			} else if !strings.Contains(earlier.Function, "_setBuffer_") {
				continue
			}
			if len(earlier.Arguments) < 2 || earlier.Arguments[0].Kind != KindObject {
				continue
			}
			name += strconv.FormatUint(earlier.Arguments[len(earlier.Arguments)-1].Bits, 10)
			if _, set := bound[name]; !set {
				order = append(order, name)
			}
			bound[name] = earlier.Arguments[0].Object
		}
		for _, name := range order {
			add(name, bound[name], 0, 0, 0)
		}
	}
	return targets
}

// ReplayRequest are ten numbers that ask the helper in the app for what a target holds once a
// number of calls were made: see swiptReplayFetch. Textures larger than most pixels are asked
// for smaller.
func (t *Trace) ReplayRequest(target Target, calls int, most uint64) ([10]uint64, error) {
	if target.Object == nil || target.Object.number == 0 {
		return [10]uint64{}, E.New("the capture does not tell how ", target.Object.Title(), " was made, so it is not replayed")
	}
	if target.Object.Class == "MTLBuffer" {
		length := target.Object.length()
		return [10]uint64{2, target.Object.NumberAt(calls), uint64(calls), 0, min(length, bufferMost)}, nil
	}
	width, height := t.size(target.Object, target.Level)
	if width == 0 || height == 0 {
		return [10]uint64{}, E.New("the capture does not tell the size of ", target.Object.Title())
	}
	if largest := max(width, height); most > 0 && largest > most {
		width, height = max(width*most/largest, 1), max(height*most/largest, 1)
	}
	var plane uint64
	if target.Stencil {
		plane = 1
	}
	return [10]uint64{1, target.Object.NumberAt(calls), uint64(calls), target.Slice, target.Level, target.Depth, plane, width, height, 1}, nil
}

// bufferMost is how much of a buffer is asked for.
const bufferMost = 1 << 20

func (o *Object) length() uint64 {
	if o.Made == nil {
		return 0
	}
	_, method, _ := strings.Cut(o.Made.Function, "_")
	names := strings.Split(method, "_")
	for index, value := range o.Made.Arguments {
		// newBufferWithLength_options, newBufferWithBytes_length_options and the like.
		if index < len(names) && (strings.HasSuffix(names[index], "Length") || names[index] == "length") {
			return value.Bits
		}
	}
	return 0
}

// AnyResource answers a texture or a buffer that was there before the capture's first call, by
// what kind it is and its number: the engine plays for the sake of one. For one that no call uses it
// does not, so that this is the last choice.
func (t *Trace) AnyResource() (kind, number uint64, found bool) {
	made := make(map[*Call]bool, len(t.Calls))
	for _, call := range t.Calls {
		made[call] = true
	}
	for _, used := range []bool{true, false} {
		for _, object := range t.Objects {
			if object.number == 0 || object.Made == nil || made[object.Made] || object.Class != "MTLTexture" && object.Class != "MTLBuffer" || used && len(t.Uses(object)) == 0 {
				continue
			}
			if object.Class == "MTLTexture" {
				return 1, object.number, true
			}
			kind, number, found = 2, object.number, true
		}
		if found {
			break
		}
	}
	return kind, number, found
}

// WholeRequests are two requests that have the engine play all of the capture: the first for what is
// there from the beginning, or else early, which it goes back for, and the other for what is changed
// late.
func (t *Trace) WholeRequests() (first, last [10]uint64, found bool) {
	for _, call := range slices.Backward(t.Calls) {
		targets := t.Targets(call)
		if len(targets) == 0 {
			continue
		}
		if last, found = t.CallRequest(call, len(t.Calls)-1); !found {
			return first, last, false
		}
		if kind, number, there := t.AnyResource(); there {
			return anyRequest(kind, number, 0), last, true
		}
		first = last
		if made := targets[0].Object.Made; made != nil {
			first[2] = uint64(made.Index + 1)
		}
		return first, last, true
	}
	return first, last, false
}

func anyRequest(kind, number uint64, calls int) [10]uint64 {
	if kind == 1 {
		return [10]uint64{kind, number, uint64(calls), 7: 1, 8: 1}
	}
	return [10]uint64{kind, number, uint64(calls), 4: 4}
}

// CallRequest is a request for something that a call changes, once so many calls are made: for that
// the engine has to play the call.
func (t *Trace) CallRequest(call *Call, calls int) (request [10]uint64, found bool) {
	for _, target := range t.Targets(call) {
		if request, err := t.ReplayRequest(target, calls, 1); err == nil {
			return request, true
		}
	}
	kind, number, found := t.AnyResource()
	return anyRequest(kind, number, calls), found
}

// Replayed is what a target held at a point of the capture.
type Replayed struct {
	Target Target
	// Width, Height and BytesPerRow are a texture's, which may be smaller than it is itself.
	Width, Height, BytesPerRow uint64
	Format                     string
	Data                       []byte
}

// What the engine tells of each thing it answers: which it is, where its bytes are among all,
// and of a texture its size and format.
const (
	replayedLength = 80
	replayedNumber = 8
	replayedOffset = 24
	replayedSize   = 28
	replayedWidth  = 48
	replayedHeight = 52
	replayedFormat = 56
	replayedRow    = 64
)

// Answer is one thing of what the engine answers, in the order it was asked.
type Answer struct {
	number, width, height, row, format uint64
	Data                               []byte
}

// ReadAnswers reads what the engine answers.
func ReadAnswers(data []byte) ([]Answer, error) {
	archive, err := dtx.UnmarshalArchive(data)
	if err != nil {
		return nil, E.Cause(err, "read what the engine answered")
	}
	parts, _ := archive.(map[string]any)
	notes, _ := parts["info"].([]byte)
	all, _ := parts["data"].([]byte)
	var answers []Answer
	for ; len(notes) >= replayedLength; notes = notes[replayedLength:] {
		from, size := uint64(binary.LittleEndian.Uint32(notes[replayedOffset:])), uint64(binary.LittleEndian.Uint32(notes[replayedSize:]))
		if from+size > uint64(len(all)) {
			return answers, E.New("what the engine answered is cut short")
		}
		answers = append(answers, Answer{
			number: binary.LittleEndian.Uint64(notes[replayedNumber:]),
			width:  uint64(binary.LittleEndian.Uint16(notes[replayedWidth:])), height: uint64(binary.LittleEndian.Uint16(notes[replayedHeight:])),
			format: uint64(binary.LittleEndian.Uint16(notes[replayedFormat:])), row: uint64(binary.LittleEndian.Uint32(notes[replayedRow:])),
			Data: all[from : from+size],
		})
	}
	return answers, nil
}

// ReadReplayed reads what the engine answered to requests for targets, in the order they were
// asked. What it did not answer is left out.
func ReadReplayed(data []byte, targets []Target) ([]Replayed, error) {
	parts, err := ReadAnswers(data)
	if err != nil {
		return nil, err
	}
	return ReplayedOf(parts, targets)
}

// ReplayedOf does it with answers that are read.
func ReplayedOf(parts []Answer, targets []Target) ([]Replayed, error) {
	var replayed []Replayed
	next := 0
	for _, part := range parts {
		for next < len(targets) && !targets[next].Object.has(part.number) {
			next++
		}
		if next == len(targets) {
			return replayed, E.New("the engine answered with an object that was not asked for")
		}
		one := Replayed{Target: targets[next], Data: part.Data}
		next++
		if one.Target.Object.Class == "MTLTexture" {
			one.Width, one.Height, one.BytesPerRow = part.width, part.height, part.row
			one.Format = pixelFormat(part.format)
		}
		replayed = append(replayed, one)
	}
	return replayed, nil
}

// PNG is a replayed texture as a picture.
func (r *Replayed) PNG() ([]byte, error) {
	picture, err := r.picture()
	if err != nil {
		return nil, err
	}
	return encoded(picture)
}

func (r *Replayed) picture() (image.Image, error) {
	return pictureOf(r.Data, r.Format, Contents{Width: r.Width, Height: r.Height, BytesPerRow: r.BytesPerRow})
}

// Text tells what it is, and of a buffer what it holds.
func (r *Replayed) Text() string {
	text := r.Target.Name
	if text != "" {
		text += ": "
	}
	text += r.Target.Object.Title()
	if r.Target.Object.Class != "MTLTexture" {
		return text + ": " + bytesText(r.Data, bytesTold)
	}
	return text + ", " + r.Format + ", " + strconv.FormatUint(r.Width, 10) + " × " + strconv.FormatUint(r.Height, 10)
}

// PassTime is how long the GPU took for a pass.
type PassTime struct {
	Encoder *Encoder
	// Begin is when it began, from the begin of its command buffer, and Total how long all of
	// it took. A render pass has two parts, which overlap with those of other passes.
	Begin, Total, Vertex, Fragment time.Duration
	// FragmentBegin is when the pixels were begun with.
	FragmentBegin time.Duration
	// Buffer is how long its whole command buffer took.
	Buffer time.Duration
}

// noTime is what Metal answers for a stage that a pass has not.
const noTime = ^uint64(0)

// ReadTimes reads what swiptReplayTime tells of several rounds, and answers one that took as long
// as most.
func (t *Trace) ReadTimes(text string) ([]PassTime, error) {
	var encoders []*Encoder
	for _, buffer := range t.Buffers {
		for _, encoder := range buffer.Encoders {
			if encoder.kind() != "" {
				encoders = append(encoders, encoder)
			}
		}
	}
	slices.SortStableFunc(encoders, func(a, b *Encoder) int { return a.first() - b.first() })
	rounds := make(map[string][]PassTime)
	var order []string
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if failure, failed := strings.CutPrefix(line, "error "); failed {
			return nil, E.New(failure)
		}
		fields := strings.Fields(line)
		if len(fields) != 6 && len(fields) != 8 {
			continue
		}
		round := fields[0]
		if _, begun := rounds[round]; !begun {
			order = append(order, round)
		}
		at := len(rounds[round])
		if at >= len(encoders) {
			return nil, E.New("the replay has more passes than the capture")
		}
		kind := encoders[at].kind()
		if fields[1] != kind {
			return nil, E.New("the replay's passes are others than the capture's: pass ", at+1, " is of kind ", fields[1], " instead of ", kind)
		}
		pass, err := readTime(fields)
		if err != nil {
			return nil, err
		}
		pass.Encoder = encoders[at]
		rounds[round] = append(rounds[round], pass)
	}
	if len(order) == 0 {
		return nil, E.New("the GPU told no times")
	}
	// The round that took as long as most is told whole, as the times of its passes go together.
	sums := make(map[string]time.Duration)
	for round, passes := range rounds {
		for _, pass := range passes {
			sums[round] += pass.Total
		}
	}
	whole := slices.DeleteFunc(slices.Clone(order), func(round string) bool { return len(rounds[round]) != len(encoders) })
	if len(whole) == 0 {
		return nil, E.New("the replay has ", len(rounds[order[0]]), " passes, and the capture ", len(encoders))
	}
	slices.SortStableFunc(whole, func(a, b string) int { return cmp.Compare(sums[a], sums[b]) })
	return rounds[whole[len(whole)/2]], nil
}

// readTime reads what is told of a pass: its round, its kind, when its command buffer began and
// ended, and two times or, of a render pass, four.
func readTime(fields []string) (PassTime, error) {
	begin, _ := strconv.ParseFloat(fields[2], 64)
	end, _ := strconv.ParseFloat(fields[3], 64)
	var times [4]uint64
	for index := range fields[4:] {
		value, err := strconv.ParseUint(fields[4+index], 10, 64)
		if err != nil {
			return PassTime{}, E.New("the times are not understood: ", strings.Join(fields, " "))
		}
		times[index] = value
	}
	// The GPU's times are in nanoseconds of the clock that tells the command buffers'.
	start := uint64(begin * 1e9)
	since := func(value uint64) time.Duration {
		if value == noTime || value == 0 || value < start {
			return 0
		}
		return time.Duration(value - start)
	}
	length := func(from, to uint64) time.Duration {
		if from == noTime || to == noTime || from == 0 || to < from {
			return 0
		}
		return time.Duration(to - from)
	}
	pass := PassTime{Begin: since(times[0]), Total: length(times[0], times[1]), Buffer: time.Duration((end - begin) * 1e9)}
	if len(fields) == 8 {
		pass.Vertex, pass.Fragment, pass.FragmentBegin = length(times[0], times[1]), length(times[2], times[3]), since(times[2])
		pass.Total = pass.Vertex + pass.Fragment
	}
	return pass, nil
}

// TimesText tells how long the passes took, each with its share of all.
func (t *Trace) TimesText(times []PassTime) string {
	var all time.Duration
	for _, pass := range times {
		all += pass.Total
	}
	var text strings.Builder
	var buffer *CommandBuffer
	for _, pass := range times {
		if pass.Encoder.Buffer != buffer {
			buffer = pass.Encoder.Buffer
			title := "command buffer"
			if buffer != nil && buffer.Object.Label != "" {
				title += " " + strconv.Quote(buffer.Object.Label)
			}
			text.WriteString(title + ": " + shortTime(pass.Buffer) + " on the GPU\n")
		}
		share := ""
		if all > 0 {
			share = ", " + strconv.Itoa(int((pass.Total*100+all/2)/all)) + "% of all"
		}
		text.WriteString("  #" + strconv.Itoa(pass.Encoder.first()) + " " + pass.Encoder.Text() + "\n    " + pass.Text() + share + "\n")
	}
	return strings.TrimSuffix(text.String(), "\n")
}

// Text tells how long the pass took.
func (p *PassTime) Text() string {
	text := shortTime(p.Total)
	if p.Vertex > 0 || p.Fragment > 0 {
		text += " (vertices " + shortTime(p.Vertex) + ", pixels " + shortTime(p.Fragment) + ")"
	}
	return text
}

func shortTime(length time.Duration) string {
	switch {
	case length < 10*time.Microsecond:
		return strconv.FormatFloat(float64(length)/float64(time.Microsecond), 'f', 1, 64) + " µs"
	case length < time.Millisecond:
		return strconv.Itoa(int(length.Round(time.Microsecond)/time.Microsecond)) + " µs"
	}
	return strconv.FormatFloat(float64(length)/float64(time.Millisecond), 'f', 2, 64) + " ms"
}

// First is the number of the pass's first call.
func (p *PassTime) First() int { return p.Encoder.first() }

func (e *Encoder) first() int {
	if len(e.Calls) == 0 {
		return 0
	}
	return e.Calls[0].Index
}

// kind is what swiptReplayTime calls the kinds of passes, nothing for one it does not time.
func (e *Encoder) kind() string {
	switch e.Object.Class {
	case "MTLRenderCommandEncoder", "MTLParallelRenderCommandEncoder":
		return "1"
	case "MTLComputeCommandEncoder":
		return "2"
	case "MTLBlitCommandEncoder":
		return "3"
	}
	return ""
}
