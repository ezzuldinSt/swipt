package gputrace

import (
	"encoding/binary"
	"image"
	"math/bits"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// PVRTC holds 4 × 4 pixels in 8 bytes, or 8 × 4 (Khronos Data Format Specification 1.4, chapter
// "PVRTC Compressed Texture Image Formats"). Each block has two colors, and a pixel's own two are
// mixed of those of the four blocks whose centers are around it; how much there is of each of the
// two is told for the pixel itself. The picture goes on at its other side where it ends.

// pvrtc is such a texture, with its blocks row by row.
type pvrtc struct {
	// across and down are how many blocks there are, and width how many pixels one has.
	across, down, width int
	blocks              []pvrtcBlock
}

type pvrtcBlock struct {
	// colors are red, green, blue of 5 bits and an alpha of 4.
	colors [2][4]int
	// shares are for each pixel how many eighths there are of the second color, -1 where that is
	// told by its neighbors: by all of them (1), by those beside it (2) or above and below (3).
	shares [32]int
	apart  int
	// clear tells for each pixel that it is transparent.
	clear [32]bool
}

// pvrtcOrder is a block's place among all: the bits of its row and its column take turns, the
// row's first, for as long as both have some.
func pvrtcOrder(column, row, across, down int) int {
	shared := bits.TrailingZeros(uint(min(across, down)))
	place := 0
	for bit := range shared {
		place |= (row>>bit&1)<<(2*bit) | (column>>bit&1)<<(2*bit+1)
	}
	return place | max(column>>shared, row>>shared)<<(2*shared)
}

func pvrtcColors(word uint32) (colors [2][4]int) {
	if word>>31 == 1 {
		colors[1] = [4]int{int(word >> 26 & 31), int(word >> 21 & 31), int(word >> 16 & 31), 15}
	} else {
		colors[1] = [4]int{replicated(int(word>>24&15), 4, 5), replicated(int(word>>20&15), 4, 5), replicated(int(word>>16&15), 4, 5), int(word >> 28 & 7 << 1)}
	}
	if word>>15&1 == 1 {
		colors[0] = [4]int{int(word >> 10 & 31), int(word >> 5 & 31), replicated(int(word>>1&15), 4, 5), 15}
	} else {
		colors[0] = [4]int{replicated(int(word>>8&15), 4, 5), replicated(int(word>>4&15), 4, 5), replicated(int(word>>1&7), 3, 5), int(word >> 12 & 7 << 1)}
	}
	return colors
}

var pvrtcShares = [4]int{0, 3, 5, 8}

func pvrtcRead(data []byte, width int) pvrtcBlock {
	marks, word := binary.LittleEndian.Uint32(data), binary.LittleEndian.Uint32(data[4:])
	block := pvrtcBlock{colors: pvrtcColors(word)}
	other := word&1 == 1
	if width == 4 {
		for index := range 16 {
			mark := marks >> (2 * index) & 3
			block.shares[index] = pvrtcShares[mark]
			if other && (mark == 1 || mark == 2) {
				block.shares[index], block.clear[index] = 4, mark == 2
			}
		}
		return block
	}
	if !other {
		for index := range 32 {
			block.shares[index] = int(marks >> index & 1 * 8)
		}
		return block
	}
	// Every other pixel is told. Two of them have only one bit, as the other says how the rest is.
	block.apart = 1
	if marks&1 == 1 {
		block.apart = 2 + int(marks>>20&1)
		marks = marks&^(1<<20) | marks>>21&1<<20
	}
	marks = marks&^1 | marks>>1&1
	for index := range 32 {
		if (index%8^index/8)&1 == 1 {
			block.shares[index] = -1
			continue
		}
		block.shares[index] = pvrtcShares[marks&3]
		marks >>= 2
	}
	return block
}

// share is how many eighths a pixel has of the second color.
func (p *pvrtc) share(x, y int) (eighths int, clear bool) {
	x, y = x&(p.across*p.width-1), y&(p.down*4-1)
	block := &p.blocks[y/4*p.across+x/p.width]
	index := y%4*p.width + x%p.width
	if told := block.shares[index]; told >= 0 {
		return told, block.clear[index]
	}
	near := func(x, y int) int {
		told, _ := p.share(x, y)
		return told
	}
	switch block.apart {
	case 2:
		return (near(x-1, y) + near(x+1, y) + 1) / 2, false
	case 3:
		return (near(x, y-1) + near(x, y+1) + 1) / 2, false
	}
	return (near(x-1, y) + near(x+1, y) + near(x, y-1) + near(x, y+1) + 2) / 4, false
}

func (p *pvrtc) pixel(x, y int) [4]float64 {
	// The block whose center is before the pixel, and how far the pixel is from there.
	left, above := x-p.width/2, y-2
	right, below := left&(p.width-1), above&3
	left, above = left>>bits.TrailingZeros(uint(p.width)), above>>2
	block := func(across, down int) *pvrtcBlock {
		return &p.blocks[(above+down)&(p.down-1)*p.across+(left+across)&(p.across-1)]
	}
	near := [4]*pvrtcBlock{block(0, 0), block(1, 0), block(0, 1), block(1, 1)}
	parts := [4]int{(p.width - right) * (4 - below), right * (4 - below), (p.width - right) * below, right * below}
	share, clear := p.share(x, y)
	var pixel [4]float64
	wide := p.width / 8
	for channel := range pixel {
		var mixed [2]int
		for which := range mixed {
			for index, part := range parts {
				mixed[which] += near[index].colors[which][channel] * part
			}
			if channel < 3 {
				mixed[which] = mixed[which]>>(1+wide) + mixed[which]>>(6+wide)
			} else {
				mixed[which] = mixed[which]>>wide + mixed[which]>>(4+wide)
			}
		}
		pixel[channel] = float64((mixed[0]*(8-share)+mixed[1]*share)>>3) / 255
	}
	if clear {
		pixel[3] = 0
	}
	return pixel
}

// pvrtcOf takes a texture's bytes. Metal has them in the order of pvrtcOrder.
func pvrtcOf(data []byte, format string, width, height int) (*pvrtc, error) {
	if bits.OnesCount(uint(width)) != 1 || bits.OnesCount(uint(height)) != 1 {
		return nil, E.New("a texture of the format ", format, " is ", width, " × ", height, ", and not of powers of two")
	}
	p := &pvrtc{width: 4}
	if strings.Contains(format, "2BPP") {
		p.width = 8
	}
	p.across, p.down = max(width/p.width, 2), max(height/4, 2)
	if len(data) < p.across*p.down*8 {
		return nil, E.New("the texture's contents are cut short")
	}
	p.blocks = make([]pvrtcBlock, p.across*p.down)
	for index := range p.blocks {
		at := pvrtcOrder(index%p.across, index/p.across, p.across, p.down)
		p.blocks[index] = pvrtcRead(data[8*at:], p.width)
	}
	return p, nil
}

func pictureOfPVRTC(data []byte, format string, width, height int) (image.Image, error) {
	p, err := pvrtcOf(data, format, width, height)
	if err != nil {
		return nil, err
	}
	opaque := strings.HasPrefix(format, "PVRTC_RGB_")
	picture := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			pixel := p.pixel(x, y)
			if opaque {
				pixel[3] = 1
			}
			picture.SetNRGBA(x, y, shown(pixel))
		}
	}
	return picture, nil
}
