package crashreports

import (
	"regexp"
	"strconv"
	"strings"
)

// A report of what a process used too much of, the CPU or the disk, or of why the device hung, is
// text as spindump writes it. The device leaves its frames without names:
//
//	29  ??? (libdispatch.dylib + 87728) [0x1bb5666b0]
//
// and names the binaries, with their UUIDs, below each process.
var (
	sampledFrame = regexp.MustCompile(`^(\s*\*?\s*\d+\s+)\?\?\? \((.+) \+ (\d+)\)( \[0x[0-9a-f]+\].*)$`)
	sampledImage = regexp.MustCompile(`^\s+\*?0x[0-9a-f]+ -\s+(?:0x[0-9a-f]+|\?\?\?)\s+(.+?)\s+<([0-9A-Fa-f-]{36})>`)
)

// nameSamples names the frames of such a text, and answers how many it named of how many had no name.
func nameSamples(text string, names Names) (named string, count, unnamed int) {
	lines := strings.Split(text, "\n")
	images := make(map[string]string)
	for _, line := range lines {
		if found := sampledImage.FindStringSubmatch(line); found != nil {
			// A program is listed by its identifier and version, and called by its name in frames.
			name := found[1]
			images[name] = found[2]
			images["<"+found[2]+">"] = found[2]
			if path := line[strings.LastIndex(line, "/")+1:]; path != line && path != "" {
				if _, taken := images[path]; !taken {
					images[path] = found[2]
				}
			}
		}
	}
	type frame struct {
		line           int
		before, behind string
		image          string
		offset         uint64
		places         []Place
	}
	var frames []*frame
	indent := func(line string) int { return len(line) - len(strings.TrimLeft(line, " *")) }
	for index, line := range lines {
		found := sampledFrame.FindStringSubmatch(line)
		if found == nil {
			continue
		}
		unnamed++
		offset, err := strconv.ParseUint(found[3], 10, 64)
		if err != nil {
			continue
		}
		// The innermost function was at its address, and each around it had called from before its.
		returns := false
		if index+1 < len(lines) && strings.Contains(lines[index+1], " [0x") {
			returns = indent(lines[index+1]) >= indent(line)
			if indent(line) > 2 {
				returns = indent(lines[index+1]) > indent(line)
			}
		}
		places := names.at(images[found[2]], offset, returns)
		if len(places) == 0 {
			names.lacks(images[found[2]], offset)
			continue
		}
		frames = append(frames, &frame{line: index, before: found[1], behind: found[4], image: found[2], offset: offset, places: places})
	}
	var all []*Place
	for _, one := range frames {
		for index := range one.places {
			all = append(all, &one.places[index])
		}
	}
	names.demangle(all)
	for _, one := range frames {
		var out strings.Builder
		for index, place := range one.places {
			if index > 0 {
				out.WriteString("\n")
			}
			out.WriteString(one.before + place.Function)
			if !place.Inlined {
				out.WriteString(" + " + strconv.FormatUint(place.Offset, 10))
			}
			out.WriteString(" (")
			if place.File != "" {
				out.WriteString(baseName(place.File) + ":" + strconv.Itoa(place.Line) + " in ")
			}
			out.WriteString(one.image + " + " + strconv.FormatUint(one.offset, 10) + ")" + one.behind)
			if place.Inlined {
				out.WriteString(" [inlined]")
			}
		}
		lines[one.line] = out.String()
		count++
	}
	return strings.Join(lines, "\n"), count, unnamed
}

func baseName(file string) string {
	file = strings.ReplaceAll(file, `\`, "/")
	return file[strings.LastIndex(file, "/")+1:]
}
