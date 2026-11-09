package crashreports

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/symbols"
)

// Crash is a crash report's body: the process, why it ended and its threads' stacks, as
// the device's ReportCrash wrote them (observed on iPhone18,2, iOS 27.0.1 24A446: an .ips
// file is a line of JSON, the header, then the body, another JSON document).
type Crash struct {
	Process     string         `json:"procName"`
	Path        string         `json:"procPath"`
	PID         int            `json:"pid"`
	Parent      string         `json:"parentProc"`
	Captured    string         `json:"captureTime"`
	Launched    string         `json:"procLaunch"`
	Model       string         `json:"modelCode"`
	CPU         string         `json:"cpuType"`
	Bundle      bundleInfo     `json:"bundleInfo"`
	OS          osVersion      `json:"osVersion"`
	Exception   CrashException `json:"exception"`
	Termination CrashEnd       `json:"termination"`
	// Faulting is the index of the thread that crashed.
	Faulting int           `json:"faultingThread"`
	Threads  []CrashThread `json:"threads"`
	Images   []CrashImage  `json:"usedImages"`
	// Information is what libraries said as the process died: an abort message, a Swift
	// fatal error's text, an uncaught exception's reason; by library.
	Information map[string][]string `json:"asi"`
	// LastException is the stack of the Objective-C exception that was not caught.
	LastException []CrashFrame `json:"lastExceptionBacktrace"`
}

type bundleInfo struct {
	Identifier string `json:"CFBundleIdentifier"`
	Version    string `json:"CFBundleShortVersionString"`
	Build      string `json:"CFBundleVersion"`
}

type osVersion struct {
	Train string `json:"train"`
	Build string `json:"build"`
}

// CrashException is the Mach exception that ended the process.
type CrashException struct {
	Type    string `json:"type"`
	Signal  string `json:"signal"`
	Codes   string `json:"codes"`
	Subtype string `json:"subtype"`
	Message string `json:"message"`
}

// CrashEnd is the reason the system gives for ending the process.
type CrashEnd struct {
	Namespace string   `json:"namespace"`
	Code      int64    `json:"code"`
	Indicator string   `json:"indicator"`
	ByProcess string   `json:"byProc"`
	ByPID     int      `json:"byPid"`
	Reasons   []string `json:"reasons"`
	Details   []string `json:"details"`
}

// CrashThread is a thread's stack.
type CrashThread struct {
	ID        int64        `json:"id"`
	Name      string       `json:"name"`
	Queue     string       `json:"queue"`
	Triggered bool         `json:"triggered"`
	Frames    []CrashFrame `json:"frames"`
}

// CrashFrame is a frame: an offset in one of the images, which the device named when it
// could.
type CrashFrame struct {
	Image          int    `json:"imageIndex"`
	Offset         uint64 `json:"imageOffset"`
	Symbol         string `json:"symbol"`
	SymbolLocation uint64 `json:"symbolLocation"`
	// File and Line are a source line the device itself knew, which it rarely does.
	File string `json:"sourceFile"`
	Line int    `json:"sourceLine"`
}

// CrashImage is a binary the process had loaded.
type CrashImage struct {
	Name string `json:"name"`
	Path string `json:"path"`
	UUID string `json:"uuid"`
	Base uint64 `json:"base"`
	Size uint64 `json:"size"`
	Arch string `json:"arch"`
}

// ParseCrash reads a report's body. A report of another kind than a crash, such as a
// jetsam event, has no threads and is answered with an error.
func ParseCrash(data []byte) (*Crash, error) {
	_, body, found := bytes.Cut(data, []byte("\n"))
	if !found {
		return nil, E.New("crashreports: the report has no body after its header line")
	}
	var crash Crash
	if err := json.Unmarshal(body, &crash); err != nil {
		return nil, E.Cause(err, "crashreports: read the report's body")
	}
	if len(crash.Threads) == 0 {
		return nil, E.New("crashreports: the report has no threads; it is not a crash")
	}
	return &crash, nil
}

// SymbolLookup finds the symbols of a build on this computer by its UUID.
type SymbolLookup func(uuid string) (*symbols.Table, bool)

// ResolvedFrame is a frame with its names: the device's, or those of a build on this
// computer, which add the source line.
type ResolvedFrame struct {
	Image    string
	Address  uint64
	Function string
	Offset   uint64
	File     string
	Line     int
	// Local tells that this computer's build named the frame.
	Local bool
}

// Resolve names a frame.
func (c *Crash) Resolve(frame CrashFrame, lookup SymbolLookup) ResolvedFrame {
	resolved := ResolvedFrame{Function: frame.Symbol, Offset: frame.SymbolLocation, File: frame.File, Line: frame.Line}
	if frame.Image < 0 || frame.Image >= len(c.Images) {
		return resolved
	}
	image := c.Images[frame.Image]
	resolved.Image, resolved.Address = image.Name, image.Base+frame.Offset
	if resolved.Image == "" {
		resolved.Image = "???"
	}
	if lookup == nil || image.UUID == "" {
		return resolved
	}
	table, found := lookup(strings.ToUpper(image.UUID))
	if !found {
		return resolved
	}
	// The offset is from the image's start, which the file places at its __TEXT address.
	address := table.Binary.TextAddress() + frame.Offset
	if function, ok := table.Lookup(address); ok && function.Name != "" {
		resolved.Function, resolved.Offset, resolved.Local = function.Name, function.Offset, true
	}
	if debug := table.Debug; debug != nil {
		if name, start, ok := debug.FunctionName(address); ok && name != "" {
			resolved.Function, resolved.Offset, resolved.Local = name, address-start, true
		}
		if location, ok := debug.Line(address); ok {
			resolved.File, resolved.Line, resolved.Local = location.File, location.Line, true
		}
	}
	return resolved
}

func (f ResolvedFrame) text() string {
	var text strings.Builder
	text.WriteString(fmt.Sprintf("%-28s 0x%012x ", truncateName(f.Image, 28), f.Address))
	if f.Function == "" {
		text.WriteString("???")
	} else {
		text.WriteString(f.Function)
		if f.Line == 0 {
			text.WriteString(" + " + strconv.FormatUint(f.Offset, 10))
		}
	}
	if f.Line != 0 {
		text.WriteString(" (" + shortPath(f.File) + ":" + strconv.Itoa(f.Line) + ")")
	}
	return text.String()
}

func truncateName(name string, limit int) string {
	if len(name) <= limit {
		return name
	}
	return name[:limit-1] + "…"
}

func shortPath(file string) string {
	parts := strings.Split(strings.ReplaceAll(file, `\`, "/"), "/")
	if len(parts) > 2 {
		parts = parts[len(parts)-2:]
	}
	return strings.Join(parts, "/")
}

// RenderOptions picks what Render writes.
type RenderOptions struct {
	// AllThreads writes every thread's stack; without it only the crashed thread's and the
	// uncaught exception's.
	AllThreads bool
	// Frames bounds the frames written for each thread; 0 writes them all.
	Frames int
	// Lookup names the frames of the builds on this computer.
	Lookup SymbolLookup
}

// Render writes the crash as a crash log reads: the process, the exception, what the
// libraries said, then the stacks with every frame named, and the images whose symbols
// this computer does not have.
func (c *Crash) Render(options RenderOptions) string {
	var text strings.Builder
	line := func(label, value string) {
		if value != "" {
			text.WriteString(fmt.Sprintf("%-14s %s\n", label+":", value))
		}
	}
	line("Process", c.Process+" ["+strconv.Itoa(c.PID)+"]")
	line("Path", c.Path)
	identifier := c.Bundle.Identifier
	if c.Bundle.Version != "" || c.Bundle.Build != "" {
		identifier += " " + c.Bundle.Version + " (" + c.Bundle.Build + ")"
	}
	line("Identifier", strings.TrimSpace(identifier))
	line("Device", strings.TrimSpace(c.Model+" "+c.OS.Train+" ("+c.OS.Build+")"))
	line("Launched", c.Launched)
	line("Crashed", c.Captured)
	text.WriteString("\n")
	exception := c.Exception.Type
	if c.Exception.Signal != "" {
		exception += " (" + c.Exception.Signal + ")"
	}
	line("Exception", exception)
	line("Subtype", c.Exception.Subtype)
	line("Codes", c.Exception.Codes)
	line("Message", c.Exception.Message)
	if c.Termination.Namespace != "" {
		end := c.Termination.Namespace + " " + strconv.FormatInt(c.Termination.Code, 10)
		if c.Termination.Indicator != "" {
			end += ": " + c.Termination.Indicator
		}
		if c.Termination.ByProcess != "" {
			end += " (by " + c.Termination.ByProcess + " [" + strconv.Itoa(c.Termination.ByPID) + "])"
		}
		line("Termination", end)
		for _, reason := range append(c.Termination.Reasons, c.Termination.Details...) {
			line("", reason)
		}
	}
	for library, messages := range c.Information {
		for _, message := range messages {
			line(library, strings.TrimSpace(message))
		}
	}
	missing := make(map[int]bool)
	writeFrames := func(frames []CrashFrame) {
		for index, frame := range frames {
			if options.Frames > 0 && index >= options.Frames {
				text.WriteString(fmt.Sprintf("    … %d more frames\n", len(frames)-index))
				break
			}
			resolved := c.Resolve(frame, options.Lookup)
			if !resolved.Local && c.appImage(frame.Image) {
				missing[frame.Image] = true
			}
			text.WriteString(fmt.Sprintf("%-3d %s\n", index, resolved.text()))
		}
	}
	if len(c.LastException) > 0 {
		text.WriteString("\nLast exception backtrace:\n")
		writeFrames(c.LastException)
	}
	for index, thread := range c.Threads {
		crashed := index == c.Faulting || thread.Triggered
		if !crashed && !options.AllThreads {
			continue
		}
		title := "\nThread " + strconv.Itoa(index)
		if thread.Name != "" {
			title += " name: " + thread.Name
		}
		if thread.Queue != "" {
			title += " queue: " + thread.Queue
		}
		if crashed {
			title += " (crashed)"
		}
		text.WriteString(title + ":\n")
		writeFrames(thread.Frames)
	}
	if len(missing) > 0 {
		text.WriteString("\nNo symbols on this computer for:\n")
		for index := range c.Images {
			if missing[index] {
				image := c.Images[index]
				text.WriteString("  " + image.Name + " " + strings.ToUpper(image.UUID) + " " + image.Path + "\n")
			}
		}
		text.WriteString("Add the build's dSYM or binary to the symbols to name these frames with their source lines.\n")
	}
	return text.String()
}

// appImage tells whether an image is part of the app, not of the system, by its path.
func (c *Crash) appImage(index int) bool {
	if index < 0 || index >= len(c.Images) {
		return false
	}
	path := c.Images[index].Path
	return strings.Contains(path, "/Bundle/Application/") || strings.Contains(path, "/Containers/")
}

// Summary writes the crash in a few lines: the exception, what the libraries said and the
// first frames of the crashed thread.
func (c *Crash) Summary(lookup SymbolLookup, frames int) string {
	var text strings.Builder
	text.WriteString(c.Exception.Type)
	if c.Exception.Signal != "" {
		text.WriteString(" (" + c.Exception.Signal + ")")
	}
	if c.Exception.Subtype != "" {
		text.WriteString(" " + c.Exception.Subtype)
	}
	for _, messages := range c.Information {
		for _, message := range messages {
			text.WriteString("\n  " + strings.TrimSpace(message))
		}
	}
	stack := c.LastException
	if len(stack) == 0 && c.Faulting >= 0 && c.Faulting < len(c.Threads) {
		stack = c.Threads[c.Faulting].Frames
	}
	for index, frame := range stack {
		if index >= frames {
			break
		}
		text.WriteString("\n  " + strconv.Itoa(index) + " " + strings.Join(strings.Fields(c.Resolve(frame, lookup).text()), " "))
	}
	return text.String()
}
