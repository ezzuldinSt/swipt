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
	"github.com/swipt-automation/swipt/internal/lldb"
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
		"        options.SetPrefix('extern \"C\" const char *swiptReplayLoad(const char *, unsigned long, unsigned long, unsigned long); extern \"C\" const char *swiptReplayFetch(const unsigned long *, unsigned long, const char *); extern \"C\" const char *swiptReplayTime(unsigned long, unsigned long, unsigned long, unsigned long, unsigned long); extern \"C\" unsigned long swiptDeviceAt(void);')",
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
		"    result.AppendMessage('error: %s' % value.GetError() if value.GetError().Fail() else 'text ' + text)",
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
	adapter *lldb.Adapter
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

// ReplayAt answers what to look at right before or after a call: what it may change, or one
// object; and how many of the capture's calls are made by then.
func (c *GPUCapture) ReplayAt(index int, before bool, object string) (targets []gputrace.Target, calls int, err error) {
	if index < 0 || index >= len(c.Trace.Calls) {
		return nil, 0, E.New("the capture's calls are 0 to ", len(c.Trace.Calls)-1)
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
	if targets = c.Trace.Targets(c.Trace.Calls[index]); len(targets) == 0 {
		return nil, 0, E.New("call #", index, " changes nothing the capture tells of: choose a draw call, a dispatch or a copy, or name an object")
	}
	return targets, calls, nil
}

// ReplayTargets plays a capture up to the point where a number of its calls are made and answers
// what the targets hold then.
func (r *Run) ReplayTargets(ctx context.Context, capture *GPUCapture, targets []gputrace.Target, calls int) ([]gputrace.Replayed, error) {
	numbers := make([]string, 0, len(targets)*10)
	for _, target := range targets {
		request, err := capture.Trace.ReplayRequest(target, calls, replayPicture)
		if err != nil {
			return nil, err
		}
		for _, number := range request {
			numbers = append(numbers, strconv.FormatUint(number, 10))
		}
	}
	if len(targets) == 0 {
		return nil, E.New("there is nothing to look at")
	}
	var replayed []gputrace.Replayed
	err := r.replaying(ctx, capture, func(c *gpuCapture, files *afc.Client) error {
		file := path.Join(c.l.replay.temporary, "swipt-"+time.Now().Format("150405.000")+".replayed")
		remote, err := inContainer(file)
		if err != nil {
			return err
		}
		defer func() { _ = files.Remove(remote) }()
		if err = c.replay(ctx, "unsigned long swiptList_[] = {"+strings.Join(numbers, ",")+"}; (const char *)swiptReplayFetch(swiptList_, "+strconv.Itoa(len(targets))+", "+strconv.Quote(file)+")"); err != nil {
			return err
		}
		data, err := files.ReadFile(remote)
		if err != nil {
			return err
		}
		replayed, err = gputrace.ReadReplayed(data, targets)
		if err == nil && len(replayed) == 0 {
			err = E.New("the engine answers nothing of ", targets[0].Object.Title(), " there")
		}
		return err
	})
	return replayed, err
}

// ReplayTimes plays a capture several times and answers how long the GPU takes for each pass.
func (r *Run) ReplayTimes(ctx context.Context, capture *GPUCapture) ([]gputrace.PassTime, error) {
	kind, number, found := capture.Trace.AnyResource()
	if !found || len(capture.Trace.Calls) == 0 {
		return nil, E.New("the capture has nothing to replay it by: no texture or buffer that was there before")
	}
	passes, _, _, _ := capture.Trace.Counts()
	var times []gputrace.PassTime
	err := r.replaying(ctx, capture, func(c *gpuCapture, _ *afc.Client) error {
		text, err := c.replayed(ctx, "(const char *)swiptReplayTime("+strconv.FormatUint(kind, 10)+", "+strconv.FormatUint(number, 10)+", "+strconv.Itoa(len(capture.Trace.Calls)-1)+", "+strconv.Itoa(replayRounds)+", "+strconv.Itoa(2*passes+64)+")")
		if err != nil {
			return err
		}
		times, err = capture.Trace.ReadTimes(text)
		return err
	})
	return times, err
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
	remote, there := l.remotes[capture.Folder]
	if !there {
		if remote, err = l.lend(files, capture.Folder); err != nil {
			return E.Cause(err, "copy the capture to the device")
		}
	}
	c := &gpuCapture{l: l, adapter: l.current()}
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
	return strings.TrimSpace(strings.TrimPrefix(answer, "text")), err
}

// replay calls one that tells only what went wrong.
func (c *gpuCapture) replay(ctx context.Context, expression string) error {
	failure, err := c.replayed(ctx, expression)
	if err == nil && failure != "" {
		err = E.New(failure)
	}
	return err
}

// lend copies a capture into the app's folder.
func (l *LLDB) lend(files *afc.Client, folder string) (remote string, err error) {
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
		if entry.IsDir() {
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
	l.remotes = nil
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
