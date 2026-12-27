package symbols

import (
	"debug/dwarf"
	"errors"
	"io"
	"path"
	"sort"
	"strings"
	"sync"

	E "github.com/sagernet/sing/common/exceptions"
)

// Debug is a binary's DWARF debug information: which source line each address comes from,
// and the functions with their parameters and variables.
type Debug struct {
	data *dwarf.Data
	// vars is what reading a function's variables needs beyond data.
	vars variableData

	once      sync.Once
	lines     []lineRow
	functions []debugFunction
	buildErr  error
}

type lineRow struct {
	address uint64
	file    string
	line    int
	// statement marks an address a line's statement starts at, prologueEnd the first one
	// after a function's prologue, and end the address after a sequence's last instruction.
	statement, prologueEnd, end bool
}

type debugFunction struct {
	low, high uint64
	name      string
	// linkage is the mangled name, for a Swift or C++ function.
	linkage string
	offset  dwarf.Offset
}

// dwarfSections are the Mach-O names of the sections debug/dwarf reads, which hold at most
// 16 bytes: `__debug_str_offs` is .debug_str_offsets.
var dwarfSections = map[string]string{
	"__debug_abbrev": "abbrev", "__debug_aranges": "aranges", "__debug_frame": "frame", "__debug_info": "info",
	"__debug_line": "line", "__debug_pubnames": "pubnames", "__debug_ranges": "ranges", "__debug_str": "str",
	"__debug_addr": ".debug_addr", "__debug_line_str": ".debug_line_str", "__debug_str_offs": ".debug_str_offsets",
	"__debug_rnglists": ".debug_rnglists", "__debug_loclists": ".debug_loclists", "__debug_loc": ".debug_loc",
}

// OpenDebug reads the debug information a binary carries in its __DWARF segment, as the
// file inside a dSYM bundle does. It answers nil with no error for a binary without any.
func OpenDebug(binary *Binary) (*Debug, error) {
	core := make(map[string][]byte)
	extra := make(map[string][]byte)
	for index := range binary.Sections {
		section := &binary.Sections[index]
		if section.Segment != "__DWARF" {
			continue
		}
		kind, known := dwarfSections[section.Name]
		if !known {
			continue
		}
		data, err := binary.SectionData(section)
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(kind, ".") {
			extra[kind] = data
		} else {
			core[kind] = data
		}
	}
	if core["info"] == nil {
		return nil, nil
	}
	data, err := dwarf.New(core["abbrev"], core["aranges"], core["frame"], core["info"], core["line"], core["pubnames"], core["ranges"], core["str"])
	if err != nil {
		return nil, E.Cause(err, "read the debug information")
	}
	for name, section := range extra {
		if err = data.AddSection(name, section); err != nil {
			return nil, E.Cause(err, "read the debug section ", name)
		}
	}
	return &Debug{data: data, vars: variableData{info: core["info"], loc: extra[".debug_loc"], loclists: extra[".debug_loclists"], addr: extra[".debug_addr"]}}, nil
}

// build walks the compilation units once: their line tables and their functions.
func (d *Debug) build() {
	d.once.Do(func() {
		reader := d.data.Reader()
		for {
			entry, err := reader.Next()
			if err != nil {
				d.buildErr = err
				break
			}
			if entry == nil {
				break
			}
			switch entry.Tag {
			case dwarf.TagCompileUnit:
				d.addLines(entry)
			case dwarf.TagSubprogram:
				d.addFunction(entry)
				reader.SkipChildren()
			case dwarf.TagNamespace, dwarf.TagStructType, dwarf.TagClassType, dwarf.TagModule:
				// Methods and nested functions are inside these.
			default:
				reader.SkipChildren()
			}
		}
		orderLines(d.lines)
		sort.SliceStable(d.functions, func(i, j int) bool { return d.functions[i].low < d.functions[j].low })
	})
}

// orderLines sorts the rows of every sequence by address. A sequence's end is at the address
// after its last instruction, where the next function's rows often begin. It goes before them,
// whichever was read first: after them, it made that function's first instructions code
// without a line.
func orderLines(lines []lineRow) {
	sort.SliceStable(lines, func(i, j int) bool {
		if lines[i].address != lines[j].address {
			return lines[i].address < lines[j].address
		}
		return lines[i].end && !lines[j].end
	})
}

func (d *Debug) addLines(unit *dwarf.Entry) {
	lines, err := d.data.LineReader(unit)
	if err != nil || lines == nil {
		return
	}
	var row dwarf.LineEntry
	sequence := len(d.lines)
	for {
		if err = lines.Next(&row); err != nil {
			if !errors.Is(err, io.EOF) {
				d.buildErr = err
			}
			return
		}
		file := ""
		if row.File != nil {
			file = row.File.Name
		}
		// Rows at the address their sequence ends at cover no code, and sorted behind that
		// end they would stand for the code after it.
		if row.EndSequence {
			for len(d.lines) > sequence && d.lines[len(d.lines)-1].address >= row.Address {
				d.lines = d.lines[:len(d.lines)-1]
			}
			sequence = len(d.lines) + 1
		}
		d.lines = append(d.lines, lineRow{address: row.Address, file: file, line: row.Line, statement: row.IsStmt, prologueEnd: row.PrologueEnd, end: row.EndSequence})
	}
}

func (d *Debug) addFunction(entry *dwarf.Entry) {
	low, ok := entry.Val(dwarf.AttrLowpc).(uint64)
	if !ok {
		return
	}
	var high uint64
	switch value := entry.Val(dwarf.AttrHighpc).(type) {
	case uint64:
		high = value
	case int64:
		// DWARF 4 writes the size as a constant.
		high = low + uint64(value)
	}
	if high <= low {
		return
	}
	name, _ := entry.Val(dwarf.AttrName).(string)
	linkage, _ := entry.Val(dwarf.AttrLinkageName).(string)
	d.functions = append(d.functions, debugFunction{low: low, high: high, name: name, linkage: linkage, offset: entry.Offset})
}

// Location is where in the source an address comes from.
type Location struct {
	File string
	Line int
}

// Line finds the source line of an address, which the row at or below it in its sequence tells.
func (d *Debug) Line(address uint64) (Location, bool) {
	d.build()
	index := sort.Search(len(d.lines), func(i int) bool { return d.lines[i].address > address })
	if index == 0 {
		return Location{}, false
	}
	row := d.lines[index-1]
	// Rows of one address come in order; the last one that is not a sequence's end stands.
	if row.end || row.line == 0 {
		// Line 0 marks code with no line of its own; the line before it is the nearest.
		for back := index - 2; back >= 0 && !d.lines[back].end; back-- {
			if d.lines[back].line != 0 {
				return Location{File: d.lines[back].file, Line: d.lines[back].line}, !row.end
			}
		}
		return Location{}, false
	}
	return Location{File: row.file, Line: row.line}, true
}

// function finds the function an address is in.
func (d *Debug) function(address uint64) (*debugFunction, bool) {
	d.build()
	index := sort.Search(len(d.functions), func(i int) bool { return d.functions[i].low > address })
	if index == 0 {
		return nil, false
	}
	found := &d.functions[index-1]
	if address >= found.high {
		return nil, false
	}
	return found, true
}

// FunctionName answers the name the debug information gives the function an address is in,
// and the function's first address.
func (d *Debug) FunctionName(address uint64) (name string, start uint64, ok bool) {
	found, ok := d.function(address)
	if !ok {
		return "", 0, false
	}
	name = found.name
	if name == "" {
		name = found.linkage
	}
	return name, found.low, true
}

// FunctionsNamed answers where to break for the functions with a name in the debug
// information, each past its prologue: the plain name, as the source spells it, or the
// linkage name, which is the mangled one of a Swift function.
func (d *Debug) FunctionsNamed(name string) []uint64 {
	d.build()
	var addresses []uint64
	for index := range d.functions {
		function := &d.functions[index]
		if function.name == name || function.linkage == name || function.linkage == "_"+name {
			addresses = append(addresses, d.afterPrologue(function.low))
		}
	}
	return addresses
}

// sameFile tells whether a line table's file is the one asked for: its whole path, or its
// last components, compared without regard to case or the kind of slash.
func sameFile(have, want string) bool {
	have, want = strings.ToLower(strings.ReplaceAll(have, `\`, "/")), strings.ToLower(strings.ReplaceAll(want, `\`, "/"))
	if have == want {
		return true
	}
	if strings.Contains(want, "/") {
		return strings.HasSuffix(have, "/"+strings.TrimPrefix(want, "/"))
	}
	return path.Base(have) == want
}

// lineSearch is how far below the line asked for the next line with code is looked for, as
// a debugger moves a breakpoint set on a comment or a blank line.
const lineSearch = 12

// LineAddresses answers where to put a breakpoint for a source line: for each function with
// code of that line, the first address of a statement of it. With no code on the line, the
// next line that has some, within a few lines, stands in, and its number is answered.
func (d *Debug) LineAddresses(file string, line int) (addresses []uint64, actual int) {
	d.build()
	best := 0
	for _, row := range d.lines {
		if row.end || row.line < line || row.line > line+lineSearch || !sameFile(row.file, file) {
			continue
		}
		if best == 0 || row.line < best {
			best = row.line
		}
	}
	if best == 0 {
		return nil, 0
	}
	seen := make(map[uint64]bool)
	for _, row := range d.lines {
		if row.end || row.line != best || !row.statement || !sameFile(row.file, file) {
			continue
		}
		// One address a function: its first statement of the line.
		key := row.address
		if found, ok := d.function(row.address); ok {
			key = found.low
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		addresses = append(addresses, d.afterPrologue(row.address))
	}
	return addresses, best
}

// afterPrologue moves an address that is a function's first to the end of its prologue,
// where its frame is set up and its parameters are in place: the first row marked so, or the
// function's second line.
func (d *Debug) afterPrologue(address uint64) uint64 {
	found, ok := d.function(address)
	if !ok || found.low != address {
		return address
	}
	index := sort.Search(len(d.lines), func(i int) bool { return d.lines[i].address >= address })
	// The end of the code before the function shares its first address.
	for index < len(d.lines) && d.lines[index].address == address && d.lines[index].end {
		index++
	}
	first := -1
	for ; index < len(d.lines) && d.lines[index].address < found.high && !d.lines[index].end; index++ {
		row := d.lines[index]
		if row.address == address {
			// A function with no prologue says so at its first row.
			if row.prologueEnd {
				return address
			}
			first = row.line
			continue
		}
		if row.prologueEnd || first >= 0 && row.line != 0 && row.line != first {
			return row.address
		}
	}
	return address
}

// PrologueEnd answers the address after the prologue of the function that starts at an address.
func (d *Debug) PrologueEnd(function uint64) uint64 {
	return d.afterPrologue(function)
}

// Files lists the source files the debug information names.
func (d *Debug) Files() []string {
	d.build()
	seen := make(map[string]bool)
	var files []string
	for _, row := range d.lines {
		if row.file != "" && !seen[row.file] {
			seen[row.file] = true
			files = append(files, row.file)
		}
	}
	sort.Strings(files)
	return files
}
