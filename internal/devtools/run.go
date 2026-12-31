package devtools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
	"github.com/swipt-automation/swipt/internal/coredevice/ostrace"
	"github.com/swipt-automation/swipt/internal/debugger"
	"github.com/swipt-automation/swipt/internal/gputrace"
	"github.com/swipt-automation/swipt/internal/lldb"
	"github.com/swipt-automation/swipt/internal/symbols"
	"github.com/swipt-automation/swipt/internal/views"
)

// Host is the device as the manager uses it.
type Host interface {
	// UseDevice holds the device's connection for work that outlasts a call: the context
	// ends when the connection drops, and release lets it go.
	UseDevice(ctx context.Context) (device *coredevice.Device, connection context.Context, release func(), err error)
	CrashReports(ctx context.Context) ([]crashreports.Report, error)
	CrashReport(ctx context.Context, name string) ([]byte, error)
}

// Manager keeps the runs of apps on the device and the symbols of this computer's builds.
type Manager struct {
	host    Host
	Symbols *symbols.Store
	// SystemSymbols is where the names of the system libraries' local symbols are kept as
	// the debugger reads them from the device; empty leaves them unnamed.
	SystemSymbols string
	// Graphs is the folder memory graphs are saved in; empty saves none.
	Graphs string
	// Captures is the folder captures of the GPU's work are saved in; empty makes none.
	Captures string
	// Logs is the folder the device's past log is read in; empty reads none.
	Logs string
	// Diagnosed is the folder what MetricKit has of apps is saved in; empty saves none.
	Diagnosed string
	// dialDebugserver connects to the device's debugserver for a run.
	dialDebugserver func(ctx context.Context, run *Run) (net.Conn, error)
	logger          logger.ContextLogger
	ctx             context.Context

	access   sync.Mutex
	runs     []*Run
	sequence int
	bridges  []*LLDBBridge
	// blocks are what is kept of shared caches' memory, by the files they are in.
	blocks map[string]*debugserver.Blocks
	// swiftModules are the folders of compiled Swift modules being filled.
	swiftModules map[string]bool
	// trace is the capture that was opened last.
	opened sync.Mutex
	trace  *gputrace.Trace
	// lldb runs LLDB for the sessions that use it.
	lldb lldb.Host
	// names are what names the frames of reports.
	named sync.Once
	names crashreports.Names
	// kept are the libraries of the system whose names were kept, and system where those of the shared cache
	// are, both by UUID. binaries are the names of what has logged something.
	kept     *debugger.LibraryNames
	listed   sync.Once
	system   map[string]string
	binaries sync.Map
	// past is the device's log as it was collected last.
	reading sync.Mutex
	past    *pastLog
	// condition is what the device is made to act like.
	conditioning sync.Mutex
	condition    *heldCondition
}

// runsKept is how many runs the manager keeps, the ended ones included.
const runsKept = 8

// systemSymbolsFolder is the folder of the symbols directory that keeps what was read of
// the names of the system libraries' local symbols, by shared cache.
const systemSymbolsFolder = "System"

// graphsFolder is the folder beside the symbols that memory graphs are saved in.
const graphsFolder = "MemoryGraphs"

// capturesFolder is the folder beside them for captures of the GPU's work.
const capturesFolder = "GPUCaptures"

// New makes a manager for a device. The symbols are kept in a directory, and ctx ends the
// runs with the server.
func New(ctx context.Context, host Host, symbolsDirectory string, contextLogger logger.ContextLogger) *Manager {
	if contextLogger == nil {
		contextLogger = logger.NOP()
	}
	m := &Manager{host: host, Symbols: symbols.NewStore(symbolsDirectory), logger: contextLogger, ctx: ctx}
	m.dialDebugserver = func(ctx context.Context, run *Run) (net.Conn, error) { return debugserver.DialProxy(ctx, run.device) }
	if symbolsDirectory != "" {
		m.SystemSymbols = filepath.Join(symbolsDirectory, systemSymbolsFolder)
		m.Graphs = filepath.Join(filepath.Dir(symbolsDirectory), graphsFolder)
		m.Captures = filepath.Join(filepath.Dir(symbolsDirectory), capturesFolder)
		m.Logs = filepath.Join(filepath.Dir(symbolsDirectory), logsFolder)
		m.Diagnosed = filepath.Join(filepath.Dir(symbolsDirectory), diagnosticsFolder)
		forgetOldLogs(m.Logs)
	}
	return m
}

// StartOptions is how a run starts.
type StartOptions struct {
	// Bundle is the app's bundle identifier.
	Bundle      string
	Arguments   []string
	Environment map[string]string
	// Debug holds a debugger on the process from its first instruction; Breakpoints are
	// set before the app's own code runs.
	Debug       bool
	Breakpoints []string
	// LogLevel is the least severe level of the unified log that is kept: debug, info,
	// default, error or fault; debug when empty, as in Xcode. None keeps no log entries.
	LogLevel string
	// SystemLog keeps all that Apple's own libraries log too. Without it only their errors and
	// faults are kept: the frameworks log a great deal as an app runs.
	SystemLog bool
	// WithoutDiagnostics leaves out what Xcode has an app load. A launch under a debugger has the
	// check that the interface is only used on the main thread, whose findings the app prints, and
	// the record of where the work of dispatch queues was given to them; every launch has what
	// gives out the app's log as the app sees it, without which the device's log is read.
	WithoutDiagnostics bool
	// GPU has Metal give the app devices whose work can be captured: see Run.CaptureGPU. It
	// makes Metal slower, so it is only for a run that is to capture.
	GPU bool
	// suspended leaves the process stopped at its first instruction for a debugger outside
	// the manager to take.
	suspended bool
}

// LogLevelNone, as StartOptions.LogLevel, keeps the unified log out of a run.
const LogLevelNone = "none"

// Run is one run of an app: its process, the events it produced and, when asked for, the
// debugger on it.
type Run struct {
	ID      string
	Bundle  string
	PID     uint64
	Started time.Time

	manager *Manager
	log     *eventLog
	ctx     context.Context
	cancel  context.CancelFunc
	device  *coredevice.Device
	release func()
	// end follows what the device says about the end of the process.
	end  *endWatch
	once sync.Once
	// entries is what the entries of the log begin with that the app writes out itself; without it
	// they come from the device's log.
	entries string
	// places are where in the source entries were logged, by binary and offset.
	placing sync.Mutex
	places  map[[2]string]crashreports.Place
	// outputDone is closed when the process's output has been read to its end; nil for a
	// run that does not have the process's streams.
	outputDone chan struct{}
	// stopping tells that Stop is ending the process.
	stopping bool
	// launching tells that the device was asked for the process and has not answered.
	launching atomic.Bool

	access sync.Mutex
	ended  bool
	// outcome says how the process ended, and crash names its crash report.
	outcome string
	crash   string
	// recent holds the texts lately printed and logged, to drop the copy of a line that
	// comes both ways: NSLog writes to the standard error and to the log.
	recentOutput, recentLog []recentLine
	// views is the interface as it was taken last.
	views *views.Hierarchy
	// gauges are what the app uses as it runs, once somebody has asked for them.
	gauges gauges
	// memory is the app's memory as it was looked at last.
	memory memory

	debug *debugState
	// lldb is LLDB on the process, instead of the debugger of our own.
	lldb *LLDB
}

type recentLine struct {
	text string
	at   time.Time
}

func (m *Manager) newRun(bundle string) (*Run, error) {
	device, connection, release, err := m.host.UseDevice(m.ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(connection)
	m.access.Lock()
	m.sequence++
	run := &Run{
		ID: strconv.Itoa(m.sequence), Bundle: bundle, Started: time.Now(), manager: m, log: newEventLog(),
		ctx: ctx, cancel: cancel, device: device, release: release,
	}
	m.runs = append(m.runs, run)
	var dropped []*Run
	if len(m.runs) > runsKept {
		// The oldest ended runs go first; a run still going is kept.
		kept := m.runs[:0]
		excess := len(m.runs) - runsKept
		for _, old := range m.runs {
			if excess > 0 && old != run && old.Ended() {
				dropped = append(dropped, old)
				excess--
				continue
			}
			kept = append(kept, old)
		}
		m.runs = kept
	}
	m.access.Unlock()
	for _, old := range dropped {
		old.close()
	}
	return run, nil
}

// launchWait is how long the device may take to answer a launch, which it mostly does within two seconds.
const launchWait = 45 * time.Second

// errUnanswered is told of a launch without an answer. The device keeps one waiting while an earlier
// process of the app is held stopped. When several wait it starts the app once for all of them, and from
// then on answers each launch with the one before, until a process of the app is ended with no launch
// waiting (iOS 27.0.1).
var errUnanswered = E.New("the device does not answer the launch. An earlier process of the app may be held by a debugger of another program: end that first. What this launch left is ended: try again")

// earlier are the runs of an app that have not ended.
func (m *Manager) earlier(bundle string) []*Run {
	var runs []*Run
	for _, run := range m.Runs() {
		if strings.EqualFold(run.Bundle, bundle) && !run.Ended() {
			runs = append(runs, run)
		}
	}
	return runs
}

// clearWait is how long ending what a launch left may take.
const clearWait = 10 * time.Second

// clearLaunch ends the process of a launch that the device did not answer.
func (r *Run) clearLaunch(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), clearWait)
	defer cancel()
	if pid, err := processOf(ctx, r, r.Bundle); err == nil && pid != 0 {
		_ = apps.Kill(ctx, r.device, pid)
	}
}

// answered launches an app, and gives up when no answer comes.
func answered(ctx context.Context, wait time.Duration, launch func(ctx context.Context) (uint64, error)) (uint64, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, wait, errUnanswered)
	defer cancel()
	return launch(ctx)
}

// Start launches an app and gathers its events. An app of that bundle that runs already
// is ended first, so the new process has the run's standard streams.
func (m *Manager) Start(ctx context.Context, options StartOptions) (*Run, error) {
	if options.Bundle == "" {
		return nil, E.New("a run needs the app's bundle identifier")
	}
	least, err := logLevel(options.LogLevel)
	if err != nil {
		return nil, err
	}
	// The device would end an earlier process itself, but not one that a debugger here holds.
	for _, run := range m.earlier(options.Bundle) {
		if run.launching.Load() {
			return nil, E.New(options.Bundle, " is being launched already: wait for that, or for it to fail")
		}
		if err = run.Stop(ctx); err != nil {
			return nil, E.Cause(err, "end run ", run.ID, " of ", options.Bundle, " before it is launched again")
		}
	}
	run, err := m.newRun(options.Bundle)
	if err != nil {
		return nil, err
	}
	stdio, err := apps.OpenStdio(ctx, run.device)
	if err != nil {
		run.close()
		m.forget(run)
		return nil, err
	}
	// The process starts stopped whoever lets it go: its end is asked for before it runs,
	// since the device tells no status of a process that has ended already, as one that
	// exits at once would have.
	if least != nil {
		run.entries = fmt.Sprintf("OSLOG-%08X", rand.Uint32())
	}
	environment := options.environment(run.entries)
	if environment[logRedirectPrefix] != run.entries {
		run.entries = ""
	}
	run.launching.Store(true)
	defer run.launching.Store(false)
	pid, err := answered(ctx, launchWait, func(ctx context.Context) (uint64, error) {
		return apps.LaunchWith(ctx, run.device, apps.LaunchOptions{
			BundleID: options.Bundle, Arguments: options.Arguments, Environment: environment,
			TerminateExisting: true, StartStopped: true, Stdio: stdio,
		})
	})
	if err != nil {
		if errors.Is(err, errUnanswered) {
			run.clearLaunch(ctx)
		}
		stdio.Close()
		run.close()
		m.forget(run)
		return nil, err
	}
	run.PID = pid
	run.log.add(KindState, "launched "+options.Bundle+" as process "+strconv.FormatUint(pid, 10), nil)
	monitor, _ := apps.MonitorTermination(run.ctx, run.device, pid)
	run.outputDone = make(chan struct{})
	// How it ends, and what it does wrong as it starts, is not to be missed: the streams come first.
	streams := []<-chan struct{}{run.watchEnd()}
	if least == nil {
		go run.readOutput(stdio, 0)
	} else {
		go run.readOutput(stdio, least.Rank())
		_, checked := environment["PERFC_LOG_REPORTS_TO_OSLOG"]
		if whole := run.entries == "" || options.SystemLog; whole || checked {
			begun := make(chan struct{})
			go run.streamLog(*least, options.SystemLog, !whole, func() { close(begun) })
			streams = append(streams, begun)
		}
	}
	waiting, enough := context.WithTimeout(ctx, streamWait)
	for _, begun := range streams {
		select {
		case <-begun:
		case <-waiting.Done():
		}
	}
	enough()
	switch {
	case options.Debug:
		if err = run.startDebugger(ctx, true, options.Breakpoints); err != nil {
			// Without its debugger the process would stay stopped at its first instruction.
			_ = apps.Kill(context.WithoutCancel(ctx), run.device, pid)
			run.log.add(KindState, "the debugger did not attach: "+err.Error(), nil)
			go run.waitEnd(monitor)
			return run, E.Cause(err, "attach the debugger to ", options.Bundle)
		}
	case options.suspended:
	default:
		if err = apps.Resume(ctx, run.device, pid); err != nil {
			_ = apps.Kill(context.WithoutCancel(ctx), run.device, pid)
			go run.waitEnd(monitor)
			return run, E.Cause(err, "let ", options.Bundle, " run")
		}
	}
	go run.waitEnd(monitor)
	return run, nil
}

// diagnosticLibraries are the libraries of iOS Xcode has an app load that it runs.
const (
	insertedLibraries   = "DYLD_INSERT_LIBRARIES"
	diagnosticLibraries = "/usr/lib/libMainThreadChecker.dylib:/usr/lib/libBacktraceRecording.dylib"
	// The recording asks for the libdispatch that tells of its queues, which is beside the
	// ordinary one.
	libraryPath         = "DYLD_LIBRARY_PATH"
	introspectionFolder = "/usr/lib/system/introspection"
	// hangRiskLibrary is Xcode's Thread Performance Checker: it tells what keeps the main thread from
	// answering, as waiting for a thread of a lower priority, for a lock or for the disk.
	hangRiskLibrary = "/usr/lib/libRPAC.dylib"
)

// hangRiskSettings are what Xcode sets for it (an .xctestrun of Xcode's has them), and that it logs
// what it finds: to Xcode it tells that another way.
var hangRiskSettings = map[string]string{
	"PERFC_ENABLE_EXTENDED_DIAGNOSTIC_FORMAT": "1",
	"PERFC_ENABLE_PROFILE_MODE":               "1",
	"PERFC_RESET_INSERT_LIBRARIES":            "1",
	"PERFC_SUPPRESS_SYSTEM_REPORTS":           "1",
	"PERFC_LOG_REPORTS_TO_OSLOG":              "1",
}

// environment is what the process gets, with the diagnostics of a debugged one and what has it give
// out its log, whose entries begin with a prefix.
func (o StartOptions) environment(entries string) map[string]string {
	environment := maps.Clone(o.Environment)
	if environment == nil {
		environment = make(map[string]string)
	}
	if o.GPU {
		environment[captureVariable] = "1"
	}
	if _, own := environment[insertedLibraries]; own || o.WithoutDiagnostics {
		return environment
	}
	var libraries []string
	if entries != "" {
		libraries = append(libraries, logRedirect)
		for name, value := range logRedirection(entries) {
			if _, own := environment[name]; !own {
				environment[name] = value
			}
		}
	}
	if o.Debug || o.suspended {
		libraries = append(libraries, diagnosticLibraries)
		if _, own := environment[libraryPath]; !own {
			environment[libraryPath] = introspectionFolder
		}
	}
	if len(libraries) > 0 && !o.GPU {
		libraries = append(libraries, hangRiskLibrary)
		for name, value := range hangRiskSettings {
			if _, own := environment[name]; !own {
				environment[name] = value
			}
		}
	}
	if len(libraries) > 0 {
		environment[insertedLibraries] = strings.Join(libraries, ":")
	}
	return environment
}

func logLevel(name string) (*ostrace.Level, error) {
	switch strings.ToLower(name) {
	case LogLevelNone:
		return nil, nil
	case "":
		name = "debug"
	}
	level, known := ostrace.ParseLevel(name)
	if !known {
		return nil, E.New("unknown log level ", strconv.Quote(name), "; the levels are debug, info, default, error, fault and none")
	}
	return &level, nil
}

func (m *Manager) forget(run *Run) {
	m.access.Lock()
	defer m.access.Unlock()
	for index, it := range m.runs {
		if it == run {
			m.runs = append(m.runs[:index], m.runs[index+1:]...)
			return
		}
	}
}

// Run finds a run by its identifier; an empty one names the newest.
func (m *Manager) Run(id string) (*Run, error) {
	m.access.Lock()
	defer m.access.Unlock()
	if len(m.runs) == 0 {
		return nil, E.New("no app was run or attached to yet")
	}
	if id == "" {
		return m.runs[len(m.runs)-1], nil
	}
	for _, run := range m.runs {
		if run.ID == id {
			return run, nil
		}
	}
	return nil, E.New("no run ", id)
}

// Runs lists the runs, oldest first.
func (m *Manager) Runs() []*Run {
	m.access.Lock()
	defer m.access.Unlock()
	return append([]*Run(nil), m.runs...)
}

// Close ends every run's hold on the device; a process under a debugger is let go.
func (m *Manager) Close() {
	m.access.Lock()
	runs, bridges, blocks := m.runs, m.bridges, m.blocks
	m.runs, m.bridges, m.blocks = nil, nil, nil
	m.access.Unlock()
	for _, run := range runs {
		run.close()
	}
	for _, bridge := range bridges {
		bridge.Close()
	}
	m.lldb.Close()
	m.forgetCondition()
	m.reading.Lock()
	m.forgetLog()
	m.reading.Unlock()
	for _, kept := range blocks {
		kept.Close()
	}
}

// readOutput turns what the process prints into events until the device closes the stream,
// which it does when the process ends.
func (r *Run) readOutput(stdio *apps.Stdio, least int) {
	defer close(r.outputDone)
	defer stdio.Close()
	stop := context.AfterFunc(r.ctx, func() { stdio.Close() })
	defer stop()
	lines := r.outputLines(least)
	buffer := make([]byte, 32<<10)
	for {
		n, err := stdio.Read(buffer)
		if n > 0 {
			lines.write(buffer[:n])
		}
		if err != nil {
			lines.flush(true)
			return
		}
	}
}

// outputLines makes events of what the process writes: its lines, and the entries of its log if it
// gives them out itself, from a level on.
func (r *Run) outputLines(least int) *lineSplitter {
	if r.entries == "" {
		return newLineSplitter(func(line string) {
			if r.duplicate(&r.recentLog, &r.recentOutput, printedMessage(line)) {
				return
			}
			r.log.add(KindOutput, line, nil)
		})
	}
	reader := newEntryReader(r.entries, func(line string) { r.log.add(KindOutput, line, nil) }, func(fields map[string]string, message string) {
		log, level, uuid, offset := logOf(fields)
		if known, is := ostrace.ParseLevel(level); is && known.Rank() < least {
			return
		}
		r.place(log, uuid, offset)
		r.log.add(KindLog, message, func(event *Event) { event.Level, event.Source, event.Log = level, log.source(), log })
	})
	lines := newLineSplitter(reader.line)
	lines.idle = func(partial string) bool {
		reader.flush()
		return reader.open(partial)
	}
	return lines
}

// place finds the line of the source that logged an entry, for a build that this computer has.
func (r *Run) place(log *Log, uuid string, offset uint64) {
	if uuid == "" || offset == 0 {
		return
	}
	if log.Library != "" {
		r.manager.binaries.LoadOrStore(strings.ToUpper(uuid), log.Library)
	}
	key := [2]string{uuid, strconv.FormatUint(offset, 16)}
	r.placing.Lock()
	defer r.placing.Unlock()
	place, known := r.places[key]
	if !known {
		names := crashreports.Names{Build: r.manager.Symbols.Table}
		if places := names.At(uuid, offset, true); len(places) > 0 {
			place = places[0]
		}
		if r.places == nil {
			r.places = make(map[[2]string]crashreports.Place)
		}
		r.places[key] = place
	}
	log.Function, log.File, log.Line = place.Function, place.File, place.Line
}

// printedMessage is the message of a line NSLog printed, which leads with the time, the
// process and its identifiers: "2026-11-09 23:28:36.251077+0100 Name[pid:tid] message".
func printedMessage(line string) string {
	if len(line) < 32 || line[4] != '-' || line[7] != '-' || line[10] != ' ' {
		return line
	}
	if end := strings.Index(line, "] "); end > 0 && end < 200 {
		return line[end+2:]
	}
	return line
}

// duplicateWindow is how long a text is remembered to drop its copy from the other stream.
const duplicateWindow = 3 * time.Second

// duplicate tells whether a text just came by the other way, and remembers it for its own.
func (r *Run) duplicate(other, own *[]recentLine, message string) bool {
	now := time.Now()
	r.access.Lock()
	defer r.access.Unlock()
	for index, line := range *other {
		if now.Sub(line.at) < duplicateWindow && line.text == message {
			*other = append((*other)[:index], (*other)[index+1:]...)
			return true
		}
	}
	*own = append(*own, recentLine{text: message, at: now})
	if len(*own) > 64 {
		*own = (*own)[len(*own)-64:]
	}
	return false
}

// systemLibrary tells whether a binary is one of Apple's own, by its path.
func systemLibrary(path string) bool {
	return strings.HasPrefix(path, "/System/") || strings.HasPrefix(path, "/usr/lib/") || strings.HasPrefix(path, "/private/preboot/")
}

// unreadable tells whether only one record of a stream could not be read.
func unreadable(err error) bool {
	_, is := errors.AsType[*ostrace.ParseError](err)
	return is
}

// streamWait is how long an app is kept from its start for the streams that follow it to begin.
const streamWait = 2 * time.Second

func logOfEntry(entry *ostrace.Entry) *Log {
	return &Log{
		Subsystem: entry.Subsystem, Category: entry.Category, Library: path.Base(entry.Image), Thread: entry.Thread,
		Activity: entry.Activity, Logged: entry.Time, Issue: isIssue(entry.Subsystem, entry.Level.String()),
	}
}

// streamLog turns the process's entries in the device's log into events until the run ends. system
// keeps those of Apple's libraries below the error level too. Of a process that gives out its log
// itself only what that leaves out is taken, and with risksOnly only what the checker of hang risks
// finds, and hangs. begun is called once the first stream is there, or will not be.
func (r *Run) streamLog(least ostrace.Level, system, risksOnly bool, begun func()) {
	begun = sync.OnceFunc(begun)
	defer begun()
	errorLevel, _ := ostrace.ParseLevel("error")
	var lastText string
	var lastAt time.Time
	for r.ctx.Err() == nil {
		stream, err := ostrace.Start(r.ctx, r.device, int(r.PID))
		if err != nil {
			if r.ctx.Err() == nil {
				r.log.add(KindState, "the log stream did not start: "+err.Error(), nil)
			}
			return
		}
		begun()
		stop := context.AfterFunc(r.ctx, func() { stream.Close() })
		for {
			entry, err := stream.Next()
			if err != nil {
				// A record that cannot be read is skipped; the stream goes on after it.
				if unreadable(err) {
					continue
				}
				break
			}
			if isHangRisk(entry.Subsystem, entry.Image) {
				log := logOfEntry(&entry)
				text, place := r.manager.hangRisk(entry.Message)
				log.Function, log.File, log.Line = place.Function, place.File, place.Line
				r.log.add(KindLog, text, func(event *Event) { event.Level, event.Source, event.Log = entry.Level.String(), log.source(), log })
				continue
			}
			if isHang(entry.Subsystem, entry.Message) {
				log := logOfEntry(&entry)
				r.log.add(KindLog, entry.Message, func(event *Event) { event.Level, event.Source, event.Log = entry.Level.String(), log.source(), log })
				continue
			}
			if risksOnly || entry.Level.Rank() < least.Rank() {
				continue
			}
			quiet := systemLibrary(entry.Image) && entry.Level.Rank() < errorLevel.Rank()
			if quiet && !system || r.entries != "" && !quiet {
				continue
			}
			// A message repeated at once, as a framework does in a loop, is kept once.
			if now := time.Now(); entry.Message == lastText && now.Sub(lastAt) < duplicateWindow {
				lastAt = now
				continue
			} else {
				lastText, lastAt = entry.Message, now
			}
			if r.duplicate(&r.recentOutput, &r.recentLog, entry.Message) {
				continue
			}
			log := logOfEntry(&entry)
			r.place(log, entry.ImageUUID.String(), uint64(entry.ImageOffset))
			// The event keeps the time it arrived, as the output does, so the two read in
			// order; the device's clock differs from this computer's.
			r.log.add(KindLog, entry.Message, func(event *Event) {
				event.Level, event.Source, event.Log = entry.Level.String(), log.source(), log
			})
		}
		stop()
		stream.Close()
		if r.Ended() {
			return
		}
		// The stream broke while the process lives: start it again after a moment.
		select {
		case <-r.ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// waitEnd waits for the process to end, then looks for its crash report.
func (r *Run) waitEnd(monitor *apps.TerminationMonitor) {
	if r.device == nil {
		// A process of a simulated device: whoever debugs it tells its end.
		return
	}
	var termination apps.Termination
	var err error
	if monitor != nil {
		termination, err = monitor.Wait(r.ctx)
	} else {
		termination, err = apps.WaitTermination(r.ctx, r.device, r.PID)
	}
	if r.ctx.Err() != nil {
		return
	}
	outcome := "exited with status " + strconv.Itoa(termination.ExitCode)
	switch {
	case err != nil:
		outcome = "ended (" + err.Error() + ")"
	case termination.Signal != 0:
		outcome = "ended by " + debugserver.SignalName(termination.Signal)
	}
	r.access.Lock()
	if r.stopping {
		outcome = "ended by request"
	}
	r.access.Unlock()
	// The last lines the process wrote are on their way still when its end is told: they
	// come first, as they were written first.
	if r.outputDone != nil {
		select {
		case <-r.outputDone:
		case <-time.After(outputTail):
		}
	}
	r.finish(outcome)
}

// outputTail is how long the end of a process waits for the end of its output.
const outputTail = 700 * time.Millisecond

// finish marks the run ended once, lets the last output and log entries arrive, and looks
// for the crash report of its process.
func (r *Run) finish(outcome string) {
	r.access.Lock()
	if r.ended {
		r.access.Unlock()
		return
	}
	r.ended, r.outcome = true, outcome
	r.access.Unlock()
	r.log.add(KindState, "process "+strconv.FormatUint(r.PID, 10)+" "+outcome, nil)
	r.debugEnded()
	go func() {
		// The streams are read on while the crash report is looked for, for what was still
		// on its way.
		if r.tellWhy(r.ctx) {
			r.findCrash()
		}
		time.Sleep(500 * time.Millisecond)
		r.close()
	}()
}

// crashWaits are the pauses between the looks for the crash report of a process that has
// ended. The device writes it a moment after, and much later for an app that crashed many
// times of late: 2 s at first and up to 25 s after a dozen crashes (iPhone18,2, iOS 27.0.1).
// A process that did not crash is looked for as long, so the looks thin out.
var crashWaits = []time.Duration{time.Second, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 14 * time.Second}

// crashRefused is after which look the device's log is asked whether a report was refused: a report
// that is written is mostly there before.
const crashRefused = 2

// findCrash looks for the crash report of the run's process, and adds its summary.
func (r *Run) findCrash() bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), time.Minute)
	defer cancel()
	// A report has the device's time, which need not be this computer's.
	started := r.Started.Add(-time.Minute)
	if r.device != nil {
		if now, err := r.device.Time(ctx); err == nil {
			started = started.Add(time.Until(now))
		}
	}
	for attempt := 0; ; attempt++ {
		reports, err := r.manager.host.CrashReports(ctx)
		if err == nil {
			for _, report := range reports {
				if report.PID != int(r.PID) || report.Date.Before(started) {
					continue
				}
				r.reportCrash(ctx, report)
				return true
			}
		}
		if attempt == len(crashWaits) || attempt == crashRefused && r.tellUnwritten(ctx) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(crashWaits[attempt]):
		}
	}
}

func (r *Run) reportCrash(ctx context.Context, report crashreports.Report) {
	r.access.Lock()
	r.crash = report.Name
	r.access.Unlock()
	text := "crash report " + report.Name + ": " + report.Exception
	if data, err := r.manager.host.CrashReport(ctx, report.Name); err == nil {
		if crash, err := crashreports.ParseCrash(data); err == nil {
			text = "crash report " + report.Name + "\n" + crash.Summary(r.manager.reportNames(), 12)
		}
	}
	r.log.add(KindCrash, text, nil)
}

// Ended tells whether the run's process has ended.
func (r *Run) Ended() bool {
	r.access.Lock()
	defer r.access.Unlock()
	return r.ended
}

// Status is a run in a few words.
type Status struct {
	ID      string `json:"id"`
	Bundle  string `json:"bundle"`
	PID     uint64 `json:"pid"`
	Started string `json:"started"`
	// State is running, stopped (in the debugger) or ended.
	State string `json:"state"`
	// Outcome says how an ended process ended, and Crash names its crash report.
	Outcome  string `json:"outcome,omitempty"`
	Crash    string `json:"crash,omitempty"`
	Debugger bool   `json:"debugger"`
	// Last is the sequence number of the run's newest event.
	Last uint64 `json:"last"`
}

// Status answers the run's state.
func (r *Run) Status() Status {
	r.access.Lock()
	status := Status{ID: r.ID, Bundle: r.Bundle, PID: r.PID, Started: r.Started.Format(time.RFC3339), State: "running", Outcome: r.outcome, Crash: r.crash, Last: r.log.last()}
	ended, debug, l := r.ended, r.debug, r.lldb
	r.access.Unlock()
	switch {
	case ended:
		status.State = "ended"
	case debug != nil:
		status.Debugger = true
		if debug.isHeld() {
			status.State = "stopped"
		}
	case l != nil:
		status.Debugger = true
		if state, _ := l.current().State(); state.Stop != nil {
			status.State = "stopped"
		}
	}
	return status
}

// Text writes the status in a line.
func (s Status) Text() string {
	text := "run " + s.ID + ": " + s.Bundle + " [" + strconv.FormatUint(s.PID, 10) + "] "
	if s.State == "ended" && s.Outcome != "" {
		// How it ended says that it ended.
		text += s.Outcome
	} else {
		text += s.State
		if s.Debugger {
			text += " under the debugger"
		}
		if s.Outcome != "" {
			text += ", " + s.Outcome
		}
	}
	if s.Crash != "" {
		text += ", crash report " + s.Crash
	}
	return text
}

// Events answers the run's events after a sequence number, waiting up to wait for one when
// there is none yet; next is the number to pass the next time.
func (r *Run) Events(ctx context.Context, since uint64, limit int, wait time.Duration) (events []Event, next uint64, dropped uint64) {
	r.log.wait(ctx, since, wait)
	return r.log.since(since, limit)
}

// Stop ends the run's process.
func (r *Run) Stop(ctx context.Context) error {
	if r.Ended() {
		return nil
	}
	// The device tells the process's end as soon as it is ended, with a status of its own:
	// the run tells that it was ended.
	r.access.Lock()
	r.stopping = true
	l := r.lldb
	r.access.Unlock()
	if l != nil {
		// A process that LLDB holds stopped dies only when LLDB lets go of it. A launch of the app until
		// then waits on the device behind it: see errUnanswered.
		l.end(true)
		if r.awaitEnd(ctx, letGoWait) {
			return nil
		}
	}
	if r.debug != nil {
		if err := r.debugKill(ctx); err == nil {
			r.finish("ended by request")
			return nil
		}
	}
	if err := apps.Kill(ctx, r.device, r.PID); err != nil {
		return err
	}
	r.finish("ended by request")
	return nil
}

// letGoWait is how long the device may take to tell that a process has ended that LLDB let go of.
const letGoWait = 3 * time.Second

// awaitEnd waits for the run to end, and tells whether it has.
func (r *Run) awaitEnd(ctx context.Context, wait time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for !r.Ended() {
		select {
		case <-ctx.Done():
			return r.Ended()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return true
}

// close lets go of the device; the events stay readable.
func (r *Run) close() {
	r.once.Do(func() {
		r.debugClose()
		r.access.Lock()
		l := r.lldb
		r.access.Unlock()
		if l != nil {
			go l.Close()
		}
		r.cancel()
		r.release()
	})
}
