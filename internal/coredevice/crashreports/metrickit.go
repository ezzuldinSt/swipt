package crashreports

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MetricKit gives an app its own crashes, hangs and the like. A payload of MXMetricManager is
//
//	{"crashDiagnostics": [{"version": "1.0.0", "callStackTree": {"callStacks": [{"threadAttributed": true,
//	  "callStackRootFrames": [{"binaryName", "binaryUUID", "address", "offsetIntoBinaryTextSegment",
//	  "sampleCount", "subFrames": […]}]}]}, "diagnosticMetaData": {…}}], "hangDiagnostics": […],
//	  "timeStampBegin": "2026-05-04 03:02:01", …}
//
// and a report of MetricManager, which came with iOS 27, is encoded as
//
//	{"version": "2.0.0", "crashDiagnostic": {"callStackTree": {"binaryInfo": [{"uuid", "name"}],
//	  "callStackThreads": [{"threadAttributed": true, "rootFrames": [{"binaryUUID", …}]}]}, "signal": 6, …},
//	  "environment": {"pid": 77, "osVersion": {…}, …}, "timeRange": {"begin": 799952400, "end": …}}
//
// Both forms are as MetricKit itself writes and reads them on iOS 27.0.1, which
// TestDeviceSimulatedDiagnostics has it do. They are found wherever they are in the JSON, as an app may put them into its own.

// metricDiagnostic is one thing that was told of.
type metricDiagnostic struct {
	kind  string
	about map[string]any
	tree  map[string]any
}

// metricKinds are the keys that tell what is told of.
var metricKinds = map[string]string{
	"crashDiagnostics": "Crash", "crashDiagnostic": "Crash",
	"hangDiagnostics": "Hang", "hangDiagnostic": "Hang",
	"cpuExceptionDiagnostics": "Too much use of the processor", "cpuExceptionDiagnostic": "Too much use of the processor",
	"diskWriteExceptionDiagnostics": "Too much written to the disk", "diskWriteExceptionDiagnostic": "Too much written to the disk",
	"appLaunchDiagnostics": "Slow launch", "appLaunchDiagnostic": "Slow launch",
	"memoryExceptionDiagnostics": "Too much memory", "memoryExceptionDiagnostic": "Too much memory",
}

func metricText(value any, options ReadOptions) (string, bool) {
	var found []metricDiagnostic
	var times []string
	findMetrics(value, "", nil, &found, &times)
	if len(found) == 0 {
		return "", false
	}
	var out strings.Builder
	out.WriteString("MetricKit's diagnostics: " + strconv.Itoa(len(found)) + "\n")
	for _, line := range times {
		out.WriteString(line + "\n")
	}
	chosen := make([]int, 0, len(found))
	for index, diagnostic := range found {
		if options.Process == "" || metricValue(diagnostic.about["pid"]) == options.Process {
			chosen = append(chosen, index)
		}
	}
	if len(chosen) == 0 {
		out.WriteString("None of them is of process " + options.Process + ".\n")
	}
	if left := len(chosen) - metricShort; options.Short && left > 0 {
		// The newest come last.
		fmt.Fprintf(&out, "Only the last %d are written out here; the others are of", metricShort)
		counts := make(map[string]int)
		for _, index := range chosen[:left] {
			counts[found[index].kind]++
		}
		for index, kind := range slices.Sorted(maps.Keys(counts)) {
			if index > 0 {
				out.WriteString(",")
			}
			fmt.Fprintf(&out, " %s (%d)", kind, counts[kind])
		}
		out.WriteString("\n")
		chosen = chosen[left:]
	}
	for _, index := range chosen {
		fmt.Fprintf(&out, "\n—— %d. %s\n", index+1, found[index].kind)
		found[index].write(&out, options)
	}
	return out.String(), true
}

// metricShort is how many diagnostics are written out in short.
const metricShort = 6

// findMetrics finds the diagnostics in a value. beside is what the report around it tells of it.
func findMetrics(value any, kind string, beside map[string]any, found *[]metricDiagnostic, times *[]string) {
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			findMetrics(item, kind, beside, found, times)
		}
	case map[string]any:
		if tree, is := value["callStackTree"].(map[string]any); is {
			about := maps.Clone(beside)
			if about == nil {
				about = make(map[string]any)
			}
			for key, item := range value {
				if meta, is := item.(map[string]any); is && key == "diagnosticMetaData" {
					maps.Copy(about, meta)
				} else if key != "callStackTree" && key != "version" {
					about[key] = item
				}
			}
			if kind == "" {
				kind = "A diagnostic"
			}
			*found = append(*found, metricDiagnostic{kind, about, tree})
			return
		}
		if environment, is := value["environment"].(map[string]any); is {
			beside = maps.Clone(environment)
			beside["timeRange"] = value["timeRange"]
		}
		for _, key := range sortedNames(value) {
			if strings.HasPrefix(key, "timeStamp") {
				if text := metricValue(value[key]); text != "" {
					*times = append(*times, metricName(key)+": "+text)
				}
				continue
			}
			inside := kind
			if name := metricKinds[key]; name != "" {
				inside = name
			}
			findMetrics(value[key], inside, beside, found, times)
		}
	}
}

func sortedNames(values map[string]any) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// metricWord is a word within a key: some capitals of which the last begins the next word, or a word
// with or without its first capital.
var metricWord = regexp.MustCompile(`[A-Z]{2,}|[A-Z]?[a-z]+|[A-Z]|[^A-Za-z]+`)

// metricName makes words of a key: appBuildVersion is App build version, and totalCPUTime Total CPU time.
func metricName(key string) string {
	var words []string
	for len(key) > 0 {
		word := metricWord.FindString(key)
		if capitals := len(word); capitals > 1 && capitals < len(key) && word == strings.ToUpper(word) && key[capitals] >= 'a' && key[capitals] <= 'z' {
			word = word[:capitals-1]
		}
		key = key[len(word):]
		if len(word) == 1 || word != strings.ToUpper(word) {
			word = strings.ToLower(word)
		}
		words = append(words, word)
	}
	name := strings.Join(words, " ")
	return strings.ToUpper(name[:min(1, len(name))]) + name[min(1, len(name)):]
}

// metricValue writes a value of what is told about a diagnostic.
func metricValue(value any) string {
	switch value := value.(type) {
	case nil:
		return ""
	case string:
		return value
	case json.Number:
		return value.String()
	case bool:
		if value {
			return "yes"
		}
		return "no"
	case map[string]any:
		if number, is := value["value"].(json.Number); is {
			unit, _ := value["unit"].(string)
			return strings.TrimSpace(number.String() + " " + unit)
		}
		if begin, end := metricTime(value["begin"]), metricTime(value["end"]); begin != "" && end != "" {
			if begin == end {
				return begin
			}
			return begin + " to " + end
		}
		if number, is := value["number"].(string); is && value["buildNumber"] != nil {
			return strings.TrimSpace(metricValue(value["platform"])+" "+number) + " (" + metricValue(value["buildNumber"]) + ")"
		}
		var parts []string
		for _, key := range sortedNames(value) {
			if text := metricValue(value[key]); text != "" {
				parts = append(parts, key+" "+text)
			}
		}
		return strings.Join(parts, ", ")
	case []any:
		var parts []string
		for _, item := range value {
			parts = append(parts, metricValue(item))
		}
		return strings.Join(parts, ", ")
	}
	return ""
}

// metricTime writes a time. Swift encodes one as the seconds since the year 2001 unless it is told
// otherwise: then it is a text, or counts from 1970, in seconds or milliseconds.
func metricTime(value any) string {
	number, is := value.(json.Number)
	if !is {
		text, _ := value.(string)
		return text
	}
	seconds, err := number.Float64()
	if err != nil {
		return number.String()
	}
	const (
		since2001 = 978307200
		// In seconds since 2001 this is the year 2036, and since 1970 it is 2005.
		unlikely = 1_120_000_000
	)
	switch {
	case seconds > 1000*unlikely:
		seconds /= 1000
	case seconds < unlikely:
		seconds += since2001
	}
	return time.UnixMilli(int64(seconds * 1000)).Format("2006-01-02 15:04:05")
}

// metricSignpost writes an interval or an event the app itself had marked while it happened.
func metricSignpost(value any) string {
	post, _ := value.(map[string]any)
	text := metricValue(post["subsystem"]) + ":" + metricValue(post["category"]) + " " + metricValue(post["name"])
	if interval := metricValue(post["interval"]); interval != "" {
		return text + ", " + interval
	}
	text += ", " + metricValue(post["beginTimeStamp"])
	if interval, _ := post["isInterval"].(bool); interval {
		if end := metricValue(post["endTimeStamp"]); end != "" {
			text += " to " + end
		}
		if length := metricValue(post["duration"]); length != "" {
			text += " (" + length + ")"
		}
	}
	return text
}

// metricState writes a state the app told MetricKit it was in.
func metricState(value any) string {
	state, _ := value.(map[string]any)
	text := metricValue(state["domain"]) + ": " + metricValue(state["label"])
	if length := metricValue(state["duration"]); length != "" {
		text += ", for " + length
	}
	if more := metricValue(state["stableMetadata"]); more != "" {
		text += " (" + more + ")"
	}
	return text
}

func metricNumber(value any) (uint64, bool) {
	number, is := value.(json.Number)
	if !is {
		return 0, false
	}
	if whole, err := strconv.ParseUint(number.String(), 10, 64); err == nil {
		return whole, true
	}
	if signed, err := number.Int64(); err == nil {
		return uint64(signed), true
	}
	return 0, false
}

// The numbers of Mach's exceptions and of signals, which MetricKit does not name.
var (
	machExceptions = map[uint64]string{
		1: "EXC_BAD_ACCESS", 2: "EXC_BAD_INSTRUCTION", 3: "EXC_ARITHMETIC", 5: "EXC_SOFTWARE", 6: "EXC_BREAKPOINT",
		10: "EXC_CRASH", 11: "EXC_RESOURCE", 12: "EXC_GUARD", 13: "EXC_CORPSE_NOTIFY",
	}
	signalNames = map[uint64]string{
		3: "SIGQUIT", 4: "SIGILL", 5: "SIGTRAP", 6: "SIGABRT", 8: "SIGFPE", 9: "SIGKILL", 10: "SIGBUS", 11: "SIGSEGV", 12: "SIGSYS", 13: "SIGPIPE", 15: "SIGTERM",
	}
	regionAddress = regexp.MustCompile(`^(0x[0-9a-fA-F]+|\d+) is `)
)

func (d *metricDiagnostic) write(out *strings.Builder, options ReadOptions) {
	crash := &Crash{}
	exception, _ := metricNumber(d.about["exceptionType"])
	signal, _ := metricNumber(d.about["signal"])
	code, _ := metricNumber(d.about["exceptionCode"])
	if name := machExceptions[exception]; name != "" {
		crash.Exception.Type = name
	}
	crash.Exception.Signal = signalNames[signal]
	region, _ := d.about["virtualMemoryRegionInfo"].(string)
	crash.Region = region
	if crash.Exception.Type == "EXC_BAD_ACCESS" {
		subtype := map[uint64]string{1: "KERN_INVALID_ADDRESS", 2: "KERN_PROTECTION_FAILURE"}[code]
		if of := regionAddress.FindStringSubmatch(region); of != nil {
			address, _ := strconv.ParseUint(of[1], 0, 64)
			if subtype == "" {
				subtype = "KERN_INVALID_ADDRESS"
			}
			subtype += fmt.Sprintf(" at 0x%016x", address)
		}
		crash.Exception.Subtype = subtype
	}
	reason := metricValue(d.about["terminationReason"])
	if of := textEnd.FindStringSubmatch(reason); of != nil {
		crash.Termination.Namespace = of[1]
		crash.Termination.Code, _ = strconv.ParseUint(of[2], 0, 64)
	}

	stacks, tree := d.stacks()
	for _, stack := range stacks {
		thread := CrashThread{Triggered: stack.attributed}
		for index, frame := range stack.frames {
			place := CrashFrame{Image: crash.image(frame), Offset: frame.offset}
			if names := options.Names.at(frame.uuid, frame.offset, index > 0); len(names) > 0 {
				place.Symbol = names[0].Function
			}
			thread.Frames = append(thread.Frames, place)
		}
		crash.Threads = append(crash.Threads, thread)
	}
	thrown, _ := d.about["exceptionReason"].(map[string]any)
	if thrown == nil {
		thrown, _ = d.about["objectiveCexceptionReason"].(map[string]any)
	}
	if thrown != nil {
		out.WriteString("An Objective-C exception was thrown and nobody caught it.\n")
		fmt.Fprintf(out, "Exception Reason: %s: %s\n", metricValue(thrown["exceptionName"]), metricValue(thrown["composedMessage"]))
	} else {
		for _, meaning := range crash.Meaning() {
			out.WriteString(meaning + "\n")
		}
	}
	if exception != 0 {
		out.WriteString("Exception Type:  " + strings.TrimSpace(crash.Exception.Type+" "+strconv.FormatUint(exception, 10)))
		if crash.Exception.Signal != "" {
			out.WriteString(" (" + crash.Exception.Signal + ")")
		}
		out.WriteString("\n")
		if crash.Exception.Subtype != "" {
			out.WriteString("Exception Subtype: " + crash.Exception.Subtype + "\n")
		}
	}
	for _, key := range sortedNames(d.about) {
		switch key {
		case "exceptionType", "signal", "exceptionReason", "objectiveCexceptionReason":
			continue
		case "signpostData", "states":
			title, write := "Signpost: ", metricSignpost
			if key == "states" {
				title, write = "State: ", metricState
			}
			items, _ := d.about[key].([]any)
			for _, item := range items {
				out.WriteString(title + write(item) + "\n")
			}
			continue
		}
		if text := metricValue(d.about[key]); text != "" {
			out.WriteString(metricName(key) + ": " + strings.ReplaceAll(text, "\n", "\n    ") + "\n")
		}
	}
	for index, stack := range stacks {
		title := "Stack " + strconv.Itoa(index)
		switch {
		case stack.attributed && d.kind == "Crash":
			title += " Crashed"
		case stack.attributed:
			title += ", which this is about"
		}
		if !stack.sorted {
			title += " (in the order of the file)"
		}
		out.WriteString("\n" + title + ":\n")
		calls := make([]Call, 0, len(stack.frames))
		libraries := make(map[string]string)
		for _, frame := range stack.frames {
			calls = append(calls, Call{frame.uuid, frame.offset})
			libraries[frame.uuid] = frame.name
		}
		for index, call := range options.Names.Stack(calls) {
			fmt.Fprintf(out, "%-3d %s\n", index, call.Text(libraries[call.UUID]))
		}
	}
	for index, root := range tree {
		fmt.Fprintf(out, "\nTree %d, with how often each was seen:\n", index)
		writeMetricTree(out, root, 0, options)
	}
}

// image is the index of a frame's binary, which is added if it is new.
func (c *Crash) image(frame metricFrame) int {
	for index, image := range c.Images {
		if image.UUID == frame.uuid && image.Name == frame.name {
			return index
		}
	}
	c.Images = append(c.Images, CrashImage{Name: frame.name, UUID: frame.uuid, Source: "P"})
	return len(c.Images) - 1
}

type metricFrame struct {
	name, uuid string
	offset     uint64
	samples    uint64
	inside     []metricFrame
}

type metricStack struct {
	attributed bool
	frames     []metricFrame
	// sorted tells that the innermost comes first.
	sorted bool
}

// stacks takes the tree apart: into plain stacks, and what branches.
func (d *metricDiagnostic) stacks() (stacks []metricStack, trees [][]metricFrame) {
	names := metricBinaries(d.tree["binaryInfo"])
	threads, _ := d.tree["callStacks"].([]any)
	if threads == nil {
		threads, _ = d.tree["callStackThreads"].([]any)
	}
	for _, item := range threads {
		thread, _ := item.(map[string]any)
		roots, _ := thread["callStackRootFrames"].([]any)
		if roots == nil {
			roots, _ = thread["rootFrames"].([]any)
		}
		attributed, _ := thread["threadAttributed"].(bool)
		var frames []metricFrame
		for _, root := range roots {
			if object, is := root.(map[string]any); is {
				frames = append(frames, metricFrameOf(object, names, 0))
			}
		}
		if len(frames) == 0 {
			continue
		}
		plain, is := chain(frames)
		if !is {
			trees = append(trees, frames)
			continue
		}
		stack := metricStack{attributed: attributed, frames: plain}
		switch {
		case outermost(plain[len(plain)-1]) || len(plain) == 1 || d.kind == "Crash" && !outermost(plain[0]):
			stack.sorted = true
		case outermost(plain[0]):
			for from, to := 0, len(plain)-1; from < to; from, to = from+1, to-1 {
				plain[from], plain[to] = plain[to], plain[from]
			}
			stack.sorted = true
		}
		stacks = append(stacks, stack)
	}
	return stacks, trees
}

// outermost tells whether a frame is where every stack begins: in dyld, which calls main, or where a
// thread starts. MetricKit's documentation does not tell which end of a stack its root is; of a crash
// it is the innermost frame (iOS 27.0.1).
func outermost(frame metricFrame) bool {
	return frame.name == "dyld" || frame.name == "libdyld.dylib" || frame.name == "libsystem_pthread.dylib"
}

// framesDeep bounds how deep a tree is followed.
const framesDeep = 2048

func metricFrameOf(object map[string]any, names map[string]string, depth int) metricFrame {
	uuid, _ := object["binaryUUID"].(string)
	frame := metricFrame{uuid: strings.ToUpper(uuid)}
	if frame.name, _ = object["binaryName"].(string); frame.name == "" {
		frame.name = names[frame.uuid]
	}
	frame.offset, _ = metricNumber(object["offsetIntoBinaryTextSegment"])
	frame.samples, _ = metricNumber(object["sampleCount"])
	inside, _ := object["subFrames"].([]any)
	for _, item := range inside {
		if object, is := item.(map[string]any); is && depth < framesDeep {
			frame.inside = append(frame.inside, metricFrameOf(object, names, depth+1))
		}
	}
	return frame
}

// metricBinaries are the names of the binaries by their UUID.
func metricBinaries(value any) map[string]string {
	names := make(map[string]string)
	binaries, _ := value.([]any)
	for _, item := range binaries {
		binary, _ := item.(map[string]any)
		uuid, _ := binary["uuid"].(string)
		names[strings.ToUpper(uuid)], _ = binary["name"].(string)
	}
	return names
}

// chain answers a stack that does not branch as a list.
func chain(frames []metricFrame) (out []metricFrame, is bool) {
	for len(frames) == 1 {
		out = append(out, frames[0])
		frames = frames[0].inside
	}
	return out, len(frames) == 0
}

func writeMetricTree(out *strings.Builder, frames []metricFrame, depth int, options ReadOptions) {
	for _, frame := range frames {
		// Each of them is a call that goes on in the one below it, but for the last.
		calls := options.Names.Stack([]Call{{}, {frame.uuid, frame.offset}})
		for _, call := range calls[1:] {
			fmt.Fprintf(out, "%s%d  %s\n", strings.Repeat("  ", depth), frame.samples, call.Text(frame.name))
		}
		writeMetricTree(out, frame.inside, depth+1, options)
	}
}
