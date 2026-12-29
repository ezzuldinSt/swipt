package devtools

import (
	"context"
	_ "embed"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/afc"
	"github.com/swipt-automation/swipt/internal/coredevice/housearrest"
	"github.com/swipt-automation/swipt/internal/gputrace"
)

// Xcode replays a capture on the device it was made on: it plays the frame up to a draw call and
// shows what the targets hold then, and it times the passes. The engine that does it is part of
// iOS, GPUToolsReplay, and Xcode drives it from an app of its own, MTLReplayer. Here it is loaded
// into the app that is debugged, where LLDB can call it.

// replaySource is what is compiled in the app: see the file.
//
//go:embed replay.mm
var replaySource string

const (
	replayEngine = "/System/Library/PrivateFrameworks/GPUToolsReplay.framework/GPUToolsReplay"
	// replayRounds is how often everything is played to time it.
	replayRounds = 7
	// replayPicture is how many pixels a picture has at most in a direction.
	replayPicture = 1024
	// appStart is a good place to load the engine in an app that was only just started.
	appStart = "UIApplicationMain"
)

// replayCommands give LLDB the commands to load the engine with what goes with it, and to call
// it. The engine wants its host to make its memory pools, with a function that it does not
// export: the one that GTMTLReplayClient_createNewTransport calls right before
// GTMTLReplayClient_init.
var replayCommands = []string{
	"script -l python -- exec(" + strconv.Quote(strings.Join([]string{
		"def swipt_replay_value(debugger, code, top):",
		"    options = lldb.SBExpressionOptions()",
		"    options.SetTimeoutInMicroSeconds(180000000)",
		"    options.SetOneThreadTimeoutInMicroSeconds(250000)",
		"    options.SetTryAllThreads(True)",
		"    options.SetTrapExceptions(False)",
		"    options.SetIgnoreBreakpoints(True)",
		"    options.SetLanguage(lldb.eLanguageTypeObjC_plus_plus)",
		"    if top:",
		"        options.SetTopLevel(True)",
		"    else:",
		"        options.SetPrefix('extern \"C\" const char *swiptReplayLoad(const char *, unsigned long, unsigned long, unsigned long); extern \"C\" const char *swiptReplayFetch(const unsigned long *, unsigned long, const char *); extern \"C\" const char *swiptReplayTime(const unsigned long *, const unsigned long *, unsigned long, unsigned long); extern \"C\" const char *swiptReplayPixel(const unsigned long *, const unsigned long *, unsigned long, unsigned long, unsigned long, unsigned long); extern \"C\" const char *swiptReplayCosts(const unsigned long *, const unsigned long *, unsigned long, unsigned long); extern \"C\" const char *swiptReplayUpdate(unsigned long, unsigned long, const char *, const char *, bool); extern \"C\" const char *swiptReplayTrace(const unsigned long *, unsigned long, unsigned long, unsigned long, unsigned long, unsigned long); extern \"C\" unsigned long swiptDeviceAt(void);')",
		// The engine needs the app's other threads to run, and one that comes to a breakpoint
		// would end the call.
		"    target = debugger.GetSelectedTarget()",
		"    resting = [each for each in target.breakpoint_iter() if each.IsEnabled()]",
		"    for each in resting:",
		"        each.SetEnabled(False)",
		"    try:",
		"        return target.GetProcess().GetSelectedThread().GetFrameAtIndex(0).EvaluateExpression(code, options)",
		"    finally:",
		"        for each in resting:",
		"            each.SetEnabled(True)",
		"def swipt_replay(debugger, command, result, internal_dict):",
		"    process = debugger.GetSelectedTarget().GetProcess()",
		"    value = swipt_replay_value(debugger, command, False)",
		"    error = lldb.SBError()",
		"    text = process.ReadCStringFromMemory(value.GetValueAsUnsigned(), 4194304, error) if value.GetValueAsUnsigned() else ''",
		"    failure = str(value.GetError())",
		// LLDB names the thread that asked, and not another that ended it.
		"    for thread in process if value.GetError().Fail() else []:",
		"        if thread.GetStopReason() == lldb.eStopReasonException:",
		"            frame = thread.GetFrameAtIndex(0)",
		"            failure = 'the engine crashed, so start the app anew for the next replay: %s in %s of %s' % (thread.GetStopDescription(256), frame.GetFunctionName(), frame.GetModule().GetFileSpec().GetFilename())",
		"    result.AppendMessage('error: ' + failure if value.GetError().Fail() else 'text ' + text)",
		"def swipt_replay_start(debugger, command, result, internal_dict):",
		"    target = debugger.GetSelectedTarget()",
		"    engine = swipt_replay_value(debugger, '(void *)dlopen(\"" + replayEngine + "\", 1)', False)",
		"    if not engine.GetValueAsUnsigned():",
		"        result.AppendMessage('error: this version of iOS has no engine to replay captures: %s' % engine.GetError())",
		"        return",
		"    symbols = {}",
		"    for name in ('GTMTLReplayController_init', 'GTMTLReplayClient_init', 'GTMTLReplayClient_createNewTransport', 'GTMTLReplayClient_preferDevice'):",
		"        found = target.FindFunctions(name, lldb.eFunctionNameTypeFull)",
		"        if not found.GetSize():",
		"            result.AppendMessage('error: the engine of this version of iOS has no ' + name)",
		"            return",
		"        symbols[name] = found[0].GetSymbol()",
		"    at = lambda name: symbols[name].GetStartAddress().GetLoadAddress(target)",
		"    pools, last = 0, 0",
		"    for instruction in symbols['GTMTLReplayClient_createNewTransport'].GetInstructions(target):",
		"        if instruction.GetMnemonic(target) == 'bl':",
		"            called = int(instruction.GetOperands(target), 16)",
		"            if called == at('GTMTLReplayClient_init'):",
		"                pools = last",
		"                break",
		"            last = called",
		"    if not pools:",
		"        result.AppendMessage('error: the engine of this version of iOS is put together in another way')",
		"        return",
		"    made = swipt_replay_value(debugger, open(command, encoding='utf-8').read(), True).GetError()",
		// Definitions have no result, which is told as an error of this number.
		"    if made.Fail() and made.GetError() != 0x1001:",
		"        result.AppendMessage('error: what drives the engine does not compile: %s' % made)",
		"        return",
		// Where Metal hands out a device that records, the engine is led to the bare one: to load
		// the address behind and branch there takes 16 bytes of the function.
		"    device = swipt_replay_value(debugger, '(unsigned long)swiptDeviceAt()', False)",
		"    if device.GetError().Fail():",
		"        result.AppendMessage('error: ask Metal for its device: %s' % device.GetError())",
		"        return",
		"    if device.GetValueAsUnsigned():",
		"        error = lldb.SBError()",
		"        code = bytes.fromhex('5000005800021fd6') + device.GetValueAsUnsigned().to_bytes(8, 'little')",
		"        if target.GetProcess().WriteMemory(at('GTMTLReplayClient_preferDevice'), code, error) != len(code):",
		"            result.AppendMessage('error: lead the engine to the GPU: %s' % error)",
		"            return",
		"    result.AppendMessage('functions %d %d %d' % (pools, at('GTMTLReplayController_init'), at('GTMTLReplayClient_init')))",
	}, "\n")) + ")",
	"command script add --overwrite --function swipt_replay swipt-replay",
	"command script add --overwrite --function swipt_replay_start swipt-replay-start",
}

// gpuReplay is the engine in an app.
type gpuReplay struct {
	// adapter is the LLDB that knows it: another that took over has to be told.
	adapter debugAdapter
	// functions are the addresses the engine is started with, as they are passed on.
	functions string
	// folder is the capture that is open, and temporary the app's folder for files.
	folder    string
	temporary string
}

// Replayer answers a run whose app can replay a capture: the one that is asked for, or one under
// LLDB, or else the captured app, started for it.
func (m *Manager) Replayer(ctx context.Context, capture *GPUCapture, id string, progress func(string)) (run *Run, started bool, err error) {
	if id != "" {
		run, err = m.Run(id)
		if err == nil {
			_, err = run.LLDB()
		}
		return run, false, err
	}
	for _, run := range m.Runs() {
		if _, err := run.LLDB(); err == nil {
			return run, false, nil
		}
	}
	bundle := bundleOf(capture)
	if bundle == "" {
		return nil, false, E.New("a capture is replayed in an app under LLDB: start one with debug_lldb")
	}
	if run, err = m.StartLLDB(ctx, LLDBOptions{Bundle: bundle, Launch: true, LogLevel: LogLevelNone, Progress: progress}); err != nil {
		return nil, false, E.Cause(err, "start ", bundle, " to replay its capture in it")
	}
	return run, true, nil
}

// bundleOf answers the app of a capture, which its name begins with, before the day and the time.
func bundleOf(capture *GPUCapture) string {
	parts := strings.Split(strings.TrimSuffix(filepath.Base(capture.Folder), captureEnding), "-")
	if len(parts) < 3 || strings.Contains(parts[0], "_") {
		return ""
	}
	return strings.Join(parts[:len(parts)-2], "-")
}

// call answers a call of the capture by its number.
func (c *GPUCapture) call(index int) (*gputrace.Call, error) {
	if index < 0 || index >= len(c.Trace.Calls) {
		return nil, E.New("the capture's calls are 0 to ", len(c.Trace.Calls)-1)
	}
	return c.Trace.Calls[index], nil
}

// ReplayAt answers what to look at right before or after a call: what it may change, or one
// object; and how many of the capture's calls are made by then.
func (c *GPUCapture) ReplayAt(index int, before bool, object string) (targets []gputrace.Target, calls int, err error) {
	call, err := c.call(index)
	if err != nil {
		return nil, 0, err
	}
	calls = index + 1
	if before {
		calls = index
	}
	if object != "" {
		named, err := c.Trace.Named(object)
		if err != nil {
			return nil, 0, err
		}
		return []gputrace.Target{{Object: named}}, calls, nil
	}
	if targets = c.Trace.Targets(call); len(targets) == 0 {
		return nil, 0, E.New("call #", index, " changes nothing the capture tells of: choose a draw call, a dispatch or a copy, or name an object")
	}
	return targets, calls, nil
}

// ReplayTargets plays a capture up to the point where a number of its calls are made and answers
// what the targets hold then.
func (r *Run) ReplayTargets(ctx context.Context, capture *GPUCapture, targets []gputrace.Target, calls int) (replayed []gputrace.Replayed, err error) {
	if len(targets) == 0 {
		return nil, E.New("there is nothing to look at")
	}
	err = r.replaying(ctx, capture, func(c *gpuCapture, _ *afc.Client) error {
		replayed, err = c.targets(ctx, capture, targets, calls)
		return err
	})
	return replayed, err
}

// targets is ReplayTargets in an app whose engine has the capture open.
func (c *gpuCapture) targets(ctx context.Context, capture *GPUCapture, targets []gputrace.Target, calls int) ([]gputrace.Replayed, error) {
	requests := make([][10]uint64, 0, len(targets))
	for _, target := range targets {
		request, err := capture.Trace.ReplayRequest(target, calls, replayPicture)
		if err != nil {
			return nil, err
		}
		requests = append(requests, request)
	}
	data, err := c.fetch(ctx, requests)
	if err != nil {
		return nil, err
	}
	replayed, err := gputrace.ReadReplayed(data, targets)
	for _, one := range replayed {
		if one.Target.Object.Class == "MTLBuffer" && c.l.moved != nil {
			c.l.moved.Back(one.Data)
		}
	}
	if err == nil && len(replayed) == 0 {
		err = E.New("the engine answers nothing of ", targets[0].Object.Title(), " there")
	}
	return replayed, err
}

// fetch has swiptReplayFetch ask the engine and answers what it answers, by a file.
func (c *gpuCapture) fetch(ctx context.Context, requests [][10]uint64) ([]byte, error) {
	numbers := make([]string, 0, len(requests)*10)
	for _, request := range requests {
		for _, number := range request {
			numbers = append(numbers, strconv.FormatUint(number, 10))
		}
	}
	file := path.Join(c.l.replay.temporary, "swipt-"+time.Now().Format("150405.000")+".replayed")
	remote, err := inContainer(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.files.Remove(remote) }()
	if err = c.replay(ctx, "unsigned long swiptList_[] = {"+strings.Join(numbers, ",")+"}; (const char *)swiptReplayFetch(swiptList_, "+strconv.Itoa(len(requests))+", "+strconv.Quote(file)+")"); err != nil {
		return nil, err
	}
	return c.files.ReadFile(remote)
}

// PixelAt answers the texture in which a pixel is looked for: a named one, or what a call draws
// into, or what the capture shows on the screen.
func (c *GPUCapture) PixelAt(index *int, object string) (gputrace.Target, error) {
	if object != "" {
		named, err := c.Trace.Named(object)
		if err != nil {
			return gputrace.Target{}, err
		}
		return gputrace.Target{Object: named}, nil
	}
	if index == nil {
		return c.Trace.PixelTarget(nil)
	}
	if *index < 0 || *index >= len(c.Trace.Calls) {
		return gputrace.Target{}, E.New("the capture's calls are 0 to ", len(c.Trace.Calls)-1)
	}
	return c.Trace.PixelTarget(c.Trace.Calls[*index])
}

const (
	// pixelSteps is how many points of a capture a pixel is looked at, the last ones. For each
	// the whole texture is read by the engine.
	pixelSteps = 2000
	// pixelWithin is how long the app is asked at one go, about.
	pixelWithin = 5 * time.Second
)

// ReplayPixel plays a capture from call to call and answers which of them changed a pixel, and to
// what.
func (r *Run) ReplayPixel(ctx context.Context, capture *GPUCapture, target gputrace.Target, x, y int, progress func(string)) (*gputrace.PixelHistory, error) {
	request, column, row, size, err := capture.Trace.PixelRequest(target, x, y)
	if err != nil {
		return nil, err
	}
	steps := capture.Trace.PixelSteps(target)
	if len(steps) == 0 {
		return nil, E.New("nothing in the capture draws into ", target.Object.Title(), " or copies to it")
	}
	history := &gputrace.PixelHistory{Target: target, X: x, Y: y}
	if len(steps) > pixelSteps {
		history.Earlier = len(steps) - pixelSteps
		steps = steps[history.Earlier:]
	}
	numbers := make([]string, len(request))
	for index, number := range request {
		numbers[index] = strconv.FormatUint(number, 10)
	}
	var text strings.Builder
	err = r.replaying(ctx, capture, func(c *gpuCapture, _ *afc.Client) error {
		for from, count := 0, 8; from < len(steps); {
			calls := make([]string, 0, count)
			for _, step := range steps[from:min(from+count, len(steps))] {
				calls = append(calls, strconv.Itoa(step.Calls)+","+strconv.FormatUint(target.Object.NumberAt(step.Calls), 10))
			}
			if progress != nil && from > 0 {
				progress("looked at the pixel after " + strconv.Itoa(from) + " of " + strconv.Itoa(len(steps)) + " steps")
			}
			at := time.Now()
			told, err := c.replayed(ctx, "unsigned long swiptRequest_[] = {"+strings.Join(numbers, ",")+"}, swiptCalls_[] = {"+strings.Join(calls, ",")+"}; (const char *)swiptReplayPixel(swiptRequest_, swiptCalls_, "+
				strconv.Itoa(len(calls))+", "+strconv.Itoa(column)+", "+strconv.Itoa(row)+", "+strconv.Itoa(size)+")")
			if err != nil {
				return err
			}
			text.WriteString(told + "\n")
			from += len(calls)
			took := max(time.Since(at), time.Millisecond)
			count = min(max(int(time.Duration(len(calls))*pixelWithin/took), 1), 4*count, 256)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err = history.ReadPixels(text.String(), steps); err != nil {
		return nil, err
	}
	return history, nil
}

// ReplayTimes plays a capture several times and answers how long the GPU takes for each pass.
func (r *Run) ReplayTimes(ctx context.Context, capture *GPUCapture) ([]gputrace.PassTime, error) {
	first, request, found := capture.Trace.WholeRequests()
	if !found {
		return nil, E.New("the capture has nothing to replay it by: no texture or buffer that was there before")
	}
	passes, _, _, _ := capture.Trace.Counts()
	var times []gputrace.PassTime
	err := r.replaying(ctx, capture, func(c *gpuCapture, _ *afc.Client) error {
		text, err := c.replayed(ctx, swiptNumbers("swiptFirst_", first)+swiptNumbers("swiptWanted_", request)+"(const char *)swiptReplayTime(swiptFirst_, swiptWanted_, "+strconv.Itoa(replayRounds)+", "+strconv.Itoa(2*passes+64)+")")
		if err != nil {
			return err
		}
		times, err = capture.Trace.ReadTimes(text)
		return err
	})
	return times, err
}

// swiptNumbers is a request as the functions of replay.mm take it, by a name.
func swiptNumbers(name string, request [10]uint64) string {
	numbers := make([]string, len(request))
	for index, number := range request {
		numbers[index] = strconv.FormatUint(number, 10)
	}
	return "unsigned long " + name + "[] = {" + strings.Join(numbers, ",") + "}; "
}

const (
	// costRounds is how often each call is timed, and costCalls how many of a pass are at most.
	costRounds = 5
	costCalls  = 1000
	// costChunk is how many are timed at one go.
	costChunk = 256
)

// ReplayCosts plays the pass that a call is in several times, one call after another, and answers
// how long the GPU takes for each that has it do something.
func (r *Run) ReplayCosts(ctx context.Context, capture *GPUCapture, index int, progress func(string)) (*gputrace.PassCosts, error) {
	call, err := capture.call(index)
	if err != nil {
		return nil, err
	}
	costs, err := capture.Trace.CostsOf(call, costCalls)
	if err != nil {
		return nil, err
	}
	last := costs.Calls[len(costs.Calls)-1].Call
	request, found := capture.Trace.CallRequest(last, last.Index+1)
	if !found {
		return nil, E.New("the capture has nothing to replay it by: no texture or buffer that was there before")
	}
	passes, _, _, _ := capture.Trace.Counts()
	err = r.replaying(ctx, capture, func(c *gpuCapture, _ *afc.Client) error {
		var points []int
		for range costRounds {
			points = append(points, costs.Points()...)
		}
		var told strings.Builder
		for from := 0; from < len(points); from += costChunk {
			if progress != nil && from > 0 {
				progress("timed " + strconv.Itoa(from) + " of " + strconv.Itoa(len(points)) + " steps, in " + strconv.Itoa(costRounds) + " rounds")
			}
			chunk := points[from:min(from+costChunk, len(points))]
			if from > 0 && chunk[0] <= points[from-1] {
				told.WriteString("next\n")
			}
			calls := make([]string, len(chunk))
			for index, point := range chunk {
				calls[index] = strconv.Itoa(point)
			}
			text, err := c.replayed(ctx, "unsigned long swiptCalls_[] = {"+strings.Join(calls, ",")+"}; "+swiptNumbers("swiptWanted_", request)+"(const char *)swiptReplayCosts(swiptWanted_, swiptCalls_, "+strconv.Itoa(len(calls))+", "+strconv.Itoa(2*passes+64)+")")
			if err != nil {
				return err
			}
			told.WriteString(text + "\n")
		}
		for round := range strings.SplitSeq(told.String(), "next\n") {
			if err := costs.ReadRound(round); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return costs, nil
}

// replaying has a capture open in the app's engine while something is done with it.
func (r *Run) replaying(ctx context.Context, capture *GPUCapture, do func(c *gpuCapture, files *afc.Client) error) error {
	l, err := r.LLDB()
	if err != nil {
		return err
	}
	if !l.capturing.TryLock() {
		return E.New("a capture is being made or replayed already")
	}
	defer l.capturing.Unlock()
	files, err := housearrest.Open(ctx, r.device, r.Bundle, false)
	if err != nil {
		return E.Cause(err, "open the app's folder on the device")
	}
	defer files.Close()
	stop := context.AfterFunc(ctx, func() { files.Close() })
	defer stop()
	remote, err := l.place(files, capture)
	if err != nil {
		return E.Cause(err, "copy the capture to the device")
	}
	c := &gpuCapture{l: l, adapter: l.current(), files: files}
	running, release, err := c.borrow(ctx)
	if err != nil {
		return err
	}
	defer release()
	if running {
		err = c.settle(ctx)
	} else if now, _ := c.adapter.State(); now.Stop != nil && l.starting(ctx, c) {
		err = c.until(ctx, appStart, time.Minute)
	}
	if err != nil {
		return err
	}
	if err = c.open(ctx, capture.Folder, remote); err != nil {
		return err
	}
	return do(c, files)
}

// starting tells whether none of the app's code has run yet, when nothing can be asked of it.
func (l *LLDB) starting(ctx context.Context, c *gpuCapture) bool {
	frame, err := c.ask(ctx, "frame info")
	return err == nil && strings.Contains(frame, "_dyld_start")
}

// open has the engine open a capture that is in the app's folder.
func (c *gpuCapture) open(ctx context.Context, folder, remote string) error {
	engine := c.l.replay
	if engine == nil || engine.adapter != c.adapter {
		for _, command := range append(append([]string{}, textCommand...), replayCommands...) {
			answer, err := c.ask(ctx, command)
			if err == nil && strings.Contains(answer, "Error: ") {
				err = E.New("LLDB answered ", answer)
			}
			if err != nil {
				return err
			}
		}
		source, err := os.CreateTemp("", "swipt-replay-*.mm")
		if err != nil {
			return err
		}
		defer os.Remove(source.Name())
		_, err = source.WriteString(replaySource)
		if err = E.Errors(err, source.Close()); err != nil {
			return err
		}
		answer, err := c.ask(ctx, "swipt-replay-start "+filepath.ToSlash(source.Name()))
		if err != nil {
			return err
		}
		functions, found := strings.CutPrefix(answer, "functions ")
		if !found {
			return E.New("the engine did not start: ", answer)
		}
		temporary, err := c.text(ctx, `(const char *)[(id)NSTemporaryDirectory() UTF8String]`)
		if err != nil {
			return err
		}
		engine = &gpuReplay{adapter: c.adapter, functions: strings.Join(strings.Fields(functions), "UL, ") + "UL", temporary: temporary}
		c.l.replay = engine
	}
	if engine.folder == folder {
		return nil
	}
	engine.folder = ""
	if err := c.replay(ctx, "(const char *)swiptReplayLoad("+strconv.Quote(path.Join(engine.temporary, path.Base(remote)))+", "+engine.functions+")"); err != nil {
		return E.Cause(err, "open the capture on the device")
	}
	engine.folder = folder
	return nil
}

// replayed answers what one of the functions of replay.mm tells.
func (c *gpuCapture) replayed(ctx context.Context, expression string) (string, error) {
	answer, err := c.ask(ctx, "swipt-replay "+expression)
	if err == nil && !strings.HasPrefix(answer, "text") {
		err = E.New("LLDB answered ", answer)
	}
	answer = strings.TrimSpace(strings.TrimPrefix(answer, "text"))
	if _, why, lost := strings.Cut(answer, errGPULost.Error()+": "); lost {
		// The engine is started anew for the next one.
		c.l.replay.folder = ""
		return "", E.Extend(errGPULost, why)
	}
	return answer, err
}

// errGPULost is what replay.mm says when the GPU gave its work up. Whatever the engine answers then
// is from before.
var errGPULost = E.New("the GPU gave the work up")

// replay calls one that tells only what went wrong.
func (c *gpuCapture) replay(ctx context.Context, expression string) error {
	failure, err := c.replayed(ctx, expression)
	if err == nil && failure != "" {
		err = E.New(failure)
	}
	return err
}

const (
	// movedBy is how much higher the addresses of a capture are put than the app has them, times
	// how many were before it: far above what the app itself takes of the GPU's memory.
	movedBy = 64 << 30
	// movedMost is how many follow before the first place is taken again.
	movedMost = 24
)

// place has a capture in the app's folder, with its addresses where the GPU has room.
func (l *LLDB) place(files *afc.Client, capture *GPUCapture) (remote string, err error) {
	remote, there := l.remotes[capture.Folder]
	if there && l.placed {
		return remote, nil
	}
	var other map[string][]byte
	move, moved := capture.Trace.Moved(movedBy * uint64(l.lent+1))
	if moved {
		if other, err = move.Files(); err != nil {
			return "", err
		}
	}
	if !there {
		if remote, err = l.lend(files, capture.Folder, other); err != nil {
			return "", err
		}
	}
	for name, data := range other {
		if err = files.WriteFile(path.Join(remote, name), data); err != nil {
			l.forgetCaptures(files)
			return "", err
		}
	}
	l.placed, l.moved = true, nil
	if moved {
		l.moved = move
		// The engine may keep what it had of the capture before.
		l.lent = (l.lent + 1) % movedMost
	}
	return remote, nil
}

// lend copies a capture into the app's folder, but for some of its files.
func (l *LLDB) lend(files *afc.Client, folder string, but map[string][]byte) (remote string, err error) {
	l.forgetCaptures(files)
	remote = path.Join("/tmp", "swipt-"+time.Now().Format("150405.000")+captureEnding)
	if err = files.MakeDirectory(remote); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(folder)
	for _, entry := range entries {
		if err != nil {
			break
		}
		if entry.IsDir() || but[entry.Name()] != nil {
			continue
		}
		var source *os.File
		if source, err = os.Open(filepath.Join(folder, entry.Name())); err == nil {
			err = files.Upload(path.Join(remote, entry.Name()), source)
			source.Close()
		}
	}
	if err != nil {
		_ = files.RemoveAll(remote)
		return "", err
	}
	l.remotes = map[string]string{folder: remote}
	return remote, nil
}

// forgetCaptures removes the captures that are in the app's folder.
func (l *LLDB) forgetCaptures(files *afc.Client) {
	for _, remote := range l.remotes {
		_ = files.RemoveAll(remote)
	}
	l.remotes, l.placed = nil, false
	if l.replay != nil {
		l.replay.folder = ""
	}
}

// forgetReplay removes what replays left in the app's folder, as the session ends.
func (l *LLDB) forgetReplay() {
	if !l.capturing.TryLock() {
		return
	}
	defer l.capturing.Unlock()
	if l.run == nil || len(l.remotes) == 0 && l.replay == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	files, err := housearrest.Open(ctx, l.run.device, l.run.Bundle, false)
	if err != nil {
		return
	}
	defer files.Close()
	stop := context.AfterFunc(ctx, func() { files.Close() })
	defer stop()
	l.forgetCaptures(files)
	if l.replay == nil {
		return
	}
	names, _ := files.ReadDirectory("/tmp")
	for _, name := range names {
		if ofEngine(name, l.run.PID) {
			// It is empty: one with something in it is not removed this way.
			_ = files.Remove(path.Join("/tmp", name))
		}
	}
}

// ofEngine tells the folder that the engine makes for itself in the app's: named by a UUID, the
// process and a time.
func ofEngine(name string, pid uint64) bool {
	parts := engineFolder.FindStringSubmatch(name)
	return parts != nil && parts[1] == strconv.FormatUint(pid, 10)
}

var engineFolder = regexp.MustCompile(`^[0-9A-F]{8}(?:-[0-9A-F]{4}){3}-[0-9A-F]{12}-([0-9]+)-[0-9A-F]{16}$`)
