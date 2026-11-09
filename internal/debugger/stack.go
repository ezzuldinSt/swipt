package debugger

import (
	"context"
	"encoding/binary"

	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
)

const (
	// frameLimit is the most frames a backtrace walks.
	frameLimit = 256
	// prologueScan is how many instructions from a function's start are looked at for the
	// one that sets its frame pointer.
	prologueScan = 24
)

// isFrameSetup tells whether an instruction sets the frame pointer from the stack pointer:
// `add x29, sp, #imm` or `mov x29, sp`, which every function with a frame runs after it
// saves the caller's frame pointer and its return address.
func isFrameSetup(instruction uint32) bool {
	// add (immediate), 64-bit, Rn = sp (31), Rd = x29: 1 0 0 100010 sh imm12 11111 11101.
	return instruction&0xff8003ff == 0x910003fd
}

// record reads a frame record, the caller's frame pointer and the return address a frame
// pointer points at, from the memory debugserver sent with the thread or from the process.
func (s *Session) record(ctx context.Context, thread *debugserver.Thread, framePointer uint64) (next, returnAddress uint64, ok bool) {
	data, found := thread.Memory[framePointer]
	if !found || len(data) < 16 {
		var err error
		if data, err = s.client.ReadMemory(ctx, framePointer, 16); err != nil || len(data) < 16 {
			return 0, 0, false
		}
	}
	return binary.LittleEndian.Uint64(data), s.client.StripPointer(binary.LittleEndian.Uint64(data[8:])), true
}

// frameReady tells whether the function the program counter is in has set up its frame: a
// function stopped at its entry, or one that never makes a frame, still has its caller in
// the link register, and the frame pointer is its caller's.
func (s *Session) frameReady(ctx context.Context, frame Frame) bool {
	if frame.Function == "" && frame.Offset == 0 {
		// A function nothing names: its start is not known, so its frame is taken as set up.
		return true
	}
	start := frame.Address - frame.Offset
	if frame.Offset == 0 {
		return false
	}
	length := min(int(frame.Offset), prologueScan*4)
	code, err := s.client.ReadMemory(ctx, start, length)
	if err != nil {
		return true
	}
	for at := 0; at+4 <= len(code); at += 4 {
		if isFrameSetup(binary.LittleEndian.Uint32(code[at:])) {
			return true
		}
	}
	// No frame setup before the program counter: the function is still in its prologue, or
	// it is a leaf that makes no frame; either way its caller is in the link register.
	return false
}

// Backtrace walks a thread's stack by its frame pointers, innermost frame first.
func (s *Session) Backtrace(ctx context.Context, thread debugserver.Thread, limit int) []Frame {
	if limit <= 0 || limit > frameLimit {
		limit = frameLimit
	}
	registers := thread.Registers
	first := s.Symbolicate(ctx, registers.PC, false)
	first.FrameAddress = registers.FP
	frames := []Frame{first}
	framePointer := registers.FP
	if !s.frameReady(ctx, first) {
		if caller := s.client.StripPointer(registers.LR); caller != 0 {
			frame := s.Symbolicate(ctx, caller, true)
			frame.Index, frame.FrameAddress = 1, framePointer
			frames = append(frames, frame)
		}
	}
	for len(frames) < limit && framePointer != 0 {
		next, returnAddress, ok := s.record(ctx, &thread, framePointer)
		if !ok || returnAddress == 0 {
			break
		}
		frame := s.Symbolicate(ctx, returnAddress, true)
		frame.Index, frame.FrameAddress = len(frames), next
		frames = append(frames, frame)
		// The stack grows down, so each caller's frame is above its callee's.
		if next <= framePointer {
			break
		}
		framePointer = next
	}
	return frames
}
