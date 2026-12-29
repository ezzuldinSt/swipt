package gputrace

import "math/bits"

// ASTC is the compressed format most textures of iPhone apps and games are in. A block of 16
// bytes holds 4 × 4 to 12 × 12 pixels: up to four pairs of colors, and for each pixel how far it
// is between the two of its pair, on a grid that may be coarser than the pixels. This follows the
// Khronos Data Format Specification 1.4, chapter "ASTC Compressed Texture Image Formats", whose
// words are used here: weights, endpoints and partitions.

// astcBlock is a block's 128 bits.
type astcBlock struct{ low, high uint64 }

// at reads up to 32 bits from a position.
func (b astcBlock) at(position, count int) int {
	var value uint64
	switch {
	case count <= 0 || position < 0 || position >= 128:
		return 0
	case position >= 64:
		value = b.high >> (position - 64)
	default:
		value = b.low>>position | b.high<<(64-position)
	}
	return int(value & (1<<count - 1))
}

func (b astcBlock) reversed() astcBlock {
	return astcBlock{bits.Reverse64(b.high), bits.Reverse64(b.low)}
}

// astcRange is a range of integers: a number of bits, with a digit of base 3 or 5 above them.
type astcRange struct{ trits, quints, bits int }

// length is how many bits a number of values take.
func (r astcRange) length(count int) int {
	return (count*8*r.trits+4)/5 + (count*7*r.quints+2)/3 + count*r.bits
}

// astcColorRanges are the ranges for endpoints, the largest first.
var astcColorRanges = []astcRange{
	{0, 0, 8},
	{1, 0, 6},
	{0, 1, 5},
	{0, 0, 7},
	{1, 0, 5},
	{0, 1, 4},
	{0, 0, 6},
	{1, 0, 4},
	{0, 1, 3},
	{0, 0, 5},
	{1, 0, 3},
	{0, 1, 2},
	{0, 0, 4},
	{1, 0, 2},
	{0, 1, 1},
	{0, 0, 3},
	{1, 0, 1},
}

// astcWeightRanges are the ones for weights, by the bits of the block mode.
var astcWeightRanges = [16]astcRange{
	2: {0, 0, 1}, 3: {1, 0, 0}, 4: {0, 0, 2}, 5: {0, 1, 0}, 6: {1, 0, 1}, 7: {0, 0, 3},
	10: {0, 1, 1}, 11: {1, 0, 2}, 12: {0, 0, 4}, 13: {0, 1, 2}, 14: {1, 0, 3}, 15: {0, 0, 5},
}

// astcTrits and astcQuints unpack five digits of base 3 from 8 bits, and three of base 5 from 7.
func astcTrits(packed int) (digits [5]int) {
	var rest int
	if packed>>2&7 == 7 {
		rest = packed>>5&7<<2 | packed&3
		digits[4], digits[3] = 2, 2
	} else {
		rest = packed & 0x1f
		if packed>>5&3 == 3 {
			digits[4], digits[3] = 2, packed>>7&1
		} else {
			digits[4], digits[3] = packed>>7&1, packed>>5&3
		}
	}
	switch {
	case rest&3 == 3:
		digits[2], digits[1], digits[0] = 2, rest>>4&1, rest>>3&1<<1|rest>>2&1&^(rest>>3&1)
	case rest>>2&3 == 3:
		digits[2], digits[1], digits[0] = 2, 2, rest&3
	default:
		digits[2], digits[1], digits[0] = rest>>4&1, rest>>2&3, rest>>1&1<<1|rest&1&^(rest>>1&1)
	}
	return digits
}

func astcQuints(packed int) (digits [3]int) {
	if packed>>1&3 == 3 && packed>>5&3 == 0 {
		low := packed & 1
		return [3]int{4, 4, low<<2 | packed>>4&1&^low<<1 | packed>>3&1&^low}
	}
	var rest int
	if packed>>1&3 == 3 {
		digits[2] = 4
		rest = packed>>3&3<<3 | ^(packed>>5)&3<<1 | packed&1
	} else {
		digits[2] = packed >> 5 & 3
		rest = packed & 0x1f
	}
	if rest&7 == 5 {
		digits[1], digits[0] = 4, rest>>3&3
	} else {
		digits[1], digits[0] = rest>>3&3, rest&7
	}
	return digits
}

// sequence reads values of a range from a position on: the bits below, and the digit.
func (b astcBlock) sequence(from, count int, r astcRange, low, digit []int) {
	end := from + r.length(count)
	at := from
	// What a last group lacks is 0, and not what follows.
	take := func(length int) int {
		value := b.at(at, min(length, max(end-at, 0)))
		at += length
		return value
	}
	switch {
	case r.trits == 1:
		for index := 0; index < count; index += 5 {
			packed := 0
			for part, group := range [5]struct{ bits, shift int }{{2, 0}, {2, 2}, {1, 4}, {2, 5}, {1, 7}} {
				value := take(r.bits)
				packed |= take(group.bits) << group.shift
				if index+part < count {
					low[index+part] = value
				}
			}
			for part, value := range astcTrits(packed) {
				if index+part < count {
					digit[index+part] = value
				}
			}
		}
	case r.quints == 1:
		for index := 0; index < count; index += 3 {
			packed := 0
			for part, group := range [3]struct{ bits, shift int }{{3, 0}, {2, 3}, {2, 5}} {
				value := take(r.bits)
				packed |= take(group.bits) << group.shift
				if index+part < count {
					low[index+part] = value
				}
			}
			for part, value := range astcQuints(packed) {
				if index+part < count {
					digit[index+part] = value
				}
			}
		}
	default:
		for index := range count {
			low[index] = take(r.bits)
		}
	}
}

// replicated repeats a value of some bits to fill more.
func replicated(value, from, to int) int {
	result := 0
	for shift := to - from; shift > -from; shift -= from {
		if shift >= 0 {
			result |= value << shift
		} else {
			result |= value >> -shift
		}
	}
	return result
}

// spread puts the bits of a value where a pattern has their letters.
func spread(value int, pattern string) int {
	result := 0
	for _, letter := range pattern {
		result <<= 1
		if letter != '0' {
			result |= value >> (letter - 'a') & 1
		}
	}
	return result
}

type astcScale struct {
	pattern string
	factor  int
}

var astcColorScales = map[astcRange]astcScale{
	{1, 0, 1}: {"000000000", 204}, {0, 1, 1}: {"000000000", 113}, {1, 0, 2}: {"b000b0bb0", 93}, {0, 1, 2}: {"b0000bb00", 54},
	{1, 0, 3}: {"cb000cbcb", 44}, {0, 1, 3}: {"cb0000cbc", 26}, {1, 0, 4}: {"dcb000dcb", 22}, {0, 1, 4}: {"dcb0000dc", 13},
	{1, 0, 5}: {"edcb000ed", 11}, {0, 1, 5}: {"edcb0000e", 6}, {1, 0, 6}: {"fedcb000f", 5},
}

var astcWeightScales = map[astcRange]astcScale{
	{1, 0, 1}: {"0000000", 50}, {0, 1, 1}: {"0000000", 28}, {1, 0, 2}: {"b000b0b", 23}, {0, 1, 2}: {"b0000b0", 13}, {1, 0, 3}: {"cb000cb", 11},
}

// astcColor brings an endpoint's value to 0 to 255.
func astcColor(low, digit int, r astcRange) int {
	if r.trits+r.quints == 0 {
		return replicated(low, r.bits, 8)
	}
	scale := astcColorScales[r]
	all := low & 1 * 0x1ff
	value := (digit*scale.factor + spread(low, scale.pattern)) ^ all
	return all&0x80 | value>>2
}

// astcWeight brings a weight to 0 to 64.
func astcWeight(low, digit int, r astcRange) int {
	var value int
	switch {
	case r.trits+r.quints == 0:
		value = replicated(low, r.bits, 6)
	case r.bits == 0 && r.trits == 1:
		value = [3]int{0, 32, 63}[digit]
	case r.bits == 0:
		value = [5]int{0, 16, 32, 47, 63}[digit]
	default:
		scale := astcWeightScales[r]
		all := low & 1 * 0x7f
		value = (digit*scale.factor + spread(low, scale.pattern)) ^ all
		value = all&0x20 | value>>2
	}
	if value > 32 {
		value++
	}
	return value
}

// astcMode is what the lowest 11 bits of a block tell: the grid of weights.
type astcMode struct {
	width, height int
	weights       astcRange
	dual          bool
}

func astcModeOf(b astcBlock) (mode astcMode, valid bool) {
	field := func(position, count int) int { return b.at(position, count) }
	precise, dual := field(9, 1), field(10, 1)
	var size int
	if field(0, 2) != 0 {
		size = field(0, 2)<<1 | field(4, 1)
		first, second := field(5, 2), field(7, 2)
		switch field(2, 2) {
		case 0:
			mode.width, mode.height = second+4, first+2
		case 1:
			mode.width, mode.height = second+8, first+2
		case 2:
			mode.width, mode.height = first+2, second+8
		default:
			if second&2 == 0 {
				mode.width, mode.height = first+2, second&1+6
			} else {
				mode.width, mode.height = second&1+2, first+2
			}
		}
	} else {
		size = field(2, 2)<<1 | field(4, 1)
		if field(2, 2) == 0 {
			return mode, false
		}
		first := field(5, 2)
		switch field(7, 2) {
		case 0:
			mode.width, mode.height = 12, first+2
		case 1:
			mode.width, mode.height = first+2, 12
		case 2:
			mode.width, mode.height = first+6, field(9, 2)+6
			precise, dual = 0, 0
		default:
			switch first {
			case 0:
				mode.width, mode.height = 6, 10
			case 1:
				mode.width, mode.height = 10, 6
			default:
				return mode, false
			}
		}
	}
	mode.weights, mode.dual = astcWeightRanges[precise<<3|size], dual == 1
	return mode, mode.weights != astcRange{}
}

// astcEnds is a pair of colors. Its parts are of 8 bits, or where they are for high dynamic range
// of 12 that grow with the logarithm.
type astcEnds struct {
	from, to [4]int
	high     [4]bool
}

func clamped(value, most int) int { return max(0, min(value, most)) }

// transferred takes the top bit of a to b, and leaves a signed.
func transferred(a, b int) (signed, value int) {
	value = b>>1 | a&0x80
	signed = a >> 1 & 0x3f
	if signed&0x20 != 0 {
		signed -= 0x40
	}
	return signed, value
}

func contracted(color [4]int) [4]int {
	return [4]int{(color[0] + color[2]) >> 1, (color[1] + color[2]) >> 1, color[2], color[3]}
}

func bytesOf(color [4]int) [4]int {
	for index := range color {
		color[index] = clamped(color[index], 0xff)
	}
	return color
}

// astcEndsOf makes the pair of colors of values, by the endpoint mode.
func astcEndsOf(mode int, v []int) (ends astcEnds) {
	const opaque = 0xff
	switch mode {
	case 0:
		ends.from, ends.to = [4]int{v[0], v[0], v[0], opaque}, [4]int{v[1], v[1], v[1], opaque}
	case 1:
		low := v[0]>>2 | v[1]&0xc0
		high := min(low+v[1]&0x3f, 0xff)
		ends.from, ends.to = [4]int{low, low, low, opaque}, [4]int{high, high, high, opaque}
	case 4:
		ends.from, ends.to = [4]int{v[0], v[0], v[0], v[2]}, [4]int{v[1], v[1], v[1], v[3]}
	case 5:
		more, light := transferred(v[1], v[0])
		moreAlpha, alpha := transferred(v[3], v[2])
		ends.from = bytesOf([4]int{light, light, light, alpha})
		ends.to = bytesOf([4]int{light + more, light + more, light + more, alpha + moreAlpha})
	case 6, 10:
		ends.from = [4]int{v[0] * v[3] >> 8, v[1] * v[3] >> 8, v[2] * v[3] >> 8, opaque}
		ends.to = [4]int{v[0], v[1], v[2], opaque}
		if mode == 10 {
			ends.from[3], ends.to[3] = v[4], v[5]
		}
	case 8, 12:
		ends.from, ends.to = [4]int{v[0], v[2], v[4], opaque}, [4]int{v[1], v[3], v[5], opaque}
		if mode == 12 {
			ends.from[3], ends.to[3] = v[6], v[7]
		}
		if v[1]+v[3]+v[5] < v[0]+v[2]+v[4] {
			ends.from, ends.to = contracted(ends.to), contracted(ends.from)
		}
	case 9, 13:
		var base, more [4]int
		base[3] = opaque
		for part := range len(v) / 2 {
			more[part], base[part] = transferred(v[2*part+1], v[2*part])
		}
		to := [4]int{base[0] + more[0], base[1] + more[1], base[2] + more[2], base[3] + more[3]}
		if more[0]+more[1]+more[2] >= 0 {
			ends.from, ends.to = bytesOf(base), bytesOf(to)
		} else {
			ends.from, ends.to = bytesOf(contracted(to)), bytesOf(contracted(base))
		}
	default:
		ends = astcHighEnds(mode, v)
	}
	return ends
}

// astcHighEnds are the modes for high dynamic range.
func astcHighEnds(mode int, v []int) (ends astcEnds) {
	const one, most = 0x780, 0xfff
	ends.high = [4]bool{true, true, true, true}
	switch mode {
	case 2:
		low, high := v[0]<<4, v[1]<<4
		if v[1] < v[0] {
			low, high = v[1]<<4+8, v[0]<<4-8
		}
		ends.from, ends.to = [4]int{low, low, low, one}, [4]int{high, high, high, one}
	case 3:
		low, more := v[1]&0xf0<<4|v[0]&0x7f<<1, v[1]&0x0f<<1
		if v[0]&0x80 != 0 {
			low, more = v[1]&0xe0<<4|v[0]&0x7f<<2, v[1]&0x1f<<2
		}
		high := min(low+more, most)
		ends.from, ends.to = [4]int{low, low, low, one}, [4]int{high, high, high, one}
	case 7:
		ends.from, ends.to = astcScaled(v)
	default:
		ends.from, ends.to = astcHighDirect(v)
		switch mode {
		case 14:
			ends.from[3], ends.to[3] = v[6], v[7]
			ends.high[3] = false
		case 15:
			ends.from[3], ends.to[3] = astcHighAlpha(v[6], v[7])
		}
	}
	return ends
}

// moved puts a bit where a mode, whose number is a bit of modes, wants it.
func moved(mode, modes, bit, position int) int {
	if modes>>mode&1 == 0 {
		return 0
	}
	return bit << position
}

func astcScaled(v []int) (from, to [4]int) {
	kind := v[0]&0xc0>>6 | v[1]&0x80>>5 | v[2]&0x80>>4
	major, mode := 0, 5
	switch {
	case kind&0xc != 0xc:
		major, mode = kind>>2, kind&3
	case kind != 0xf:
		major, mode = kind&3, 4
	}
	red, green, blue, scale := v[0]&0x3f, v[1]&0x1f, v[2]&0x1f, v[3]&0x1f
	x0, x1, x2, x3 := v[1]>>6&1, v[1]>>5&1, v[2]>>6&1, v[2]>>5&1
	x4, x5, x6 := v[3]>>7&1, v[3]>>6&1, v[3]>>5&1
	green |= moved(mode, 0x30, x0, 6) | moved(mode, 0x3a, x1, 5)
	blue |= moved(mode, 0x30, x2, 6) | moved(mode, 0x3a, x3, 5)
	scale |= moved(mode, 0x3d, x6, 5) | moved(mode, 0x2d, x5, 6) | moved(mode, 0x04, x4, 7)
	red |= moved(mode, 0x3b, x4, 6) | moved(mode, 0x04, x3, 6) | moved(mode, 0x10, x5, 7) | moved(mode, 0x0f, x2, 7) |
		moved(mode, 0x05, x1, 8) | moved(mode, 0x0a, x0, 8) | moved(mode, 0x05, x0, 9) | moved(mode, 0x02, x6, 9) |
		moved(mode, 0x01, x3, 10) | moved(mode, 0x02, x5, 10)
	shift := [6]int{1, 1, 2, 3, 4, 5}[mode]
	color := [3]int{red << shift, green << shift, blue << shift}
	scale <<= shift
	if mode != 5 {
		color[1], color[2] = color[0]-color[1], color[0]-color[2]
	}
	color[0], color[major] = color[major], color[0]
	from[3], to[3] = 0x780, 0x780
	for index, value := range color {
		to[index], from[index] = clamped(value, 0xfff), clamped(value-scale, 0xfff)
	}
	return from, to
}

// extended reads the lowest bits as a signed number.
func extended(value, length int) int {
	value &= 1<<length - 1
	if value>>(length-1) != 0 {
		value -= 1 << length
	}
	return value
}

func astcHighDirect(v []int) (from, to [4]int) {
	const one, most = 0x780, 0xfff
	major := v[4]>>7&1 | v[5]>>7&1<<1
	if major == 3 {
		return [4]int{v[0] << 4, v[2] << 4, v[4] & 0x7f << 5, one}, [4]int{v[1] << 4, v[3] << 4, v[5] & 0x7f << 5, one}
	}
	mode := v[1]>>7&1 | v[2]>>7&1<<1 | v[3]>>7&1<<2
	a, b0, b1, c := v[0]|v[1]&0x40<<2, v[2]&0x3f, v[3]&0x3f, v[1]&0x3f
	signed := [8]int{7, 6, 7, 6, 5, 6, 5, 6}[mode]
	d0, d1 := extended(v[4], signed), extended(v[5], signed)
	x0, x1, x2, x3, x4, x5 := v[2]>>6&1, v[3]>>6&1, v[4]>>6&1, v[5]>>6&1, v[4]>>5&1, v[5]>>5&1
	a |= moved(mode, 0xa4, x0, 9) | moved(mode, 0x08, x2, 9) | moved(mode, 0x50, x4, 9) | moved(mode, 0x50, x5, 10) |
		moved(mode, 0xa0, x1, 10) | moved(mode, 0xc0, x2, 11)
	c |= moved(mode, 0x04, x1, 6) | moved(mode, 0xe8, x3, 6) | moved(mode, 0x20, x2, 7)
	b0 |= moved(mode, 0x5b, x0, 6) | moved(mode, 0x12, x2, 7)
	b1 |= moved(mode, 0x5b, x1, 6) | moved(mode, 0x12, x3, 7)
	shift := mode>>1 ^ 3
	a, b0, b1, c, d0, d1 = a<<shift, b0<<shift, b1<<shift, c<<shift, d0<<shift, d1<<shift
	to = [4]int{clamped(a, most), clamped(a-b0, most), clamped(a-b1, most), one}
	from = [4]int{clamped(a-c, most), clamped(a-b0-c-d0, most), clamped(a-b1-c-d1, most), one}
	from[0], from[major] = from[major], from[0]
	to[0], to[major] = to[major], to[0]
	return from, to
}

func astcHighAlpha(first, second int) (from, to int) {
	mode := first>>7&1 | second>>6&2
	first, second = first&0x7f, second&0x7f
	if mode == 3 {
		return first << 5, second << 5
	}
	first |= second << (mode + 1) & 0x780
	second = second&(0x3f>>mode) ^ 0x20>>mode
	second -= 0x20 >> mode
	first, second = first<<(4-mode), second<<(4-mode)
	return first, clamped(first+second, 0xfff)
}

// astcPartition tells which pair of colors a pixel has.
func astcPartition(seed, x, y, count int, small bool) int {
	if small {
		x, y = x<<1, y<<1
	}
	seed += (count - 1) * 1024
	hash := uint32(seed)
	hash ^= hash >> 15
	hash -= hash << 17
	hash += hash << 7
	hash += hash << 4
	hash ^= hash >> 5
	hash += hash << 16
	hash ^= hash >> 7
	hash ^= hash >> 3
	hash ^= hash << 6
	hash ^= hash >> 17
	narrow := 5
	if count == 3 {
		narrow = 6
	}
	wide := 5
	if seed&2 != 0 {
		wide = 4
	}
	first, second := narrow, wide
	if seed&1 != 0 {
		first, second = wide, narrow
	}
	side := func(shift, offset int) int {
		horizontal, vertical := int(hash>>shift&0xf), int(hash>>(shift+4)&0xf)
		return (horizontal*horizontal>>first*x + vertical*vertical>>second*y + int(hash>>offset)) & 0x3f
	}
	a, b, c, d := side(0, 14), side(8, 10), side(16, 6), side(24, 2)
	if count < 4 {
		d = 0
	}
	if count < 3 {
		c = 0
	}
	switch {
	case a >= b && a >= c && a >= d:
		return 0
	case b >= c && b >= d:
		return 1
	case c >= d:
		return 2
	}
	return 3
}

// astcKind is how a texture's blocks are meant.
type astcKind int

const (
	astcLinear astcKind = iota
	astcSRGB
	astcHigh
)

// astcWrong is what every GPU shows for a block that is not valid.
var astcWrong = [4]float64{1, 0, 1, 1}

// astcValue makes of a color's part of 16 bits what a shader reads. Of sRGB it is what the block
// holds, which is what a picture is made of.
func astcValue(value int, high bool, kind astcKind) float64 {
	switch {
	case high:
		exponent, fraction := value>>11, value&0x7ff
		switch {
		case fraction < 512:
			fraction *= 3
		case fraction >= 1536:
			fraction = 5*fraction - 2048
		default:
			fraction = 4*fraction - 512
		}
		return halfOf(min(exponent<<10+fraction>>3, 0x7bff))
	case kind == astcSRGB:
		return float64(value>>8) / 255
	}
	return float64(value) / 65535
}

func halfOf(half int) float64 { return float16At([]byte{byte(half), byte(half >> 8)}) }

// astcDecode reads a block's pixels, row by row.
func astcDecode(data []byte, width, height int, kind astcKind, pixels [][4]float64) {
	if !astcPixels(data, width, height, kind, pixels) {
		for index := range pixels[:width*height] {
			pixels[index] = astcWrong
		}
	}
}

func astcPixels(data []byte, width, height int, kind astcKind, pixels [][4]float64) (valid bool) {
	var b astcBlock
	for index := range 8 {
		b.low |= uint64(data[index]) << (8 * index)
		b.high |= uint64(data[8+index]) << (8 * index)
	}
	if b.at(0, 9) == 0x1fc {
		return astcPlain(b, kind, pixels[:width*height])
	}
	mode, valid := astcModeOf(b)
	planes := 1
	if mode.dual {
		planes = 2
	}
	count := mode.width * mode.height * planes
	weightBits := mode.weights.length(count)
	partitions := b.at(11, 2) + 1
	if !valid || mode.width > width || mode.height > height || count > 64 || weightBits < 24 || weightBits > 96 || mode.dual && partitions == 4 {
		return false
	}

	// The endpoints' modes. Those of several partitions may differ, and then need more bits,
	// which are below the weights.
	var modes [4]int
	config, top, values := 17, 128-weightBits, 0
	if partitions == 1 {
		modes[0] = b.at(13, 4)
	} else {
		config = 29
		if class := b.at(23, 2); class == 0 {
			for index := range partitions {
				modes[index] = b.at(25, 4)
			}
		} else {
			more := 3*partitions - 4
			top -= more
			all := b.at(25, 4) | b.at(top, more)<<4
			for index := range partitions {
				modes[index] = (class-1+all>>index&1)<<2 | all>>(partitions+2*index)&3
			}
		}
	}
	for _, each := range modes[:partitions] {
		values += each>>2*2 + 2
	}
	special := -1
	if mode.dual {
		top -= 2
		special = b.at(top, 2)
	}
	if values > 18 {
		return false
	}
	left := top - config
	var colors astcRange
	for _, colors = range astcColorRanges {
		if colors.length(values) <= left {
			break
		}
	}
	if colors.length(values) > left {
		return false
	}

	var low, digit [64]int
	b.sequence(config, values, colors, low[:], digit[:])
	var ends [4]astcEnds
	var endpoint [18]int
	for index := range values {
		endpoint[index] = astcColor(low[index], digit[index], colors)
	}
	at := 0
	for index, each := range modes[:partitions] {
		length := each>>2*2 + 2
		ends[index] = astcEndsOf(each, endpoint[at:at+length])
		at += length
	}

	low, digit = [64]int{}, [64]int{}
	b.reversed().sequence(0, count, mode.weights, low[:], digit[:])
	// A place beside the last ones is looked at too, for a share of nothing.
	var weights [2][64 + 13]int
	for index := range count {
		weights[index%planes][index/planes] = astcWeight(low[index], digit[index], mode.weights)
	}
	across, down := (1024+width/2)/(width-1), (1024+height/2)/(height-1)
	pattern, small := b.at(13, 10), width*height < 31
	for y := range height {
		for x := range width {
			column, row := (across*x*(mode.width-1)+32)>>6, (down*y*(mode.height-1)+32)>>6
			place := column>>4 + row>>4*mode.width
			column, row = column&15, row&15
			both := (column*row + 8) >> 4
			var weight [2]int
			for plane := range planes {
				grid := &weights[plane]
				weight[plane] = (grid[place]*(16-column-row+both) + grid[place+1]*(column-both) + grid[place+mode.width]*(row-both) + grid[place+mode.width+1]*both + 8) >> 4
			}
			pair := &ends[0]
			if partitions > 1 {
				pair = &ends[astcPartition(pattern, x, y, partitions, small)]
			}
			pixel := &pixels[y*width+x]
			if pair.high[0] && kind != astcHigh {
				*pixel = astcWrong
				continue
			}
			for part := range pixel {
				share := weight[0]
				if part == special {
					share = weight[1]
				}
				from, to := pair.from[part], pair.to[part]
				switch {
				case pair.high[part]:
					from, to = from<<4, to<<4
				case kind == astcSRGB:
					from, to = from<<8|0x80, to<<8|0x80
				default:
					from, to = from<<8|from, to<<8|to
				}
				pixel[part] = astcValue((from*(64-share)+to*share+32)>>6, pair.high[part], kind)
			}
		}
	}
	return true
}

// astcPlain reads a block of a single color. It may tell how far that color reaches beyond it.
func astcPlain(b astcBlock, kind astcKind, pixels [][4]float64) bool {
	high := b.at(9, 1) == 1
	if b.at(10, 2) != 3 || high && kind != astcHigh {
		return false
	}
	left, right, top, bottom := b.at(12, 13), b.at(25, 13), b.at(38, 13), b.at(51, 13)
	const all = 1<<13 - 1
	if (left != all || right != all || top != all || bottom != all) && (left >= right || top >= bottom) {
		return false
	}
	var pixel [4]float64
	for part := range pixel {
		value := b.at(64+16*part, 16)
		if high {
			pixel[part] = halfOf(value)
		} else {
			pixel[part] = astcValue(value, false, kind)
		}
	}
	for index := range pixels {
		pixels[index] = pixel
	}
	return true
}
