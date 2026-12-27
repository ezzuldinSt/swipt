package debugserver

import (
	"encoding/binary"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

// StopKind tells how a resumed process came back.
type StopKind int

const (
	// StopStopped: the process stopped and can be inspected and resumed.
	StopStopped StopKind = iota
	// StopExited: the process ended with an exit status.
	StopExited
	// StopKilled: a signal ended the process.
	StopKilled
)

// Mach exception types (mach/exception_types.h), which a stop reply's metype carries.
const (
	ExcBadAccess      = 1
	ExcBadInstruction = 2
	ExcArithmetic     = 3
	ExcEmulation      = 4
	ExcSoftware       = 5
	ExcBreakpoint     = 6
	ExcSyscall        = 7
	ExcMachSyscall    = 8
	ExcRPCAlert       = 9
	ExcCrash          = 10
	ExcResource       = 11
	ExcGuard          = 12
	ExcCorpseNotify   = 13

	// excSoftSignal is the code of an EXC_SOFTWARE exception that delivers a Unix signal,
	// whose number is the second code (EXC_SOFT_SIGNAL).
	excSoftSignal = 0x10003
	// excARMBreakpoint is the code of a breakpoint instruction or a completed single step on
	// arm64 (EXC_ARM_BREAKPOINT); the second code is the breakpoint's address, or 0 for a step.
	excARMBreakpoint = 1
	// excARMDADebug is the code of a watchpoint on arm64 (EXC_ARM_DA_DEBUG).
	excARMDADebug = 0x102
)

var exceptionNames = map[uint64]string{
	ExcBadAccess: "EXC_BAD_ACCESS", ExcBadInstruction: "EXC_BAD_INSTRUCTION", ExcArithmetic: "EXC_ARITHMETIC",
	ExcEmulation: "EXC_EMULATION", ExcSoftware: "EXC_SOFTWARE", ExcBreakpoint: "EXC_BREAKPOINT", ExcSyscall: "EXC_SYSCALL",
	ExcMachSyscall: "EXC_MACH_SYSCALL", ExcRPCAlert: "EXC_RPC_ALERT", ExcCrash: "EXC_CRASH", ExcResource: "EXC_RESOURCE",
	ExcGuard: "EXC_GUARD", ExcCorpseNotify: "EXC_CORPSE_NOTIFY",
}

// Unix signal names by number on Darwin (sys/signal.h).
var signalNames = map[int]string{
	1: "SIGHUP", 2: "SIGINT", 3: "SIGQUIT", 4: "SIGILL", 5: "SIGTRAP", 6: "SIGABRT", 7: "SIGEMT", 8: "SIGFPE", 9: "SIGKILL",
	10: "SIGBUS", 11: "SIGSEGV", 12: "SIGSYS", 13: "SIGPIPE", 14: "SIGALRM", 15: "SIGTERM", 16: "SIGURG", 17: "SIGSTOP",
	18: "SIGTSTP", 19: "SIGCONT", 20: "SIGCHLD", 21: "SIGTTIN", 22: "SIGTTOU", 23: "SIGIO", 24: "SIGXCPU", 25: "SIGXFSZ",
	26: "SIGVTALRM", 27: "SIGPROF", 28: "SIGWINCH", 29: "SIGINFO", 30: "SIGUSR1", 31: "SIGUSR2",
}

// SignalName names a Unix signal.
func SignalName(signal int) string {
	if name, known := signalNames[signal]; known {
		return name
	}
	return "signal " + strconv.Itoa(signal)
}

// StopReason classifies why a thread stopped.
type StopReason string

const (
	ReasonBreakpoint StopReason = "breakpoint"
	ReasonStep       StopReason = "step"
	ReasonWatchpoint StopReason = "watchpoint"
	ReasonSignal     StopReason = "signal"
	ReasonException  StopReason = "exception"
	ReasonNone       StopReason = ""
)

// StopEvent is a stop reply: a `T` packet for a stopped process, `W` for one that exited and
// `X` for one a signal ended.
type StopEvent struct {
	Kind StopKind
	// Signal is the signal the stop reports, or the one that ended the process; ExitStatus
	// is the status of one that exited.
	Signal     int
	ExitStatus int
	// Thread is the thread that stopped, Threads every thread and ThreadPCs their program
	// counters in the same order, once the process has threads.
	Thread    uint64
	Threads   []uint64
	ThreadPCs []uint64
	// Exception is the Mach exception type that stopped the thread, 0 for none, and
	// ExceptionData its codes.
	Exception     uint64
	ExceptionData []uint64
	// Registers are the registers the reply carries for the stopped thread, by number.
	Registers map[int]uint64
	// Memory is the stack memory the reply carries, by address.
	Memory map[uint64][]byte
	// Description is debugserver's text for the stop, such as an abort message, when it gives one.
	Description string
}

// Reason classifies the stop of the event's thread.
func (e StopEvent) Reason() StopReason {
	if e.Kind != StopStopped {
		return ReasonNone
	}
	code, subcode := uint64(0), uint64(0)
	if len(e.ExceptionData) > 0 {
		code = e.ExceptionData[0]
	}
	if len(e.ExceptionData) > 1 {
		subcode = e.ExceptionData[1]
	}
	switch e.Exception {
	case 0:
		if e.Signal != 0 {
			return ReasonSignal
		}
		return ReasonNone
	case ExcBreakpoint:
		switch {
		case code == excARMDADebug:
			return ReasonWatchpoint
		case code == excARMBreakpoint && subcode == 0:
			return ReasonStep
		}
		return ReasonBreakpoint
	case ExcSoftware:
		if code == excSoftSignal {
			return ReasonSignal
		}
	}
	return ReasonException
}

// SignalNumber is the Unix signal the stop is for, 0 for a stop that is for none.
func (e StopEvent) SignalNumber() int {
	if e.Reason() != ReasonSignal {
		return 0
	}
	if e.Exception == ExcSoftware && len(e.ExceptionData) > 1 {
		return int(e.ExceptionData[1])
	}
	return e.Signal
}

// Text describes the stop in a line, as a debugger's status does.
func (e StopEvent) Text() string {
	switch e.Kind {
	case StopExited:
		return "exited with status " + strconv.Itoa(e.ExitStatus)
	case StopKilled:
		return "ended by " + SignalName(e.Signal)
	}
	switch e.Reason() {
	case ReasonBreakpoint:
		return "breakpoint"
	case ReasonStep:
		return "step"
	case ReasonWatchpoint:
		return "watchpoint"
	case ReasonSignal:
		signal := e.Signal
		if e.Exception == ExcSoftware && len(e.ExceptionData) > 1 {
			signal = int(e.ExceptionData[1])
		}
		return SignalName(signal)
	case ReasonException:
		name := exceptionNames[e.Exception]
		if name == "" {
			name = "exception " + strconv.FormatUint(e.Exception, 10)
		}
		var codes []string
		for _, code := range e.ExceptionData {
			codes = append(codes, "0x"+strconv.FormatUint(code, 16))
		}
		text := name + " (" + strings.Join(codes, ", ") + ")"
		if e.Exception == ExcBadAccess && len(e.ExceptionData) > 1 {
			text = name + " at 0x" + strconv.FormatUint(e.ExceptionData[1], 16)
		}
		if e.Description != "" {
			text += ": " + e.Description
		}
		return text
	}
	return "stopped"
}

// parseStopReply reads a stop reply (lldb/docs/resources/lldbgdbremote.md, "Stop reply
// packet extensions"; debugserver's RNBRemote::SendStopReplyPacketForThread writes the keys).
func parseStopReply(reply string) (StopEvent, error) {
	if reply == "" {
		return StopEvent{}, E.New("debugserver: an empty stop reply")
	}
	switch reply[0] {
	case 'W', 'X':
		event := StopEvent{Kind: StopExited}
		if reply[0] == 'X' {
			event.Kind = StopKilled
		}
		digits, _, _ := strings.Cut(reply[1:], ";")
		value, err := strconv.ParseUint(digits, 16, 32)
		if err != nil {
			return StopEvent{}, E.New("debugserver: the stop reply ", truncate(reply, 60))
		}
		if event.Kind == StopKilled {
			event.Signal = int(value)
		} else {
			event.ExitStatus = int(value)
		}
		return event, nil
	case 'T', 'S':
	default:
		return StopEvent{}, E.New("debugserver: not a stop reply: ", truncate(reply, 60))
	}
	if len(reply) < 3 {
		return StopEvent{}, E.New("debugserver: the stop reply ", reply)
	}
	signal, err := strconv.ParseUint(reply[1:3], 16, 8)
	if err != nil {
		return StopEvent{}, E.New("debugserver: the stop reply ", truncate(reply, 60))
	}
	event := StopEvent{Kind: StopStopped, Signal: int(signal), Registers: make(map[int]uint64)}
	for pair := range strings.SplitSeq(reply[3:], ";") {
		key, value, found := strings.Cut(pair, ":")
		if !found {
			continue
		}
		switch key {
		case "thread":
			event.Thread, _ = strconv.ParseUint(value, 16, 64)
		case "threads":
			event.Threads = hexList(value)
		case "thread-pcs":
			event.ThreadPCs = hexList(value)
		case "metype":
			event.Exception, _ = strconv.ParseUint(value, 16, 64)
		case "medata":
			code, _ := strconv.ParseUint(value, 16, 64)
			event.ExceptionData = append(event.ExceptionData, code)
		case "description":
			if text, err := hex.DecodeString(value); err == nil {
				event.Description = string(text)
			}
		case "memory":
			address, bytes, found := strings.Cut(value, "=")
			if !found {
				continue
			}
			at, err := strconv.ParseUint(address, 16, 64)
			data, dataErr := hex.DecodeString(bytes)
			if err == nil && dataErr == nil {
				if event.Memory == nil {
					event.Memory = make(map[uint64][]byte)
				}
				event.Memory[at] = data
			}
		default:
			// A register: its number in two hex digits, its bytes in target order.
			if len(key) != 2 || !isHex(key[0]) || !isHex(key[1]) {
				continue
			}
			number, _ := strconv.ParseUint(key, 16, 8)
			if data, err := hex.DecodeString(value); err == nil && len(data) == 8 {
				event.Registers[int(number)] = binary.LittleEndian.Uint64(data)
			}
		}
	}
	return event, nil
}

func hexList(value string) []uint64 {
	var out []uint64
	for item := range strings.SplitSeq(value, ",") {
		if number, err := strconv.ParseUint(item, 16, 64); err == nil {
			out = append(out, number)
		}
	}
	return out
}

// Resume sends a packet that resumes the process, such as vCont;c, and waits for it to stop,
// passing on what it writes to its standard output and error meanwhile. Interrupt, from
// another goroutine, stops it.
func (c *Client) Resume(packet string, output func(data []byte)) (StopEvent, error) {
	conn := c.conn
	conn.access <- struct{}{}
	defer conn.unlock()
	// The replies of requests given up before come ahead of the stop's, and are not it.
	if err := conn.settle(); err != nil {
		return StopEvent{}, err
	}
	if err := conn.Send(packet); err != nil {
		return StopEvent{}, E.Cause(err, "debugserver: resume")
	}
	c.interrupting.Lock()
	c.interruptSent = false
	c.resuming.Store(true)
	c.interrupting.Unlock()
	event, err := c.awaitStop(packet, output)
	c.interrupting.Lock()
	c.resuming.Store(false)
	interrupted := c.interruptSent
	c.interrupting.Unlock()
	if err != nil {
		return StopEvent{}, err
	}
	// An interrupt that reached debugserver after the process had stopped by itself, at a
	// breakpoint or a fault, is answered with a stop reply of its own, which no request
	// waits for: the next one took it for its answer, and each after it the answer of the
	// one before. (debugserver's RNBRemote::HandlePacket_stop_process sends the last stop
	// again when there is nothing to interrupt.) Whether this stop is the interrupt's own
	// does not show in it for certain, so every interrupted resume looks.
	if interrupted && event.Kind == StopStopped {
		if err = conn.skipStrayStop(); err != nil {
			return StopEvent{}, err
		}
	}
	return event, nil
}

// strayStopLimit is how long debugserver may take to answer the request that finds a stop
// reply no one waits for.
const strayStopLimit = 10 * time.Second

// skipStrayStop reads past a stop reply that may be on its way: it asks for the current
// thread, whose answer cannot be taken for a stop, and drops the stops before that.
func (c *Conn) skipStrayStop() error {
	_ = c.conn.SetDeadline(time.Now().Add(strayStopLimit))
	defer func() { _ = c.conn.SetDeadline(time.Time{}) }()
	if err := c.Send("qC"); err != nil {
		return E.Cause(err, "debugserver: send qC")
	}
	for {
		reply, begun, err := c.receive()
		if err != nil {
			if !begun {
				c.owed++
			}
			return E.Cause(err, "debugserver: read past the reply to an interrupt")
		}
		if len(reply) < 3 || reply[0] != 'T' && reply[0] != 'S' || !isHex(reply[1]) || !isHex(reply[2]) {
			return nil
		}
	}
}

// awaitStop reads until the reply of a packet that resumed the process.
func (c *Client) awaitStop(packet string, output func(data []byte)) (StopEvent, error) {
	conn := c.conn
	for {
		reply, err := conn.Receive()
		if err != nil {
			return StopEvent{}, E.Cause(err, "debugserver: wait for the process to stop")
		}
		if failure := replyError(packet, reply); failure != nil {
			return StopEvent{}, failure
		}
		if len(reply) > 1 && reply[0] == 'O' {
			// `O` and the output in hex; a lone "OK" is not output.
			if data, err := hex.DecodeString(reply[1:]); err == nil {
				if output != nil && len(data) > 0 {
					output(data)
				}
				continue
			}
		}
		return parseStopReply(reply)
	}
}

// Continue resumes every thread.
func (c *Client) Continue(output func(data []byte)) (StopEvent, error) {
	return c.Resume("vCont;c", output)
}

// ContinueWithSignal resumes every thread and delivers a signal to the thread that stopped
// for it: a plain continue would keep the signal from the process (vCont's `C` action,
// GDB's remote protocol, "Packets").
func (c *Client) ContinueWithSignal(thread uint64, signal int, output func(data []byte)) (StopEvent, error) {
	number := strconv.FormatUint(uint64(signal), 16)
	if len(number) < 2 {
		number = "0" + number
	}
	return c.Resume("vCont;C"+number+":"+strconv.FormatUint(thread, 16)+";c", output)
}

// StepThread runs one instruction of a thread while the others stay stopped.
func (c *Client) StepThread(thread uint64, output func(data []byte)) (StopEvent, error) {
	return c.Resume("vCont;s:"+strconv.FormatUint(thread, 16), output)
}

// ContinueThread resumes one thread while the others stay stopped.
func (c *Client) ContinueThread(thread uint64, output func(data []byte)) (StopEvent, error) {
	return c.Resume("vCont;c:"+strconv.FormatUint(thread, 16), output)
}

// interruptPolls is how often, 5 ms apart, Interrupt looks for the resume it is to stop.
const interruptPolls = 400

// Interrupt stops the running process; the Resume under way answers the stop. A resume
// that another goroutine is about to send is waited for: an interrupt that reached
// debugserver before it would find a stopped process and go unheard.
func (c *Client) Interrupt() error {
	for range interruptPolls {
		c.interrupting.Lock()
		if c.resuming.Load() {
			c.interruptSent = true
			err := c.conn.Interrupt()
			c.interrupting.Unlock()
			return err
		}
		c.interrupting.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	return E.New("debugserver: the process is not running, so it is not interrupted")
}
