package debugger

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
)

// ThreadState is a thread of the stopped process and where it is.
type ThreadState struct {
	ID uint64
	// Index numbers the threads as the process lists them, from 1, as a debugger does.
	Index int
	// Reason is why the thread stopped, empty for one that just stopped with the process.
	Reason string
	Top    Frame
}

// Snapshot is the stopped process as a debugger shows it: why it stopped, the stopped
// thread's stack, and where every other thread is.
type Snapshot struct {
	PID uint64
	// State is "stopped", "exited" or "killed".
	State string
	// Reason is why it stopped, in a line.
	Reason string
	// Breakpoint is the breakpoint the stop is at, when it is at one.
	Breakpoint *Breakpoint
	Thread     uint64
	Frames     []Frame
	Threads    []ThreadState
	// Source is the lines around the top frame's line, when its file is on this computer.
	Source []SourceLine
}

// SourceLine is a line of a source file; Current marks the one a frame is at.
type SourceLine struct {
	Number  int
	Text    string
	Current bool
}

// reasonText describes a stop for a person.
func (s *Session) reasonText(event debugserver.StopEvent) (string, *Breakpoint) {
	if event.Kind != debugserver.StopStopped {
		return event.Text(), nil
	}
	if event.Reason() == debugserver.ReasonBreakpoint {
		if breakpoint, found := s.BreakpointAt(event.Registers[debugserver.RegisterPC]); found {
			return "breakpoint " + strconv.Itoa(breakpoint.ID) + " (" + breakpoint.Spec + ")", &breakpoint
		}
		// A trap the program itself holds: an assertion, a Swift runtime failure.
		return "trap instruction in the program", nil
	}
	if s.Interrupted() && event.Reason() == debugserver.ReasonSignal {
		return "paused", nil
	}
	return event.Text(), nil
}

// Snapshot describes the stopped process: frames is how many frames of the stopped thread
// to walk, and others whether the other threads' top frames are named too.
func (s *Session) Snapshot(ctx context.Context, frames int, others bool) (*Snapshot, error) {
	return s.snapshot(ctx, 0, frames, others)
}

// SnapshotOf is Snapshot with the stack of another thread: the one at an index of the
// thread list, from 1.
func (s *Session) SnapshotOf(ctx context.Context, threadIndex, frames int, others bool) (*Snapshot, error) {
	return s.snapshot(ctx, threadIndex, frames, others)
}

func (s *Session) snapshot(ctx context.Context, threadIndex, frames int, others bool) (*Snapshot, error) {
	if s.Unresponsive() {
		return nil, ErrUnresponsive
	}
	// A stack shown to its reader is worth mapping the system's symbols for.
	s.cache.naming = true
	defer func() { s.cache.naming = false }()
	event := s.LastStop()
	snapshot := &Snapshot{PID: s.pid, State: "stopped", Thread: event.Thread}
	snapshot.Reason, snapshot.Breakpoint = s.reasonText(event)
	switch event.Kind {
	case debugserver.StopExited:
		snapshot.State = "exited"
		return snapshot, nil
	case debugserver.StopKilled:
		snapshot.State = "killed"
		return snapshot, nil
	}
	threads, err := s.client.Threads(ctx)
	if err != nil {
		return nil, err
	}
	if threadIndex > len(threads) {
		return nil, E.New("the process has ", len(threads), " threads")
	}
	stopped := event.Thread
	if threadIndex > 0 {
		snapshot.Thread = threads[threadIndex-1].ID
	} else if s.Interrupted() && len(threads) > 0 {
		// A process paused as it ran stopped on no thread in particular: its first thread,
		// the main one, is shown.
		snapshot.Thread = threads[0].ID
		for _, thread := range threads {
			snapshot.Thread = min(snapshot.Thread, thread.ID)
		}
	}
	for index, thread := range threads {
		state := ThreadState{ID: thread.ID, Index: index + 1}
		if thread.ID == snapshot.Thread || snapshot.Thread == 0 && index == 0 {
			snapshot.Thread = thread.ID
			snapshot.Frames = s.Backtrace(ctx, thread, frames)
			if len(snapshot.Frames) > 0 {
				state.Top = snapshot.Frames[0]
			}
			if thread.ID == stopped {
				state.Reason = snapshot.Reason
			}
		} else {
			if thread.Exception != 0 {
				state.Reason = thread.Event().Text()
			}
			if others {
				state.Top = s.Symbolicate(ctx, thread.Registers.PC, false)
			} else {
				state.Top = Frame{Address: thread.Registers.PC}
			}
		}
		snapshot.Threads = append(snapshot.Threads, state)
	}
	if len(snapshot.Frames) > 0 && snapshot.Frames[0].Line > 0 {
		snapshot.Source = ReadSource(snapshot.Frames[0].File, snapshot.Frames[0].Line, 3)
	}
	return snapshot, nil
}

// Text writes the snapshot as a debugger prints a stop.
func (snapshot *Snapshot) Text() string {
	var text strings.Builder
	text.WriteString("process " + strconv.FormatUint(snapshot.PID, 10) + " " + snapshot.State)
	if snapshot.Reason != "" && snapshot.State == "stopped" {
		text.WriteString(": " + snapshot.Reason)
	} else if snapshot.State != "stopped" {
		text.WriteString(": " + snapshot.Reason)
	}
	text.WriteString("\n")
	if snapshot.State != "stopped" {
		return text.String()
	}
	for _, thread := range snapshot.Threads {
		if thread.ID == snapshot.Thread {
			text.WriteString("* thread #" + strconv.Itoa(thread.Index) + ", tid 0x" + strconv.FormatUint(thread.ID, 16) + "\n")
		}
	}
	for _, frame := range snapshot.Frames {
		text.WriteString("    frame #" + strconv.Itoa(frame.Index) + ": " + frame.Text() + "\n")
	}
	for _, line := range snapshot.Source {
		marker := "   "
		if line.Current {
			marker = "-> "
		}
		text.WriteString("    " + marker + strconv.Itoa(line.Number) + "\t" + line.Text + "\n")
	}
	for _, thread := range snapshot.Threads {
		if thread.ID == snapshot.Thread {
			continue
		}
		text.WriteString("  thread #" + strconv.Itoa(thread.Index) + ", tid 0x" + strconv.FormatUint(thread.ID, 16))
		if thread.Top.Image != "" {
			text.WriteString(": " + thread.Top.Text())
		}
		if thread.Reason != "" {
			text.WriteString(" (" + thread.Reason + ")")
		}
		text.WriteString("\n")
	}
	return text.String()
}

// localPath answers where a source file the debug information names is on this computer:
// the path as it is, or a path of the Windows Subsystem for Linux, /mnt/d/..., on its drive.
func localPath(file string) string {
	if _, err := os.Stat(file); err == nil {
		return file
	}
	slashed := strings.ReplaceAll(file, `\`, "/")
	if strings.HasPrefix(slashed, "/mnt/") && len(slashed) > 6 && slashed[6] == '/' {
		candidate := filepath.FromSlash(strings.ToUpper(slashed[5:6]) + ":" + slashed[6:])
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

// ReadSource reads the lines around a line of a source file, context lines each way; nil
// when the file is not on this computer.
func ReadSource(file string, line, context int) []SourceLine {
	path := localPath(file)
	if path == "" {
		return nil
	}
	handle, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer handle.Close()
	var lines []SourceLine
	scanner := bufio.NewScanner(handle)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for number := 1; scanner.Scan(); number++ {
		if number < line-context {
			continue
		}
		if number > line+context {
			break
		}
		lines = append(lines, SourceLine{Number: number, Text: strings.TrimRight(scanner.Text(), "\r"), Current: number == line})
	}
	return lines
}
