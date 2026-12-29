package unifiedlog

import (
	"encoding/binary"
	"encoding/hex"
	"path"
	"sort"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// UUID identifies a binary.
type UUID [16]byte

func (u UUID) hex() string { return strings.ToUpper(hex.EncodeToString(u[:])) }

// String writes it as tools for Apple's binaries do.
func (u UUID) String() string {
	text := u.hex()
	return text[:8] + "-" + text[8:12] + "-" + text[12:16] + "-" + text[16:20] + "-" + text[20:]
}

// IsZero tells that there is none.
func (u UUID) IsZero() bool { return u == UUID{} }

// The log keeps the texts that are the same each time a line of code logs apart from the entries, by
// binary: a file for each, and one for all of the shared cache's libraries.
const (
	textsMagic = 0x66778899
	cacheMagic = "hcsd"
)

// texts are a binary's strings, each run of them by its offset in the binary.
type texts struct {
	path   string
	ranges []textRange
	data   []byte
}

type textRange struct {
	offset, size uint64
	// at is where it is in the file.
	at uint64
	// image is the library it is of, for the shared cache.
	image int
}

// parseTexts reads the file of a binary.
func parseTexts(data []byte) (*texts, error) {
	r := reader{data: data}
	if r.u32() != textsMagic {
		return nil, E.New("unifiedlog: not a file of a binary's strings")
	}
	r.take(8)
	count := int(r.u32())
	if count > len(data)/8 {
		return nil, errCutShort
	}
	t := &texts{data: data}
	at := uint64(16 + 8*count)
	for range count {
		one := textRange{offset: uint64(r.u32()), size: uint64(r.u32()), at: at}
		at += one.size
		t.ranges = append(t.ranges, one)
	}
	if r.failed || at > uint64(len(data)) {
		return nil, errCutShort
	}
	t.path = text(data[at:])
	return t, nil
}

func (t *texts) at(offset uint64) (string, bool) {
	for _, one := range t.ranges {
		if offset >= one.offset && offset < one.offset+one.size {
			return textAt(t.data[one.at:one.at+one.size], offset-one.offset)
		}
	}
	return "", false
}

// cacheTexts are the strings of the shared cache's libraries.
type cacheTexts struct {
	ranges []textRange
	images []cacheImage
	// byText are the images in the order of where their code is.
	byText []int
	data   []byte
}

type cacheImage struct {
	uuid UUID
	path string
	// text is where the image's code begins, from the start of the cache.
	text, size uint64
}

func parseCacheTexts(data []byte) (*cacheTexts, error) {
	r := reader{data: data}
	if string(r.take(4)) != cacheMagic {
		return nil, E.New("unifiedlog: not a file of the shared cache's strings")
	}
	major := r.u16()
	r.u16()
	ranges, images := int(r.u32()), int(r.u32())
	if major != 1 && major != 2 {
		return nil, E.New("unifiedlog: the shared cache's strings are of version ", major)
	}
	if ranges > len(data)/16 || images > len(data)/28 {
		return nil, errCutShort
	}
	c := &cacheTexts{data: data}
	for range ranges {
		var one textRange
		if major == 1 {
			one.image, one.offset, one.at, one.size = int(r.u32()), uint64(r.u32()), uint64(r.u32()), uint64(r.u32())
		} else {
			one.offset, one.at, one.size, one.image = r.u64(), uint64(r.u32()), uint64(r.u32()), int(r.u64())
		}
		if one.at+one.size > uint64(len(data)) || one.image < 0 || one.image >= images {
			return nil, errCutShort
		}
		c.ranges = append(c.ranges, one)
	}
	for index := range images {
		var one cacheImage
		if major == 1 {
			one.text = uint64(r.u32())
		} else {
			one.text = r.u64()
		}
		one.size, one.uuid = uint64(r.u32()), r.uuid()
		one.path, _ = textAt(data, uint64(r.u32()))
		c.images = append(c.images, one)
		c.byText = append(c.byText, index)
	}
	if r.failed {
		return nil, errCutShort
	}
	sort.SliceStable(c.ranges, func(i, j int) bool { return c.ranges[i].offset < c.ranges[j].offset })
	sort.SliceStable(c.byText, func(i, j int) bool { return c.images[c.byText[i]].text < c.images[c.byText[j]].text })
	return c, nil
}

func (c *cacheTexts) at(offset uint64) (string, bool) {
	index := sort.Search(len(c.ranges), func(i int) bool { return c.ranges[i].offset > offset }) - 1
	if index < 0 || offset >= c.ranges[index].offset+c.ranges[index].size {
		return "", false
	}
	one := c.ranges[index]
	return textAt(c.data[one.at:one.at+one.size], offset-one.offset)
}

// image finds the library whose code an offset from the start of the cache is in.
func (c *cacheTexts) image(offset uint64) (cacheImage, bool) {
	index := sort.Search(len(c.byText), func(i int) bool { return c.images[c.byText[i]].text > offset }) - 1
	if index < 0 {
		return cacheImage{}, false
	}
	one := c.images[c.byText[index]]
	return one, offset < one.text+one.size
}

// textName and cacheName are the files of an archive that hold the texts of a binary and of a
// shared cache.
func textName(id UUID) string {
	name := id.hex()
	return path.Join(name[:2], name[2:])
}

func cacheName(id UUID) string { return path.Join("dsc", id.hex()) }

// textsOf reads the strings of a binary when they are first asked for.
func (a *Archive) textsOf(id UUID) *texts {
	a.access.Lock()
	defer a.access.Unlock()
	if known, is := a.texts[id]; is {
		return known
	}
	var found *texts
	if data, err := a.read(textName(id)); err == nil {
		found, _ = parseTexts(data)
	}
	a.texts[id] = found
	return found
}

func (a *Archive) cacheOf(id UUID) *cacheTexts {
	a.access.Lock()
	defer a.access.Unlock()
	if known, is := a.caches[id]; is {
		return known
	}
	var found *cacheTexts
	if data, err := a.read(cacheName(id)); err == nil {
		found, _ = parseCacheTexts(data)
	}
	a.caches[id] = found
	return found
}

// Clock is what a boot's clock tells of the time.
type clock struct {
	numerator, denominator uint32
	// points are where the clock and the time were read together, in order.
	points []clockPoint
}

type clockPoint struct {
	ticks uint64
	// wall is the time in nanoseconds since 1970.
	wall int64
	// zone is how many minutes west of Greenwich the device was.
	zone int32
}

const (
	bootSignature = 0xbbb0
	syncSignature = 0x7354 // "Ts"
)

// parseClocks reads a file of clock readings into clocks, by the boot they are of.
func parseClocks(data []byte, clocks map[UUID]*clock) error {
	r := reader{data: data}
	var current *clock
	for len(r.data) >= 4 {
		signature, size := binary.LittleEndian.Uint16(r.data), int(binary.LittleEndian.Uint16(r.data[2:]))
		record := reader{data: r.take(size)}
		if r.failed || size < 8 {
			return errCutShort
		}
		record.take(8)
		switch signature {
		case bootSignature:
			boot := record.uuid()
			numerator, denominator := record.u32(), record.u32()
			point := clockPoint{wall: int64(record.u64()), zone: int32(record.u32())}
			if current = clocks[boot]; current == nil {
				current = &clock{numerator: numerator, denominator: denominator}
				clocks[boot] = current
			}
			current.points = append(current.points, point)
		case syncSignature:
			point := clockPoint{ticks: record.u64(), wall: int64(record.u64()), zone: int32(record.u32())}
			if current != nil {
				current.points = append(current.points, point)
			}
		default:
			return E.New("unifiedlog: an unknown clock reading")
		}
		if record.failed {
			return errCutShort
		}
	}
	return nil
}

// at answers the time at a tick of the clock.
func (c *clock) at(ticks uint64) (nanoseconds int64, zone int32) {
	index := sort.Search(len(c.points), func(i int) bool { return c.points[i].ticks > ticks }) - 1
	var from clockPoint
	if index >= 0 {
		from = c.points[index]
	}
	return from.wall + c.nanoseconds(ticks-from.ticks), from.zone
}

func (c *clock) nanoseconds(ticks uint64) int64 {
	if c.denominator == 0 {
		return int64(ticks)
	}
	// Whole seconds apart, so that a long time does not overflow.
	whole, rest := ticks/uint64(c.denominator), ticks%uint64(c.denominator)
	return int64(whole*uint64(c.numerator) + rest*uint64(c.numerator)/uint64(c.denominator))
}
