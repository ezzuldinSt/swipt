package crashreports

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// ReadableFile writes a report that need not come from the device: a .ips file, a crash in the text
// that Apple used before (.crash, which TestFlight, App Store Connect and other tools still give out),
// or what MetricKit gives an app, as JSON. Its frames are named as those of the device's reports.
func ReadableFile(data []byte, options ReadOptions) (string, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return "", E.New("crashreports: the file is empty")
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		if head, body, err := splitReport(trimmed); err == nil && head.BugType != "" && len(bytes.TrimSpace(body)) > 0 {
			return Readable(trimmed, options)
		}
		var value any
		decoder := json.NewDecoder(bytes.NewReader(trimmed))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			return "", E.Cause(err, "crashreports: read the file as JSON")
		}
		if text, found := metricText(value, options); found {
			return text, nil
		}
		if object, _ := value.(map[string]any); object["threads"] != nil {
			// The body of a report, whose header line was lost.
			return Readable(append([]byte(`{"bug_type":"`+KindCrash+`"}`+"\n"), trimmed...), options)
		}
		return "", E.New("crashreports: the file is JSON, but no crash report and not of MetricKit")
	}
	if crash := parseText(string(trimmed)); crash != nil {
		return crash.text(options), nil
	}
	return "", E.New("crashreports: this is no crash report: a .ips file, a .crash file with its list of binaries, or MetricKit's JSON is needed")
}

var (
	// textImage is a line of the list of binaries, textFrame one of a stack.
	textImage = regexp.MustCompile(`^\s*(0x[0-9a-fA-F]+) -\s+(0x[0-9a-fA-F]+)\s+\+?(.+?)\s+(?:(\S+)\s+)?<([0-9A-Fa-f-]{32,36})>\s*(.*)$`)
	textFrame = regexp.MustCompile(`^(\d+)\s+(\S.*?)\s+(0x[0-9a-fA-F]+) (.*)$`)
	// textNamed is the rest of a frame that has a name already, textBare that of one that has none.
	textNamed = regexp.MustCompile(`^(.*?) \+ (\d+)(?: \((.+?):(\d+)\))?( \[inlined\])?$`)
	textBare  = regexp.MustCompile(`^(?:.* )?0x[0-9a-fA-F]+$`)
	// textStack begins a stack, and textAddresses is one of nothing but addresses.
	textStack     = regexp.MustCompile(`^(?:Thread (\d+)(?: Crashed)?(?: [Hh]ighlighted)?:|Last Exception Backtrace:)`)
	textAddresses = regexp.MustCompile(`^\((0x[0-9a-fA-F]+(?:\s+0x[0-9a-fA-F]+)*)\)$`)
	textException = regexp.MustCompile(`^(\S+)(?: \((SIG\w+)\))?(.*)$`)
	textEnd       = regexp.MustCompile(`^(?:Namespace )?(\w+),?(?: Code)? (0x[0-9a-fA-F]+|\d+)`)
	textBy        = regexp.MustCompile(`^(.*?) \[(\d+)\]$`)
)

// textCrash is a crash that was read from its text, whose lines are kept.
type textCrash struct {
	Crash
	lines  []string
	stacks []textFrames
}

// textFrames is a stack: which lines it takes up.
type textFrames struct {
	from, to int
	frames   []CrashFrame
	// width is that of the frames' numbers.
	width int
}

func parseText(text string) *textCrash {
	c := &textCrash{lines: strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")}
	for _, line := range c.lines {
		if of := textImage.FindStringSubmatch(line); of != nil {
			base, _ := strconv.ParseUint(of[1], 0, 64)
			last, _ := strconv.ParseUint(of[2], 0, 64)
			digits := strings.ToUpper(strings.ReplaceAll(of[5], "-", ""))
			if len(digits) != 32 || last < base {
				continue
			}
			uuid := digits[:8] + "-" + digits[8:12] + "-" + digits[12:16] + "-" + digits[16:20] + "-" + digits[20:]
			if strings.Trim(digits, "0") == "" {
				// It stands for all that is in no binary.
				continue
			}
			c.Images = append(c.Images, CrashImage{Name: of[3], Path: of[6], UUID: uuid, Base: base, Size: last - base + 1, Arch: of[4], Source: "P"})
		}
	}
	if len(c.Images) == 0 {
		return nil
	}
	triggered := -1
	for index := 0; index < len(c.lines); index++ {
		line := strings.TrimSpace(c.lines[index])
		name, value, _ := strings.Cut(line, ":")
		value = strings.TrimSpace(value)
		switch name {
		case "Process":
			c.Process, _, _ = strings.Cut(value, " [")
		case "Exception Type":
			if of := textException.FindStringSubmatch(value); of != nil {
				c.Exception.Type, c.Exception.Signal = of[1], of[2]
			}
		case "Exception Subtype":
			c.Exception.Subtype = value
		case "Termination Reason":
			if of := textEnd.FindStringSubmatch(value); of != nil {
				c.Termination.Namespace = of[1]
				c.Termination.Code, _ = strconv.ParseUint(of[2], 0, 64)
			}
		case "Terminating Process":
			c.Termination.ByProcess = value
			if of := textBy.FindStringSubmatch(value); of != nil {
				c.Termination.ByProcess = of[1]
				c.Termination.ByPID, _ = strconv.Atoi(of[2])
			}
		case "Triggered by Thread", "Crashed Thread":
			number, _, _ := strings.Cut(value, " ")
			if at, err := strconv.Atoi(number); err == nil {
				triggered = at
			}
		case "VM Region Info":
			c.Region = value
			for at := index + 1; at < len(c.lines) && strings.TrimSpace(c.lines[at]) != ""; at++ {
				c.Region += "\n" + c.lines[at]
			}
		case "Application Specific Information":
			var said []string
			for at := index + 1; at < len(c.lines) && strings.TrimSpace(c.lines[at]) != ""; at++ {
				said = append(said, c.lines[at])
			}
			if len(said) > 0 {
				c.Information = map[string][]string{"": said}
			}
		}
		of := textStack.FindStringSubmatch(line)
		if of == nil {
			continue
		}
		stack := c.stackAt(index + 1)
		if len(stack.frames) == 0 {
			continue
		}
		c.stacks = append(c.stacks, stack)
		index = stack.to - 1
		if of[1] == "" {
			c.LastException = stack.frames
			continue
		}
		number, _ := strconv.Atoi(of[1])
		c.Threads = append(c.Threads, CrashThread{ID: int64(number), Triggered: strings.Contains(of[0], " Crashed") || number == triggered, Frames: stack.frames})
	}
	if len(c.stacks) == 0 {
		return nil
	}
	return c
}

// stackAt reads the stack that begins at a line.
func (c *textCrash) stackAt(from int) textFrames {
	stack := textFrames{from: from, to: from, width: 4}
	for ; stack.to < len(c.lines); stack.to++ {
		line := strings.TrimSpace(c.lines[stack.to])
		if of := textAddresses.FindStringSubmatch(line); of != nil && len(stack.frames) == 0 {
			for text := range strings.FieldsSeq(of[1]) {
				address, _ := strconv.ParseUint(text, 0, 64)
				stack.frames = append(stack.frames, c.frameAt(address, ""))
			}
			stack.to++
			break
		}
		of := textFrame.FindStringSubmatch(line)
		if of == nil {
			break
		}
		if len(stack.frames) == 0 {
			stack.width = max(stack.width, strings.Index(line, of[2]))
		}
		address, _ := strconv.ParseUint(of[3], 0, 64)
		frame := c.frameAt(address, strings.TrimSpace(of[2]))
		if named := textNamed.FindStringSubmatch(of[4]); named != nil && !textBare.MatchString(named[1]) {
			frame.Symbol = named[1]
			frame.SymbolLocation, _ = strconv.ParseUint(named[2], 10, 64)
			frame.File, frame.Inlined = named[3], named[5] != ""
			frame.Line, _ = strconv.Atoi(named[4])
		}
		stack.frames = append(stack.frames, frame)
	}
	return stack
}

// frameAt is the frame of an address. The name of its binary is only of use if the list leaves that out.
func (c *textCrash) frameAt(address uint64, name string) CrashFrame {
	for index, image := range c.Images {
		if address >= image.Base && address-image.Base < image.Size {
			return CrashFrame{Image: index, Offset: address - image.Base}
		}
	}
	if name == "" || name == "???" {
		// In no binary there is only the address.
		return CrashFrame{Image: -1, Offset: address}
	}
	c.Images = append(c.Images, CrashImage{Name: name})
	return CrashFrame{Image: len(c.Images) - 1, Offset: address}
}

func (c *textCrash) text(options ReadOptions) string {
	var stacks [][]CrashFrame
	for _, stack := range c.stacks {
		stacks = append(stacks, stack.frames)
	}
	named := c.frames(options.Names, stacks...)
	var out strings.Builder
	for line := range strings.Lines(c.preface(options)) {
		// A text that Swipt has saved has it already.
		if !slices.Contains(c.lines, strings.TrimSpace(line)) {
			out.WriteString(line)
		}
	}
	at := 0
	short := options.Short
	for index, stack := range c.stacks {
		out.WriteString(strings.Join(c.lines[at:stack.from], "\n") + "\n")
		for _, frame := range named[index] {
			if frame.Address == 0 {
				frame.Address = frame.ImageOffset
			}
			fmt.Fprintf(&out, "%-*d%s\n", stack.width, frame.index, frame.Text())
		}
		at = stack.to
		if crashed := c.crashed(); short && crashed >= 0 && slices.Equal(stack.frames, c.Threads[crashed].Frames) {
			return out.String()
		}
	}
	if short {
		return out.String()
	}
	out.WriteString(strings.Join(c.lines[at:], "\n") + "\n")
	return out.String()
}
