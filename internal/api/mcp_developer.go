package api

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
	"github.com/swipt-automation/swipt/internal/debugger"
	"github.com/swipt-automation/swipt/internal/devtools"

	"github.com/nekohasekai/go-sdk/mcp"
)

// The tools that run an app as a development environment does: launch it with arguments and
// an environment, read what it prints and logs and how it ended, and hold a debugger on it.

const (
	runWait      = 2500 * time.Millisecond
	waitLongest  = 2 * time.Minute
	outputEvents = 300
	// outputBytes bounds the text a tool answers, so one call cannot flood its reader.
	outputBytes  = 48 << 10
	continueWait = 5 * time.Second
	memoryMost   = 4096
)

type appRunInput struct {
	BundleID    string            `json:"bundleId" jsonschema:"The app's bundle identifier"`
	Arguments   []string          `json:"arguments,omitempty" jsonschema:"Arguments for the process, after its path"`
	Environment map[string]string `json:"environment,omitempty" jsonschema:"Environment variables to add"`
	Debug       bool              `json:"debug,omitempty" jsonschema:"Hold a debugger on the process from its start; the app must be signed for development"`
	Breakpoints []string          `json:"breakpoints,omitempty" jsonschema:"Breakpoints to set before the app's code runs, as debug_breakpoint takes them"`
	LogLevel    string            `json:"logLevel,omitempty" jsonschema:"The least severe level of the unified log to keep: debug, info, default (the default), error, fault, or none"`
	SystemLog   bool              `json:"systemLog,omitempty" jsonschema:"Keep the log entries of Apple's own subsystems below the error level too"`
	WaitMs      float64           `json:"waitMs,omitempty" jsonschema:"How long to gather the first events before answering, in milliseconds (default 2500)"`
}

type appOutputInput struct {
	Run      string  `json:"run,omitempty" jsonschema:"The run's identifier; the newest run when left out"`
	Since    float64 `json:"since,omitempty" jsonschema:"Answer the events after this sequence number, which the last answer gave as next (default 0: from the start)"`
	WaitMs   float64 `json:"waitMs,omitempty" jsonschema:"When nothing is new, wait up to this long for an event, in milliseconds"`
	Limit    int     `json:"limit,omitempty" jsonschema:"The most events to answer (default 300)"`
	Kinds    string  `json:"kinds,omitempty" jsonschema:"Only these kinds, separated by commas: output, log, state, stop, crash"`
	Contains string  `json:"contains,omitempty" jsonschema:"Only the events whose text contains this, without regard to case"`
}

type runInput struct {
	Run string `json:"run,omitempty" jsonschema:"The run's identifier; the newest run when left out"`
}

type debugAttachInput struct {
	BundleID    string   `json:"bundleId,omitempty" jsonschema:"The running app's bundle identifier"`
	PID         int      `json:"pid,omitempty" jsonschema:"Or the process's identifier"`
	Stop        bool     `json:"stop,omitempty" jsonschema:"Leave the process stopped after attaching"`
	Breakpoints []string `json:"breakpoints,omitempty" jsonschema:"Breakpoints to set before the process goes on"`
	LogLevel    string   `json:"logLevel,omitempty" jsonschema:"The least severe level of the unified log to keep (default: default)"`
}

type debugBreakpointInput struct {
	Run    string `json:"run,omitempty" jsonschema:"The run's identifier; the newest run when left out"`
	Set    string `json:"set,omitempty" jsonschema:"Set a breakpoint: a source line (ContentView.swift:42), a function (viewDidLoad, objc_exception_throw), an Objective-C method (-[UIViewController viewDidAppear:]) or an address (0x1045a8f34)"`
	Remove int    `json:"remove,omitempty" jsonschema:"Remove the breakpoint with this number"`
}

type debugContinueInput struct {
	Run    string   `json:"run,omitempty" jsonschema:"The run's identifier; the newest run when left out"`
	WaitMs *float64 `json:"waitMs,omitempty" jsonschema:"How long to wait for the next stop, in milliseconds (default 5000); 0 answers at once"`
}

type debugStepInput struct {
	Run  string `json:"run,omitempty" jsonschema:"The run's identifier; the newest run when left out"`
	Kind string `json:"kind,omitempty" jsonschema:"over (the default): to the next source line; into: into the function the line calls; out: until the function returns; instruction: one instruction"`
}

type debugBacktraceInput struct {
	Run        string `json:"run,omitempty" jsonschema:"The run's identifier; the newest run when left out"`
	Thread     int    `json:"thread,omitempty" jsonschema:"The thread's number as a stop lists it; the stopped thread when left out"`
	Frames     int    `json:"frames,omitempty" jsonschema:"The most frames to walk (default 32)"`
	AllThreads bool   `json:"allThreads,omitempty" jsonschema:"Name where every other thread is too"`
}

type debugVariablesInput struct {
	Run    string `json:"run,omitempty" jsonschema:"The run's identifier; the newest run when left out"`
	Thread int    `json:"thread,omitempty" jsonschema:"The thread's number as a stop lists it; the stopped thread when left out"`
	Frame  int    `json:"frame,omitempty" jsonschema:"The frame's number in the stack; 0, the innermost, when left out"`
}

type debugEvaluateInput struct {
	Run        string `json:"run,omitempty" jsonschema:"The run's identifier; the newest run when left out"`
	Expression string `json:"expression" jsonschema:"An object's address, or one Objective-C message whose receiver is a class, an address or another message: [UIApplication sharedApplication], [[UIApplication sharedApplication] keyWindow], [0x10489f200 title], [[NSUserDefaults standardUserDefaults] objectForKey:@\"token\"]. Its result is described as po does"`
}

type debugMemoryInput struct {
	Run     string `json:"run,omitempty" jsonschema:"The run's identifier; the newest run when left out"`
	Address string `json:"address" jsonschema:"The address, as 0x1045a8f34"`
	Length  int    `json:"length,omitempty" jsonschema:"How many bytes (default 64, at most 4096)"`
}

type debugLLDBInput struct {
	BundleID    string            `json:"bundleId,omitempty" jsonschema:"The app's bundle identifier"`
	PID         int               `json:"pid,omitempty" jsonschema:"Or a running process's identifier"`
	Launch      bool              `json:"launch,omitempty" jsonschema:"Launch the app stopped at its first instruction, with its output gathered in a run; without it the running process is attached to"`
	Arguments   []string          `json:"arguments,omitempty" jsonschema:"Arguments for a launched process"`
	Environment map[string]string `json:"environment,omitempty" jsonschema:"Environment variables for a launched process"`
	Close       bool              `json:"close,omitempty" jsonschema:"Close the open bridges instead; their processes go on without a debugger"`
}

type symbolsInput struct {
	Add         string `json:"add,omitempty" jsonschema:"A path on this computer to register: a dSYM bundle, a Mach-O binary, an app bundle, an .ipa, or a build folder holding any of them. Left out, the known builds are listed"`
	FetchSystem bool   `json:"fetchSystem,omitempty" jsonschema:"Copy the file that names the system libraries' local symbols from the device, about a gigabyte. Only for when the debugger leaves frames of system libraries unnamed: it reads those names from the device as it needs them"`
}

func (s *Server) developer() (*devtools.Manager, error) {
	if s.options.Developer == nil {
		return nil, E.New("this server has no developer tools")
	}
	return s.options.Developer, nil
}

func (s *Server) addDeveloperTools(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_run",
		Title:       "Run an app and gather its output",
		Description: "Launch an app on the device as an IDE's Run does: with arguments and environment variables, gathering what it prints (print, NSLog, stderr), its unified log (os_log, Logger), its exit and its crash report, summarized with the symbols this computer has. An app of that bundle that runs already is ended first. With debug, a debugger is held on it from its start. Answers the run's first events; app_output reads on",
	}, s.appRun)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_output",
		Title:       "Read a run's events",
		Description: "Read the events of a run started with app_run or debug_attach after a sequence number: output lines, log entries, debugger stops, the exit and the crash. Pass the next it answers as since to read on",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.appOutput)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_stop",
		Title:       "End a run's process",
		Description: "End the process of a run; its events stay readable",
	}, s.appStop)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_runs",
		Title:       "List the runs",
		Description: "List the runs the server keeps, with their state: running, stopped in the debugger, or ended and how",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.appRuns)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "debug_attach",
		Title:       "Attach a debugger to a running app",
		Description: "Hold a debugger on a running process of the device, which must be an app signed for development. Its log is gathered from then on as a run. The process goes on unless stop is set",
	}, s.debugAttach)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "debug_breakpoint",
		Title:       "Set, remove or list breakpoints",
		Description: "Set a breakpoint in a run under the debugger, remove one by its number, or list them. A running process is paused for the moment it takes and goes on. Source lines need the build's debug information among the symbols (symbols tool)",
	}, s.debugBreakpoint)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "debug_continue",
		Title:       "Let the stopped process run",
		Description: "Resume a process stopped in the debugger and wait for its next stop: answers the stop with the stopped thread's stack, or that it still runs",
	}, s.debugContinue)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "debug_pause",
		Title:       "Pause the running process",
		Description: "Stop a running process under the debugger and answer where its main thread is",
	}, s.debugPause)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "debug_step",
		Title:       "Step the stopped thread",
		Description: "Move the stopped thread to the next source line, into a call, out of the function, or by one instruction, and answer where it stopped",
	}, s.debugStep)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "debug_backtrace",
		Title:       "Show the threads and a stack",
		Description: "Show why the process is stopped, the stack of the stopped thread or of another, each frame named by function and, for builds with debug information, source line, and the other threads. A running process is paused for it and goes on",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.debugBacktrace)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "debug_evaluate",
		Title:       "Describe an object or the result of a message",
		Description: "Call into the process as a debugger's po does: describe the object at an address, or send one Objective-C message and describe what it returns. It runs the app's code on the stopped thread, or on the main thread of a process paused as it ran",
	}, s.debugEvaluate)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "debug_memory",
		Title:       "Read the process's memory",
		Description: "Read bytes of the process's memory and show them in hex and text",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.debugMemory)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "debug_variables",
		Title:       "Show a frame's variables",
		Description: "Show the parameters and local variables in scope at a frame of the stopped thread's stack, each with its type and value, read from the build's debug information: the build's dSYM must be among the symbols (symbols tool). A stop in such a frame shows the innermost frame's by itself. Objects show their address: debug_evaluate describes one",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.debugVariables)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "debug_registers",
		Title:       "Read the stopped thread's registers",
		Description: "Read the general registers of the stopped thread",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.debugRegisters)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "debug_detach",
		Title:       "Take the debugger off",
		Description: "Take the debugger off a run's process, which goes on",
	}, s.debugDetach)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "debug_lldb",
		Title:       "Open a port for LLDB",
		Description: "Attach the device's debugserver to a process, or launch the app stopped, and open a loopback port of this computer to it, for LLDB or an editor's debugger to take over with the commands it answers. Use it for what the built-in debugger does not do, such as Swift expressions",
	}, s.debugLLDB)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "symbols",
		Title:       "Register or list builds' symbols",
		Description: "Register the symbols of builds on this computer, by their UUID, so crash reports and the debugger name their frames with function, file and line and breakpoints can be set on source lines; or list the builds known. An .ipa installed with install_app is registered by itself. The system's libraries need nothing registered: the debugger reads their names from the device",
	}, s.symbols)
}

func waitOf(milliseconds float64, fallback time.Duration) (time.Duration, error) {
	if milliseconds == 0 {
		return fallback, nil
	}
	if milliseconds < 0 || milliseconds > float64(waitLongest/time.Millisecond) {
		return 0, E.New("waitMs must be between 0 and ", int(waitLongest/time.Millisecond))
	}
	return time.Duration(milliseconds * float64(time.Millisecond)), nil
}

// eventsText writes events as lines, the newest kept when they exceed the limit of an answer.
func eventsText(events []devtools.Event, dropped uint64) string {
	var lines []string
	size := 0
	for index, event := range slices.Backward(events) {
		line := event.Line()
		if size+len(line) > outputBytes {
			lines = append(lines, fmt.Sprintf("… %d earlier events left out; read them with a smaller limit or a filter", index+1))
			break
		}
		size += len(line) + 1
		lines = append(lines, line)
	}
	if dropped > 0 {
		lines = append(lines, fmt.Sprintf("… %d events before these were dropped; a run keeps its newest 20000", dropped))
	}
	slices.Reverse(lines)
	return strings.Join(lines, "\n")
}

func runAnswer(run *devtools.Run, events []devtools.Event, dropped, next uint64) *mcp.CallToolResult {
	var text strings.Builder
	text.WriteString(run.Status().Text() + "\n")
	if body := eventsText(events, dropped); body != "" {
		text.WriteString(body + "\n")
	}
	text.WriteString("next: " + strconv.FormatUint(next, 10))
	return textResult(text.String())
}

func (s *Server) appRun(ctx context.Context, req *mcp.CallToolRequest, input appRunInput) (*mcp.CallToolResult, any, error) {
	developer, err := s.developer()
	if err != nil {
		return nil, nil, err
	}
	wait, err := waitOf(input.WaitMs, runWait)
	if err != nil {
		return nil, nil, err
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		run, err := developer.Start(ctx, devtools.StartOptions{
			Bundle: input.BundleID, Arguments: input.Arguments, Environment: input.Environment,
			Debug: input.Debug, Breakpoints: input.Breakpoints, LogLevel: input.LogLevel, SystemLog: input.SystemLog,
		})
		if run == nil {
			return nil, nil, err
		}
		// The first events are gathered for a while, or until the process ends or stops.
		deadline := time.Now().Add(wait)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			if state := run.Status().State; state != "running" {
				time.Sleep(300 * time.Millisecond)
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		events, next, dropped := run.Events(ctx, 0, outputEvents, 0)
		result := runAnswer(run, events, dropped, next)
		if err != nil {
			result.Content = append(result.Content, &mcp.TextContent{Text: "error: " + err.Error()})
		}
		return result, nil, nil
	})
}

func (s *Server) run(id string) (*devtools.Run, error) {
	developer, err := s.developer()
	if err != nil {
		return nil, err
	}
	return developer.Run(id)
}

func (s *Server) appOutput(ctx context.Context, req *mcp.CallToolRequest, input appOutputInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	wait, err := waitOf(input.WaitMs, 0)
	if err != nil {
		return nil, nil, err
	}
	if input.Since < 0 || input.Limit < 0 {
		return nil, nil, E.New("since and limit must not be negative")
	}
	limit := outputEvents
	if input.Limit > 0 {
		limit = input.Limit
	}
	kinds := make(map[string]bool)
	for kind := range strings.SplitSeq(input.Kinds, ",") {
		if kind = strings.TrimSpace(kind); kind != "" {
			kinds[kind] = true
		}
	}
	contains := strings.ToLower(input.Contains)
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		since := uint64(input.Since)
		deadline := time.Now().Add(wait)
		var matched []devtools.Event
		var dropped uint64
		for {
			events, next, lost := run.Events(ctx, since, 0, time.Until(deadline))
			dropped += lost
			since = next
			for _, event := range events {
				if len(kinds) > 0 && !kinds[event.Kind] || contains != "" && !strings.Contains(strings.ToLower(event.Text), contains) {
					continue
				}
				matched = append(matched, event)
			}
			if len(matched) > 0 || len(events) == 0 || !time.Now().Before(deadline) || ctx.Err() != nil {
				break
			}
		}
		if len(matched) > limit {
			// The oldest are answered; the rest are read with the next call.
			since = matched[limit-1].Sequence
			matched = matched[:limit]
		}
		// The same for what an answer has room for: the newest were kept before and the
		// oldest left out, with the next call told to read on from after the newest, so
		// what was left out could not be read at all.
		size := 0
		for index, event := range matched {
			if size += len(event.Line()) + 1; size > outputBytes && index > 0 {
				since = matched[index-1].Sequence
				matched = matched[:index]
				break
			}
		}
		return runAnswer(run, matched, dropped, since), nil, nil
	})
}

func (s *Server) appStop(ctx context.Context, _ *mcp.CallToolRequest, input runInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	if err = run.Stop(ctx); err != nil {
		return nil, nil, err
	}
	return textResult(run.Status().Text()), nil, nil
}

func (s *Server) appRuns(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
	developer, err := s.developer()
	if err != nil {
		return nil, nil, err
	}
	var lines []string
	for _, run := range developer.Runs() {
		lines = append(lines, run.Status().Text())
	}
	if len(lines) == 0 {
		return textResult("no runs"), nil, nil
	}
	return textResult(strings.Join(lines, "\n")), nil, nil
}

func (s *Server) debugAttach(ctx context.Context, req *mcp.CallToolRequest, input debugAttachInput) (*mcp.CallToolResult, any, error) {
	developer, err := s.developer()
	if err != nil {
		return nil, nil, err
	}
	if input.PID < 0 {
		return nil, nil, E.New("pid must be positive")
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		run, err := developer.Attach(ctx, devtools.AttachOptions{Bundle: input.BundleID, PID: uint64(input.PID), Stop: input.Stop, Breakpoints: input.Breakpoints, LogLevel: input.LogLevel})
		if err != nil {
			return nil, nil, err
		}
		events, next, dropped := run.Events(ctx, 0, outputEvents, 0)
		return runAnswer(run, events, dropped, next), nil, nil
	})
}

func breakpointText(breakpoint debugger.Breakpoint) string {
	var text strings.Builder
	text.WriteString("breakpoint " + strconv.Itoa(breakpoint.ID) + ": " + breakpoint.Spec)
	if breakpoint.Line != 0 {
		text.WriteString(" (moved to line " + strconv.Itoa(breakpoint.Line) + ", the next with code)")
	}
	if breakpoint.Hits > 0 {
		text.WriteString(", hit " + strconv.Itoa(breakpoint.Hits) + " times")
	}
	for _, location := range breakpoint.Locations {
		text.WriteString("\n  " + location.Text())
	}
	return text.String()
}

func (s *Server) debugBreakpoint(ctx context.Context, req *mcp.CallToolRequest, input debugBreakpointInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		switch {
		case input.Set != "":
			breakpoint, err := run.AddBreakpoint(ctx, input.Set)
			if err != nil {
				return nil, nil, err
			}
			return textResult(breakpointText(*breakpoint)), nil, nil
		case input.Remove != 0:
			if err := run.RemoveBreakpoint(ctx, input.Remove); err != nil {
				return nil, nil, err
			}
			return textResult("breakpoint " + strconv.Itoa(input.Remove) + " removed"), nil, nil
		}
		breakpoints, err := run.Breakpoints()
		if err != nil {
			return nil, nil, err
		}
		if len(breakpoints) == 0 {
			return textResult("no breakpoints"), nil, nil
		}
		var lines []string
		for _, breakpoint := range breakpoints {
			lines = append(lines, breakpointText(breakpoint))
		}
		return textResult(strings.Join(lines, "\n")), nil, nil
	})
}

// stopAnswer writes a stop, or that the process still runs. A stop at a source line shows
// the variables in scope there too.
func stopAnswer(ctx context.Context, run *devtools.Run, snapshot *debugger.Snapshot) *mcp.CallToolResult {
	return threadAnswer(ctx, run, snapshot, 0)
}

// threadAnswer is stopAnswer for the stack of one thread, by its index; 0 is the stopped one.
// The variables are that thread's: the stopped thread's were shown under any thread's stack.
func threadAnswer(ctx context.Context, run *devtools.Run, snapshot *debugger.Snapshot, thread int) *mcp.CallToolResult {
	if snapshot == nil {
		return textResult(run.Status().Text() + "\nthe process is running; debug_continue waits for its next stop, debug_pause stops it")
	}
	text := strings.TrimRight(snapshot.Text(), "\n")
	if snapshot.State == "stopped" && len(snapshot.Frames) > 0 && snapshot.Frames[0].Line != 0 {
		if variables, err := run.Variables(ctx, thread, 0); err == nil {
			text += "\nvariables:\n  " + strings.ReplaceAll(variables.Text(), "\n", "\n  ")
		}
	}
	return textResult(text)
}

func (s *Server) debugContinue(ctx context.Context, req *mcp.CallToolRequest, input debugContinueInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	// 0 answers at once, as the tool says; left out, the wait is the default.
	wait := continueWait
	if input.WaitMs != nil {
		if wait, err = waitOf(*input.WaitMs, 0); err != nil {
			return nil, nil, err
		}
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		snapshot, err := run.Continue(ctx, wait)
		if err != nil {
			return nil, nil, err
		}
		return stopAnswer(ctx, run, snapshot), nil, nil
	})
}

func (s *Server) debugPause(ctx context.Context, req *mcp.CallToolRequest, input runInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		snapshot, err := run.Pause(ctx)
		if err != nil {
			return nil, nil, err
		}
		return stopAnswer(ctx, run, snapshot), nil, nil
	})
}

func (s *Server) debugStep(ctx context.Context, req *mcp.CallToolRequest, input debugStepInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		snapshot, err := run.Step(ctx, input.Kind, 0)
		if err != nil {
			return nil, nil, err
		}
		return stopAnswer(ctx, run, snapshot), nil, nil
	})
}

func (s *Server) debugBacktrace(ctx context.Context, req *mcp.CallToolRequest, input debugBacktraceInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	if input.Thread < 0 || input.Frames < 0 {
		return nil, nil, E.New("thread and frames must not be negative")
	}
	frames := 32
	if input.Frames > 0 {
		frames = input.Frames
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		snapshot, err := run.Backtrace(ctx, input.Thread, frames, input.AllThreads)
		if err != nil {
			return nil, nil, err
		}
		return threadAnswer(ctx, run, snapshot, input.Thread), nil, nil
	})
}

func (s *Server) debugVariables(ctx context.Context, req *mcp.CallToolRequest, input debugVariablesInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	if input.Thread < 0 || input.Frame < 0 {
		return nil, nil, E.New("thread and frame must not be negative")
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		variables, err := run.Variables(ctx, input.Thread, input.Frame)
		if err != nil {
			return nil, nil, err
		}
		return textResult("frame #" + strconv.Itoa(input.Frame) + ": " + variables.Frame.Text() + "\n" + variables.Text()), nil, nil
	})
}

func (s *Server) debugEvaluate(ctx context.Context, req *mcp.CallToolRequest, input debugEvaluateInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		result, err := run.Evaluate(ctx, input.Expression, 0)
		if err != nil {
			return nil, nil, err
		}
		if len(result) > outputBytes {
			result = result[:outputBytes] + "\n… cut at " + strconv.Itoa(outputBytes) + " bytes"
		}
		return textResult(result), nil, nil
	})
}

func parseAddress(text string) (uint64, error) {
	text = strings.TrimSpace(strings.ToLower(text))
	base := 10
	if strings.HasPrefix(text, "0x") {
		text, base = text[2:], 16
	}
	address, err := strconv.ParseUint(text, base, 64)
	if err != nil {
		return 0, E.New("an address is a number, such as 0x1045a8f34")
	}
	return address, nil
}

// hexDump writes bytes as lines of sixteen: the address, the bytes in hex and as text.
func hexDump(address uint64, data []byte) string {
	var text strings.Builder
	for offset := 0; offset < len(data); offset += 16 {
		row := data[offset:min(offset+16, len(data))]
		fmt.Fprintf(&text, "0x%012x  %-33s  ", address+uint64(offset), strings.TrimSpace(hex.EncodeToString(row[:min(8, len(row))])+" "+hex.EncodeToString(row[min(8, len(row)):])))
		for _, b := range row {
			if b < 0x20 || b > 0x7e {
				b = '.'
			}
			text.WriteByte(b)
		}
		text.WriteByte('\n')
	}
	return strings.TrimRight(text.String(), "\n")
}

func (s *Server) debugMemory(ctx context.Context, req *mcp.CallToolRequest, input debugMemoryInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	address, err := parseAddress(input.Address)
	if err != nil {
		return nil, nil, err
	}
	length := 64
	if input.Length != 0 {
		if input.Length < 0 || input.Length > memoryMost {
			return nil, nil, E.New("length must be between 1 and ", memoryMost)
		}
		length = input.Length
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		data, err := run.ReadMemory(ctx, address, length)
		if err != nil {
			return nil, nil, err
		}
		return textResult(hexDump(address, data)), nil, nil
	})
}

func (s *Server) debugRegisters(ctx context.Context, req *mcp.CallToolRequest, input runInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		registers, err := run.Registers(ctx, 0)
		if err != nil {
			return nil, nil, err
		}
		var text strings.Builder
		for index, value := range registers.X {
			fmt.Fprintf(&text, "x%-2d = 0x%016x", index, value)
			if index%2 == 1 {
				text.WriteByte('\n')
			} else {
				text.WriteString("   ")
			}
		}
		fmt.Fprintf(&text, "\nfp  = 0x%016x   lr  = 0x%016x\nsp  = 0x%016x   pc  = 0x%016x\ncpsr = 0x%08x", registers.FP, registers.LR, registers.SP, registers.PC, registers.CPSR)
		return textResult(text.String()), nil, nil
	})
}

func (s *Server) debugDetach(ctx context.Context, _ *mcp.CallToolRequest, input runInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	if err = run.Detach(ctx); err != nil {
		return nil, nil, err
	}
	return textResult(run.Status().Text()), nil, nil
}

func (s *Server) debugLLDB(ctx context.Context, req *mcp.CallToolRequest, input debugLLDBInput) (*mcp.CallToolResult, any, error) {
	developer, err := s.developer()
	if err != nil {
		return nil, nil, err
	}
	if input.Close {
		return textResult(strconv.Itoa(developer.CloseBridges()) + " bridges closed"), nil, nil
	}
	if input.PID < 0 {
		return nil, nil, E.New("pid must be positive")
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		bridge, err := developer.OpenLLDB(ctx, devtools.BridgeOptions{Bundle: input.BundleID, PID: uint64(input.PID), Launch: input.Launch, Arguments: input.Arguments, Environment: input.Environment})
		if err != nil {
			return nil, nil, err
		}
		var text strings.Builder
		text.WriteString("debugserver holds process " + strconv.FormatUint(bridge.PID, 10) + ", stopped, on 127.0.0.1:" + strconv.Itoa(bridge.Port) + ".\nIn LLDB:\n")
		for _, command := range bridge.Commands() {
			text.WriteString("  " + command + "\n")
		}
		text.WriteString("Then set breakpoints and `continue`. The port serves one debugger session; detaching or quitting LLDB lets the process go on.\n")
		text.WriteString("For an editor's debug adapter (lldb-dap), use an attach configuration whose attachCommands are those two lines.\n")
		text.WriteString("LLDB reads every library's symbols from the device's memory when it connects, which takes seconds over USB and minutes over Wi-Fi.")
		if bridge.Run != nil {
			text.WriteString("\nThe app's output is gathered in run " + bridge.Run.ID + "; read it with app_output.")
		}
		return textResult(text.String()), nil, nil
	})
}

func (s *Server) symbols(ctx context.Context, req *mcp.CallToolRequest, input symbolsInput) (*mcp.CallToolResult, any, error) {
	developer, err := s.developer()
	if err != nil {
		return nil, nil, err
	}
	if input.FetchSystem {
		return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
			token := req.Params.GetProgressToken()
			var reported int64
			path, err := developer.FetchSystemSymbols(ctx, func(received, total int64) {
				// A notification for each hundredth of the file.
				if token == nil || total == 0 || received*100/total == reported {
					return
				}
				reported = received * 100 / total
				_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
					ProgressToken: token, Progress: float64(reported), Total: 100,
					Message: strconv.FormatInt(received>>20, 10) + " of " + strconv.FormatInt(total>>20, 10) + " MiB",
				})
			})
			if err != nil {
				return nil, nil, err
			}
			return textResult("the system libraries' symbols are at " + path), nil, nil
		})
	}
	builds := developer.Symbols.Builds()
	title := strconv.Itoa(len(builds)) + " builds known"
	if input.Add != "" {
		added, err := developer.Symbols.Add(input.Add)
		if err != nil && len(added) == 0 {
			return nil, nil, err
		}
		title = strconv.Itoa(len(added)) + " builds registered from " + input.Add
		builds = added
	}
	lines := []string{title}
	for index, build := range builds {
		if index >= 100 {
			lines = append(lines, fmt.Sprintf("… and %d more", len(builds)-index))
			break
		}
		line := build.UUID + "  " + build.Name
		switch {
		case build.Debug != "" && build.Binary != "":
			line += "  (symbols and debug information)"
		case build.Debug != "":
			line += "  (debug information)"
		default:
			line += "  (symbols; no debug information, so no source lines)"
		}
		lines = append(lines, line)
	}
	return textResult(strings.Join(lines, "\n")), nil, nil
}

// renderCrash writes a crash report as a crash log, named with this computer's symbols.
func (s *Server) renderCrash(data []byte, allThreads bool) (string, bool) {
	crash, err := crashreports.ParseCrash(data)
	if err != nil {
		return "", false
	}
	options := crashreports.RenderOptions{AllThreads: allThreads}
	if s.options.Developer != nil {
		options.Lookup = s.options.Developer.Symbols.Table
	}
	return crash.Render(options), true
}

// debugSiblings lists the debug information that lies beside an archive as build tools
// leave it: the .dSYM bundles in its folder, and the dSYMs folder of an Xcode archive.
func debugSiblings(archive string) []string {
	folder := filepath.Dir(archive)
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil
	}
	var found []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if name := entry.Name(); strings.HasSuffix(strings.ToLower(name), ".dsym") || name == "dSYMs" {
			found = append(found, filepath.Join(folder, name))
		}
	}
	return found
}
