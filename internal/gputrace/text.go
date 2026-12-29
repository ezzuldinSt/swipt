package gputrace

import (
	"cmp"
	_ "embed"
	"encoding/binary"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/swipt-automation/swipt/internal/coredevice/dtx"
)

//go:embed formats.txt
var formatNames string

var pixelFormats = sync.OnceValue(func() map[uint64]string {
	names := make(map[uint64]string)
	for line := range strings.Lines(formatNames) {
		number, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		if value, err := strconv.ParseUint(number, 10, 64); err == nil {
			names[value] = name
		}
	}
	return names
})

func named(names []string, value uint64) string {
	if value < uint64(len(names)) {
		return names[value]
	}
	return strconv.FormatUint(value, 10)
}

func pixelFormat(value uint64) string {
	if name, known := pixelFormats()[value]; known {
		return name
	}
	return "pixel format " + strconv.FormatUint(value, 10)
}

// meanings are the names of the numbers that parts of calls take.
var meanings = map[string][]string{
	"drawPrimitives": primitives, "drawIndexedPrimitives": primitives, "drawPatches": nil,
	"indexType": {"uint16", "uint32"}, "setCullMode": {"none", "front", "back"}, "setFrontFacingWinding": {"clockwise", "counterclockwise"},
	"setTriangleFillMode": {"fill", "lines"}, "setDepthClipMode": {"clip", "clamp"}, "setPurgeableState": {"", "keep current", "non-volatile", "volatile", "empty"},
	"visibilityOptions": {"none", "device", "resource alias", "device and resource alias"},
}

var (
	primitives    = []string{"points", "lines", "line strip", "triangles", "triangle strip"}
	loadActions   = []string{"don't care", "load", "clear"}
	storeActions  = []string{"don't care", "store", "resolve", "store and resolve", "unknown", "custom sample depth store"}
	textureTypes  = []string{"1D", "1D array", "2D", "2D array", "2D multisample", "cube", "cube array", "3D", "2D multisample array", "buffer"}
	storageModes  = []string{"shared", "managed", "private", "memoryless"}
	comparisons   = []string{"never", "less", "equal", "less or equal", "greater", "not equal", "greater or equal", "always"}
	textureUsages = []string{"shader read", "shader write", "render target", "", "pixel format view", "shader atomic"}
)

// Title is how an object is called in text: its label, or else its address.
func (o *Object) Title() string {
	if o == nil {
		return "nil"
	}
	class := o.Class
	if class == "" {
		class = "object"
	}
	if o.Label != "" {
		return class + " " + strconv.Quote(o.Label)
	}
	if o.Class == "MTLFunction" && o.Made != nil {
		for _, value := range o.Made.Arguments {
			if value.Kind == KindText && value.Text != "" {
				return "function " + value.Text
			}
		}
	}
	return class + " 0x" + strconv.FormatUint(o.Address, 16)
}

func (v Value) text(meaning []string) string {
	switch v.Kind {
	case KindObject:
		if v.Object == nil && v.Bits != 0 {
			return "0x" + strconv.FormatUint(v.Bits, 16)
		}
		return v.Object.Title()
	case KindInteger:
		if int64(v.Bits) >= 0 && meaning != nil {
			return named(meaning, v.Bits)
		}
		return strconv.FormatInt(int64(v.Bits), 10)
	case KindNatural:
		if meaning != nil {
			return named(meaning, v.Bits)
		}
		if v.Object != nil {
			text := v.Object.Title()
			if v.Offset > 0 {
				text += " + " + strconv.FormatUint(v.Offset, 10)
			}
			return text
		}
		return strconv.FormatUint(v.Bits, 10)
	case KindNumber:
		return strconv.FormatFloat(v.Number, 'g', 6, 64)
	case KindBool:
		return strconv.FormatBool(v.Bits != 0)
	case KindText:
		return strconv.Quote(v.Text)
	case KindContents:
		if v.Text == "" {
			return "nil"
		}
		return "‹" + v.Text + "›"
	case KindList:
		items := make([]string, len(v.Items))
		for index, item := range v.Items {
			items[index] = item.text(nil)
		}
		if len(items) == 1 {
			return items[0]
		}
		return "(" + strings.Join(items, ", ") + ")"
	}
	return "?"
}

// Method is the call without its class.
func (c *Call) Method() string {
	if _, method, found := strings.Cut(c.Function, "_"); found {
		return method
	}
	return c.Function
}

// Text is the call as it is written in code, by the parts of its name.
func (c *Call) Text() string {
	parts := strings.Split(c.Method(), "_")
	var text strings.Builder
	text.WriteString(parts[0])
	switch {
	case c.Unread:
		text.WriteString(" (its arguments are written in a way that is not known)")
	case len(c.Arguments) > 0:
		text.WriteString("(")
		for index, value := range c.Arguments {
			if index > 0 {
				text.WriteString(", ")
				// A list that a count follows is one part of the name more than arguments.
				if len(parts) == len(c.Arguments) {
					text.WriteString(parts[index] + ": ")
				}
			}
			var meaning []string
			if index < len(parts) {
				meaning = meanings[parts[index]]
				if stages, told := stagesText(parts[index], value.Bits); told && value.Kind == KindNatural {
					text.WriteString(stages)
					continue
				}
			}
			text.WriteString(value.text(meaning))
		}
		text.WriteString(")")
	}
	if c.Bytes != "" {
		text.WriteString(" with " + c.Bytes)
	}
	if c.Result != nil && c.Result.Object != nil {
		text.WriteString(" = " + c.Result.Object.Title())
	}
	return text.String()
}

// Where answers the function of the app's own source that made a call: the first of its stack
// whose line is known.
func (t *Trace) Where(call *Call) (Place, bool) {
	for _, address := range call.Stack {
		if place := t.Places[address]; place.Line > 0 {
			return place, true
		}
	}
	return Place{}, false
}

func (p Place) text() string {
	text := p.Function
	if p.File != "" {
		text += " at " + fileOf(p.File) + ":" + strconv.Itoa(p.Line)
	}
	if text == "" {
		text = p.Module
	}
	return text
}

// fileOf is a path's last part, whichever system it was written on.
func fileOf(path string) string { return path[strings.LastIndexAny(path, `/\`)+1:] }

func plural(count int, one, many string) string {
	if count == 1 {
		return "1 " + one
	}
	return strconv.Itoa(count) + " " + many
}

func size(bytes uint64) string {
	switch {
	case bytes >= 1<<20:
		return strconv.FormatFloat(float64(bytes)/(1<<20), 'f', 1, 64) + " MB"
	case bytes >= 1<<10:
		return strconv.FormatFloat(float64(bytes)/(1<<10), 'f', 1, 64) + " KB"
	}
	return strconv.FormatUint(bytes, 10) + " bytes"
}

// Kind is what sort of pass it is.
func (e *Encoder) Kind() string {
	kind := strings.TrimSuffix(strings.TrimPrefix(e.Object.Class, "MTL"), "CommandEncoder")
	if kind == "" {
		return "pass"
	}
	return strings.ToLower(kind[:1]) + kind[1:] + " pass"
}

func (e *Encoder) title() string {
	if e.Object.Label == "" {
		return e.Kind()
	}
	return e.Kind() + " " + strconv.Quote(e.Object.Label)
}

// Text is the pass in a line.
func (e *Encoder) Text() string {
	text := e.title()
	var does []string
	for _, part := range []struct {
		count     int
		one, many string
	}{{e.Draws, "draw call", "draw calls"}, {e.Dispatches, "dispatch", "dispatches"}, {e.Copies, "copy", "copies"}} {
		if part.count > 0 {
			does = append(does, plural(part.count, part.one, part.many))
		}
	}
	if len(does) == 0 {
		does = append(does, "does nothing")
	}
	return text + ": " + strings.Join(does, ", ")
}

func (a *Attachment) text(name string) string {
	text := name + ": " + a.Texture.Title() + ", " + named(loadActions, a.Load)
	if a.Load == 2 && len(a.Clear) > 0 {
		numbers := make([]string, len(a.Clear))
		for index, number := range a.Clear {
			numbers[index] = strconv.FormatFloat(number, 'g', 4, 64)
		}
		text += " to " + strings.Join(numbers, " ")
	}
	text += ", then " + named(storeActions, a.Store)
	if a.Resolve != nil {
		text += " to " + a.Resolve.Title()
	}
	return text
}

// Counts are how much is in the capture.
func (t *Trace) Counts() (encoders, draws, dispatches, copies int) {
	for _, buffer := range t.Buffers {
		encoders += len(buffer.Encoders)
		for _, encoder := range buffer.Encoders {
			draws += encoder.Draws
			dispatches += encoder.Dispatches
			copies += encoder.Copies
		}
	}
	return encoders, draws, dispatches, copies
}

// Line is a line of what is told of a capture.
type Line struct {
	Depth int    `json:"depth,omitempty"`
	Text  string `json:"text"`
	// Call and Object are what more can be asked of.
	Call   *int   `json:"call,omitempty"`
	Object string `json:"object,omitempty"`
	// Place is where in the app's source it was called.
	Place string `json:"place,omitempty"`
	// Contents names a picture of a texture.
	Contents string `json:"contents,omitempty"`
	// Pass is the first call of the pass that a line begins.
	Pass *int `json:"pass,omitempty"`
}

// Section is a part of what is told of a call or an object.
type Section struct {
	Title string `json:"title,omitempty"`
	Lines []Line `json:"lines"`
}

func (o *Object) address() string {
	if o == nil {
		return ""
	}
	return "0x" + strconv.FormatUint(o.Address, 16)
}

func (l Line) text() string {
	text := strings.Repeat("  ", l.Depth) + l.Text
	if l.Place != "" {
		text += " — " + l.Place
	}
	return text
}

// CallLine tells a call in a line.
func (t *Trace) CallLine(call *Call) Line { return t.line(0, call) }

func (t *Trace) line(depth int, call *Call) Line {
	line := Line{Depth: depth, Text: "#" + strconv.Itoa(call.Index) + " " + call.Text(), Call: &call.Index}
	if place, known := t.Where(call); known {
		line.Place = place.text()
	}
	return line
}

func (p *Pass) lines(depth int) []Line {
	if p == nil {
		return nil
	}
	var lines []Line
	add := func(name string, attachment *Attachment) {
		if attachment != nil {
			lines = append(lines, Line{Depth: depth, Text: attachment.text(name), Object: attachment.Texture.address()})
		}
	}
	for index := range 8 {
		if attachment, set := p.Colors[index]; set {
			add("color "+strconv.Itoa(index), &attachment)
		}
	}
	add("depth", p.Depth)
	add("stencil", p.Stencil)
	return lines
}

// Head is the capture in a line.
func (t *Trace) Head() string {
	encoders, draws, dispatches, copies := t.Counts()
	return fmt.Sprintf("%s, %s: %s, %s, %s, %s", t.Device, plural(len(t.Buffers), "command buffer", "command buffers"), plural(encoders, "pass", "passes"),
		plural(draws, "draw call", "draw calls"), plural(dispatches, "dispatch", "dispatches"), plural(copies, "copy", "copies"))
}

// Lines tells the whole capture as the navigator of Xcode's Metal debugger does: the command
// buffers, their passes, and in those what has the GPU do something. With all, every call.
func (t *Trace) Lines(all bool) []Line {
	var lines []Line
	for _, buffer := range t.Buffers {
		title := "command buffer"
		if buffer.Object.Label != "" {
			title += " " + strconv.Quote(buffer.Object.Label)
		}
		if buffer.Queue != nil && buffer.Queue.Label != "" {
			title += " on " + strconv.Quote(buffer.Queue.Label)
		}
		if buffer.Presents {
			title += ", shown on the screen"
		}
		lines = append(lines, Line{Text: title})
		for _, encoder := range buffer.Encoders {
			first := encoder.first()
			lines = append(lines, Line{Depth: 1, Text: encoder.Text(), Pass: &first})
			lines = append(lines, encoder.Pass.lines(3)...)
			depth := 2
			for _, call := range encoder.Calls {
				method := call.Method()
				switch {
				case strings.HasPrefix(method, "pushDebugGroup"):
					title := "group"
					if len(call.Arguments) > 0 {
						title += " " + strconv.Quote(call.Arguments[0].Text)
					}
					lines = append(lines, Line{Depth: depth, Text: title})
					depth++
				case strings.HasPrefix(method, "popDebugGroup"):
					depth = max(depth-1, 2)
				case !all && work(call.Function) == workNone, method == "dealloc", method == "setLabel":
				default:
					lines = append(lines, t.line(depth, call))
				}
			}
		}
	}
	return lines
}

// Text is Head and Lines, up to a limit.
func (t *Trace) Text(all bool, limit int) string {
	lines := t.Lines(all)
	var text strings.Builder
	text.WriteString(t.Head())
	for _, line := range lines[:min(len(lines), limit)] {
		text.WriteString("\n" + line.text())
	}
	if len(lines) > limit {
		fmt.Fprintf(&text, "\n… %d more lines", len(lines)-limit)
	}
	return text.String()
}

func sectionsText(sections []Section) string {
	var text strings.Builder
	for index, section := range sections {
		if index > 0 {
			text.WriteString("\n")
		}
		depth := ""
		if section.Title != "" {
			text.WriteString(section.Title + "\n")
			depth = "  "
		}
		for index, line := range section.Lines {
			if index > 0 {
				text.WriteString("\n")
			}
			text.WriteString(depth + line.text())
		}
	}
	return text.String()
}

// deviceName finds the GPU's name among the contents.
func (t *Trace) deviceName() string {
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range t.index {
			if !yield(name) {
				return
			}
		}
	}) {
		// The device's description has its size and its name first.
		if where := t.index[name]; !where.inStore || where.size != 152 {
			continue
		}
		data, err := t.Contents(name)
		if err != nil || len(data) < 80 || binary.LittleEndian.Uint64(data) != descriptorVersion {
			continue
		}
		label, _, _ := strings.Cut(string(data[16:80]), "\x00")
		if strings.Contains(label, "GPU") {
			return label
		}
	}
	return "a capture"
}

// State are the calls that say how a draw call or dispatch works: of each kind, and each
// index, the last before it in its pass.
func (t *Trace) State(call *Call) []*Call {
	encoder, found := t.Encoder(call)
	if !found {
		return nil
	}
	state := make(map[string]*Call)
	for _, earlier := range encoder.Calls {
		if earlier == call {
			break
		}
		method := earlier.Method()
		if !strings.HasPrefix(method, "set") || method == "setLabel" {
			continue
		}
		key, _, _ := strings.Cut(method, "_")
		// Bytes and a buffer take the same place, as do an offset and its buffer.
		key = strings.NewReplacer("Bytes", "Buffer", "BufferOffset", "Buffer").Replace(key)
		if strings.HasSuffix(method, "atIndex") && len(earlier.Arguments) > 0 {
			key += " " + strconv.FormatUint(earlier.Arguments[len(earlier.Arguments)-1].Bits, 10)
		}
		if strings.HasSuffix(strings.SplitN(method, "_", 2)[0], "BufferOffset") {
			key += " offset"
		}
		if method == "setArgumentTable_atStages" && len(earlier.Arguments) > 1 {
			// Each stage has its own.
			for bit := range stageNames {
				if earlier.Arguments[1].Bits&(1<<bit) != 0 {
					state[key+" "+strconv.Itoa(bit)] = earlier
				}
			}
			continue
		}
		state[key] = earlier
	}
	calls := make([]*Call, 0, len(state))
	for _, set := range state {
		calls = append(calls, set)
	}
	slices.SortFunc(calls, func(a, b *Call) int { return a.Index - b.Index })
	return slices.Compact(calls)
}

// CallText is DescribeCall as text.
func (t *Trace) CallText(call *Call) string { return sectionsText(t.DescribeCall(call)) }

// DescribeCall tells everything about a call: how it is set up, what it uses, and the
// functions that led to it.
func (t *Trace) DescribeCall(call *Call) []Section {
	sections := []Section{{Lines: []Line{t.line(0, call)}}}
	if encoder, found := t.Encoder(call); found {
		title := "in " + encoder.Text()
		if encoder.Buffer.Object.Label != "" {
			title += " of command buffer " + strconv.Quote(encoder.Buffer.Object.Label)
		}
		sections = append(sections, Section{Title: title, Lines: encoder.Pass.lines(0)})
	}
	if work(call.Function) != workNone {
		setup := Section{Title: "set up by"}
		for _, set := range t.State(call) {
			line := Line{Text: "#" + strconv.Itoa(set.Index) + " " + set.Text(), Call: &set.Index}
			var used *Object
			if len(set.Arguments) > 0 {
				used = set.Arguments[0].Object
				line.Object = used.address()
			}
			setup.Lines = append(setup.Lines, line)
			switch {
			case strings.HasSuffix(set.Method(), "PipelineState"):
				for _, detail := range t.details(used) {
					setup.Lines = append(setup.Lines, Line{Depth: 2, Text: detail})
				}
			case strings.HasPrefix(set.Method(), "setArgumentTable") && used != nil:
				for _, bound := range t.Bound(used, call) {
					setup.Lines = append(setup.Lines, Line{Depth: 2, Text: bound.text(), Object: bound.Object.address()})
				}
			}
		}
		if len(setup.Lines) > 0 {
			sections = append(sections, setup)
		}
	}
	if len(call.Stack) > 0 {
		stack := Section{Title: "called by"}
		for index, address := range call.Stack {
			text := fmt.Sprintf("%d  0x%x", index, address)
			if place, known := t.Places[address]; known {
				text += "  " + fileOf(place.Module) + "  " + place.text()
			}
			stack.Lines = append(stack.Lines, Line{Text: text})
		}
		sections = append(sections, stack)
	}
	return sections
}

// details are what is known of an object, one on each line.
func (t *Trace) details(object *Object) []string {
	if object == nil {
		return nil
	}
	var lines []string
	add := func(parts ...string) { lines = append(lines, strings.Join(parts, "")) }
	var words []uint64
	if object.Made != nil {
		for _, value := range object.Made.Arguments {
			if words = t.words(value); words != nil {
				break
			}
		}
	}
	word := func(index int) uint64 {
		if index < len(words) {
			return words[index]
		}
		return 0
	}
	switch object.Class {
	case "MTLTexture":
		if len(words) > 13 {
			parts := []string{named(textureTypes, word(1)), pixelFormat(word(2)), fmt.Sprintf("%d × %d", word(3), word(4))}
			for _, part := range []struct {
				index int
				name  string
			}{{5, "deep"}, {6, "mipmap levels"}, {7, "samples"}, {8, "slices"}} {
				if value := word(part.index); value > 1 {
					parts = append(parts, fmt.Sprintf("%d %s", value, part.name))
				}
			}
			add(strings.Join(parts, ", "))
			var usage []string
			for bit, name := range textureUsages {
				if word(11)&(1<<bit) != 0 && name != "" {
					usage = append(usage, name)
				}
			}
			if len(usage) == 0 {
				usage = []string{"unknown"}
			}
			add("used for ", strings.Join(usage, ", "), "; ", named(storageModes, word(13)), " storage")
		}
	case "MTLBuffer":
		if object.Made != nil {
			for index, value := range object.Made.Arguments {
				if value.Kind == KindContents && index+1 < len(object.Made.Arguments) {
					add(size(object.Made.Arguments[index+1].Bits))
				}
			}
		}
	case "MTLRenderPipelineState":
		for _, stage := range []string{"object", "mesh", "vertex", "fragment"} {
			if _, name := t.function(object, stage); name != "" {
				add(stage, ": function ", name)
			}
		}
	case "MTLComputePipelineState":
		if _, name := t.function(object, "kernel"); name != "" {
			add("kernel: function ", name)
		}
	case "MTL4ArgumentTable":
		data, _ := t.descriptor(object)
		if _, length := textAt(data, 2); length > 0 && len(words) == length+6 {
			add("holds up to ", plural(int(word(2+length)), "buffer", "buffers"), ", ", plural(int(word(4+length)), "texture", "textures"), " and ", plural(int(word(3+length)), "sampler", "samplers"))
		}
	case "MTLDepthStencilState":
		if len(words) > 1 {
			// The label is behind the numbers, so only the comparison is told.
			add("passes when ", named(comparisons, word(1)))
		}
	}
	for _, argument := range object.arguments {
		add("takes ", argument.Stage, " ", argument.Kind, " ", strconv.FormatUint(argument.Index, 10), ": ", argument.Name)
	}
	lines = append(lines, t.statistics(object)...)
	if object.Size > 0 && (object.Class == "MTLTexture" || object.Class == "MTLHeap") {
		add("takes ", size(object.Size), " of memory")
	}
	return lines
}

// statistics are what the compiler tells of a pipeline's functions, without what is none.
func (t *Trace) statistics(object *Object) []string {
	if object.statistics == "" {
		return nil
	}
	data, err := t.Contents(object.statistics)
	if err != nil {
		return nil
	}
	archive, err := dtx.UnmarshalArchive(data)
	if err != nil {
		return nil
	}
	stages, _ := archive.(map[string]any)
	var lines []string
	for _, stage := range slices.Sorted(keysOf(stages)) {
		numbers, _ := stages[stage].(map[string]any)
		var parts []string
		for _, name := range slices.Sorted(keysOf(numbers)) {
			var number float64
			switch value := numbers[name].(type) {
			case uint64:
				number = float64(value)
			case int64:
				number = float64(value)
			case float64:
				number = value
			}
			if number != 0 {
				parts = append(parts, name+" "+strconv.FormatFloat(number, 'g', 5, 64))
			}
		}
		if len(parts) > 0 {
			lines = append(lines, "compiled "+stage+": "+strings.Join(parts, ", "))
		}
	}
	return lines
}

func keysOf(values map[string]any) func(func(string) bool) {
	return func(yield func(string) bool) {
		for key := range values {
			if !yield(key) {
				return
			}
		}
	}
}

// Resources lists the objects the capture tells of, the largest first within a class.
func (t *Trace) Resources(name string) []Line {
	var objects []*Object
	for _, object := range t.Objects {
		switch object.Class {
		case "", "MTLDevice", "MTLCommandBuffer", "CAMetalDrawable", "CAMetalLayer":
			continue
		}
		if strings.HasSuffix(object.Class, "CommandEncoder") || name != "" && !strings.Contains(strings.ToLower(object.Title()), strings.ToLower(name)) {
			continue
		}
		objects = append(objects, object)
	}
	slices.SortStableFunc(objects, func(a, b *Object) int {
		return cmp.Or(strings.Compare(a.Class, b.Class), cmp.Compare(b.Size, a.Size))
	})
	lines := make([]Line, len(objects))
	for index, object := range objects {
		text := object.Title()
		if details := t.details(object); len(details) > 0 {
			text += ": " + details[0]
		}
		if object.Size > 0 && object.Class != "MTLBuffer" {
			text += ", " + size(object.Size)
		}
		lines[index] = Line{Text: text, Object: object.address()}
	}
	return lines
}

// ResourcesText is Resources as text.
func (t *Trace) ResourcesText(name string, limit int) string {
	lines := t.Resources(name)
	var text strings.Builder
	text.WriteString(plural(len(lines), "object", "objects"))
	for _, line := range lines[:min(len(lines), limit)] {
		text.WriteString("\n" + line.Object + "  " + line.Text)
	}
	if len(lines) > limit {
		fmt.Fprintf(&text, "\n… %d more", len(lines)-limit)
	}
	return text.String()
}

// sourceMost is how much of a shader's source is told, and usesMost how many of the calls that
// use an object.
const (
	sourceMost = 6000
	usesMost   = 20
	bytesTold  = 64
)

// ObjectText is DescribeObject as text.
func (t *Trace) ObjectText(object *Object) string { return sectionsText(t.DescribeObject(object)) }

// DescribeObject tells everything about an object.
func (t *Trace) DescribeObject(object *Object) []Section {
	about := Section{Lines: []Line{{Text: object.address() + "  " + object.Title()}}}
	for _, detail := range t.details(object) {
		about.Lines = append(about.Lines, Line{Depth: 1, Text: detail})
	}
	sections := []Section{about}
	if len(object.Contents) > 0 {
		section := Section{Title: "contents"}
		for _, contents := range object.Contents {
			if contents.Width > 0 {
				section.Lines = append(section.Lines, Line{
					Text:     fmt.Sprintf("%s: level %d, slice %d, %d × %d, %d bytes a row", contents.Name, contents.Level, contents.Slice, contents.Width, contents.Height, contents.BytesPerRow),
					Contents: contents.Name,
				})
				continue
			}
			data, err := t.Contents(contents.Name)
			if err != nil {
				section.Lines = append(section.Lines, Line{Text: contents.Name + ": " + err.Error()})
				continue
			}
			section.Lines = append(section.Lines, Line{Text: contents.Name + ": " + bytesText(data[:min(uint64(len(data)), contents.ByteCount)], bytesTold)})
		}
		sections = append(sections, section)
	}
	library := object
	if object.Class == "MTLFunction" && object.Made != nil {
		library = object.Made.Receiver
	}
	if source, found := t.Source(library); found && (object.Class == "MTLFunction" || object.Class == "MTLLibrary") {
		if len(source) > sourceMost {
			source = strings.ToValidUTF8(source[:sourceMost], "") + "\n…"
		}
		section := Section{Title: "source"}
		for line := range strings.Lines(source) {
			section.Lines = append(section.Lines, Line{Text: strings.TrimRight(line, "\r\n")})
		}
		sections = append(sections, section)
	}
	if uses := t.Uses(object); len(uses) > 0 {
		section := Section{Title: "used by"}
		for _, call := range uses[:min(len(uses), usesMost)] {
			section.Lines = append(section.Lines, t.line(0, call))
		}
		if len(uses) > usesMost {
			section.Lines = append(section.Lines, Line{Text: fmt.Sprintf("… %d more", len(uses)-usesMost)})
		}
		sections = append(sections, section)
	}
	return sections
}

// Uses are the calls of the capture that an object is given to.
func (t *Trace) Uses(object *Object) []*Call {
	var uses []*Call
	var has func(values []Value) bool
	has = func(values []Value) bool {
		return slices.ContainsFunc(values, func(value Value) bool { return value.Object == object || has(value.Items) })
	}
	for _, call := range t.Calls {
		if has(call.Arguments) {
			uses = append(uses, call)
		}
	}
	return uses
}

// Source answers the source a library was made from, if it was made from source.
func (t *Trace) Source(library *Object) (string, bool) {
	if library == nil || library.Made == nil {
		return "", false
	}
	if library.Made.Function == "MTL4Compiler_newLibraryWithDescriptor_error" && len(library.Made.Arguments) > 0 {
		// The descriptor has the name that the source is stored by.
		descriptor, err := t.Contents(library.Made.Arguments[0].Text)
		if err != nil || len(descriptor) < 32 {
			return "", false
		}
		name, _, _ := strings.Cut(string(descriptor[24:]), "\x00")
		source, err := t.Contents(name)
		return strings.TrimRight(string(source), "\x00"), err == nil && len(source) > 0
	}
	if !strings.Contains(library.Made.Function, "newLibraryWithSource") {
		return "", false
	}
	for _, value := range library.Made.Arguments {
		if value.Kind == KindContents {
			data, err := t.Contents(value.Text)
			return strings.TrimRight(string(data), "\x00"), err == nil
		}
	}
	return "", false
}

// Title is the capture's name.
func (t *Trace) Title() string { return strings.TrimSuffix(filepath.Base(t.Folder), ".gputrace") }

// bytesMost is how many bytes given by value are told with a call.
const bytesMost = 32

// bytesText tells bytes, and the numbers they may be.
func bytesText(data []byte, most int) string {
	cut := ""
	if len(data) > most {
		data, cut = data[:most], " …"
	}
	var hex, numbers []string
	for at := 0; at < len(data); at += 4 {
		hex = append(hex, fmt.Sprintf("%x", data[at:min(at+4, len(data))]))
		if at+4 <= len(data) {
			numbers = append(numbers, strconv.FormatFloat(float64(math.Float32frombits(binary.LittleEndian.Uint32(data[at:]))), 'g', 4, 32))
		}
	}
	text := strings.Join(hex, " ") + cut
	if len(numbers) > 0 {
		text += " (as floats " + strings.Join(numbers, " ") + ")"
	}
	return text
}
