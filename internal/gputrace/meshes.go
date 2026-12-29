package gputrace

import (
	"cmp"
	"encoding/binary"
	"math"
	"slices"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// The kinds of draw calls that make their vertices in other ways.
const (
	drawsVertices = iota
	drawsPatches
	drawsMeshes
)

// tessellation takes from a call's pipeline how its patches are divided.
func (t *Trace) tessellation(d *Drawing) {
	d.most = 16
	for _, set := range t.State(d.Call) {
		if len(set.Arguments) == 0 {
			continue
		}
		switch method := set.Method(); {
		case method == "setTessellationFactorScale":
			d.scale = float32(set.Arguments[0].Number)
		case strings.HasSuffix(method, "PipelineState"):
			data, words := t.descriptor(set.Arguments[0].Object)
			if len(words) < pipelineLabel {
				continue
			}
			_, length := textAt(data, pipelineLabel)
			if at := pipelineLabel + length; at+8 <= len(words) {
				d.partition, d.most, d.scaled, d.counterclockwise = words[at+1], words[at+2], words[at+3] == 1, words[at+7] == 1
			}
		}
	}
	if d.scaled && d.scale == 0 {
		d.scale = 1
	}
}

// VerticesRequest is one for the vertices the call makes, once so many calls are made. The engine
// divides patches as the app does only when it is told how that is.
func (d *Drawing) VerticesRequest(calls uint64) [10]uint64 {
	request := [10]uint64{3, 0, calls}
	if d.kind == drawsPatches {
		request[3], request[5] = d.most, d.partition
		if d.scaled {
			request[4] = uint64(math.Float32bits(d.scale))
		}
	}
	return request
}

// patches puts the corners of patches together to triangles. The vertices come as often as they are
// used, and in any order.
func (g *Geometry) patches(told []Vertex, within VertexField) {
	g.Size = 3
	square := within.kind == typeOfFloat2
	slices.SortStableFunc(told, func(a, b Vertex) int {
		return cmp.Or(cmp.Compare(a.Instance, b.Instance), cmp.Compare(a.Number, b.Number))
	})
	for len(told) > 0 {
		patch, instance := told[0].Number, told[0].Instance
		count := 1
		for count < len(told) && told[count].Number == patch && told[count].Instance == instance {
			count++
		}
		var points []patchPoint
		known := make(map[[3]float64]int)
		for index, vertex := range told[:count] {
			var at [3]float64
			for part := range at {
				if place := within.offset + 4*part; !(square && part == 2) && place+4 <= len(vertex.record) {
					at[part] = float32At(vertex.record[place:])
				}
			}
			point, met := known[at]
			if !met {
				point = len(points)
				known[at] = point
				points = append(points, patchPoint{at: at})
			}
			points[point].vertices = append(points[point].vertices, index)
		}
		// They come in any order, so their numbers are given by where they are.
		slices.SortFunc(points, func(a, b patchPoint) int {
			return cmp.Or(cmp.Compare(a.at[1], b.at[1]), cmp.Compare(a.at[0], b.at[0]))
		})
		triangles, joined := patchTriangles(square, points)
		if !joined {
			g.loose++
		}
		first := len(g.Vertices)
		for index, point := range points {
			vertex := told[point.vertices[0]]
			vertex.Number, vertex.Of, vertex.Group = uint32(index), "patch "+strconv.FormatUint(uint64(patch), 10), [3]uint32{patch}
			vertex.Within = [3]float32{float32(point.at[0]), float32(point.at[1]), float32(point.at[2])}
			g.Vertices = append(g.Vertices, vertex)
		}
		for _, triangle := range triangles {
			if len(g.Primitives) >= geometryMost {
				g.Cut = true
				break
			}
			if !g.Drawing.counterclockwise {
				triangle[1], triangle[2] = triangle[2], triangle[1]
			}
			g.Primitives = append(g.Primitives, Primitive{Vertices: []int{first + triangle[0], first + triangle[1], first + triangle[2]}})
		}
		told = told[count:]
	}
}

// What the engine answers of meshes begins with these numbers of 32 bits: where the meshes are, where
// it is told what a vertex has and how long that is, and the same for a primitive; and within a mesh
// where its parts are.
const (
	meshRecords       = 1
	meshVertexLayout  = 2
	meshVertexLength  = 3
	meshFaceLength    = 4
	meshCorners       = 5
	meshVerticesMost  = 6
	meshVertices      = 7
	meshVertexStride  = 8
	meshFacesMost     = 9
	meshFaces         = 10
	meshFaceStride    = 11
	meshCount         = 12
	meshStride        = 13
	meshFaceCount     = 14
	meshObject        = 16
	meshGroup         = 17
	meshIndices       = 18
	meshHead          = 31
	meshLayoutHead    = 24
	meshVerticesBound = 1 << 12
)

// readMeshes reads what mesh functions made.
func (t *Trace) readMeshes(d *Drawing, data []byte) (*Geometry, error) {
	broken := E.New("the meshes of call #", d.Call.Index, " are answered in a way that is not known")
	if len(data) < 4*meshHead {
		return nil, broken
	}
	number := func(at int) int { return int(binary.LittleEndian.Uint32(data[4*at:])) }
	records, stride, corners := number(meshRecords), number(meshStride), number(meshCorners)
	vertices, faces := number(meshVerticesMost), number(meshFacesMost)
	within := func(from, length int) bool {
		return from >= 0 && length >= 0 && from <= stride && length <= stride-from
	}
	if records < 4*meshHead || records > len(data) || stride < 48 || stride > 1<<24 || corners < 1 || corners > 3 || vertices > meshVerticesBound || faces > meshVerticesBound ||
		!within(number(meshVertices), vertices*number(meshVertexStride)) || !within(number(meshFaces), faces*number(meshFaceStride)) || !within(number(meshIndices), faces*corners) ||
		!within(number(meshObject), 12) || !within(number(meshGroup), 12) || !within(number(meshFaceCount), 4) {
		return nil, broken
	}
	g := &Geometry{Drawing: d, Size: corners}
	layout := func(from, length int) (fields []VertexField, place int, found bool) {
		place = -1
		if from < 0 || length < meshLayoutHead || length > len(data) || from > len(data)-length || binary.LittleEndian.Uint32(data[from:]) != descriptorVersion {
			return nil, place, false
		}
		r := &geometryReader{data: data[from+meshLayoutHead : from+length]}
		for range binary.LittleEndian.Uint32(data[from+16:]) {
			role, kind := strings.TrimPrefix(r.text(), "air."), r.number()
			r.number()
			field := VertexField{Name: r.text(), Role: role, kind: kind, offset: int(r.number())}
			r.number()
			if r.failed || field.offset > stride {
				return nil, place, false
			}
			switch role {
			case "position":
				place = field.offset
			case "mesh_vertex_data", "mesh_primitive_data":
				field.Role = ""
			}
			fields = append(fields, field)
		}
		return fields, place, true
	}
	var found bool
	var place int
	from := number(meshVertexLayout)
	if g.Fields, place, found = layout(from, number(meshVertexLength)); !found || place+16 > number(meshVertexStride) {
		return nil, broken
	}
	if number(meshFaceLength) > 0 {
		if g.Each, _, found = layout(from+number(meshVertexLength), number(meshFaceLength)); !found {
			return nil, broken
		}
	}
	type mesh struct {
		object, group [3]uint32
		data          []byte
	}
	var meshes []mesh
	count := number(meshCount)
	if most := (len(data) - records) / stride; count > most {
		count, g.Cut = most, true
	}
	for index := range count {
		one := mesh{data: data[records+index*stride:][:stride]}
		for part := range 3 {
			one.object[part] = binary.LittleEndian.Uint32(one.data[number(meshObject)+4*part:])
			one.group[part] = binary.LittleEndian.Uint32(one.data[number(meshGroup)+4*part:])
		}
		meshes = append(meshes, one)
	}
	order := func(a, b [3]uint32) int {
		return cmp.Or(cmp.Compare(a[2], b[2]), cmp.Compare(a[1], b[1]), cmp.Compare(a[0], b[0]))
	}
	slices.SortStableFunc(meshes, func(a, b mesh) int { return cmp.Or(order(a.object, b.object), order(a.group, b.group)) })
	// A grid of one row is told by one number.
	flat := !slices.ContainsFunc(meshes, func(one mesh) bool { return one.object[1]|one.object[2]|one.group[1]|one.group[2] != 0 })
	text := func(at [3]uint32) string {
		name := strconv.FormatUint(uint64(at[0]), 10)
		if !flat {
			name += " " + strconv.FormatUint(uint64(at[1]), 10) + " " + strconv.FormatUint(uint64(at[2]), 10)
		}
		return name
	}
	objects := t.ObjectOf(d.Call) != ""
	g.look(t)
	for _, one := range meshes {
		name := "mesh " + text(one.group)
		if objects {
			name += " of object " + text(one.object)
		}
		// Only what the faces go to is told: the rest may never have been set.
		places := make(map[int]int)
		made := min(int(binary.LittleEndian.Uint32(one.data[number(meshFaceCount):])), faces)
		for face := range made {
			if len(g.Primitives) >= geometryMost {
				g.Cut = true
				break
			}
			primitive := Primitive{}
			for corner := range corners {
				vertex := int(one.data[number(meshIndices)+face*corners+corner])
				if vertex >= vertices {
					primitive.Vertices, primitive.Fate = append(primitive.Vertices, -1), FateUnknown
					continue
				}
				at, known := places[vertex]
				if !known {
					at = len(g.Vertices)
					places[vertex] = at
					made := Vertex{Number: uint32(vertex), Of: name, Group: one.group, Object: one.object, record: one.data[number(meshVertices)+vertex*number(meshVertexStride):][:number(meshVertexStride)]}
					for part := range made.Place {
						if place >= 0 {
							made.Place[part] = float32At(made.record[place+4*part:])
						}
					}
					g.Vertices = append(g.Vertices, made)
				}
				primitive.Vertices = append(primitive.Vertices, at)
			}
			if len(g.Each) > 0 {
				primitive.Values = valuesOf(g.Each, one.data[number(meshFaces)+face*number(meshFaceStride):][:number(meshFaceStride)])
			}
			if primitive.Fate == FateDrawn && place >= 0 {
				primitive.Fate = g.fate(primitive.Vertices)
			}
			g.Primitives = append(g.Primitives, primitive)
		}
	}
	return g, nil
}
