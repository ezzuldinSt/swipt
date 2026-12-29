package unifiedlog

import (
	"encoding/binary"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

// The chunks of a trace file. The layouts are those of libyal's description, "Apple Unified Logging
// and Activity Tracing formats" (libyal/dtformats, revision 0.0.10), checked on archives of
// iPhone18,2, iOS 27.0.1.
const (
	chunkHeader     = 0x1000
	chunkFirehose   = 0x6001
	chunkOversize   = 0x6002
	chunkStateDump  = 0x6003
	chunkSimpleDump = 0x6004
	chunkCatalog    = 0x600b
	chunkSet        = 0x600d

	partBoot = 0x6102
)

// Flags of an entry.
const (
	flagActivity    = 0x0001
	flagStrings     = 0x000e
	flagUniquePID   = 0x0010
	flagLargeOffset = 0x0020
	// flagPersona is new in iOS 27: which of the persons that share a device it was done for.
	flagPersona = 0x0040
	flagPrivate = 0x0100
	// flagSubsystem is of an entry that is no activity; for those the same tells of another activity.
	flagSubsystem = 0x0200
	flagRules     = 0x0400
	flagOversize  = 0x0800
	flagBacktrace = 0x1000
	flagName      = 0x8000

	stringsOfMain       = 0x0002
	stringsOfCache      = 0x0004
	stringsAbsolute     = 0x0008
	stringsByUUID       = 0x000a
	stringsOfLargeCache = 0x000c

	// refIsDynamic, in a reference to a format, tells that the format was no constant: it is "%s".
	refIsDynamic = 0x80000000

	noPrivateData = 0x1000
	activityMask  = 1<<56 - 1
)

// file is a trace file as it is read.
type file struct {
	archive *Archive
	boot    UUID
	clock   *clock
	catalog *catalog
	// began is when the file was begun.
	began time.Time
	// contents are the texts that were too long for their entries.
	contents map[oversized]content
	// sets counts the chunk sets since the catalog.
	sets int
}

// owner is who logged: a process of a boot.
type owner struct {
	first  uint64
	second uint32
}

type catalog struct {
	uuids     []UUID
	processes map[owner]*process
	spans     []span
}

// span is from when to when a chunk set is.
type span struct{ from, to uint64 }

type process struct {
	pid, euid  uint32
	main       UUID
	cache      UUID
	images     []loadedImage
	subsystems map[uint16][2]string
}

// loadedImage is a binary that the process had loaded elsewhere than in the shared cache.
type loadedImage struct {
	uuid UUID
	base uint64
	size uint64
}

// eachChunk goes through chunks that follow each other.
func eachChunk(data []byte, take func(tag uint32, data []byte) error) error {
	for len(data) >= 16 {
		tag, size := binary.LittleEndian.Uint32(data), binary.LittleEndian.Uint64(data[8:])
		if tag == 0 && size == 0 {
			return nil
		}
		if size > uint64(len(data)-16) {
			return errCutShort
		}
		if err := take(tag, data[16:16+size]); err != nil {
			return err
		}
		next := (16 + size + 7) &^ 7
		if next >= uint64(len(data)) {
			return nil
		}
		data = data[next:]
	}
	return nil
}

// walk reads a trace file and gives out its chunks of entries, those of chunk sets included.
func (f *file) walk(data []byte, wanted func(span) bool, take func(tag uint32, data []byte) error) error {
	return eachChunk(data, func(tag uint32, chunk []byte) error {
		switch tag {
		case chunkHeader:
			return f.header(chunk)
		case chunkCatalog:
			f.sets = 0
			var err error
			f.catalog, err = parseCatalog(chunk)
			if own := f.clock; err == nil && len(f.catalog.spans) > 0 && own != nil && len(own.points) == 1 && own.points[0].ticks == 0 && f.archive.clocks[f.boot] == nil {
				own.points[0].ticks = f.catalog.spans[0].from
			}
			return err
		case chunkSet:
			index := f.sets
			f.sets++
			if f.catalog != nil && index < len(f.catalog.spans) && !wanted(f.catalog.spans[index]) {
				return nil
			}
			inner, err := inflate(chunk)
			if err != nil && len(inner) == 0 {
				return err
			}
			return eachChunk(inner, take)
		}
		return take(tag, chunk)
	})
}

func (f *file) header(data []byte) error {
	r := reader{data: data}
	own := &clock{numerator: r.u32(), denominator: r.u32()}
	// When the file was begun is told by two clocks, but the first one stands still as the device
	// sleeps, and those of the entries do not.
	r.take(8)
	seconds := int32(r.u32())
	r.take(4)
	f.began = time.Unix(int64(seconds), int64(r.u32())*int64(time.Microsecond))
	zone := int32(r.u32())
	r.take(8)
	for len(r.data) >= 8 && !r.failed {
		tag, size := r.u32(), int(r.u32())
		part := reader{data: r.take(size)}
		if tag == partBoot {
			f.boot = part.uuid()
		}
	}
	if r.failed {
		return errCutShort
	}
	// Without readings of the boot's clock, the time the file was begun has to do for its first entry.
	own.points = []clockPoint{{wall: f.began.UnixNano(), zone: zone}}
	if f.clock = f.archive.clocks[f.boot]; f.clock == nil {
		f.clock = own
	}
	return nil
}

func parseCatalog(data []byte) (*catalog, error) {
	r := reader{data: data}
	namesAt, processesAt, processCount := int(r.u16()), int(r.u16()), int(r.u16())
	spansAt, spanCount := int(r.u16()), int(r.u16())
	r.take(6 + 8)
	rest := r.data
	if r.failed || namesAt > processesAt || processesAt > spansAt || spansAt > len(rest) {
		return nil, errCutShort
	}
	c := &catalog{processes: make(map[owner]*process, processCount)}
	for at := 0; at+16 <= namesAt; at += 16 {
		c.uuids = append(c.uuids, UUID(rest[at:at+16]))
	}
	uuid := func(index uint16) UUID {
		if int(index) < len(c.uuids) {
			return c.uuids[index]
		}
		return UUID{}
	}
	names := rest[namesAt:processesAt]
	r = reader{data: rest[processesAt:]}
	whole := len(r.data)
	for range processCount {
		r.take(4)
		one := &process{main: uuid(r.u16()), cache: uuid(r.u16()), subsystems: make(map[uint16][2]string)}
		who := owner{r.u64(), r.u32()}
		one.pid, one.euid = r.u32(), r.u32()
		r.take(4)
		images := int(r.u32())
		r.take(4)
		if images > len(r.data)/16 {
			return nil, errCutShort
		}
		for range images {
			image := loadedImage{size: uint64(r.u32())}
			r.take(4)
			image.uuid = uuid(r.u16())
			image.base = uint64(r.u32())
			image.base |= uint64(r.u16()) << 32
			one.images = append(one.images, image)
		}
		subsystems := int(r.u32())
		r.take(4)
		if subsystems > len(r.data)/6 {
			return nil, errCutShort
		}
		for range subsystems {
			id := r.u16()
			subsystem, _ := textAt(names, uint64(r.u16()))
			category, _ := textAt(names, uint64(r.u16()))
			one.subsystems[id] = [2]string{subsystem, category}
		}
		if used := (whole - len(r.data)) & 7; used != 0 && len(r.data) > 0 {
			r.take(min(8-used, len(r.data)))
		}
		if r.failed {
			return nil, errCutShort
		}
		c.processes[who] = one
	}
	r = reader{data: rest[spansAt:]}
	for range spanCount {
		one := span{r.u64(), r.u64()}
		r.take(8)
		indexes := int(r.u32())
		r.take(2 * indexes)
		strings := int(r.u32())
		r.take(2 * strings)
		if used := (len(rest) - spansAt - len(r.data)) & 7; used != 0 && len(r.data) > 0 {
			r.take(min(8-used, len(r.data)))
		}
		if r.failed {
			// They only save time.
			c.spans = nil
			break
		}
		c.spans = append(c.spans, one)
	}
	return c, nil
}

// raw is an entry before its strings are looked up.
type raw struct {
	Entry
	owner   owner
	process *process
	flags   uint16
	ticks   uint64
	// format and name refer to strings, and pc to the code, from the start of what the flags tell.
	format, name uint64
	dynamic      bool
	pc           uint64
	// whole tells that the text is there already.
	whole     bool
	image     UUID
	subsystem uint16
	oversize  uint32
	items     []item
}

// firehose gives out the entries of a chunk that a process wrote.
func (f *file) firehose(chunk []byte, take func(*raw) bool) (more bool, err error) {
	r := reader{data: chunk}
	who := owner{r.u64(), r.u32()}
	r.take(4)
	size, privateFrom := int(r.u16()), int(r.u16())
	r.take(4)
	base := r.u64()
	if r.failed || size < 16 || size-16 > len(r.data) {
		return true, errCutShort
	}
	points, private := r.data[:size-16], []byte(nil)
	if privateFrom < noPrivateData {
		if length := noPrivateData - privateFrom; length <= len(r.data)-(size-16) {
			private = r.data[len(r.data)-length:]
		}
	}
	var by *process
	if f.catalog != nil {
		by = f.catalog.processes[who]
	}
	for len(points) >= 24 {
		p := reader{data: points}
		one := &raw{owner: who, process: by}
		kind, level := p.u8(), p.u8()
		one.flags = p.u16()
		reference := p.u32()
		one.Thread = p.u64()
		delta := uint64(p.u32())
		delta |= uint64(p.u16()) << 32
		body := p.take(int(p.u16()))
		if p.failed {
			return true, errCutShort
		}
		used := (len(points) - len(p.data) + 7) &^ 7
		points = points[min(used, len(points)):]
		if kind == 0 {
			continue
		}
		one.ticks = base + delta
		one.Kind, one.Level = Kind(kind), Level(level)
		if err := one.body(body, reference, private, privateFrom); err != nil {
			continue
		}
		if !take(one) {
			return false, nil
		}
	}
	return true, nil
}

// body reads what an entry says, which depends on what kind it is and on its flags.
func (o *raw) body(data []byte, reference uint32, private []byte, privateFrom int) error {
	r := reader{data: data}
	switch o.Kind {
	case KindLoss:
		r.take(16)
		o.Lost = r.u64()
		return r.err()
	case KindActivity:
		if o.Level != activitySwitched {
			o.Activity = r.u64() & activityMask
		}
		if o.flags&flagUniquePID != 0 {
			r.take(8)
		}
		if o.flags&flagActivity != 0 {
			o.Parent = r.u64() & activityMask
		}
		if o.flags&flagPersona != 0 {
			r.take(4)
		}
		if o.flags&flagSubsystem != 0 {
			o.Parent = r.u64() & activityMask
		}
		o.place(&r, reference)
		return r.err()
	case KindTrace:
		o.place(&r, reference)
		values := r.data
		if len(values) == 0 {
			return r.err()
		}
		// The values come first, then their sizes and how many there are.
		count := int(values[len(values)-1])
		values = values[:len(values)-1]
		if count > len(values) {
			return errCutShort
		}
		sizes := values[len(values)-count:]
		for _, size := range sizes {
			if int(size) > len(values)-count {
				return errCutShort
			}
			o.items = append(o.items, item{data: values[:size]})
			values = values[size:]
		}
		return r.err()
	case KindLog, KindSignpost:
	default:
		return E.New("unifiedlog: an entry of kind ", uint8(o.Kind))
	}
	if o.flags&flagActivity != 0 {
		o.Activity = r.u64() & activityMask
	}
	if o.flags&flagPersona != 0 {
		r.take(4)
	}
	if o.flags&flagPrivate != 0 {
		from, size := int(r.u16()), int(r.u16())
		if from -= privateFrom; from >= 0 && from+size <= len(private) {
			private = private[from : from+size]
		} else {
			private = nil
		}
	} else {
		private = nil
	}
	o.place(&r, reference)
	if o.flags&flagSubsystem != 0 {
		o.subsystem = r.u16()
	}
	if o.Kind == KindSignpost {
		o.Signpost.ID = r.u64()
	}
	if o.flags&flagRules != 0 {
		r.take(1)
	}
	if o.flags&flagOversize != 0 {
		o.oversize = r.u32()
	}
	if o.Kind == KindSignpost && o.flags&flagName != 0 {
		name := uint64(r.u32())
		if o.flags&flagLargeOffset != 0 {
			name = uint64(r.u16())<<31 | name&(refIsDynamic-1)
		}
		o.name = name
	}
	if o.flags&flagOversize != 0 || r.failed {
		return r.err()
	}
	var backtrace []Frame
	o.items, backtrace = items(&r, private, o.flags&flagBacktrace != 0)
	o.Backtrace = backtrace
	return r.err()
}

func (r *reader) err() error {
	if r.failed {
		return errCutShort
	}
	return nil
}

// place reads where the code is that logged, and with it where its format is. Both are 32 bits in an
// entry, of which the format's highest has another meaning; what is beyond them is told apart, in
// steps of 2 GB.
func (o *raw) place(r *reader, reference uint32) {
	low, steps := uint64(r.u32()), uint64(0)
	if o.flags&flagLargeOffset != 0 {
		steps = uint64(r.u16())
	}
	switch o.flags & flagStrings {
	case stringsAbsolute:
		low |= uint64(r.u16()) << 32
	case stringsByUUID:
		o.image = r.uuid()
	case stringsOfLargeCache:
		steps = uint64(r.u16())
	}
	o.dynamic = reference&refIsDynamic != 0
	o.format = steps<<31 | uint64(reference&(refIsDynamic-1))
	o.pc = steps>>1<<32 | low
}

// oversized is an entry's content that was too long for a firehose chunk.
type oversized struct {
	owner
	boot      UUID
	reference uint32
}

func (f *file) oversize(chunk []byte) (key oversized, data []byte, private int, err error) {
	r := reader{data: chunk}
	key.boot = f.boot
	key.first, key.second = r.u64(), r.u32()
	r.take(4 + 8)
	key.reference = r.u32()
	public, private := int(r.u16()), int(r.u16())
	if r.failed || public+private > len(r.data) {
		return key, nil, 0, errCutShort
	}
	return key, r.data[:public+private], private, nil
}

// simple reads an entry whose text is stored with it, as the kernel's early ones are.
func (f *file) simple(chunk []byte) (*raw, error) {
	r := reader{data: chunk}
	one := &raw{owner: owner{r.u64(), r.u32()}}
	r.take(1)
	one.Kind, one.Level = KindLog, Level(r.u8())
	r.take(2)
	one.ticks, one.Thread = r.u64(), r.u64()
	one.ImageOffset, one.ImageUUID = r.u64(), r.uuid()
	r.take(16 + 4)
	subsystem, message := int(r.u32()), int(r.u32())
	one.Subsystem, one.Message = text(r.take(subsystem)), text(r.take(message))
	one.whole = true
	if f.catalog != nil {
		one.process = f.catalog.processes[one.owner]
	}
	return one, r.err()
}

// state reads what a process told of its state as the archive was made.
func (f *file) state(chunk []byte) (*raw, error) {
	r := reader{data: chunk}
	one := &raw{owner: owner{r.u64(), r.u32()}}
	r.take(4)
	one.Kind, one.whole = KindState, true
	one.ticks, one.Activity = r.u64(), r.u64()&activityMask
	one.ImageUUID = r.uuid()
	kind, size := r.u32(), int(r.u32())
	library, decoder := text(r.take(64)), text(r.take(64))
	title := text(r.take(64))
	data := r.take(size)
	one.Message = title + stateText(kind, library, decoder, data)
	if f.catalog != nil {
		one.process = f.catalog.processes[one.owner]
	}
	return one, r.err()
}
