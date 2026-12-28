package debugger

import (
	"context"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
)

// The waits of a call into the process, which a test shortens.
var (
	// interruptWait is how long the process may take to stop when a call asks it to. A
	// process the system has suspended, as it does an app in the background or on a locked
	// device, does not stop until it runs again.
	interruptWait = 5 * time.Second
	// callTimeout is how long a function called in the process may run, and callAlone how
	// long its thread runs alone before the others run too.
	callTimeout = 10 * time.Second
	callAlone   = 1500 * time.Millisecond
)

const (
	// redZone is the stack below the stack pointer a function may use without moving it
	// (the arm64 ABI on Apple platforms), which a call made on a stopped thread leaves alone.
	redZone = 128
	// scratchSize is the memory the session keeps in the process for the strings it passes.
	scratchSize = 64 << 10
	// rtldDefault is dlsym's handle for every loaded image, (void *)-2.
	rtldDefault = ^uint64(1)
	// textLimit bounds a string read from the process.
	textLimit = 256 << 10
)

// Argument is an argument of a call into the process: a value, or a text the session
// writes into the process and passes by pointer.
type Argument struct {
	value  uint64
	text   string
	isText bool
}

// Value passes an integer or a pointer.
func Value(value uint64) Argument {
	return Argument{value: value}
}

// Text passes a pointer to a NUL-terminated string.
func Text(text string) Argument {
	return Argument{text: text, isText: true}
}

// callState is what calls into the process keep between them.
type callState struct {
	// scratch is memory allocated in the process, and used how much of it holds strings of
	// the call under way.
	scratch, used uint64
	// functions are the addresses the dynamic linker answered, by name, and selectors and
	// classes what the Objective-C runtime answered.
	functions map[string]uint64
	selectors map[string]uint64
	classes   map[string]uint64
	// patience is how long a call may run that is known to take longer than others.
	patience time.Duration
	// depth counts the calls under way: what a call does to name where it stopped must not
	// call into the process again.
	depth int
}

// selector answers the Objective-C selector of a name.
func (s *Session) selector(ctx context.Context, thread uint64, name string) (uint64, error) {
	if value, known := s.calls.selectors[name]; known {
		return value, nil
	}
	value, err := s.CallNamed(ctx, thread, "sel_registerName", Text(name))
	if err != nil {
		return 0, err
	}
	if s.calls.selectors == nil {
		s.calls.selectors = make(map[string]uint64)
	}
	s.calls.selectors[name] = value
	return value, nil
}

// class answers the Objective-C class of a name, 0 when the process has none.
func (s *Session) class(ctx context.Context, thread uint64, name string) (uint64, error) {
	if value, known := s.calls.classes[name]; known {
		return value, nil
	}
	value, err := s.CallNamed(ctx, thread, "objc_getClass", Text(name))
	if err != nil {
		return 0, err
	}
	if value != 0 {
		if s.calls.classes == nil {
			s.calls.classes = make(map[string]uint64)
		}
		s.calls.classes[name] = value
	}
	return value, nil
}

// trap answers the address calls return to, where a breakpoint stands for the session's
// life: the executable's entry point, which runs once (LLDB's ThreadPlanCallFunction).
func (s *Session) trap(ctx context.Context) (uint64, error) {
	if s.returnTrap != 0 {
		return s.returnTrap, nil
	}
	address, err := s.EntryAddress(ctx)
	if err != nil {
		return 0, err
	}
	if err = s.insertSite(ctx, address); err != nil {
		return 0, E.Cause(err, "set the breakpoint calls return to")
	}
	s.returnTrap = address
	return address, nil
}

// EntryAddress is the process address of the executable's entry point, its main function.
func (s *Session) EntryAddress(ctx context.Context) (uint64, error) {
	image, err := s.mainImage(ctx)
	if err != nil {
		return 0, err
	}
	entry, err := s.tableOf(ctx, image)
	if err != nil {
		return 0, err
	}
	address := entry.table.Binary.Entry
	if address == 0 {
		return 0, E.New("the executable names no entry point")
	}
	return address + image.Slide(), nil
}

// Call calls a function in the stopped process on one of its threads, with up to eight
// integer or pointer arguments, and answers what it returns. The thread's registers are put
// back after it, so the process is as it was but for what the function did. A call that
// faults or does not return is abandoned with the registers restored.
func (s *Session) Call(ctx context.Context, thread, function uint64, arguments ...uint64) (uint64, error) {
	if err := s.checkStopped(); err != nil {
		return 0, err
	}
	if len(arguments) > 8 {
		return 0, E.New("a call takes at most 8 arguments")
	}
	s.calls.depth++
	defer func() { s.calls.depth-- }()
	trap, err := s.trap(ctx)
	if err != nil {
		return 0, err
	}
	saved, registers, err := s.client.SaveAndReadRegisters(ctx, thread)
	if err != nil {
		return 0, E.Cause(err, "save the thread's registers")
	}
	restore := func() error {
		return s.client.RestoreRegisters(context.WithoutCancel(ctx), thread, saved)
	}
	stack := (registers.SP - redZone - 256) &^ 15
	writes := map[int]uint64{debugserver.RegisterLR: trap, debugserver.RegisterSP: stack, debugserver.RegisterPC: function}
	for index, argument := range arguments {
		writes[index] = argument
	}
	if err = s.client.WriteRegisters(ctx, thread, writes); err != nil {
		return 0, E.Errors(E.Cause(err, "set up the call"), restore())
	}
	type outcome struct {
		event debugserver.StopEvent
		err   error
	}
	run := func(alone bool) chan outcome {
		done := make(chan outcome, 1)
		go func() {
			var event debugserver.StopEvent
			var err error
			if alone {
				event, err = s.client.ContinueThread(thread, s.Output)
			} else {
				event, err = s.client.Continue(s.Output)
			}
			done <- outcome{event, err}
		}()
		return done
	}
	arrived := func(event debugserver.StopEvent) bool {
		return event.Kind == debugserver.StopStopped && event.Thread == thread && event.Registers[debugserver.RegisterPC] == trap
	}
	deadline := time.NewTimer(max(callTimeout, s.calls.patience))
	defer deadline.Stop()
	// The thread runs alone first, so the rest of the process stays as it stopped. A
	// function that waits for a lock another thread holds does not finish that way: after a
	// moment every thread runs, as LLDB does (ThreadPlanCallFunction with a timeout).
	// stopNow asks the process to stop and waits for it. A process that does not stop is
	// left with the call in flight: the session answers nothing more until it does, when
	// the thread's registers are put back.
	stopNow := func(done chan outcome) (outcome, bool) {
		_ = s.client.Interrupt()
		wait := time.NewTimer(interruptWait)
		defer wait.Stop()
		select {
		case result := <-done:
			return result, true
		case <-wait.C:
		}
		recovered := make(chan struct{})
		s.access.Lock()
		s.recovering = recovered
		s.access.Unlock()
		go func() {
			result := <-done
			switch {
			case result.err != nil:
				s.access.Lock()
				s.ended = true
				s.access.Unlock()
			case result.event.Kind != debugserver.StopStopped:
				s.arrive(result.event)
			default:
				_ = restore()
			}
			s.access.Lock()
			s.recovering = nil
			s.access.Unlock()
			close(recovered)
		}()
		return outcome{}, false
	}
	var result outcome
	var stopped bool
	timedOut := false
	done := run(true)
	alone := time.NewTimer(callAlone)
	defer alone.Stop()
	select {
	case result = <-done:
	case <-alone.C:
		if result, stopped = stopNow(done); !stopped {
			return 0, ErrUnresponsive
		}
		if result.err == nil && !arrived(result.event) && result.event.Kind == debugserver.StopStopped && result.event.Reason() == debugserver.ReasonSignal {
			for {
				done = run(false)
				select {
				case result = <-done:
				case <-deadline.C:
					timedOut = true
				case <-ctx.Done():
					timedOut = true
				}
				if timedOut {
					if result, stopped = stopNow(done); !stopped {
						return 0, ErrUnresponsive
					}
					break
				}
				// Another thread reaching a breakpoint meanwhile is stepped past it and the
				// call goes on; anything else ends the call.
				if result.err != nil || arrived(result.event) || result.event.Kind != debugserver.StopStopped || result.event.Reason() != debugserver.ReasonBreakpoint || result.event.Thread == thread {
					break
				}
				pc := result.event.Registers[debugserver.RegisterPC]
				if s.sites[pc] == 0 {
					break
				}
				if _, err = s.stepOver(ctx, result.event.Thread, pc); err != nil {
					result.err = err
					break
				}
			}
		}
	case <-ctx.Done():
		timedOut = true
		if result, stopped = stopNow(done); !stopped {
			return 0, ErrUnresponsive
		}
	}
	if result.err != nil {
		return 0, result.err
	}
	event := result.event
	if event.Kind != debugserver.StopStopped {
		s.arrive(event)
		return 0, E.New("the process ", event.Text(), " during the call")
	}
	returned := arrived(event)
	value := event.Registers[0]
	var where string
	if !returned {
		// Where the call got to, read before the registers go back.
		if state, stateErr := s.client.ReadRegisters(ctx, thread); stateErr == nil {
			where = s.Symbolicate(ctx, state.PC, false).Text()
		}
	}
	if err = restore(); err != nil {
		return 0, E.Cause(err, "restore the thread's registers after the call")
	}
	switch {
	case timedOut && !returned:
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, E.New("the call did not return within ", callTimeout, " and was at ", where, "; it may wait for a thread that is stopped")
	case !returned:
		return 0, E.New("the call stopped with ", event.Text(), " at ", where)
	}
	return value, nil
}

// allocate answers memory in the process for a string of a call.
func (s *Session) allocate(ctx context.Context, size uint64) (uint64, error) {
	if s.calls.scratch == 0 {
		reply, err := s.client.Conn().Request(ctx, "_M"+strconv.FormatUint(scratchSize, 16)+",rw")
		if err != nil {
			return 0, E.Cause(err, "allocate memory in the process")
		}
		address, err := strconv.ParseUint(reply, 16, 64)
		if err != nil || address == 0 {
			return 0, E.New("allocate memory in the process: ", reply)
		}
		s.calls.scratch = address
	}
	size = (size + 15) &^ 15
	if s.calls.used+size > scratchSize {
		return 0, E.New("the strings of the call exceed ", scratchSize, " bytes")
	}
	address := s.calls.scratch + s.calls.used
	s.calls.used += size
	return address, nil
}

// CallAt calls a function with arguments that may be texts.
func (s *Session) CallAt(ctx context.Context, thread, function uint64, arguments ...Argument) (uint64, error) {
	s.calls.used = 0
	values := make([]uint64, len(arguments))
	for index, argument := range arguments {
		if !argument.isText {
			values[index] = argument.value
			continue
		}
		address, err := s.allocate(ctx, uint64(len(argument.text))+1)
		if err != nil {
			return 0, err
		}
		if err = s.client.WriteMemory(ctx, address, append([]byte(argument.text), 0)); err != nil {
			return 0, E.Cause(err, "write a string of the call")
		}
		values[index] = address
	}
	return s.Call(ctx, thread, function, values...)
}

// CallNamed calls a function the dynamic linker finds by name, such as one of the
// Objective-C runtime.
func (s *Session) CallNamed(ctx context.Context, thread uint64, name string, arguments ...Argument) (uint64, error) {
	function, err := s.FunctionAddress(ctx, thread, name)
	if err != nil {
		return 0, err
	}
	if function == 0 {
		return 0, E.New("the process has no function ", name)
	}
	return s.CallAt(ctx, thread, function, arguments...)
}

// dyldLibrary is the library that holds dlsym.
const dyldLibrary = "/usr/lib/system/libdyld.dylib"

// FunctionAddress finds an exported function by name with the process's own dlsym, which
// is itself found in libdyld's symbols; 0 when the process has none of that name.
func (s *Session) FunctionAddress(ctx context.Context, thread uint64, name string) (uint64, error) {
	if s.calls.functions == nil {
		s.calls.functions = make(map[string]uint64)
	}
	if address, known := s.calls.functions[name]; known {
		return address, nil
	}
	lookup, known := s.calls.functions["dlsym"]
	if !known {
		images, err := s.Images(ctx)
		if err != nil {
			return 0, err
		}
		for index := range images {
			if images[index].Path != dyldLibrary {
				continue
			}
			entry, err := s.tableOf(ctx, &images[index])
			if err != nil {
				return 0, err
			}
			if err = entry.table.LoadNames(); err != nil {
				return 0, E.Cause(err, "read the names of ", dyldLibrary)
			}
			if found := entry.table.Find("dlsym"); len(found) > 0 {
				lookup = found[0] + images[index].Slide()
			}
			break
		}
		if lookup == 0 {
			return 0, E.New("dlsym was not found in the process")
		}
		s.calls.functions["dlsym"] = lookup
	}
	if name == "dlsym" {
		return lookup, nil
	}
	address, err := s.CallAt(ctx, thread, lookup, Value(rtldDefault), Text(name))
	if err != nil {
		return 0, E.Cause(err, "look up ", name)
	}
	address = s.client.StripPointer(address)
	// Only what was found is kept: a function of a library the process loads later is
	// looked up again.
	if address != 0 {
		s.calls.functions[name] = address
	}
	return address, nil
}

// lowestObject is the lowest address an object can be at: a 64-bit process maps nothing in
// its first four gigabytes, and an object kept in its pointer has the pointer's top bit set.
const lowestObject = 1 << 32

// Describe answers an Objective-C object's debug description, as a debugger's `po` does:
// the object's debugDescription, read as UTF-8. A value that can be no object, as the
// number or the truth value a message returns, is written as the number it is.
func (s *Session) Describe(ctx context.Context, thread, object uint64) (string, error) {
	if object == 0 {
		return "nil", nil
	}
	if object < lowestObject {
		return strconv.FormatUint(object, 10) + " (0x" + strconv.FormatUint(object, 16) + "), a number: no object is at that address", nil
	}
	send, err := s.FunctionAddress(ctx, thread, "objc_msgSend")
	if err != nil {
		return "", err
	}
	selector, err := s.selector(ctx, thread, "debugDescription")
	if err != nil {
		return "", err
	}
	description, err := s.Call(ctx, thread, send, object, selector)
	if err != nil {
		return "", err
	}
	if description == 0 {
		return "nil", nil
	}
	return s.stringOf(ctx, thread, description)
}

// stringOf reads an NSString in the process as UTF-8.
func (s *Session) stringOf(ctx context.Context, thread, text uint64) (string, error) {
	send, err := s.FunctionAddress(ctx, thread, "objc_msgSend")
	if err != nil {
		return "", err
	}
	selector, err := s.selector(ctx, thread, "UTF8String")
	if err != nil {
		return "", err
	}
	pointer, err := s.Call(ctx, thread, send, text, selector)
	if err != nil {
		return "", err
	}
	if pointer == 0 {
		return "", nil
	}
	return s.client.ReadCString(ctx, s.client.StripPointer(pointer), textLimit)
}

// Evaluate answers the description of what an Objective-C expression of one message
// evaluates to, such as [UIApplication sharedApplication] or [0x10489f200 title]: the
// receiver is a class name or an address, and the arguments are addresses or numbers.
func (s *Session) Evaluate(ctx context.Context, thread uint64, expression string) (string, error) {
	expression = strings.TrimSpace(expression)
	if !strings.HasPrefix(expression, "[") {
		// An address, or a register's value given as a number: describe the object there.
		if !isNumber(expression) {
			return "", E.New("an expression is an object's address or one message, [receiver selector] or [receiver name:argument ...]")
		}
		object, _ := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(expression), "0x"), numberBase(expression), 64)
		return s.Describe(ctx, thread, object)
	}
	value, err := s.send(ctx, thread, expression)
	if err != nil {
		return "", err
	}
	return s.Describe(ctx, thread, value)
}

// send evaluates one message, whose receiver may be a message itself.
func (s *Session) send(ctx context.Context, thread uint64, expression string) (uint64, error) {
	expression = strings.TrimSpace(expression)
	if !strings.HasPrefix(expression, "[") || !strings.HasSuffix(expression, "]") {
		return 0, E.New("a message is written [receiver selector]")
	}
	parts, err := splitMessage(expression[1 : len(expression)-1])
	if err != nil {
		return 0, err
	}
	receiver, err := s.operand(ctx, thread, parts[0], true)
	if err != nil {
		return 0, err
	}
	var selector strings.Builder
	arguments := []uint64{receiver, 0}
	if len(parts) == 2 && !strings.Contains(parts[1], ":") {
		selector.WriteString(parts[1])
	} else {
		for _, part := range parts[1:] {
			name, value, found := strings.Cut(part, ":")
			if !found {
				return 0, E.New("the message part ", strconv.Quote(part), " needs a colon and an argument")
			}
			selector.WriteString(name + ":")
			argument, err := s.operand(ctx, thread, value, false)
			if err != nil {
				return 0, err
			}
			arguments = append(arguments, argument)
		}
	}
	if len(arguments) > 8 {
		return 0, E.New("a message takes at most 6 arguments here")
	}
	if arguments[1], err = s.selector(ctx, thread, selector.String()); err != nil {
		return 0, err
	}
	send, err := s.FunctionAddress(ctx, thread, "objc_msgSend")
	if err != nil {
		return 0, err
	}
	return s.Call(ctx, thread, send, arguments...)
}

// operand evaluates a receiver or an argument: a nested message, a number, nil, a string
// literal @"..." or, for a receiver, a class name.
func (s *Session) operand(ctx context.Context, thread uint64, text string, receiver bool) (uint64, error) {
	text = strings.TrimSpace(text)
	switch {
	case strings.HasPrefix(text, "["):
		return s.send(ctx, thread, text)
	case text == "nil" || text == "NULL" || text == "NO" || text == "false":
		return 0, nil
	case text == "YES" || text == "true":
		return 1, nil
	case isNumber(text):
		value, _ := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(text), "0x"), numberBase(text), 64)
		return value, nil
	case strings.HasPrefix(text, `@"`) && strings.HasSuffix(text, `"`) && len(text) >= 3:
		class, err := s.class(ctx, thread, "NSString")
		if err != nil {
			return 0, err
		}
		selector, err := s.selector(ctx, thread, "stringWithUTF8String:")
		if err != nil {
			return 0, err
		}
		send, err := s.FunctionAddress(ctx, thread, "objc_msgSend")
		if err != nil {
			return 0, err
		}
		return s.CallAt(ctx, thread, send, Value(class), Value(selector), Text(text[2:len(text)-1]))
	case receiver:
		class, err := s.class(ctx, thread, text)
		if err != nil {
			return 0, err
		}
		if class == 0 {
			return 0, E.New("the process has no class ", text)
		}
		return class, nil
	}
	return 0, E.New("the argument ", strconv.Quote(text), " is not a number, nil, a string literal or a message")
}

// splitMessage splits a message's inside into its receiver and its parts at the spaces
// outside brackets and string literals: "receiver selector" or "receiver name:argument ...".
func splitMessage(text string) ([]string, error) {
	var parts []string
	depth, start, quoted := 0, -1, false
	for index, r := range text {
		switch {
		case r == '"':
			quoted = !quoted
		case quoted:
		case r == '[':
			depth++
		case r == ']':
			depth--
			if depth < 0 {
				return nil, E.New("an unmatched ] in the message")
			}
		case (r == ' ' || r == '\t') && depth == 0:
			if start >= 0 {
				parts = append(parts, text[start:index])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = index
		}
	}
	if depth != 0 || quoted {
		return nil, E.New("an unfinished bracket or string in the message")
	}
	if start >= 0 {
		parts = append(parts, text[start:])
	}
	// "name: argument" with a space after the colon belongs together.
	var joined []string
	for _, part := range parts {
		if len(joined) > 1 && strings.HasSuffix(joined[len(joined)-1], ":") {
			joined[len(joined)-1] += part
			continue
		}
		joined = append(joined, part)
	}
	if len(joined) < 2 {
		return nil, E.New("a message needs a receiver and a selector")
	}
	return joined, nil
}
