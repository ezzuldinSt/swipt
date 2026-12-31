package devtools

import (
	"cmp"
	"context"
	"encoding/json"
	"net"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
	"github.com/swipt-automation/swipt/internal/debugger"
	"github.com/swipt-automation/swipt/internal/gputrace"
	"github.com/swipt-automation/swipt/internal/lldb"
	"github.com/swipt-automation/swipt/internal/symbols"
)

// LLDB is the LLDB of this computer's toolchain debugging a run's process. The manager
// prepares what Xcode does around it: the app held at its start, the system's libraries on
// this computer, the build's binary and debug information, and where its sources are. An
// editor and an agent may drive the one session at once.
type LLDB struct {
	// capturing is held while a capture of the GPU is made or replayed. remotes are where
	// captures are in the app's own folder, by their folders here, and replay is what replays
	// them. placed tells that the one that is there has its addresses where the GPU has room, moved
	// is how, and lent counts those there were.
	capturing sync.Mutex
	remotes   map[string]string
	placed    bool
	moved     *gputrace.Move
	lent      int
	replay    *gpuReplay

	manager *Manager
	tool    lldb.Toolchain
	// introduction is what the adapter was told of the client that began the session.
	introduction json.RawMessage
	// capabilities is the adapter's answer to initialize, for a client that joins later.
	capabilities json.RawMessage

	access  sync.Mutex
	adapter *lldb.Adapter
	run     *Run
	// launched tells that the run started the process, which then ends with the session.
	launched bool
	relay    *debugserver.Relay
	listener net.Listener
	// configured tells that the client that began the session has set its breakpoints.
	configured bool
	closed     bool
	// replaced is closed when another adapter follows one that crashed, or none will, and
	// recoveries counts them. arrangement is what the adapter was told to attach with, and
	// requests and commands what it was told since that another has to be told again.
	replaced    chan struct{}
	recoveries  int
	arrangement map[string]any
	requests    []remembered
	commands    []string
	// imports are the expressions that imported Swift modules, and modules the compiled ones
	// of the SDK in use, if there is one.
	imports []string
	modules *lldb.Modules
	// served is closed when the relay's session with the adapter is over.
	served       <-chan struct{}
	libraries    *debugger.Libraries
	listeners    map[int]func(*lldb.Message)
	nextListener int
	// console is what LLDB wrote apart from the answers to commands, as the values of a
	// watchpoint that was hit or the message of a breakpoint, since a command last took it.
	console []byte
}

// LLDBOptions is what LLDB debugs and how.
type LLDBOptions struct {
	// Bundle is the app, or PID a running process that allows a debugger.
	Bundle string
	PID    uint64
	// Launch starts the app, ending one that runs; without it the running app is attached to.
	Launch      bool
	Arguments   []string
	Environment map[string]string
	LogLevel    string
	SystemLog   bool
	// WithoutDiagnostics is StartOptions.WithoutDiagnostics.
	WithoutDiagnostics bool
	// GPU is StartOptions.GPU.
	GPU bool
	// Sources are folders of this computer that hold the app's sources, for a build made on
	// another one, whose debug information names them by the paths they had there.
	Sources []string
	// Program is the app's binary on this computer, or its .app, .ipa, dSYM or build folder;
	// the builds the symbol store knows are found by themselves.
	Program string
	// Progress is told what is being done, in a few words.
	Progress func(text string)
}

const (
	// lldbWait is how long LLDB may take to connect and read the process's images.
	lldbWait = 5 * time.Minute
	// lldbStopFrames is how many frames of a stop the run's events show.
	lldbStopFrames = 12
	// lldbConsoleMost is how much of what LLDB writes by itself waits to be read.
	lldbConsoleMost = 32 << 10
)

// namedLibraries are the system's libraries most stacks pass through, whose local symbols
// are read with their names, by what their path starts with.
var namedLibraries = []string{
	"/System/Library/PrivateFrameworks/UIKitCore.framework/", "/System/Library/Frameworks/UIKit.framework/", "/System/Library/Frameworks/SwiftUI.framework/",
	"/System/Library/Frameworks/SwiftUICore.framework/", "/System/Library/PrivateFrameworks/AttributeGraph.framework/", "/System/Library/Frameworks/Foundation.framework/",
	"/System/Library/Frameworks/CoreFoundation.framework/", "/System/Library/Frameworks/QuartzCore.framework/", "/System/Library/Frameworks/CFNetwork.framework/",
	"/System/Library/Frameworks/Combine.framework/", "/System/Library/Frameworks/CoreData.framework/", "/System/Library/PrivateFrameworks/GraphicsServices.framework/",
	"/System/Library/PrivateFrameworks/BaseBoard.framework/", "/System/Library/PrivateFrameworks/FrontBoardServices.framework/",
	"/usr/lib/libobjc", "/usr/lib/libc++", "/usr/lib/libdispatch", "/usr/lib/dyld", "/usr/lib/system/", "/usr/lib/swift/libswiftCore", "/usr/lib/swift/libswift_Concurrency",
	"/usr/lib/swift/libswiftObservation", "/usr/lib/swift/libswiftDispatch",
}

func isNamedLibrary(library string) bool {
	return slices.ContainsFunc(namedLibraries, func(prefix string) bool { return strings.HasPrefix(library, prefix) })
}

// openLLDB starts an adapter and introduces a client to it.
func (m *Manager) openLLDB(ctx context.Context, initialize json.RawMessage) (*LLDB, error) {
	adapter, tool, err := m.lldb.Open()
	if err != nil {
		return nil, err
	}
	initialize = withPathFormat(initialize)
	l := &LLDB{manager: m, adapter: adapter, tool: tool, introduction: initialize, replaced: make(chan struct{})}
	adapter.Listen(l.tell)
	if l.capabilities, err = adapter.Request(ctx, "initialize", initialize); err != nil {
		adapter.Close(false)
		return nil, err
	}
	return l, nil
}

// withPathFormat says how paths are written when an editor does not: the protocol has them as
// paths then, and the adapter refuses to begin.
func withPathFormat(initialize json.RawMessage) json.RawMessage {
	arguments := make(map[string]any)
	if json.Unmarshal(initialize, &arguments) != nil || arguments["pathFormat"] != nil {
		return initialize
	}
	arguments["pathFormat"] = "path"
	data, err := json.Marshal(arguments)
	if err != nil {
		return initialize
	}
	return data
}

// StartLLDB runs or attaches to an app under LLDB for a client that speaks LLDB's commands:
// the process is stopped when it answers, before the app's own code for one it launched.
func (m *Manager) StartLLDB(ctx context.Context, options LLDBOptions) (*Run, error) {
	l, err := m.openLLDB(ctx, json.RawMessage(`{"clientID":"swipt","adapterID":"lldb-dap","pathFormat":"path","linesStartAt1":true,"columnsStartAt1":true}`))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, lldbWait)
	defer cancel()
	run, arguments, err := l.prepare(ctx, options, map[string]any{"stopOnEntry": true})
	if err == nil {
		err = attach(ctx, l.current(), arguments, func() error { return nil })
	}
	if err != nil {
		l.Close()
		return run, err
	}
	l.setConfigured()
	return run, nil
}

// prepare launches or finds the process and prepares LLDB's way to it. It answers what the
// adapter is told to attach with: own, the client's arguments for it, with ours added.
func (l *LLDB) prepare(ctx context.Context, options LLDBOptions, own map[string]any) (*Run, map[string]any, error) {
	progress := options.Progress
	if progress == nil {
		progress = func(string) {}
	}
	run, err := l.process(ctx, options, progress)
	if err != nil {
		return run, nil, err
	}
	l.access.Lock()
	l.run, l.launched = run, options.Launch
	l.access.Unlock()
	run.access.Lock()
	run.lldb = l
	run.access.Unlock()
	arguments, err := l.connect(ctx, run, options, progress)
	if err != nil {
		return run, nil, err
	}
	for _, list := range []string{"initCommands", "preRunCommands"} {
		if commands, given := own[list].([]any); given {
			ours, _ := arguments[list].([]string)
			for _, command := range commands {
				if text, isText := command.(string); isText {
					ours = append(ours, text)
				}
			}
			arguments[list] = ours
		}
	}
	for name, value := range own {
		if _, ours := arguments[name]; !ours {
			arguments[name] = value
		}
	}
	l.access.Lock()
	l.arrangement = arguments
	l.access.Unlock()
	l.Listen(l.note)
	go l.watch()
	run.log.add(KindState, "LLDB attaches to process "+strconv.FormatUint(run.PID, 10), nil)
	if !l.tool.Known() {
		run.log.add(KindState, "This LLDB is of a version of Swift that Swipt does not know yet ("+l.tool.Adapter+"): Swift objects may be shown as what they are declared as. The Swift "+lldb.KnownVersions()+" toolchain, installed beside it, is used instead", nil)
	}
	progress("LLDB connects")
	return run, arguments, ctx.Err()
}

// process launches the app stopped, or finds the process to attach to.
func (l *LLDB) process(ctx context.Context, options LLDBOptions, progress func(string)) (*Run, error) {
	m := l.manager
	if options.Launch {
		progress("launching " + options.Bundle)
		return m.Start(ctx, StartOptions{
			Bundle: options.Bundle, Arguments: options.Arguments, Environment: options.Environment, LogLevel: options.LogLevel, SystemLog: options.SystemLog, suspended: true,
			WithoutDiagnostics: options.WithoutDiagnostics, GPU: options.GPU,
		})
	}
	if options.PID == 0 && options.Bundle == "" {
		return nil, E.New("name a bundle identifier or a process identifier")
	}
	least, err := logLevel(options.LogLevel)
	if err != nil {
		return nil, err
	}
	run, err := m.newRun(options.Bundle)
	if err != nil {
		return nil, err
	}
	if run.PID = options.PID; run.PID == 0 {
		if run.PID, err = processOf(ctx, run, options.Bundle); err != nil {
			run.close()
			m.forget(run)
			return nil, err
		}
	}
	run.watchEnd()
	if least != nil {
		go run.streamLog(*least, options.SystemLog, false, func() {})
	}
	go run.waitEnd(nil)
	return run, nil
}

// connect attaches debugserver to the process, prepares what LLDB will look for, and opens
// the port it connects to. It answers the adapter's arguments for it.
func (l *LLDB) connect(ctx context.Context, run *Run, options LLDBOptions, progress func(string)) (arguments map[string]any, err error) {
	m := l.manager
	progress("attaching the device's debugserver")
	raw, err := m.dialDebugserver(ctx, run)
	if err != nil {
		return nil, err
	}
	client, err := debugserver.Connect(ctx, debugserver.NewConn(raw))
	if err != nil {
		raw.Close()
		return nil, err
	}
	defer func() {
		if err != nil {
			client.Close()
		}
	}()
	stop, err := client.Attach(ctx, run.PID)
	if err != nil {
		return nil, E.Cause(err, "attach to process ", run.PID)
	}
	session, err := debugger.New(ctx, client, m.Symbols, stop)
	if err != nil {
		return nil, err
	}
	session.SetSystemSymbols(m.SystemSymbols)
	libraries, err := m.libraries(ctx, run, session, progress)
	if err != nil {
		// LLDB does without: it reads the libraries from the process's memory.
		run.log.add(KindState, "the system's libraries are not prepared: "+err.Error(), nil)
	}
	if session.Ended() {
		return nil, E.New("the process ended before LLDB could attach")
	}
	program, err := session.MainImage(ctx)
	if err != nil {
		return nil, err
	}
	images, err := session.Images(ctx)
	if err != nil {
		return nil, err
	}
	m.noteImages(images)
	if client, err = session.Release(ctx); err != nil {
		return nil, err
	}
	if options.Program != "" {
		progress("reading the symbols of " + filepath.Base(options.Program))
		if _, err = m.Symbols.Add(options.Program); err != nil {
			return nil, err
		}
	}
	relay := debugserver.NewRelay(client)
	relay.Blocks = func(uuid string, base uint64) (code, data *debugserver.Blocks) {
		return m.cacheBlocks(uuid, base, run.Bundle)
	}
	relay.AddFixed(images)
	relay.Tap = l.tapRelay()
	if os.Getenv(LLDBVerifyVariable) != "" {
		relay.Verify = func(packet, answered, device string) {
			run.log.add(KindState, "LLDB was answered otherwise than the device does: "+packet[:min(len(packet), loggedPacket)]+": "+firstDifference(answered, device), nil)
		}
	}
	var searchPaths []string
	if libraries != nil {
		searchPaths = libraries.SearchPaths()
		relay.Loading = func(process debugserver.Process, images []debugserver.Image) {
			if err := libraries.Prepare(run.ctx, process, images); err != nil && run.ctx.Err() == nil {
				run.log.add(KindState, "libraries of the system were not prepared: "+err.Error(), nil)
			}
		}
	}
	loading := relay.Loading
	relay.Loading = func(process debugserver.Process, images []debugserver.Image) {
		m.noteImages(images)
		if loading != nil {
			loading(process, images)
		}
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	l.access.Lock()
	l.relay, l.listener, l.libraries = relay, listener, libraries
	l.served = l.serve(listener, relay, run)
	l.access.Unlock()
	sdk, modules := l.swiftModules(ctx, options.Progress)
	l.access.Lock()
	l.modules = modules
	l.access.Unlock()
	return l.arguments(program, searchPaths, options, listener.Addr().(*net.TCPAddr).Port, sdk, modules), nil
}

// LLDBLogsVariable names a folder for logs of LLDB's sessions: what LLDB does, and what it
// asks the device, by run. They show what a slow or failing session waits for.
const LLDBLogsVariable = "SWIPT_LLDB_LOGS"

// LLDBVerifyVariable, when set, has every read of memory and registers that is answered from
// what is kept on this computer made of the device too: the run's events tell of each that
// differs, of which there should be none. It makes a session several times slower.
const LLDBVerifyVariable = "SWIPT_LLDB_VERIFY"

// firstDifference shows where two replies part.
func firstDifference(answered, device string) string {
	at := 0
	for at < len(answered) && at < len(device) && answered[at] == device[at] {
		at++
	}
	show := func(text string) string { return strconv.Quote(text[at:min(len(text), at+16)]) }
	return "at byte " + strconv.Itoa(at) + " of " + strconv.Itoa(len(answered)) + " and " + strconv.Itoa(len(device)) + ": " + show(answered) + ", not " + show(device)
}

// loggedPacket is how much of a request the log shows.
const loggedPacket = 110

// tapRelay answers what writes the requests to the device into the log, when there is one: with
// the time, and whether the relay answered them itself.
func (l *LLDB) tapRelay() func(toDevice, kept bool, packet string) {
	folder := os.Getenv(LLDBLogsVariable)
	if folder == "" {
		return nil
	}
	file, err := os.Create(filepath.Join(folder, "device-"+l.run.ID+".log"))
	if err != nil {
		l.run.log.add(KindState, "no log of LLDB's requests: "+err.Error(), nil)
		return nil
	}
	context.AfterFunc(l.run.ctx, func() { file.Close() })
	return func(toDevice, kept bool, packet string) {
		if !toDevice {
			return
		}
		who := "asked "
		if kept {
			who = "kept "
		}
		_, _ = file.WriteString(time.Now().Format("15:04:05.000 ") + who + packet[:min(len(packet), loggedPacket)] + "\n")
	}
}

// swiftModules answers an iOS SDK of this computer and its Swift modules, compiled for the
// LLDB in use; none when there is no SDK, or one the toolchain cannot read, with which a
// Swift expression would end LLDB.
func (l *LLDB) swiftModules(ctx context.Context, progress func(string)) (sdk string, modules *lldb.Modules) {
	sdk = lldb.FindSDK()
	if sdk == "" || l.manager.SystemSymbols == "" {
		return "", nil
	}
	modules, err := lldb.OpenModules(l.tool, sdk, filepath.Join(l.manager.SystemSymbols, swiftModulesFolder))
	if err != nil {
		l.run.log.add(KindState, "no Swift expressions: "+err.Error(), nil)
		return "", nil
	}
	if progress != nil {
		if _, err := os.Stat(modules.Folder); err != nil {
			progress("Compiling the Swift modules of the iOS SDK")
		}
	}
	if err = modules.PrepareFirst(ctx); err != nil {
		l.run.log.add(KindState, "no Swift expressions: "+err.Error(), nil)
		return "", nil
	}
	l.manager.access.Lock()
	defer l.manager.access.Unlock()
	if !l.manager.swiftModules[modules.Folder] {
		if l.manager.swiftModules == nil {
			l.manager.swiftModules = make(map[string]bool)
		}
		l.manager.swiftModules[modules.Folder] = true
		go modules.PrepareMore(l.manager.ctx)
	}
	return sdk, modules
}

const swiftModulesFolder = "SwiftModules"

// arguments are what the adapter is told: where the system's libraries are on this computer,
// the build's files, its sources, and the port that leads to the process.
func (l *LLDB) arguments(program debugserver.Image, searchPaths []string, options LLDBOptions, port int, sdk string, modules *lldb.Modules) map[string]any {
	// LLDB waits for a reply while the libraries a process has just loaded are prepared.
	initial := []string{"platform select remote-ios", "settings set plugin.process.gdb-remote.packet-timeout " + strconv.Itoa(int(lldbWait/time.Second))}
	if sdk != "" {
		// Swift expressions are compiled against it.
		initial = append(initial, "settings set target.sdk-path "+quoteArgument(sdk), "settings set target.swift-module-search-paths "+quoteArgument(modules.Folder))
		if flags := modules.ClangFlags(); flags != "" {
			initial = append(initial, "settings set -- target.swift-extra-clang-flags "+flags)
		}
	}
	scripts, err := l.tool.Scripts(filepath.Join(cmp.Or(l.manager.SystemSymbols, os.TempDir()), "LLDB"))
	if err != nil {
		l.run.log.add(KindState, "Swift's values may read wrong, and Swift expressions end LLDB: "+err.Error(), nil)
	}
	for _, script := range scripts {
		initial = append(initial, "command script import "+quoteArgument(script))
	}
	if folder := os.Getenv(LLDBLogsVariable); folder != "" {
		initial = append(initial, "log enable -T -f "+quoteArgument(filepath.Join(folder, "lldb-"+l.run.ID+".log"))+" lldb dyld target breakpoints process expr types jit step")
	}
	if len(searchPaths) > 0 {
		quoted := make([]string, len(searchPaths))
		for index, folder := range searchPaths {
			quoted[index] = quoteArgument(folder)
		}
		initial = append(initial, "settings set target.exec-search-paths "+strings.Join(quoted, " "))
	}
	before := []string{}
	arguments := map[string]any{"attachCommands": attachCommands(port)}
	build, others := l.manager.buildsOf(program.UUID)
	var files []string
	if build != nil {
		if build.Binary != "" {
			arguments["program"] = filepath.ToSlash(build.Binary)
		}
		if build.Debug != "" && build.Debug != build.Binary && build.Binary != "" {
			before = append(before, "target symbols add "+quoteArgument(build.Debug))
		}
		files = l.manager.sourcesOf(build)
	}
	for _, other := range others {
		before = append(before, "target modules add "+quoteArgument(other.Binary))
		if other.Debug != "" && other.Debug != other.Binary {
			before = append(before, "target symbols add "+quoteArgument(other.Debug))
		}
		files = append(files, l.manager.sourcesOf(&other)...)
	}
	arguments["initCommands"], arguments["preRunCommands"] = initial, before
	if pairs := lldb.MapSources(files, sourceFolders(options.Sources)); len(pairs) > 0 {
		mapped := make([][2]string, len(pairs))
		for index, pair := range pairs {
			mapped[index] = [2]string{pair.From, pair.To}
		}
		arguments["sourceMap"] = mapped
	}
	return arguments
}

// quoteArgument writes a path for an LLDB command.
func quoteArgument(file string) string {
	return `"` + strings.ReplaceAll(filepath.ToSlash(file), `"`, `\"`) + `"`
}

// buildsOf finds the build of the program by its identifier, and the ones of the frameworks
// inside its app.
func (m *Manager) buildsOf(uuid string) (*symbols.Build, []symbols.Build) {
	builds := m.Symbols.Builds()
	index := slices.IndexFunc(builds, func(build symbols.Build) bool { return build.UUID == uuid })
	if index < 0 {
		return nil, nil
	}
	program := builds[index]
	if program.Binary == "" {
		return &program, nil
	}
	folder := filepath.Dir(program.Binary) + string(filepath.Separator)
	var others []symbols.Build
	for _, build := range builds {
		if build.UUID != uuid && strings.HasPrefix(build.Binary, folder) {
			others = append(others, build)
		}
	}
	return &program, others
}

// sourcesOf lists the source files a build's debug information names.
func (m *Manager) sourcesOf(build *symbols.Build) []string {
	table, found := m.Symbols.Table(build.UUID)
	if !found || table.Debug == nil {
		return nil
	}
	return table.Debug.Files()
}

// libraries opens what this computer keeps of the device's system libraries, whose names LLDB
// then needs not read from the device. What it lacks is added as the process loads it. For a
// version of iOS seen for the first time the process is let run to its main function, where
// the names of the libraries' local symbols can be reached.
func (m *Manager) libraries(ctx context.Context, run *Run, session *debugger.Session, progress func(string)) (*debugger.Libraries, error) {
	if m.SystemSymbols == "" {
		return nil, E.New("no folder keeps the system's symbols")
	}
	configure := func(libraries *debugger.Libraries) *debugger.Libraries {
		libraries.Local = isNamedLibrary
		libraries.Progress = func(done, total int) {
			if total >= librariesTold {
				progress("reading the names of the system's libraries: " + strconv.Itoa(done) + " of " + strconv.Itoa(total))
			}
		}
		return libraries
	}
	starting, err := session.Starting(ctx)
	if err != nil {
		return nil, err
	}
	device := deviceKey(run)
	if starting {
		// Which libraries the device has is not told before the process runs.
		if uuid := m.knownCache(device); uuid != "" {
			if libraries := configure(debugger.OpenLibraries(m.SystemSymbols, uuid)); libraries.Len() > 0 && !libraries.LackNames() {
				return libraries, nil
			}
		}
		progress("preparing this version of iOS: the app runs to its main function for it, this once")
		event, reached, err := session.RunToEntry(ctx)
		if err != nil {
			return nil, err
		}
		if !reached {
			return nil, E.New("the process ", event.Text(), " before its main function")
		}
	}
	libraries, err := session.Libraries(ctx, true)
	if err != nil {
		return nil, err
	}
	m.rememberCache(device, libraries.UUID())
	return configure(libraries), nil
}

// cacheBlocks answers what is kept of a shared cache's memory, one keeper for all sessions:
// its code, and for each app its read-only data, which holds until the device starts anew: the
// pointers in it are signed with keys that are not the same for the apps of all developers.
func (m *Manager) cacheBlocks(uuid string, base uint64, bundle string) (code, data *debugserver.Blocks) {
	if m.SystemSymbols == "" {
		return nil, nil
	}
	m.access.Lock()
	defer m.access.Unlock()
	if m.blocks == nil {
		m.blocks = make(map[string]*debugserver.Blocks)
	}
	open := func(name string) *debugserver.Blocks {
		file := filepath.Join(m.SystemSymbols, uuid, name)
		if blocks, open := m.blocks[file]; open {
			return blocks
		}
		blocks, err := debugserver.OpenBlocks(file)
		if err != nil {
			return nil
		}
		m.blocks[file] = blocks
		return blocks
	}
	// The cache is at another address after each start of the device: what is kept of the
	// data of an earlier one is of no use any more.
	current := dataBlocks + strconv.FormatUint(base, 16)
	if files, err := filepath.Glob(filepath.Join(m.SystemSymbols, uuid, dataBlocks+"*"+blocksExtension)); err == nil {
		for _, file := range files {
			if !strings.HasPrefix(filepath.Base(file), current+"-") && m.blocks[file] == nil {
				_ = os.Remove(file)
			}
		}
	}
	if bundle == "" || strings.ContainsFunc(bundle, func(r rune) bool {
		return r != '.' && r != '-' && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
	}) {
		return open("code" + blocksExtension), nil
	}
	return open("code" + blocksExtension), open(current + "-" + bundle + blocksExtension)
}

const (
	dataBlocks      = "data-"
	blocksExtension = ".blocks"
)

// librariesTold is how many libraries are worth telling that they are being read.
const librariesTold = 16

// cachesFile tells which shared cache each device had last, in the folder of the system's symbols.
const cachesFile = "devices.json"

// deviceKey names a device and its version of iOS, whose shared cache is the same for as long
// as both are.
func deviceKey(run *Run) string {
	if run.device == nil {
		return "simulated"
	}
	info := run.device.Info()
	return info.UDID + " " + info.BuildVersion
}

func (m *Manager) caches() map[string]string {
	caches := make(map[string]string)
	if data, err := os.ReadFile(filepath.Join(m.SystemSymbols, cachesFile)); err == nil {
		_ = json.Unmarshal(data, &caches)
	}
	return caches
}

func (m *Manager) knownCache(device string) string {
	return m.caches()[device]
}

func (m *Manager) rememberCache(device, uuid string) {
	caches := m.caches()
	if caches[device] == uuid {
		return
	}
	caches[device] = uuid
	if data, err := json.MarshalIndent(caches, "", "  "); err == nil && os.MkdirAll(m.SystemSymbols, 0o755) == nil {
		_ = os.WriteFile(filepath.Join(m.SystemSymbols, cachesFile), data, 0o644)
	}
}

func (l *LLDB) setConfigured() {
	l.access.Lock()
	l.configured = true
	l.access.Unlock()
}

func (l *LLDB) isConfigured() bool {
	l.access.Lock()
	defer l.access.Unlock()
	return l.configured
}

// note adds what the adapter tells to the run's events.
func (l *LLDB) note(event *lldb.Message) {
	switch event.Event {
	case "output":
		var output struct {
			Category string `json:"category"`
			Output   string `json:"output"`
		}
		if json.Unmarshal(event.Body, &output) == nil && output.Category != "telemetry" {
			l.access.Lock()
			l.console = append(l.console, output.Output...)
			if extra := len(l.console) - lldbConsoleMost; extra > 0 {
				l.console = append(l.console[:0], l.console[extra:]...)
			}
			l.access.Unlock()
		}
	case "stopped":
		state, _ := l.current().State()
		// Read apart: the adapter's events wait for this function, and the stack comes after.
		go l.noteStop(state)
	case "exited":
		if state, _ := l.current().State(); state.ExitCode != nil {
			l.run.finish("exited with status " + strconv.Itoa(*state.ExitCode))
		}
	case "terminated":
		// Nothing is left to debug: the adapter ends with its process.
		go l.Close()
	}
}

// noteStop adds a stop to the run's events, with the stack of the thread that stopped.
func (l *LLDB) noteStop(state lldb.State) {
	if state.Stop == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	text := "stopped: " + state.Stop.Why()
	if frames, err := l.stack(ctx, state.Stop.Thread, lldbStopFrames); err == nil {
		text += "\n" + frames
	}
	// A stop the process has gone on from since is still told, as it happened.
	l.run.log.add(KindStop, text, nil)
}

// stack writes a thread's innermost frames.
func (l *LLDB) stack(ctx context.Context, thread int64, frames int) (string, error) {
	body, err := l.current().Request(ctx, "stackTrace", map[string]any{"threadId": thread, "startFrame": 0, "levels": frames})
	if err != nil {
		return "", err
	}
	var stack struct {
		Frames []struct {
			Name   string `json:"name"`
			Line   int    `json:"line"`
			Module string `json:"moduleId"`
			Source struct {
				Name string `json:"name"`
				Path string `json:"path"`
				// Reference is set for a frame without a source file, whose source is its disassembly.
				Reference int `json:"sourceReference"`
			} `json:"source"`
			Pointer string `json:"instructionPointerReference"`
		} `json:"stackFrames"`
	}
	if err = json.Unmarshal(body, &stack); err != nil {
		return "", err
	}
	var text strings.Builder
	for index, frame := range stack.Frames {
		if index >= frames {
			break
		}
		text.WriteString("#" + strconv.Itoa(index) + " " + strings.ToLower(frame.Pointer) + " " + frame.Name)
		if frame.Source.Path != "" && frame.Source.Reference == 0 && frame.Line > 0 {
			text.WriteString(" at " + path.Base(filepath.ToSlash(frame.Source.Path)) + ":" + strconv.Itoa(frame.Line))
		}
		text.WriteByte('\n')
	}
	return strings.TrimRight(text.String(), "\n"), nil
}

// Close ends the session. The process of an app it launched ends with it, and one it attached
// to goes on.
func (l *LLDB) Close() {
	l.access.Lock()
	launched := l.launched
	l.access.Unlock()
	l.end(launched)
}

// end ends the session, and the process with it or not.
func (l *LLDB) end(kill bool) {
	l.access.Lock()
	if l.closed {
		l.access.Unlock()
		return
	}
	l.closed = true
	run, relay, listener, libraries, adapter := l.run, l.relay, l.listener, l.libraries, l.adapter
	close(l.replaced)
	l.access.Unlock()
	adapter.Close(kill)
	if listener != nil {
		listener.Close()
	}
	if relay != nil {
		relay.Close()
	}
	if libraries != nil {
		libraries.Close()
	}
	if run == nil {
		return
	}
	run.access.Lock()
	run.lldb = nil
	run.access.Unlock()
	l.forgetReplay()
	if kill && !run.Ended() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = run.Stop(ctx)
	} else if !run.Ended() {
		run.log.add(KindState, "LLDB detached", nil)
	}
}

// LLDB answers the LLDB on a run's process.
func (r *Run) LLDB() (*LLDB, error) {
	r.access.Lock()
	l, ended := r.lldb, r.ended
	r.access.Unlock()
	switch {
	case ended:
		return nil, E.New("the process of run ", r.ID, " has ended")
	case l == nil:
		return nil, E.New("run ", r.ID, " has no LLDB on it; start it with debug_lldb")
	}
	return l, nil
}

// CommandResult is what an LLDB command answered.
type CommandResult struct {
	Command, Output string
	// Stop describes where the process came to a stop after the command let it run.
	Stop string
}

// takeConsole answers what LLDB wrote by itself since the last time.
func (l *LLDB) takeConsole() string {
	l.access.Lock()
	defer l.access.Unlock()
	text := string(l.console)
	l.console = l.console[:0]
	return strings.TrimSpace(text)
}

// Command runs LLDB commands one after another, as typed at its prompt. When one of them lets
// the process run, it is waited for to stop, up to wait for all of them; the state tells
// whether it still runs then, and the commands after that one are left out.
func (l *LLDB) Command(ctx context.Context, commands []string, wait time.Duration) (results []CommandResult, state lldb.State, err error) {
	ctx, cancel := context.WithTimeout(ctx, wait+time.Minute)
	defer cancel()
	waiting, done := context.WithTimeout(ctx, wait)
	defer done()
	for _, command := range commands {
		adapter := l.current()
		if state, _ = adapter.State(); state.Ended {
			if _, crashed := adapter.Crashed(); !crashed || !l.replacement(ctx, adapter) {
				return results, state, nil
			}
			adapter = l.current()
			state, _ = adapter.State()
		}
		if state.Running && !worksRunning(command) {
			if state = adapter.WaitStop(waiting, state.Stops); state.Running || state.Ended {
				return results, state, nil
			}
		}
		note := ""
		if names := l.unready(command); len(names) > 0 {
			if err := l.ready(ctx, names); err != nil {
				return append(results, CommandResult{Command: command, Output: "error: " + err.Error()}), state, nil
			}
			note = "\n(the Swift module " + strings.Join(names, " and ") + " was compiled first, which is done once)"
		}
		stops := state.Stops
		l.takeConsole()
		body, err := adapter.Request(ctx, "evaluate", evaluation(command))
		if err != nil {
			reason, crashed := adapter.Crashed()
			if !crashed || !l.replacement(ctx, adapter) {
				return results, state, err
			}
			state = l.State()
			if again, opaque := asAny(command, reason.Error()); opaque && ctx.Err() == nil {
				// It ended as it compiled the expression, of which nothing has run.
				retried, state, err := l.Command(ctx, []string{again}, wait)
				if err == nil && len(retried) == 1 {
					retried[0].Command = command
					retried[0].Output += "\n(LLDB cannot keep a value whose type is given as \"some …\", so it is shown as Any)"
				}
				return append(results, retried...), state, err
			}
			return append(results, CommandResult{Command: command, Output: "error: LLDB itself crashed on this command. Another LLDB has taken over, with the breakpoints there were, and the app is where it stood; do not give the command again as it is." + l.checkedHint() + "\n" + reason.Error()}), state, nil
		}
		result := CommandResult{Command: command, Output: strings.Trim(evaluated(body), "\n")}
		if !strings.HasPrefix(result.Output, "error:") {
			l.remember(command)
		}
		result.Output = strings.TrimPrefix(result.Output+note, "\n")
		var changed <-chan struct{}
		state, changed = adapter.State()
		if setsUp(command) && !strings.HasPrefix(result.Output, "error:") {
			l.access.Lock()
			l.commands = append(l.commands, command)
			l.access.Unlock()
		}
		if letsRun(command) && !strings.HasPrefix(result.Output, "error:") {
			// That the process runs may be told a moment after the command was answered.
			grace := time.NewTimer(resumeGrace)
			for !state.Running && state.Stops == stops && !state.Ended {
				select {
				case <-changed:
					state, changed = adapter.State()
					continue
				case <-grace.C:
				case <-ctx.Done():
				}
				break
			}
			grace.Stop()
		}
		if state.Running {
			state = adapter.WaitStop(waiting, stops)
		}
		if console := l.takeConsole(); console != "" {
			result.Output = strings.TrimLeft(result.Output+"\n"+console, "\n")
		}
		if state.Stop != nil && state.Stops > stops {
			result.Stop = l.Where(ctx, state)
		}
		results = append(results, result)
	}
	return results, state, nil
}

// checkedHint says what helps against crashes, where something does.
func (l *LLDB) checkedHint() string {
	if !l.tool.Checked() || runtime.GOOS == "windows" {
		// On Windows they are left out: see lldb.Toolchain.Scripts.
		return ""
	}
	return " This LLDB is Swift's build with its internal checks on (Asserts), which ends at Swift expressions the build without them compiles: Swift's installer for Windows offers both, and Swipt prefers the other."
}

// resumeGrace is how long after its command the process may take to be told running.
const resumeGrace = 2 * time.Second

// letsRun tells the commands that let the process run.
func letsRun(command string) bool {
	words := strings.Fields(command)
	if len(words) == 0 {
		return false
	}
	switch words[0] {
	case "c", "continue", "n", "next", "s", "step", "sif", "ni", "nexti", "si", "stepi", "fin", "finish":
		return true
	case "t", "th", "thread", "process", "pr", "proc":
		return len(words) > 1 && (strings.HasPrefix(words[1], "step-") || words[1] == "continue" || words[1] == "until")
	}
	return false
}

// worksRunning tells the commands that are of use while the process runs.
func worksRunning(command string) bool {
	command = strings.TrimSpace(command)
	return strings.HasPrefix(command, "process interrupt") || strings.HasPrefix(command, "process status") || strings.HasPrefix(command, "b") || command == "detach" || command == "kill"
}

// State answers where the process is.
func (l *LLDB) State() lldb.State {
	state, _ := l.current().State()
	return state
}

// Where describes a stop: why, the stack, and the source around it.
func (l *LLDB) Where(ctx context.Context, state lldb.State) string {
	if state.Stop == nil {
		return ""
	}
	text := "stopped: " + state.Stop.Why()
	if frames, err := l.stack(ctx, state.Stop.Thread, lldbStopFrames); err == nil {
		text += "\n" + frames
	}
	// The adapter leaves the thread selected that was, and the commands after this one are
	// about the thread that stopped.
	_, _ = l.current().Request(ctx, "evaluate", evaluation("thread select -t "+strconv.FormatInt(state.Stop.Thread, 10)))
	// Selecting its frame writes it with the lines around it.
	if body, err := l.current().Request(ctx, "evaluate", evaluation("frame select 0")); err == nil {
		if _, source, found := strings.Cut(evaluated(body), "\n"); found && strings.TrimSpace(source) != "" {
			text += "\n" + strings.TrimRight(source, "\n")
		}
	}
	return text
}

// evaluated is the text a request to evaluate answered.
func evaluated(body json.RawMessage) string {
	var answer struct {
		Result string `json:"result"`
	}
	_ = json.Unmarshal(body, &answer)
	return answer.Result
}

// Traffic tells how many requests went to the device, for how many of them LLDB waited, and
// how many were answered here.
func (l *LLDB) Traffic() (asked, waited, kept int64) {
	l.access.Lock()
	relay := l.relay
	l.access.Unlock()
	if relay == nil {
		return 0, 0, 0
	}
	return relay.Counts()
}

// sourceFolders keeps the folders that exist.
func sourceFolders(folders []string) []string {
	return slices.DeleteFunc(slices.Clone(folders), func(folder string) bool {
		info, err := os.Stat(folder)
		return folder == "" || err != nil || !info.IsDir()
	})
}
