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
	"github.com/swipt-automation/swipt/internal/gputrace"
	"github.com/swipt-automation/swipt/internal/lldb"
	"github.com/swipt-automation/swipt/internal/memgraph"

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
	Diagnostics *bool             `json:"diagnostics,omitempty" jsonschema:"With debug: check that the app uses its interface only on the main thread, and print where it does not, as in Xcode (default true)"`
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

type viewHierarchyInput struct {
	Run    string `json:"run,omitempty" jsonschema:"The run of the app; the newest run when left out"`
	Object string `json:"object,omitempty" jsonschema:"The address of a view or layer of the tree (0x…): answer its properties, its constraints, a picture of what it draws itself, and what is within it, as they were when the tree was taken last"`
	Layers bool   `json:"layers,omitempty" jsonschema:"List the layers that are no view's own too: SwiftUI draws texts, pictures and shapes in such layers"`
	Limit  int    `json:"limit,omitempty" jsonschema:"The most lines of the tree (default 400)"`
}

type debugLLDBInput struct {
	Run         string            `json:"run,omitempty" jsonschema:"The run whose LLDB gets the commands; the newest run when left out"`
	Commands    []string          `json:"commands,omitempty" jsonschema:"LLDB commands, one after another, as typed at its prompt: b ContentView.swift:42, br set -f List.swift -l 10 -c 'items.count > 3', c, n, s, finish, bt, v, po self.items, expr items.removeAll(), watchpoint set variable self.count, up, image lookup -n name. One that lets the app run waits for its next stop"`
	WaitMs      *float64          `json:"waitMs,omitempty" jsonschema:"How long the commands may wait for the app to stop, in milliseconds (default 15000)"`
	BundleID    string            `json:"bundleId,omitempty" jsonschema:"Start LLDB on the app with this bundle identifier, for a new run; the commands given are then its first"`
	PID         int               `json:"pid,omitempty" jsonschema:"Or on the running process with this identifier"`
	Launch      bool              `json:"launch,omitempty" jsonschema:"Launch the app, stopped before any of its code runs, with its output gathered in the run; without it the running app is attached to"`
	Arguments   []string          `json:"arguments,omitempty" jsonschema:"Arguments for a launched app"`
	Environment map[string]string `json:"environment,omitempty" jsonschema:"Environment variables for a launched app"`
	GPUCapture  bool              `json:"gpuCapture,omitempty" jsonschema:"Launch the app so that gpu_capture can capture its use of Metal, which makes that slower"`
	Program     string            `json:"program,omitempty" jsonschema:"The app's build on this computer, for source lines and variables: its .app, .ipa, dSYM or build folder. A build registered with symbols or installed with install_app is found by itself"`
	Sources     []string          `json:"sources,omitempty" jsonschema:"Folders on this computer with the app's sources, for a build made elsewhere, as on a Mac: the files are matched to the ones the build names"`
	Port        bool              `json:"port,omitempty" jsonschema:"Only open a port of this computer to the device's debugserver, for an LLDB you run yourself"`
	Close       bool              `json:"close,omitempty" jsonschema:"End the LLDB on the run and the open ports: an app LLDB launched ends, one it attached to goes on"`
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
		Name:        "view_hierarchy",
		Title:       "Show the app's view hierarchy",
		Description: "Show the interface of an app being developed as Xcode's view debugger does: a tree of its windows and views with their classes, addresses, places in the window, texts and view controllers, and which are hidden, transparent or laid out ambiguously. Then, with object, everything about one of them: its properties, such as font, colors, content mode and accessibility, its constraints with their priorities, and a picture of what it draws itself. The app must be signed for development; it is stopped for some seconds, and a debugger is attached for the moment when it has none",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.viewHierarchy)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_gauges",
		Title:       "Read what the app uses",
		Description: "Read the gauges Xcode shows of a running app, for some seconds: processor, memory footprint, threads, energy and what it is made of, disk, network, and the device's graphics load, frames per second and heat. The app runs on unhindered; it needs no debugger. Do in the app what is to be measured meanwhile, and use each for the course second by second",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.appGauges)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "memory_graph",
		Title:       "Look into the app's memory",
		Description: "Look into the memory of an app being developed as Xcode's memory graph debugger and leaks do. Without more: its heap by classes, with counts and sizes. leaks finds what nothing refers to any more, retain cycles among it. name keeps the classes whose name has it, and lists the objects of one named in full. object tells all about the object at an address: what keeps it alive, from a global variable or a stack down through each variable by its name, what it refers to and what refers to it. The app needs no debugger; it must be signed for development, and stands still for some seconds as its memory is read. name and object look at the memory read last unless again is set",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.memoryGraph)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "gpu_capture",
		Title:       "Capture what the app has the GPU do",
		Description: "Capture frames of an app being developed as Xcode's Metal debugger does, and look into them: the command buffers, their passes with what they draw into, and each draw call, dispatch and copy with the line of the app's source that made it. Then, with call, everything about one: its pipeline with its shaders and their instruction counts, all buffers, textures and states it is given, and the functions that led to it. With object, a buffer's bytes and numbers, a texture as a picture, a shader's source, and what uses it. The app must run under LLDB, launched with debug_lldb and its gpuCapture set, and draw with Metal. What was captured stays on this computer, as a .gputrace that Xcode opens too: call and object look at the newest, or the one named",
	}, s.gpuCapture)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_environment",
		Title:       "Override an app's appearance and text size",
		Description: "Change how the debugged app looks without touching the device's settings, as Xcode's Environment Overrides do: light or dark, the text size up to the accessibility sizes, bold text, contrast and the layout's direction. Without any of them, tell what they are now. Only the app is changed, until it ends or system puts a setting back. For an app under LLDB, on iOS 17 or later; what an app asks UIKit for itself, rather than its views' traits, keeps the device's setting",
	}, s.appEnvironment)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "device_condition",
		Title:       "Simulate heat or a slow network",
		Description: "Have the device act as if it were hot or its network slow, as the conditions in Xcode's Devices window do, to see how an app copes. Without arguments, list the conditions with their identifiers and which is active. begin starts one, in place of the one before, and end puts the device back as it was, which also happens when Swipt or the connection ends. The whole device is affected, not only the app: end it when done. A slow network slows Swipt itself down when the device is connected over Wi-Fi",
	}, s.deviceCondition)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "gpu_replay",
		Title:       "Replay a capture of the GPU's work",
		Description: "Replay a capture of gpu_capture on the device, as Xcode's Metal debugger does. With call, the frame is played up to that call, and what it draws into, copies to or computes is shown as it is right after it: the color, depth and stencil targets as pictures, even the ones the app never keeps, and buffers as numbers. Compare with before to see what one draw call does. With object too, that texture or buffer at that moment instead. With pixel, which clears, draw calls, copies and dispatches of the whole capture changed that pixel, each with the color after it and the line of source it was made at: the way to find what paints something wrong. With times, how long the GPU takes for each pass, for its vertices and its pixels, to find what a frame costs; and with times and a call, how long each draw call, dispatch or copy of that call's pass takes, to find the dear one. It runs in an app under LLDB, which stands still meanwhile; without one, the captured app is started for it",
	}, s.gpuReplay)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "gpu_geometry",
		Title:       "Show the geometry of a draw call",
		Description: "Show what the vertex function of a captured draw call makes, or its mesh function, or what its patches are divided into, as Xcode's geometry viewer does: it runs once more on the device's GPU, and every point, line or triangle is told with where its vertices are, on the screen too, and all their other outputs; and whether it gets to pixels, or why not: turned away and culled, outside of the view, behind the camera, without an area, or with a place that is no number. The way to find why a model is not to be seen or is torn. The picture is what the call draws into with the lines of its triangles over it. gpu_shader with stage vertex, or mesh, then follows the function for one vertex",
	}, s.gpuGeometry)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "gpu_shader",
		Title:       "Debug a shader of a capture",
		Description: "Debug a shader as Xcode's shader debugger does: it runs once more on the device's GPU for one pixel, one vertex or one thread of a captured call, also of its mesh or object function, and tells what every variable was set to, which branches and loops it went, and what the functions it calls got and returned, beside the lines of its source; with steps, one after another. Use gpu_replay with pixel first to find the call that paints a pixel wrong. The source is the one the app made its library from while it ran; an app that came with its shaders compiled needs file, the .metal file they were made from. With draw and a changed source, see what the call would draw with it, without building the app anew. Up to 8000 notes of a run fit, so of a long or endless loop the beginning is told",
	}, s.gpuShader)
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
		Title:       "Debug an app with LLDB",
		Description: "Debug an app of the device with the LLDB of this computer's Swift toolchain, the debugger Xcode uses: start it on an app with bundleId, then give it commands. It does what the debug_ tools for a run's own debugger do not: Swift expressions and po, breakpoints with conditions and commands, watchpoints, and Swift values as they are written. The first start for a version of iOS takes a minute, to read the names of the system's libraries. An editor debugs through the same server, with a launch configuration of type swipt, or joins the run with its session field",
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
			WithoutDiagnostics: input.Diagnostics != nil && !*input.Diagnostics,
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

// viewLines is how many lines of a view hierarchy are answered when no limit is given.
const viewLines = 400

func (s *Server) viewHierarchy(ctx context.Context, req *mcp.CallToolRequest, input viewHierarchyInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	if input.Limit < 0 {
		return nil, nil, E.New("limit must be positive")
	}
	limit := input.Limit
	if limit == 0 {
		limit = viewLines
	}
	if input.Object != "" {
		taken, found := run.Views()
		if !found {
			return nil, nil, E.New("the tree of run ", run.ID, " was not taken yet: call without object first")
		}
		object, found := taken.Find(input.Object)
		if !found {
			return nil, nil, E.New("no view or layer was at ", input.Object, " when the tree was taken; call without object to take it anew")
		}
		result := textResult(taken.Describe(object, input.Layers, limit))
		if picture := object.Picture(); picture != nil {
			result.Content = append(result.Content, &mcp.ImageContent{Data: picture, MIMEType: "image/png"})
		}
		return result, nil, nil
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		taken, err := run.TakeViews(ctx)
		if err != nil {
			return nil, nil, err
		}
		return textResult(taken.Text(nil, input.Layers, limit)), nil, nil
	})
}

type gpuCaptureInput struct {
	Run     string  `json:"run,omitempty" jsonschema:"The run to capture; the newest when left out"`
	Frames  int     `json:"frames,omitempty" jsonschema:"How many frames to capture, up to 60; 1 when left out"`
	Seconds float64 `json:"seconds,omitempty" jsonschema:"Capture for a time instead, up to 10: for work that draws nothing, or all of the app's"`
	Capture string  `json:"capture,omitempty" jsonschema:"Look at the saved capture of this name instead of capturing"`
	List    bool    `json:"list,omitempty" jsonschema:"List the saved captures"`
	Call    *int    `json:"call,omitempty" jsonschema:"Tell everything about the call with this number, as in #42"`
	Object  string  `json:"object,omitempty" jsonschema:"Tell everything about the object at this address, or the one with this label"`
	Objects bool    `json:"objects,omitempty" jsonschema:"List the buffers, textures, pipelines and so on, with their addresses"`
	All     bool    `json:"all,omitempty" jsonschema:"List every call rather than those that have the GPU do something"`
	Limit   int     `json:"limit,omitempty" jsonschema:"How many lines at most; 200 when left out"`
}

const (
	// gpuLines is how many lines of a capture are answered when no limit is given.
	gpuLines       = 200
	gpuSecondsMost = 10
	gpuFramesMost  = 60
)

func (s *Server) gpuCapture(ctx context.Context, req *mcp.CallToolRequest, input gpuCaptureInput) (*mcp.CallToolResult, any, error) {
	developer, err := s.developer()
	if err != nil {
		return nil, nil, err
	}
	switch {
	case input.Limit < 0:
		return nil, nil, E.New("limit must be positive")
	case input.Frames < 0 || input.Frames > gpuFramesMost:
		return nil, nil, E.New("frames must be between 1 and ", gpuFramesMost)
	case input.Seconds < 0 || input.Seconds > gpuSecondsMost:
		return nil, nil, E.New("seconds must be up to ", gpuSecondsMost)
	case input.Frames > 0 && input.Seconds > 0:
		return nil, nil, E.New("give frames or seconds, not both")
	}
	limit := input.Limit
	if limit == 0 {
		limit = gpuLines
	}
	if input.List {
		names, err := developer.CaptureNames()
		if err != nil {
			return nil, nil, err
		}
		if len(names) == 0 {
			return textResult("nothing was captured yet"), nil, nil
		}
		return textResult(strings.Join(names[:min(len(names), limit)], "\n")), nil, nil
	}
	if input.Capture == "" && input.Call == nil && input.Object == "" && !input.Objects {
		run, err := s.run(input.Run)
		if err != nil {
			return nil, nil, err
		}
		return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
			capture, err := run.CaptureGPU(ctx, devtools.GPUOptions{Frames: input.Frames, Time: time.Duration(input.Seconds * float64(time.Second))})
			if err != nil {
				return nil, nil, err
			}
			return textResult("saved as " + capture.Folder + "\n" + capture.Trace.Text(input.All, limit)), nil, nil
		})
	}
	capture, err := developer.Capture(input.Capture)
	if err != nil {
		return nil, nil, err
	}
	trace := capture.Trace
	switch {
	case input.Call != nil:
		if *input.Call < 0 || *input.Call >= len(trace.Calls) {
			return nil, nil, E.New("the capture's calls are 0 to ", len(trace.Calls)-1)
		}
		return textResult(trace.CallText(trace.Calls[*input.Call])), nil, nil
	case input.Object != "":
		object, err := trace.Named(input.Object)
		if err != nil {
			return nil, nil, err
		}
		var text strings.Builder
		text.WriteString(trace.ObjectText(object))
		var pictures [][]byte
		for _, contents := range object.Contents {
			if contents.Width == 0 || contents.Level > 0 || len(pictures) == gpuPicturesMost {
				continue
			}
			picture, err := trace.PNG(object, contents)
			if err != nil {
				text.WriteString("\n" + contents.Name + ": " + err.Error())
				continue
			}
			pictures = append(pictures, picture)
		}
		result := textResult(text.String())
		for _, picture := range pictures {
			result.Content = append(result.Content, &mcp.ImageContent{Data: picture, MIMEType: "image/png"})
		}
		return result, nil, nil
	case input.Objects:
		return textResult(trace.ResourcesText("", limit)), nil, nil
	}
	return textResult(trace.Text(input.All, limit)), nil, nil
}

type appEnvironmentInput struct {
	Run        string `json:"run,omitempty" jsonschema:"The run under LLDB; the newest when left out"`
	Appearance string `json:"appearance,omitempty" jsonschema:"light, dark or system"`
	TextSize   string `json:"textSize,omitempty" jsonschema:"xs, s, m, l, xl, xxl, xxxl, then the accessibility sizes ax1 to ax5, or system; l is what a device comes with"`
	Bold       string `json:"boldText,omitempty" jsonschema:"on, off or system"`
	Contrast   string `json:"contrast,omitempty" jsonschema:"high, normal or system"`
	Direction  string `json:"direction,omitempty" jsonschema:"rightToLeft, leftToRight or system"`
}

func (s *Server) appEnvironment(ctx context.Context, _ *mcp.CallToolRequest, input appEnvironmentInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	told, err := run.Override(ctx, devtools.Environment{Appearance: input.Appearance, TextSize: input.TextSize, Bold: input.Bold, Contrast: input.Contrast, Direction: input.Direction})
	if err != nil {
		return nil, nil, err
	}
	return textResult("now: " + told), nil, nil
}

type deviceConditionInput struct {
	Begin string `json:"begin,omitempty" jsonschema:"The identifier of the condition to begin, as the list tells it"`
	End   bool   `json:"end,omitempty" jsonschema:"End the condition that is active"`
}

func (s *Server) deviceCondition(ctx context.Context, _ *mcp.CallToolRequest, input deviceConditionInput) (*mcp.CallToolResult, any, error) {
	developer, err := s.developer()
	if err != nil {
		return nil, nil, err
	}
	switch {
	case input.Begin != "" && input.End:
		return nil, nil, E.New("give begin or end, not both: a condition takes the place of the one before")
	case input.End:
		if err = developer.EndDeviceCondition(ctx); err != nil {
			return nil, nil, err
		}
		return textResult("the device is as it was"), nil, nil
	case input.Begin != "":
		condition, profile, err := developer.SetDeviceCondition(ctx, input.Begin)
		if err != nil {
			return nil, nil, err
		}
		return textResult(condition.Name + " is " + profile.Name + " until device_condition is called with end"), nil, nil
	}
	conditions, err := developer.DeviceConditions(ctx)
	if err != nil {
		return nil, nil, err
	}
	var text strings.Builder
	for _, condition := range conditions {
		text.WriteString(condition.Name + "\n")
		for _, profile := range condition.Profiles {
			text.WriteString("  " + profile.ID + ": " + profile.Name)
			if profile.Description != "" {
				text.WriteString(" (" + strings.Join(strings.Fields(profile.Description), " ") + ")")
			}
			if profile.Active {
				text.WriteString(", active")
			}
			text.WriteString("\n")
		}
	}
	return textResult(strings.TrimSpace(text.String())), nil, nil
}

type gpuReplayInput struct {
	Run     string `json:"run,omitempty" jsonschema:"The run under LLDB to replay in; when left out, the newest there is, or the captured app is started"`
	Capture string `json:"capture,omitempty" jsonschema:"The saved capture; the newest when left out"`
	Call    *int   `json:"call,omitempty" jsonschema:"The number of the call to play to, as in #42"`
	Before  bool   `json:"before,omitempty" jsonschema:"Show how things are right before the call instead of after it"`
	Object  string `json:"object,omitempty" jsonschema:"Show this texture or buffer, by its address or label, instead of what the call changes"`
	Times   bool   `json:"times,omitempty" jsonschema:"Measure how long the GPU takes for each pass; with call too, for each call of the pass it is in"`
	Pixel   []int  `json:"pixel,omitempty" jsonschema:"Tell which calls of the whole capture changed this pixel, and to what: its x and y from the upper left corner, in the pixels of the texture. It is one of the texture the call draws into, or of object, or without either of the picture shown on the screen"`
}

func (s *Server) gpuReplay(ctx context.Context, req *mcp.CallToolRequest, input gpuReplayInput) (*mcp.CallToolResult, any, error) {
	developer, err := s.developer()
	if err != nil {
		return nil, nil, err
	}
	switch {
	case input.Pixel != nil && (input.Times || input.Before):
		return nil, nil, E.New("pixel goes with call or object, or alone")
	case input.Pixel != nil && len(input.Pixel) != 2:
		return nil, nil, E.New("pixel is two numbers, x and y")
	case input.Times && (input.Before || input.Object != ""):
		return nil, nil, E.New("times goes alone, or with a call for what each call of its pass costs")
	case input.Pixel == nil && !input.Times && input.Call == nil:
		return nil, nil, E.New("give call, to see what is drawn by then, or times, or pixel")
	}
	capture, err := developer.Capture(input.Capture)
	if err != nil {
		return nil, nil, err
	}
	var targets []gputrace.Target
	calls := 0
	var looked gputrace.Target
	if input.Pixel != nil {
		if looked, err = capture.PixelAt(input.Call, input.Object); err != nil {
			return nil, nil, err
		}
	} else if input.Call != nil && !input.Times {
		if targets, calls, err = capture.ReplayAt(*input.Call, input.Before, input.Object); err != nil {
			return nil, nil, err
		}
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		run, started, err := developer.Replayer(ctx, capture, input.Run, progressOf(ctx, req))
		if err != nil {
			return nil, nil, err
		}
		note := startedNote(run, started)
		if input.Times && input.Call != nil {
			costs, err := run.ReplayCosts(ctx, capture, *input.Call, progressOf(ctx, req))
			if err != nil {
				return nil, nil, err
			}
			return textResult(costs.Text(capture.Trace) + note), nil, nil
		}
		if input.Times {
			times, err := run.ReplayTimes(ctx, capture)
			if err != nil {
				return nil, nil, err
			}
			return textResult(capture.Trace.TimesText(times) + note), nil, nil
		}
		if input.Pixel != nil {
			history, err := run.ReplayPixel(ctx, capture, looked, input.Pixel[0], input.Pixel[1], progressOf(ctx, req))
			if err != nil {
				return nil, nil, err
			}
			return textResult(history.Text(capture.Trace) + note), nil, nil
		}
		replayed, err := run.ReplayTargets(ctx, capture, targets, calls)
		if err != nil {
			return nil, nil, err
		}
		when := "after"
		if input.Before {
			when = "before"
		}
		return replayedResult("right "+when+" #"+strconv.Itoa(*input.Call)+" "+capture.Trace.Calls[*input.Call].Text(), replayed, note), nil, nil
	})
}

type gpuGeometryInput struct {
	Run        string `json:"run,omitempty" jsonschema:"The run under LLDB to replay in; when left out, the newest there is, or the captured app is started"`
	Capture    string `json:"capture,omitempty" jsonschema:"The saved capture; the newest when left out"`
	Call       int    `json:"call" jsonschema:"The number of the draw call, as in #42"`
	Primitives *int   `json:"primitives,omitempty" jsonschema:"Tell so many of its points, lines or triangles with all that the vertex function gives for their vertices, up to 1000; 20 when left out"`
}

func (s *Server) gpuGeometry(ctx context.Context, req *mcp.CallToolRequest, input gpuGeometryInput) (*mcp.CallToolResult, any, error) {
	developer, err := s.developer()
	if err != nil {
		return nil, nil, err
	}
	capture, err := developer.Capture(input.Capture)
	if err != nil {
		return nil, nil, err
	}
	if _, err = capture.Drawing(input.Call); err != nil {
		return nil, nil, err
	}
	told := 20
	if input.Primitives != nil {
		told = min(max(*input.Primitives, 0), 1000)
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		run, started, err := developer.Replayer(ctx, capture, input.Run, progressOf(ctx, req))
		if err != nil {
			return nil, nil, err
		}
		geometry, picture, err := run.ReplayGeometry(ctx, capture, input.Call)
		if err != nil {
			return nil, nil, err
		}
		result := textResult("#" + strconv.Itoa(input.Call) + " " + capture.Trace.Calls[input.Call].Text() + "\n" + geometry.Text(told) + startedNote(run, started))
		result.Content = append(result.Content, &mcp.ImageContent{Data: picture, MIMEType: "image/png"})
		return result, nil, nil
	})
}

type gpuShaderInput struct {
	Run     string `json:"run,omitempty" jsonschema:"The run under LLDB to replay in; when left out, the newest there is, or the captured app is started"`
	Capture string `json:"capture,omitempty" jsonschema:"The saved capture; the newest when left out"`
	Call    int    `json:"call" jsonschema:"The number of the draw call or dispatch, as in #42"`
	Stage   string `json:"stage,omitempty" jsonschema:"fragment for a draw call, which it is when left out, or vertex; for one that draws meshes mesh or object in place of vertex"`
	At      []int  `json:"at,omitempty" jsonschema:"What to follow: for a fragment function the pixel's x and y from the upper left corner; for a vertex function the vertex and its instance, and the patch where it draws such; for a kernel, an object or a mesh function the thread's position in the grid, as three numbers, and for a mesh behind them the position of its object. gpu_geometry tells the numbers of vertices, patches, meshes and objects"`
	Steps   int    `json:"steps,omitempty" jsonschema:"Tell this many of its steps one by one too, up to 2000"`
	Pass    int    `json:"pass,omitempty" jsonschema:"Which of its runs to tell, from 1, where one call runs it more than once for the same pixel; the last when left out, whose color stays"`
	Source  string `json:"source,omitempty" jsonschema:"Use this source for the shader's library instead of the one of the app: all of it, with every function the app uses"`
	File    string `json:"file,omitempty" jsonschema:"Like source, from a .metal file on this computer, with the project's headers it includes. Needed where the app came with its shaders compiled"`
	Draw    bool   `json:"draw,omitempty" jsonschema:"With source or file: show what the call draws or writes with it, instead of following it"`
}

// shaderStepsMost is how many steps are told one by one.
const shaderStepsMost = 2000

func (s *Server) gpuShader(ctx context.Context, req *mcp.CallToolRequest, input gpuShaderInput) (*mcp.CallToolResult, any, error) {
	developer, err := s.developer()
	if err != nil {
		return nil, nil, err
	}
	want := devtools.ShaderRun{Call: input.Call, Stage: input.Stage, Source: input.Source}
	switch {
	case input.Source != "" && input.File != "":
		return nil, nil, E.New("give source or file, not both")
	case input.Draw && input.Source == "" && input.File == "":
		return nil, nil, E.New("draw shows another source at work: give source or file")
	case len(input.At) > len(want.At)+len(want.Of) || !input.Draw && len(input.At) == 0:
		return nil, nil, E.New("at is a pixel's x and y, a vertex with its instance and its patch, or a thread's position with that of a mesh's object behind it")
	}
	copy(want.Of[:], input.At[copy(want.At[:], input.At):])
	if input.File != "" {
		if want.Source, err = devtools.ShaderSource(input.File); err != nil {
			return nil, nil, err
		}
	}
	capture, err := developer.Capture(input.Capture)
	if err != nil {
		return nil, nil, err
	}
	if !input.Draw {
		if _, err = capture.CheckShader(want); err != nil {
			return nil, nil, err
		}
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		run, started, err := developer.Replayer(ctx, capture, input.Run, progressOf(ctx, req))
		if err != nil {
			return nil, nil, err
		}
		note := startedNote(run, started)
		if input.Draw {
			replayed, err := run.ReplayShader(ctx, capture, want)
			if err != nil {
				return nil, nil, err
			}
			return replayedResult("right after #"+strconv.Itoa(input.Call)+" "+capture.Trace.Calls[input.Call].Text()+", with the other source", replayed, note), nil, nil
		}
		trace, err := run.TraceShader(ctx, capture, want, progressOf(ctx, req))
		if err != nil {
			return nil, nil, err
		}
		return textResult(trace.Text(input.Pass, min(input.Steps, shaderStepsMost)) + note), nil, nil
	})
}

// startedNote tells that an app was started for a replay.
func startedNote(run *devtools.Run, started bool) string {
	if !started {
		return ""
	}
	return "\n(" + run.Bundle + " was started for it as run " + run.ID + ", held before it shows anything; debug_lldb with close ends it)"
}

// replayedResult answers what targets hold, textures as pictures.
func replayedResult(head string, replayed []gputrace.Replayed, note string) *mcp.CallToolResult {
	var text strings.Builder
	text.WriteString(head)
	result := textResult("")
	for index := range replayed {
		text.WriteString("\n" + replayed[index].Text())
		if replayed[index].Width == 0 {
			continue
		}
		picture, err := replayed[index].PNG()
		if err != nil {
			text.WriteString(": " + err.Error())
			continue
		}
		result.Content = append(result.Content, &mcp.ImageContent{Data: picture, MIMEType: "image/png"})
	}
	result.Content[0] = &mcp.TextContent{Text: text.String() + note}
	return result
}

// gpuPicturesMost is how many of a texture's pictures are answered: it may have many slices.
const gpuPicturesMost = 2

type appGaugesInput struct {
	Run     string `json:"run,omitempty" jsonschema:"The run; the newest when left out"`
	Seconds int    `json:"seconds,omitempty" jsonschema:"How long to measure, up to 120; 5 when left out"`
	Each    bool   `json:"each,omitempty" jsonschema:"List every second's reading too"`
	All     bool   `json:"all,omitempty" jsonschema:"Tell the readings there are already, up to half an hour back, instead of measuring anew"`
}

const (
	gaugeSeconds     = 5
	gaugeSecondsMost = 120
)

func (s *Server) appGauges(ctx context.Context, req *mcp.CallToolRequest, input appGaugesInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	if input.Seconds < 0 || input.Seconds > gaugeSecondsMost {
		return nil, nil, E.New("seconds must be from 1 to ", gaugeSecondsMost)
	}
	if input.All {
		readings, err := run.Gauges(ctx, time.Time{}, gaugeSeconds*time.Second)
		if err != nil {
			return nil, nil, err
		}
		return textResult(devtools.GaugesText(readings, input.Each)), nil, nil
	}
	seconds := input.Seconds
	if seconds == 0 {
		seconds = gaugeSeconds
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		began := time.Now()
		var readings []devtools.Reading
		for since := began; len(readings) < seconds; since = readings[len(readings)-1].At {
			// The first reading takes the device some seconds.
			more, err := run.Gauges(ctx, since, 3*gaugeSeconds*time.Second)
			if err != nil {
				return nil, nil, err
			}
			if len(more) == 0 {
				return nil, nil, E.New("the device tells nothing of the process")
			}
			readings = append(readings, more...)
		}
		return textResult(devtools.GaugesText(readings, input.Each)), nil, nil
	})
}

type memoryGraphInput struct {
	Run    string `json:"run,omitempty" jsonschema:"The run; the newest when left out"`
	Leaks  bool   `json:"leaks,omitempty" jsonschema:"Look for leaks instead"`
	Name   string `json:"name,omitempty" jsonschema:"A part of the classes' names, or one in full for its objects"`
	Own    bool   `json:"own,omitempty" jsonschema:"Only the app's own classes"`
	Object string `json:"object,omitempty" jsonschema:"The address of an object, such as 0x15057fd60"`
	Again  bool   `json:"again,omitempty" jsonschema:"Read the memory anew"`
	Save   bool   `json:"save,omitempty" jsonschema:"Save the graph as a .memgraph file for Xcode too"`
	Limit  int    `json:"limit,omitempty" jsonschema:"How many lines at most; 40 when left out"`
}

// memoryLines is how many lines of memory are answered when no limit is given.
const memoryLines = 40

func (s *Server) memoryGraph(ctx context.Context, req *mcp.CallToolRequest, input memoryGraphInput) (*mcp.CallToolResult, any, error) {
	run, err := s.run(input.Run)
	if err != nil {
		return nil, nil, err
	}
	if input.Limit < 0 {
		return nil, nil, E.New("limit must be positive")
	}
	limit := input.Limit
	if limit == 0 {
		limit = memoryLines
	}
	var address uint64
	if input.Object != "" {
		if address, err = strconv.ParseUint(strings.TrimPrefix(strings.ToLower(input.Object), "0x"), 16, 64); err != nil {
			return nil, nil, E.New("object must be an address, such as 0x15057fd60")
		}
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		answer := func(text string) (*mcp.CallToolResult, any, error) {
			if input.Save {
				file, err := run.SaveMemory(input.Leaks)
				if err != nil {
					return nil, nil, err
				}
				text += "\n\nsaved as " + file
			}
			return textResult(text), nil, nil
		}
		if input.Leaks {
			graph, err := run.TakeLeaks(ctx)
			if err != nil {
				return nil, nil, err
			}
			return answer(graph.LeaksText(limit))
		}
		graph, taken, found := run.Memory()
		if fresh := input.Object == "" && input.Name == ""; !found || input.Again || fresh {
			if graph, err = run.TakeMemory(ctx); err != nil {
				return nil, nil, err
			}
			taken = time.Now()
		}
		age := fmt.Sprintf("(as of %s)\n", taken.Format("15:04:05"))
		if input.Object != "" {
			index, found := graph.Find(address)
			if !found {
				return nil, nil, E.New("nothing was at ", input.Object, " when the memory was read at ", taken.Format("15:04:05"), "; set again to read it anew")
			}
			return answer(age + graph.ObjectText(index, limit))
		}
		if input.Name != "" && len(graph.Instances(input.Name)) > 0 {
			return answer(age + graph.InstancesText(input.Name, limit))
		}
		return answer(age + graph.HeapText(memgraph.Selection{Name: input.Name, Own: input.Own, Limit: limit}))
	})
}

// lldbWait is how long LLDB's commands wait for the app to stop when no time is given.
const lldbWait = 15 * time.Second

func (s *Server) debugLLDB(ctx context.Context, req *mcp.CallToolRequest, input debugLLDBInput) (*mcp.CallToolResult, any, error) {
	developer, err := s.developer()
	if err != nil {
		return nil, nil, err
	}
	if input.PID < 0 {
		return nil, nil, E.New("pid must be positive")
	}
	// Whoever reaches this tool is trusted with the device, not with this computer.
	for _, command := range input.Commands {
		if err = lldb.CheckCommand(command); err != nil {
			return nil, nil, err
		}
	}
	wait := lldbWait
	if input.WaitMs != nil {
		if wait, err = waitOf(*input.WaitMs, 0); err != nil {
			return nil, nil, err
		}
	}
	starts := input.BundleID != "" || input.PID != 0
	switch {
	case input.Close:
		ended := 0
		if run, err := developer.Run(input.Run); err == nil {
			if session, err := run.LLDB(); err == nil {
				session.Close()
				ended++
			}
		}
		return textResult(strconv.Itoa(ended) + " LLDB sessions ended, " + strconv.Itoa(developer.CloseBridges()) + " ports closed"), nil, nil
	case input.Port:
		return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
			bridge, err := developer.OpenLLDB(ctx, devtools.BridgeOptions{Bundle: input.BundleID, PID: uint64(input.PID), Launch: input.Launch, Arguments: input.Arguments, Environment: input.Environment})
			if err != nil {
				return nil, nil, err
			}
			return textResult(bridgeText(bridge)), nil, nil
		})
	case !starts && len(input.Commands) == 0:
		return nil, nil, E.New("give commands for the LLDB on a run, or a bundleId to start one on")
	case input.GPUCapture && !input.Launch:
		return nil, nil, E.New("gpuCapture is for an app that is launched: set launch too")
	case starts && input.Run != "":
		return nil, nil, E.New("run names an LLDB that is there; bundleId and pid start a new one")
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		var text strings.Builder
		var run *devtools.Run
		if starts {
			run, err = developer.StartLLDB(ctx, devtools.LLDBOptions{
				Bundle: input.BundleID, PID: uint64(input.PID), Launch: input.Launch, Arguments: input.Arguments, Environment: input.Environment,
				Program: input.Program, Sources: input.Sources, Progress: progressOf(ctx, req), GPU: input.GPUCapture,
			})
			if err != nil {
				return nil, nil, err
			}
		} else if run, err = s.run(input.Run); err != nil {
			return nil, nil, err
		}
		session, err := run.LLDB()
		if err != nil {
			return nil, nil, err
		}
		if starts && len(input.Commands) == 0 {
			text.WriteString(session.Where(ctx, session.State()) + "\n")
		}
		results, state, err := session.Command(ctx, input.Commands, wait)
		for _, result := range results {
			text.WriteString("(lldb) " + result.Command + "\n")
			for _, part := range []string{result.Output, result.Stop} {
				if part != "" {
					text.WriteString(part + "\n")
				}
			}
		}
		if err != nil {
			return nil, nil, E.Cause(err, text.String())
		}
		if left := len(input.Commands) - len(results); left > 0 {
			text.WriteString("the last " + strconv.Itoa(left) + " commands were not given: ")
			if state.Ended {
				text.WriteString("the process has ended\n")
			} else {
				text.WriteString("the app runs and did not stop within " + wait.String() + "\n")
			}
		}
		text.WriteString(run.Status().Text())
		return textResult(text.String()), nil, nil
	})
}

// progressOf tells a client that asked for it what a call is at.
func progressOf(ctx context.Context, req *mcp.CallToolRequest) func(text string) {
	token := req.Params.GetProgressToken()
	step := 0.0
	return func(text string) {
		if token != nil && text != "" {
			step++
			_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Progress: step, Message: text})
		}
	}
}

func bridgeText(bridge *devtools.LLDBBridge) string {
	var text strings.Builder
	text.WriteString("debugserver holds process " + strconv.FormatUint(bridge.PID, 10) + ", stopped, on 127.0.0.1:" + strconv.Itoa(bridge.Port) + ".\nIn LLDB:\n")
	for _, command := range bridge.Commands() {
		text.WriteString("  " + command + "\n")
	}
	text.WriteString("Then set breakpoints and `continue`. The port serves one debugger session; detaching or quitting LLDB lets the process go on.\n")
	text.WriteString("An LLDB of your own reads every library's symbols from the device's memory when it connects, which takes seconds over USB and minutes over Wi-Fi; without port, LLDB finds them on this computer.")
	if bridge.Run != nil {
		text.WriteString("\nThe app's output is gathered in run " + bridge.Run.ID + "; read it with app_output.")
	}
	return text.String()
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
