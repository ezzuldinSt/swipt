package crashreports

import (
	"strconv"
	"strings"

	"github.com/swipt-automation/swipt/internal/symbols"
)

// Names is what names the addresses of a report. Each part may be missing.
type Names struct {
	// Build finds the symbols of a build on this computer by its UUID.
	Build func(uuid string) (*symbols.Table, bool)
	// System finds those of a library of the system.
	System func(uuid string) (*symbols.Table, bool)
	// InCache finds the library that an offset in a shared cache is in, for a report that knows only
	// the cache.
	InCache func(cacheUUID string, offset uint64) (uuid, path string, inLibrary uint64, found bool)
	// Demangle answers what the source calls functions, one for each name.
	Demangle func(names []string) []string
	// Lacks is told of each address that nothing named: how far it is in the binary, or in the shared
	// cache, of a UUID.
	Lacks func(uuid string, offset uint64)
}

func (n Names) lacks(uuid string, offset uint64) {
	if n.Lacks != nil && uuid != "" {
		n.Lacks(strings.ToUpper(uuid), offset)
	}
}

// Place is a function that an address is in.
type Place struct {
	// Function is its name, empty when nothing tells it, and Offset how far into it the address is.
	Function string
	Offset   uint64
	File     string
	Line     int
	// Inlined tells that its code is in the function of the next place.
	Inlined bool
	// Local tells that a build on this computer named it.
	Local bool
}

// At names an address of a binary as a source of this computer does: a function's name as the
// linker has it, with its file and line. See at.
func (n Names) At(uuid string, offset uint64, returns bool) []Place {
	return n.at(uuid, offset, returns)
}

// at names an address of a binary by how far it is from the binary's start. An address in several
// functions, as some were inlined, answers each, the innermost first. returns tells that it is where
// a call returns to: what matters is the call, which may be the last of its function, so that the
// address is in the next one.
func (n Names) at(uuid string, offset uint64, returns bool) []Place {
	if uuid == "" {
		return nil
	}
	var back uint64
	if returns && offset > 0 {
		back = 1
	}
	uuid = strings.ToUpper(uuid)
	if n.Build != nil {
		if table, found := n.Build(uuid); found {
			// The offset is from the image's start, which the file places at its __TEXT address.
			address := table.Binary.TextAddress() + offset
			if table.Debug != nil {
				if frames := table.Debug.SourceFrames(address - back); len(frames) > 0 {
					places := make([]Place, 0, len(frames))
					for _, frame := range frames {
						places = append(places, Place{Function: frame.Name, Offset: address - frame.Start, File: frame.File, Line: frame.Line, Inlined: frame.Inlined, Local: true})
					}
					return places
				}
			}
			if function, named := table.Lookup(address - back); named && function.Name != "" {
				place := Place{Function: function.Name, Offset: function.Offset + back, Local: true}
				if table.Debug != nil {
					if location, known := table.Debug.Line(address - back); known {
						place.File, place.Line = location.File, location.Line
					}
				}
				return []Place{place}
			}
		}
	}
	if n.System != nil {
		if table, found := n.System(uuid); found {
			if function, named := table.Lookup(table.Binary.TextAddress() + offset - back); named && function.Name != "" {
				return []Place{{Function: function.Name, Offset: function.Offset + back}}
			}
		}
	}
	return nil
}

// demangle puts what the source calls functions in the place of their names.
func (n Names) demangle(places []*Place) {
	if n.Demangle == nil || len(places) == 0 {
		return
	}
	names := make([]string, len(places))
	for index, place := range places {
		names[index] = place.Function
	}
	for index, name := range n.Demangle(names) {
		places[index].Function = name
	}
}

// Call is an address of a stack that is told by its binary's UUID and how far in it it is, as the
// system's checkers and MetricKit tell stacks.
type Call struct {
	UUID   string
	Offset uint64
}

// NamedCall is a call with a function that it is in. One call is several where functions were inlined.
type NamedCall struct {
	Call
	Place
}

// Stack names the calls of a stack, the innermost first.
func (n Names) Stack(calls []Call) []NamedCall {
	var out []NamedCall
	for index, call := range calls {
		places := n.at(call.UUID, call.Offset, index > 0)
		if len(places) == 0 {
			n.lacks(call.UUID, call.Offset)
			places = []Place{{}}
		}
		for _, place := range places {
			out = append(out, NamedCall{call, place})
		}
	}
	places := make([]*Place, len(out))
	for index := range out {
		places[index] = &out[index].Place
	}
	n.demangle(places)
	return out
}

// Text writes a call with the name of its library, if that is known.
func (c NamedCall) Text(library string) string {
	if library == "" {
		library = "<" + c.UUID + ">"
	}
	if c.Function == "" {
		return library + " + " + strconv.FormatUint(c.Call.Offset, 10)
	}
	text := library + "  " + c.Function + " + " + strconv.FormatUint(c.Place.Offset, 10)
	if c.File != "" {
		text += " (" + baseName(c.File) + ":" + strconv.Itoa(c.Line) + ")"
	}
	if c.Inlined {
		text += " [inlined]"
	}
	return text
}
