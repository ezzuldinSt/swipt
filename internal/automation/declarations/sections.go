package declarations

import (
	"regexp"
	"slices"
	"strings"
)

// A section is a part of the declarations that reads on its own: the globals at the top, a
// module, or the web-standard globals at the end.
type section struct {
	name string
	text string
}

const (
	sectionGlobals = "globals"
	sectionWeb     = "web"
)

var sectionStart = regexp.MustCompile(`(?m)^declare (?:module "([^"]+)"|namespace Web) \{$`)

var sections = func() []section {
	starts := sectionStart.FindAllStringSubmatchIndex(TypeScript, -1)
	if len(starts) == 0 {
		return []section{{name: sectionGlobals, text: TypeScript}}
	}
	parts := []section{{name: sectionGlobals, text: TypeScript[:starts[0][0]]}}
	for index, start := range starts {
		end := len(TypeScript)
		name := sectionWeb
		if start[2] >= 0 {
			name = TypeScript[start[2]:start[3]]
		}
		// The web namespace is followed by the globals it types, to the end of the file.
		if name != sectionWeb && index+1 < len(starts) {
			end = starts[index+1][0]
		}
		parts = append(parts, section{name: name, text: TypeScript[start[0]:end]})
		if name == sectionWeb {
			break
		}
	}
	return parts
}()

// sectionAliases are the short names a section answers to besides its own.
var sectionAliases = map[string][]string{
	"api":    {"@swipt/api"},
	"sqlite": {"expo-sqlite", "expo-sqlite/kv-store", "expo-sqlite/localStorage/install"},
}

// core is what a script that drives the device reads: the globals, the shared types, and the
// modules that look at the screen and act on it.
var core = []string{sectionGlobals, "@swipt/api", "@swipt/api/file-system", "@swipt/api/accessibility", "@swipt/api/input", "@swipt/api/device", "@swipt/api/screen", "@swipt/api/image"}

// Sections lists the names Select takes, in the order of the declarations.
func Sections() []string {
	names := make([]string, len(sections))
	for index, part := range sections {
		names[index] = shortName(part.name)
	}
	return names
}

func shortName(name string) string {
	if short, found := strings.CutPrefix(name, "@swipt/api/"); found {
		return short
	}
	if name == "@swipt/api" {
		return "api"
	}
	return name
}

// resolve answers the sections a name stands for: a section's own name, a module without its
// "@swipt/api/" prefix, or an alias.
func resolve(name string) []string {
	if names, found := sectionAliases[name]; found {
		return names
	}
	for _, part := range sections {
		if part.name == name || part.name == "@swipt/api/"+name {
			return []string{part.name}
		}
	}
	return nil
}

// Select answers the declarations of the sections named, in the order of the file, and the
// names it does not know. With no names it answers the core: what a script that drives the
// device needs, a third of the whole. A note at the end lists the sections left out.
func Select(names []string) (string, []string) {
	wanted := core
	var unknown []string
	if len(names) > 0 {
		wanted = nil
		for _, name := range names {
			resolved := resolve(strings.TrimSpace(name))
			if resolved == nil {
				unknown = append(unknown, name)
				continue
			}
			wanted = append(wanted, resolved...)
		}
	}
	var text strings.Builder
	var omitted []string
	for _, part := range sections {
		if slices.Contains(wanted, part.name) {
			text.WriteString(part.text)
			continue
		}
		if short := shortName(part.name); !slices.Contains(omitted, short) {
			omitted = append(omitted, short)
		}
	}
	if len(omitted) > 0 {
		if text.Len() > 0 && !strings.HasSuffix(text.String(), "\n\n") {
			text.WriteString("\n")
		}
		text.WriteString("// Left out: " + strings.Join(omitted, ", ") + ". Name them in modules, or set all, to read them.\n")
	}
	return text.String(), unknown
}
