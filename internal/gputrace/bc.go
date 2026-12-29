package gputrace

import (
	"encoding/binary"
	"math"
	"math/bits"
	"strconv"
	"strings"
	"sync"
)

// BC7 and BC6H hold 4 × 4 pixels in 16 bytes: BC7 colors with an alpha, BC6H colors of more than a
// screen shows (Khronos Data Format Specification 1.4, chapter "BPTC Compressed Texture Image
// Formats"). A block is read from its lowest bit up. Its pixels belong to up to three subsets,
// each with two colors of its own that the pixels are mixed of.

// bcPairs tell for each way to divide a block in two which pixels are of the second subset, and
// bcTriples for each way to divide it in three which subset each pixel is of.
var bcPairs = [64]uint16{
	0xcccc, 0x8888, 0xeeee, 0xecc8, 0xc880, 0xfeec, 0xfec8, 0xec80, 0xc800, 0xffec, 0xfe80, 0xe800, 0xffe8, 0xff00, 0xfff0, 0xf000,
	0xf710, 0x008e, 0x7100, 0x08ce, 0x008c, 0x7310, 0x3100, 0x8cce, 0x088c, 0x3110, 0x6666, 0x366c, 0x17e8, 0x0ff0, 0x718e, 0x399c,
	0xaaaa, 0xf0f0, 0x5a5a, 0x33cc, 0x3c3c, 0x55aa, 0x9696, 0xa55a, 0x73ce, 0x13c8, 0x324c, 0x3bdc, 0x6996, 0xc33c, 0x9966, 0x0660,
	0x0272, 0x04e4, 0x4e40, 0x2720, 0xc936, 0x936c, 0x39c6, 0x639c, 0x9336, 0x9cc6, 0x817e, 0xe718, 0xccf0, 0x0fcc, 0x7744, 0xee22,
}

var bcTriples = [64]string{
	"0011001102212222", "0001001122112221", "0000200122112211", "0222002200110111", "0000000011221122", "0011001100220022", "0022002211111111", "0011001122112211",
	"0000000011112222", "0000111111112222", "0000111122222222", "0012001200120012", "0112011201120112", "0122012201220122", "0011011211221222", "0011200122002220",
	"0001001101121122", "0111001120012200", "0000112211221122", "0022002200221111", "0111011102220222", "0001000122212221", "0000001101220122", "0000110022102210",
	"0122012200110000", "0012001211222222", "0110122112210110", "0000011012211221", "0022110211020022", "0110011020022222", "0011012201220011", "0000200022112221",
	"0000000211221222", "0222002200120011", "0011001200220222", "0120012001200120", "0000111122220000", "0120120120120120", "0120201212010120", "0011220011220011",
	"0011112222000011", "0101010122222222", "0000000021212121", "0022112200221122", "0022001100220011", "0220122102201221", "0101222222220101", "0000212121212121",
	"0101010101012222", "0222011102220111", "0002111200021112", "0000211221122112", "0222011101110222", "0002111211120002", "0110011001102222", "0000000021122112",
	"0110011022222222", "0022001100110022", "0022112211220022", "0000000000002112", "0002000100020001", "0222122202221222", "0101222222222222", "0111201122012220",
}

var bcWeights = map[int][]int{
	2: {0, 21, 43, 64}, 3: {0, 9, 18, 27, 37, 46, 55, 64}, 4: {0, 4, 9, 13, 17, 21, 26, 30, 34, 38, 43, 47, 51, 55, 60, 64},
}

func bcMixed(from, to, weight int) int { return (from*(64-weight) + to*weight + 32) >> 6 }

// bcReader reads a block from its lowest bit up.
type bcReader struct{ low, high uint64 }

func (r *bcReader) next(count int) int {
	value := r.low & (1<<count - 1)
	r.low = r.low>>count | r.high<<(64-count)
	r.high >>= count
	return int(value)
}

// bcSubsets answers which subset each pixel is of, and the first pixel of each: of that one the
// highest bit of its index is left out, as it is 0.
func bcSubsets(count, way int) (subsets [16]int, first [3]int) {
	switch count {
	case 2:
		for index := range subsets {
			subsets[index] = int(bcPairs[way] >> index & 1)
		}
		first[1] = int(bcFirsts[0][way])
	case 3:
		for index := range subsets {
			subsets[index] = int(bcTriples[way][index] - '0')
		}
		first[1], first[2] = int(bcFirsts[1][way]), int(bcFirsts[2][way])
	}
	return subsets, first
}

// bcFirsts are these pixels: of the second of two subsets, and of the second and the third of three.
var bcFirsts = [3][64]uint8{{
	15, 15, 15, 15, 15, 15, 15, 15, 15, 15, 15, 15, 15, 15, 15, 15, 15, 2, 8, 2, 2, 8, 8, 15, 2, 8, 2, 2, 8, 8, 2, 2,
	15, 15, 6, 8, 2, 8, 15, 15, 2, 8, 2, 2, 2, 15, 15, 6, 6, 2, 6, 8, 15, 15, 2, 2, 15, 15, 15, 15, 15, 2, 2, 15,
}, {
	3, 3, 15, 15, 8, 3, 15, 15, 8, 8, 6, 6, 6, 5, 3, 3, 3, 3, 8, 15, 3, 3, 6, 10, 5, 8, 8, 6, 8, 5, 15, 15,
	8, 15, 3, 5, 6, 10, 8, 15, 15, 3, 15, 5, 15, 15, 15, 15, 3, 15, 5, 5, 5, 8, 5, 10, 5, 10, 8, 13, 15, 12, 3, 3,
}, {
	15, 8, 8, 3, 15, 15, 3, 8, 15, 15, 15, 15, 15, 15, 15, 8, 15, 8, 15, 3, 15, 8, 15, 8, 3, 15, 6, 10, 15, 15, 10, 8,
	15, 3, 15, 10, 10, 8, 9, 10, 6, 15, 8, 15, 3, 6, 6, 8, 15, 3, 15, 15, 15, 15, 15, 15, 15, 15, 15, 15, 3, 15, 15, 8,
}}

// bc7Mode is one of the ways a block of BC7 is laid out: how many subsets, and how many bits the
// parts have. pair tells that two colors share the lowest bit, and own that each has one.
type bc7Mode struct {
	subsets, way, turn, choice, color, alpha int
	own, pair                                bool
	index, second                            int
}

var bc7Modes = [8]bc7Mode{
	{3, 4, 0, 0, 4, 0, true, false, 3, 0},
	{2, 6, 0, 0, 6, 0, false, true, 3, 0},
	{3, 6, 0, 0, 5, 0, false, false, 2, 0},
	{2, 6, 0, 0, 7, 0, true, false, 2, 0},
	{1, 0, 2, 1, 5, 6, false, false, 2, 3},
	{1, 0, 2, 0, 7, 8, false, false, 2, 2},
	{1, 0, 0, 0, 7, 7, true, false, 4, 0},
	{2, 6, 0, 0, 5, 5, true, false, 2, 0},
}

func bc7Decode(data []byte, pixels [][4]float64) {
	number := bits.TrailingZeros8(data[0])
	if number == 8 {
		// This one is not used, and is read as nothing.
		clear(pixels[:16])
		return
	}
	mode := bc7Modes[number]
	r := &bcReader{binary.LittleEndian.Uint64(data), binary.LittleEndian.Uint64(data[8:])}
	r.next(number + 1)
	way, turn, choice := r.next(mode.way), r.next(mode.turn), r.next(mode.choice)
	var ends [6][4]int
	for channel := range 4 {
		length := mode.color
		if channel == 3 {
			length = mode.alpha
		}
		for end := range 2 * mode.subsets {
			ends[end][channel] = r.next(length)
		}
	}
	color, alpha := mode.color, mode.alpha
	if mode.own || mode.pair {
		var lowest int
		for end := range 2 * mode.subsets {
			if mode.own || end%2 == 0 {
				lowest = r.next(1)
			}
			for channel := range 4 {
				ends[end][channel] = ends[end][channel]<<1 | lowest
			}
		}
		color++
		if alpha > 0 {
			alpha++
		}
	}
	for end := range 2 * mode.subsets {
		for channel := range 3 {
			ends[end][channel] = replicated(ends[end][channel], color, 8)
		}
		if alpha == 0 {
			ends[end][3] = 255
			continue
		}
		ends[end][3] = replicated(ends[end][3], alpha, 8)
	}
	subsets, first := bcSubsets(mode.subsets, way)
	var indices, others [16]int
	for index := range 16 {
		length := mode.index
		if index == first[subsets[index]] {
			length--
		}
		indices[index] = r.next(length)
	}
	if mode.second > 0 {
		for index := range 16 {
			length := mode.second
			if index == 0 {
				length--
			}
			others[index] = r.next(length)
		}
	}
	for index := range 16 {
		from, to := ends[2*subsets[index]], ends[2*subsets[index]+1]
		colors := bcWeights[mode.index][indices[index]]
		alphas := colors
		if mode.second > 0 {
			alphas = bcWeights[mode.second][others[index]]
			if choice == 1 {
				colors, alphas = alphas, colors
			}
		}
		pixel := [4]int{bcMixed(from[0], to[0], colors), bcMixed(from[1], to[1], colors), bcMixed(from[2], to[2], colors), bcMixed(from[3], to[3], alphas)}
		if turn > 0 {
			pixel[turn-1], pixel[3] = pixel[3], pixel[turn-1]
		}
		for channel, value := range pixel {
			pixels[index][channel] = float64(value) / 255
		}
	}
}

// bc6Layouts are the ways a block of BC6H is laid out, by its first bits: how many bits the first
// color has and the others, whether these are told by their distance from it, and then where the
// bits belong, from the lowest on. A field is the channel, the color (w, x, y, z), and the highest
// and the lowest of its bits.
var bc6Layouts = map[int]string{
	0b00:    "10 5 5 5 near gy4 by4 bz4 rw9:0 gw9:0 bw9:0 rx4:0 gz4 gy3:0 gx4:0 bz0 gz3:0 bx4:0 bz1 by3:0 ry4:0 bz2 rz4:0 bz3",
	0b01:    "7 6 6 6 near gy5 gz4 gz5 rw6:0 bz0 bz1 by4 gw6:0 by5 bz2 gy4 bw6:0 bz3 bz5 bz4 rx5:0 gy3:0 gx5:0 gz3:0 bx5:0 by3:0 ry5:0 rz5:0",
	0b00010: "11 5 4 4 near rw9:0 gw9:0 bw9:0 rx4:0 rw10 gy3:0 gx3:0 gw10 bz0 gz3:0 bx3:0 bw10 bz1 by3:0 ry4:0 bz2 rz4:0 bz3",
	0b00110: "11 4 5 4 near rw9:0 gw9:0 bw9:0 rx3:0 rw10 gz4 gy3:0 gx4:0 gw10 gz3:0 bx3:0 bw10 bz1 by3:0 ry3:0 bz0 bz2 rz3:0 gy4 bz3",
	0b01010: "11 4 4 5 near rw9:0 gw9:0 bw9:0 rx3:0 rw10 by4 gy3:0 gx3:0 gw10 bz0 gz3:0 bx4:0 bw10 by3:0 ry3:0 bz1 bz2 rz3:0 bz4 bz3",
	0b01110: "9 5 5 5 near rw8:0 by4 gw8:0 gy4 bw8:0 bz4 rx4:0 gz4 gy3:0 gx4:0 bz0 gz3:0 bx4:0 bz1 by3:0 ry4:0 bz2 rz4:0 bz3",
	0b10010: "8 6 5 5 near rw7:0 gz4 by4 gw7:0 bz2 gy4 bw7:0 bz3 bz4 rx5:0 gy3:0 gx4:0 bz0 gz3:0 bx4:0 bz1 by3:0 ry5:0 rz5:0",
	0b10110: "8 5 6 5 near rw7:0 bz0 by4 gw7:0 gy5 gy4 bw7:0 gz5 bz4 rx4:0 gz4 gy3:0 gx5:0 gz3:0 bx4:0 bz1 by3:0 ry4:0 bz2 rz4:0 bz3",
	0b11010: "8 5 5 6 near rw7:0 bz1 by4 gw7:0 by5 gy4 bw7:0 bz5 bz4 rx4:0 gz4 gy3:0 gx4:0 bz0 gz3:0 bx5:0 by3:0 ry4:0 bz2 rz4:0 bz3",
	0b11110: "6 6 6 6 whole rw5:0 gz4 bz0 bz1 by4 gw5:0 gy5 by5 bz2 gy4 bw5:0 gz5 bz3 bz5 bz4 rx5:0 gy3:0 gx5:0 gz3:0 bx5:0 by3:0 ry5:0 rz5:0",
	0b00011: "10 10 10 10 whole rw9:0 gw9:0 bw9:0 rx9:0 gx9:0 bx9:0",
	0b00111: "11 9 9 9 near rw9:0 gw9:0 bw9:0 rx8:0 rw10 gx8:0 gw10 bx8:0 bw10",
	0b01011: "12 8 8 8 near rw9:0 gw9:0 bw9:0 rx7:0 rw10:11 gx7:0 gw10:11 bx7:0 bw10:11",
	0b01111: "16 4 4 4 near rw9:0 gw9:0 bw9:0 rx3:0 rw10:15 gx3:0 gw10:15 bx3:0 bw10:15",
}

// bc6Layout is one of them, read.
type bc6Layout struct {
	whole   int
	others  [3]int
	near    bool
	subsets int
	// fields are for each bit the color, the channel and which bit of it.
	fields [][3]int
}

var bc6Modes = sync.OnceValue(func() map[int]*bc6Layout {
	layouts := make(map[int]*bc6Layout, len(bc6Layouts))
	for mode, text := range bc6Layouts {
		parts := strings.Fields(text)
		numbers := make([]int, 4)
		for index := range numbers {
			numbers[index], _ = strconv.Atoi(parts[index])
		}
		layout := &bc6Layout{whole: numbers[0], others: [3]int(numbers[1:]), near: parts[4] == "near", subsets: 1}
		if strings.Contains(text, "ry") {
			layout.subsets = 2
		}
		for _, field := range parts[5:] {
			channel, color := strings.IndexByte("rgb", field[0]), strings.IndexByte("wxyz", field[1])
			high, low, span := strings.Cut(field[2:], ":")
			if !span {
				low = high
			}
			to, _ := strconv.Atoi(high)
			from, _ := strconv.Atoi(low)
			step := 1
			if to < from {
				step = -1
			}
			for bit := from; ; bit += step {
				layout.fields = append(layout.fields, [3]int{color, channel, bit})
				if bit == to {
					break
				}
			}
		}
		layouts[mode] = layout
	}
	return layouts
})

func signExtended(value, length int) int { return value << (64 - length) >> (64 - length) }

// bc6Decode reads colors that may be below 0 when signed.
func bc6Decode(data []byte, signed bool, pixels [][4]float64) {
	r := &bcReader{binary.LittleEndian.Uint64(data), binary.LittleEndian.Uint64(data[8:])}
	number := r.next(2)
	if number > 1 {
		number |= r.next(3) << 2
	}
	layout := bc6Modes()[number]
	if layout == nil {
		for index := range 16 {
			pixels[index] = [4]float64{0, 0, 0, 1}
		}
		return
	}
	var colors [4][3]int
	for _, field := range layout.fields {
		colors[field[0]][field[1]] |= r.next(1) << field[2]
	}
	way := 0
	if layout.subsets == 2 {
		way = r.next(5)
	}
	for channel := range 3 {
		if signed {
			colors[0][channel] = signExtended(colors[0][channel], layout.whole)
		}
		for color := 1; color < 2*layout.subsets; color++ {
			value := &colors[color][channel]
			if signed || layout.near {
				*value = signExtended(*value, layout.others[channel])
			}
			if layout.near {
				*value = (*value + colors[0][channel]) & (1<<layout.whole - 1)
				if signed {
					*value = signExtended(*value, layout.whole)
				}
			}
		}
		for color := range 2 * layout.subsets {
			colors[color][channel] = bc6Whole(colors[color][channel], layout.whole, signed)
		}
	}
	subsets, first := bcSubsets(layout.subsets, way)
	length := 4
	if layout.subsets == 2 {
		length = 3
	}
	for index := range 16 {
		count := length
		if index == first[subsets[index]] {
			count--
		}
		weight := bcWeights[length][r.next(count)]
		from, to := colors[2*subsets[index]], colors[2*subsets[index]+1]
		for channel := range 3 {
			pixels[index][channel] = bc6Half(bcMixed(from[channel], to[channel], weight), signed)
		}
		pixels[index][3] = 1
	}
}

// bc6Whole spreads a value of so many bits over 16.
func bc6Whole(value, length int, signed bool) int {
	if !signed {
		switch {
		case length >= 15 || value == 0:
			return value
		case value == 1<<length-1:
			return 0xffff
		}
		return (value<<16 + 0x8000) >> length
	}
	if length >= 16 {
		return value
	}
	sign := 1
	if value < 0 {
		sign, value = -1, -value
	}
	switch {
	case value == 0:
	case value >= 1<<(length-1)-1:
		value = 0x7fff
	default:
		value = (value<<15 + 0x4000) >> (length - 1)
	}
	return sign * value
}

// bc6Half is the number that a mixed value stands for: its bits are those of a half.
func bc6Half(value int, signed bool) float64 {
	if !signed {
		return half(uint16(value * 31 >> 6))
	}
	if value < 0 {
		return math.Copysign(half(uint16(-value*31>>5)), -1)
	}
	return half(uint16(value * 31 >> 5))
}

func half(bits uint16) float64 { return float16At([]byte{byte(bits), byte(bits >> 8)}) }
