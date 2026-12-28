package lldb

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	E "github.com/sagernet/sing/common/exceptions"
)

// An SDK holds Swift's modules as text, and whoever uses one compiles it first. LLDB does so
// in the middle of an expression, for each of them again, with a compiler of its own whose
// checks give up on what the toolchain's accepts, and it ends with them. Compiled ahead by
// the toolchain, they are read in no time.

// firstModules are the modules every Swift expression needs; the first of them is the
// standard library, without which there is none.
var firstModules = []string{"Swift", "SwiftOnoneSupport", "_Concurrency", "_StringProcessing", "_Builtin_float", "Darwin", "ObjectiveC"}

// moreModules are the ones apps use most, each after what it uses itself.
var moreModules = []string{"Synchronization", "Observation", "System", "CoreFoundation", "Dispatch", "Combine", "Foundation", "os", "CoreGraphics", "CoreTransferable", "UniformTypeIdentifiers", "DeveloperToolsSupport", "UIKit", "SwiftUICore", "SwiftUI", "SwiftData"}

const (
	moduleWait = 3 * time.Minute
	// failedModule marks a module that does not compile, so that it is not tried each time.
	failedModule = ".failed"
)

// Modules are an SDK's Swift modules, compiled into a folder of ours.
type Modules struct {
	// Folder is what LLDB looks for modules in.
	Folder string
	// Notes is the folder of the notes on C modules that the SDK lacks, or empty: LLDB's own
	// compiler is told of it with ClangFlags.
	Notes string

	// overlay is a file that lays the notes over the SDK.
	overlay string

	compiler string
	tool     Toolchain
	sdk      string
	version  string
}

// OpenModules answers the compiled modules of an SDK, which are kept in a folder of their own
// within the one given for each toolchain and SDK.
func OpenModules(tool Toolchain, sdk, folder string) (*Modules, error) {
	if !tool.Swift {
		return nil, E.New("the LLDB found has no Swift compiler")
	}
	compiler := filepath.Join(filepath.Dir(tool.Adapter), "swiftc")
	if runtime.GOOS == "windows" {
		compiler += ".exe"
	}
	settings, err := os.ReadFile(filepath.Join(sdk, "SDKSettings.json"))
	if err != nil {
		return nil, E.Cause(err, "read the iOS SDK in ", sdk)
	}
	hash := sha256.New()
	hash.Write(settings)
	for _, part := range []string{tool.Adapter, sdk} {
		hash.Write([]byte{0})
		hash.Write([]byte(part))
	}
	if info, err := os.Stat(compiler); err == nil {
		// Another compiler at the same place cannot read what this one makes.
		hash.Write([]byte(info.ModTime().String()))
	}
	hash.Write([]byte(modulesFormat))
	m := &Modules{Folder: filepath.Join(folder, hex.EncodeToString(hash.Sum(nil)[:8])), compiler: compiler, tool: tool, sdk: sdk, version: "16.0"}
	if err = m.writeNotes(); err != nil {
		return nil, E.Cause(err, "write the notes the iOS SDK lacks")
	}
	return m, nil
}

// modulesFormat changes when modules are compiled another way than before, for all of them to
// be compiled again.
const modulesFormat = "4"

// ClangFlags are the flags LLDB's compiler needs to read the modules, or empty.
func (m *Modules) ClangFlags() string {
	if m.Notes == "" {
		return ""
	}
	return `-iapinotes-modules '` + filepath.ToSlash(m.Notes) + `'`
}

// writeNotes writes the notes on Dispatch and os and a file that lays them beside the SDK's
// headers. They tell what a C interface is called in Swift, DispatchQueue for one, and come
// with Apple's own Swift toolchain only: without them neither Dispatch compiles nor what uses
// it, Foundation first.
func (m *Modules) writeNotes() error {
	type entry struct {
		Type     string  `json:"type"`
		Name     string  `json:"name"`
		Contents []entry `json:"contents,omitempty"`
		External string  `json:"external-contents,omitempty"`
	}
	notes := filepath.Join(m.Folder, "notes")
	var roots []entry
	// They are looked for beside the module map that names the module.
	for name, folder := range map[string]string{"Dispatch": "dispatch", "os": ""} {
		file := name + ".apinotes"
		beside := filepath.Join(m.sdk, "usr", "include", folder)
		if _, err := os.Stat(filepath.Join(filepath.Dir(m.compiler), "..", "lib", "swift", "apinotes", file)); err == nil {
			continue
		}
		if _, err := os.Stat(beside); err != nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(beside, file)); err == nil {
			continue
		}
		content, err := apiNotes.ReadFile("apinotes/" + file)
		if err != nil {
			return err
		}
		if err = os.MkdirAll(notes, 0o755); err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(notes, file), content, 0o644); err != nil {
			return err
		}
		roots = append(roots, entry{Type: "directory", Name: filepath.ToSlash(beside), Contents: []entry{{Type: "file", Name: file, External: filepath.ToSlash(filepath.Join(notes, file))}}})
	}
	if len(roots) == 0 {
		return nil
	}
	content, err := json.Marshal(map[string]any{"version": 0, "case-sensitive": false, "roots": roots})
	if err != nil {
		return err
	}
	m.Notes, m.overlay = notes, filepath.Join(notes, "overlay.yaml")
	return os.WriteFile(m.overlay, content, 0o644)
}

//go:embed apinotes/*.apinotes
var apiNotes embed.FS

// PrepareFirst compiles what every expression needs, unless it is there: some ten seconds,
// once for each toolchain and SDK.
func (m *Modules) PrepareFirst(ctx context.Context) error {
	for _, name := range firstModules {
		if err := m.Prepare(ctx, name); err != nil && name == firstModules[0] {
			return err
		}
	}
	return nil
}

// PrepareMore compiles the modules apps use most: minutes for a whole SDK.
func (m *Modules) PrepareMore(ctx context.Context) {
	for _, name := range moreModules {
		if ctx.Err() != nil {
			return
		}
		_ = m.Prepare(ctx, name)
	}
}

// interfaces are the files a module's text is in, by the architectures an app's process may
// have.
func (m *Modules) interfaces(name string) map[string]string {
	found := make(map[string]string)
	for _, folder := range []string{filepath.Join(m.sdk, "usr", "lib", "swift"), filepath.Join(m.sdk, "System", "Library", "Frameworks", name+".framework", "Modules")} {
		for _, architecture := range []string{"arm64", "arm64e"} {
			file := filepath.Join(folder, name+".swiftmodule", architecture+"-apple-ios.swiftinterface")
			if _, err := os.Stat(file); err == nil && found[architecture] == "" {
				found[architecture] = file
			}
		}
	}
	return found
}

// Pending tells whether a module of the SDK is not compiled yet, and is not known to be one
// that does not compile.
func (m *Modules) Pending(name string) bool {
	interfaces := m.interfaces(name)
	for architecture := range interfaces {
		if _, err := os.Stat(filepath.Join(m.Folder, name+".swiftmodule", architecture+"-apple-ios.swiftmodule"+failedModule)); err == nil {
			return false
		}
	}
	return len(interfaces) > 0 && !m.has(name, interfaces)
}

// Prepare compiles a module after the ones it uses, or waits for one that is being compiled.
func (m *Modules) Prepare(ctx context.Context, name string) error {
	return m.prepareAll(ctx, name, make(map[string]bool))
}

// prepareAll compiles a module after the ones it uses: LLDB does not look for those where the
// compiler keeps what it had to compile on the way.
func (m *Modules) prepareAll(ctx context.Context, name string, met map[string]bool) error {
	met[name] = true
	interfaces := m.interfaces(name)
	if len(interfaces) == 0 {
		return E.New("the SDK has no Swift module ", name)
	}
	if m.has(name, interfaces) {
		return nil
	}
	for _, used := range importsOf(interfaces) {
		if !met[used] && len(m.interfaces(used)) > 0 {
			// What cannot be compiled may not be needed for what the module's users use.
			_ = m.prepareAll(ctx, used, met)
		}
	}
	var failure error
	for architecture, file := range interfaces {
		if err := m.compile(ctx, name, architecture, file); err != nil {
			failure = err
		}
	}
	for _, used := range m.cached() {
		if !met[used] {
			_ = m.prepareAll(ctx, used, met)
		}
	}
	return failure
}

// cached are the modules the compiler had to compile on the way: ones that come with a C
// module a header includes, which no text names.
func (m *Modules) cached() []string {
	files, _ := filepath.Glob(filepath.Join(m.Folder, "cache", "*.swiftmodule"))
	var names []string
	for _, file := range files {
		// The name, and a hash of how it was compiled.
		name := strings.TrimSuffix(filepath.Base(file), ".swiftmodule")
		if end := strings.LastIndexByte(name, '-'); end > 0 && !slices.Contains(names, name[:end]) {
			names = append(names, name[:end])
		}
	}
	return names
}

// has tells whether a module is compiled for each architecture it comes for.
func (m *Modules) has(name string, interfaces map[string]string) bool {
	for architecture := range interfaces {
		if _, err := os.Stat(filepath.Join(m.Folder, name+".swiftmodule", architecture+"-apple-ios.swiftmodule")); err != nil {
			return false
		}
	}
	return true
}

// importsOf are the modules a module's text says it uses.
func importsOf(interfaces map[string]string) []string {
	var names []string
	for _, file := range interfaces {
		text, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for line := range strings.Lines(string(text)) {
			// Attributes come before it, such as @_exported.
			before, name, isImport := strings.Cut(strings.TrimSpace(line), "import ")
			if !isImport || before != "" && !strings.HasPrefix(before, "@") {
				if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "//") && !strings.HasPrefix(line, "#") {
					break
				}
				continue
			}
			name, _, _ = strings.Cut(strings.TrimSpace(name), ".")
			if name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// An SDK's text of a module holds the code its users compile into their own, as SwiftUI's does
// what puts views together. A newer compiler may refuse some of it, a line of the thousands:
// that function is left without its code then, and only when that does not do are all.

// moduleRepairs is how many functions of a module are left without their code before all are.
const moduleRepairs = 12

// withoutBodies has the compiler pass over all code of a module's text.
func withoutBodies(text string) (string, bool) {
	const flags = "// swift-module-flags: "
	if !strings.Contains(text, flags) {
		return "", false
	}
	return strings.Replace(text, flags, flags+"-experimental-skip-all-function-bodies ", 1), true
}

// refusedLine finds the line of a module's text a compiler complains of.
func refusedLine(complaints, file string) int {
	for line := range strings.Lines(complaints) {
		_, after, found := strings.Cut(line, filepath.Base(file)+":")
		number, rest, _ := strings.Cut(after, ":")
		if at, err := strconv.Atoi(number); found && err == nil && at > 1 && strings.Contains(rest, "error:") {
			return at
		}
	}
	return 0
}

// inClientOnly marks a function that is in no library: its users have the code of it.
const inClientOnly = "@_alwaysEmitIntoClient"

// withoutBody takes the code out of the function a line of a module's text is in, by the
// braces around it. The library's own function is called then, and where the library has none
// a call ends the process.
func withoutBody(text string, line int) (string, bool) {
	at := 0
	for range line - 1 {
		next := strings.IndexByte(text[at:], '\n')
		if next < 0 {
			return "", false
		}
		at += next + 1
	}
	for depth := 0; at > 0; {
		at--
		switch text[at] {
		case '}':
			depth++
		case '{':
			if depth > 0 {
				depth--
				continue
			}
			begin := strings.LastIndexByte(text[:at], '\n') + 1
			if !opensFunction(text[begin:at]) {
				continue
			}
			end := at + 1
			for open := 1; open > 0; end++ {
				if end >= len(text) {
					return "", false
				}
				switch text[end] {
				case '{':
					open++
				case '}':
					open--
				}
			}
			if clientOnly(text, begin, at) {
				return text[:at] + "{ Swift.fatalError() }" + text[end:], true
			}
			return strings.TrimRight(text[:at], " ") + text[end:], true
		}
	}
	return "", false
}

// clientOnly tells whether the function declared before a brace is in no library: by its own
// attributes, or for an accessor by the ones of its property.
func clientOnly(text string, begin, brace int) bool {
	if declaration := text[begin:brace]; strings.Contains(declaration, inClientOnly) || strings.Contains(declaration, "func ") || strings.Contains(declaration, "init") {
		return strings.Contains(declaration, inClientOnly)
	}
	depth := 0
	for at := begin - 1; at >= 0; at-- {
		switch text[at] {
		case '}':
			depth++
		case '{':
			if depth == 0 {
				return strings.Contains(text[strings.LastIndexByte(text[:at], '\n')+1:at], inClientOnly)
			}
			depth--
		}
	}
	return false
}

// opensFunction tells whether what stands before a brace makes it the start of a function's
// code: its declaration, or an accessor of a property.
func opensFunction(before string) bool {
	for word := range strings.FieldsFuncSeq(before, func(letter rune) bool { return !unicode.IsLetter(letter) && letter != '_' }) {
		switch word {
		case "func", "init", "get", "set", "deinit", "_modify", "_read", "modify", "read", "unsafeAddress", "unsafeMutableAddress":
			return true
		case "struct", "class", "enum", "extension", "protocol", "actor":
			return false
		}
	}
	return false
}

// compiling holds a lock for each file being compiled: sessions share the modules.
var compiling sync.Map

func lockModule(output string) (unlock func()) {
	lock, _ := compiling.LoadOrStore(output, new(sync.Mutex))
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	return mutex.Unlock
}

func (m *Modules) compile(ctx context.Context, name, architecture, file string) error {
	folder := filepath.Join(m.Folder, name+".swiftmodule")
	output := filepath.Join(folder, architecture+"-apple-ios.swiftmodule")
	defer lockModule(output)()
	if _, err := os.Stat(output); err == nil {
		return nil
	}
	if message, err := os.ReadFile(output + failedModule); err == nil {
		return E.New("the Swift module ", name, " does not compile: ", string(message))
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, moduleWait)
	defer cancel()
	// Made beside and moved into place: one cut short would stop every expression.
	partial, err := os.CreateTemp(folder, architecture+"-*.partial")
	if err != nil {
		return err
	}
	partial.Close()
	defer os.Remove(partial.Name())
	arguments := []string{
		"-frontend", "-compile-module-from-interface", "-target", architecture + "-apple-ios" + m.version, "-sdk", m.sdk,
		// What is compiled already is used by what comes after it.
		"-I", m.Folder, "-module-cache-path", filepath.Join(m.Folder, "cache"), "-module-name", name, "-o", partial.Name(),
	}
	if m.overlay != "" {
		arguments = append(arguments, "-vfsoverlay", m.overlay)
	}
	if name == firstModules[0] {
		arguments = append(arguments, "-parse-stdlib")
	}
	compile := func(file string) ([]byte, error) {
		command := exec.CommandContext(ctx, m.compiler, append(slices.Clone(arguments), file)...)
		command.Env = m.tool.environment(os.Environ())
		hideWindow(command)
		return command.CombinedOutput()
	}
	complaints, err := compile(file)
	if err != nil && ctx.Err() == nil && name != firstModules[0] {
		if m.repair(name, file, string(complaints), compile) == nil {
			err = nil
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		message := firstError(string(complaints))
		if message == "" {
			message = err.Error()
		}
		_ = os.WriteFile(output+failedModule, []byte(message), 0o644)
		return E.New("the Swift module ", name, " does not compile: ", message)
	}
	return os.Rename(partial.Name(), output)
}

// repair compiles a module whose text the compiler refused, without the code it refuses.
func (m *Modules) repair(name, file, complaints string, compile func(file string) ([]byte, error)) error {
	content, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	folder, err := os.MkdirTemp(m.Folder, name+"-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(folder)
	copied := filepath.Join(folder, name+".swiftinterface")
	attempt := func(text string) error {
		if err := os.WriteFile(copied, []byte(text), 0o644); err != nil {
			return err
		}
		output, err := compile(copied)
		complaints = string(output)
		return err
	}
	text := string(content)
	at := refusedLine(complaints, file)
	for range moduleRepairs {
		repaired, found := withoutBody(text, at)
		if at == 0 || !found {
			break
		}
		text = repaired
		if err = attempt(text); err == nil {
			return nil
		}
		at = refusedLine(complaints, copied)
	}
	bare, known := withoutBodies(string(content))
	if !known {
		return E.New("the module's text names no flags")
	}
	return attempt(bare)
}

// firstError is the first line of a compiler's complaints that says what is wrong.
func firstError(text string) string {
	lines := strings.Split(text, "\n")
	index := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, "error:") })
	if index < 0 {
		return ""
	}
	_, message, _ := strings.Cut(lines[index], "error:")
	return strings.TrimSpace(message)
}
