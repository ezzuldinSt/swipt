package debugger

import (
	"context"
	"encoding/binary"
	"slices"
	"strconv"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
)

// ErrEnded is answered for a process that has exited or was let go.
var ErrEnded = E.New("the process has ended")

// ErrUnresponsive is answered while the process does not stop for the debugger: a call into
// it was under way when the system suspended it, as it does an app in the background or on
// a locked device. The debugger has it back, as it was before the call, once it runs again.
var ErrUnresponsive = E.New("the process does not answer the debugger: the system has suspended it, as it does an app in the background or on a locked device; the debugger has it back as soon as it runs again")

// insertSite puts a breakpoint at an address, counting the ones that share it.
func (s *Session) insertSite(ctx context.Context, address uint64) error {
	if s.sites[address] == 0 {
		if err := s.client.SetBreakpoint(ctx, address); err != nil {
			return err
		}
	}
	s.sites[address]++
	return nil
}

// removeSite lets go of one breakpoint at an address, taking it out with the last.
func (s *Session) removeSite(ctx context.Context, address uint64) error {
	switch count := s.sites[address]; {
	case count > 1:
		s.sites[address] = count - 1
	case count == 1:
		delete(s.sites, address)
		return s.client.RemoveBreakpoint(ctx, address)
	}
	return nil
}

// stepOffSites steps every thread that is stopped on one of the session's breakpoints past
// it: debugserver has no logic for that, so a thread resumed on a breakpoint would hit it
// again. The breakpoint is taken out, the thread runs one instruction alone, and the
// breakpoint goes back (LLDB's ThreadPlanStepOverBreakpoint). It answers a stop event when
// a step itself stopped for another reason, such as the instruction faulting.
func (s *Session) stepOffSites(ctx context.Context) (*debugserver.StopEvent, error) {
	stop := s.stop
	for index, thread := range stop.Threads {
		if index >= len(stop.ThreadPCs) {
			break
		}
		pc := stop.ThreadPCs[index]
		if s.sites[pc] == 0 {
			continue
		}
		event, err := s.stepOver(ctx, thread, pc)
		if err != nil {
			return nil, err
		}
		if event.Kind != debugserver.StopStopped || event.Reason() != debugserver.ReasonStep {
			return &event, nil
		}
	}
	return nil, nil
}

// stepOver runs one instruction of a thread that sits on a breakpoint at pc.
func (s *Session) stepOver(ctx context.Context, thread, pc uint64) (debugserver.StopEvent, error) {
	if err := s.client.RemoveBreakpoint(ctx, pc); err != nil {
		return debugserver.StopEvent{}, err
	}
	event, err := s.client.StepThread(thread, s.Output)
	if err != nil {
		return debugserver.StopEvent{}, err
	}
	if event.Kind == debugserver.StopStopped {
		if err = s.client.SetBreakpoint(ctx, pc); err != nil {
			return debugserver.StopEvent{}, err
		}
	}
	return event, nil
}

// arrive records a stop and counts the breakpoints it hit.
func (s *Session) arrive(event debugserver.StopEvent) debugserver.StopEvent {
	s.access.Lock()
	defer s.access.Unlock()
	s.stop = event
	// The stop an interrupt asked for is the signal it stops the process with. A stop for
	// anything else, a breakpoint reached as the interrupt was sent, leaves it pending.
	s.interrupted = s.interruptPending && event.Kind == debugserver.StopStopped && event.Reason() == debugserver.ReasonSignal
	if s.interrupted || event.Kind != debugserver.StopStopped {
		s.interruptPending = false
	}
	// The process ran: it may have loaded libraries since.
	s.imagesChecked = false
	s.cache.refused = false
	if !s.cache.present {
		s.cache.checked = false
	}
	if event.Kind != debugserver.StopStopped {
		s.ended = true
		return event
	}
	if event.Reason() == debugserver.ReasonBreakpoint {
		if pc, found := event.Registers[debugserver.RegisterPC]; found {
			for _, breakpoint := range s.breakpoints {
				for _, address := range breakpoint.Addresses {
					if address == pc {
						breakpoint.Hits++
					}
				}
			}
		}
	}
	return event
}

func (s *Session) checkStopped() error {
	s.access.Lock()
	defer s.access.Unlock()
	if s.ended {
		return ErrEnded
	}
	if s.recovering != nil {
		return ErrUnresponsive
	}
	return nil
}

// Unresponsive tells whether the process does not stop for the debugger, a call into it
// being in flight (ErrUnresponsive).
func (s *Session) Unresponsive() bool {
	s.access.Lock()
	defer s.access.Unlock()
	return s.recovering != nil
}

// Recover waits until the process answers the debugger again; it returns at once when it
// does already.
func (s *Session) Recover(ctx context.Context) error {
	s.access.Lock()
	recovering := s.recovering
	s.access.Unlock()
	if recovering == nil {
		return nil
	}
	select {
	case <-recovering:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Continue resumes the process until it stops again or ends. Interrupt, from another
// goroutine, stops it.
func (s *Session) Continue(ctx context.Context) (debugserver.StopEvent, error) {
	if err := s.checkStopped(); err != nil {
		return debugserver.StopEvent{}, err
	}
	if event, err := s.stepOffSites(ctx); err != nil {
		return debugserver.StopEvent{}, err
	} else if event != nil {
		return s.arrive(*event), nil
	}
	// A process stopped for a signal gets it as it goes on, as under LLDB: a plain continue
	// keeps the signal from it, so an app stopped at its abort went on past it. The signals
	// the debugger stops a process with or for are not the process's to get: SIGSTOP, which
	// an interrupt or an attach stops it with, SIGINT and SIGTRAP (LLDB suppresses the same
	// three, lldb/source/Plugins/Process/Utility/MacOSXSignals.cpp).
	var event debugserver.StopEvent
	var err error
	if stop := s.LastStop(); stop.Kind == debugserver.StopStopped && stop.Thread != 0 && deliveredSignals(stop.SignalNumber()) {
		event, err = s.client.ContinueWithSignal(stop.Thread, stop.SignalNumber(), s.Output)
	} else {
		event, err = s.client.Continue(s.Output)
	}
	// A signal that only tells the process something is handed to it and the process goes
	// on: stopping for each would freeze an app whenever the system continues it.
	for err == nil && event.Kind == debugserver.StopStopped && event.Thread != 0 {
		switch {
		case passedSignals[event.SignalNumber()]:
			event, err = s.client.ContinueWithSignal(event.Thread, event.SignalNumber(), s.Output)
			continue
		case s.atReturnTrap(event):
			// The breakpoint calls return to is at the program's entry point, which the
			// program itself reaches when a call was made before it began. It is no stop
			// of anyone's.
			event, err = s.stepOver(ctx, event.Thread, s.returnTrap)
			if err == nil && event.Kind == debugserver.StopStopped && event.Reason() == debugserver.ReasonStep {
				event, err = s.client.Continue(s.Output)
			}
			continue
		}
		break
	}
	if err != nil {
		return debugserver.StopEvent{}, err
	}
	return s.arrive(event), nil
}

// atReturnTrap tells whether a thread stopped at the breakpoint calls return to, and at no
// other breakpoint there.
func (s *Session) atReturnTrap(event debugserver.StopEvent) bool {
	pc := event.Registers[debugserver.RegisterPC]
	return s.returnTrap != 0 && pc == s.returnTrap && event.Reason() == debugserver.ReasonBreakpoint && s.sites[pc] == 1 && !s.userBreakpointAt(pc)
}

// passedSignals are the signals a process gets without the debugger stopping it: the ones
// LLDB neither stops for nor tells of on Darwin (lldb/source/Plugins/Process/Utility/
// MacOSXSignals.cpp): SIGPIPE, SIGALRM, SIGURG, SIGCONT, SIGCHLD, SIGIO, SIGVTALRM, SIGPROF
// and SIGWINCH.
var passedSignals = map[int]bool{13: true, 14: true, 16: true, 19: true, 20: true, 23: true, 26: true, 27: true, 28: true}

// deliveredSignals tells whether a signal the process stopped for is handed to it when it
// goes on.
func deliveredSignals(signal int) bool {
	switch signal {
	case 0, 2, 5, 17:
		return false
	}
	return true
}

// Interrupted tells whether the last stop is the one Interrupt asked for.
func (s *Session) Interrupted() bool {
	s.access.Lock()
	defer s.access.Unlock()
	return s.interrupted
}

// Interrupt stops the running process; the Continue under way answers the stop. The stop it
// asked for is told from another by arrive: the flag was set here before and cleared as a
// continue began, so an interrupt that found no running process left it set for a later
// stop, and one sent just before a continue began was forgotten.
func (s *Session) Interrupt() error {
	s.access.Lock()
	s.interruptPending = true
	s.access.Unlock()
	err := s.client.Interrupt()
	if err != nil {
		s.access.Lock()
		s.interruptPending = false
		s.access.Unlock()
	}
	return err
}

// StepInstruction runs one instruction of a thread, the others staying stopped.
func (s *Session) StepInstruction(ctx context.Context, thread uint64) (debugserver.StopEvent, error) {
	if err := s.checkStopped(); err != nil {
		return debugserver.StopEvent{}, err
	}
	registers, err := s.client.ReadRegisters(ctx, thread)
	if err != nil {
		return debugserver.StopEvent{}, err
	}
	var event debugserver.StopEvent
	if s.sites[registers.PC] > 0 {
		event, err = s.stepOver(ctx, thread, registers.PC)
	} else {
		event, err = s.client.StepThread(thread, s.Output)
	}
	if err != nil {
		return debugserver.StopEvent{}, err
	}
	return s.arrive(event), nil
}

// isCall tells whether an instruction calls a function: bl, blr and the authenticated
// forms of blr that arm64e code uses.
func isCall(instruction uint32) bool {
	switch {
	case instruction&0xfc000000 == 0x94000000: // bl
		return true
	case instruction&0xfffffc1f == 0xd63f0000: // blr
		return true
	case instruction&0xfffff800 == 0xd63f0800: // blraaz, blrabz
		return true
	case instruction&0xfffff800 == 0xd73f0800: // blraa, blrab
		return true
	}
	return false
}

// isReturn tells whether an instruction returns from a function: ret and the authenticated
// forms arm64e code uses.
func isReturn(instruction uint32) bool {
	switch {
	case instruction&0xfffffc1f == 0xd65f0000: // ret
		return true
	case instruction == 0xd65f0bff, instruction == 0xd65f0fff: // retaa, retab
		return true
	}
	return false
}

// runTo resumes the whole process until a thread reaches an address, where a breakpoint
// is put for the while. A stop elsewhere, at a breakpoint of the user's or for an exception,
// is answered as it is; another thread arriving at the address goes on.
func (s *Session) runTo(ctx context.Context, thread, address uint64, deeperThan uint64) (debugserver.StopEvent, error) {
	if err := s.insertSite(ctx, address); err != nil {
		return debugserver.StopEvent{}, err
	}
	defer func() {
		if !s.Ended() {
			_ = s.removeSite(context.WithoutCancel(ctx), address)
		}
	}()
	for {
		event, err := s.Continue(ctx)
		if err != nil || event.Kind != debugserver.StopStopped {
			return event, err
		}
		pc := event.Registers[debugserver.RegisterPC]
		if event.Reason() != debugserver.ReasonBreakpoint || pc != address {
			return event, nil
		}
		// The thread that was stepping, back in the frame it stepped in: a recursive call
		// reaches the address in a deeper frame, whose stack pointer is lower.
		if event.Thread == thread && event.Registers[debugserver.RegisterSP] >= deeperThan {
			return event, nil
		}
		if s.userBreakpointAt(address) {
			return event, nil
		}
	}
}

func (s *Session) userBreakpointAt(address uint64) bool {
	s.access.Lock()
	defer s.access.Unlock()
	for _, breakpoint := range s.breakpoints {
		if slices.Contains(breakpoint.Addresses, address) {
			return true
		}
	}
	return false
}

// StepKind is how far a step goes.
type StepKind int

const (
	// StepOver runs to the next source line, running the functions the line calls.
	StepOver StepKind = iota
	// StepInto runs to the next source line, stopping in a function the line calls when
	// its source is known.
	StepInto
	// StepOut runs until the function returns to its caller.
	StepOut
)

// stepBudget bounds the instructions a line step runs one by one, and stepTime its time.
const (
	stepBudget = 4000
	stepTime   = 30 * time.Second
)

// Step moves a thread by a source line, or out of its function. A thread in code with no
// line information steps one instruction, over a call. The stop it answers is a step's
// unless something else stopped the process first.
func (s *Session) Step(ctx context.Context, thread uint64, kind StepKind) (debugserver.StopEvent, error) {
	if err := s.checkStopped(); err != nil {
		return debugserver.StopEvent{}, err
	}
	registers, err := s.client.ReadRegisters(ctx, thread)
	if err != nil {
		return debugserver.StopEvent{}, err
	}
	origin := s.Symbolicate(ctx, registers.PC, false)
	if kind == StepOut {
		return s.stepOut(ctx, thread, registers, origin)
	}
	deadline := time.Now().Add(stepTime)
	startSP := registers.SP
	for range stepBudget {
		if ctx.Err() != nil {
			return debugserver.StopEvent{}, ctx.Err()
		}
		code, err := s.client.ReadMemory(ctx, registers.PC, 4)
		if err != nil || len(code) < 4 {
			return debugserver.StopEvent{}, E.Cause(err, "read the instruction at 0x", strconv.FormatUint(registers.PC, 16))
		}
		var event debugserver.StopEvent
		returning := isReturn(binary.LittleEndian.Uint32(code))
		if isCall(binary.LittleEndian.Uint32(code)) && kind == StepOver {
			// The call runs whole, with every thread, to the instruction after it.
			event, err = s.runTo(ctx, thread, registers.PC+4, registers.SP)
			if err != nil || event.Kind != debugserver.StopStopped {
				return event, err
			}
			if event.Thread != thread || event.Registers[debugserver.RegisterPC] != registers.PC+4 {
				return event, nil
			}
		} else {
			event, err = s.StepInstruction(ctx, thread)
			if err != nil || event.Kind != debugserver.StopStopped {
				return event, err
			}
			if event.Thread != thread || event.Reason() != debugserver.ReasonStep {
				return event, nil
			}
		}
		registers = event.GeneralRegisters()
		here := s.Symbolicate(ctx, registers.PC, false)
		switch {
		case origin.Line == 0:
			// No lines to go by: one instruction is the step.
			return s.asStep(event), nil
		case here.Line == 0 && returning:
			// The function returned to a caller that has no lines: the step ends there, as a
			// step out does. The link register still holds this very address, so running on
			// to it, as for a function stepped into, resumed the whole process until the
			// caller next came by this place, if it ever did.
			return s.asStep(event), nil
		case here.Line == 0:
			// In code without lines: a function the line called into, or a stub on the way
			// to it. Stepping into it means running it to its return.
			if registers.SP < startSP || here.Function != origin.Function {
				returnAddress := s.client.StripPointer(registers.LR)
				event, err = s.runTo(ctx, thread, returnAddress, registers.SP)
				if err != nil || event.Kind != debugserver.StopStopped || event.Thread != thread || event.Registers[debugserver.RegisterPC] != returnAddress {
					return event, err
				}
				registers = event.GeneralRegisters()
				here = s.Symbolicate(ctx, registers.PC, false)
				if here.Line != 0 && (here.Line != origin.Line || here.File != origin.File || here.Function != origin.Function) {
					return s.asStep(event), nil
				}
			}
		case here.Line != origin.Line || here.File != origin.File || here.Function != origin.Function:
			// A new line, or a function with lines: stepped into it, or back in the caller.
			if here.Function != origin.Function && here.Offset == 0 {
				// At the entry of a function stepped into: go on to the end of its prologue.
				if end := s.prologueEnd(ctx, registers.PC); end != registers.PC {
					if event, err = s.runTo(ctx, thread, end, 0); err != nil || !stoppedAt(event, thread, end) {
						return event, err
					}
				}
			}
			return s.asStep(event), nil
		}
		if time.Now().After(deadline) {
			return s.asStep(event), nil
		}
	}
	return s.asStep(s.LastStop()), nil
}

// stoppedAt tells whether a thread stopped at an address.
func stoppedAt(event debugserver.StopEvent, thread, address uint64) bool {
	return event.Kind == debugserver.StopStopped && event.Thread == thread && event.Registers[debugserver.RegisterPC] == address
}

// asStep marks a stop that ended a step at a temporary breakpoint as the step it is.
func (s *Session) asStep(event debugserver.StopEvent) debugserver.StopEvent {
	if event.Kind == debugserver.StopStopped && event.Reason() == debugserver.ReasonBreakpoint && !s.userBreakpointAt(event.Registers[debugserver.RegisterPC]) {
		event.ExceptionData = []uint64{1, 0}
		s.access.Lock()
		s.stop = event
		s.access.Unlock()
	}
	return event
}

// prologueEnd answers the address after the prologue of the function that starts at a
// process address, when its debug information tells; the address itself otherwise.
func (s *Session) prologueEnd(ctx context.Context, address uint64) uint64 {
	image, found := s.imageAt(ctx, address)
	if !found {
		return address
	}
	entry, err := s.tableOf(ctx, image)
	if err != nil || entry.table == nil || entry.table.Debug == nil {
		return address
	}
	slide := image.Slide()
	return entry.table.Debug.PrologueEnd(address-slide) + slide
}

// stepOut runs until the function the thread is in returns: to the return address its frame
// record holds, or the link register for a function that has not set its frame up.
func (s *Session) stepOut(ctx context.Context, thread uint64, registers debugserver.Registers, origin Frame) (debugserver.StopEvent, error) {
	returnAddress := s.client.StripPointer(registers.LR)
	// The caller's frame is above this one, so its stack pointer is greater. A function
	// that has not set its frame up may not have moved the stack pointer yet, as one
	// stopped at its first instruction: its caller's is then the same.
	above := registers.SP
	if s.frameReady(ctx, origin) {
		data, err := s.client.ReadMemory(ctx, registers.FP, 16)
		if err != nil || len(data) < 16 {
			return debugserver.StopEvent{}, E.Cause(err, "read the frame at 0x", strconv.FormatUint(registers.FP, 16))
		}
		returnAddress = s.client.StripPointer(binary.LittleEndian.Uint64(data[8:]))
		above = registers.SP + 1
	}
	if returnAddress == 0 {
		return debugserver.StopEvent{}, E.New("the frame has no caller to return to")
	}
	event, err := s.runTo(ctx, thread, returnAddress, above)
	// A stop elsewhere is what it is: a trap instruction the function ran into on the way
	// was told as the end of the step.
	if err != nil || !stoppedAt(event, thread, returnAddress) {
		return event, err
	}
	return s.asStep(event), nil
}

// Detach lets the process go on without the debugger, taking the breakpoints out first.
func (s *Session) Detach(ctx context.Context) error {
	if s.Ended() {
		s.releaseCache(ctx)
		return s.client.Close()
	}
	// A process with a call in flight would go on from the middle of it.
	if s.Unresponsive() {
		return ErrUnresponsive
	}
	s.releaseCache(ctx)
	for address := range s.sites {
		_ = s.client.RemoveBreakpoint(ctx, address)
	}
	err := s.client.Detach(ctx)
	s.access.Lock()
	s.ended = true
	s.access.Unlock()
	return E.Errors(err, s.client.Close())
}

// Kill ends the process.
func (s *Session) Kill(ctx context.Context) error {
	s.closeCache()
	if s.Ended() {
		return s.client.Close()
	}
	// debugserver takes no request while the process does not stop for it.
	if s.Unresponsive() {
		return ErrUnresponsive
	}
	err := s.client.Kill(ctx)
	s.access.Lock()
	s.ended = true
	s.access.Unlock()
	return E.Errors(err, s.client.Close())
}
