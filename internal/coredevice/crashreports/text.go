package crashreports

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Text writes a crash as Xcode shows it. Without names of this computer's it is, to the letter, what
// Apple's own converter makes of the report: OSALegacyXform of OSAnalytics.framework, compared on
// nine reports of an iPhone18,2, iOS 27.0.1.
func (c *Crash) Text(options ReadOptions) string {
	var out strings.Builder
	out.WriteString("\n")
	line := func(label, value string) {
		if value != "" {
			fmt.Fprintf(&out, "%-20s %s\n", label+":", value)
		}
	}
	numbered := func(name string, number int) string {
		if name == "" {
			name = "???"
		}
		return name + " [" + strconv.Itoa(number) + "]"
	}
	line("Incident Identifier", cmp.Or(c.Incident, c.head.Incident))
	beta := on(c.IsBeta)
	if beta {
		line("Beta Identifier", c.Store.Vendor)
	} else {
		line("CrashReporter Key", c.ReporterKey)
	}
	line("Hardware Model", c.Model)
	line("Process", numbered(c.Process, c.PID))
	line("Path", cmp.Or(c.Path, "???"))
	line("Identifier", cmp.Or(c.Bundle.Identifier, c.Process))
	version := c.Bundle.Version
	if version == "" {
		version = cmp.Or(c.Bundle.Build, "???")
	} else {
		version += " (" + cmp.Or(c.Bundle.Build, "???") + ")"
	}
	line("Version", version)
	if beta {
		line("Beta", "YES")
	}
	line("AppStoreTools", c.Bundle.StoreTools)
	line("AppVariant", c.Store.Variant)
	native := " (Native)"
	if c.Translated {
		native = " (Translated)"
	}
	line("Code Type", c.CPU+native)
	line("Role", cmp.Or(c.Role, "Unspecified"))
	line("Parent Process", numbered(c.Parent, c.ParentPID))
	line("Coalition", cmp.Or(c.Coalition, "<none>")+" ["+strconv.Itoa(c.CoalitionID)+"]")
	if c.Responsible != "" && c.ResponsibleID != 0 {
		line("Responsible Process", numbered(c.Responsible, c.ResponsibleID))
	}
	out.WriteString("\n")
	line("Date/Time", c.Captured)
	fmt.Fprintf(&out, "%-20s %s\n", "Launch Time:", c.Launched)
	line("OS Version", c.OS.Train+" ("+c.OS.Build+")")
	fmt.Fprintf(&out, "%-20s %s\n", "Release Type:", c.OS.Release)
	line("Baseband Version", c.Baseband)
	line("Report Version", "104")
	out.WriteString("\n")

	short := func(label, value string) {
		if value != "" {
			out.WriteString(label + ": " + value + "\n")
		}
	}
	exception := c.Exception.Type
	if c.Exception.Signal != "" {
		exception += " (" + c.Exception.Signal + ")"
	}
	short("Exception Type", " "+exception)
	short("Exception Subtype", c.Exception.Subtype)
	short("Exception Message", c.Exception.Message)
	codes := c.Exception.Codes
	if len(c.Exception.Raw) > 0 {
		written := make([]string, len(c.Exception.Raw))
		for index, code := range c.Exception.Raw {
			written[index] = fmt.Sprintf("0x%016x", code)
		}
		codes = strings.Join(written, ", ")
	}
	short("Exception Codes", codes)
	short("VM Region Info", c.region())
	if on(c.IsSimulated) {
		short("Exception Note", " SIMULATED (this is NOT a crash)")
	} else {
		if on(c.IsCorpse) {
			short("Exception Note", " EXC_CORPSE_NOTIFY")
		}
		if on(c.IsNonFatal) {
			short("Exception Note", " NON-FATAL CONDITION (this is NOT a crash)")
		}
	}
	if c.Termination.Namespace != "" {
		short("Termination Reason", c.Termination.Namespace+" "+strconv.FormatUint(c.Termination.Code, 10)+" "+c.Termination.Indicator)
		for _, more := range [][]string{c.Termination.Reasons, c.Termination.Details} {
			if more != nil {
				out.WriteString(strings.Join(more, "\n") + "\n")
			}
		}
		if c.Termination.ByProcess != "" {
			short("Terminating Process", numbered(c.Termination.ByProcess, c.Termination.ByPID))
		}
		out.WriteString("\n")
	}
	crashed := c.crashed()
	which := "Unknown"
	if crashed >= 0 {
		which = strconv.Itoa(crashed)
	}
	out.WriteString("Triggered by Thread:  " + which + "\n\n")
	if c.Information != nil {
		out.WriteString("Application Specific Information:\n")
		for _, library := range sortedKeys(c.Information) {
			out.WriteString(strings.Join(c.Information[library], "\n") + "\n")
		}
		out.WriteString("\n\n")
	}
	stacks := [][]CrashFrame{c.LastException}
	for _, thread := range c.Threads {
		stacks = append(stacks, thread.Frames)
	}
	named := c.frames(options.Names, stacks...)
	write := func(frames []Frame, length int) {
		// The numbers are as wide as that of the last frame, where some were left out.
		width := max(3, len(strconv.Itoa(length)))
		for _, frame := range frames {
			fmt.Fprintf(&out, "%-*d %s\n", width, frame.index, frame.Text())
		}
	}
	if c.LastException != nil {
		out.WriteString("Last Exception Backtrace:\n")
		write(named[0], 0)
		if len(named[0]) == 0 {
			out.WriteString("\n")
		}
		out.WriteString("\n")
	}
	if c.Triage != "" {
		out.WriteString("Kernel Triage:\n" + c.Triage + "\n\n")
	}
	for index, thread := range c.Threads {
		if options.Short && index != crashed {
			continue
		}
		title := "Thread " + strconv.Itoa(index)
		if thread.Name != "" || thread.Queue != "" {
			out.WriteString(title + " name:  " + thread.Name)
			if thread.Queue != "" {
				out.WriteString(" Dispatch queue: " + thread.Queue)
			}
			out.WriteString("\n")
		}
		if thread.Triggered {
			title += " Crashed"
		}
		out.WriteString(title + ":\n")
		write(named[index+1], thread.Length)
		out.WriteString("\n")
	}
	if options.Short {
		return strings.TrimRight(out.String(), "\n") + "\n"
	}
	if crashed >= 0 && c.Threads[crashed].State != nil {
		out.WriteString("\n" + c.Threads[crashed].State.text(crashed))
	} else {
		out.WriteString("\nNo thread state (register information) available\n")
	}
	out.WriteString("\nBinary Images:\n")
	for _, image := range c.Images {
		out.WriteString(image.text() + "\n")
	}
	if len(c.Notes) > 0 {
		out.WriteString("\nError Formulating Crash Report:\n" + strings.Join(c.Notes, "\n") + "\n")
	}
	out.WriteString("\nEOF\n\n")
	return out.String()
}

// region is what the report says of the memory that was touched. The key's spelling is that of its
// version.
func (c *Crash) region() string {
	if c.Region == "" && c.Version < 2 {
		return c.OldRegion
	}
	return c.Region
}

func sortedKeys(values map[string][]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// Text writes a frame as a line of a crash report, without its number.
func (f Frame) Text() string {
	name := f.Image
	if len(name) > 30 {
		name = "..." + name[len(name)-27:]
	}
	line := fmt.Sprintf("%-30s\t%#18x ", name, f.Address)
	switch {
	case f.Function == "" && f.ImageBase == 0:
		return line + "???"
	case f.Function == "":
		line += fmt.Sprintf("%#x + %d", f.ImageBase, f.ImageOffset)
	default:
		line += f.Function + " + " + strconv.FormatUint(f.Offset, 10)
	}
	if f.File != "" {
		line += " (" + baseName(f.File) + ":" + strconv.Itoa(f.Line) + ")"
	}
	if f.Inlined {
		line += " [inlined]"
	}
	return line
}

func (i CrashImage) text() string {
	name, arch := i.Name, i.Arch
	if name == "" {
		name = "???"
	}
	if arch == "" {
		arch = "unknown-arch"
	}
	path := i.Path
	if path == "" {
		path = "???"
	}
	// An image without a size, as that of addresses in none, ends below its base: Apple's text
	// shows it so.
	end := i.Base + i.Size - 1
	return fmt.Sprintf("%#18x - %#18x %s %s  <%s> %s", i.Base, end, name, arch, strings.ReplaceAll(strings.ToLower(i.UUID), "-", ""), path)
}

// text writes the registers.
func (s *ThreadState) text(thread int) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Thread %d crashed with ARM Thread State (64-bit):\n", thread)
	column := 0
	put := func(name string, register Register) {
		width := 5
		if column == 0 {
			width = 6
		}
		fmt.Fprintf(&out, "%*s: 0x%016x", width, name, register.Value)
		// The last line begins with the stack pointer.
		if column++; column == 4 || name == "lr" {
			out.WriteString("\n")
			column = 0
		}
	}
	for index, register := range s.X {
		put("x"+strconv.Itoa(index), register)
	}
	put("fp", s.FP)
	put("lr", s.LR)
	put("sp", s.SP)
	put("pc", s.PC)
	description := s.ESR.Description
	if description == "" {
		description = "(null)"
	}
	fmt.Fprintf(&out, " cpsr: 0x%08x\n   far: 0x%016x  esr: 0x%08x %s\n", s.CPSR.Value, s.FAR.Value, s.ESR.Value, description)
	return out.String()
}

// Unnamed lists the app's own binaries that have frames in the stacks and no symbols on this
// computer, with their UUIDs.
func (c *Crash) Unnamed(names Names) []string {
	stacks := [][]CrashFrame{c.LastException}
	for _, thread := range c.Threads {
		stacks = append(stacks, thread.Frames)
	}
	missing := make(map[int]bool)
	for which, stack := range c.frames(Names{Build: names.Build}, stacks...) {
		for _, frame := range stack {
			if frame.Missing {
				missing[stacks[which][frame.from].Image] = true
			}
		}
	}
	var out []string
	for index, image := range c.Images {
		if missing[index] {
			out = append(out, image.Name+" "+strings.ToUpper(image.UUID))
		}
	}
	return out
}

// Summary writes the crash in a few lines: the exception, what the libraries said, what that means
// and the first frames of the stack that matters.
func (c *Crash) Summary(names Names, frames int) string {
	var out strings.Builder
	out.WriteString(c.Exception.Type)
	if c.Exception.Signal != "" {
		out.WriteString(" (" + c.Exception.Signal + ")")
	}
	if c.Exception.Subtype != "" {
		out.WriteString(" " + c.Exception.Subtype)
	}
	if said := strings.TrimSpace(c.said()); said != "" {
		out.WriteString("\n  " + strings.ReplaceAll(said, "\n", "\n  "))
	}
	for _, meaning := range c.Meaning() {
		out.WriteString("\n  " + meaning)
	}
	stack := c.LastException
	if crashed := c.crashed(); len(stack) == 0 && crashed >= 0 {
		stack = c.Threads[crashed].Frames
	}
	if len(stack) > frames {
		stack = stack[:frames]
	}
	for _, frame := range c.frames(names, stack)[0] {
		fmt.Fprintf(&out, "\n  %-3d %s", frame.index, strings.Join(strings.Fields(frame.Text()), " "))
	}
	return out.String()
}
