package devtools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/debugger"
	"github.com/swipt-automation/swipt/internal/lldb"
	"github.com/swipt-automation/swipt/internal/views"
)

// viewsWait is how long taking an app's views may take in all.
const viewsWait = 90 * time.Second

// TakeViews has the app describe its interface as it is now: every window, view and layer,
// with their properties and pictures, as Xcode's view debugger has it. A process without a
// debugger on it is given one for the moment.
func (r *Run) TakeViews(ctx context.Context) (*views.Hierarchy, error) {
	ctx, cancel := context.WithTimeout(ctx, viewsWait)
	defer cancel()
	data, err := r.RawViews(ctx, debugger.NewHierarchyRequest(views.CostlyProperties))
	if err != nil {
		return nil, err
	}
	taken, err := views.Parse(data)
	if err != nil {
		return nil, err
	}
	r.access.Lock()
	r.views = taken
	r.access.Unlock()
	return taken, nil
}

// Views answers the interface as it was taken last, for a closer look at an object of it.
func (r *Run) Views() (*views.Hierarchy, bool) {
	r.access.Lock()
	defer r.access.Unlock()
	return r.views, r.views != nil
}

// RawViews answers what the app says of its interface, as it says it.
func (r *Run) RawViews(ctx context.Context, request debugger.HierarchyRequest) (data []byte, err error) {
	if l, err := r.LLDB(); err == nil {
		return l.viewHierarchy(ctx, request)
	}
	r.access.Lock()
	attached, ended := r.debug != nil, r.ended
	r.access.Unlock()
	switch {
	case ended:
		return nil, E.New("the process of run ", r.ID, " has ended")
	case !attached:
		if err = r.startDebugger(ctx, false, nil); err != nil {
			return nil, E.Cause(err, "attach to the app for its views")
		}
		r.access.Lock()
		debug := r.debug
		r.access.Unlock()
		debug.started()
		// It lets the process go on.
		defer func() { _ = r.Detach(context.WithoutCancel(ctx)) }()
	}
	err = r.whileStopped(ctx, func(session *debugger.Session, _ uint64) error {
		// An interface belongs to the main thread, whichever one stopped.
		threads, err := session.Client().Threads(ctx)
		if err != nil {
			return err
		}
		ids := make([]uint64, len(threads))
		for index, thread := range threads {
			ids[index] = thread.ID
		}
		if len(ids) == 0 {
			return E.New("the process has no threads")
		}
		data, err = session.ViewHierarchy(ctx, mainThread(ids), request)
		return err
	})
	return data, err
}

// numberCommand gives LLDB a command that answers an expression's value as a number. The app
// throws exceptions it catches itself while it describes its views: LLDB's expression command
// ends a call at one, and only its scripting can have it not to.
//
// The value goes into the command's result rather than being printed: what a script prints
// goes to another script's output when one is at work in LLDB at that moment, and is lost.
var numberCommand = []string{
	"script -l python -- exec(" + strconv.Quote(strings.Join([]string{
		"def swipt_number(debugger, command, result, internal_dict):",
		"    options = lldb.SBExpressionOptions()",
		"    options.SetTrapExceptions(False)",
		"    options.SetIgnoreBreakpoints(True)",
		"    options.SetTimeoutInMicroSeconds(" + strconv.FormatInt(debugger.HierarchyWait.Microseconds(), 10) + ")",
		"    options.SetLanguage(lldb.eLanguageTypeObjC_plus_plus)",
		"    frame = debugger.GetSelectedTarget().GetProcess().GetSelectedThread().GetFrameAtIndex(0)",
		"    value = frame.EvaluateExpression(command, options)",
		"    result.AppendMessage('answer %d %s' % (value.GetValueAsUnsigned(), value.GetError()))",
	}, "\n")) + ")",
	"command script add --overwrite --function swipt_number swipt-number",
}

// viewHierarchy is debugger.Session.ViewHierarchy through LLDB, which holds the process.
func (l *LLDB) viewHierarchy(ctx context.Context, request debugger.HierarchyRequest) (data []byte, err error) {
	encoded, err := request.Base64()
	if err != nil {
		return nil, err
	}
	adapter := l.current()
	if !l.capturing.TryLock() {
		return nil, E.New("a capture is being made or replayed")
	}
	defer l.capturing.Unlock()
	// The interface is asked between two turns of the main thread's loop, where it holds nothing
	// that the answer needs.
	c := &gpuCapture{l: l, adapter: adapter}
	running, release, err := c.borrow(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if running {
		if err = c.settle(ctx); err != nil {
			return nil, err
		}
	}
	state, _ := adapter.State()
	run := func(command string) (string, error) {
		body, err := adapter.Request(ctx, "evaluate", evaluation(command))
		text := strings.TrimSpace(evaluated(body))
		if err == nil && strings.HasPrefix(text, "error:") {
			err = E.New(text)
		}
		return text, err
	}
	if _, err = run("thread select 1"); err != nil {
		return nil, err
	}
	if state.Stop != nil {
		defer func() {
			// The thread that stopped is the one looked at.
			_, _ = run("thread select -t " + strconv.FormatInt(state.Stop.Thread, 10))
		}()
	}
	for _, command := range numberCommand {
		if _, err = run(command); err != nil {
			return nil, err
		}
	}
	number := func(expression string) (uint64, error) {
		text, err := run("swipt-number " + expression)
		if err != nil {
			return 0, err
		}
		_, value, found := strings.Cut(text, "answer ")
		value, failure, _ := strings.Cut(value, " ")
		result, err := strconv.ParseUint(value, 10, 64)
		if !found || err != nil || !strings.HasPrefix(failure, "success") {
			return 0, E.New("LLDB answered ", text)
		}
		return result, nil
	}
	const hub = `[(id)objc_getClass("` + debugger.ViewDebuggerHub + `") performSelector:@selector(sharedHub)]`
	length, err := number(`(void)((void *(*)(const char *, int))dlopen)("` + debugger.ViewDebuggerLibrary + `", 2); (void)[` + hub + ` performSelector:@selector(performRequestInPlaceWithRequestInBase64:) withObject:@"` + encoded + `"]; (unsigned long)[` + hub + ` performSelector:@selector(currentResponseLength)]`)
	if err != nil {
		return nil, E.Cause(err, "ask the app for its views")
	}
	address, err := number(`(unsigned long)[` + hub + ` performSelector:@selector(currentResponseBytes)]`)
	if err != nil {
		return nil, err
	}
	if length == 0 || length > debugger.HierarchyMost || address == 0 {
		return nil, E.New("the app answered ", length, " bytes about its views")
	}
	if data, err = readMemory(ctx, adapter, address, int(length)); err != nil {
		return nil, err
	}
	// The app keeps the pictures until it is told otherwise.
	_, _ = number(`(unsigned long)[` + hub + ` performSelector:@selector(clearAllRequestsAndData)]`)
	return data, nil
}

// memoryPart is how much memory is read through the adapter at once.
const memoryPart = 1 << 20

// readMemory reads the process's memory through the adapter.
func readMemory(ctx context.Context, adapter *lldb.Adapter, address uint64, length int) ([]byte, error) {
	data := make([]byte, 0, length)
	for len(data) < length {
		body, err := adapter.Request(ctx, "readMemory", map[string]any{"memoryReference": "0x" + strconv.FormatUint(address+uint64(len(data)), 16), "count": min(memoryPart, length-len(data))})
		if err != nil {
			return nil, err
		}
		var answer struct {
			Data string `json:"data"`
		}
		if err = json.Unmarshal(body, &answer); err != nil {
			return nil, err
		}
		part, err := base64.StdEncoding.DecodeString(answer.Data)
		if err != nil {
			return nil, err
		}
		if len(part) == 0 {
			return nil, E.New("only ", len(data), " of ", length, " bytes could be read")
		}
		data = append(data, part...)
	}
	return data, nil
}
