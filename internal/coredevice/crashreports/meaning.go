package crashreports

import (
	"fmt"
	"strconv"
	"strings"
)

// killCodes are the codes the system ends an app with, as Apple tells of them in "Understanding the
// exception types in a crash report" (SIGKILL).
var killCodes = map[uint64]string{
	0x8badf00d: "the main thread was busy for too long at a launch, a change of scene or an exit, and the watchdog watches that. Its stack shows what it did as the time ran out",
	0xdead10cc: "it still held a lock on a file or a database in a shared container as it was suspended. Ask for background time around such work, or let go of it earlier",
	0xc00010ff: "the device was too hot. Look for what keeps the processor or the graphics busy",
	0xbaadca11: "it did not report a call to CallKit after a PushKit notification",
	0xbad22222: "it was launched for a VoIP service too often",
	0xbaddd15c: "its files in the cache were removed as the disk was nearly full",
	0x2bad45ec: "it broke a rule of security",
	0xc51bad01: "it used too much of the processor for a background task of watchOS",
	0xc51bad02: "it did not finish a background task of watchOS in time",
	0xc51bad03: "it did not finish a background task of watchOS in time, as the system was busy",
	0xdeadfa11: "the user ended it",
}

// nullMost is how far from a null pointer an address is taken for one with an offset: nothing is ever
// mapped at the start of an app's memory.
const nullMost = 64 << 10

// Meaning tells in sentences what the report's codes say, for who does not know them by heart. There
// may be none.
func (c *Crash) Meaning() []string {
	var out []string
	say := func(format string, values ...any) { out = append(out, fmt.Sprintf(format, values...)) }
	crashed := c.crashed()
	var thread CrashThread
	if crashed >= 0 {
		thread = c.Threads[crashed]
	}
	top := ""
	if len(thread.Frames) > 0 {
		top = thread.Frames[0].Symbol
	}
	if len(c.LastException) > 0 || strings.Contains(c.said(), "uncaught exception") {
		say("An Objective-C exception was thrown and nobody caught it. The last exception backtrace tells where it was thrown.")
	}
	by := c.Termination.ByProcess
	others := by != "" && by != "exc handler" && by != c.Process
	switch c.Exception.Type {
	case "EXC_BREAKPOINT":
		say("The code stopped itself: a check of Swift's failed, such as a nil that was unwrapped, an index out of range or a fatalError, or a trap of a library.")
	case "EXC_BAD_ACCESS":
		c.badAccess(say, thread, top)
	case "EXC_BAD_INSTRUCTION":
		say("The processor met an instruction that it does not have: a trap, or a jump to what is no code.")
	case "EXC_RESOURCE":
		say("It went over a limit of the system for what a process may use.")
	case "EXC_GUARD":
		say("It touched something that is guarded, such as a file descriptor of a library's, or the system reports a fault this way.")
	case "EXC_CRASH":
		if c.Exception.Signal == "SIGABRT" && len(out) == 0 && !others {
			say("It ended itself with abort, as a library does that finds something wrong.")
		}
	}
	if c.Termination.Namespace != "" && c.Termination.Namespace != "SIGNAL" {
		if meaning := killCodes[c.Termination.Code]; meaning != "" {
			say("%s ended it with 0x%x: %s.", c.Termination.Namespace, c.Termination.Code, meaning)
		} else if c.Termination.Namespace == "CODESIGNING" {
			say("Memory that holds code was not as it was signed: code was changed or made without the right to.")
		}
	}
	if others {
		say("%s [%d] ended it with a signal, so this is no fault of the app's.", by, c.Termination.ByPID)
	}
	if name, times := repeated(thread.Frames); times > 100 {
		say("%s is on the stack %d times: it calls itself without an end, which fills the stack.", name, times)
	}
	if on(c.IsSimulated) || on(c.IsNonFatal) || c.head.Simulated != 0 || c.head.BugType == KindUserFault {
		say("This is not a crash: the process went on.")
	}
	return out
}

func (c *Crash) badAccess(say func(string, ...any), thread CrashThread, top string) {
	subtype := c.Exception.Subtype
	address, known := uint64(0), false
	if _, at, found := strings.Cut(subtype, " at 0x"); found {
		digits, _, _ := strings.Cut(at, " ")
		value, err := strconv.ParseUint(digits, 16, 64)
		address, known = value, err == nil
	}
	region := strings.ToUpper(c.Region + c.OldRegion)
	switch {
	case strings.Contains(subtype, "MTE_TAGCHECK"):
		say("Memory was used that had been freed, or past its end: the processor compares a tag in the pointer with that of the memory, and they differ.")
	case strings.Contains(subtype, "pointer authentication"):
		say("A pointer was not as it was signed: it was overwritten, or is of memory that has become something else.")
	case strings.Contains(region, "--->  STACK GUARD"):
		say("The stack is full: a function that calls itself without an end, or very large local variables.")
	case strings.Contains(subtype, "DA_ALIGN"):
		say("The address %#x is no multiple of what the instruction needs, or no address at all, as when text is taken for a pointer.", address)
	case known && address < nullMost:
		say("A null pointer was used, %d bytes into what it should point to.", address)
	case strings.Contains(subtype, "PROTECTION_FAILURE"):
		say("The memory is there and may not be used this way: written where it is only read, or run where it is no code.")
	case known:
		say("Nothing is mapped at %#x: the pointer is of something that is gone, or was overwritten.", address)
	}
	switch top {
	case "objc_msgSend", "objc_retain", "objc_release", "objc_autorelease", "objc_loadWeakRetained", "_objc_msgSend_uncached":
		message := ""
		if thread.State != nil && len(thread.State.X) > 1 && thread.State.X[1].Selector != "" {
			message = " (" + thread.State.X[1].Selector + ")"
		}
		say("It happened as an object was sent a message%s, so the object was most likely gone already.", message)
	}
}

// said is all that libraries said as the process died.
func (c *Crash) said() string {
	var out strings.Builder
	for _, library := range sortedKeys(c.Information) {
		out.WriteString(strings.Join(c.Information[library], "\n") + "\n")
	}
	return out.String()
}

func on(value any) bool {
	switch value := value.(type) {
	case bool:
		return value
	case float64:
		return value != 0
	case string:
		return value == "1" || strings.EqualFold(value, "true")
	}
	return false
}

// repeated is the function that a stack has most often, and how often.
func repeated(frames []CrashFrame) (name string, times int) {
	counts := make(map[[2]uint64]int)
	for _, frame := range frames {
		start := [2]uint64{uint64(frame.Image), frame.Offset - frame.SymbolLocation}
		counts[start]++
		if counts[start] > times {
			name, times = frame.Symbol, counts[start]
		}
	}
	if name == "" {
		name = "one function"
	}
	return name, times
}
