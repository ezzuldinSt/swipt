package gputrace

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// texel reads a pixel of a format as red, green, blue and alpha.
type texel struct {
	size int
	read func(data []byte) [4]float64
}

func unorm8(data []byte) float64  { return float64(data[0]) / 255 }
func unorm16(data []byte) float64 { return float64(binary.LittleEndian.Uint16(data)) / 65535 }
func float16At(data []byte) float64 {
	bits := binary.LittleEndian.Uint16(data)
	sign, exponent, fraction := 1.0, int(bits>>10&0x1f), float64(bits&0x3ff)
	if bits&0x8000 != 0 {
		sign = -1
	}
	switch exponent {
	case 0:
		return sign * math.Ldexp(fraction, -24)
	case 0x1f:
		if fraction != 0 {
			return math.NaN()
		}
		return math.Inf(int(sign))
	}
	return sign * math.Ldexp(1024+fraction, exponent-25)
}

func float32At(data []byte) float64 {
	return float64(math.Float32frombits(binary.LittleEndian.Uint32(data)))
}

func snorm8(data []byte) float64 { return max(float64(int8(data[0]))/127, -1) }
func snorm16(data []byte) float64 {
	return max(float64(int16(binary.LittleEndian.Uint16(data)))/32767, -1)
}

// wide reads a value of 10 bits that reaches beyond what plain sRGB has.
func wide(bits uint32) float64 { return (float64(bits&0x3ff) - 384) / 510 }

// packed is a format whose channels are parts of one number: how many bits red, green, blue and
// alpha have, and from where.
func packed(size int, red, green, blue, alpha [2]int) texel {
	return texel{size, func(data []byte) [4]float64 {
		var word uint32
		for index := range size {
			word |= uint32(data[index]) << (8 * index)
		}
		pixel := [4]float64{0, 0, 0, 1}
		for index, part := range [4][2]int{red, green, blue, alpha} {
			if part[0] > 0 {
				most := uint32(1)<<part[0] - 1
				pixel[index] = float64(word>>part[1]&most) / float64(most)
			}
		}
		return pixel
	}}
}

// smallFloat reads a number of 5 bits of exponent and some of fraction, without a sign.
func smallFloat(bits uint32, fraction int) float64 {
	return float16At([]byte{byte(bits << (10 - fraction)), byte(bits << (10 - fraction) >> 8)})
}

func channels(count, size int, read func([]byte) float64) texel {
	return texel{count * size, func(data []byte) [4]float64 {
		pixel := [4]float64{0, 0, 0, 1}
		for index := range count {
			pixel[index] = read(data[index*size:])
		}
		if count == 1 {
			pixel[1], pixel[2] = pixel[0], pixel[0]
		}
		return pixel
	}}
}

func swapped(from texel) texel {
	return texel{from.size, func(data []byte) [4]float64 {
		pixel := from.read(data)
		pixel[0], pixel[2] = pixel[2], pixel[0]
		return pixel
	}}
}

func tens(bits uint32) [4]float64 {
	return [4]float64{float64(bits&0x3ff) / 1023, float64(bits>>10&0x3ff) / 1023, float64(bits>>20&0x3ff) / 1023, float64(bits>>30) / 3}
}

// block is a compressed format: so many pixels are held together in so many bytes.
type block struct {
	width, height, size int
	decode              func(data []byte, pixels [][4]float64)
}

// compressed answers how a compressed format is read.
func compressed(format string) (block, bool) {
	var width, height int
	var kind string
	if count, _ := fmt.Sscanf(format, "ASTC_%dx%d_%s", &width, &height, &kind); count == 3 && width >= 4 && width <= 12 && height >= 4 && height <= 12 {
		how, known := map[string]astcKind{"LDR": astcLinear, "sRGB": astcSRGB, "HDR": astcHigh}[kind]
		return block{width, height, 16, func(data []byte, pixels [][4]float64) { astcDecode(data, width, height, how, pixels) }}, known
	}
	how, known := blocksOf4[strings.TrimSuffix(format, "_sRGB")]
	return how, known
}

// texels are the formats a picture is made of pixel by pixel.
var texels = map[string]texel{
	"R8Unorm": channels(1, 1, unorm8), "RG8Unorm": channels(2, 1, unorm8), "RGBA8Unorm": channels(4, 1, unorm8), "BGRA8Unorm": swapped(channels(4, 1, unorm8)),
	"R16Unorm": channels(1, 2, unorm16), "RG16Unorm": channels(2, 2, unorm16), "RGBA16Unorm": channels(4, 2, unorm16), "Depth16Unorm": channels(1, 2, unorm16),
	"R16Float": channels(1, 2, float16At), "RG16Float": channels(2, 2, float16At), "RGBA16Float": channels(4, 2, float16At),
	"R32Float": channels(1, 4, float32At), "RG32Float": channels(2, 4, float32At), "RGBA32Float": channels(4, 4, float32At), "Depth32Float": channels(1, 4, float32At),
	"R8Snorm": channels(1, 1, snorm8), "RG8Snorm": channels(2, 1, snorm8), "RGBA8Snorm": channels(4, 1, snorm8),
	"R16Snorm": channels(1, 2, snorm16), "RG16Snorm": channels(2, 2, snorm16), "RGBA16Snorm": channels(4, 2, snorm16),
	"B5G6R5Unorm": packed(2, [2]int{5, 11}, [2]int{6, 5}, [2]int{5, 0}, [2]int{}),
	"A1BGR5Unorm": packed(2, [2]int{5, 11}, [2]int{5, 6}, [2]int{5, 1}, [2]int{1, 0}),
	"ABGR4Unorm":  packed(2, [2]int{4, 12}, [2]int{4, 8}, [2]int{4, 4}, [2]int{4, 0}),
	"BGR5A1Unorm": packed(2, [2]int{5, 10}, [2]int{5, 5}, [2]int{5, 0}, [2]int{1, 15}),
	"Stencil8":    channels(1, 1, unorm8),
	"RG11B10Float": {4, func(data []byte) [4]float64 {
		word := binary.LittleEndian.Uint32(data)
		return [4]float64{smallFloat(word&0x7ff, 6), smallFloat(word>>11&0x7ff, 6), smallFloat(word>>22, 5), 1}
	}},
	"RGB9E5Float": {4, func(data []byte) [4]float64 {
		word := binary.LittleEndian.Uint32(data)
		part := func(from int) float64 { return math.Ldexp(float64(word>>from&0x1ff), int(word>>27)-24) }
		return [4]float64{part(0), part(9), part(18), 1}
	}},
	"BGR10_XR": {4, func(data []byte) [4]float64 {
		word := binary.LittleEndian.Uint32(data)
		return [4]float64{wide(word >> 20), wide(word >> 10), wide(word), 1}
	}},
	"BGRA10_XR": {8, func(data []byte) [4]float64 {
		part := func(index int) float64 { return wide(uint32(binary.LittleEndian.Uint16(data[2*index:]) >> 6)) }
		return [4]float64{part(2), part(1), part(0), max(0, min(part(3), 1))}
	}},
	"A8Unorm": {1, func(data []byte) [4]float64 {
		value := unorm8(data)
		return [4]float64{value, value, value, 1}
	}},
	"RGB10A2Unorm": {4, func(data []byte) [4]float64 { return tens(binary.LittleEndian.Uint32(data)) }},
	"BGR10A2Unorm": swapped(texel{4, func(data []byte) [4]float64 { return tens(binary.LittleEndian.Uint32(data)) }}),
}

// pictureMost bounds the pictures that are made.
const pictureMost = 8192

// Picture answers contents of a texture as a picture. Values outside of what a screen shows
// are cut off, and an alpha is left as it is.
func (t *Trace) Picture(texture *Object, contents Contents) (image.Image, error) {
	format := t.format(texture)
	if format == "" {
		return nil, E.New("the capture does not tell the texture's pixel format")
	}
	data, err := t.Contents(contents.Name)
	if err != nil {
		return nil, err
	}
	if contents.Offset > uint64(len(data)) {
		return nil, E.New("the texture's contents are cut short")
	}
	return pictureOf(data[contents.Offset:], format, contents)
}

// format is a texture's pixel format, as its descriptor tells.
func (t *Trace) format(texture *Object) string {
	if texture.Made == nil {
		return ""
	}
	for _, value := range texture.Made.Arguments {
		if words := t.words(value); len(words) > 13 {
			return pixelFormat(words[2])
		}
	}
	return ""
}

// blockOf answers how a format is read, as blocks of a single pixel where it is not compressed.
func blockOf(format string) (block, bool) {
	how, known := texels[strings.TrimSuffix(format, "_sRGB")]
	if !known {
		return compressed(format)
	}
	return block{1, 1, how.size, func(data []byte, pixels [][4]float64) { pixels[0] = how.read(data) }}, true
}

// pictureOf makes a picture of a texture's bytes.
func pictureOf(data []byte, format string, contents Contents) (image.Image, error) {
	width, height := contents.Width, contents.Height
	if width == 0 || height == 0 || width > pictureMost || height > pictureMost {
		return nil, E.New("the texture is ", width, " × ", height)
	}
	if strings.HasPrefix(format, "PVRTC_") {
		return pictureOfPVRTC(data, format, int(width), int(height))
	}
	how, known := texels[strings.TrimSuffix(format, "_sRGB")]
	if !known {
		blocks, known := compressed(format)
		if !known {
			return nil, E.New("textures of the format ", format, " are not shown")
		}
		return pictureOfBlocks(data, blocks, contents)
	}
	if contents.BytesPerRow > contentsMost || contents.BytesPerRow < width*uint64(how.size) {
		return nil, E.New("the texture's rows are ", contents.BytesPerRow, " bytes, too few for its width")
	}
	if uint64(len(data)) < contents.BytesPerRow*(height-1)+width*uint64(how.size) {
		return nil, E.New("the texture's contents are cut short")
	}
	picture := image.NewNRGBA(image.Rect(0, 0, int(width), int(height)))
	for y := range int(height) {
		row := data[y*int(contents.BytesPerRow):]
		for x := range int(width) {
			picture.SetNRGBA(x, y, shown(how.read(row[x*how.size:])))
		}
	}
	return picture, nil
}

// shown is a pixel as a screen has it.
func shown(pixel [4]float64) color.NRGBA {
	part := func(value float64) uint8 {
		if !(value > 0) {
			return 0
		}
		return uint8(math.Round(min(value, 1) * 255))
	}
	return color.NRGBA{R: part(pixel[0]), G: part(pixel[1]), B: part(pixel[2]), A: part(pixel[3])}
}

// pictureOfBlocks makes a picture of a compressed texture. A row of it is a row of blocks, and
// the blocks at its right and lower edges may hold more than the texture has.
func pictureOfBlocks(data []byte, blocks block, contents Contents) (image.Image, error) {
	width, height := int(contents.Width), int(contents.Height)
	across, down := (width+blocks.width-1)/blocks.width, (height+blocks.height-1)/blocks.height
	if contents.BytesPerRow > contentsMost || contents.BytesPerRow < uint64(across*blocks.size) {
		return nil, E.New("the texture's rows are ", contents.BytesPerRow, " bytes, too few for its width")
	}
	if uint64(len(data)) < contents.BytesPerRow*uint64(down-1)+uint64(across*blocks.size) {
		return nil, E.New("the texture's contents are cut short")
	}
	picture := image.NewNRGBA(image.Rect(0, 0, width, height))
	pixels := make([][4]float64, blocks.width*blocks.height)
	for row := range down {
		for column := range across {
			blocks.decode(data[row*int(contents.BytesPerRow)+column*blocks.size:][:blocks.size], pixels)
			for index, pixel := range pixels {
				// What is outside of the picture is passed over by it.
				picture.SetNRGBA(column*blocks.width+index%blocks.width, row*blocks.height+index/blocks.width, shown(pixel))
			}
		}
	}
	return picture, nil
}

// PNG is Picture as a file.
func (t *Trace) PNG(texture *Object, contents Contents) ([]byte, error) {
	picture, err := t.Picture(texture, contents)
	if err != nil {
		return nil, err
	}
	return encoded(picture)
}

func encoded(picture image.Image) ([]byte, error) {
	var file bytes.Buffer
	if err := png.Encode(&file, picture); err != nil {
		return nil, err
	}
	return file.Bytes(), nil
}
