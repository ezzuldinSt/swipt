package debugger

import (
	"context"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
	"github.com/swipt-automation/swipt/internal/symbols"
)

const (
	// frameRecordSize is the size of a frame record: the caller's frame pointer and the
	// return address a function saves at the top of its frame.
	frameRecordSize = 16
	// stackAhead is the most of a frame's stack read in one read before its variables,
	// most of which lie in it, and variableRead the most read for one variable.
	stackAhead   = 16 << 10
	variableRead = 4096

	registerFramePointer = 29
	registerStackPointer = 31
)

// VariableValue is a parameter or a variable of a frame with its value.
type VariableValue struct {
	Name string
	// Type is the type as the source writes it.
	Type string
	// Value is the value as a debugger shows it, or, in angle brackets, why there is none.
	Value string
	// Parameter tells a parameter of the function from a variable declared in it.
	Parameter bool
	// Address is where the variable lives when it is in memory, 0 for one in a register.
	Address uint64
	// Object is the object of the Objective-C or the Swift runtime the variable refers to,
	// which Describe tells more of; 0 when it refers to none.
	Object uint64
}

// FrameVariables is the variables in scope at a frame of a thread's stack.
type FrameVariables struct {
	Frame     Frame
	Variables []VariableValue
}

// Text writes the variables one a line: `name: type = value`.
func (v *FrameVariables) Text() string {
	if len(v.Variables) == 0 {
		return "no variables in scope"
	}
	var text strings.Builder
	for index, variable := range v.Variables {
		if index > 0 {
			text.WriteByte('\n')
		}
		text.WriteString(variable.Name + ": " + variable.Type + " = " + variable.Value)
	}
	return text.String()
}

// frameRegisters answers what is known of the registers of a frame of a walked stack, by
// the numbers debug information gives them. The innermost frame has the thread's. A frame
// that called another has its frame pointer, from the chain of frame records, and its
// stack pointer: a function of this platform keeps its frame record at the top of its
// frame, so its caller's stack pointer at the call is the record's end. The registers a
// called function must preserve are not recovered, so the others are not known there.
func frameRegisters(registers debugserver.Registers, frames []Frame, index int) func(number int) (uint64, bool) {
	if index == 0 {
		return func(number int) (uint64, bool) {
			if number < 0 || number > registerStackPointer {
				return 0, false
			}
			return registers.Get(number)
		}
	}
	frame, called := frames[index], frames[index-1]
	return func(number int) (uint64, bool) {
		switch number {
		case registerFramePointer:
			return frame.FrameAddress, frame.FrameAddress != 0
		case registerStackPointer:
			if called.FrameAddress != 0 && called.FrameAddress != frame.FrameAddress {
				return called.FrameAddress + frameRecordSize, true
			}
			// The innermost function has made no frame. At its first instruction the
			// stack pointer is still its caller's.
			if index == 1 && called.Function != "" && called.Offset == 0 {
				return registers.SP, true
			}
		}
		return 0, false
	}
}

// frameCFA answers a frame's canonical frame address, the stack pointer before the call
// that made it: the end of its frame record, or, for the innermost function at its first
// instruction, the stack pointer as it is.
func frameCFA(registers debugserver.Registers, frames []Frame, index int) (uint64, bool) {
	frame := frames[index]
	if index > 0 {
		return frame.FrameAddress + frameRecordSize, frame.FrameAddress != 0
	}
	if len(frames) > 1 && frames[1].FrameAddress != frame.FrameAddress && frame.FrameAddress != 0 {
		return frame.FrameAddress + frameRecordSize, true
	}
	if frame.Function != "" && frame.Offset == 0 {
		return registers.SP, true
	}
	return 0, false
}

// frameMachine is a frame as the locations of its variables see it. The frame's part of
// the stack, from its stack pointer to the end of its frame record, is read at once, so
// the variables in it cost no read each.
func (s *Session) frameMachine(ctx context.Context, registers debugserver.Registers, frames []Frame, index int, slide uint64) *symbols.Machine {
	machine := &symbols.Machine{Register: frameRegisters(registers, frames, index), Slide: slide}
	machine.CFA, machine.HasCFA = frameCFA(registers, frames, index)
	var stackStart uint64
	var stack []byte
	low, known := machine.Register(registerStackPointer)
	high := frames[index].FrameAddress + frameRecordSize
	if known && frames[index].FrameAddress != 0 && high > low && high-low <= stackAhead {
		if data, err := s.client.ReadMemory(ctx, low, int(high-low)); err == nil {
			stackStart, stack = low, data
		}
	}
	machine.Read = func(address uint64, length int) ([]byte, error) {
		length = min(length, variableRead)
		if address >= stackStart && address-stackStart+uint64(length) <= uint64(len(stack)) {
			return stack[address-stackStart : address-stackStart+uint64(length)], nil
		}
		return s.client.ReadMemory(ctx, address, length)
	}
	return machine
}

// Variables reads the parameters and the variables in scope at a frame of a thread's
// stack, the innermost frame being 0. The frame's binary must have its debug information
// on this computer. A variable whose value cannot be told, as one the compiler removed or
// keeps in a register this frame does not know, says so in place of its value.
func (s *Session) Variables(ctx context.Context, thread debugserver.Thread, frameIndex int) (*FrameVariables, error) {
	if frameIndex < 0 {
		return nil, E.New("a frame's number is not negative")
	}
	if err := s.checkStopped(); err != nil {
		return nil, err
	}
	// The frame after the one asked for tells whether the innermost function has its own
	// frame record yet.
	frames := s.Backtrace(ctx, thread, frameIndex+2)
	if frameIndex >= len(frames) {
		return nil, E.New("the thread's stack has ", len(frames), " frames")
	}
	frame := frames[frameIndex]
	image, found := s.imageAt(ctx, frame.Address)
	if !found {
		return nil, E.New("the frame's address 0x", strconv.FormatUint(frame.Address, 16), " is in no image of the process")
	}
	entry, err := s.tableOf(ctx, image)
	if err != nil {
		return nil, err
	}
	if entry.table == nil || entry.table.Debug == nil {
		return nil, E.New(image.Name(), " has no debug information on this computer: its variables need the build's dSYM among the symbols")
	}
	slide := image.Slide()
	address := frame.Address - slide
	if frameIndex > 0 {
		// A frame that called another is at the instruction after its call, which may be
		// of the next line or block: the call itself tells what is in scope.
		address--
	}
	variables, base, err := entry.table.Debug.Variables(address)
	if err != nil {
		return nil, err
	}
	machine := s.frameMachine(ctx, thread.Registers, frames, frameIndex, slide)
	result := &FrameVariables{Frame: frame}
	for index := range variables {
		variable := &variables[index]
		value := variable.Value(address, machine, base)
		typeName := "?"
		if variable.Type != nil {
			typeName = variable.Type.Name
		}
		result.Variables = append(result.Variables, VariableValue{
			Name: variable.Name, Type: typeName, Value: value.Text, Parameter: variable.Parameter,
			Address: value.Address, Object: value.Object,
		})
	}
	return result, nil
}
