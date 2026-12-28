package lldb

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

// Adapter is a debug session of an lldb-dap. Several clients may drive it at once: each
// request is answered to who sent it, and every event is told to all.
type Adapter struct {
	conn    net.Conn
	writing sync.Mutex
	// ended is called once when the session is over, and answers what the process the
	// session was in complained of; stuck is told that the session does not end by itself.
	ended func() string
	stuck func()

	access    sync.Mutex
	sequence  int
	waiting   map[int]func(*Message)
	listeners map[int]func(*Message)
	nextID    int
	state     State
	changed   chan struct{}
	err       error
	done      chan struct{}
	// expected tells that the session's end was asked for or told ahead.
	expected bool
}

// State is where the session's process is, as the adapter's events told.
type State struct {
	// Started tells that a process is under the debugger, and Running that it runs.
	Started, Running bool
	// Stops counts the stops so far, and Stop is the last one while the process is stopped.
	Stops int
	Stop  *Stop
	// Ended tells that the process is gone, and ExitCode how when it exited.
	Ended    bool
	ExitCode *int
}

// Stop is a stop of the process.
type Stop struct {
	Thread      int64  `json:"threadId"`
	Reason      string `json:"reason"`
	Description string `json:"description"`
	Text        string `json:"text"`
}

// Why says what stopped the process.
func (s *Stop) Why() string {
	for _, text := range []string{s.Description, s.Text, s.Reason} {
		if text != "" {
			return text
		}
	}
	return "for no reason told"
}

func newAdapter(conn net.Conn, ended func() string, stuck func()) *Adapter {
	a := &Adapter{
		conn: conn, ended: ended, stuck: stuck, waiting: make(map[int]func(*Message)), listeners: make(map[int]func(*Message)),
		changed: make(chan struct{}), done: make(chan struct{}),
	}
	go a.read()
	return a
}

func (a *Adapter) read() {
	reader := bufio.NewReaderSize(a.conn, 64<<10)
	var err error
	for {
		var message *Message
		if message, err = ReadMessage(reader); err != nil {
			break
		}
		switch message.Type {
		case typeResponse:
			a.access.Lock()
			answer := a.waiting[message.RequestSeq]
			delete(a.waiting, message.RequestSeq)
			a.access.Unlock()
			if answer != nil {
				answer(message)
			}
		case typeEvent:
			a.note(message)
			a.Tell(message)
		case typeRequest:
			// The adapter asks for a terminal or another session only for what no client asks here.
			_ = a.write(Respond(message, nil, E.New("not supported")))
		}
	}
	a.conn.Close()
	complaints := a.ended()
	a.access.Lock()
	if a.err == nil {
		a.err = E.New("the LLDB session has ended")
		if complaints != "" {
			a.err = E.New("the LLDB session has ended: ", complaints)
		}
	}
	waiting := a.waiting
	a.waiting = nil
	a.state.Running, a.state.Stop = false, nil
	a.state.Ended = true
	close(a.changed)
	a.changed = make(chan struct{})
	a.access.Unlock()
	close(a.done)
	for sequence, answer := range waiting {
		answer(Respond(&Message{Seq: sequence}, nil, a.err))
	}
}

// note keeps the session's state from an event.
func (a *Adapter) note(message *Message) {
	a.access.Lock()
	defer a.access.Unlock()
	switch message.Event {
	case "process":
		a.state.Started = true
	case "stopped":
		stop := new(Stop)
		_ = json.Unmarshal(message.Body, stop)
		a.state.Started, a.state.Running, a.state.Stop = true, false, stop
		a.state.Stops++
	case "continued":
		a.state.Started, a.state.Running, a.state.Stop = true, true, nil
	case "exited":
		a.expected = true
		var body struct {
			ExitCode int `json:"exitCode"`
		}
		_ = json.Unmarshal(message.Body, &body)
		a.state.Ended, a.state.Running, a.state.Stop, a.state.ExitCode = true, false, nil, &body.ExitCode
	case "terminated":
		a.expected = true
		a.state.Ended, a.state.Running, a.state.Stop = true, false, nil
	default:
		return
	}
	close(a.changed)
	a.changed = make(chan struct{})
}

// Tell gives every client an event, one of the adapter's or one of our own.
func (a *Adapter) Tell(event *Message) {
	a.access.Lock()
	listeners := make([]func(*Message), 0, len(a.listeners))
	for id := range a.nextID {
		if listener := a.listeners[id]; listener != nil {
			listeners = append(listeners, listener)
		}
	}
	a.access.Unlock()
	for _, listener := range listeners {
		listener(event)
	}
}

// Listen tells a client the events from now on, one at a time; the answer ends it.
func (a *Adapter) Listen(listener func(*Message)) (stop func()) {
	a.access.Lock()
	defer a.access.Unlock()
	id := a.nextID
	a.nextID++
	a.listeners[id] = listener
	return func() {
		a.access.Lock()
		defer a.access.Unlock()
		delete(a.listeners, id)
	}
}

func (a *Adapter) write(message *Message) error {
	a.writing.Lock()
	defer a.writing.Unlock()
	return WriteMessage(a.conn, message)
}

// Forward sends a request, and gives its response to answer once it comes: with the number
// the adapter was sent, which is none of the client's.
func (a *Adapter) Forward(command string, arguments json.RawMessage, answer func(*Message)) error {
	a.access.Lock()
	if a.waiting == nil {
		err := a.err
		a.access.Unlock()
		return err
	}
	a.sequence++
	sequence := a.sequence
	a.waiting[sequence] = answer
	a.access.Unlock()
	err := a.write(&Message{Seq: sequence, Type: typeRequest, Command: command, Arguments: arguments})
	if err != nil {
		a.access.Lock()
		delete(a.waiting, sequence)
		if a.err != nil {
			err = a.err
		}
		a.access.Unlock()
	}
	return err
}

// Request sends a request and waits for its response's body.
func (a *Adapter) Request(ctx context.Context, command string, arguments any) (json.RawMessage, error) {
	answers := make(chan *Message, 1)
	if err := a.Forward(command, encode(arguments), func(message *Message) { answers <- message }); err != nil {
		return nil, err
	}
	select {
	case message := <-answers:
		return message.Body, message.Failure()
	case <-ctx.Done():
		return nil, E.Cause(ctx.Err(), "lldb: wait for ", command)
	}
}

// State answers where the process is, and a channel that is closed when that changes.
func (a *Adapter) State() (State, <-chan struct{}) {
	a.access.Lock()
	defer a.access.Unlock()
	return a.state, a.changed
}

// WaitStop waits until the process is stopped after more stops than before, or ends. It
// answers the state then, or as it is when ctx ends.
func (a *Adapter) WaitStop(ctx context.Context, before int) State {
	for {
		state, changed := a.State()
		if state.Ended || state.Stop != nil && state.Stops > before {
			return state
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return state
		}
	}
}

// Done is closed when the adapter has ended.
func (a *Adapter) Done() <-chan struct{} {
	return a.done
}

// Crashed tells why the adapter ended when nobody had it end: LLDB crashed.
func (a *Adapter) Crashed() (reason error, crashed bool) {
	a.access.Lock()
	defer a.access.Unlock()
	return a.err, a.err != nil && !a.expected
}

// closeWait is how long an adapter told to end may take.
const closeWait = 5 * time.Second

// closeLinger is how long a session that has answered its end may take to be gone.
const closeLinger = 300 * time.Millisecond

// Close ends the session, with its process killed or let go.
func (a *Adapter) Close(kill bool) {
	ctx, cancel := context.WithTimeout(context.Background(), closeWait)
	defer cancel()
	a.access.Lock()
	a.expected = true
	a.access.Unlock()
	_, _ = a.Request(ctx, "disconnect", map[string]any{"terminateDebuggee": kill})
	select {
	case <-a.done:
		return
	case <-ctx.Done():
		// LLDB hangs in something: what is left of it would hold the next session up.
		a.stuck()
	case <-time.After(closeLinger):
	}
	a.conn.Close()
	<-a.done
}
