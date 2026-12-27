package raster

import (
	"image"
	"math"
	"slices"
	"strconv"
)

// Mark is a numbered box Annotate draws: Frame in the image's space, as Crop takes it.
type Mark struct {
	Frame  Rect
	Number int
}

// markLimit bounds the marks of one image, past which the tags hide the screen they name.
const markLimit = 400

// markColors are told apart at a glance and stay readable over both light and dark screens; a
// mark takes the one of its number, so a box and its tag match and neighbours differ.
var markColors = [...][3]byte{
	{0xe6, 0x19, 0x4b},
	{0x3c, 0xb4, 0x4b},
	{0x43, 0x63, 0xd8},
	{0xf5, 0x82, 0x31},
	{0x91, 0x1e, 0xb4},
	{0x00, 0x8b, 0x8b},
	{0xf0, 0x32, 0xe6},
	{0x80, 0x80, 0x00},
	{0x9a, 0x63, 0x24},
	{0x80, 0x00, 0x00},
}

// digitGlyphs are the digits 0 to 9, five columns by seven rows, a row to a byte with its
// leftmost column in bit 4.
var digitGlyphs = [10][7]byte{
	{0x0e, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0e},
	{0x04, 0x0c, 0x04, 0x04, 0x04, 0x04, 0x0e},
	{0x0e, 0x11, 0x01, 0x02, 0x04, 0x08, 0x1f},
	{0x1f, 0x02, 0x04, 0x02, 0x01, 0x11, 0x0e},
	{0x02, 0x06, 0x0a, 0x12, 0x1f, 0x02, 0x02},
	{0x1f, 0x10, 0x1e, 0x01, 0x01, 0x11, 0x0e},
	{0x06, 0x08, 0x10, 0x1e, 0x11, 0x11, 0x0e},
	{0x1f, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	{0x0e, 0x11, 0x11, 0x0e, 0x11, 0x11, 0x0e},
	{0x0e, 0x11, 0x11, 0x0f, 0x01, 0x02, 0x0c},
}

const (
	glyphColumns = 5
	glyphRows    = 7
)

type pixelMark struct {
	box    image.Rectangle
	number int
}

// Annotate draws each mark's outline and, in a tag at a corner of it, its number, over a copy
// of the image, which comes out in color. A mark that lies off the image is left out, and so
// is every mark after the 400th. The outline and the digits keep their size in points, so an
// image resized for a model stays readable: about 9 pt of digit height.
func (m *Image) Annotate(marks []Mark) *Image {
	if len(marks) > markLimit {
		marks = marks[:markLimit]
	}
	bounds := Rect{0, 0, float64(m.pixelWidth), float64(m.pixelHeight)}
	toPixels := m.transform.inverse()
	boxes := make([]pixelMark, 0, len(marks))
	for _, mark := range marks {
		if invalidRect(mark.Frame) || mark.Number < 0 {
			continue
		}
		mapped, overlaps := intersect(toPixels.rect(mark.Frame), bounds)
		if !overlaps {
			continue
		}
		left, top := int(math.Floor(mapped[0]+1e-6)), int(math.Floor(mapped[1]+1e-6))
		right, bottom := int(math.Ceil(mapped.maxX()-1e-6)), int(math.Ceil(mapped.maxY()-1e-6))
		if right-left < 1 || bottom-top < 1 {
			continue
		}
		boxes = append(boxes, pixelMark{box: image.Rect(left, top, right, bottom), number: mark.Number})
	}
	scale := m.scale()
	return m.derive(func(input *raster) *raster {
		return annotated(input, boxes, scale)
	}, m.pixelWidth, m.pixelHeight, m.transform, false)
}

func invalidRect(r Rect) bool {
	for _, value := range r {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return true
		}
	}
	return false
}

// annotated copies the pixels as color and draws the marks: every outline first, then every
// tag, so no outline crosses a number.
func annotated(input *raster, marks []pixelMark, scale float64) *raster {
	out := newRaster(input.width, input.height, false)
	for y := range input.height {
		source, target := input.row(y), out.row(y)
		if !input.gray {
			copy(target, source)
			continue
		}
		for x, value := range source {
			target[x*4], target[x*4+1], target[x*4+2], target[x*4+3] = value, value, value, 255
		}
	}
	if math.IsNaN(scale) || math.IsInf(scale, 0) || scale <= 0 {
		scale = 1
	}
	line := min(max(int(math.Round(scale)), 2), 8)
	unit := min(max(int(math.Round(scale*1.3)), 2), 10)
	for _, mark := range marks {
		outline(out, mark.box, line, markColors[mark.number%len(markColors)])
	}
	placed := make([]image.Rectangle, 0, len(marks))
	for _, mark := range marks {
		text := strconv.Itoa(mark.number)
		size := image.Pt(len(text)*glyphColumns*unit+(len(text)+1)*unit, (glyphRows+2)*unit)
		tag := placeTag(mark.box, size, image.Rect(0, 0, out.width, out.height), placed)
		placed = append(placed, tag)
		color := markColors[mark.number%len(markColors)]
		fill(out, tag, color)
		drawDigits(out, tag.Min.Add(image.Pt(unit, unit)), text, unit, [3]byte{255, 255, 255})
	}
	return out
}

// placeTag picks where a mark's tag goes: inside the box's top left corner when the box is
// roomy, else just above it, then the other corners and sides, taking the first place that
// covers no tag placed before and lies on the image. With every place taken it keeps the first.
func placeTag(box image.Rectangle, size image.Point, bounds image.Rectangle, placed []image.Rectangle) image.Rectangle {
	inside := []image.Point{
		box.Min,
		{X: box.Max.X - size.X, Y: box.Min.Y},
		{X: box.Min.X, Y: box.Max.Y - size.Y},
		{X: box.Max.X - size.X, Y: box.Max.Y - size.Y},
	}
	outside := []image.Point{
		{X: box.Min.X, Y: box.Min.Y - size.Y},
		{X: box.Min.X, Y: box.Max.Y},
		{X: box.Min.X - size.X, Y: box.Min.Y},
		{X: box.Max.X, Y: box.Min.Y},
	}
	candidates := append(outside, inside...)
	if box.Dx() >= 3*size.X && box.Dy() >= 2*size.Y {
		candidates = append(inside, outside...)
	}
	var first image.Rectangle
	for index, corner := range candidates {
		tag := clampInto(image.Rectangle{Min: corner, Max: corner.Add(size)}, bounds)
		if index == 0 {
			first = tag
		}
		if !slices.ContainsFunc(placed, tag.Overlaps) {
			return tag
		}
	}
	return first
}

// clampInto moves a rectangle onto the bounds, and cuts what still hangs over when it is
// larger than they are.
func clampInto(r, bounds image.Rectangle) image.Rectangle {
	if r.Max.X > bounds.Max.X {
		r = r.Sub(image.Pt(r.Max.X-bounds.Max.X, 0))
	}
	if r.Max.Y > bounds.Max.Y {
		r = r.Sub(image.Pt(0, r.Max.Y-bounds.Max.Y))
	}
	if r.Min.X < bounds.Min.X {
		r = r.Add(image.Pt(bounds.Min.X-r.Min.X, 0))
	}
	if r.Min.Y < bounds.Min.Y {
		r = r.Add(image.Pt(0, bounds.Min.Y-r.Min.Y))
	}
	return r.Intersect(bounds)
}

func fill(r *raster, area image.Rectangle, color [3]byte) {
	area = area.Intersect(image.Rect(0, 0, r.width, r.height))
	for y := area.Min.Y; y < area.Max.Y; y++ {
		row := r.row(y)
		for x := area.Min.X; x < area.Max.X; x++ {
			row[x*4], row[x*4+1], row[x*4+2], row[x*4+3] = color[0], color[1], color[2], 255
		}
	}
}

// outline draws the box's border, line pixels wide, inside the box.
func outline(r *raster, box image.Rectangle, line int, color [3]byte) {
	line = min(line, max(box.Dx()/2, 1), max(box.Dy()/2, 1))
	fill(r, image.Rect(box.Min.X, box.Min.Y, box.Max.X, box.Min.Y+line), color)
	fill(r, image.Rect(box.Min.X, box.Max.Y-line, box.Max.X, box.Max.Y), color)
	fill(r, image.Rect(box.Min.X, box.Min.Y, box.Min.X+line, box.Max.Y), color)
	fill(r, image.Rect(box.Max.X-line, box.Min.Y, box.Max.X, box.Max.Y), color)
}

func drawDigits(r *raster, at image.Point, text string, unit int, color [3]byte) {
	for index, character := range []byte(text) {
		if character < '0' || character > '9' {
			continue
		}
		glyph := digitGlyphs[character-'0']
		left := at.X + index*(glyphColumns+1)*unit
		for row, bits := range glyph {
			for column := range glyphColumns {
				if bits&(1<<(glyphColumns-1-column)) == 0 {
					continue
				}
				fill(r, image.Rect(left+column*unit, at.Y+row*unit, left+(column+1)*unit, at.Y+(row+1)*unit), color)
			}
		}
	}
}
