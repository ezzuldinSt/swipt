package symbols

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Demangler turns the names that compilers give Swift and C++ functions back into what the source
// calls them, in the short form that crash reports have: "closure #1 in ContentView.body.getter".
// It asks the tools of a toolchain for that, and leaves a name that nothing knows as it is.
type Demangler struct {
	swift, cxx string

	access sync.Mutex
	known  map[string]string
}

// demangleWait bounds how long a tool may take for a batch of names.
const demangleWait = 20 * time.Second

// NewDemangler takes the tools from folders, the first that has one, then from PATH.
func NewDemangler(folders ...string) *Demangler {
	return &Demangler{swift: findTool("swift-demangle", folders), cxx: findTool("llvm-cxxfilt", folders, "c++filt"), known: make(map[string]string)}
}

func findTool(name string, folders []string, others ...string) string {
	for _, name := range append([]string{name}, others...) {
		file := name
		if runtime.GOOS == "windows" {
			file += ".exe"
		}
		for _, folder := range folders {
			path := filepath.Join(folder, file)
			if _, err := os.Stat(path); err == nil {
				return path
			}
		}
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return ""
}

// swiftPrefixes begin Swift's mangled names, with or without the linker's underscore.
var swiftPrefixes = []string{"$s", "$S", "$e", "_T0", "_Tt"}

func isSwiftName(name string) bool {
	for _, prefix := range swiftPrefixes {
		if strings.HasPrefix(name, prefix) || strings.HasPrefix(name, "_"+prefix) {
			return true
		}
	}
	return false
}

// isCXXName tells a name of C++, or of a block in C++, which three underscores begin.
func isCXXName(name string) bool {
	return strings.HasPrefix(strings.TrimLeft(name, "_"), "Z") && strings.HasPrefix(name, "_")
}

// Names answers what names mean, one for each.
func (d *Demangler) Names(names []string) []string {
	if d == nil {
		return names
	}
	d.access.Lock()
	defer d.access.Unlock()
	var swift, cxx []string
	asked := make(map[string]bool)
	for _, name := range names {
		if _, known := d.known[name]; known || asked[name] {
			continue
		}
		asked[name] = true
		switch {
		case isSwiftName(name):
			swift = append(swift, name)
		case isCXXName(name):
			cxx = append(cxx, name)
		}
	}
	d.ask(d.swift, []string{"-simplified", "-compact"}, swift, func(name string) string { return strings.TrimPrefix(name, "_") })
	d.ask(d.cxx, nil, cxx, func(name string) string {
		// The linker puts an underscore before the one that C++ has.
		if strings.HasPrefix(name, "__Z") {
			return name[1:]
		}
		return name
	})
	out := make([]string, len(names))
	for index, name := range names {
		out[index] = name
		if known, is := d.known[name]; is {
			out[index] = known
		}
	}
	return out
}

// ask gives a tool names, one on a line, which it answers in the same way.
func (d *Demangler) ask(tool string, arguments, names []string, spell func(string) string) {
	if tool == "" || len(names) == 0 {
		return
	}
	var in bytes.Buffer
	for _, name := range names {
		if strings.ContainsAny(name, "\r\n") {
			return
		}
		in.WriteString(spell(name) + "\n")
	}
	ctx, cancel := context.WithTimeout(context.Background(), demangleWait)
	defer cancel()
	command := exec.CommandContext(ctx, tool, arguments...)
	command.Stdin = &in
	hideWindow(command)
	out, err := command.Output()
	if err != nil {
		return
	}
	var answers []string
	lines := bufio.NewScanner(bytes.NewReader(out))
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		answers = append(answers, strings.TrimRight(lines.Text(), "\r"))
	}
	if len(answers) != len(names) {
		return
	}
	for index, name := range names {
		if answer := answers[index]; answer != "" && answer != spell(name) {
			d.known[name] = answer
		} else {
			d.known[name] = name
		}
	}
}
