package devtools

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
	"github.com/swipt-automation/swipt/internal/lldb"
)

// LLDB can crash: the compiler in it gives up on some Swift expressions, and the whole
// debugger with it. The process on the device does not notice, since the relay holds it. So
// another LLDB is started where the first one stood, and told again what was asked of it.

const (
	// recoveriesMost is how often a session starts LLDB again.
	recoveriesMost = 5
	// recoverWait is how long the new LLDB may take, which opens the system's libraries anew.
	recoverWait = 2 * time.Minute
)

// remembered is a request of an editor whose latest form another LLDB is told.
type remembered struct {
	key, command string
	arguments    json.RawMessage
}

// current is the adapter in use, which another one follows when LLDB crashes.
func (l *LLDB) current() *lldb.Adapter {
	l.access.Lock()
	defer l.access.Unlock()
	return l.adapter
}

// Listen tells a client LLDB's events, one at a time; the answer ends it.
func (l *LLDB) Listen(listener func(*lldb.Message)) (stop func()) {
	l.access.Lock()
	defer l.access.Unlock()
	if l.listeners == nil {
		l.listeners = make(map[int]func(*lldb.Message))
	}
	id := l.nextListener
	l.nextListener++
	l.listeners[id] = listener
	return func() {
		l.access.Lock()
		defer l.access.Unlock()
		delete(l.listeners, id)
	}
}

// tell gives every client an event.
func (l *LLDB) tell(event *lldb.Message) {
	l.access.Lock()
	listeners := make([]func(*lldb.Message), 0, len(l.listeners))
	for id := range l.nextListener {
		if listener := l.listeners[id]; listener != nil {
			listeners = append(listeners, listener)
		}
	}
	l.access.Unlock()
	for _, listener := range listeners {
		listener(event)
	}
}

// Forward passes a client's request on to LLDB, and keeps the ones that another LLDB has to
// be told again.
func (l *LLDB) Forward(command string, arguments json.RawMessage, answer func(*lldb.Message)) error {
	if strings.HasPrefix(command, "set") && strings.HasSuffix(command, "Breakpoints") {
		var of struct {
			Source struct {
				Path string `json:"path"`
				Name string `json:"name"`
			} `json:"source"`
		}
		_ = json.Unmarshal(arguments, &of)
		request := remembered{key: command + " " + of.Source.Path + of.Source.Name, command: command, arguments: arguments}
		l.access.Lock()
		if index := slices.IndexFunc(l.requests, func(it remembered) bool { return it.key == request.key }); index >= 0 {
			l.requests[index] = request
		} else {
			l.requests = append(l.requests, request)
		}
		l.access.Unlock()
	}
	if command == "evaluate" {
		return l.evaluate(arguments, answer)
	}
	return l.current().Forward(command, arguments, answer)
}

// setsUp tells the commands whose effect belongs to LLDB and not to the process. They are
// given again in their order, so that breakpoints keep their numbers.
func setsUp(command string) bool {
	word, _, _ := strings.Cut(strings.TrimSpace(command), " ")
	switch word {
	case "b", "tb", "tbreak", "rb", "rbreak", "settings", "type", "command", "watchpoint", "wa", "watch":
		return true
	}
	return len(word) > 1 && strings.HasPrefix("breakpoint", word)
}

// serve lets one LLDB connect to the port and passes its session on. The answer is closed
// once that is over.
func (l *LLDB) serve(listener net.Listener, relay *debugserver.Relay, run *Run) <-chan struct{} {
	over := make(chan struct{})
	go func() {
		defer close(over)
		// The port serves the one adapter, once.
		conn, err := listener.Accept()
		listener.Close()
		if err != nil {
			return
		}
		if err = relay.Serve(conn); err != nil && !errors.Is(err, debugserver.ErrDebuggerGone) && !run.Ended() {
			run.log.add(KindState, "LLDB's connection to the device ended: "+err.Error(), nil)
		}
	}()
	return over
}

// watch ends the session with its adapter, unless that crashed and another one takes over.
func (l *LLDB) watch() {
	for {
		adapter := l.current()
		<-adapter.Done()
		reason, crashed := adapter.Crashed()
		if !crashed || l.isClosed() || l.run.Ended() {
			break
		}
		l.run.log.add(KindState, "LLDB ended in the middle of its work and is started again where the app stands. "+reason.Error(), nil)
		if err := l.recover(); err != nil {
			if !l.isClosed() {
				l.run.log.add(KindState, "LLDB could not be started again: "+err.Error(), nil)
			}
			break
		}
	}
	l.Close()
}

func (l *LLDB) isClosed() bool {
	l.access.Lock()
	defer l.access.Unlock()
	return l.closed
}

// recover puts another LLDB in the place of the one that ended.
func (l *LLDB) recover() error {
	l.access.Lock()
	l.recoveries++
	recoveries, relay, served, original := l.recoveries, l.relay, l.served, l.arrangement
	requests, commands, imports := slices.Clone(l.requests), slices.Clone(l.commands), slices.Clone(l.imports)
	l.access.Unlock()
	if recoveries > recoveriesMost {
		return E.New("it crashed ", recoveries, " times")
	}
	if relay == nil || original == nil {
		return E.New("it had not connected yet")
	}
	ctx, cancel := context.WithTimeout(l.run.ctx, recoverWait)
	defer cancel()
	select {
	case <-served:
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := relay.Renew(); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	adapter, _, err := l.manager.lldb.Open()
	if err != nil {
		listener.Close()
		return err
	}
	started := false
	defer func() {
		if !started {
			listener.Close()
			adapter.Close(false)
		}
	}()
	l.access.Lock()
	if l.closed {
		l.access.Unlock()
		return E.New("the session was closed")
	}
	l.listener, l.served = listener, l.serve(listener, relay, l.run)
	l.access.Unlock()
	arguments := maps.Clone(original)
	arguments["attachCommands"] = attachCommands(listener.Addr().(*net.TCPAddr).Port)
	arguments["stopOnEntry"] = true
	set := func() error {
		for _, request := range requests {
			// One that LLDB refuses was refused before.
			if _, err := adapter.Request(ctx, request.command, request.arguments); err != nil && ctx.Err() != nil {
				return err
			}
		}
		for _, command := range commands {
			if _, err := adapter.Request(ctx, "evaluate", evaluation(command)); err != nil && ctx.Err() != nil {
				return err
			}
		}
		return nil
	}
	if _, err = adapter.Request(ctx, "initialize", l.introduction); err != nil {
		return err
	}
	if err = attach(ctx, adapter, arguments, set); err != nil {
		return err
	}
	for _, expression := range imports {
		if _, err = adapter.Request(ctx, "evaluate", evaluation(strings.TrimPrefix(expression, "`"))); err != nil && ctx.Err() != nil {
			return err
		}
	}
	l.access.Lock()
	if l.closed {
		l.access.Unlock()
		return E.New("the session was closed")
	}
	l.adapter, started = adapter, true
	l.console = l.console[:0]
	close(l.replaced)
	l.replaced = make(chan struct{})
	l.access.Unlock()
	adapter.Listen(l.tell)
	l.run.log.add(KindState, "another LLDB has taken over, with the breakpoints there were", nil)
	if state, _ := adapter.State(); state.Stop != nil {
		// Editors read the stack and the variables anew after a stop.
		l.tell(stoppedEvent(state.Stop))
	}
	return nil
}

// replacement waits for the LLDB that follows a crashed one; false when there is none.
func (l *LLDB) replacement(ctx context.Context, crashed *lldb.Adapter) bool {
	for {
		l.access.Lock()
		adapter, closed, replaced := l.adapter, l.closed, l.replaced
		l.access.Unlock()
		switch {
		case closed:
			return false
		case adapter != crashed:
			return true
		}
		select {
		case <-replaced:
		case <-ctx.Done():
			return false
		}
	}
}

func stoppedEvent(stop *lldb.Stop) *lldb.Message {
	return lldb.Event("stopped", map[string]any{"reason": stop.Reason, "description": stop.Description, "text": stop.Text, "threadId": stop.Thread, "allThreadsStopped": true})
}

func attachCommands(port int) []string {
	return []string{"process connect --plugin gdb-remote connect://127.0.0.1:" + strconv.Itoa(port)}
}

func evaluation(command string) map[string]any {
	return map[string]any{"expression": "`" + command, "context": "repl"}
}

// attach has an adapter attach and calls set, which sets the breakpoints, when it is ready
// for them. The process is stopped when it answers.
func attach(ctx context.Context, adapter *lldb.Adapter, arguments map[string]any, set func() error) error {
	initialized, answered := make(chan struct{}, 1), make(chan *lldb.Message, 1)
	stop := adapter.Listen(func(event *lldb.Message) {
		if event.Event == "initialized" {
			select {
			case initialized <- struct{}{}:
			default:
			}
		}
	})
	defer stop()
	data, err := json.Marshal(arguments)
	if err != nil {
		return err
	}
	if err = adapter.Forward("attach", data, func(message *lldb.Message) { answered <- message }); err != nil {
		return err
	}
	// The adapter answers the request before or after the breakpoints are set, as it likes.
	var answer *lldb.Message
	for ready := false; !ready; {
		select {
		case <-initialized:
			ready = true
		case answer = <-answered:
			if err = answer.Failure(); err != nil {
				return err
			}
			answered = nil
		case <-ctx.Done():
			return E.Cause(ctx.Err(), "wait for LLDB to connect")
		}
	}
	if err = set(); err != nil {
		return err
	}
	if _, err = adapter.Request(ctx, "configurationDone", nil); err != nil {
		return err
	}
	if answer == nil {
		select {
		case answer = <-answered:
			if err = answer.Failure(); err != nil {
				return err
			}
		case <-ctx.Done():
			return E.Cause(ctx.Err(), "wait for LLDB to attach")
		}
	}
	adapter.WaitStop(ctx, 0)
	return ctx.Err()
}
