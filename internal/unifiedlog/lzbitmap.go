package unifiedlog

import E "github.com/sagernet/sing/common/exceptions"

// LZBITMAP is a compression of Apple's that iOS 27 writes the log with: eight bytes at a time come
// from a bitmap, of which a set bit takes the next byte of the literals and a clear one a byte from
// some way back. The layout follows Corellium's libzbitmap, which reads the variant "ZBM\x09" of the
// file system; the log has "ZBM\x0c", whose chunks are of half the size and which counts no
// repetitions, so that it has a thirteenth bitmap where the other one has the mark of a count
// (mandiant/macos-UnifiedLogs issue 145; iPhone18,2, iOS 27.0.1).
const (
	bitmapMagic = "ZBM"

	// The bits of the byte after the magic.
	bitmapLarge    = 1
	bitmapNoCounts = 4
	bitmapKnown    = 8

	bitmapHeader    = 6
	bitmapLiterals  = 15
	bitmapTable     = 17
	bitmapCount     = 0xf
	bitmapFirstReal = 3
)

type bitmap struct {
	bits byte
	// distance is how many bytes to read for how far back the copies are from here on.
	distance int
}

// inflateBitmap undoes LZBITMAP.
func inflateBitmap(data []byte) ([]byte, error) {
	if len(data) < 4 || string(data[:3]) != bitmapMagic {
		return nil, E.New("unifiedlog: not LZBITMAP")
	}
	flags := data[3]
	if flags&^(bitmapLarge|bitmapNoCounts) != bitmapKnown {
		return nil, E.New("unifiedlog: an unknown variant of LZBITMAP: ", flags)
	}
	most := 0x4000
	if flags&bitmapLarge != 0 {
		most = 0x8000
	}
	var out []byte
	data = data[4:]
	for {
		if len(data) < bitmapHeader {
			return out, errCutShort
		}
		packed, size := u24(data), u24(data[3:])
		if size == 0 {
			return out, nil
		}
		if packed < bitmapHeader || packed > len(data) || size > most || size > inflatedMost-len(out) {
			return out, errCutShort
		}
		if packed == size+bitmapHeader {
			out = append(out, data[bitmapHeader:packed]...)
		} else {
			var err error
			if out, err = inflateBitmaps(out, data[:packed], size, flags&bitmapNoCounts == 0); err != nil {
				return out, err
			}
		}
		data = data[packed:]
	}
}

func u24(data []byte) int { return int(data[0]) | int(data[1])<<8 | int(data[2])<<16 }

func inflateBitmaps(out, chunk []byte, size int, counted bool) ([]byte, error) {
	if len(chunk) < bitmapLiterals+bitmapTable {
		return out, errCutShort
	}
	// The literals come first, then the distances, the bitmaps that are used once, and half a byte
	// for each step: which bitmap it is. Those that are used most are in a table at the end.
	table := chunk[len(chunk)-bitmapTable:]
	chunk = chunk[:len(chunk)-bitmapTable]
	distances, once, steps := u24(chunk[6:]), u24(chunk[9:]), u24(chunk[12:])
	if distances < bitmapLiterals || once < distances || steps < once || steps > len(chunk) {
		return out, errCutShort
	}
	var bitmaps [16]bitmap
	for index := range bitmapFirstReal {
		bitmaps[index].distance = index
	}
	known := 16
	if counted {
		known = bitmapCount
	}
	for index := bitmapFirstReal; index < known; index++ {
		bit := (index - bitmapFirstReal) * 10
		value := (int(table[bit/8]) | int(table[bit/8+1])<<8) >> (bit % 8)
		bitmaps[index] = bitmap{bits: byte(value), distance: value >> 8 & 3}
		if bitmaps[index].distance == 3 {
			return out, errCutShort
		}
	}
	literals, far, singles := chunk[bitmapLiterals:distances], chunk[distances:once], chunk[once:steps]
	halves, half := chunk[steps:], 0
	step := func() (int, bool) {
		if half/2 >= len(halves) {
			return 0, false
		}
		value := int(halves[half/2]>>(half%2*4)) & 0xf
		half++
		return value, true
	}
	distance := 8
	for size > 0 {
		number, found := step()
		if !found || counted && number == bitmapCount {
			return out, errCutShort
		}
		times := 1
		if counted && size > 8 {
			next, found := step()
			if !found {
				return out, errCutShort
			}
			if next != bitmapCount {
				half--
			} else {
				for times = 4; next == bitmapCount; times += next {
					if next, found = step(); !found {
						return out, errCutShort
					}
				}
			}
		}
		for ; times > 0 && size > 0; times-- {
			one := bitmaps[number]
			if number < bitmapFirstReal {
				if len(singles) == 0 {
					return out, errCutShort
				}
				one.bits, singles = singles[0], singles[1:]
			}
			if one.distance > 0 {
				if len(far) < one.distance {
					return out, errCutShort
				}
				distance = int(far[0])
				if one.distance == 2 {
					distance |= int(far[1]) << 8
				}
				far = far[one.distance:]
			}
			for bit := 0; bit < 8 && size > 0; bit++ {
				if one.bits>>bit&1 != 0 {
					if len(literals) == 0 {
						return out, errCutShort
					}
					out, literals = append(out, literals[0]), literals[1:]
				} else {
					if distance == 0 || distance > len(out) {
						return out, errCutShort
					}
					out = append(out, out[len(out)-distance])
				}
				size--
			}
		}
	}
	return out, nil
}
