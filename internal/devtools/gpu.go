package devtools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/afc"
	"github.com/swipt-automation/swipt/internal/coredevice/housearrest"
	"github.com/swipt-automation/swipt/internal/gputrace"
	"github.com/swipt-automation/swipt/internal/lldb"
)

// What an app has the GPU do for a frame is captured as by Xcode's Metal debugger: Metal
// itself writes it, into the app's own folder, when the app was started with captureVariable
// set. LLDB has the app begin and end that, between one frame and the next.

// captureVariable has Metal give an app devices that can be captured.
const captureVariable = "MTL_CAPTURE_ENABLED"

const (
	// captureWait bounds how long a frame is waited for, and captureTransfer the rest.
	captureWait     = 15 * time.Second
	captureTransfer = 5 * time.Minute
	// writeWait is how long a call of Metal's may take: to end a capture is to write it, which
	// takes seconds for a game. Unless told, LLDB gives a call half a second. The other threads
	// run too once the first part of it is over, as Metal may need them.
	writeWait   = 2 * time.Minute
	aloneAtMost = time.Second
	// settleWait is how long a turn of a loop is waited for.
	settleWait = 2 * time.Second
	// settleMost is how long an app that is busy is waited for: its launch may take that long
	// under a debugger.
	settleMost = 30 * time.Second
	// captureFrames is how many frames are captured at the most: each may be megabytes.
	captureFrames = 60
	// nextFrame is what an app that draws with Metal calls once for each frame.
	nextFrame = "-[CAMetalLayer nextDrawable]"
)

// GPUOptions is what to capture: a number of frames, or all for a time, for work of the GPU
// that draws nothing.
type GPUOptions struct {
	Frames int
	Time   time.Duration
}

// GPUCapture is a capture on this computer: a folder that Xcode opens as a file.
type GPUCapture struct {
	Folder string
	Frames int
	Size   int64
	Files  int
	Trace  *gputrace.Trace
}

// textCommand gives LLDB a command that answers the text an expression points to.
var textCommand = []string{
	"script -l python -- exec(" + strconv.Quote(strings.Join([]string{
		"def swipt_text(debugger, command, result, internal_dict):",
		"    options = lldb.SBExpressionOptions()",
		"    options.SetTimeoutInMicroSeconds(" + strconv.FormatInt(writeWait.Microseconds(), 10) + ")",
		"    options.SetOneThreadTimeoutInMicroSeconds(" + strconv.FormatInt(aloneAtMost.Microseconds(), 10) + ")",
		"    options.SetTryAllThreads(True)",
		"    options.SetTrapExceptions(False)",
		"    options.SetIgnoreBreakpoints(True)",
		"    options.SetLanguage(lldb.eLanguageTypeObjC_plus_plus)",
		"    process = debugger.GetSelectedTarget().GetProcess()",
		"    value = process.GetSelectedThread().GetFrameAtIndex(0).EvaluateExpression(command, options)",
		"    error = lldb.SBError()",
		"    text = process.ReadCStringFromMemory(value.GetValueAsUnsigned(), 4096, error) if value.GetValueAsUnsigned() else ''",
		"    result.AppendMessage('error: %s' % value.GetError() if value.GetError().Fail() else 'text ' + text)",
	}, "\n")) + ")",
	"command script add --overwrite --function swipt_text swipt-text",
}

// CaptureGPU captures what the app has the GPU do. The app goes on afterwards if it ran.
func (r *Run) CaptureGPU(ctx context.Context, options GPUOptions) (*GPUCapture, error) {
	l, err := r.LLDB()
	if err != nil {
		return nil, E.New("a capture needs the app under LLDB, started for captures: end this run and start one so")
	}
	if r.manager.Captures == "" {
		return nil, E.New("the server has no folder for captures")
	}
	if !l.capturing.TryLock() {
		return nil, E.New("a capture of the app is being made already")
	}
	defer l.capturing.Unlock()
	if options.Time <= 0 {
		options.Frames = min(max(options.Frames, 1), captureFrames)
	}
	taken, remote, failure := l.captureGPU(ctx, options)
	if remote == "" {
		return nil, failure
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), captureTransfer)
	defer cancel()
	files, err := housearrest.Open(ctx, r.device, r.Bundle, false)
	if err != nil {
		if failure != nil {
			return nil, failure
		}
		return nil, E.Cause(err, "the capture is in the app's folder at ", remote, ", which the device does not open")
	}
	defer files.Close()
	// The capture stays on the device while the app runs, to be replayed there. What was
	// written of one that failed is of no use.
	kept := false
	defer func() {
		if !kept {
			_ = files.RemoveAll(remote)
		}
	}()
	if failure != nil {
		return nil, failure
	}
	stop := context.AfterFunc(ctx, func() { files.Close() })
	defer stop()
	capture := &GPUCapture{Frames: taken, Folder: filepath.Join(r.manager.Captures, fileNameOf(r.Bundle)+"-"+time.Now().Format("20060102-150405")+captureEnding)}
	if err = fetchFolder(files, remote, capture.Folder, capture); err != nil {
		os.RemoveAll(capture.Folder)
		return nil, E.Cause(err, "fetch the capture")
	}
	if capture.Trace, err = gputrace.Open(capture.Folder); err != nil {
		return nil, E.Cause(err, "the capture was saved as ", capture.Folder, " for Xcode, but is not understood here")
	}
	// The app's code lies elsewhere the next time, so what the calls' stacks mean is found out
	// now.
	if places, err := l.places(ctx, capture.Trace.Addresses()); err == nil {
		err = capture.Trace.SavePlaces(places)
		if err != nil {
			return nil, err
		}
	} else {
		r.manager.logger.Warn("name the stacks of a capture: ", err)
	}
	r.manager.opened.Lock()
	r.manager.trace = capture.Trace
	r.manager.opened.Unlock()
	l.forgetCaptures(files)
	l.remotes, kept = map[string]string{capture.Folder: remote}, true
	return capture, nil
}

// Capture opens a capture among the saved ones by its name, or the newest.
func (m *Manager) Capture(name string) (*GPUCapture, error) {
	names, err := m.CaptureNames()
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, E.New("nothing was captured yet")
	}
	if name == "" {
		name = names[0]
	}
	name = strings.TrimSuffix(name, captureEnding)
	if !slices.Contains(names, name) {
		return nil, E.New("there is no capture ", strconv.Quote(name), "; there are ", strings.Join(names[:min(len(names), 10)], ", "))
	}
	folder := filepath.Join(m.Captures, name+captureEnding)
	// One is asked about many times in a row.
	m.opened.Lock()
	defer m.opened.Unlock()
	if m.trace == nil || m.trace.Folder != folder {
		trace, err := gputrace.Open(folder)
		if err != nil {
			return nil, err
		}
		m.trace = trace
	}
	return &GPUCapture{Folder: folder, Trace: m.trace}, nil
}

const captureEnding = ".gputrace"

// CaptureNames answers the captures that are saved, the newest first.
func (m *Manager) CaptureNames() ([]string, error) {
	entries, err := os.ReadDir(m.Captures)
	if err != nil {
		if os.IsNotExist(err) || m.Captures == "" {
			return nil, nil
		}
		return nil, err
	}
	type saved struct {
		name string
		when time.Time
	}
	var all []saved
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasSuffix(entry.Name(), captureEnding) {
			continue
		}
		if info, err := entry.Info(); err == nil {
			all = append(all, saved{strings.TrimSuffix(entry.Name(), captureEnding), info.ModTime()})
		}
	}
	slices.SortFunc(all, func(a, b saved) int { return b.when.Compare(a.when) })
	names := make([]string, len(all))
	for index, capture := range all {
		names[index] = capture.name
	}
	return names, nil
}

// placesCommand gives LLDB a command that tells where addresses are: for each a line with the
// library, the function, the file and the line, parted by tabs. The addresses are where calls
// return to, so what is looked up is just before.
var placesCommand = []string{
	"script -l python -- exec(" + strconv.Quote(strings.Join([]string{
		"def swipt_places(debugger, command, result, internal_dict):",
		"    target = debugger.GetSelectedTarget()",
		"    for text in command.split():",
		"        address = target.ResolveLoadAddress(int(text, 16) - 1)",
		"        context = address.GetSymbolContext(lldb.eSymbolContextEverything)",
		"        entry = context.GetLineEntry()",
		"        named = context.GetFunction() if context.GetFunction().IsValid() else context.GetSymbol()",
		"        file = entry.GetFileSpec()",
		"        parts = [text, context.GetModule().GetFileSpec().GetFilename(), named.GetDisplayName() or named.GetName(), file.fullpath if file.IsValid() else '', str(entry.GetLine()) if entry.IsValid() else '0']",
		"        result.AppendMessage(chr(9).join(' '.join((part or '').split()) for part in parts))",
	}, "\n")) + ")",
	"command script add --overwrite --function swipt_places swipt-places",
}

// placesAtOnce is how many addresses are asked for in one command.
const placesAtOnce = 200

// places finds out where addresses of the process are.
func (l *LLDB) places(ctx context.Context, addresses []uint64) (map[uint64]gputrace.Place, error) {
	adapter := l.current()
	ask := func(command string) (string, error) {
		body, err := adapter.Request(ctx, "evaluate", evaluation(command))
		return evaluated(body), err
	}
	for _, command := range placesCommand {
		answer, err := ask(command)
		if err == nil && strings.Contains(answer, "Error: ") {
			err = E.New("LLDB answered ", answer)
		}
		if err != nil {
			return nil, err
		}
	}
	places := make(map[uint64]gputrace.Place, len(addresses))
	for part := range slices.Chunk(addresses, placesAtOnce) {
		words := make([]string, len(part))
		for index, address := range part {
			words[index] = strconv.FormatUint(address, 16)
		}
		answer, err := ask("swipt-places " + strings.Join(words, " "))
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(answer) {
			fields := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
			if len(fields) != 5 {
				continue
			}
			address, err := strconv.ParseUint(fields[0], 16, 64)
			if err != nil {
				continue
			}
			number, _ := strconv.Atoi(fields[4])
			places[address] = gputrace.Place{Module: fields[1], Function: fields[2], File: fields[3], Line: number}
		}
	}
	return places, nil
}

// fetchFolder copies a folder of the device. What it holds is named by the device, so a name
// that would lead elsewhere is left out.
func fetchFolder(files *afc.Client, remote, local string, capture *GPUCapture) error {
	names, err := files.ReadDirectory(remote)
	if err != nil {
		return err
	}
	links := make(map[string]string)
	if err = os.MkdirAll(local, 0o755); err != nil {
		return err
	}
	for _, name := range names {
		if name == "." || name == ".." {
			continue
		}
		if !filepath.IsLocal(name) || strings.ContainsAny(name, `/\:`) {
			return E.New("the device names a file ", strconv.Quote(name))
		}
		from, to := path.Join(remote, name), filepath.Join(local, name)
		info, err := files.Stat(from)
		if err != nil {
			return err
		}
		if info.Link {
			// Contents that did not change are there once, and linked to under other names.
			target := path.Base(info.LinkTarget)
			if !filepath.IsLocal(target) || strings.ContainsAny(target, `/\:`) {
				return E.New("the device links a file to ", strconv.Quote(target))
			}
			links[to] = filepath.Join(local, target)
			continue
		}
		if info.Directory {
			if err = fetchFolder(files, from, to, capture); err != nil {
				return err
			}
			continue
		}
		source, err := files.Open(from)
		if err != nil {
			return err
		}
		count, err := writeFile(to, source)
		source.Close()
		if err != nil {
			return err
		}
		capture.Size += count
		capture.Files++
	}
	for link, target := range links {
		// A link of this computer would need a privilege.
		source, err := os.Open(target)
		if err != nil {
			return err
		}
		count, err := writeFile(link, source)
		source.Close()
		if err != nil {
			return err
		}
		capture.Size += count
		capture.Files++
	}
	return nil
}

func writeFile(file string, source io.Reader) (int64, error) {
	target, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	count, err := io.Copy(target, source)
	if closing := target.Close(); err == nil {
		err = closing
	}
	return count, err
}

// captureGPU has the app make the capture, and answers how many frames are in it and where it
// is in the app's folder.
func (l *LLDB) captureGPU(ctx context.Context, options GPUOptions) (frames int, remote string, err error) {
	c := &gpuCapture{l: l, adapter: l.current()}
	running, release, err := c.borrow(ctx)
	if err != nil {
		return 0, "", err
	}
	defer release()
	defer func() {
		// Whoever gave up waiting leaves no app behind that captures on and on.
		if !c.begun {
			return
		}
		if now, _ := c.adapter.State(); now.Stop == nil && !now.Ended {
			_, _, _ = c.interrupt(ctx, now)
		}
		if !c.elsewhere {
			_ = c.settle(ctx)
		}
		if err := c.end(ctx); err != nil {
			c.l.manager.logger.Warn("end a capture that was given up: ", err)
		}
	}()
	if options.Time > 0 {
		if running {
			if err = c.settle(ctx); err != nil {
				return 0, "", err
			}
		}
		if err = c.begin(ctx, `(id)MTLCreateSystemDefaultDevice()`); err != nil {
			return 0, c.remote, err
		}
		if err = c.pass(ctx, options.Time); err != nil {
			return 0, c.remote, err
		}
		return 0, c.remote, c.end(ctx)
	}
	if err = c.until(ctx, nextFrame, captureWait); err != nil {
		return 0, "", err
	}
	// The layer that asks for its next picture draws with the device to capture.
	if err = c.begin(ctx, `(id)[(id)$x0 device]`); err != nil {
		return 0, c.remote, err
	}
	for frames < options.Frames {
		if err = c.until(ctx, nextFrame, captureWait); err != nil {
			break
		}
		frames++
	}
	if failure := c.end(ctx); err == nil {
		err = failure
	}
	if errors.Is(err, errNoFrame) && frames > 0 {
		// It drew fewer than asked for, which is a capture all the same.
		err = nil
	}
	return frames, c.remote, err
}

// loopTurn is what the loop of a thread calls its observers through, some times in each turn. It
// holds no lock then, as the observers may do anything with the loop: a little before it does, and
// what wakes the loop, as much of UIKit does, would end the call there. Only the main thread's is
// waited for: another thread that came to it at the same time would end what is asked of the app
// next, which needs all threads.
const loopTurn = "__CFRUNLOOP_IS_CALLING_OUT_TO_AN_OBSERVER_CALLBACK_FUNCTION__"

// gpuCapture is a capture that is being made.
type gpuCapture struct {
	l       *LLDB
	adapter debugAdapter
	// breakpoints are the ones set for it, by the function they are on.
	breakpoints map[string]string
	// elsewhere tells that the app stopped for another reason meanwhile.
	elsewhere bool
	// ran tells that the app ran as it was borrowed.
	ran bool
	// begun tells that Metal captures.
	begun  bool
	remote string
	// files is the app's folder, for a replay.
	files *afc.Client
}

// debugAdapter is what of an *lldb.Adapter is needed to have the app do things.
type debugAdapter interface {
	State() (lldb.State, <-chan struct{})
	WaitStop(ctx context.Context, before int) lldb.State
	Request(ctx context.Context, command string, arguments any) (json.RawMessage, error)
}

// borrow readies the app to be asked things, and tells whether it ran; release leaves it as it
// was.
func (c *gpuCapture) borrow(ctx context.Context) (running bool, release func(), err error) {
	state, _ := c.adapter.State()
	if state.Ended {
		return false, nil, E.New("the app has ended")
	}
	// LLDB tells that the app goes on a moment later than it does, so it is asked.
	status, err := c.ask(ctx, "process status")
	if err != nil {
		return false, nil, err
	}
	running = state.Running || strings.Contains(status, "is running")
	return running, func() {
		now, _ := c.adapter.State()
		if running && now.Stop == nil && !now.Ended {
			// It may have stopped at a breakpoint of these just now, which is told a moment later.
			if status, err := c.ask(ctx, "process status"); err == nil && strings.Contains(status, " stopped") {
				waiting, cancel := context.WithTimeout(context.WithoutCancel(ctx), captureWait)
				now = c.adapter.WaitStop(waiting, now.Stops)
				cancel()
				c.elsewhere = now.Stop != nil && !c.own(now.Stop)
			}
		}
		for _, number := range c.breakpoints {
			_, _ = c.adapter.Request(context.WithoutCancel(ctx), "evaluate", evaluation("breakpoint delete "+number))
		}
		// A stop of the app's own is left to whoever set it.
		if running && now.Stop != nil && !c.elsewhere {
			_, _ = c.adapter.Request(context.WithoutCancel(ctx), "evaluate", evaluation("continue"))
		}
	}, nil
}

// ask gives LLDB a command. It waits for the answer even when the caller has given up: what the
// command does to the app happens all the same, and has to be known.
func (c *gpuCapture) ask(ctx context.Context, command string) (string, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lldbWait)
	defer cancel()
	body, err := c.adapter.Request(ctx, "evaluate", evaluation(command))
	text := strings.TrimSpace(evaluated(body))
	if err == nil && strings.HasPrefix(text, "error:") {
		err = E.New(strings.TrimSpace(strings.TrimPrefix(text, "error:")))
	}
	return text, err
}

// text answers the text an expression points to.
func (c *gpuCapture) text(ctx context.Context, expression string) (string, error) {
	answer, err := c.ask(ctx, "swipt-text "+expression)
	return strings.TrimSpace(strings.TrimPrefix(answer, "text")), err
}

// until lets the app go on until it calls a function. It is stopped in any case then.
func (c *gpuCapture) until(ctx context.Context, function string, wait time.Duration) error {
	number, set := c.breakpoints[function]
	now, _ := c.adapter.State()
	if !set {
		command := "breakpoint set -n '" + function + "'"
		if function == loopTurn {
			command += " -x 1"
		}
		answer, err := c.ask(ctx, command)
		if err != nil {
			return err
		}
		number, _, _ = strings.Cut(strings.TrimPrefix(answer, "Breakpoint "), ":")
		if _, err = strconv.Atoi(number); err != nil {
			return E.New("LLDB set no breakpoint: ", answer)
		}
		if c.breakpoints == nil {
			c.breakpoints = make(map[string]string)
		}
		c.breakpoints[function] = number
	}
	if !now.Running {
		// That it runs already may be told a moment later than it does.
		if _, err := c.ask(ctx, "continue"); err != nil && !runsAlready(err) {
			return err
		}
	}
	waiting, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	after, err := c.stopped(ctx, waiting, now.Stops)
	if err != nil {
		return err
	}
	if after.Stop == nil && !after.Ended {
		var interrupted bool
		if after, interrupted, err = c.interrupt(ctx, after); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !after.Ended && (interrupted || halfStep(after.Stop)) {
			return errNoFrame
		}
	}
	switch {
	case after.Ended:
		return E.New("the app ended during the capture")
	case !strings.Contains(stopText(after.Stop), "breakpoint "+number+"."):
		c.elsewhere = true
		return E.New("the app stopped before the capture was made: ", stopText(after.Stop))
	}
	return nil
}

// stopped waits for the app to stop. To set a breakpoint LLDB holds the app for a moment, and
// tells of a stop when another thread was just being stepped over a breakpoint: that one is
// passed over, and the app goes on if it does not already.
func (c *gpuCapture) stopped(ctx, waiting context.Context, stops int) (lldb.State, error) {
	for {
		after := c.adapter.WaitStop(waiting, stops)
		if after.Ended || after.Stop == nil || !halfStep(after.Stop) {
			return after, nil
		}
		stops = after.Stops
		if _, err := c.ask(ctx, "continue"); err != nil && !runsAlready(err) {
			return after, err
		}
	}
}

// runsAlready tells whether LLDB refused to let the app go on because it does: that it stopped
// for a moment, or goes on again, is told a little later than it happens.
func runsAlready(err error) bool {
	return strings.Contains(err.Error(), "Process is running") || strings.Contains(err.Error(), "process already running")
}

// halfStep tells a stop in the middle of what LLDB does by itself. One that somebody asked for is
// told as the step it was, such as "step over".
func halfStep(stop *lldb.Stop) bool { return stop.Reason == "step" && stop.Description == "trace" }

// own tells a stop that this caused: at a breakpoint of its, or in the middle of a step of LLDB's.
func (c *gpuCapture) own(stop *lldb.Stop) bool {
	for _, number := range c.breakpoints {
		if strings.Contains(stopText(stop), "breakpoint "+number+".") {
			return true
		}
	}
	return halfStep(stop)
}

// interrupt stops the app. It answers false when the app had stopped by itself in that moment, as at
// the breakpoint that was waited for: LLDB refuses to interrupt then, and tells of the stop a moment
// later. Taken for a failure, that left the app stopped for good.
func (c *gpuCapture) interrupt(ctx context.Context, state lldb.State) (after lldb.State, interrupted bool, err error) {
	interrupted = true
	if _, err = c.ask(ctx, "process interrupt"); err != nil {
		if !stoppedAlready(err) {
			return state, false, err
		}
		interrupted = false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), captureWait)
	defer cancel()
	if after = c.adapter.WaitStop(ctx, state.Stops); after.Stop == nil && !after.Ended {
		return after, interrupted, E.New("the app does not stop")
	}
	return after, interrupted, nil
}

// stoppedAlready tells whether LLDB refused to interrupt the app because it does not run.
func stoppedAlready(err error) bool { return strings.Contains(err.Error(), "Process is not running") }

// pass lets the app go on for a time.
func (c *gpuCapture) pass(ctx context.Context, length time.Duration) error {
	for function, number := range c.breakpoints {
		if _, err := c.ask(ctx, "breakpoint delete "+number); err != nil {
			return err
		}
		delete(c.breakpoints, function)
	}
	now, _ := c.adapter.State()
	if _, err := c.ask(ctx, "continue"); err != nil {
		return err
	}
	waiting, cancel := context.WithTimeout(ctx, length)
	defer cancel()
	after, err := c.stopped(ctx, waiting, now.Stops)
	if err != nil {
		return err
	}
	if after.Stop == nil && !after.Ended {
		var interrupted bool
		if after, interrupted, err = c.interrupt(ctx, after); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !after.Ended && (interrupted || halfStep(after.Stop)) {
			return c.settle(ctx)
		}
	}
	if after.Ended {
		return E.New("the app ended during the capture")
	}
	c.elsewhere = true
	return nil
}

// settle lets a running app come to a turn of its main thread's loop, or finds that thread waiting
// for something to do. Nothing is asked of the app before: it may be loading a library, or hold
// what the call it is to make needs.
func (c *gpuCapture) settle(ctx context.Context) error {
	for began := time.Now(); ; {
		err := c.until(context.WithoutCancel(ctx), loopTurn, settleWait)
		if !errors.Is(err, errNoFrame) {
			return err
		}
		stack, err := c.ask(ctx, "thread backtrace --count 8 1")
		if err != nil {
			return err
		}
		if waitsForWork(stack) {
			return nil
		}
		if time.Since(began) > settleMost {
			return E.New("the app's main thread is busy: try again when the app waits for input")
		}
		if err = ctx.Err(); err != nil {
			return err
		}
	}
}

// waitsForWork tells whether a thread sleeps in its loop, where it holds nothing.
func waitsForWork(stack string) bool { return strings.Contains(stack, "`__CFRunLoopServiceMachPort") }

// begin has Metal capture the work of a device from here on.
func (c *gpuCapture) begin(ctx context.Context, device string) error {
	for _, command := range textCommand {
		if _, err := c.ask(ctx, command); err != nil {
			return err
		}
	}
	// The library that captures comes with the first device.
	class, err := c.text(ctx, `(const char *)object_getClassName(`+device+`)`)
	if err != nil {
		return E.Cause(err, "ask Metal for its device")
	}
	if !strings.Contains(class, "Capture") {
		return E.New("the app was not started for captures: end the run and start one with them")
	}
	folder, err := c.text(ctx, `(const char *)[(id)NSTemporaryDirectory() UTF8String]`)
	if err != nil {
		return err
	}
	file := path.Join(folder, "swipt-"+time.Now().Format("150405.000")+".gputrace")
	if c.remote, err = inContainer(file); err != nil {
		return err
	}
	failure, err := c.text(ctx, `id swiptCapture = (id)[(id)objc_getClass("MTLCaptureDescriptor") new]; (void)[swiptCapture setCaptureObject:`+device+`]; (void)[swiptCapture setDestination:(long)2]; (void)[swiptCapture setOutputURL:(id)[(id)objc_getClass("NSURL") fileURLWithPath:@"`+file+`"]]; id swiptFailure = nil; (bool)[(id)[(id)objc_getClass("MTLCaptureManager") sharedCaptureManager] startCaptureWithDescriptor:swiptCapture error:&swiptFailure] ? "" : (const char *)[(id)[swiptFailure description] UTF8String]`)
	if err == nil && failure != "" {
		err = E.New("Metal does not capture: ", failure)
	}
	c.begun = err == nil
	return err
}

// end has Metal write the capture. When it could not be asked to, the capture is still begun.
func (c *gpuCapture) end(ctx context.Context) error {
	_, err := c.text(ctx, `(void)[(id)[(id)objc_getClass("MTLCaptureManager") sharedCaptureManager] stopCapture]; (const char *)0`)
	c.begun = err != nil
	return err
}

var errNoFrame = E.New("the app drew nothing with Metal for ", captureWait.String(), ": bring up what draws, or capture for a time instead of frames")

func stopText(stop *lldb.Stop) string { return stop.Reason + " " + stop.Description }

// inContainer answers where a file of an app is within the app's own folder.
func inContainer(file string) (string, error) {
	const folders = "/Containers/Data/Application/"
	_, after, found := strings.Cut(file, folders)
	_, within, whole := strings.Cut(after, "/")
	if !found || !whole {
		return "", E.New("the app's folder for temporary files is elsewhere: ", file)
	}
	return "/" + within, nil
}

// fileNameOf keeps of a bundle identifier what it consists of: letters, digits, dots, dashes.
func fileNameOf(bundle string) string {
	return strings.Map(func(letter rune) rune {
		if letter == '.' || letter == '-' || letter >= '0' && letter <= '9' || letter >= 'A' && letter <= 'Z' || letter >= 'a' && letter <= 'z' {
			return letter
		}
		return '_'
	}, bundle)
}
