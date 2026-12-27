package debugger

import (
	"context"
	"slices"
	"sort"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// Breakpoint is a place the process stops at: one or more addresses a specification named.
type Breakpoint struct {
	ID int
	// Spec is the specification as given: an address, a function or method name, or a
	// source file and line.
	Spec string
	// Addresses are the process addresses the breakpoint is at, and Locations what they are.
	Addresses []uint64
	Locations []Frame
	// Line is the source line the breakpoint is on when it was moved from the one asked
	// for, which had no code.
	Line int
	Hits int
}

// maxLocations bounds the addresses one specification resolves to.
const maxLocations = 64

// AddBreakpoint sets a breakpoint. The specification is one of:
//
//   - an address, 0x1045a8f34;
//   - a source line, ContentView.swift:42 or Sources/App/ContentView.swift:42, for a build
//     whose debug information the symbol store has;
//   - an Objective-C method, -[UIViewController viewDidAppear:];
//   - a function: its name in the debug information (viewDidLoad), its symbol (a C name
//     or a mangled Swift one), or a library's exported function (objc_exception_throw).
func (s *Session) AddBreakpoint(ctx context.Context, thread uint64, spec string) (*Breakpoint, error) {
	if err := s.checkStopped(); err != nil {
		return nil, err
	}
	// The place a breakpoint lands is shown to who set it, by name.
	s.cache.naming = true
	defer func() { s.cache.naming = false }()
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, E.New("an empty breakpoint specification")
	}
	breakpoint := &Breakpoint{Spec: spec}
	var err error
	switch {
	case isNumber(spec):
		address, _ := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(spec), "0x"), numberBase(spec), 64)
		breakpoint.Addresses = []uint64{address}
	case isSourceLine(spec):
		file, lineText := spec[:strings.LastIndexByte(spec, ':')], spec[strings.LastIndexByte(spec, ':')+1:]
		line, _ := strconv.Atoi(lineText)
		breakpoint.Addresses, breakpoint.Line, err = s.resolveLine(ctx, file, line)
	default:
		breakpoint.Addresses, err = s.resolveFunction(ctx, thread, spec)
	}
	if err != nil {
		return nil, err
	}
	if len(breakpoint.Addresses) == 0 {
		return nil, E.New("nothing in the process matches ", strconv.Quote(spec))
	}
	if len(breakpoint.Addresses) > maxLocations {
		breakpoint.Addresses = breakpoint.Addresses[:maxLocations]
	}
	for index, address := range breakpoint.Addresses {
		if err = s.insertSite(ctx, address); err != nil {
			for _, inserted := range breakpoint.Addresses[:index] {
				_ = s.removeSite(ctx, inserted)
			}
			return nil, E.Cause(err, "set a breakpoint at 0x", strconv.FormatUint(address, 16))
		}
		breakpoint.Locations = append(breakpoint.Locations, s.Symbolicate(ctx, address, false))
	}
	s.access.Lock()
	s.nextID++
	breakpoint.ID = s.nextID
	s.breakpoints[breakpoint.ID] = breakpoint
	s.access.Unlock()
	return breakpoint, nil
}

func isNumber(spec string) bool {
	lower := strings.ToLower(spec)
	if strings.HasPrefix(lower, "0x") {
		_, err := strconv.ParseUint(lower[2:], 16, 64)
		return err == nil
	}
	_, err := strconv.ParseUint(lower, 10, 64)
	return err == nil
}

func numberBase(spec string) int {
	if strings.HasPrefix(strings.ToLower(spec), "0x") {
		return 16
	}
	return 10
}

// isSourceLine tells a file:line from a method or a function: it ends in a colon and
// digits, and is no Objective-C method, whose selector may end in a colon.
func isSourceLine(spec string) bool {
	colon := strings.LastIndexByte(spec, ':')
	if colon <= 0 || colon == len(spec)-1 || strings.HasPrefix(spec, "-[") || strings.HasPrefix(spec, "+[") {
		return false
	}
	_, err := strconv.Atoi(spec[colon+1:])
	return err == nil
}

// resolveLine finds a source line's addresses in the loaded images whose debug information
// the store has.
func (s *Session) resolveLine(ctx context.Context, file string, line int) ([]uint64, int, error) {
	images, err := s.Images(ctx)
	if err != nil {
		return nil, 0, err
	}
	var addresses []uint64
	actual, withDebug := 0, 0
	for index := range images {
		image := &images[index]
		if s.store == nil || !s.store.Has(image.UUID) {
			continue
		}
		entry, err := s.tableOf(ctx, image)
		if err != nil || entry.table == nil || entry.table.Debug == nil {
			continue
		}
		withDebug++
		found, foundLine := entry.table.Debug.LineAddresses(file, line)
		for _, address := range found {
			addresses = append(addresses, address+image.Slide())
		}
		if foundLine != 0 && (actual == 0 || foundLine < actual) {
			actual = foundLine
		}
	}
	if withDebug == 0 {
		return nil, 0, E.New("no loaded image has debug information on this computer; add the build's dSYM or binary to the symbols first")
	}
	if len(addresses) == 0 {
		return nil, 0, E.New("no code for ", file, ":", line, " in the builds with debug information")
	}
	if actual == line {
		actual = 0
	}
	return addresses, actual, nil
}

// resolveFunction finds a function's addresses: in the builds of this computer by the name
// in their debug information or by symbol, then an Objective-C method by asking the runtime,
// then a library's exported function by asking the dynamic linker, both in the process.
func (s *Session) resolveFunction(ctx context.Context, thread uint64, name string) ([]uint64, error) {
	images, err := s.Images(ctx)
	if err != nil {
		return nil, err
	}
	var addresses []uint64
	for index := range images {
		image := &images[index]
		if s.store == nil || !s.store.Has(image.UUID) {
			continue
		}
		entry, err := s.tableOf(ctx, image)
		if err != nil || entry.table == nil {
			continue
		}
		slide := image.Slide()
		var found []uint64
		if debug := entry.table.Debug; debug != nil {
			found = debug.FunctionsNamed(name)
		}
		if len(found) == 0 {
			for _, address := range entry.table.Find(name) {
				if debug := entry.table.Debug; debug != nil {
					address = debug.PrologueEnd(address)
				}
				found = append(found, address)
			}
		}
		for _, address := range found {
			addresses = append(addresses, address+slide)
		}
	}
	if len(addresses) > 0 {
		slices.Sort(addresses)
		return addresses, nil
	}
	if strings.HasPrefix(name, "-[") || strings.HasPrefix(name, "+[") {
		address, err := s.methodAddress(ctx, thread, name)
		if err != nil {
			return nil, err
		}
		return []uint64{address}, nil
	}
	address, err := s.FunctionAddress(ctx, thread, name)
	if err != nil {
		return nil, err
	}
	if address == 0 {
		return nil, nil
	}
	return []uint64{address}, nil
}

// methodAddress asks the Objective-C runtime in the process for a method's implementation.
func (s *Session) methodAddress(ctx context.Context, thread uint64, method string) (uint64, error) {
	body := strings.TrimSuffix(method[2:], "]")
	className, selector, found := strings.Cut(body, " ")
	if !found || className == "" || selector == "" {
		return 0, E.New("an Objective-C method is written -[Class selector] or +[Class selector]")
	}
	class, err := s.class(ctx, thread, className)
	if err != nil {
		return 0, err
	}
	if class == 0 {
		return 0, E.New("the process has no class ", className)
	}
	if method[0] == '+' {
		// A class method is an instance method of the class's metaclass.
		if class, err = s.CallNamed(ctx, thread, "object_getClass", Value(class)); err != nil {
			return 0, err
		}
	}
	selectorPointer, err := s.selector(ctx, thread, selector)
	if err != nil {
		return 0, err
	}
	responds, err := s.CallNamed(ctx, thread, "class_respondsToSelector", Value(class), Value(selectorPointer))
	if err != nil {
		return 0, err
	}
	if responds&0xff == 0 {
		return 0, E.New(className, " has no method ", selector)
	}
	implementation, err := s.CallNamed(ctx, thread, "class_getMethodImplementation", Value(class), Value(selectorPointer))
	if err != nil {
		return 0, err
	}
	return s.client.StripPointer(implementation), nil
}

// RemoveBreakpoint takes a breakpoint away.
func (s *Session) RemoveBreakpoint(ctx context.Context, id int) error {
	// debugserver takes no request while a call into the process is in flight: the
	// breakpoint would be forgotten here and stay in the process.
	if s.Unresponsive() {
		return ErrUnresponsive
	}
	s.access.Lock()
	breakpoint, found := s.breakpoints[id]
	delete(s.breakpoints, id)
	s.access.Unlock()
	if !found {
		return E.New("no breakpoint ", id)
	}
	if s.Ended() {
		return nil
	}
	var failures []error
	for _, address := range breakpoint.Addresses {
		if err := s.removeSite(ctx, address); err != nil {
			failures = append(failures, err)
		}
	}
	return E.Errors(failures...)
}

// Breakpoints lists the breakpoints, in the order they were set.
func (s *Session) Breakpoints() []Breakpoint {
	s.access.Lock()
	defer s.access.Unlock()
	out := make([]Breakpoint, 0, len(s.breakpoints))
	for _, breakpoint := range s.breakpoints {
		out = append(out, *breakpoint)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// BreakpointAt answers the breakpoint at a process address, when one is there.
func (s *Session) BreakpointAt(address uint64) (Breakpoint, bool) {
	s.access.Lock()
	defer s.access.Unlock()
	for _, breakpoint := range s.breakpoints {
		if slices.Contains(breakpoint.Addresses, address) {
			return *breakpoint, true
		}
	}
	return Breakpoint{}, false
}
