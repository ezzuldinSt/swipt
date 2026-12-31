// Package devtools runs an app on the device as a development environment does: it launches
// the app with arguments and an environment, gathers what it prints, what it logs and how it
// ends into one stream of events, finds and names its crash, and holds a debugger on it. A
// run is driven through the server's tools and its developer page.
package devtools

import (
	"context"
	"strings"
	"sync"
	"time"
)

// Kinds of events of a run.
const (
	// KindOutput is a line the app wrote to its standard output or error.
	KindOutput = "output"
	// KindLog is an entry of the unified log, an os_log or NSLog line.
	KindLog = "log"
	// KindState is a change of the run: launched, attached, exited.
	KindState = "state"
	// KindStop is a stop in the debugger, with the stack of the stopped thread.
	KindStop = "stop"
	// KindCrash is the crash report of the run's process, summarized.
	KindCrash = "crash"
)

// Event is one thing that happened in a run.
type Event struct {
	// Sequence numbers the run's events from 1.
	Sequence uint64    `json:"sequence"`
	Time     time.Time `json:"time"`
	Kind     string    `json:"kind"`
	// Level is a log entry's level, and Source its subsystem and category.
	Level  string `json:"level,omitempty"`
	Source string `json:"source,omitempty"`
	Text   string `json:"text"`
	// Log is what else is known of a log entry.
	Log *Log `json:"log,omitempty"`
}

// Line writes the event as a console shows it.
func (e Event) Line() string {
	stamp := e.Time.Format("15:04:05.000")
	switch e.Kind {
	case KindOutput:
		return stamp + "  " + e.Text
	case KindLog:
		return stamp + "  " + e.LogText()
	case KindStop, KindCrash:
		return stamp + "  ** " + strings.ReplaceAll(strings.TrimRight(e.Text, "\n"), "\n", "\n                ")
	}
	return stamp + "  ** " + e.Text
}

// LogText writes a log entry in a line: its level, whom it is of, what it says and where in the
// app's source it was logged.
func (e Event) LogText() string {
	level := e.Level
	if e.Log != nil && e.Log.Issue {
		level = "runtime issue"
	}
	line := "<" + level + "> "
	if e.Source != "" {
		line += "[" + e.Source + "] "
	}
	line += e.Text
	if e.Log != nil {
		if place := e.Log.Place(); place != "" {
			line += "  (" + place + ")"
		}
	}
	return line
}

// eventLimit is how many events a run keeps; older ones are dropped.
const eventLimit = 20000

// eventLog is a run's events, kept up to a limit, which readers follow by sequence number.
type eventLog struct {
	access  sync.Mutex
	events  []Event
	next    uint64
	changed chan struct{}
}

func newEventLog() *eventLog {
	return &eventLog{next: 1, changed: make(chan struct{})}
}

func (l *eventLog) add(kind, text string, fill func(*Event)) {
	l.access.Lock()
	event := Event{Sequence: l.next, Time: time.Now(), Kind: kind, Text: text}
	if fill != nil {
		fill(&event)
	}
	l.next++
	l.events = append(l.events, event)
	if len(l.events) > eventLimit {
		// Drop a tenth at once, so the slice is not moved for every event.
		drop := eventLimit / 10
		l.events = append(l.events[:0], l.events[drop:]...)
	}
	changed := l.changed
	l.changed = make(chan struct{})
	l.access.Unlock()
	close(changed)
}

// since answers up to limit events after a sequence number, the number to ask from next,
// and how many events between were dropped before they were read.
func (l *eventLog) since(sequence uint64, limit int) (events []Event, next uint64, dropped uint64) {
	l.access.Lock()
	defer l.access.Unlock()
	// A number past the newest event asks for nothing; taken as a place in the events, it
	// overflowed into a negative one.
	if len(l.events) == 0 || sequence >= l.next {
		return nil, l.next - 1, 0
	}
	first := l.events[0].Sequence
	start := 0
	if sequence+1 > first {
		start = int(sequence + 1 - first)
	} else {
		dropped = first - (sequence + 1)
	}
	if start >= len(l.events) {
		return nil, l.next - 1, dropped
	}
	end := len(l.events)
	if limit > 0 && end-start > limit {
		end = start + limit
	}
	events = append(events, l.events[start:end]...)
	return events, events[len(events)-1].Sequence, dropped
}

// last is the sequence number of the newest event.
func (l *eventLog) last() uint64 {
	l.access.Lock()
	defer l.access.Unlock()
	return l.next - 1
}

// wait returns once an event after a sequence number exists, the wait is over or ctx ends.
func (l *eventLog) wait(ctx context.Context, sequence uint64, wait time.Duration) {
	if wait <= 0 {
		return
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		l.access.Lock()
		if l.next-1 > sequence {
			l.access.Unlock()
			return
		}
		changed := l.changed
		l.access.Unlock()
		select {
		case <-changed:
		case <-timer.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// lineSplitter gathers the bytes a process writes into lines: the stream goes through a
// pseudoterminal, so a line ends in CR LF, and a line that stays unfinished is given out
// after a moment.
type lineSplitter struct {
	access  sync.Mutex
	pending []byte
	emit    func(line string)
	// idle is asked after a moment without a line's end whether what is there of it is to wait on.
	idle  func(partial string) (wait bool)
	timer *time.Timer
}

// partialWait is how long an unfinished line waits for its end.
const partialWait = 250 * time.Millisecond

// lineLimit is the longest line kept whole.
const lineLimit = 256 << 10

func newLineSplitter(emit func(line string)) *lineSplitter {
	return &lineSplitter{emit: emit}
}

func (s *lineSplitter) write(data []byte) {
	s.access.Lock()
	defer s.access.Unlock()
	s.pending = append(s.pending, data...)
	for {
		end := -1
		for index, b := range s.pending {
			if b == '\n' {
				end = index
				break
			}
		}
		if end < 0 {
			if len(s.pending) > lineLimit {
				s.emit(string(s.pending))
				s.pending = s.pending[:0]
			}
			break
		}
		s.emit(strings.TrimRight(string(s.pending[:end]), "\r"))
		s.pending = s.pending[end+1:]
	}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	if len(s.pending) > 0 || s.idle != nil {
		s.timer = time.AfterFunc(partialWait, func() { s.flush(false) })
	}
}

// flush gives out what is there of a line. At the end of the stream nothing is waited for.
func (s *lineSplitter) flush(ended bool) {
	s.access.Lock()
	defer s.access.Unlock()
	if s.idle != nil && s.idle(string(s.pending)) && !ended {
		return
	}
	if len(s.pending) > 0 {
		s.emit(strings.TrimRight(string(s.pending), "\r"))
		s.pending = s.pending[:0]
	}
}
