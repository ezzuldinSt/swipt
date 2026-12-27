package symbols

import (
	"debug/dwarf"
	"encoding/binary"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"

	E "github.com/sagernet/sing/common/exceptions"
)

// This file reads the variables of a function from its debug information: which
// parameters and variables are in scope at an address, where each one is while the
// function runs, and what its type is, so a value read from a stopped process can be
// shown as its source would write it.

// variableData is what reading variables keeps of a binary's debug information: the
// sections debug/dwarf does not read for it, and the units and types read so far.
type variableData struct {
	// info, loc, loclists and addr are the sections .debug_info, .debug_loc,
	// .debug_loclists and .debug_addr.
	info, loc, loclists, addr []byte

	access sync.Mutex
	units  []debugUnit
	parsed bool
	types  map[dwarf.Offset]*Type
}

// debugUnit is a unit of the debug information: the entries from offset to end, the DWARF
// version that wrote them, and what its first entry tells of the unit as a whole.
type debugUnit struct {
	offset, end dwarf.Offset
	// root is the unit's first entry, after its header.
	root        dwarf.Offset
	version     int
	addressSize int
	offsetSize  int
	read        bool
	// base is the address the unit's location lists count from.
	base uint64
	// addrBase and loclistsBase are where the unit's part of .debug_addr and of
	// .debug_loclists starts (DWARF 5, DW_AT_addr_base and DW_AT_loclists_base).
	addrBase, loclistsBase int64
	language               int64
}

// Unit types of a DWARF 5 unit header whose header is longer than a compile unit's
// (DWARF 5, 7.5.1).
const (
	unitType         = 0x02
	unitSkeleton     = 0x04
	unitSplitCompile = 0x05
	unitSplitType    = 0x06
)

// Languages a unit or a type names (DW_LANG_*), and the attribute Apple's compilers mark a
// type of the Objective-C or the Swift runtime with (DW_AT_APPLE_runtime_class, llvm's
// Dwarf.def).
const (
	languageC89          = 0x01
	languageC            = 0x02
	languageC99          = 0x0c
	languageObjC         = 0x10
	languageObjCPlusPlus = 0x11
	languageC11          = 0x1d
	languageSwift        = 0x1e
	languageC17          = 0x2c

	attrAppleRuntimeClass = dwarf.Attr(0x3fe6)
)

// How a base type's bytes are read (DW_ATE_*).
const (
	encodingAddress      = 0x01
	encodingBoolean      = 0x02
	encodingFloat        = 0x04
	encodingSigned       = 0x05
	encodingSignedChar   = 0x06
	encodingUnsigned     = 0x07
	encodingUnsignedChar = 0x08
	encodingUTF          = 0x10
)

// The kinds of entry of a location list of DWARF 5 (DW_LLE_*, DWARF 5, 7.7.3).
const (
	locationListEnd      = 0x00
	locationBaseAddressX = 0x01
	locationStartXEndX   = 0x02
	locationStartXLength = 0x03
	locationOffsetPair   = 0x04
	locationDefault      = 0x05
	locationBaseAddress  = 0x06
	locationStartEnd     = 0x07
	locationStartLength  = 0x08
)

const (
	pointerSize = 8
	// defaultAddressBase is where the first unit's addresses start in .debug_addr, after
	// the section's header, for a unit that does not say.
	defaultAddressBase = 8
	// scopeDepth bounds how deep blocks are followed, which is deep in Swift, where every
	// `let` opens a block; membersRead how many members of a struct and values of an
	// enumeration are kept.
	scopeDepth  = 4096
	membersRead = 256
	// valueLimit is the most bytes read of one variable.
	valueLimit = 4096
	// A value is shown down to structDepth structs inside each other, with at most
	// memberLimit members of a struct, elementLimit elements of an array, textLimit bytes
	// of a text and bytesShown bytes of a value no type reads.
	structDepth  = 3
	memberLimit  = 32
	elementLimit = 32
	textLimit    = 256
	bytesShown   = 32
	// devicePage is the size of a page of the device's memory.
	devicePage = 0x4000
)

// The layout of a Swift String on a 64-bit machine (swift/stdlib/public/core/
// StringObject.swift): its size, the marks in the top byte of its second word, and the
// masks and the bias of a large one. An Array is a reference to its storage, an object
// whose count follows its two words of header and whose elements follow two words more
// (ContiguousArrayBuffer.swift, SwiftShims' GlobalObjects.h).
const (
	swiftStringSize        = 16
	swiftSmallString       = 0x20
	swiftForeignString     = 0x10
	swiftBridgedString     = 0x40
	swiftStringCountMask   = 0x0000ffffffffffff
	swiftStringAddressMask = 0x0fffffffffffffff
	swiftStringBias        = 32
	swiftArrayCount        = 16
	swiftArrayElements     = 32
	swiftStringLinkage     = "$sSSD"
)

// unitsLocked reads the headers of the units in .debug_info (DWARF 5, 7.5.1.1; DWARF 4, 7.5.1.1).
func (d *Debug) unitsLocked() []debugUnit {
	if d.vars.parsed {
		return d.vars.units
	}
	d.vars.parsed = true
	info := d.vars.info
	for at := 0; at+11 <= len(info); {
		length, offsetSize, header := uint64(binary.LittleEndian.Uint32(info[at:])), 4, 4
		if length == 0xffffffff {
			if at+23 > len(info) {
				break
			}
			length, offsetSize, header = binary.LittleEndian.Uint64(info[at+4:]), 8, 12
		}
		end := uint64(at+header) + length
		if end > uint64(len(info)) || end < uint64(at+header+4+offsetSize) {
			break
		}
		unit := debugUnit{offset: dwarf.Offset(at), end: dwarf.Offset(end), offsetSize: offsetSize}
		unit.version = int(binary.LittleEndian.Uint16(info[at+header:]))
		next := at + header + 2
		if unit.version >= 5 {
			kind := info[next]
			unit.addressSize = int(info[next+1])
			next += 2 + offsetSize
			switch kind {
			case unitSkeleton, unitSplitCompile:
				next += 8
			case unitType, unitSplitType:
				next += 8 + offsetSize
			}
		} else {
			next += offsetSize
			unit.addressSize = int(info[next])
			next++
		}
		unit.root = dwarf.Offset(next)
		d.vars.units = append(d.vars.units, unit)
		at = int(end)
	}
	return d.vars.units
}

// unitOfLocked finds the unit an entry is in, with what the unit's first entry tells.
func (d *Debug) unitOfLocked(offset dwarf.Offset) *debugUnit {
	units := d.unitsLocked()
	index := sort.Search(len(units), func(i int) bool { return units[i].end > offset })
	if index == len(units) || units[index].offset > offset {
		return nil
	}
	unit := &d.vars.units[index]
	if !unit.read {
		unit.read = true
		if entry := d.entryAt(unit.root); entry != nil {
			unit.base, _ = entry.Val(dwarf.AttrLowpc).(uint64)
			unit.addrBase, _ = entry.Val(dwarf.AttrAddrBase).(int64)
			unit.loclistsBase, _ = entry.Val(dwarf.AttrLoclistsBase).(int64)
			unit.language, _ = entry.Val(dwarf.AttrLanguage).(int64)
		}
	}
	return unit
}

// entryAt reads the entry at an offset, nil when there is none.
func (d *Debug) entryAt(offset dwarf.Offset) *dwarf.Entry {
	reader := d.data.Reader()
	reader.Seek(offset)
	entry, err := reader.Next()
	if err != nil {
		return nil
	}
	return entry
}

// Variable is a parameter or a local variable of a function as its debug information
// describes it: its name, its type, and where it is while the function runs.
type Variable struct {
	Name string
	// Parameter tells a parameter of the function from a variable declared in it.
	Parameter bool
	// Artificial marks one the compiler added, as self and _cmd of an Objective-C method.
	Artificial bool
	// Line is the source line that declares it, 0 when the debug information tells none.
	Line int
	// Type is its type, nil when the debug information tells none.
	Type *Type

	// expression is its location where one holds for the whole scope, and ranges its
	// location list, each expression with the addresses it holds at. constant is the value
	// of one the compiler replaced with its value.
	expression []byte
	ranges     []locationRange
	constant   []byte
}

// locationRange is an entry of a location list: an expression and the addresses of the
// function it holds at.
type locationRange struct {
	low, high  uint64
	expression []byte
	// always marks a default location, which holds wherever no other entry does.
	always bool
}

// FrameBase is how a function finds its frame base, which the locations of most of its
// variables count from.
type FrameBase struct {
	// Function is the function's name.
	Function   string
	expression []byte
}

// Variables lists the parameters and the variables in scope at an address of a function:
// the function's own, then those of each block and of each inlined call the address is in,
// parameters first. The address is the one the binary's file asks for.
func (d *Debug) Variables(address uint64) ([]Variable, FrameBase, error) {
	function, found := d.function(address)
	if !found {
		return nil, FrameBase{}, E.New("the debug information has no function at this address")
	}
	d.vars.access.Lock()
	defer d.vars.access.Unlock()
	unit := d.unitOfLocked(function.offset)
	reader := d.data.Reader()
	reader.Seek(function.offset)
	entry, err := reader.Next()
	if err != nil {
		return nil, FrameBase{}, E.Cause(err, "read the debug information of ", function.name)
	}
	if entry == nil || entry.Tag != dwarf.TagSubprogram {
		return nil, FrameBase{}, E.New("the debug information of ", function.name, " is not a function's")
	}
	base := FrameBase{Function: function.name}
	if base.Function == "" {
		base.Function = function.linkage
	}
	base.expression, _ = entry.Val(dwarf.AttrFrameBase).([]byte)
	var variables []Variable
	if entry.Children {
		if err = d.scopeLocked(reader, unit, address, &variables, 0); err != nil {
			return nil, FrameBase{}, E.Cause(err, "read the variables of ", base.Function)
		}
	}
	sort.SliceStable(variables, func(i, j int) bool { return variables[i].Parameter && !variables[j].Parameter })
	return variables, base, nil
}

// scopeLocked reads the children of a function, a block or an inlined call, up to the null
// entry that ends them: its variables, and the blocks and inlined calls that hold the address.
func (d *Debug) scopeLocked(reader *dwarf.Reader, unit *debugUnit, address uint64, out *[]Variable, depth int) error {
	for {
		entry, err := reader.Next()
		if err != nil {
			return err
		}
		if entry == nil || entry.Tag == 0 {
			return nil
		}
		switch entry.Tag {
		case dwarf.TagFormalParameter, dwarf.TagVariable:
			if variable, named := d.variableLocked(entry, unit); named {
				*out = append(*out, variable)
			}
			reader.SkipChildren()
		case dwarf.TagLexDwarfBlock, dwarf.TagInlinedSubroutine:
			if !entry.Children {
				continue
			}
			if depth >= scopeDepth || !d.covers(entry, address) {
				reader.SkipChildren()
				continue
			}
			if err = d.scopeLocked(reader, unit, address, out, depth+1); err != nil {
				return err
			}
		default:
			reader.SkipChildren()
		}
	}
}

// covers tells whether an address is in the ranges of a block or an inlined call.
func (d *Debug) covers(entry *dwarf.Entry, address uint64) bool {
	ranges, err := d.data.Ranges(entry)
	if err != nil {
		return false
	}
	for _, span := range ranges {
		if address >= span[0] && address < span[1] {
			return true
		}
	}
	return false
}

// variableLocked reads a parameter's or a variable's entry. One of an inlined call names
// the entry of the function's abstract instance, which holds its name and its type.
func (d *Debug) variableLocked(entry *dwarf.Entry, unit *debugUnit) (Variable, bool) {
	described := entry
	if origin, inlined := entry.Val(dwarf.AttrAbstractOrigin).(dwarf.Offset); inlined {
		if abstract := d.entryAt(origin); abstract != nil {
			described = abstract
		}
	}
	value := func(attribute dwarf.Attr) any {
		if found := entry.Val(attribute); found != nil {
			return found
		}
		return described.Val(attribute)
	}
	variable := Variable{Parameter: entry.Tag == dwarf.TagFormalParameter}
	variable.Name, _ = value(dwarf.AttrName).(string)
	if variable.Name == "" {
		return Variable{}, false
	}
	variable.Artificial, _ = value(dwarf.AttrArtificial).(bool)
	if line, declared := value(dwarf.AttrDeclLine).(int64); declared {
		variable.Line = int(line)
	}
	if offset, typed := value(dwarf.AttrType).(dwarf.Offset); typed {
		variable.Type = d.typeAtLocked(offset)
	}
	switch location := entry.Val(dwarf.AttrLocation).(type) {
	case []byte:
		variable.expression = location
	case int64:
		variable.ranges = d.locationList(unit, location, false)
	case uint64:
		variable.ranges = d.locationList(unit, int64(location), true)
	default:
		switch constant := entry.Val(dwarf.AttrConstValue).(type) {
		case int64:
			variable.constant = binary.LittleEndian.AppendUint64(nil, uint64(constant))
		case []byte:
			variable.constant = constant
		case string:
			variable.constant = append([]byte(constant), 0)
		}
	}
	return variable, true
}

// expressionAt answers the expression that locates the variable at an address of its
// function; false when it has no location there, as one that is optimized away.
func (v *Variable) expressionAt(address uint64) ([]byte, bool) {
	if v.ranges == nil {
		return v.expression, len(v.expression) > 0
	}
	var fallback []byte
	for _, span := range v.ranges {
		if span.always {
			fallback = span.expression
		} else if address >= span.low && address < span.high {
			return span.expression, true
		}
	}
	return fallback, fallback != nil
}

// address reads an address of the unit's size from a section.
func (u *debugUnit) address(data []byte, at int) (uint64, int, bool) {
	size := u.addressSize
	if size != 4 {
		size = 8
	}
	if at < 0 || at+size > len(data) {
		return 0, at, false
	}
	if size == 4 {
		return uint64(binary.LittleEndian.Uint32(data[at:])), at + 4, true
	}
	return binary.LittleEndian.Uint64(data[at:]), at + 8, true
}

// indexedAddress reads an address of .debug_addr by its index in the unit's part of it.
func (d *Debug) indexedAddress(unit *debugUnit, index uint64) (uint64, bool) {
	base := unit.addrBase
	if base == 0 {
		// The first unit's addresses follow the section's header.
		base = defaultAddressBase
	}
	size := uint64(unit.addressSize)
	if size != 4 {
		size = 8
	}
	value, _, ok := unit.address(d.vars.addr, int(uint64(base)+index*size))
	return value, ok
}

// locationList reads a location list: of .debug_loc for a unit of DWARF 4 or older, where
// offset is the list's place in the section, and of .debug_loclists for DWARF 5, where it
// is that or, with indexed, the list's number in the unit's table of offsets (DWARF 4, 2.6.2
// and 7.7.3; DWARF 5, 2.6.2 and 7.29). A list that cannot be read ends where it breaks; a
// variable with an empty one has no location anywhere.
func (d *Debug) locationList(unit *debugUnit, offset int64, indexed bool) []locationRange {
	ranges := []locationRange{}
	if unit == nil || offset < 0 {
		return ranges
	}
	if unit.version < 5 {
		return d.oldLocationList(unit, int(offset), ranges)
	}
	data := d.vars.loclists
	at := int(offset)
	if indexed {
		entry := int(unit.loclistsBase) + int(offset)*unit.offsetSize
		if entry < 0 || entry+unit.offsetSize > len(data) {
			return ranges
		}
		// The table's offsets count from the table itself.
		if unit.offsetSize == 8 {
			at = int(unit.loclistsBase) + int(binary.LittleEndian.Uint64(data[entry:]))
		} else {
			at = int(unit.loclistsBase) + int(binary.LittleEndian.Uint32(data[entry:]))
		}
	}
	base := unit.base
	for at >= 0 && at < len(data) {
		kind := data[at]
		at++
		var low, high, first, second uint64
		ok := true
		entry := locationRange{}
		switch kind {
		case locationListEnd:
			return ranges
		case locationBaseAddressX:
			first, at, ok = uleb(data, at)
			if ok {
				base, ok = d.indexedAddress(unit, first)
			}
			if !ok {
				return ranges
			}
			continue
		case locationBaseAddress:
			if base, at, ok = unit.address(data, at); !ok {
				return ranges
			}
			continue
		case locationStartXEndX:
			first, at, ok = uleb(data, at)
			if ok {
				second, at, ok = uleb(data, at)
			}
			if ok {
				low, ok = d.indexedAddress(unit, first)
			}
			if ok {
				high, ok = d.indexedAddress(unit, second)
			}
		case locationStartXLength:
			first, at, ok = uleb(data, at)
			if ok {
				second, at, ok = uleb(data, at)
			}
			if ok {
				low, ok = d.indexedAddress(unit, first)
			}
			high = low + second
		case locationOffsetPair:
			first, at, ok = uleb(data, at)
			if ok {
				second, at, ok = uleb(data, at)
			}
			low, high = base+first, base+second
		case locationDefault:
			entry.always = true
		case locationStartEnd:
			if low, at, ok = unit.address(data, at); ok {
				high, at, ok = unit.address(data, at)
			}
		case locationStartLength:
			if low, at, ok = unit.address(data, at); ok {
				second, at, ok = uleb(data, at)
			}
			high = low + second
		default:
			return ranges
		}
		if !ok {
			return ranges
		}
		var length uint64
		if length, at, ok = uleb(data, at); !ok || uint64(len(data)-at) < length {
			return ranges
		}
		entry.low, entry.high, entry.expression = low, high, data[at:at+int(length)]
		at += int(length)
		ranges = append(ranges, entry)
	}
	return ranges
}

// oldLocationList reads a list of .debug_loc: pairs of addresses counted from the unit's
// base, each followed by an expression with its length in two bytes; a pair of zeros ends
// the list, and a pair whose first address is the greatest one sets a new base.
func (d *Debug) oldLocationList(unit *debugUnit, at int, ranges []locationRange) []locationRange {
	data := d.vars.loc
	base := unit.base
	greatest := ^uint64(0)
	if unit.addressSize == 4 {
		greatest = math.MaxUint32
	}
	for {
		var low, high uint64
		var ok bool
		if low, at, ok = unit.address(data, at); ok {
			high, at, ok = unit.address(data, at)
		}
		if !ok || low == 0 && high == 0 {
			return ranges
		}
		if low == greatest {
			base = high
			continue
		}
		if at+2 > len(data) {
			return ranges
		}
		length := int(binary.LittleEndian.Uint16(data[at:]))
		at += 2
		if at+length > len(data) {
			return ranges
		}
		ranges = append(ranges, locationRange{low: base + low, high: base + high, expression: data[at : at+length]})
		at += length
	}
}

// uleb reads an unsigned LEB128 number.
func uleb(data []byte, at int) (uint64, int, bool) {
	var value uint64
	for shift := uint(0); at >= 0 && at < len(data); shift += 7 {
		b := data[at]
		at++
		if shift < 64 {
			value |= uint64(b&0x7f) << shift
		}
		if b&0x80 == 0 {
			return value, at, true
		}
	}
	return 0, at, false
}

// sleb reads a signed LEB128 number.
func sleb(data []byte, at int) (int64, int, bool) {
	var value int64
	for shift := uint(0); at >= 0 && at < len(data); shift += 7 {
		b := data[at]
		at++
		if shift < 64 {
			value |= int64(b&0x7f) << shift
		}
		if b&0x80 == 0 {
			if shift+7 < 64 && b&0x40 != 0 {
				value |= -1 << (shift + 7)
			}
			return value, at, true
		}
	}
	return 0, at, false
}

// Machine is a stack frame as a location expression sees it: its registers, the
// process's memory, and how far the image lies from where its file puts it.
type Machine struct {
	// Register answers a register by the number DWARF gives it on arm64: 0 to 30 are x0 to
	// x30, of which 29 is the frame pointer and 30 the link register, and 31 is the stack
	// pointer. It answers false for a register whose value in this frame is not known, as
	// most are in a frame that called another.
	Register func(number int) (uint64, bool)
	// Read reads the process's memory.
	Read func(address uint64, length int) ([]byte, error)
	// CFA is the frame's canonical frame address: the stack pointer before the call that
	// made the frame. It is known when HasCFA.
	CFA    uint64
	HasCFA bool
	// Slide is added to the addresses the debug information writes to get the process's.
	Slide uint64
}

// Place is where a variable is at a moment: in memory at an address, or a value of its
// own that a register holds or the expression computes.
type Place struct {
	InMemory bool
	Address  uint64
	// Value holds the variable's bytes when it is not in memory.
	Value []byte
	// Missing tells why the variable has no place here, empty when it has one.
	Missing string
}

// The operations of a location expression (DWARF 5, 7.7.1, table 7.9).
const (
	opAddr           = 0x03
	opDeref          = 0x06
	opConst1u        = 0x08
	opConst1s        = 0x09
	opConst2u        = 0x0a
	opConst2s        = 0x0b
	opConst4u        = 0x0c
	opConst4s        = 0x0d
	opConst8u        = 0x0e
	opConst8s        = 0x0f
	opConstu         = 0x10
	opConsts         = 0x11
	opDup            = 0x12
	opDrop           = 0x13
	opOver           = 0x14
	opPick           = 0x15
	opSwap           = 0x16
	opAbs            = 0x19
	opAnd            = 0x1a
	opDiv            = 0x1b
	opMinus          = 0x1c
	opMod            = 0x1d
	opMul            = 0x1e
	opNeg            = 0x1f
	opNot            = 0x20
	opOr             = 0x21
	opPlus           = 0x22
	opPlusUconst     = 0x23
	opShl            = 0x24
	opShr            = 0x25
	opShra           = 0x26
	opXor            = 0x27
	opBra            = 0x28
	opEq             = 0x29
	opGe             = 0x2a
	opGt             = 0x2b
	opLe             = 0x2c
	opLt             = 0x2d
	opNe             = 0x2e
	opSkip           = 0x2f
	opLit0           = 0x30
	opLit31          = 0x4f
	opReg0           = 0x50
	opReg31          = 0x6f
	opBreg0          = 0x70
	opBreg31         = 0x8f
	opRegx           = 0x90
	opFbreg          = 0x91
	opBregx          = 0x92
	opPiece          = 0x93
	opDerefSize      = 0x94
	opNop            = 0x96
	opCallFrameCFA   = 0x9c
	opImplicitValue  = 0x9e
	opStackValue     = 0x9f
	opEntryValue     = 0xa3
	opGNUEntryValue  = 0xf3
	evaluationSteps  = 4096
	missingOptimized = "optimized out"
)

// evaluation runs one location expression.
type evaluation struct {
	machine *Machine
	base    *FrameBase
	code    []byte
	at      int
	steps   int
	stack   []uint64
	// What the operations since the start, or since the last piece, describe: a register,
	// the value on top of the stack, bytes of their own, or, with none of these set, the
	// memory the top of the stack points at.
	register   int
	inRegister bool
	isValue    bool
	bytes      []byte
	hasBytes   bool
	composed   []byte
	pieced     bool
	missing    string
}

// Evaluate runs a location expression against the frame and answers where it puts its
// variable. An expression that uses what this evaluator does not read, or a register the
// frame does not know, answers a place that is Missing, with the reason.
func (m *Machine) Evaluate(expression []byte, base FrameBase) Place {
	run := evaluation{machine: m, base: &base, code: expression}
	return run.run()
}

func (e *evaluation) run() Place {
	for e.at < len(e.code) && e.missing == "" {
		if e.steps++; e.steps > evaluationSteps {
			e.missing = "unavailable: its location does not end"
			break
		}
		operation := e.code[e.at]
		e.at++
		e.step(operation)
	}
	if e.missing != "" {
		return Place{Missing: e.missing}
	}
	if e.pieced {
		return Place{Value: e.composed}
	}
	switch {
	case e.inRegister:
		value, known := e.registerValue(e.register)
		if !known {
			return Place{Missing: e.missing}
		}
		return Place{Value: binary.LittleEndian.AppendUint64(nil, value)}
	case e.hasBytes:
		return Place{Value: e.bytes}
	case len(e.stack) == 0:
		// An empty expression is how a compiler writes a variable it removed.
		return Place{Missing: missingOptimized}
	case e.isValue:
		return Place{Value: binary.LittleEndian.AppendUint64(nil, e.stack[len(e.stack)-1])}
	}
	return Place{InMemory: true, Address: e.stack[len(e.stack)-1]}
}

// registerName names a register by its DWARF number, for a person.
func registerName(number int) string {
	switch {
	case number == 29:
		return "fp"
	case number == 30:
		return "lr"
	case number == 31:
		return "sp"
	case number >= 0 && number < 29:
		return "x" + strconv.Itoa(number)
	case number >= 64 && number < 96:
		return "v" + strconv.Itoa(number-64)
	}
	return "register " + strconv.Itoa(number)
}

func (e *evaluation) registerValue(number int) (uint64, bool) {
	if e.machine.Register != nil {
		if value, known := e.machine.Register(number); known {
			return value, true
		}
	}
	e.missing = "unavailable: " + registerName(number) + " is not known in this frame"
	return 0, false
}

func (e *evaluation) read(address uint64, length int) ([]byte, bool) {
	if e.machine.Read != nil {
		if data, err := e.machine.Read(address, length); err == nil && len(data) >= length {
			return data[:length], true
		}
	}
	e.missing = "unreadable"
	return nil, false
}

func (e *evaluation) malformed() {
	e.missing = "unavailable: its location is not well formed"
}

func (e *evaluation) push(value uint64) {
	e.stack = append(e.stack, value)
}

func (e *evaluation) pop() uint64 {
	if len(e.stack) == 0 {
		e.malformed()
		return 0
	}
	value := e.stack[len(e.stack)-1]
	e.stack = e.stack[:len(e.stack)-1]
	return value
}

// two pops the two values an operation with two operands works on: the one pushed first,
// then the one pushed last.
func (e *evaluation) two() (first, second uint64) {
	second = e.pop()
	first = e.pop()
	return first, second
}

func (e *evaluation) unsigned() uint64 {
	value, next, ok := uleb(e.code, e.at)
	if !ok {
		e.malformed()
	}
	e.at = next
	return value
}

func (e *evaluation) signed() int64 {
	value, next, ok := sleb(e.code, e.at)
	if !ok {
		e.malformed()
	}
	e.at = next
	return value
}

// fixed reads an operand of a fixed size, sign-extended when signed.
func (e *evaluation) fixed(size int, signed bool) uint64 {
	if e.at+size > len(e.code) {
		e.malformed()
		e.at = len(e.code)
		return 0
	}
	var raw [8]byte
	copy(raw[:], e.code[e.at:e.at+size])
	e.at += size
	value := binary.LittleEndian.Uint64(raw[:])
	if signed && size < 8 && value&(1<<(size*8-1)) != 0 {
		value |= ^uint64(0) << (size * 8)
	}
	return value
}

// frameBase evaluates the function's frame base: the value of the register it names, or
// the address its expression computes.
func (e *evaluation) frameBase() uint64 {
	if e.base == nil || len(e.base.expression) == 0 {
		e.missing = "unavailable: its function tells no frame base"
		return 0
	}
	inner := evaluation{machine: e.machine, code: e.base.expression}
	place := inner.run()
	switch {
	case place.Missing != "":
		e.missing = place.Missing
	case place.InMemory:
		return place.Address
	case len(place.Value) >= 8:
		return binary.LittleEndian.Uint64(place.Value)
	default:
		e.malformed()
	}
	return 0
}

// piece ends a part of a variable that lies in several places: size bytes of what the
// operations since the last piece describe.
func (e *evaluation) piece(size int) {
	var data []byte
	switch {
	case size < 0 || size > valueLimit:
		e.malformed()
		return
	case e.inRegister:
		value, known := e.registerValue(e.register)
		if !known {
			return
		}
		if size > 8 {
			e.missing = "unavailable: " + registerName(e.register) + " holds more than this debugger reads of it"
			return
		}
		data = binary.LittleEndian.AppendUint64(nil, value)[:size]
	case e.hasBytes:
		data = make([]byte, size)
		copy(data, e.bytes)
	case len(e.stack) == 0:
		e.missing = "partly " + missingOptimized
		return
	case e.isValue:
		data = make([]byte, max(size, 8))
		binary.LittleEndian.PutUint64(data, e.stack[len(e.stack)-1])
		data = data[:size]
	default:
		var ok bool
		if data, ok = e.read(e.stack[len(e.stack)-1], size); !ok {
			return
		}
	}
	e.composed, e.pieced = append(e.composed, data...), true
	e.stack, e.inRegister, e.isValue, e.hasBytes, e.bytes = e.stack[:0], false, false, false, nil
}

func flag(set bool) uint64 {
	if set {
		return 1
	}
	return 0
}

func (e *evaluation) step(operation byte) {
	switch {
	case operation >= opLit0 && operation <= opLit31:
		e.push(uint64(operation - opLit0))
		return
	case operation >= opReg0 && operation <= opReg31:
		e.register, e.inRegister = int(operation-opReg0), true
		return
	case operation >= opBreg0 && operation <= opBreg31:
		offset := e.signed()
		if value, known := e.registerValue(int(operation - opBreg0)); known {
			e.push(value + uint64(offset))
		}
		return
	}
	switch operation {
	case opAddr:
		e.push(e.fixed(8, false) + e.machine.Slide)
	case opDeref, opDerefSize:
		size := 8
		if operation == opDerefSize {
			size = int(e.fixed(1, false))
		}
		address := e.pop()
		if e.missing != "" {
			return
		}
		if size < 1 || size > 8 {
			e.malformed()
			return
		}
		if data, ok := e.read(address, size); ok {
			var raw [8]byte
			copy(raw[:], data)
			e.push(binary.LittleEndian.Uint64(raw[:]))
		}
	case opConst1u:
		e.push(e.fixed(1, false))
	case opConst1s:
		e.push(e.fixed(1, true))
	case opConst2u:
		e.push(e.fixed(2, false))
	case opConst2s:
		e.push(e.fixed(2, true))
	case opConst4u:
		e.push(e.fixed(4, false))
	case opConst4s:
		e.push(e.fixed(4, true))
	case opConst8u, opConst8s:
		e.push(e.fixed(8, false))
	case opConstu:
		e.push(e.unsigned())
	case opConsts:
		e.push(uint64(e.signed()))
	case opDup:
		value := e.pop()
		e.push(value)
		e.push(value)
	case opDrop:
		e.pop()
	case opOver:
		first, second := e.two()
		e.push(first)
		e.push(second)
		e.push(first)
	case opPick:
		index := int(e.fixed(1, false))
		if index >= len(e.stack) {
			e.malformed()
			return
		}
		e.push(e.stack[len(e.stack)-1-index])
	case opSwap:
		first, second := e.two()
		e.push(second)
		e.push(first)
	case opAbs:
		if value := int64(e.pop()); value < 0 {
			e.push(uint64(-value))
		} else {
			e.push(uint64(value))
		}
	case opNeg:
		e.push(uint64(-int64(e.pop())))
	case opNot:
		e.push(^e.pop())
	case opPlusUconst:
		e.push(e.pop() + e.unsigned())
	case opAnd, opDiv, opMinus, opMod, opMul, opOr, opPlus, opShl, opShr, opShra, opXor, opEq, opGe, opGt, opLe, opLt, opNe:
		e.arithmetic(operation)
	case opSkip, opBra:
		distance := int(int16(e.fixed(2, false)))
		if operation == opBra && e.pop() == 0 {
			return
		}
		if target := e.at + distance; target >= 0 && target <= len(e.code) {
			e.at = target
		} else {
			e.malformed()
		}
	case opRegx:
		e.register, e.inRegister = int(e.unsigned()), true
	case opBregx:
		number := int(e.unsigned())
		offset := e.signed()
		if value, known := e.registerValue(number); known {
			e.push(value + uint64(offset))
		}
	case opFbreg:
		offset := e.signed()
		if base := e.frameBase(); e.missing == "" {
			e.push(base + uint64(offset))
		}
	case opCallFrameCFA:
		if !e.machine.HasCFA {
			e.missing = "unavailable: the frame's address before its call is not known"
			return
		}
		e.push(e.machine.CFA)
	case opPiece:
		e.piece(int(e.unsigned()))
	case opNop:
	case opImplicitValue:
		length := int(e.unsigned())
		if length < 0 || e.at+length > len(e.code) {
			e.malformed()
			return
		}
		e.bytes, e.hasBytes = e.code[e.at:e.at+length], true
		e.at += length
	case opStackValue:
		e.isValue = true
	case opEntryValue, opGNUEntryValue:
		// The value the function was entered with, which is gone once the register that
		// held it is used for something else.
		e.missing = missingOptimized
	default:
		e.missing = "unavailable: its location uses operation 0x" + strconv.FormatUint(uint64(operation), 16) + ", which this debugger does not read"
	}
}

// arithmetic runs an operation on the two values on top of the stack. Comparisons and the
// division are of signed numbers (DWARF 5, 2.5.1.4 and 2.5.1.5).
func (e *evaluation) arithmetic(operation byte) {
	first, second := e.two()
	if e.missing != "" {
		return
	}
	switch operation {
	case opAnd:
		e.push(first & second)
	case opOr:
		e.push(first | second)
	case opXor:
		e.push(first ^ second)
	case opPlus:
		e.push(first + second)
	case opMinus:
		e.push(first - second)
	case opMul:
		e.push(first * second)
	case opDiv:
		if second == 0 {
			e.malformed()
			return
		}
		e.push(uint64(int64(first) / int64(second)))
	case opMod:
		if second == 0 {
			e.malformed()
			return
		}
		e.push(first % second)
	case opShl:
		e.push(first << min(second, 64))
	case opShr:
		e.push(first >> min(second, 64))
	case opShra:
		e.push(uint64(int64(first) >> min(second, 63)))
	case opEq:
		e.push(flag(first == second))
	case opNe:
		e.push(flag(first != second))
	case opGe:
		e.push(flag(int64(first) >= int64(second)))
	case opGt:
		e.push(flag(int64(first) > int64(second)))
	case opLe:
		e.push(flag(int64(first) <= int64(second)))
	case opLt:
		e.push(flag(int64(first) < int64(second)))
	}
}

// Value is a variable's value in a frame.
type Value struct {
	// Text is the value as a debugger shows it, or, in angle brackets, why there is none.
	Text string
	// Available tells whether Text is a value.
	Available bool
	// Address is where the variable lives when it is in memory, 0 for one in a register.
	Address uint64
	// Object is the object a reference of the Objective-C or the Swift runtime points at,
	// for the runtime to describe; 0 for any other value and for nil.
	Object uint64
}

// Value reads the variable in a frame and formats it: address is the frame's place in the
// function, as the binary's file counts it, and base the function's frame base.
func (v *Variable) Value(address uint64, machine *Machine, base FrameBase) Value {
	if v.constant != nil {
		return Value{Text: v.Type.Format(v.constant, machine.Read), Available: true}
	}
	expression, located := v.expressionAt(address)
	if !located {
		return Value{Text: "<" + missingOptimized + ">"}
	}
	place := machine.Evaluate(expression, base)
	if place.Missing != "" {
		return Value{Text: "<" + place.Missing + ">"}
	}
	size := 0
	if v.Type != nil {
		// Debug information that is damaged, or an array counted past what 64 bits hold, can
		// give a size below zero.
		size = int(max(min(v.Type.Size, valueLimit), 0))
	}
	value := Value{Available: true}
	data := place.Value
	if place.InMemory {
		value.Address = place.Address
		if size == 0 {
			// A type of no known size: where the variable is says the most.
			return Value{Text: "<at 0x" + strconv.FormatUint(place.Address, 16) + ">", Address: place.Address}
		}
		var err error
		if machine.Read == nil {
			return Value{Text: "<unreadable>", Address: place.Address}
		}
		if data, err = machine.Read(place.Address, size); err != nil || len(data) == 0 {
			return Value{Text: "<unreadable>", Address: place.Address}
		}
	} else if size > 0 && len(data) > size {
		data = data[:size]
	}
	value.Text = v.Type.Format(data, machine.Read)
	if v.Type != nil && v.Type.Object {
		value.Object, _ = unsignedValue(data)
	}
	return value
}

// TypeKind is what kind of value a type holds.
type TypeKind int

const (
	// KindUnknown is a type this reader does not format: its bytes are shown.
	KindUnknown TypeKind = iota
	KindVoid
	KindSigned
	KindUnsigned
	KindBool
	// KindCharacter is a character: char, or a wider one.
	KindCharacter
	KindFloat
	// KindPointer is a pointer or a reference, and a reference to an object of the Swift runtime.
	KindPointer
	KindEnum
	// KindStruct is a struct, a class or a union.
	KindStruct
	KindArray
	KindFunction
)

// Type is a variable's type, as far as showing its value needs.
type Type struct {
	Kind TypeKind
	// Name is the type as the source writes it: `int`, `struct point *`, `NSString *`.
	Name string
	// Size is how many bytes a value takes, 0 when the debug information does not tell.
	Size int64
	// Object marks a reference to an object of the Objective-C or the Swift runtime, which
	// the runtime can describe.
	Object bool
	// Count is how many elements an array holds, 0 when its length is not fixed.
	Count int64
	// Members are a struct's, in the order the debug information lists them.
	Members []Member
	// Enumerators are an enumeration's named values.
	Enumerators []Enumerator

	debug *Debug
	// target is what a pointer points at and an array is made of.
	target *Type
	// plain is the name without what the language puts before it, as `point` of `struct point`.
	plain string
	// signed tells an enumeration of signed values; yesNo a boolean Objective-C writes YES
	// and NO for; selector a pointer to a selector, whose name is text; objcClass a struct
	// that is an Objective-C class; incomplete a type the debug information only declares.
	signed, yesNo, selector, objcClass, incomplete bool
	// swiftString is a Swift String, swiftOptional a Swift Optional of target, and
	// swiftArray a Swift Array of target.
	swiftString, swiftOptional, swiftArray bool
}

// Member is a member of a struct.
type Member struct {
	Name string
	// Offset is where the member starts in the struct, in bytes.
	Offset int64
	// BitSize is the width of a bit field, 0 for any other member, and BitOffset where it
	// starts, in bits from the struct's start.
	BitSize, BitOffset int64

	// base marks the part of a class its base class makes up.
	base       bool
	typeOffset dwarf.Offset
	typed      bool
	debug      *Debug
}

// Enumerator is a named value of an enumeration.
type Enumerator struct {
	Name  string
	Value int64
}

// Type reads the member's type, nil when the debug information tells none.
func (m *Member) Type() *Type {
	if !m.typed || m.debug == nil {
		return nil
	}
	m.debug.vars.access.Lock()
	defer m.debug.vars.access.Unlock()
	return m.debug.typeAtLocked(m.typeOffset)
}

// swiftScalars are the types of Swift's standard library that hold one number, and
// swiftLinkages the mangled names the compiler gives them, which tell them from another
// module's type of the same name.
var (
	swiftScalars = map[string]struct {
		kind TypeKind
		size int64
	}{
		"Int": {KindSigned, 8}, "UInt": {KindUnsigned, 8},
		"Int8": {KindSigned, 1}, "Int16": {KindSigned, 2}, "Int32": {KindSigned, 4}, "Int64": {KindSigned, 8},
		"UInt8": {KindUnsigned, 1}, "UInt16": {KindUnsigned, 2}, "UInt32": {KindUnsigned, 4}, "UInt64": {KindUnsigned, 8},
		"Bool": {KindBool, 1}, "Double": {KindFloat, 8}, "Float": {KindFloat, 4}, "CGFloat": {KindFloat, 8},
	}
	swiftLinkages = map[string]string{
		"$sSiD": "Int", "$sSuD": "UInt", "$sSbD": "Bool", "$sSdD": "Double", "$sSfD": "Float",
		"$ss4Int8VD": "Int8", "$ss5Int16VD": "Int16", "$ss5Int32VD": "Int32", "$ss5Int64VD": "Int64",
		"$ss5UInt8VD": "UInt8", "$ss6UInt16VD": "UInt16", "$ss6UInt32VD": "UInt32", "$ss6UInt64VD": "UInt64",
	}
)

// typeAtLocked reads the type at an offset of the debug information, once.
func (d *Debug) typeAtLocked(offset dwarf.Offset) *Type {
	if known, found := d.vars.types[offset]; found {
		return known
	}
	if d.vars.types == nil {
		d.vars.types = make(map[dwarf.Offset]*Type)
	}
	// The type is kept before it is read, so one that leads back to itself ends.
	described := &Type{debug: d, Name: "?"}
	d.vars.types[offset] = described
	reader := d.data.Reader()
	reader.Seek(offset)
	entry, err := reader.Next()
	if err != nil || entry == nil {
		return described
	}
	d.describeLocked(described, entry, reader)
	return described
}

// keyword is what C puts before the name of a struct, a union or an enumeration; other
// languages write the name alone.
func (u *debugUnit) keyword(word string) string {
	if u == nil {
		return ""
	}
	switch u.language {
	case languageC89, languageC, languageC99, languageC11, languageC17, languageObjC:
		return word + " "
	}
	return ""
}

// describeLocked fills a type from its entry, whose children the reader is at.
func (d *Debug) describeLocked(t *Type, entry *dwarf.Entry, reader *dwarf.Reader) {
	name, _ := entry.Val(dwarf.AttrName).(string)
	size, sized := entry.Val(dwarf.AttrByteSize).(int64)
	var target *Type
	if offset, typed := entry.Val(dwarf.AttrType).(dwarf.Offset); typed {
		target = d.typeAtLocked(offset)
	}
	unit := d.unitOfLocked(entry.Offset)
	runtime, _ := entry.Val(attrAppleRuntimeClass).(int64)
	swift := runtime == languageSwift || unit != nil && unit.language == languageSwift
	t.Size, t.plain = size, name
	if name != "" {
		t.Name = name
	}
	switch entry.Tag {
	case dwarf.TagBaseType:
		encoding, _ := entry.Val(dwarf.AttrEncoding).(int64)
		switch encoding {
		case encodingBoolean:
			t.Kind = KindBool
		case encodingFloat:
			t.Kind = KindFloat
		case encodingSigned:
			t.Kind = KindSigned
		case encodingUnsigned, encodingAddress:
			t.Kind = KindUnsigned
		case encodingSignedChar, encodingUnsignedChar, encodingUTF:
			t.Kind = KindCharacter
		}
	case dwarf.TagPointerType, dwarf.TagReferenceType, dwarf.TagRvalueReferenceType:
		t.Kind, t.target = KindPointer, target
		if !sized {
			t.Size = pointerSize
		}
		mark := "*"
		switch entry.Tag {
		case dwarf.TagReferenceType:
			mark = "&"
		case dwarf.TagRvalueReferenceType:
			mark = "&&"
		}
		switch {
		case target == nil:
			t.Name = "void " + mark
		case target.Kind == KindFunction:
			t.Name = strings.Replace(target.Name, " (", " ("+mark+")(", 1)
		case strings.HasSuffix(target.Name, "*"):
			t.Name = target.Name + mark
		default:
			t.Name = target.Name + " " + mark
		}
		if target != nil {
			t.Object = target.objcClass
			t.selector = target.plain == "objc_selector"
		}
	case dwarf.TagTypedef:
		if target == nil {
			t.Kind = KindVoid
			return
		}
		*t = *target
		t.Name, t.yesNo = name, target.yesNo || name == "BOOL"
	case dwarf.TagConstType, dwarf.TagVolatileType, dwarf.TagRestrictType, dwarf.TagAtomicType:
		word := map[dwarf.Tag]string{dwarf.TagConstType: "const", dwarf.TagVolatileType: "volatile", dwarf.TagRestrictType: "restrict", dwarf.TagAtomicType: "_Atomic"}[entry.Tag]
		if target == nil {
			t.Kind, t.Name = KindVoid, word+" void"
			return
		}
		*t = *target
		switch {
		case swift:
			// A `let` is constant by its declaration; its type is written alone.
		case strings.HasSuffix(target.Name, "*"):
			// A qualifier of a pointer follows it: `char *const`.
			t.Name = target.Name + word
		default:
			t.Name = word + " " + target.Name
		}
	case dwarf.TagStructType, dwarf.TagClassType, dwarf.TagUnionType:
		t.Kind = KindStruct
		t.objcClass = runtime == languageObjC || runtime == languageObjCPlusPlus || name == "objc_object" || name == "objc_class"
		t.incomplete, _ = entry.Val(dwarf.AttrDeclaration).(bool)
		if name == "" {
			t.Name = "(anonymous)"
		}
		if !t.objcClass && !swift {
			word := "struct"
			if entry.Tag == dwarf.TagUnionType {
				word = "union"
			}
			t.Name = unit.keyword(word) + t.Name
		}
		if entry.Children {
			d.membersLocked(t, reader, swift)
		}
		if swift {
			linkage, _ := entry.Val(dwarf.AttrLinkageName).(string)
			d.describeSwiftLocked(t, linkage, entry.Tag == dwarf.TagClassType)
		}
	case dwarf.TagEnumerationType:
		t.Kind = KindEnum
		if name == "" {
			t.Name = "(anonymous)"
		}
		if !swift {
			t.Name = unit.keyword("enum") + t.Name
		}
		if target != nil {
			t.signed = target.Kind == KindSigned
			if !sized {
				t.Size = target.Size
			}
		}
		if entry.Children {
			d.enumeratorsLocked(t, reader)
		}
	case dwarf.TagArrayType:
		t.Kind, t.target = KindArray, target
		dimensions := ""
		t.Count = 1
		if entry.Children {
			for _, count := range d.dimensionsLocked(reader) {
				if count > 0 {
					dimensions += "[" + strconv.FormatInt(count, 10) + "]"
					t.Count *= count
				} else {
					dimensions += "[]"
					t.Count = 0
				}
			}
		}
		if dimensions == "" {
			dimensions, t.Count = "[]", 0
		}
		element := "?"
		if target != nil {
			element = target.Name
			if !sized {
				t.Size = target.Size * t.Count
			}
		}
		t.Name = element + " " + dimensions
	case dwarf.TagSubroutineType:
		t.Kind = KindFunction
		result := "void"
		if target != nil {
			result = target.Name
		}
		t.Name = result + " ()"
	case dwarf.TagUnspecifiedType:
		t.Kind = KindVoid
		if name == "" {
			t.Name = "void"
		}
	}
}

// describeSwiftLocked fits a type of the Swift runtime, which the debug information
// describes by its name and size alone: the layout of a struct or an enumeration is the
// runtime's to tell, so a value of one shows as its bytes. The standard numbers are structs
// that hold one; a String has a layout of its own; a type bound to its parameters, as Int?
// and [Int], is a struct without a name around one member, whose type the compiler names
// by its mangled name and gives the parameters as children; and a class's type stands for
// a reference to an object. linkage is the type's mangled name, which ends in the letter
// of its kind before the D that marks a type: C for a class.
func (d *Debug) describeSwiftLocked(t *Type, linkage string, class bool) {
	name, standard := strings.TrimPrefix(t.plain, "Swift."), linkage == ""
	if !standard {
		if name, standard = swiftLinkages[linkage]; !standard && strings.HasSuffix(linkage, "7CGFloatVD") {
			name, standard = "CGFloat", true
		}
	}
	if scalar, known := swiftScalars[name]; known && standard {
		t.Kind = scalar.kind
		if t.Size == 0 {
			t.Size = scalar.size
		}
		return
	}
	if linkage == swiftStringLinkage || linkage == "" && name == "String" {
		t.swiftString = true
		if t.Size == 0 {
			t.Size = swiftStringSize
		}
		return
	}
	if t.plain == "" && len(t.Members) == 1 && t.Members[0].typed && t.Members[0].Offset == 0 {
		bound := d.typeAtLocked(t.Members[0].typeOffset)
		t.Name, t.Members = bound.Name, nil
		switch {
		case bound.target == nil || !strings.HasPrefix(bound.plain, "$s"):
		case strings.HasSuffix(bound.plain, "SgD"):
			t.swiftOptional, t.target, t.Name = true, bound.target, bound.target.Name+"?"
		case strings.HasPrefix(bound.plain, "$sSay") && strings.HasSuffix(bound.plain, "GD"):
			t.swiftArray, t.target, t.Name = true, bound.target, "["+bound.target.Name+"]"
		}
		return
	}
	class = class || strings.HasSuffix(linkage, "CD")
	for index := range t.Members {
		// A class's members lie in its object, beyond the reference its type is the size of.
		class = class || t.Members[index].Offset >= pointerSize && t.Size == pointerSize
	}
	if class && (t.Size == pointerSize || t.Size == 0) {
		t.Kind, t.Size, t.Object, t.Members = KindPointer, pointerSize, true, nil
	}
}

// membersLocked reads a struct's members, which follow its entry up to a null entry. Of a
// Swift type bound to parameters, the first parameter is read too, as the type's target.
func (d *Debug) membersLocked(t *Type, reader *dwarf.Reader, swift bool) {
	for {
		entry, err := reader.Next()
		if err != nil || entry == nil || entry.Tag == 0 {
			return
		}
		if offset, typed := entry.Val(dwarf.AttrType).(dwarf.Offset); swift && typed && entry.Tag == dwarf.TagTemplateTypeParameter && t.target == nil {
			t.target = d.typeAtLocked(offset)
		}
		if entry.Tag == dwarf.TagMember || entry.Tag == dwarf.TagInheritance {
			member := Member{base: entry.Tag == dwarf.TagInheritance, debug: d}
			member.Name, _ = entry.Val(dwarf.AttrName).(string)
			member.typeOffset, member.typed = entry.Val(dwarf.AttrType).(dwarf.Offset)
			switch location := entry.Val(dwarf.AttrDataMemberLoc).(type) {
			case int64:
				member.Offset = location
			case []byte:
				// Older compilers write the offset as an expression that adds it.
				if len(location) > 1 && location[0] == opPlusUconst {
					offset, _, _ := uleb(location, 1)
					member.Offset = int64(offset)
				}
			}
			member.BitSize, _ = entry.Val(dwarf.AttrBitSize).(int64)
			if member.BitSize > 0 {
				if offset, modern := entry.Val(dwarf.AttrDataBitOffset).(int64); modern {
					member.BitOffset = offset
				} else {
					// DWARF 2 counts a bit field from the high end of the unit that
					// holds it: the unit's size less the offset and the field is where
					// it starts on a little-endian machine.
					storage, _ := entry.Val(dwarf.AttrByteSize).(int64)
					high, _ := entry.Val(dwarf.AttrBitOffset).(int64)
					member.BitOffset = member.Offset*8 + storage*8 - high - member.BitSize
				}
			}
			// A member the debug information declares without a place, as a static one
			// of a C++ class, is no part of a value.
			if declared, _ := entry.Val(dwarf.AttrDeclaration).(bool); !declared && len(t.Members) < membersRead {
				t.Members = append(t.Members, member)
			}
		}
		reader.SkipChildren()
	}
}

// enumeratorsLocked reads an enumeration's values. One without a value, as the cases of
// a Swift enumeration, counts from the one before it.
func (d *Debug) enumeratorsLocked(t *Type, reader *dwarf.Reader) {
	next := int64(0)
	for {
		entry, err := reader.Next()
		if err != nil || entry == nil || entry.Tag == 0 {
			return
		}
		if entry.Tag == dwarf.TagEnumerator && len(t.Enumerators) < membersRead {
			enumerator := Enumerator{Value: next}
			enumerator.Name, _ = entry.Val(dwarf.AttrName).(string)
			if value, valued := entry.Val(dwarf.AttrConstValue).(int64); valued {
				enumerator.Value = value
			}
			next = enumerator.Value + 1
			t.Enumerators = append(t.Enumerators, enumerator)
		}
		reader.SkipChildren()
	}
}

// dimensionsLocked reads how many elements each dimension of an array holds, 0 for one
// whose length is not fixed.
func (d *Debug) dimensionsLocked(reader *dwarf.Reader) []int64 {
	var counts []int64
	for {
		entry, err := reader.Next()
		if err != nil || entry == nil || entry.Tag == 0 {
			return counts
		}
		if entry.Tag == dwarf.TagSubrangeType {
			count, counted := entry.Val(dwarf.AttrCount).(int64)
			if upper, bounded := entry.Val(dwarf.AttrUpperBound).(int64); !counted && bounded {
				count = upper + 1
			}
			counts = append(counts, max(count, 0))
		}
		reader.SkipChildren()
	}
}

// signedValue reads a whole number of 1, 2, 4 or 8 bytes.
func signedValue(data []byte) (int64, bool) {
	switch len(data) {
	case 1:
		return int64(int8(data[0])), true
	case 2:
		return int64(int16(binary.LittleEndian.Uint16(data))), true
	case 4:
		return int64(int32(binary.LittleEndian.Uint32(data))), true
	case 8:
		return int64(binary.LittleEndian.Uint64(data)), true
	}
	return 0, false
}

func unsignedValue(data []byte) (uint64, bool) {
	switch len(data) {
	case 1:
		return uint64(data[0]), true
	case 2:
		return uint64(binary.LittleEndian.Uint16(data)), true
	case 4:
		return uint64(binary.LittleEndian.Uint32(data)), true
	case 8:
		return binary.LittleEndian.Uint64(data), true
	}
	return 0, false
}

// rawBytes shows bytes a type gives no better reading of.
func rawBytes(data []byte) string {
	if len(data) == 0 {
		return "<no bytes>"
	}
	var text strings.Builder
	text.WriteByte('<')
	for index, b := range data[:min(len(data), bytesShown)] {
		if index > 0 {
			text.WriteByte(' ')
		}
		text.WriteString(strconv.FormatUint(uint64(b)>>4, 16) + strconv.FormatUint(uint64(b)&0xf, 16))
	}
	if len(data) > bytesShown {
		text.WriteString(" … " + strconv.Itoa(len(data)) + " bytes")
	}
	text.WriteByte('>')
	return text.String()
}

// quoteCharacter writes a char as C does.
func quoteCharacter(b byte) string {
	switch {
	case b == '\'' || b == '\\':
		return `'\` + string(rune(b)) + `'`
	case b >= 0x20 && b < 0x7f:
		return "'" + string(rune(b)) + "'"
	case b == 0:
		return `'\0'`
	case b == '\n':
		return `'\n'`
	case b == '\t':
		return `'\t'`
	}
	return `'\x` + strconv.FormatUint(uint64(b)>>4, 16) + strconv.FormatUint(uint64(b)&0xf, 16) + `'`
}

// readText reads the text a pointer points at, up to its end or a limit; complete tells
// that its end was reached.
func readText(read func(address uint64, length int) ([]byte, error), address uint64) (text string, complete, ok bool) {
	if read == nil {
		return "", false, false
	}
	data, err := read(address, textLimit)
	if err != nil || len(data) == 0 {
		// The text may end before a page that is not mapped: what is left of its page is read.
		rest := int(devicePage - address%devicePage)
		if rest >= textLimit {
			return "", false, false
		}
		if data, err = read(address, rest); err != nil || len(data) == 0 {
			return "", false, false
		}
	}
	if end := strings.IndexByte(string(data), 0); end >= 0 {
		return string(data[:end]), true, true
	}
	return string(data), false, true
}

// quoteText writes text in quotes, with a mark when it was cut.
func quoteText(text string, complete bool) string {
	if complete {
		return strconv.Quote(text)
	}
	return strconv.Quote(text) + "…"
}

// Format writes a value of the type from its bytes as a debugger shows it. read reads the
// process's memory, for the text a `char *` points at; without it such text is left out.
func (t *Type) Format(data []byte, read func(address uint64, length int) ([]byte, error)) string {
	return t.format(data, read, 0)
}

func (t *Type) format(data []byte, read func(address uint64, length int) ([]byte, error), depth int) string {
	if t == nil {
		return rawBytes(data)
	}
	whole := t.Size <= 0 || int64(len(data)) >= t.Size
	if whole && t.Size > 0 {
		data = data[:t.Size]
	}
	switch t.Kind {
	case KindStruct:
		return t.formatStruct(data, read, depth)
	case KindArray:
		return t.formatArray(data, read, depth)
	}
	if !whole {
		return rawBytes(data)
	}
	if t.yesNo {
		// Objective-C's BOOL, which is a bool on this machine and a char on older ones.
		if value, ok := unsignedValue(data); ok {
			if value != 0 {
				return "YES"
			}
			return "NO"
		}
	}
	switch t.Kind {
	case KindSigned:
		if value, ok := signedValue(data); ok {
			return strconv.FormatInt(value, 10)
		}
	case KindUnsigned:
		if value, ok := unsignedValue(data); ok {
			return strconv.FormatUint(value, 10)
		}
	case KindBool:
		if value, ok := unsignedValue(data); ok {
			return strconv.FormatBool(value != 0)
		}
	case KindCharacter:
		if len(data) == 1 {
			return quoteCharacter(data[0])
		}
		if value, ok := unsignedValue(data); ok {
			return strconv.QuoteRune(rune(value))
		}
	case KindFloat:
		switch len(data) {
		case 4:
			return strconv.FormatFloat(float64(math.Float32frombits(binary.LittleEndian.Uint32(data))), 'g', -1, 32)
		case 8:
			return strconv.FormatFloat(math.Float64frombits(binary.LittleEndian.Uint64(data)), 'g', -1, 64)
		}
	case KindPointer:
		if value, ok := unsignedValue(data); ok {
			return t.formatPointer(value, read)
		}
	case KindEnum:
		return t.formatEnum(data)
	}
	return rawBytes(data)
}

func (t *Type) formatPointer(value uint64, read func(address uint64, length int) ([]byte, error)) string {
	if value == 0 {
		if t.Object {
			return "nil"
		}
		return "NULL"
	}
	address := "0x" + strconv.FormatUint(value, 16)
	if t.selector {
		if text, complete, ok := readText(read, value); ok {
			return quoteText(text, complete)
		}
	}
	if t.target != nil && t.target.Kind == KindCharacter && t.target.Size == 1 {
		if text, complete, ok := readText(read, value); ok {
			return address + " " + quoteText(text, complete)
		}
	}
	return address
}

func (t *Type) formatEnum(data []byte) string {
	var value int64
	if t.signed {
		signed, ok := signedValue(data)
		if !ok {
			return rawBytes(data)
		}
		value = signed
	} else {
		unsigned, ok := unsignedValue(data)
		if !ok {
			return rawBytes(data)
		}
		value = int64(unsigned)
	}
	for _, enumerator := range t.Enumerators {
		if enumerator.Value == value {
			return enumerator.Name
		}
	}
	return strconv.FormatInt(value, 10)
}

func (t *Type) formatStruct(data []byte, read func(address uint64, length int) ([]byte, error), depth int) string {
	switch {
	case t.swiftString && len(data) >= swiftStringSize:
		return swiftString(data, read)
	case t.swiftOptional:
		return t.formatSwiftOptional(data, read, depth)
	case t.swiftArray:
		return t.formatSwiftArray(data, read, depth)
	}
	if len(t.Members) == 0 {
		if t.incomplete || len(data) == 0 {
			return "{…}"
		}
		return rawBytes(data)
	}
	if depth >= structDepth {
		return "{…}"
	}
	var text strings.Builder
	text.WriteByte('{')
	for index := range t.Members {
		member := &t.Members[index]
		if index > 0 {
			text.WriteString(", ")
		}
		if index >= memberLimit {
			text.WriteString("…")
			break
		}
		memberType := member.Type()
		name := member.Name
		if member.base && memberType != nil {
			name = memberType.Name
		}
		text.WriteString(name + " = " + member.format(memberType, data, read, depth+1))
	}
	text.WriteByte('}')
	return text.String()
}

// format writes the member's value from its struct's bytes.
func (m *Member) format(memberType *Type, data []byte, read func(address uint64, length int) ([]byte, error), depth int) string {
	if memberType == nil {
		return "?"
	}
	if m.BitSize > 0 {
		return m.formatBits(memberType, data, read, depth)
	}
	if m.Offset < 0 || m.Offset > int64(len(data)) {
		return "<not read>"
	}
	rest := data[m.Offset:]
	if memberType.Size > 0 && int64(len(rest)) < memberType.Size && memberType.Kind != KindStruct && memberType.Kind != KindArray {
		return "<not read>"
	}
	return memberType.format(rest, read, depth)
}

// formatBits writes a bit field: its bits, taken from the struct's bytes and widened to
// its type's size, with the sign of a signed one.
func (m *Member) formatBits(memberType *Type, data []byte, read func(address uint64, length int) ([]byte, error), depth int) string {
	if m.BitSize > 64 || m.BitOffset < 0 || (m.BitOffset+m.BitSize+7)/8 > int64(len(data)) {
		return "<not read>"
	}
	var value uint64
	for bit := int64(0); bit < m.BitSize; bit++ {
		at := m.BitOffset + bit
		if data[at/8]&(1<<(at%8)) != 0 {
			value |= 1 << bit
		}
	}
	if (memberType.Kind == KindSigned || memberType.Kind == KindEnum && memberType.signed) && m.BitSize < 64 && value&(1<<(m.BitSize-1)) != 0 {
		value |= ^uint64(0) << m.BitSize
	}
	size := memberType.Size
	if size != 1 && size != 2 && size != 4 {
		size = 8
	}
	return memberType.format(binary.LittleEndian.AppendUint64(nil, value)[:size], read, depth)
}

func (t *Type) formatArray(data []byte, read func(address uint64, length int) ([]byte, error), depth int) string {
	element := t.target
	if element == nil || element.Size <= 0 {
		return rawBytes(data)
	}
	count := int(t.Count)
	held := len(data) / int(element.Size)
	if count <= 0 || count > held {
		// An array longer than what was read of it shows what was read.
		count = held
	}
	if element.Kind == KindCharacter && element.Size == 1 {
		text := data[:count]
		if end := strings.IndexByte(string(text), 0); end >= 0 {
			text = text[:end]
		}
		return strconv.Quote(string(text))
	}
	var text strings.Builder
	text.WriteByte('[')
	for index := range count {
		if index > 0 {
			text.WriteString(", ")
		}
		if index >= elementLimit {
			text.WriteString("… " + strconv.FormatInt(max(t.Count, int64(count)), 10) + " elements")
			break
		}
		text.WriteString(element.format(data[index*int(element.Size):(index+1)*int(element.Size)], read, depth+1))
	}
	text.WriteByte(']')
	return text.String()
}

// swiftString reads a Swift String from its two words (swift/stdlib/public/core/
// StringObject.swift, the 64-bit layout). A small string holds up to 15 bytes of UTF-8 in
// the words themselves, in the order of memory, and the top byte holds its marks in the
// high four bits and its length in the low four. A large native one keeps its length in
// the low 48 bits of the first word, and the second word, less its four mark bits, points
// 32 bytes before its text. A string an NSString or other foreign storage backs is not read.
func swiftString(data []byte, read func(address uint64, length int) ([]byte, error)) string {
	count := binary.LittleEndian.Uint64(data)
	object := binary.LittleEndian.Uint64(data[8:])
	marks := byte(object >> 56)
	if marks&swiftSmallString != 0 {
		return strconv.Quote(string(data[:min(int(marks&0x0f), swiftStringSize-1)]))
	}
	address := object & swiftStringAddressMask
	if marks&(swiftForeignString|swiftBridgedString) != 0 {
		return "<String bridged from the object at 0x" + strconv.FormatUint(address, 16) + ">"
	}
	length := int(min(count&swiftStringCountMask, textLimit))
	start := address + swiftStringBias
	if read != nil && length > 0 {
		if text, err := read(start, length); err == nil && len(text) >= length {
			return quoteText(string(text[:length]), count&swiftStringCountMask <= textLimit)
		}
	}
	return "<String of " + strconv.FormatUint(count&swiftStringCountMask, 10) + " bytes at 0x" + strconv.FormatUint(start, 16) + ">"
}

// formatSwiftOptional writes a Swift Optional. One of a type whose every bit pattern is
// a value, as Int, has a byte after the value that is 1 for nil. One of a type with
// patterns to spare uses one of them for nil: 2 for a Bool, and a reference that is zero
// for an object, an Array and a String, whose second word holds one.
func (t *Type) formatSwiftOptional(data []byte, read func(address uint64, length int) ([]byte, error), depth int) string {
	wrapped := t.target
	if wrapped == nil || wrapped.Size <= 0 || int64(len(data)) < wrapped.Size {
		return rawBytes(data)
	}
	value := data[:wrapped.Size]
	switch {
	case int64(len(data)) > wrapped.Size:
		if data[wrapped.Size] != 0 {
			return "nil"
		}
	case wrapped.Kind == KindBool:
		if value[0] > 1 {
			return "nil"
		}
	case wrapped.swiftString:
		if binary.LittleEndian.Uint64(value[8:]) == 0 {
			return "nil"
		}
	case wrapped.Kind == KindPointer || wrapped.swiftArray:
		if reference, ok := unsignedValue(value); ok && reference == 0 {
			return "nil"
		}
	}
	return wrapped.format(value, read, depth)
}

// formatSwiftArray writes a Swift Array from the storage its reference points at. One
// that an NSArray backs, which the reference's high bits mark, is not read.
func (t *Type) formatSwiftArray(data []byte, read func(address uint64, length int) ([]byte, error), depth int) string {
	reference, ok := unsignedValue(data)
	if !ok {
		return rawBytes(data)
	}
	address := "0x" + strconv.FormatUint(reference, 16)
	element := t.target
	if reference>>56 != 0 || reference == 0 || element == nil || element.Size <= 0 || read == nil {
		return "<" + t.Name + " at " + address + ">"
	}
	header, err := read(reference+swiftArrayCount, 8)
	if err != nil || len(header) < 8 {
		return "<" + t.Name + " at " + address + ">"
	}
	count := binary.LittleEndian.Uint64(header)
	if count == 0 {
		return "[]"
	}
	shown := int(min(count, elementLimit, uint64(valueLimit/element.Size)))
	elements, err := read(reference+swiftArrayElements, shown*int(element.Size))
	if err != nil || len(elements) < shown*int(element.Size) || shown == 0 {
		return "<" + t.Name + " of " + strconv.FormatUint(count, 10) + " at " + address + ">"
	}
	var text strings.Builder
	text.WriteByte('[')
	for index := range shown {
		if index > 0 {
			text.WriteString(", ")
		}
		text.WriteString(element.format(elements[index*int(element.Size):(index+1)*int(element.Size)], read, depth+1))
	}
	if count > uint64(shown) {
		text.WriteString(", … " + strconv.FormatUint(count, 10) + " elements")
	}
	text.WriteByte(']')
	return text.String()
}
