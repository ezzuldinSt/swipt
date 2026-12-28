package devtools

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/lldb"
)

// An editor debugs an app of the device through the Debug Adapter Protocol: it connects to
// the server as to a debug adapter and names the app where it would name a program of this
// computer. Everything but the start is LLDB's own adapter's: the server passes the editor's
// requests on, and adds what the app prints and logs.

// editor is one editor's connection.
type editor struct {
	manager *Manager
	ctx     context.Context
	conn    net.Conn
	out     chan *lldb.Message

	access sync.Mutex
	l      *LLDB
	// began tells that this editor started the session, which ends with its connection.
	began bool
	// progress tells that the editor shows the progress of a request, by its number.
	progress bool
	// disassembly holds the files of frames without source, for an editor that needs them.
	disassembly *disassembly
	assignments assignments
	stop        []func()
}

// editorOptions are the fields of a launch or attach configuration the server takes; the
// rest of them are LLDB's adapter's.
type editorOptions struct {
	// Bundle is the app's identifier, by either name.
	Bundle   string `json:"bundleId"`
	BundleID string `json:"bundleIdentifier"`
	PID      uint64 `json:"pid"`
	// Program is the app's build on this computer: a binary, .app, .ipa, dSYM or build folder.
	Program     string            `json:"program"`
	Arguments   []string          `json:"args"`
	Environment map[string]string `json:"env"`
	// Sources are folders with the app's sources, and Directory the editor's own folder.
	Sources   []string `json:"sources"`
	Directory string   `json:"cwd"`
	LogLevel  string   `json:"logLevel"`
	SystemLog bool     `json:"systemLog"`
	// Diagnostics, when false, leaves out the main thread checker and the queues' record.
	Diagnostics *bool `json:"diagnostics"`
	// GPU is for captures of the GPU's work: StartOptions.GPU.
	GPU bool `json:"gpuCapture"`
	// Session joins the LLDB on a run that is there already, by the run's identifier.
	Session string `json:"session"`
}

// ownFields are the fields of a configuration that are not passed on to LLDB's adapter,
// which gives some of them another meaning.
var ownFields = []string{"bundleId", "bundleIdentifier", "pid", "program", "args", "env", "sources", "cwd", "logLevel", "systemLog", "diagnostics", "gpuCapture", "session", "type", "name", "request", "debugServer", "preLaunchTask", "postDebugTask", "presentation", "internalConsoleOptions"}

// editorQueue is how many messages wait for an editor before it is taken for gone.
const editorQueue = 4096

// ServeEditor debugs for an editor until it disconnects.
func (m *Manager) ServeEditor(conn net.Conn) error {
	ctx, cancel := context.WithCancel(m.ctx)
	e := &editor{manager: m, ctx: ctx, conn: conn, out: make(chan *lldb.Message, editorQueue)}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	defer e.end()
	defer cancel()
	go e.write()
	reader := bufio.NewReaderSize(conn, 64<<10)
	for {
		message, err := lldb.ReadMessage(reader)
		if err != nil {
			return err
		}
		if message.Command == "" {
			continue
		}
		e.handle(message)
	}
}

// write sends the messages for the editor one after another, numbered.
func (e *editor) write() {
	sequence := 0
	for {
		select {
		case message := <-e.out:
			sequence++
			numbered := *message
			numbered.Seq = sequence
			if lldb.WriteMessage(e.conn, &numbered) != nil {
				e.conn.Close()
				return
			}
		case <-e.ctx.Done():
			return
		}
	}
}

func (e *editor) send(message *lldb.Message) {
	select {
	case e.out <- message:
	default:
		// An editor that takes nothing any more must not hold up LLDB, which others may use.
		e.conn.Close()
	}
}

func (e *editor) tell(category, text string) {
	e.send(lldb.Event("output", map[string]any{"category": category, "output": strings.TrimRight(text, "\n") + "\n"}))
}

func (e *editor) session() *LLDB {
	e.access.Lock()
	defer e.access.Unlock()
	return e.l
}

func (e *editor) handle(message *lldb.Message) {
	l := e.session()
	switch message.Command {
	case "initialize":
		if l != nil {
			e.send(lldb.Respond(message, nil, E.New("the session is initialized already")))
			return
		}
		var client struct {
			Progress bool   `json:"supportsProgressReporting"`
			ID       string `json:"clientID"`
		}
		_ = json.Unmarshal(message.Arguments, &client)
		l, err := e.manager.openLLDB(e.ctx, message.Arguments)
		if err != nil {
			e.send(lldb.Respond(message, nil, err))
			return
		}
		e.access.Lock()
		e.l, e.began, e.progress = l, true, client.Progress
		if wantsFiles(client.ID) {
			e.disassembly = newDisassembly()
		}
		e.access.Unlock()
		e.send(lldb.Respond(message, editorCapabilities(l.capabilities), nil))
	case "launch", "attach":
		if l == nil {
			e.send(lldb.Respond(message, nil, E.New("initialize comes first")))
			return
		}
		// It takes a while, and the editor may give it up meanwhile.
		go e.begin(l, message)
	case "disconnect", "terminate":
		if l == nil {
			e.send(lldb.Respond(message, nil, nil))
			return
		}
		e.access.Lock()
		began := e.began
		e.access.Unlock()
		if began {
			var arguments struct {
				Kill *bool `json:"terminateDebuggee"`
			}
			_ = json.Unmarshal(message.Arguments, &arguments)
			switch {
			case message.Command == "terminate":
				l.end(true)
			case arguments.Kill != nil:
				l.end(*arguments.Kill)
			default:
				l.Close()
			}
		}
		e.send(lldb.Respond(message, nil, nil))
	case "configurationDone":
		if l != nil && l.isConfigured() {
			// The one who began the session is through with it: this editor joined.
			e.send(lldb.Respond(message, nil, nil))
			if state := l.State(); state.Stop != nil {
				e.send(stoppedEvent(state.Stop))
			}
			return
		}
		if l != nil {
			l.setConfigured()
		}
		e.forward(l, message)
	default:
		e.forward(l, message)
	}
}

// forward passes a request on to LLDB's adapter, and its answer back.
func (e *editor) forward(l *LLDB, message *lldb.Message) {
	if l == nil {
		e.send(lldb.Respond(message, nil, E.New("no session")))
		return
	}
	answer := func(answer *lldb.Message) { e.answer(message, answer) }
	forward, arguments := l.Forward, message.Arguments
	if files := e.files(); files != nil {
		by := l.current()
		answer = func(answer *lldb.Message) {
			if message.Command != "stackTrace" {
				e.answer(message, files.show(e.ctx, by, answer, false))
				return
			}
			// The adapter answers for the disassembly only once this has returned.
			go func() { e.answer(message, files.show(e.ctx, by, answer, true)) }()
		}
		var ours bool
		if arguments, ours = files.asked(by, arguments); ours {
			forward = by.Forward
		}
	}
	if message.Command == "setVariable" {
		told := answer
		answer = func(answer *lldb.Message) {
			if answer.Failure() == nil {
				told(answer)
				return
			}
			// The adapter answers what the assignment asks only once this has returned.
			go e.assign(l, message, answer)
		}
	}
	err := forward(message.Command, arguments, answer)
	if err != nil {
		e.send(lldb.Respond(message, nil, err))
	}
}

// files is where the disassembly is written for this editor, or nil when it asks for it.
func (e *editor) files() *disassembly {
	e.access.Lock()
	defer e.access.Unlock()
	return e.disassembly
}

// event sends LLDB's event.
func (e *editor) event(message *lldb.Message) {
	if message.Event == "stopped" || message.Event == "continued" {
		e.assignments.forget()
	}
	if files, l := e.files(), e.session(); files != nil && l != nil {
		message = files.show(e.ctx, l.current(), message, false)
	}
	e.send(withReason(message))
}

// withReason has a stop told as the protocol has it: at a watchpoint as one at data, which the
// adapter calls a breakpoint, and after a pause as that, for which it gives no reason or a
// signal.
func withReason(message *lldb.Message) *lldb.Message {
	if message.Event != "stopped" {
		return message
	}
	body := make(map[string]any)
	if json.Unmarshal(message.Body, &body) != nil {
		return message
	}
	reason, _ := body["reason"].(string)
	description, _ := body["description"].(string)
	switch {
	case reason == "", reason == "exception" && description == "signal SIGSTOP":
		// It is this signal that stops an app for a pause: an editor would show an exception.
		body["reason"], body["description"] = "pause", "Paused"
	case reason == "breakpoint" && strings.HasPrefix(description, "watchpoint "):
		body["reason"] = "data breakpoint"
	default:
		return message
	}
	data, err := json.Marshal(body)
	if err != nil {
		return message
	}
	told := *message
	told.Body = data
	return &told
}

// answer sends the adapter's answer as the one to the editor's own request.
func (e *editor) answer(request, answer *lldb.Message) {
	switch request.Command {
	case "scopes":
		e.assignments.scopes(request.Arguments, answer.Body)
	case "variables":
		e.assignments.variables(request.Arguments, answer.Body)
	}
	own := *worded(request.Command, answer)
	own.RequestSeq, own.Command = request.Seq, request.Command
	e.send(&own)
}

// editorCapabilities are the adapter's, less what it cannot do for a process it did not start.
func editorCapabilities(capabilities json.RawMessage) any {
	all := make(map[string]any)
	if json.Unmarshal(capabilities, &all) != nil {
		return capabilities
	}
	// An editor restarts by ending the session and starting it again then.
	delete(all, "supportsRestartRequest")
	return all
}

// begin starts or joins what a launch or attach configuration names.
func (e *editor) begin(l *LLDB, message *lldb.Message) {
	fail := func(err error) { e.send(lldb.Respond(message, nil, err)) }
	var options editorOptions
	if err := json.Unmarshal(message.Arguments, &options); err != nil {
		fail(E.Cause(err, "read the configuration"))
		return
	}
	if options.Session != "" {
		if err := e.join(l, options.Session); err != nil {
			fail(err)
			return
		}
		e.send(lldb.Respond(message, nil, nil))
		e.send(lldb.Event("initialized", nil))
		return
	}
	own := make(map[string]any)
	_ = json.Unmarshal(message.Arguments, &own)
	for _, name := range ownFields {
		delete(own, name)
	}
	if options.Bundle == "" {
		options.Bundle = options.BundleID
	}
	program := options.Program
	if program != "" && !filepath.IsAbs(program) && options.Directory != "" {
		program = filepath.Join(options.Directory, program)
	}
	launch := message.Command == "launch"
	if options.Bundle == "" && options.PID == 0 {
		fail(E.New(`the configuration names no app: set "bundleId" to its bundle identifier`))
		return
	}
	ctx, cancel := context.WithTimeout(e.ctx, lldbWait)
	defer cancel()
	stop := l.Listen(e.event)
	e.onEnd(stop)
	progress := e.startProgress(message)
	run, arguments, err := l.prepare(ctx, LLDBOptions{
		Bundle: options.Bundle, PID: options.PID, Launch: launch, Arguments: options.Arguments, Environment: options.Environment,
		LogLevel: options.LogLevel, SystemLog: options.SystemLog, Sources: append(options.Sources, options.Directory), Program: program, Progress: progress,
		WithoutDiagnostics: options.Diagnostics != nil && !*options.Diagnostics, GPU: options.GPU,
	}, own)
	if run != nil {
		go e.follow(run)
	}
	if err == nil {
		var data []byte
		if data, err = json.Marshal(arguments); err == nil {
			// The adapter may answer only once the editor has set its breakpoints.
			err = l.Forward("attach", data, func(answer *lldb.Message) { e.answer(message, answer) })
		}
	}
	if err != nil {
		fail(err)
	}
	progress("")
}

// startProgress tells the editor what the start is at: as progress it shows where it can,
// and else in its console. An empty text ends it.
func (e *editor) startProgress(message *lldb.Message) func(text string) {
	e.access.Lock()
	shown := e.progress
	e.access.Unlock()
	if !shown {
		return func(text string) {
			if text != "" {
				e.tell("console", text)
			}
		}
	}
	const id = "swipt-start"
	started := false
	return func(text string) {
		switch {
		case !started && text != "":
			started = true
			e.send(lldb.Event("progressStart", map[string]any{"progressId": id, "title": "iPhone", "message": text, "requestId": message.Seq}))
		case text != "":
			e.send(lldb.Event("progressUpdate", map[string]any{"progressId": id, "message": text}))
		case started:
			started = false
			e.send(lldb.Event("progressEnd", map[string]any{"progressId": id}))
		}
	}
}

// join has the editor share the LLDB on a run, as one an agent started, in place of the one
// opened for it.
func (e *editor) join(spare *LLDB, id string) error {
	run, err := e.manager.Run(id)
	if err != nil {
		return err
	}
	l, err := run.LLDB()
	if err != nil {
		return err
	}
	if !l.isConfigured() {
		return E.New("the LLDB on run ", run.ID, " is still being started")
	}
	e.access.Lock()
	e.l, e.began = l, false
	e.access.Unlock()
	go spare.Close()
	e.onEnd(l.Listen(e.event))
	go e.follow(run)
	return nil
}

// follow shows what the app prints and logs, and how it ends.
func (e *editor) follow(run *Run) {
	since := uint64(0)
	for e.ctx.Err() == nil {
		events, next, dropped := run.Events(e.ctx, since, 0, time.Minute)
		since = next
		if dropped > 0 {
			e.tell("console", "(earlier output was dropped)")
		}
		for _, event := range events {
			switch event.Kind {
			case KindOutput:
				e.tell("stdout", event.Text)
			case KindLog:
				line := "<" + event.Level + "> "
				if event.Source != "" {
					line += "[" + event.Source + "] "
				}
				e.tell("stdout", line+event.Text)
			case KindCrash:
				e.tell("stderr", event.Text)
			case KindState:
				e.tell("console", event.Text)
			}
		}
	}
}

func (e *editor) onEnd(stop func()) {
	e.access.Lock()
	defer e.access.Unlock()
	e.stop = append(e.stop, stop)
}

// end leaves the session: the one it began ends with it.
func (e *editor) end() {
	e.access.Lock()
	l, began, stops, files := e.l, e.began, e.stop, e.disassembly
	e.stop = nil
	e.access.Unlock()
	if files != nil {
		defer files.close()
	}
	for _, stop := range stops {
		stop()
	}
	if l != nil && began {
		l.Close()
	}
	e.conn.Close()
}
