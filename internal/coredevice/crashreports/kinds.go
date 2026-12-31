package crashreports

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// Apple's numbers for kinds of reports, as the header's bug_type has them, seen on iPhone18,2, iOS
// 27.0.1.
const (
	KindCrash      = "309"
	KindUserFault  = "308"
	KindJetsam     = "298"
	KindStackshot  = "288"
	KindPanic      = "210"
	KindForceReset = "151"
	KindCPU        = "202"
	KindDiskWrites = "145"
	KindGPU        = "284"
)

var kindNames = map[string]string{
	KindCrash: "crash", KindUserFault: "fault", KindJetsam: "memory", KindStackshot: "stackshot", KindPanic: "panic", KindForceReset: "restart",
	KindCPU: "cpu", KindDiskWrites: "disk", KindGPU: "gpu", "115": "resets", "120": "battery", "305": "accessory",
}

// KindName is a word for a kind of report, empty for one that is not known.
func KindName(bugType string) string { return kindNames[bugType] }

// OfApp tells whether a report is one of those that Xcode lists: of what a process did, not of the
// device itself.
func OfApp(bugType string) bool {
	switch bugType {
	case KindCrash, KindUserFault, KindCPU, KindDiskWrites, KindJetsam, KindStackshot, KindGPU:
		return true
	}
	return false
}

// splitReport takes a report apart into its header and its body.
func splitReport(data []byte) (head header, body []byte, err error) {
	line, body, found := bytes.Cut(data, []byte("\n"))
	if !found {
		return head, nil, E.New("crashreports: the report has no body after its header line")
	}
	if err = json.Unmarshal(line, &head); err != nil {
		return head, nil, E.Cause(err, "crashreports: read the report's header")
	}
	return head, body, nil
}

// ReadOptions picks what Read writes of a report.
type ReadOptions struct {
	Names Names
	// Process picks one of a report of many processes, by name or number.
	Process string
	// Short leaves out what is long and seldom of use: the stacks of threads that did not crash, the
	// registers and the list of binaries.
	Short bool
}

// Readable writes a report as Xcode shows it, whatever its kind, with every frame named that Names
// can name.
func Readable(data []byte, options ReadOptions) (string, error) {
	head, body, err := splitReport(data)
	if err != nil {
		return "", err
	}
	switch head.BugType {
	case KindCrash, KindUserFault:
		crash, err := ParseCrash(data)
		if err != nil {
			return "", err
		}
		return crash.preface(options) + crash.Text(options), nil
	case KindJetsam:
		return jetsamText(body, options)
	case KindStackshot, KindPanic, KindForceReset:
		return stackshotText(body, options)
	}
	if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '{' {
		var out bytes.Buffer
		if json.Indent(&out, trimmed, "", "  ") == nil {
			return out.String() + "\n", nil
		}
	}
	if bytes.IndexByte(body, 0) >= 0 {
		return fmt.Sprintf("%d bytes that are not text, in a format of Apple's own.\n", len(body)), nil
	}
	text, _, _ := nameSamples(string(body), options.Names)
	return text, nil
}

// preface is what stands before a crash's text: what its codes mean, and what is missing to name its
// frames.
func (c *Crash) preface(options ReadOptions) string {
	var out strings.Builder
	for _, meaning := range c.Meaning() {
		out.WriteString(meaning + "\n")
	}
	if unnamed := c.Unnamed(options.Names); len(unnamed) > 0 {
		out.WriteString("This computer has no symbols of " + strings.Join(unnamed, ", ") + ": register the build's dSYM, .app or .ipa to name its functions and lines.\n")
	}
	return out.String()
}

// jetsam is a report of processes that were ended as memory ran short.
type jetsam struct {
	Date    string `json:"date"`
	Product string `json:"product"`
	Build   string `json:"build"`
	Largest string `json:"largestProcess"`
	Memory  struct {
		PageSize   int64            `json:"pageSize"`
		Compressor int64            `json:"compressorSize"`
		Pages      map[string]int64 `json:"memoryPages"`
	} `json:"memoryStatus"`
	Processes []jetsamProcess `json:"processes"`
}

type jetsamProcess struct {
	Name     string   `json:"name"`
	PID      int      `json:"pid"`
	Reason   string   `json:"reason"`
	States   []string `json:"states"`
	Priority int      `json:"priority"`
	Pages    int64    `json:"rpages"`
	Most     int64    `json:"lifetimeMax"`
	CPU      float64  `json:"cpuTime"`
}

// jetsamReasons are what the kernel says of why it ended a process.
var jetsamReasons = map[string]string{
	"per-process-limit":            "it went over the memory limit that the system sets for each app",
	"highwater":                    "it went over the limit for a process of its kind while memory was short",
	"vm-pageshortage":              "memory was short, and it was the one that mattered least",
	"vm-compressor-thrashing":      "memory was so short that the system kept compressing and expanding it",
	"vm-compressor-space-shortage": "no room was left for compressed memory",
	"fc-thrashing":                 "files were read into memory and dropped again too often",
	"vnode-limit":                  "too many files were open in the whole system",
	"idle-exit":                    "it did nothing and could be started again",
	"disk-space-shortage":          "the disk was full",
	"zone-map-exhaustion":          "the kernel ran out of memory of its own",
}

func jetsamText(body []byte, options ReadOptions) (string, error) {
	var report jetsam
	if err := json.Unmarshal(body, &report); err != nil {
		return "", E.Cause(err, "crashreports: read the memory report")
	}
	page := max(report.Memory.PageSize, 1)
	megabytes := func(pages int64) string { return strconv.FormatFloat(float64(pages*page)/(1<<20), 'f', 1, 64) + " MB" }
	var out strings.Builder
	fmt.Fprintf(&out, "Date/Time:           %s\nHardware Model:      %s\nOS Version:          %s\nLargest process:     %s\n", report.Date, report.Product, report.Build, report.Largest)
	fmt.Fprintf(&out, "Memory:              %s free, %s in use, %s wired, %s compressed\n", megabytes(report.Memory.Pages["free"]), megabytes(report.Memory.Pages["active"]), megabytes(report.Memory.Pages["wired"]), megabytes(report.Memory.Compressor))
	out.WriteString("\nEnded by the system:\n")
	ended := 0
	for _, process := range report.Processes {
		if process.Reason == "" {
			continue
		}
		ended++
		fmt.Fprintf(&out, "  %s [%d]: %s", process.Name, process.PID, process.Reason)
		if meaning := jetsamReasons[process.Reason]; meaning != "" {
			out.WriteString(", " + meaning)
		}
		fmt.Fprintf(&out, "\n    %s then, %s at most, %s\n", megabytes(process.Pages), megabytes(process.Most), strings.Join(process.States, ", "))
	}
	if ended == 0 {
		out.WriteString("  the report names none\n")
	}
	processes := slices.Clone(report.Processes)
	sort.SliceStable(processes, func(i, j int) bool { return processes[i].Pages > processes[j].Pages })
	title := "Processes by the memory they had"
	if options.Process != "" {
		title = "Processes asked for"
		processes = slices.DeleteFunc(processes, func(process jetsamProcess) bool { return !named(options.Process, process.Name, process.PID) })
	} else if options.Short && len(processes) > 20 {
		title = "The 20 processes with the most memory, of " + strconv.Itoa(len(processes))
		processes = processes[:20]
	}
	fmt.Fprintf(&out, "\n%s:\n%12s %12s %9s  %-28s %s\n", title, "memory", "at most", "priority", "process", "state")
	for _, process := range processes {
		fmt.Fprintf(&out, "%12s %12s %9d  %-28s %s\n", megabytes(process.Pages), megabytes(process.Most), process.Priority, process.Name+" ["+strconv.Itoa(process.PID)+"]", strings.Join(process.States, ", "))
	}
	return out.String(), nil
}

// named tells whether a process is the one asked for.
func named(wanted, name string, pid int) bool {
	return strings.EqualFold(wanted, name) || wanted == strconv.Itoa(pid)
}

// stackshot is a picture of what every thread of the device did, taken as something hung or the
// kernel stopped.
type stackshot struct {
	Date      string                 `json:"date"`
	Product   string                 `json:"product"`
	Build     string                 `json:"build"`
	Kernel    string                 `json:"kernel"`
	Reason    string                 `json:"reason"`
	Exception string                 `json:"exception"`
	PID       int                    `json:"pid"`
	Front     []int                  `json:"frontmostPids"`
	Panic     string                 `json:"panicString"`
	Other     string                 `json:"otherString"`
	Images    []json.RawMessage      `json:"binaryImages"`
	Processes map[string]shotProcess `json:"processByPid"`
	Notes     []string               `json:"notes"`
}

type shotProcess struct {
	Name    string                `json:"procname"`
	PID     int                   `json:"pid"`
	Memory  int64                 `json:"residentMemoryBytes"`
	Waiting []string              `json:"waitInfo"`
	Threads map[string]shotThread `json:"threadById"`
}

type shotThread struct {
	ID       int64      `json:"id"`
	Name     string     `json:"name"`
	Queue    string     `json:"dispatch_queue_label"`
	State    []string   `json:"state"`
	User     float64    `json:"userTime"`
	Priority int        `json:"basePriority"`
	Frames   [][2]int64 `json:"userFrames"`
	Kernel   [][2]int64 `json:"kernelFrames"`
}

func stackshotText(body []byte, options ReadOptions) (string, error) {
	var report stackshot
	if err := json.Unmarshal(body, &report); err != nil {
		return "", E.Cause(err, "crashreports: read the stacks")
	}
	var out strings.Builder
	preface := ""
	line := func(label, value string) {
		if value != "" {
			fmt.Fprintf(&out, "%-20s %s\n", label+":", value)
		}
	}
	line("Date/Time", report.Date)
	line("Hardware Model", report.Product)
	line("OS Version", report.Build)
	line("Kernel Version", report.Kernel)
	line("Reason", report.Reason)
	line("Exception Code", report.Exception)
	if report.PID != 0 {
		line("Process", report.Processes[strconv.Itoa(report.PID)].Name+" ["+strconv.Itoa(report.PID)+"]")
	}
	if report.Panic != "" {
		out.WriteString("\n" + strings.TrimSpace(report.Panic) + "\n")
		if what, process, pid := panicked(report.Panic); pid != 0 || process == kernelName {
			preface = "The whole device crashed: its kernel gave up (" + what + ") in " + process + " [" + strconv.Itoa(pid) + "]. That is a fault of iOS, whatever the process asked of it.\n\n"
		}
	}
	var wanted []shotProcess
	for _, process := range report.Processes {
		switch {
		case options.Process != "":
			if named(options.Process, process.Name, process.PID) {
				wanted = append(wanted, process)
			}
		case report.Panic != "":
		case process.PID == report.PID && report.PID != 0, slices.Contains(report.Front, process.PID):
			wanted = append(wanted, process)
		}
	}
	sort.Slice(wanted, func(i, j int) bool {
		return (wanted[i].PID == report.PID) != (wanted[j].PID == report.PID) && wanted[i].PID == report.PID || wanted[i].PID < wanted[j].PID && wanted[j].PID != report.PID
	})
	images := report.images()
	for _, process := range wanted {
		report.process(&out, process, images, options)
	}
	if len(wanted) == 0 && options.Process != "" {
		out.WriteString("\nNo process " + options.Process + " is in the report.\n")
	}
	if len(report.Processes) > 0 {
		names := make([]string, 0, len(report.Processes))
		for _, process := range report.Processes {
			names = append(names, process.Name+" ["+strconv.Itoa(process.PID)+"]")
		}
		sort.Strings(names)
		if !options.Short || options.Process == "" && len(wanted) == 0 {
			out.WriteString("\nThe stacks of these processes are in the report too; ask for one by its name or number:\n  " + strings.Join(names, ", ") + "\n")
		}
	}
	return preface + out.String(), nil
}

const kernelName = "kernel_task"

// A panic's text begins "panic(cpu 4 caller 0xfffffe00…): Kernel data abort. at pc 0x…", and tells
// further on "Panicked task 0x…: 661 pages, 5 threads: pid 217: aned" (iPhone18,2, iOS 27.0.1).
var (
	panicReason = regexp.MustCompile(`^panic\(cpu \d+ caller 0x[0-9a-f]+\): ([^\n]*)`)
	panicPlace  = regexp.MustCompile(`\.? (at pc|\(saved state|\(expected tagged) .*$`)
	panicTask   = regexp.MustCompile(`(?m)^Panicked task 0x[0-9a-f]+: .*pid (\d+): (.*)$`)
)

// panicked tells why the kernel gave up, and which process was running there.
func panicked(text string) (what, process string, pid int) {
	what = "panic"
	if found := panicReason.FindStringSubmatch(text); found != nil {
		what = panicPlace.ReplaceAllString(found[1], "")
	}
	if found := panicTask.FindStringSubmatch(text); found != nil {
		pid, _ = strconv.Atoi(found[1])
		process = strings.TrimSpace(found[2])
	}
	return what, process, pid
}

// shotImage is a binary, or a whole shared cache, that frames are in.
type shotImage struct {
	uuid string
	kind string
}

func (s *stackshot) images() []shotImage {
	images := make([]shotImage, len(s.Images))
	for index, raw := range s.Images {
		var parts []any
		if json.Unmarshal(raw, &parts) != nil || len(parts) < 3 {
			continue
		}
		images[index].uuid, _ = parts[0].(string)
		images[index].kind, _ = parts[2].(string)
	}
	return images
}

func (s *stackshot) process(out *strings.Builder, process shotProcess, images []shotImage, options ReadOptions) {
	fmt.Fprintf(out, "\n%s [%d], %.1f MB\n", process.Name, process.PID, float64(process.Memory)/(1<<20))
	for _, waiting := range process.Waiting {
		out.WriteString("  " + waiting + "\n")
	}
	threads := make([]shotThread, 0, len(process.Threads))
	for _, thread := range process.Threads {
		threads = append(threads, thread)
	}
	sort.Slice(threads, func(i, j int) bool { return threads[i].ID < threads[j].ID })
	type frame struct {
		image, where string
		places       []Place
	}
	stacks := make([][]frame, len(threads))
	var all []*Place
	for index, thread := range threads {
		for depth, at := range thread.Frames {
			one := frame{image: "???"}
			if at[0] >= 0 && int(at[0]) < len(images) {
				image := images[at[0]]
				offset := uint64(at[1])
				one.image, one.where = "<"+strings.ToUpper(image.uuid)+">", " + "+strconv.FormatUint(offset, 10)
				one.places = options.Names.at(image.uuid, offset, depth > 0)
				if len(one.places) == 0 && options.Names.InCache != nil {
					if uuid, path, inside, found := options.Names.InCache(image.uuid, offset); found {
						one.image, one.where = baseName(path), " + "+strconv.FormatUint(inside, 10)
						one.places = options.Names.at(uuid, inside, depth > 0)
					}
				}
				if len(one.places) == 0 {
					options.Names.lacks(image.uuid, offset)
				}
			}
			for place := range one.places {
				all = append(all, &one.places[place])
			}
			stacks[index] = append(stacks[index], one)
		}
	}
	options.Names.demangle(all)
	for index, thread := range threads {
		fmt.Fprintf(out, "\n  Thread %d", thread.ID)
		if thread.Name != "" {
			out.WriteString(" name: " + thread.Name)
		}
		if thread.Queue != "" {
			out.WriteString(" queue: " + thread.Queue)
		}
		fmt.Fprintf(out, ", priority %d, %.3f s of CPU, %s\n", thread.Priority, thread.User, strings.Join(thread.State, " "))
		if len(stacks[index]) == 0 && len(thread.Kernel) > 0 {
			out.WriteString("    only in the kernel\n")
		}
		for depth, one := range stacks[index] {
			if len(one.places) == 0 {
				fmt.Fprintf(out, "    %-3d ??? (%s%s)\n", depth, one.image, one.where)
				continue
			}
			for _, place := range one.places {
				fmt.Fprintf(out, "    %-3d %s", depth, place.Function)
				if place.Inlined {
					out.WriteString(" [inlined]")
				} else {
					fmt.Fprintf(out, " + %d", place.Offset)
				}
				out.WriteString(" (")
				if place.File != "" {
					out.WriteString(baseName(place.File) + ":" + strconv.Itoa(place.Line) + " in ")
				}
				out.WriteString(one.image + ")\n")
			}
		}
	}
}
