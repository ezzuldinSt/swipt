package symbols

import "debug/dwarf"

// SourceFrame is a function that an address is in, and where in the source. The compiler puts the
// code of small functions into those that call them, so one address may be in several: a crash
// report of Xcode names each.
type SourceFrame struct {
	// Name is the mangled name of a Swift or C++ function, and the plain one of others.
	Name string
	// Start is the function's first address; for one that is inlined that of the function it is in.
	Start uint64
	Location
	// Inlined tells that its code is in the next function's.
	Inlined bool
}

// inlineDepth bounds how deep functions are inlined into each other.
const inlineDepth = 128

// SourceFrames answers the functions an address is in, the innermost first. There are none where the
// debug information has no function.
func (d *Debug) SourceFrames(address uint64) []SourceFrame {
	function, found := d.function(address)
	if !found {
		return nil
	}
	location, _ := d.Line(address)
	d.vars.access.Lock()
	defer d.vars.access.Unlock()
	name := function.linkage
	if name == "" {
		name = function.name
	}
	// From the outermost in: each inlined call tells where in the one around it it was made.
	frames := []SourceFrame{{Name: name, Start: function.low}}
	var files []*dwarf.LineFile
	if unit := d.unitOfLocked(function.offset); unit != nil {
		if root := d.entryAt(unit.root); root != nil {
			if lines, err := d.data.LineReader(root); err == nil && lines != nil {
				files = lines.Files()
			}
		}
	}
	reader := d.data.Reader()
	reader.Seek(function.offset)
	entry, err := reader.Next()
	if err != nil || entry == nil {
		return frames
	}
	for depth := 0; entry.Children && depth < inlineDepth; {
		inner := d.innerScope(reader, address)
		if inner == nil {
			break
		}
		if entry = inner; entry.Tag != dwarf.TagInlinedSubroutine {
			continue
		}
		depth++
		call := &frames[len(frames)-1]
		if file, is := entry.Val(dwarf.AttrCallFile).(int64); is && file >= 0 && int(file) < len(files) && files[file] != nil {
			call.File = files[file].Name
		}
		line, _ := entry.Val(dwarf.AttrCallLine).(int64)
		call.Line = int(line)
		frames = append(frames, SourceFrame{Name: d.originName(entry), Start: function.low, Inlined: true})
	}
	frames[len(frames)-1].Location = location
	for from, to := 0, len(frames)-1; from < to; from, to = from+1, to-1 {
		frames[from], frames[to] = frames[to], frames[from]
	}
	return frames
}

// innerScope reads on to the block or inlined call that has an address, among the children of the
// entry that the reader is behind.
func (d *Debug) innerScope(reader *dwarf.Reader, address uint64) *dwarf.Entry {
	for {
		entry, err := reader.Next()
		if err != nil || entry == nil || entry.Tag == 0 {
			return nil
		}
		if (entry.Tag == dwarf.TagInlinedSubroutine || entry.Tag == dwarf.TagLexDwarfBlock) && d.covers(entry, address) {
			return entry
		}
		reader.SkipChildren()
	}
}

// originName is the name of the function that an inlined call is of, which entries refer each other
// to: from the call to the function, and from that to its declaration.
func (d *Debug) originName(entry *dwarf.Entry) string {
	plain := ""
	for range 4 {
		if linkage, _ := entry.Val(dwarf.AttrLinkageName).(string); linkage != "" {
			return linkage
		}
		if name, _ := entry.Val(dwarf.AttrName).(string); name != "" && plain == "" {
			plain = name
		}
		origin, is := entry.Val(dwarf.AttrAbstractOrigin).(dwarf.Offset)
		if !is {
			origin, is = entry.Val(dwarf.AttrSpecification).(dwarf.Offset)
		}
		if !is {
			break
		}
		if entry = d.entryAt(origin); entry == nil {
			break
		}
	}
	return plain
}
