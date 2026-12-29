package gputrace

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"math"
	"slices"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// Drawing is what a draw call says of its vertices.
type Drawing struct {
	Call *Call
	// form is Metal's number for points, lines, line strips, triangles and triangle strips.
	form                        uint64
	first, count                uint64
	instances, instance         uint64
	base                        int64
	indices, indirect           *Object
	indicesOffset, indirectFrom uint64
	wide                        bool
	// kind is how the vertices are made. Of patches partition is the way they are divided, most,
	// scaled and scale are how finely they may be and by what the factors are multiplied, and
	// counterclockwise is how the triangles go that they are divided into.
	kind                     int
	partition, most          uint64
	scale                    float32
	scaled, counterclockwise bool
	// threads are how many a group of a mesh function has in each direction.
	threads [3]int
}

var formNames = []string{"points", "lines", "line strip", "triangles", "triangle strip"}

const (
	formPoints = iota
	formLines
	formLineStrip
	formTriangles
	formTriangleStrip
)

// Drawing answers how a draw call takes its vertices.
func (t *Trace) Drawing(call *Call) (*Drawing, error) {
	if work(call.Function) != workDraw {
		return nil, E.New("call #", call.Index, " draws nothing: choose a draw call")
	}
	switch method := call.Method(); {
	case strings.HasPrefix(method, "drawMesh"):
		d := &Drawing{Call: call, form: formTriangles, kind: drawsMeshes}
		if last := len(call.Arguments) - 1; last >= 0 && strings.HasSuffix(method, "threadsPerMeshThreadgroup") {
			for part, item := range call.Arguments[last].Items[:min(3, len(call.Arguments[last].Items))] {
				d.threads[part] = int(item.Bits)
			}
		}
		return d, nil
	case strings.HasPrefix(method, "drawPatches"), strings.HasPrefix(method, "drawIndexedPatches"):
		d := &Drawing{Call: call, form: formTriangles, kind: drawsPatches}
		t.tessellation(d)
		return d, nil
	case !strings.HasPrefix(method, "drawPrimitives") && !strings.HasPrefix(method, "drawIndexedPrimitives"):
		return nil, E.New("call #", call.Index, " runs commands that a buffer has: what they draw is not told")
	}
	parts := strings.Split(call.Method(), "_")
	if call.Unread || len(parts) != len(call.Arguments) || call.Arguments[0].Bits >= uint64(len(formNames)) {
		return nil, E.New("the capture does not tell how call #", call.Index, " draws")
	}
	d := &Drawing{Call: call, form: call.Arguments[0].Bits, instances: 1}
	for index, name := range parts[1:] {
		value := call.Arguments[index+1]
		switch name {
		case "vertexStart":
			d.first = value.Bits
		case "vertexCount", "indexCount":
			d.count = value.Bits
		case "instanceCount":
			d.instances = value.Bits
		case "baseInstance":
			d.instance = value.Bits
		case "baseVertex":
			d.base = int64(value.Bits)
		case "indexType":
			d.wide = value.Bits == 1
		case "indexBuffer":
			// Metal 4 has the address instead of the buffer and an offset.
			d.indices, d.indicesOffset = value.Object, value.Offset
		case "indexBufferOffset":
			d.indicesOffset = value.Bits
		case "indirectBuffer":
			d.indirect, d.indirectFrom = value.Object, value.Offset
			if d.indirect == nil {
				return nil, E.New("the capture does not have the buffer that says how much call #", call.Index, " draws")
			}
		case "indirectBufferOffset":
			d.indirectFrom = value.Bits
		}
	}
	if strings.HasPrefix(parts[0], "drawIndexed") && d.indices == nil {
		return nil, E.New("the capture does not have the index buffer of call #", call.Index)
	}
	return d, nil
}

// Form is what is drawn: points, lines or triangles, a strip or not.
func (d *Drawing) Form() string { return formNames[d.form] }

// IndirectRequest is one for the numbers the call has the GPU read, if it does, for the replaying
// engine.
func (d *Drawing) IndirectRequest() (request [10]uint64, wanted bool, err error) {
	if d.indirect == nil {
		return request, false, nil
	}
	if d.indirect.number == 0 {
		return request, false, E.New("the capture does not have the buffer that says how much call #", d.Call.Index, " draws")
	}
	return [10]uint64{2, d.indirect.number, uint64(d.Call.Index), d.indirectFrom, 20}, true, nil
}

// Indirect takes those numbers.
func (d *Drawing) Indirect(data []byte) error {
	if len(data) < 16 || d.indices != nil && len(data) < 20 {
		return E.New("the numbers of call #", d.Call.Index, " are cut short")
	}
	number := func(index int) uint64 { return uint64(binary.LittleEndian.Uint32(data[4*index:])) }
	d.count, d.instances = number(0), number(1)
	if d.indices == nil {
		d.first, d.instance = number(2), number(3)
		return nil
	}
	size := uint64(2)
	if d.wide {
		size = 4
	}
	d.indicesOffset += number(2) * size
	d.base, d.instance = int64(int32(number(3))), number(4)
	return nil
}

// geometryMost is how many vertices of a call are looked at, as many as the engine answers of a
// few outputs.
const geometryMost = 1 << 19

// IndicesRequest is one for the call's indices, if it has any.
func (d *Drawing) IndicesRequest() (request [10]uint64, wanted bool, err error) {
	if d.indices == nil || d.count == 0 {
		return request, false, nil
	}
	if d.indices.number == 0 {
		return request, false, E.New("the capture does not have the index buffer of call #", d.Call.Index)
	}
	size := uint64(2)
	if d.wide {
		size = 4
	}
	return [10]uint64{2, d.indices.number, uint64(d.Call.Index), d.indicesOffset, min(d.count, geometryMost) * size}, true, nil
}

// VertexField is an output of the vertex function.
type VertexField struct {
	Name string `json:"name"`
	// Role is what it is to the GPU, such as position, or empty.
	Role   string `json:"role,omitempty"`
	kind   uint32
	offset int
}

// Vertex is one that the vertex function made.
type Vertex struct {
	// Number is what the function is told as vertex_id, and Instance as instance_id.
	Number   uint32
	Instance uint32
	// Of is the patch or the mesh it is of, which Group and Object are the numbers of. Number then
	// counts within that, and Within is where in the patch it is.
	Of            string
	Group, Object [3]uint32
	Within        [3]float32
	// Place is the position as the function gives it, before it is divided by its last part.
	Place  [4]float64
	record []byte
}

// What becomes of a primitive.
const (
	FateDrawn   = ""
	FateNaN     = "with a place that is no number"
	FateBehind  = "behind the camera"
	FateOutside = "outside of the view"
	FateFlat    = "without an area"
	FateCulled  = "turned away"
	FateUnknown = "not told"
)

// Primitive is a point, a line or a triangle, by its vertices' places among all.
type Primitive struct {
	Vertices []int  `json:"vertices"`
	Fate     string `json:"fate,omitempty"`
	// Values are what a mesh function gives for it, in the order of the geometry's Each.
	Values []string `json:"values,omitempty"`
}

// Geometry is what a draw call's vertex function makes of its vertices.
type Geometry struct {
	Drawing *Drawing
	Fields  []VertexField
	// Each are the outputs that a mesh function has for each primitive.
	Each       []VertexField
	Vertices   []Vertex
	Primitives []Primitive
	// Size is how many vertices a primitive has.
	Size int
	// Cut tells that the call has more than was looked at.
	Cut bool
	// Pixels are how many pixels the call reaches, before the depth is looked at, and Left to
	// Bottom where they are. Without Looked that is not known.
	Pixels                   int
	Left, Top, Right, Bottom int
	Looked                   bool

	view         [4]float64
	hasView      bool
	cull, facing uint64
	clamped      bool
	// vertices are their places by instance and number.
	vertices map[uint64]int
	// loose counts the patches that are not put together.
	loose int
}

// The parts of the engine's answer: a head that names the outputs, and then the vertices.
const (
	geometryHead   = 28
	geometryBefore = 8
)

// ReadGeometry reads what the engine answers of a call's vertices, and puts them in the order the
// call has them in: the GPU works on many at a time, and they come as they are done. Indices are
// the bytes of the call's index buffer.
func (t *Trace) ReadGeometry(d *Drawing, data, indices []byte) (*Geometry, error) {
	if d.kind == drawsMeshes {
		return t.readMeshes(d, data)
	}
	broken := E.New("the vertices of call #", d.Call.Index, " are answered in a way that is not known")
	if len(data) < geometryHead || binary.LittleEndian.Uint32(data[4:]) != descriptorVersion {
		return nil, broken
	}
	from, stride, count := int(binary.LittleEndian.Uint32(data)), int(binary.LittleEndian.Uint32(data[12:])), int(binary.LittleEndian.Uint32(data[20:]))
	if from < geometryHead || from+geometryBefore > len(data) || stride < 12 || stride > 1<<16 || count > 256 {
		return nil, broken
	}
	g := &Geometry{Drawing: d, vertices: make(map[uint64]int)}
	r := &geometryReader{data: data[geometryHead:from]}
	place, number, instance, layer := -1, -1, -1, -1
	var within *VertexField
	for range count {
		role, kind := strings.TrimPrefix(r.text(), "air."), r.number()
		r.number()
		field := VertexField{Name: r.text(), Role: role, kind: kind, offset: int(r.number())}
		r.number()
		if r.failed || field.offset >= stride {
			return nil, broken
		}
		switch role {
		case "vertex_id", "patch_id":
			number = field.offset
			continue
		case "position_in_patch":
			within = &field
		case "instance_id":
			instance = field.offset
			continue
		case "amplification_id":
			layer = field.offset
			continue
		case "position":
			place = field.offset
		case "vertex_output":
			field.Role = ""
		}
		g.Fields = append(g.Fields, field)
	}
	if (within != nil) != (d.kind == drawsPatches) || number < 0 || instance < 0 || number+4 > stride || instance+4 > stride || layer+4 > stride || place+16 > stride {
		return nil, broken
	}
	told := uint64(binary.LittleEndian.Uint32(data[from:]))
	records := data[from+geometryBefore:]
	var corners []Vertex
	if most := uint64(len(records) / stride); told > most {
		told, g.Cut = most, true
	}
	for index := range told {
		record := records[index*uint64(stride):][:stride]
		if layer >= 0 && binary.LittleEndian.Uint32(record[layer:]) != 0 {
			continue
		}
		vertex := Vertex{Number: binary.LittleEndian.Uint32(record[number:]), Instance: binary.LittleEndian.Uint32(record[instance:]), record: record}
		for part := range vertex.Place {
			if place >= 0 {
				vertex.Place[part] = float64(math.Float32frombits(binary.LittleEndian.Uint32(record[place+4*part:])))
			}
		}
		if within != nil {
			corners = append(corners, vertex)
			continue
		}
		key := uint64(vertex.Instance)<<32 | uint64(vertex.Number)
		if _, known := g.vertices[key]; !known {
			g.vertices[key] = len(g.Vertices)
			g.Vertices = append(g.Vertices, vertex)
		}
	}
	g.look(t)
	if within != nil {
		g.patches(corners, *within)
	} else if err := g.arrange(indices); err != nil {
		return nil, err
	}
	for index := range g.Primitives {
		if g.Primitives[index].Fate == FateDrawn && place >= 0 {
			g.Primitives[index].Fate = g.fate(g.Primitives[index].Vertices)
		}
	}
	return g, nil
}

type geometryReader struct {
	data   []byte
	failed bool
}

// text reads one that ends with a 0 and is filled up to 8 bytes.
func (r *geometryReader) text() string {
	end := bytes.IndexByte(r.data, 0)
	if end < 0 || (end/8+1)*8 > len(r.data) {
		r.failed = true
		return ""
	}
	text := string(r.data[:end])
	r.data = r.data[(end/8+1)*8:]
	return text
}

func (r *geometryReader) number() uint32 {
	if len(r.data) < 4 {
		r.failed = true
		return 0
	}
	value := binary.LittleEndian.Uint32(r.data)
	r.data = r.data[4:]
	return value
}

// arrange makes the primitives as the GPU does of the call's vertices or indices.
func (g *Geometry) arrange(indices []byte) error {
	d := g.Drawing
	total := d.count
	if total > geometryMost {
		total, g.Cut = geometryMost, true
	}
	size, restart := uint64(2), uint64(math.MaxUint16)
	if d.wide {
		size, restart = 4, math.MaxUint32
	}
	if d.indices != nil && uint64(len(indices)) < total*size {
		return E.New("the indices of call #", d.Call.Index, " are cut short")
	}
	at := func(index uint64) (number uint64, again bool) {
		switch {
		case d.indices == nil:
			return d.first + index, false
		case d.wide:
			number = uint64(binary.LittleEndian.Uint32(indices[4*index:]))
		default:
			number = uint64(binary.LittleEndian.Uint16(indices[2*index:]))
		}
		return uint64(uint32(int64(number) + d.base)), number == restart
	}
	g.Size = map[uint64]int{formPoints: 1, formLines: 2, formLineStrip: 2, formTriangles: 3, formTriangleStrip: 3}[d.form]
	// The order the vertices are come to is the one they are told in.
	order := make([]Vertex, 0, len(g.Vertices))
	places := make(map[uint64]int, len(g.Vertices))
	find := func(instance, number uint64) int {
		key := (d.instance+instance)<<32 | number
		if place, known := places[key]; known {
			return place
		}
		old, known := g.vertices[key]
		if !known {
			return -1
		}
		places[key] = len(order)
		order = append(order, g.Vertices[old])
		return len(order) - 1
	}
	for instance := range d.instances {
		var run []int
		for index := range total {
			if len(g.Primitives) >= geometryMost {
				g.Cut = true
				break
			}
			number, again := at(index)
			if again {
				run = run[:0]
				continue
			}
			run = append(run, find(instance, number))
			if len(run) < g.Size {
				continue
			}
			last := slices.Clone(run[len(run)-g.Size:])
			switch d.form {
			case formTriangleStrip:
				// Every other one is turned around, so that all look the same way.
				if len(run)%2 == 0 {
					last[1], last[2] = last[2], last[1]
				}
			case formPoints, formLines, formTriangles:
				run = run[:0]
			}
			primitive := Primitive{Vertices: last}
			if slices.Contains(last, -1) {
				primitive.Fate = FateUnknown
			}
			g.Primitives = append(g.Primitives, primitive)
		}
	}
	g.Vertices, g.vertices = order, places
	return nil
}

// look takes from the calls before what decides over the primitives.
func (g *Geometry) look(t *Trace) {
	for _, set := range t.State(g.Drawing.Call) {
		if len(set.Arguments) == 0 {
			continue
		}
		value := set.Arguments[0]
		switch set.Method() {
		case "setCullMode":
			g.cull = value.Bits
		case "setFrontFacingWinding":
			g.facing = value.Bits
		case "setDepthClipMode":
			g.clamped = value.Bits == 1
		case "setViewport":
			if len(value.Items) >= 4 {
				g.hasView = true
				for index := range g.view {
					g.view[index] = value.Items[index].Number
				}
			}
		}
	}
	if g.hasView {
		return
	}
	for _, target := range t.Targets(g.Drawing.Call) {
		if width, height := t.Size(target); width > 0 {
			g.view, g.hasView = [4]float64{0, 0, float64(width), float64(height)}, true
			return
		}
	}
}

// fate tells whether a primitive gets to pixels, and if not why, by the rules of Metal.
func (g *Geometry) fate(vertices []int) string {
	places := make([][4]float64, len(vertices))
	for index, vertex := range vertices {
		places[index] = g.Vertices[vertex].Place
		for _, part := range places[index] {
			if math.IsNaN(part) || math.IsInf(part, 0) {
				return FateNaN
			}
		}
	}
	all := func(is func(p [4]float64) bool) bool {
		return !slices.ContainsFunc(places, func(p [4]float64) bool { return !is(p) })
	}
	if all(func(p [4]float64) bool { return p[3] <= 0 }) {
		return FateBehind
	}
	if all(func(p [4]float64) bool { return p[0] < -p[3] }) || all(func(p [4]float64) bool { return p[0] > p[3] }) ||
		all(func(p [4]float64) bool { return p[1] < -p[3] }) || all(func(p [4]float64) bool { return p[1] > p[3] }) ||
		!g.clamped && (all(func(p [4]float64) bool { return p[2] < 0 }) || all(func(p [4]float64) bool { return p[2] > p[3] })) {
		return FateOutside
	}
	if len(places) < 3 {
		return FateDrawn
	}
	// Twice the area on the screen, times the three last parts: its sign holds for a triangle
	// that goes on behind the camera too. Above 0 the vertices go counterclockwise.
	a, b, c := places[0], places[1], places[2]
	area := a[0]*(b[1]*c[3]-c[1]*b[3]) - b[0]*(a[1]*c[3]-c[1]*a[3]) + c[0]*(a[1]*b[3]-b[1]*a[3])
	if area == 0 {
		return FateFlat
	}
	front := (area > 0) == (g.facing == 1)
	if g.cull == 1 && front || g.cull == 2 && !front {
		return FateCulled
	}
	return FateDrawn
}

// Pixel is where a vertex is on the target, if it is before the camera.
func (g *Geometry) Pixel(vertex *Vertex) (x, y float64, before bool) {
	w := vertex.Place[3]
	if !g.hasView || !(w > 0) {
		return 0, 0, false
	}
	return g.view[0] + (vertex.Place[0]/w+1)/2*g.view[2], g.view[1] + (1-vertex.Place[1]/w)/2*g.view[3], true
}

// Reach takes the engine's picture of the pixels that the call reaches.
func (g *Geometry) Reach(mask *Mask) {
	g.Looked, g.Left, g.Top, g.Right, g.Bottom = true, mask.Width, mask.Height, -1, -1
	for y := range mask.Height {
		for x := range mask.Width {
			if mask.At(x, y) {
				g.Pixels++
				g.Left, g.Right, g.Top, g.Bottom = min(g.Left, x), max(g.Right, x), min(g.Top, y), max(g.Bottom, y)
			}
		}
	}
}

// Mask is a picture of the pixels a call reaches, or of the lines around what it draws.
type Mask struct {
	Width, Height int
	row           int
	data          []byte
}

// At tells of a pixel whether it is one of them.
func (m *Mask) At(x, y int) bool {
	return x >= 0 && y >= 0 && x < m.Width && y < m.Height && m.data[y*m.row+x] != 0
}

// Mask is the answer to a request for one.
func (a *Answer) Mask() (*Mask, error) {
	if a.width == 0 || a.height == 0 || a.row < a.width || uint64(len(a.Data)) < a.row*(a.height-1)+a.width {
		return nil, E.New("the engine answers no picture of what the call reaches")
	}
	return &Mask{Width: int(a.width), Height: int(a.height), row: int(a.row), data: a.Data}, nil
}

// The types of outputs, by Metal's numbers: each has four after it with one to four parts.
const typeOfFloat2 = 4

var outputTypes = []struct {
	first uint32
	size  int
	text  func(data []byte) string
}{
	{3, 4, func(data []byte) string {
		return shortNumber(float64(math.Float32frombits(binary.LittleEndian.Uint32(data))))
	}},
	{16, 2, func(data []byte) string { return shortNumber(float16At(data)) }},
	{29, 4, func(data []byte) string { return strconv.Itoa(int(int32(binary.LittleEndian.Uint32(data)))) }},
	{33, 4, func(data []byte) string { return strconv.FormatUint(uint64(binary.LittleEndian.Uint32(data)), 10) }},
	{37, 2, func(data []byte) string { return strconv.Itoa(int(int16(binary.LittleEndian.Uint16(data)))) }},
	{41, 2, func(data []byte) string { return strconv.Itoa(int(binary.LittleEndian.Uint16(data))) }},
	{45, 1, func(data []byte) string { return strconv.Itoa(int(int8(data[0]))) }},
	{49, 1, func(data []byte) string { return strconv.Itoa(int(data[0])) }},
	{53, 1, func(data []byte) string { return strconv.FormatBool(data[0] != 0) }},
}

func shortNumber(value float64) string { return strconv.FormatFloat(value, 'g', 6, 32) }

// Values tells a vertex's outputs, in the order of the geometry's fields.
func (g *Geometry) Values(vertex *Vertex) []string { return valuesOf(g.Fields, vertex.record) }

func valuesOf(fields []VertexField, record []byte) []string {
	values := make([]string, len(fields))
	for index, field := range fields {
		for _, kind := range outputTypes {
			if field.kind < kind.first || field.kind > kind.first+3 {
				continue
			}
			var parts []string
			for part := range int(field.kind-kind.first) + 1 {
				if at := field.offset + part*kind.size; at+kind.size <= len(record) {
					parts = append(parts, kind.text(record[at:]))
				}
			}
			values[index] = strings.Join(parts, " ")
		}
		if values[index] == "" {
			end := min(field.offset+16, len(record))
			values[index] = "0x" + hex.EncodeToString(record[min(field.offset, end):end])
		}
	}
	return values
}

// Fates counts what becomes of the primitives, those that are drawn first and then most first.
func (g *Geometry) Fates() (fates []string, counts map[string]int) {
	counts = make(map[string]int)
	for _, primitive := range g.Primitives {
		if counts[primitive.Fate]++; counts[primitive.Fate] == 1 {
			fates = append(fates, primitive.Fate)
		}
	}
	slices.SortStableFunc(fates, func(a, b string) int {
		if (a == FateDrawn) != (b == FateDrawn) {
			if a == FateDrawn {
				return -1
			}
			return 1
		}
		return counts[b] - counts[a]
	})
	return fates, counts
}

// noun is what a primitive is called.
func (g *Geometry) noun(count int) string {
	name := []string{"", "point", "line", "triangle"}[g.Size]
	if count != 1 {
		name += "s"
	}
	return strconv.Itoa(count) + " " + name
}

// Head tells how much there is, and what becomes of it.
func (g *Geometry) Head() string {
	text := g.noun(len(g.Primitives)) + " of " + strconv.Itoa(len(g.Vertices)) + " vertices"
	if groups := g.groups(); groups != "" {
		text += " in " + groups
	}
	fates, counts := g.Fates()
	var parts []string
	if counts[FateDrawn] == 0 {
		parts = append(parts, "none gets to the pixels")
	}
	for _, fate := range fates {
		if fate == FateDrawn {
			if fate = strconv.Itoa(counts[FateDrawn]) + " drawn"; counts[FateDrawn] == len(g.Primitives) {
				fate = "all drawn"
			}
			parts = append(parts, fate)
			continue
		}
		parts = append(parts, strconv.Itoa(counts[fate])+" "+fate)
	}
	text += ": " + strings.Join(parts, ", ")
	if counts[FateCulled] > 0 {
		text += " (" + meanings["setCullMode"][g.cull] + " faces are culled, and " + meanings["setFrontFacingWinding"][g.facing] + " is the front)"
	}
	if g.loose > 0 {
		text += "; how the vertices of " + plural(g.loose, "patch", "patches") + " go together is not known"
	}
	if g.Cut {
		text += "; there are more, which are not told"
	}
	switch {
	case g.Looked && g.Pixels == 0:
		text += ". No pixel is reached"
	case g.Looked:
		text += fmt.Sprintf(". %d pixels are reached, from %d, %d to %d, %d, before the depth is looked at", g.Pixels, g.Left, g.Top, g.Right, g.Bottom)
	}
	return text + "."
}

// groups tells how many patches or meshes the vertices are of.
func (g *Geometry) groups() string {
	count, last, instance := 0, "", uint32(0)
	for _, vertex := range g.Vertices {
		if vertex.Of != last || vertex.Instance != instance {
			count++
			last, instance = vertex.Of, vertex.Instance
		}
	}
	switch g.Drawing.kind {
	case drawsPatches:
		return plural(count, "patch", "patches")
	case drawsMeshes:
		return plural(count, "mesh", "meshes")
	}
	return ""
}

// Patches tells whether the call draws patches, whose vertices are known by where they are.
func (d *Drawing) Patches() bool { return d.kind == drawsPatches }

// Run answers the stage and the run of its function that makes a vertex, and for a mesh whose
// object that is of. Which thread sets a vertex of a mesh is the function's own affair: often it
// is the one with its number.
func (g *Geometry) Run(vertex *Vertex) (stage string, at, of [3]int) {
	switch g.Drawing.kind {
	case drawsPatches:
		return "vertex", [3]int{int(vertex.Number), int(vertex.Instance), int(vertex.Group[0])}, of
	case drawsMeshes:
		threads := g.Drawing.threads
		for part := range at {
			at[part], of[part] = int(vertex.Group[part])*max(threads[part], 1), int(vertex.Object[part])
		}
		if int(vertex.Number) < threads[0] {
			at[0] += int(vertex.Number)
		}
		return "mesh", at, of
	}
	return "vertex", [3]int{int(vertex.Number), int(vertex.Instance)}, of
}

// Within answers where in its patch a vertex is.
func (g *Geometry) Within(at [3]int) (within [3]float32, found bool) {
	for _, vertex := range g.Vertices {
		if int(vertex.Number) == at[0] && int(vertex.Instance) == at[1] && int(vertex.Group[0]) == at[2] {
			return vertex.Within, true
		}
	}
	return within, false
}

// Text tells all that and so many of the primitives with their vertices.
func (g *Geometry) Text(primitives int) string {
	var text strings.Builder
	text.WriteString(g.Head())
	shown := g.Primitives[:min(primitives, len(g.Primitives))]
	for index, primitive := range shown {
		text.WriteString("\n" + []string{"", "point", "line", "triangle"}[g.Size] + " " + strconv.Itoa(index))
		if primitive.Fate != FateDrawn {
			text.WriteString(", " + primitive.Fate)
		}
		for index, value := range primitive.Values {
			text.WriteString("  " + g.Each[index].Name + " = " + value)
		}
		for _, place := range primitive.Vertices {
			if place < 0 {
				text.WriteString("\n  a vertex that is not told")
				continue
			}
			vertex := &g.Vertices[place]
			text.WriteString("\n  vertex " + strconv.FormatUint(uint64(vertex.Number), 10))
			if vertex.Of != "" {
				text.WriteString(" of " + vertex.Of)
			}
			if g.Drawing.instances > 1 || vertex.Instance > 0 {
				text.WriteString(" of instance " + strconv.FormatUint(uint64(vertex.Instance), 10))
			}
			if x, y, before := g.Pixel(vertex); before {
				fmt.Fprintf(&text, " at pixel %.5g, %.5g", x, y)
			}
			for index, value := range g.Values(vertex) {
				name := g.Fields[index].Name
				if name == "" {
					name = g.Fields[index].Role
				}
				text.WriteString("  " + name + " = " + value)
			}
		}
	}
	if left := len(g.Primitives) - len(shown); left > 0 && primitives > 0 {
		text.WriteString("\n… " + strconv.Itoa(left) + " more")
	}
	return text.String()
}

// LinesOver draws lines over the first of the textures that can be shown, which is darkened for
// that, or over nothing.
func LinesOver(replayed []Replayed, lines *Mask) ([]byte, error) {
	width, height := lines.Width, lines.Height
	var under image.Image
	for index := range replayed {
		if one := &replayed[index]; one.Width > 0 {
			if picture, err := one.picture(); err == nil {
				under, width, height = picture, int(one.Width), int(one.Height)
				break
			}
		}
	}
	over := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			// The texture may be smaller than the lines are.
			is := false
			for row := y * lines.Height / height; !is && row < max((y+1)*lines.Height/height, y*lines.Height/height+1); row++ {
				for column := x * lines.Width / width; !is && column < max((x+1)*lines.Width/width, x*lines.Width/width+1); column++ {
					is = lines.At(column, row)
				}
			}
			switch {
			case is:
				over.SetNRGBA(x, y, color.NRGBA{255, 149, 0, 255})
			case under == nil:
				over.SetNRGBA(x, y, color.NRGBA{24, 24, 24, 255})
			default:
				pixel := color.NRGBAModel.Convert(under.At(under.Bounds().Min.X+x, under.Bounds().Min.Y+y)).(color.NRGBA)
				dark := func(part uint8) uint8 { return uint8(int(part) * int(pixel.A) / 255 * 3 / 5) }
				over.SetNRGBA(x, y, color.NRGBA{dark(pixel.R), dark(pixel.G), dark(pixel.B), 255})
			}
		}
	}
	return encoded(over)
}
