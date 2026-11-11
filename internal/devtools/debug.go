package devtools

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
	"github.com/swipt-automation/swipt/internal/debugger"
)

// debugState is the debugger on a run's process. The process is either stopped, when the
// commands act on it, or running in a goroutine that waits for its next stop.
type debugState struct {
	session *debugger.Session
	// command serializes the commands; state guards the fields below.
	command sync.Mutex
	state   sync.Mutex
	running bool
	// stopped is closed when the running process stops or ends.
	stopped  chan struct{}
	snapshot *debugger.Snapshot
	ended    bool
	// quiet tells that the pause under way is a command's own, which is no event of the run.
	quiet bool
}

func (d *debugState) isRunning() bool {
	d.state.Lock()
	defer d.state.Unlock()
	return d.running
}

const (
	// snapshotFrames is how many frames a stop's event shows.
	snapshotFrames = 16
	// pauseWait is how long a pause waits for the process to stop.
	pauseWait = 10 * time.Second
	// attachWait is how long attaching and reaching the app's entry may take.
	attachWait = 60 * time.Second
)

// startDebugger attaches a debugger to the run's process. For a process launched stopped,
// it runs to the executable's entry point first, where every library is loaded and the
// Objective-C runtime answers, sets the breakpoints there and lets the process go on; the
// breakpoints on source lines are set before, so the ones in code that runs before the
// entry point hold too.
func (r *Run) startDebugger(ctx context.Context, launched bool, breakpoints []string) error {
	ctx, cancel := context.WithTimeout(ctx, attachWait)
	defer cancel()
	raw, err := debugserver.DialProxy(ctx, r.device)
	if err != nil {
		return err
	}
	client, err := debugserver.Connect(ctx, debugserver.NewConn(raw))
	if err != nil {
		raw.Close()
		return err
	}
	stop, err := client.Attach(ctx, r.PID)
	if err != nil {
		client.Close()
		return err
	}
	session, err := debugger.New(ctx, client, r.manager.Symbols, stop)
	if err != nil {
		client.Close()
		return err
	}
	session.SetSystemSymbols(r.manager.SystemSymbols)
	debug := &debugState{session: session, stopped: make(chan struct{})}
	close(debug.stopped)
	r.access.Lock()
	r.debug = debug
	r.access.Unlock()
	r.log.add(KindState, "debugger attached to process "+strconv.FormatUint(r.PID, 10), nil)
	if !launched {
		return nil
	}
	var later []string
	for _, spec := range breakpoints {
		if _, err := session.AddBreakpoint(ctx, 0, spec); err != nil {
			later = append(later, spec)
		} else {
			r.log.add(KindState, "breakpoint set: "+spec, nil)
		}
	}
	thread := stop.Thread
	if entry, err := session.EntryAddress(ctx); err == nil && entry != 0 {
		marker, err := session.AddBreakpoint(ctx, 0, "0x"+strconv.FormatUint(entry, 16))
		if err == nil {
			event, err := session.Continue(ctx)
			_ = session.RemoveBreakpoint(ctx, marker.ID)
			if err != nil {
				return err
			}
			if event.Kind != debugserver.StopStopped {
				r.finish(event.Text())
				return nil
			}
			thread = event.Thread
			if event.Registers[debugserver.RegisterPC] != entry {
				// Something stopped the process before its entry point: one of the
				// breakpoints, or a fault while it loaded. It stays stopped for a look.
				r.noteStop(ctx, debug)
				for _, spec := range later {
					r.log.add(KindState, "breakpoint not set yet: "+spec, nil)
				}
				return nil
			}
		}
	}
	for _, spec := range later {
		if _, err := session.AddBreakpoint(ctx, thread, spec); err != nil {
			r.log.add(KindState, "breakpoint not set: "+spec+": "+err.Error(), nil)
		} else {
			r.log.add(KindState, "breakpoint set: "+spec, nil)
		}
	}
	r.resume(debug, func() (debugserver.StopEvent, error) { return session.Continue(r.ctx) })
	return nil
}

// resume lets the process run in the background; its next stop becomes an event.
func (r *Run) resume(debug *debugState, run func() (debugserver.StopEvent, error)) {
	debug.state.Lock()
	debug.running = true
	debug.stopped = make(chan struct{})
	debug.snapshot = nil
	stopped := debug.stopped
	debug.state.Unlock()
	go func() {
		event, err := run()
		switch {
		case err != nil:
			if !r.Ended() && r.ctx.Err() == nil {
				r.log.add(KindState, "the debugger lost the process: "+err.Error(), nil)
			}
			debug.state.Lock()
			debug.ended = true
			debug.state.Unlock()
		case event.Kind != debugserver.StopStopped:
			debug.state.Lock()
			debug.ended = true
			debug.state.Unlock()
			r.finish(event.Text())
		default:
			debug.state.Lock()
			quiet := debug.quiet
			debug.state.Unlock()
			// The pause a command makes to do its work is not told; a stop the process
			// came to by itself at that moment, at a breakpoint or a fault, is.
			if !quiet || !interruptStop(debug.session) {
				r.noteStop(context.WithoutCancel(r.ctx), debug)
			}
		}
		debug.state.Lock()
		debug.running = false
		debug.state.Unlock()
		close(stopped)
	}()
}

// interruptStop tells whether the process is stopped because it was asked to pause, not at
// a breakpoint or a fault it reached as the pause was asked for.
func interruptStop(session *debugger.Session) bool {
	stop := session.LastStop()
	return session.Interrupted() && stop.Kind == debugserver.StopStopped && stop.Reason() == debugserver.ReasonSignal
}

// noteStop describes the stop the process is at and adds it to the events.
func (r *Run) noteStop(ctx context.Context, debug *debugState) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	snapshot, err := debug.session.Snapshot(ctx, snapshotFrames, false)
	if err != nil {
		r.log.add(KindStop, "stopped: "+debug.session.LastStop().Text()+" (its stack could not be read: "+err.Error()+")", nil)
		return
	}
	debug.state.Lock()
	debug.snapshot = snapshot
	debug.state.Unlock()
	r.log.add(KindStop, strings.TrimRight(snapshot.Text(), "\n"), nil)
}

func (r *Run) debugger() (*debugState, error) {
	r.access.Lock()
	debug := r.debug
	r.access.Unlock()
	if debug == nil {
		return nil, E.New("run ", r.ID, " has no debugger; start it with debug, or attach one")
	}
	debug.state.Lock()
	ended := debug.ended
	debug.state.Unlock()
	if ended || r.Ended() {
		return nil, E.New("the process of run ", r.ID, " has ended")
	}
	return debug, nil
}

// waitStopped waits for the running process to stop, up to wait; it answers whether it did.
func (d *debugState) waitStopped(ctx context.Context, wait time.Duration) bool {
	d.state.Lock()
	stopped := d.stopped
	d.state.Unlock()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-stopped:
		return true
	case <-timer.C:
	case <-ctx.Done():
	}
	return false
}

// pauseLocked stops the process when it runs; it answers whether it was running. quiet
// keeps the pause out of the run's events, for a command that pauses to do its work.
func (r *Run) pauseLocked(ctx context.Context, debug *debugState, quiet bool) (wasRunning bool, err error) {
	if !debug.isRunning() {
		return false, nil
	}
	debug.state.Lock()
	debug.quiet = quiet
	debug.state.Unlock()
	defer func() {
		debug.state.Lock()
		debug.quiet = false
		debug.state.Unlock()
	}()
	if err = debug.session.Interrupt(); err != nil {
		return true, err
	}
	if !debug.waitStopped(ctx, pauseWait) {
		return true, E.New("the process did not stop within ", pauseWait)
	}
	debug.state.Lock()
	ended := debug.ended
	debug.state.Unlock()
	if ended {
		return true, E.New("the process ended")
	}
	return true, nil
}

// whileStopped runs a command on the stopped process: a running process is paused for it
// and goes on after, so breakpoints can be set and values read while the app runs.
func (r *Run) whileStopped(ctx context.Context, command func(session *debugger.Session, thread uint64) error) error {
	debug, err := r.debugger()
	if err != nil {
		return err
	}
	debug.command.Lock()
	defer debug.command.Unlock()
	wasRunning, err := r.pauseLocked(ctx, debug, true)
	if err != nil {
		return err
	}
	// A process that stopped by itself as it was paused, at a breakpoint or a fault, stays
	// stopped after the command: only the command's own pause is undone.
	paused := wasRunning && interruptStop(debug.session)
	err = command(debug.session, r.commandThread(ctx, debug))
	if paused && !debug.session.Ended() {
		r.resume(debug, func() (debugserver.StopEvent, error) { return debug.session.Continue(r.ctx) })
	}
	return err
}

// commandThread is the thread a command acts on when none is named: the one that stopped,
// or, for a process paused as it ran, its first thread, the main one, which the interface
// code of an app must be called on.
func (r *Run) commandThread(ctx context.Context, debug *debugState) uint64 {
	stop := debug.session.LastStop()
	if debug.session.Interrupted() || stop.Thread == 0 {
		if len(stop.Threads) > 0 {
			return mainThread(stop.Threads)
		}
	}
	return stop.Thread
}

// mainThread is the thread with the lowest identifier, which is the first the process made.
func mainThread(threads []uint64) uint64 {
	lowest := threads[0]
	for _, thread := range threads[1:] {
		lowest = min(lowest, thread)
	}
	return lowest
}

// Pause stops the running process and answers where it is.
func (r *Run) Pause(ctx context.Context) (*debugger.Snapshot, error) {
	debug, err := r.debugger()
	if err != nil {
		return nil, err
	}
	debug.command.Lock()
	defer debug.command.Unlock()
	if _, err = r.pauseLocked(ctx, debug, false); err != nil {
		return nil, err
	}
	return r.currentSnapshot(ctx, debug)
}

func (r *Run) currentSnapshot(ctx context.Context, debug *debugState) (*debugger.Snapshot, error) {
	debug.state.Lock()
	snapshot := debug.snapshot
	debug.state.Unlock()
	if snapshot != nil {
		return snapshot, nil
	}
	return debug.session.Snapshot(ctx, snapshotFrames, false)
}

// Continue lets the stopped process run, and waits up to wait for it to stop again: it
// answers the stop, or nil while the process still runs.
func (r *Run) Continue(ctx context.Context, wait time.Duration) (*debugger.Snapshot, error) {
	return r.advance(ctx, wait, func(session *debugger.Session, thread uint64) (debugserver.StopEvent, error) {
		return session.Continue(r.ctx)
	})
}

// Step moves the stopped thread by a source line, into or out of a function, or by one
// instruction, and answers where it stopped.
func (r *Run) Step(ctx context.Context, kind string, thread uint64) (*debugger.Snapshot, error) {
	var step func(session *debugger.Session, thread uint64) (debugserver.StopEvent, error)
	switch kind {
	case "", "over":
		step = func(s *debugger.Session, t uint64) (debugserver.StopEvent, error) {
			return s.Step(r.ctx, t, debugger.StepOver)
		}
	case "into":
		step = func(s *debugger.Session, t uint64) (debugserver.StopEvent, error) {
			return s.Step(r.ctx, t, debugger.StepInto)
		}
	case "out":
		step = func(s *debugger.Session, t uint64) (debugserver.StopEvent, error) {
			return s.Step(r.ctx, t, debugger.StepOut)
		}
	case "instruction":
		step = func(s *debugger.Session, t uint64) (debugserver.StopEvent, error) { return s.StepInstruction(r.ctx, t) }
	default:
		return nil, E.New("a step is over, into, out or instruction")
	}
	return r.advance(ctx, 60*time.Second, func(session *debugger.Session, stopped uint64) (debugserver.StopEvent, error) {
		if thread == 0 {
			thread = stopped
		}
		return step(session, thread)
	})
}

// advance resumes the stopped process with run and waits for its next stop.
func (r *Run) advance(ctx context.Context, wait time.Duration, run func(session *debugger.Session, thread uint64) (debugserver.StopEvent, error)) (*debugger.Snapshot, error) {
	debug, err := r.debugger()
	if err != nil {
		return nil, err
	}
	debug.command.Lock()
	defer debug.command.Unlock()
	if debug.isRunning() {
		if wait > 0 && debug.waitStopped(ctx, wait) {
			return r.afterStop(ctx, debug)
		}
		return nil, nil
	}
	thread := debug.session.LastStop().Thread
	r.resume(debug, func() (debugserver.StopEvent, error) { return run(debug.session, thread) })
	if wait <= 0 || !debug.waitStopped(ctx, wait) {
		return nil, nil
	}
	return r.afterStop(ctx, debug)
}

func (r *Run) afterStop(ctx context.Context, debug *debugState) (*debugger.Snapshot, error) {
	debug.state.Lock()
	ended := debug.ended
	debug.state.Unlock()
	if ended || r.Ended() {
		return &debugger.Snapshot{PID: r.PID, State: "ended", Reason: r.Status().Outcome}, nil
	}
	return r.currentSnapshot(ctx, debug)
}

// AddBreakpoint sets a breakpoint, pausing a running process for the moment it takes.
func (r *Run) AddBreakpoint(ctx context.Context, spec string) (*debugger.Breakpoint, error) {
	var breakpoint *debugger.Breakpoint
	err := r.whileStopped(ctx, func(session *debugger.Session, thread uint64) error {
		var err error
		breakpoint, err = session.AddBreakpoint(ctx, thread, spec)
		return err
	})
	return breakpoint, err
}

// RemoveBreakpoint takes a breakpoint away.
func (r *Run) RemoveBreakpoint(ctx context.Context, id int) error {
	return r.whileStopped(ctx, func(session *debugger.Session, _ uint64) error {
		return session.RemoveBreakpoint(ctx, id)
	})
}

// Breakpoints lists the run's breakpoints.
func (r *Run) Breakpoints() ([]debugger.Breakpoint, error) {
	debug, err := r.debugger()
	if err != nil {
		return nil, err
	}
	return debug.session.Breakpoints(), nil
}

// Backtrace answers the stopped process's threads and the stack of one: the thread by its
// index as the stop lists them, or the stopped one for 0.
func (r *Run) Backtrace(ctx context.Context, threadIndex, frames int, others bool) (*debugger.Snapshot, error) {
	var snapshot *debugger.Snapshot
	err := r.whileStopped(ctx, func(session *debugger.Session, _ uint64) error {
		var err error
		if threadIndex <= 0 {
			snapshot, err = session.Snapshot(ctx, frames, others)
			return err
		}
		snapshot, err = session.SnapshotOf(ctx, threadIndex, frames, others)
		return err
	})
	return snapshot, err
}

// Variables answers the variables in scope at a frame of a thread's stack, the innermost
// frame being 0: the thread by its index as a stop lists them, or the stopped one for 0.
func (r *Run) Variables(ctx context.Context, threadIndex, frame int) (*debugger.FrameVariables, error) {
	var variables *debugger.FrameVariables
	err := r.whileStopped(ctx, func(session *debugger.Session, stopped uint64) error {
		threads, err := session.Client().Threads(ctx)
		if err != nil {
			return err
		}
		if threadIndex > len(threads) {
			return E.New("the process has ", len(threads), " threads")
		}
		for index := range threads {
			if threadIndex > 0 && index == threadIndex-1 || threadIndex <= 0 && threads[index].ID == stopped {
				variables, err = session.Variables(ctx, threads[index], frame)
				return err
			}
		}
		return E.New("the stopped thread is gone")
	})
	return variables, err
}

// Evaluate answers the description of an object's address or of one Objective-C message.
func (r *Run) Evaluate(ctx context.Context, expression string, thread uint64) (string, error) {
	var result string
	err := r.whileStopped(ctx, func(session *debugger.Session, stopped uint64) error {
		if thread == 0 {
			thread = stopped
		}
		var err error
		result, err = session.Evaluate(ctx, thread, expression)
		return err
	})
	return result, err
}

// ReadMemory reads the process's memory.
func (r *Run) ReadMemory(ctx context.Context, address uint64, length int) ([]byte, error) {
	var data []byte
	err := r.whileStopped(ctx, func(session *debugger.Session, _ uint64) error {
		var err error
		data, err = session.Client().ReadMemory(ctx, address, length)
		return err
	})
	return data, err
}

// Registers reads a thread's general registers; 0 names the stopped thread.
func (r *Run) Registers(ctx context.Context, thread uint64) (debugserver.Registers, error) {
	var registers debugserver.Registers
	err := r.whileStopped(ctx, func(session *debugger.Session, stopped uint64) error {
		if thread == 0 {
			thread = stopped
		}
		var err error
		registers, err = session.Client().ReadRegisters(ctx, thread)
		return err
	})
	return registers, err
}

// Detach takes the debugger off the process, which goes on.
func (r *Run) Detach(ctx context.Context) error {
	debug, err := r.debugger()
	if err != nil {
		return err
	}
	debug.command.Lock()
	defer debug.command.Unlock()
	if _, err = r.pauseLocked(ctx, debug, true); err != nil {
		return err
	}
	err = debug.session.Detach(ctx)
	debug.state.Lock()
	debug.ended = true
	debug.state.Unlock()
	r.access.Lock()
	r.debug = nil
	r.access.Unlock()
	r.log.add(KindState, "debugger detached", nil)
	return err
}

// debugKill ends the process through its debugger.
func (r *Run) debugKill(ctx context.Context) error {
	debug, err := r.debugger()
	if err != nil {
		return err
	}
	debug.command.Lock()
	defer debug.command.Unlock()
	if _, err = r.pauseLocked(ctx, debug, true); err != nil {
		return err
	}
	err = debug.session.Kill(ctx)
	debug.state.Lock()
	debug.ended = true
	debug.state.Unlock()
	return err
}

// debugEnded tells the debugger state that the process is gone.
func (r *Run) debugEnded() {
	r.access.Lock()
	debug := r.debug
	r.access.Unlock()
	if debug == nil {
		return
	}
	debug.state.Lock()
	debug.ended = true
	debug.state.Unlock()
}

// debugClose lets go of the debugger's connection: a process still under it is let go on.
func (r *Run) debugClose() {
	r.access.Lock()
	debug := r.debug
	r.access.Unlock()
	if debug == nil {
		return
	}
	_ = debug.session.Client().Close()
}

// AttachOptions names the process to attach to.
type AttachOptions struct {
	// Bundle is a running app's bundle identifier, or PID a process's identifier.
	Bundle string
	PID    uint64
	// Stop leaves the process stopped after attaching; without it the process goes on,
	// once Breakpoints are set.
	Stop        bool
	Breakpoints []string
	LogLevel    string
	SystemLog   bool
}

// Attach holds a debugger on a running process, which must allow it: an app signed for
// development. Its log is gathered from then on; what it prints is not, since its standard
// streams were given when it was launched.
func (m *Manager) Attach(ctx context.Context, options AttachOptions) (*Run, error) {
	least, err := logLevel(options.LogLevel)
	if err != nil {
		return nil, err
	}
	run, err := m.newRun(options.Bundle)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Run, error) {
		run.close()
		m.forget(run)
		return nil, err
	}
	run.PID = options.PID
	if run.PID == 0 {
		if options.Bundle == "" {
			return fail(E.New("attach to a bundle identifier or a process identifier"))
		}
		if run.PID, err = processOf(ctx, run, options.Bundle); err != nil {
			return fail(err)
		}
	}
	if err = run.startDebugger(ctx, false, nil); err != nil {
		return fail(err)
	}
	debug := run.debug
	thread := run.commandThread(ctx, debug)
	for _, spec := range options.Breakpoints {
		if _, err := debug.session.AddBreakpoint(ctx, thread, spec); err != nil {
			run.log.add(KindState, "breakpoint not set: "+spec+": "+err.Error(), nil)
		} else {
			run.log.add(KindState, "breakpoint set: "+spec, nil)
		}
	}
	if least != nil {
		go run.streamLog(*least, options.SystemLog)
	}
	go run.waitEnd()
	if options.Stop {
		run.noteStop(ctx, debug)
	} else {
		run.resume(debug, func() (debugserver.StopEvent, error) { return debug.session.Continue(run.ctx) })
	}
	return run, nil
}

// processOf finds the running process of an app by its bundle identifier.
func processOf(ctx context.Context, run *Run, bundle string) (uint64, error) {
	list, err := apps.List(ctx, run.device)
	if err != nil {
		return 0, err
	}
	var path string
	for _, app := range list {
		if strings.EqualFold(app.BundleID, bundle) {
			path = app.Path
		}
	}
	if path == "" {
		return 0, E.New("no app with the bundle identifier ", strconv.Quote(bundle), " is installed")
	}
	processes, err := apps.Processes(ctx, run.device)
	if err != nil {
		return 0, err
	}
	trimmed := strings.TrimPrefix(path, "/private")
	for _, process := range processes {
		if strings.Contains(process.Executable, trimmed+"/") {
			return process.PID, nil
		}
	}
	return 0, E.New(bundle, " is not running; run it first")
}
