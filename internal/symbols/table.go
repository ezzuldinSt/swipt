package symbols

import (
	"sort"
	"strings"
)

// Table names the addresses of one binary, at the addresses its file asks for: a running
// image's addresses less its slide.
type Table struct {
	Binary  *Binary
	symbols []Symbol
	starts  []uint64
	// Debug is the binary's debug information, when a dSYM or the binary itself carries it.
	Debug *Debug
}

// NewTable reads a binary's symbols and function starts. names tells whether every name is
// read now, as for a file; for an image in a device's memory they are read as addresses ask.
func NewTable(binary *Binary, names bool) (*Table, error) {
	symbols, err := binary.Symbols(names)
	if err != nil {
		return nil, err
	}
	starts, err := binary.FunctionStarts()
	if err != nil {
		// A binary without readable function starts still has its symbols.
		starts = nil
	}
	return &Table{Binary: binary, symbols: symbols, starts: starts}, nil
}

// Function is the function an address is in.
type Function struct {
	// Name is the function's name as the binary spells it, less the underscore a C symbol
	// leads with; empty for a function the binary does not name.
	Name string
	// Start is the function's first address, and Offset the address's distance from it.
	Start  uint64
	Offset uint64
}

// Lookup finds the function an address is in. The nearest symbol below the address names
// it, unless a function the binary does not name starts between them, which the function
// starts tell.
func (t *Table) Lookup(address uint64) (Function, bool) {
	text := t.Binary.TextAddress()
	if address < text {
		return Function{}, false
	}
	start, hasStart := uint64(0), false
	if index := sort.Search(len(t.starts), func(i int) bool { return t.starts[i] > address }); index > 0 {
		start, hasStart = t.starts[index-1], true
	}
	index := sort.Search(len(t.symbols), func(i int) bool { return t.symbols[i].Address > address })
	if index == 0 {
		if hasStart {
			return Function{Start: start, Offset: address - start}, true
		}
		return Function{}, false
	}
	symbol := t.symbols[index-1]
	// Several symbols may share an address; the first one is taken.
	for index-2 >= 0 && t.symbols[index-2].Address == symbol.Address {
		index--
		symbol = t.symbols[index-1]
	}
	if hasStart && start > symbol.Address {
		return Function{Start: start, Offset: address - start}, true
	}
	name, err := t.Binary.SymbolName(symbol)
	if err != nil {
		name = ""
	} else if t.symbols[index-1].Name == "" {
		t.symbols[index-1].Name = name
	}
	return Function{Name: displayName(name), Start: symbol.Address, Offset: address - symbol.Address}, true
}

// Coverage tells how many functions the binary has by its list of their starts, and how many of them
// have a name.
func (t *Table) Coverage() (functions, named int) {
	for _, start := range t.starts {
		if function, found := t.Lookup(start); found && function.Name != "" {
			named++
		}
	}
	return len(t.starts), named
}

// redactedName is the name the shared cache gives the symbols it keeps apart, in a file
// that is not in a process's memory.
const redactedName = "<redacted>"

// displayName drops the underscore the linker puts before C and Swift symbols; an
// Objective-C method's name has none. A name the shared cache withholds is none.
func displayName(name string) string {
	if name == redactedName {
		return ""
	}
	return strings.TrimPrefix(name, "_")
}

// Find answers the addresses of the symbols with a name, given with or without its leading
// underscore. Their names must have been read (NewTable with names).
func (t *Table) Find(name string) []uint64 {
	var out []uint64
	for _, symbol := range t.symbols {
		if symbol.Name == name || symbol.Name == "_"+name {
			out = append(out, symbol.Address)
		}
	}
	return out
}

// Match answers the symbols whose names contain a text, at most limit of them: for finding
// a function by a part of its name, such as a method of a Swift type by its demangled words.
func (t *Table) Match(text string, limit int) []Symbol {
	var out []Symbol
	for _, symbol := range t.symbols {
		if symbol.Name != "" && strings.Contains(symbol.Name, text) {
			out = append(out, Symbol{Address: symbol.Address, Name: displayName(symbol.Name)})
			if len(out) >= limit {
				break
			}
		}
	}
	return out
}

// LoadNames reads every name of a table read without them, so Find and Match work on it.
func (t *Table) LoadNames() error {
	return t.Binary.LoadNames(t.symbols)
}

// Len is how many symbols the table holds.
func (t *Table) Len() int {
	return len(t.symbols)
}
