package gputrace

import (
	"bytes"
	"encoding/binary"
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

// texels are the formats a picture is made of. The compressed ones are not among them.
var texels = map[string]texel{
	"R8Unorm": channels(1, 1, unorm8), "RG8Unorm": channels(2, 1, unorm8), "RGBA8Unorm": channels(4, 1, unorm8), "BGRA8Unorm": swapped(channels(4, 1, unorm8)),
	"R16Unorm": channels(1, 2, unorm16), "RG16Unorm": channels(2, 2, unorm16), "RGBA16Unorm": channels(4, 2, unorm16), "Depth16Unorm": channels(1, 2, unorm16),
	"R16Float": channels(1, 2, float16At), "RG16Float": channels(2, 2, float16At), "RGBA16Float": channels(4, 2, float16At),
	"R32Float": channels(1, 4, float32At), "RG32Float": channels(2, 4, float32At), "RGBA32Float": channels(4, 4, float32At), "Depth32Float": channels(1, 4, float32At),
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
	var format string
	if texture.Made != nil {
		for _, value := range texture.Made.Arguments {
			if words := t.words(value); len(words) > 13 {
				format = pixelFormat(words[2])
				break
			}
		}
	}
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

// pictureOf makes a picture of a texture's bytes.
func pictureOf(data []byte, format string, contents Contents) (image.Image, error) {
	how, known := texels[strings.TrimSuffix(format, "_sRGB")]
	if !known {
		return nil, E.New("textures of the format ", format, " are not shown")
	}
	width, height := contents.Width, contents.Height
	if width == 0 || height == 0 || width > pictureMost || height > pictureMost {
		return nil, E.New("the texture is ", width, " × ", height)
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
			pixel := how.read(row[x*how.size:])
			part := func(value float64) uint8 {
				if !(value > 0) {
					return 0
				}
				return uint8(math.Round(min(value, 1) * 255))
			}
			picture.SetNRGBA(x, y, color.NRGBA{R: part(pixel[0]), G: part(pixel[1]), B: part(pixel[2]), A: part(pixel[3])})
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
