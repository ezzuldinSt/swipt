package gputrace

import (
	"encoding/binary"
	"math"
)

// ETC2 and EAC hold 4 × 4 pixels in 8 bytes for the colors and 8 for an alpha or a channel of 11
// bits (Khronos Data Format Specification 1.4, chapters "ETC1" and "ETC2 Compressed Texture Image
// Formats"). A block is read from its highest bit down, and its pixels column by column.

var etcShades = [8][2]int{{2, 8}, {5, 17}, {9, 29}, {13, 42}, {18, 60}, {24, 80}, {33, 106}, {47, 183}}

var etcDistances = [8]int{3, 6, 11, 16, 23, 32, 41, 64}

var eacShades = [16][8]int{
	{-3, -6, -9, -15, 2, 5, 8, 14},
	{-3, -7, -10, -13, 2, 6, 9, 12},
	{-2, -5, -8, -13, 1, 4, 7, 12},
	{-2, -4, -6, -13, 1, 3, 5, 12},
	{-3, -6, -8, -12, 2, 5, 7, 11},
	{-3, -7, -9, -11, 2, 6, 8, 10},
	{-4, -7, -8, -11, 3, 6, 7, 10},
	{-3, -5, -8, -11, 2, 4, 7, 10},
	{-2, -6, -8, -10, 1, 5, 7, 9},
	{-2, -5, -8, -10, 1, 4, 7, 9},
	{-2, -4, -8, -10, 1, 3, 7, 9},
	{-2, -5, -7, -10, 1, 4, 6, 9},
	{-3, -4, -7, -10, 2, 3, 6, 9},
	{-1, -2, -3, -10, 0, 1, 2, 9},
	{-4, -6, -8, -9, 3, 5, 7, 8},
	{-3, -5, -7, -9, 2, 4, 6, 8},
}

func part(word uint64, high, low int) int { return int(word >> low & (1<<(high-low+1) - 1)) }

func lighter(color [3]int, by int) [4]float64 {
	return [4]float64{float64(clamped(color[0]+by, 255)) / 255, float64(clamped(color[1]+by, 255)) / 255, float64(clamped(color[2]+by, 255)) / 255, 1}
}

func expanded(color [3]int, from int) [3]int {
	for index := range color {
		color[index] = replicated(color[index], from, 8)
	}
	return color
}

// etcDecode reads a block of colors. With punched, a bit tells whether some of its pixels are
// transparent.
func etcDecode(data []byte, punched bool, pixels [][4]float64) {
	word := binary.BigEndian.Uint64(data)
	differs, opaque := part(word, 33, 33) == 1, true
	if punched {
		differs, opaque = true, differs
	}
	index := func(x, y int) int { return part(word, 16+4*x+y, 16+4*x+y)<<1 | part(word, 4*x+y, 4*x+y) }
	each := func(color func(x, y int) [4]float64) {
		for y := range 4 {
			for x := range 4 {
				pixels[4*y+x] = color(x, y)
			}
		}
	}
	painted := func(paints [4][4]float64) {
		if !opaque {
			paints[2] = [4]float64{}
		}
		each(func(x, y int) [4]float64 { return paints[index(x, y)] })
	}
	var first, second [3]int
	if !differs {
		first = expanded([3]int{part(word, 63, 60), part(word, 55, 52), part(word, 47, 44)}, 4)
		second = expanded([3]int{part(word, 59, 56), part(word, 51, 48), part(word, 43, 40)}, 4)
	} else {
		first = [3]int{part(word, 63, 59), part(word, 55, 51), part(word, 47, 43)}
		second = [3]int{first[0] + extended(part(word, 58, 56), 3), first[1] + extended(part(word, 50, 48), 3), first[2] + extended(part(word, 42, 40), 3)}
		// A second color that is out of range stands for one of the ways ETC2 added.
		beyond := func(value int) bool { return value < 0 || value > 31 }
		switch {
		case beyond(second[0]):
			one := expanded([3]int{part(word, 60, 59)<<2 | part(word, 57, 56), part(word, 55, 52), part(word, 51, 48)}, 4)
			two := expanded([3]int{part(word, 47, 44), part(word, 43, 40), part(word, 39, 36)}, 4)
			distance := etcDistances[part(word, 35, 34)<<1|part(word, 32, 32)]
			painted([4][4]float64{lighter(one, 0), lighter(two, distance), lighter(two, 0), lighter(two, -distance)})
			return
		case beyond(second[1]):
			one := expanded([3]int{part(word, 62, 59), part(word, 58, 56)<<1 | part(word, 52, 52), part(word, 51, 51)<<3 | part(word, 49, 47)}, 4)
			two := expanded([3]int{part(word, 46, 43), part(word, 42, 39), part(word, 38, 35)}, 4)
			which := part(word, 34, 34)<<2 | part(word, 32, 32)<<1
			if one[0]<<16|one[1]<<8|one[2] >= two[0]<<16|two[1]<<8|two[2] {
				which |= 1
			}
			distance := etcDistances[which]
			painted([4][4]float64{lighter(one, distance), lighter(one, -distance), lighter(two, distance), lighter(two, -distance)})
			return
		case beyond(second[2]):
			origin := [3]int{replicated(part(word, 62, 57), 6, 8), replicated(part(word, 56, 56)<<6|part(word, 54, 49), 7, 8), replicated(part(word, 48, 48)<<5|part(word, 44, 43)<<3|part(word, 41, 39), 6, 8)}
			right := [3]int{replicated(part(word, 38, 34)<<1|part(word, 32, 32), 6, 8), replicated(part(word, 31, 25), 7, 8), replicated(part(word, 24, 19), 6, 8)}
			below := [3]int{replicated(part(word, 18, 13), 6, 8), replicated(part(word, 12, 6), 7, 8), replicated(part(word, 5, 0), 6, 8)}
			each(func(x, y int) [4]float64 {
				var color [3]int
				for index := range color {
					color[index] = (x*(right[index]-origin[index]) + y*(below[index]-origin[index]) + 4*origin[index] + 2) >> 2
				}
				return lighter(color, 0)
			})
			return
		}
		first, second = expanded(first, 5), expanded(second, 5)
	}
	shades := [2][2]int{etcShades[part(word, 39, 37)], etcShades[part(word, 36, 34)]}
	lying := part(word, 32, 32) == 1
	each(func(x, y int) [4]float64 {
		color, shade := first, shades[0]
		if lying && y > 1 || !lying && x > 1 {
			color, shade = second, shades[1]
		}
		which := index(x, y)
		by := shade[which&1]
		if !opaque {
			if which == 2 {
				return [4]float64{}
			}
			if which == 0 {
				by = 0
			}
		}
		if which > 1 {
			by = -by
		}
		return lighter(color, by)
	})
}

// eacAlpha reads a block of an alpha, and eacWide one of a channel of 11 bits.
func eacAlpha(data []byte, set func(pixel int, value float64)) {
	word := binary.BigEndian.Uint64(data)
	eacEach(word, func(pixel, shade int) {
		set(pixel, float64(clamped(part(word, 63, 56)+shade*part(word, 55, 52), 255))/255)
	})
}

func eacWide(data []byte, signed bool, set func(pixel int, value float64)) {
	word := binary.BigEndian.Uint64(data)
	base, times := part(word, 63, 56), part(word, 55, 52)*8
	if times == 0 {
		times = 1
	}
	eacEach(word, func(pixel, shade int) {
		if signed {
			value := max(extended(base, 8), -127)*8 + shade*times
			set(pixel, float64(max(-1023, min(value, 1023)))/1023)
			return
		}
		set(pixel, float64(clamped(base*8+4+shade*times, 2047))/2047)
	})
}

func eacEach(word uint64, do func(pixel, shade int)) {
	shades := eacShades[part(word, 51, 48)]
	for index := range 16 {
		do(index%4*4+index/4, shades[part(word, 47-3*index, 45-3*index)])
	}
}

// The BC formats are those of desktops, which the newest iPhones read too (Khronos Data Format
// Specification 1.4, chapters "S3TC" and "RGTC Compressed Texture Image Formats"). How exactly a
// color between two is mixed is left to the GPU: Apple's does it in shares of 64.

// bcColors reads the colors of 4 × 4 pixels. With plain, a third color may be halfway between the
// two and the fourth transparent.
func bcColors(data []byte, plain bool, pixels [][4]float64) {
	one, two := binary.LittleEndian.Uint16(data), binary.LittleEndian.Uint16(data[2:])
	color := func(packed uint16) [3]int {
		return [3]int{replicated(int(packed>>11), 5, 8), replicated(int(packed>>5&63), 6, 8), replicated(int(packed&31), 5, 8)}
	}
	first, second := color(one), color(two)
	between := func(share int) [4]float64 {
		var mixed [3]int
		for index := range mixed {
			mixed[index] = (first[index]*(64-share) + second[index]*share + 32) >> 6
		}
		return lighter(mixed, 0)
	}
	colors := [4][4]float64{between(0), between(64), between(21), between(43)}
	if plain && one <= two {
		colors[2], colors[3] = between(32), [4]float64{}
	}
	which := binary.LittleEndian.Uint32(data[4:])
	for index := range 16 {
		pixels[index] = colors[which>>(2*index)&3]
	}
}

// bcShares are how far the values between two are on their way, in shares of 64.
var bcShares = map[bool][]int{true: {9, 18, 27, 37, 46, 55}, false: {13, 26, 38, 51}}

// bcChannel reads one channel of 4 × 4 pixels.
func bcChannel(data []byte, signed bool, set func(pixel int, value float64)) {
	first, second, most := int(data[0]), int(data[1]), 255.0
	six := first > second
	if signed {
		first, second, most = int(int8(data[0])), int(int8(data[1])), 127
		six = first > second
	}
	mixed := func(share int) float64 { return max(float64(first*(64-share)+second*share)/64/most, -1) }
	values := [8]float64{mixed(0), mixed(64)}
	for index, share := range bcShares[six] {
		values[2+index] = mixed(share)
	}
	if !six {
		values[7] = 1
		if signed {
			values[6] = -1
		}
	}
	word := binary.LittleEndian.Uint64(data)
	for index := range 16 {
		set(index, values[word>>(16+3*index)&7])
	}
}

// blocksOf4 are the formats whose blocks have 4 × 4 pixels, by their names without _sRGB.
var blocksOf4 = map[string]block{
	"ETC2_RGB8":   {4, 4, 8, func(data []byte, pixels [][4]float64) { etcDecode(data, false, pixels) }},
	"ETC2_RGB8A1": {4, 4, 8, func(data []byte, pixels [][4]float64) { etcDecode(data, true, pixels) }},
	"EAC_RGBA8": {4, 4, 16, func(data []byte, pixels [][4]float64) {
		etcDecode(data[8:], false, pixels)
		eacAlpha(data, func(pixel int, value float64) { pixels[pixel][3] = value })
	}},
	"EAC_R11Unorm":  single(func(data []byte, set func(int, float64)) { eacWide(data, false, set) }),
	"EAC_R11Snorm":  single(func(data []byte, set func(int, float64)) { eacWide(data, true, set) }),
	"EAC_RG11Unorm": double(func(data []byte, set func(int, float64)) { eacWide(data, false, set) }),
	"EAC_RG11Snorm": double(func(data []byte, set func(int, float64)) { eacWide(data, true, set) }),
	"BC1_RGBA":      {4, 4, 8, func(data []byte, pixels [][4]float64) { bcColors(data, true, pixels) }},
	"BC2_RGBA": {4, 4, 16, func(data []byte, pixels [][4]float64) {
		bcColors(data[8:], false, pixels)
		alpha := binary.LittleEndian.Uint64(data)
		for index := range 16 {
			pixels[index][3] = float64(alpha>>(4*index)&15) / 15
		}
	}},
	"BC3_RGBA": {4, 4, 16, func(data []byte, pixels [][4]float64) {
		bcColors(data[8:], false, pixels)
		// An alpha is of 8 bits also when it is between two.
		bcChannel(data, false, func(pixel int, value float64) { pixels[pixel][3] = math.Floor(value*255+0.5) / 255 })
	}},
	"BC6H_RGBFloat":  {4, 4, 16, func(data []byte, pixels [][4]float64) { bc6Decode(data, true, pixels) }},
	"BC6H_RGBUfloat": {4, 4, 16, func(data []byte, pixels [][4]float64) { bc6Decode(data, false, pixels) }},
	"BC7_RGBAUnorm":  {4, 4, 16, bc7Decode},

	"BC4_RUnorm":  single(func(data []byte, set func(int, float64)) { bcChannel(data, false, set) }),
	"BC4_RSnorm":  single(func(data []byte, set func(int, float64)) { bcChannel(data, true, set) }),
	"BC5_RGUnorm": double(func(data []byte, set func(int, float64)) { bcChannel(data, false, set) }),
	"BC5_RGSnorm": double(func(data []byte, set func(int, float64)) { bcChannel(data, true, set) }),
}

// single is a format of one channel, which is shown gray, and double one of two.
func single(read func(data []byte, set func(int, float64))) block {
	return block{4, 4, 8, func(data []byte, pixels [][4]float64) {
		read(data, func(pixel int, value float64) { pixels[pixel] = [4]float64{value, value, value, 1} })
	}}
}

func double(read func(data []byte, set func(int, float64))) block {
	return block{4, 4, 16, func(data []byte, pixels [][4]float64) {
		read(data, func(pixel int, value float64) { pixels[pixel] = [4]float64{value, 0, 0, 1} })
		read(data[8:], func(pixel int, value float64) { pixels[pixel][1] = value })
	}}
}
