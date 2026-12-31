package devtools

import (
	"cmp"
	"context"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/swipt-automation/swipt/internal/coredevice/apps"
	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
	"github.com/swipt-automation/swipt/internal/coredevice/ostrace"
	"github.com/swipt-automation/swipt/internal/unifiedlog"
)

// Ending is how a process of the device ended, as launchd logged it. A process that is ended for its
// memory, by the user or by the system leaves no crash report: only this tells why it is gone.
type Ending struct {
	Time time.Time
	PID  uint32
	// Label is what launchd calls the process by, and App the bundle identifier if it is an app.
	Label, App string
	// Of is the process that a service or an extension belonged to.
	Of uint32
	// Status is what it exited with, if it did so itself, and Signal what ended it, sent by By.
	Exited     bool
	Status     int
	Signal, By string
	// Reason is why it was ended, if somebody gave a reason.
	Reason *crashreports.Reason
	// AfterHost tells that it was ended since the process it belonged to had ended.
	AfterHost bool
	Ran       time.Duration
	// Memory tells of its memory, if that was why.
	Memory string
	// Report is the crash report of it. Unwritten is why the device wrote none for a crash, and Said
	// what the libraries of the process said as it crashed, which is only known of here then.
	Report    string
	Unwritten string
	Said      []string
}

var (
	// launchdExit is what launchd logs of an end, under a subsystem that names the process:
	//
	//	user/501/UIKitApplication:com.example.app[98de][rb-legacy] [2186]
	launchdExit    = regexp.MustCompile(`(?s)^exited (?:due to (exit\((-?\d+)\)|\S+(?: \d+)?)(?: \| sent by (.*?)\[\d+\])?|with exit reason \(namespace: (\d+) code: (0x[0-9a-fA-F]+)\)(.*?))( during teardown of process-scoped services after host exited)?, ran for (\d+)ms`)
	launchdProcess = regexp.MustCompile(`^(?:(pid)/(\d+)|[^/]+(?:/\d+)?)/(.*?)((?:\[[^\]]*\])*) \[(\d+)\]:?$`)
	// memoryLimit and memoryKill are what the kernel logs before it.
	memoryLimit = regexp.MustCompile(`memorystatus: .* \[(\d+)\] exceeded mem limit: (\w+) (\d+) MB \((fatal|non-fatal)\)`)
	memoryKill  = regexp.MustCompile(`memorystatus: killing\w* pid (\d+) \[.*?\] \(.*\) (\d+)KB`)
	// boardTerminates and boardReports are RunningBoard's: why it ends a process, and that it has ended.
	boardTerminates = regexp.MustCompile(`(?s):(\d+)\] Terminating with context: (<RBSTerminateContext\|.*)`)
	boardReports    = regexp.MustCompile(`:(\d+)\] termination reported by launchd \((\d+), (\d+), (\d+)\)`)
)

const appLabel = "UIKitApplication:"

// parseEnding reads an entry of launchd's.
func parseEnding(entry *unifiedlog.Entry) (ending Ending, found bool) {
	said := launchdExit.FindStringSubmatch(entry.Message)
	of := launchdProcess.FindStringSubmatch(entry.Subsystem)
	if said == nil || of == nil {
		return Ending{}, false
	}
	number := func(text string) uint32 {
		value, _ := strconv.ParseUint(text, 10, 32)
		return uint32(value)
	}
	ending = Ending{Time: entry.Time, PID: number(of[5]), Label: of[3], Of: number(of[2]), Signal: said[1], By: said[3], AfterHost: said[7] != ""}
	if app, is := strings.CutPrefix(ending.Label, appLabel); is {
		ending.Label, ending.App = app, app
	}
	ran, _ := strconv.ParseInt(said[8], 10, 64)
	ending.Ran = time.Duration(ran) * time.Millisecond
	switch {
	case said[2] != "":
		ending.Exited, ending.Signal = true, ""
		ending.Status, _ = strconv.Atoi(said[2])
	case said[4] != "":
		reason, explained := crashreports.ParseTerminateContext(said[6])
		if !explained {
			// "- JETSAM_REASON_MEMORY_PERPROCESSLIMIT", or with what was said after a bar.
			_, words, _ := strings.Cut(said[6], " | ")
			words, _, _ = strings.Cut(strings.TrimSpace(words), "\n")
			reason.Explanation = words
		}
		reason.Namespace = int(number(said[4]))
		reason.Code, _ = strconv.ParseUint(said[5], 0, 64)
		ending.Reason = &reason
	}
	return ending, true
}

// Wrong tells whether the end is one to look into: not one that the process, the user or the system's
// housekeeping meant.
func (e *Ending) Wrong() bool {
	switch {
	case e.AfterHost:
		return false
	case e.Exited:
		return e.Status != 0
	case e.Reason != nil:
		return !e.Reason.Expected()
	}
	return e.By != "launchd"
}

// Why tells how it ended, in a sentence without its end.
func (e *Ending) Why() string {
	switch {
	case e.Exited:
		return "exited with status " + strconv.Itoa(e.Status)
	case e.Reason != nil:
		text := "ended by " + e.Reason.String()
		if e.Memory != "" {
			text += "; " + e.Memory
		}
		return text
	}
	text := "ended by " + e.Signal
	switch {
	case e.AfterHost:
		text += ", as the process it belonged to had ended"
	case e.By != "":
		text += ", sent by " + e.By
	}
	if len(e.Said) > 0 {
		text += "; its libraries said: " + strings.Join(e.Said, " · ")
	}
	if e.Unwritten != "" {
		text += "; the device wrote no crash report: " + unwrittenText(e.Unwritten)
	}
	return text
}

// unwrittenText is why there is no crash report, with what helps against it.
func unwrittenText(why string) string {
	if strings.Contains(strings.ToLower(why), "limit exceeded") {
		return "it keeps 25 of an app and then hardly any more (" + why + ") until old ones are removed. MetricKit may have this one: ask the app for its diagnostics"
	}
	return why
}

// Text writes an ending in a line.
func (e *Ending) Text() string {
	text := e.Time.Format("2006-01-02 15:04:05") + "  " + e.Label + "[" + strconv.FormatUint(uint64(e.PID), 10) + "]"
	if e.Of != 0 {
		text += " of process " + strconv.FormatUint(uint64(e.Of), 10)
	}
	text += "  ran " + e.RanText() + ", " + e.Why()
	if e.Report != "" {
		text += "  (" + e.Report + ")"
	}
	return text
}

// RanText is how long it had run.
func (e *Ending) RanText() string {
	switch ran := e.Ran; {
	case ran < time.Second:
		return strconv.FormatInt(ran.Milliseconds(), 10) + " ms"
	case ran < time.Minute:
		return strconv.FormatFloat(ran.Seconds(), 'f', 1, 64) + " s"
	case ran < time.Hour:
		return strconv.Itoa(int(ran.Minutes())) + " min"
	default:
		return strconv.Itoa(int(ran.Hours())) + " h " + strconv.Itoa(int(ran.Minutes())%60) + " min"
	}
}

// memoryNotes gathers what the kernel says of the memory of processes, by their numbers.
type memoryNotes map[uint32]*memoryNote

type memoryNote struct {
	limit, used string
	background  bool
}

func (n memoryNotes) of(text string) *memoryNote {
	number, _ := strconv.ParseUint(text, 10, 32)
	note := n[uint32(number)]
	if note == nil {
		note = new(memoryNote)
		n[uint32(number)] = note
	}
	return note
}

func (n memoryNotes) read(message string) {
	if said := memoryLimit.FindStringSubmatch(message); said != nil && said[4] == "fatal" {
		note := n.of(said[1])
		note.limit, note.background = said[3]+" MB", strings.HasPrefix(said[2], "Inactive")
	} else if said := memoryKill.FindStringSubmatch(message); said != nil {
		kilobytes, _ := strconv.ParseFloat(said[2], 64)
		n.of(said[1]).used = strconv.FormatFloat(kilobytes/1024, 'f', 1, 64) + " MB"
	}
}

// take answers what was said of a process, once: its number is given to others later.
func (n memoryNotes) take(pid uint32) string {
	note := n[pid]
	if note == nil {
		return ""
	}
	delete(n, pid)
	text := ""
	if note.used != "" {
		text = "it used " + note.used
	}
	if note.limit != "" {
		if text != "" {
			text += ", and "
		}
		text += "its limit was " + note.limit
		if note.background {
			text += " in the background"
		}
	}
	return text
}

// The entries of the device's crash reporter, which works for one process at a time.
const (
	crashReporter = "ReportCrashService"
	reporterReads = "Parsing corpse data for pid "
	// reporterFails is followed by why it could not store a crash's report (iOS 27.0.1).
	reporterFails = "client log create type " + crashreports.KindCrash + " result FAILED: "
)

// reporterSaid is what a library of the crashed process said: "ASI found [lib] (sensitive) 'text'".
var reporterSaid = regexp.MustCompile(`(?s)^ASI found \[(.*?)\] \(.*?\) '(.*)'$`)

// reportNotes gathers what the crash reporter says: now by its own process, what that is at.
type reportNotes struct {
	now map[uint32]*reportNote
	all []*reportNote
}

type reportNote struct {
	at        time.Time
	of        uint32
	unwritten string
	said      []string
}

func (n *reportNotes) read(entry *unifiedlog.Entry) {
	if text, reads := strings.CutPrefix(entry.Message, reporterReads); reads {
		if pid, err := strconv.ParseUint(text, 10, 32); err == nil {
			n.now[entry.PID] = &reportNote{at: entry.Time, of: uint32(pid)}
			n.all = append(n.all, n.now[entry.PID])
		}
		return
	}
	note := n.now[entry.PID]
	if note == nil {
		return
	}
	if why, fails := strings.CutPrefix(entry.Message, reporterFails); fails {
		note.unwritten = strings.TrimSpace(why)
	} else if said := reporterSaid.FindStringSubmatch(entry.Message); said != nil && said[1] != "dyld" {
		// dyld tells of how the app was launched.
		note.said = append(note.said, strings.TrimSpace(said[2]))
	}
}

// tell gives an ending what the reporter said of its process.
func (n *reportNotes) tell(ending *Ending) {
	for _, note := range n.all {
		if note.of == ending.PID && note.unwritten != "" && note.at.Sub(ending.Time).Abs() < reportNear {
			ending.Unwritten, ending.Said = note.unwritten, note.said
		}
	}
}

// EndingsQuery asks for the processes that ended.
type EndingsQuery struct {
	// Last is how far back to look from now; Since and Until bound the time instead, by the device's clock.
	Last         time.Duration
	Since, Until time.Time
	// Process is an app's bundle identifier, or what launchd calls another process by; a part of it does.
	Process string
	PID     uint32
	// All takes in what ended as it should: without it only apps are told of, and what to look into.
	All bool
}

// Endings are the processes that ended in a time.
type Endings struct {
	Endings []Ending
	// Now and From are as those of Past.
	Now, From time.Time
	// Unread is why a part of the log could not be read.
	Unread error
}

// Endings reads from the device's log which processes ended and why, the oldest first.
func (m *Manager) Endings(ctx context.Context, query EndingsQuery) (*Endings, error) {
	past, err := m.PastLog(ctx, LogQuery{Last: query.Last, Since: query.Since, Until: query.Until, match: ofEndings})
	if err != nil {
		return nil, err
	}
	out := &Endings{Endings: endingsOf(past.Entries, query), Now: past.Now, From: past.From, Unread: past.Unread}
	for index := range out.Endings {
		if out.Endings[index].Wrong() {
			// Without them the endings are still told.
			if reports, err := m.Reports(ctx); err == nil {
				nameReports(out.Endings, reports)
			}
			break
		}
	}
	return out, nil
}

// ofEndings picks the entries that tell of an end.
func ofEndings(entry *unifiedlog.Entry) bool {
	if entry.Kind != unifiedlog.KindLog {
		return false
	}
	switch entry.Name() {
	case "launchd":
		return strings.HasPrefix(entry.Message, "exited ")
	case crashReporter:
		return strings.HasPrefix(entry.Message, reporterReads) || strings.HasPrefix(entry.Message, reporterFails) || strings.HasPrefix(entry.Message, "ASI found ")
	case "kernel", "":
		return strings.HasPrefix(entry.Message, "memorystatus: ")
	}
	return false
}

func endingsOf(entries []unifiedlog.Entry, query EndingsQuery) []Ending {
	var out []Ending
	memory, crashes := make(memoryNotes), reportNotes{now: make(map[uint32]*reportNote)}
	wanted := strings.ToLower(query.Process)
	for index := range entries {
		entry := &entries[index]
		switch entry.Name() {
		case "launchd":
		case crashReporter:
			crashes.read(entry)
			continue
		default:
			memory.read(entry.Message)
			continue
		}
		ending, read := parseEnding(entry)
		if !read {
			continue
		}
		if text := memory.take(ending.PID); ending.Reason != nil && ending.Reason.Namespace == crashreports.ReasonJetsam {
			ending.Memory = text
		}
		if query.PID != 0 && ending.PID != query.PID || !strings.Contains(strings.ToLower(ending.Label), wanted) {
			continue
		}
		if query.All || ending.App != "" || ending.Wrong() {
			out = append(out, ending)
		}
	}
	// The reporter is at work while launchd tells of the end, and after it.
	for index := range out {
		crashes.tell(&out[index])
	}
	return out
}

// reportNear is how far a report's time may be from the end of its process.
const reportNear = time.Minute

func nameReports(endings []Ending, reports []crashreports.Report) {
	for index := range endings {
		ending := &endings[index]
		if !ending.Wrong() {
			continue
		}
		for _, report := range reports {
			if report.PID == int(ending.PID) && report.Date.Sub(ending.Time).Abs() < reportNear {
				ending.Report = report.Name
				break
			}
		}
	}
}

// endWatch follows what the device says about the end of a run's process: RunningBoard, which hears of
// each from launchd, and the kernel. launchd's own entries do not come live.
type endWatch struct {
	access sync.Mutex
	// asked are the reasons RunningBoard had to end processes, and ended those they ended for.
	asked, ended map[uint32]crashreports.Reason
	memory       memoryNotes
	changed      chan struct{}
}

func newEndWatch() *endWatch {
	return &endWatch{
		asked: make(map[uint32]crashreports.Reason), ended: make(map[uint32]crashreports.Reason),
		memory: make(memoryNotes), changed: make(chan struct{}, 1),
	}
}

func (w *endWatch) read(message string) {
	w.access.Lock()
	defer w.access.Unlock()
	if said := boardTerminates.FindStringSubmatch(message); said != nil {
		if reason, read := crashreports.ParseTerminateContext(said[2]); read {
			pid, _ := strconv.ParseUint(said[1], 10, 32)
			w.asked[uint32(pid)] = reason
		}
		return
	}
	if said := boardReports.FindStringSubmatch(message); said != nil {
		pid, _ := strconv.ParseUint(said[1], 10, 32)
		reason := w.asked[uint32(pid)]
		namespace, _ := strconv.Atoi(said[2])
		if code, _ := strconv.ParseUint(said[3], 10, 64); reason.Namespace != namespace || reason.Code != code {
			// It ended of something else than what RunningBoard had asked for.
			reason = crashreports.Reason{Namespace: namespace, Code: code}
		}
		w.ended[uint32(pid)] = reason
		select {
		case w.changed <- struct{}{}:
		default:
		}
		return
	}
	w.memory.read(message)
}

// reason waits a moment for why a process ended.
func (w *endWatch) reason(ctx context.Context, pid uint32, wait time.Duration) (reason crashreports.Reason, memory string, found bool) {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		w.access.Lock()
		reason, found = w.ended[pid]
		if found {
			memory = w.memory.take(pid)
		}
		w.access.Unlock()
		if found {
			return reason, memory, true
		}
		select {
		case <-w.changed:
		case <-deadline.C:
			return reason, "", false
		case <-ctx.Done():
			return reason, "", false
		}
	}
}

// watchEnd follows the two streams until the run is closed. What it answers is closed once they have
// begun, or will not.
func (r *Run) watchEnd() <-chan struct{} {
	begun := make(chan struct{})
	if r.device == nil {
		close(begun)
		return begun
	}
	r.end = newEndWatch()
	const kernel = 0
	var opening sync.WaitGroup
	follow := func(process func() (pid int, found bool)) {
		opening.Add(1)
		go func() {
			opened := sync.OnceFunc(opening.Done)
			defer opened()
			pid, found := process()
			if !found {
				return
			}
			stream, err := ostrace.Start(r.ctx, r.device, pid)
			if err != nil {
				return
			}
			opened()
			defer stream.Close()
			stop := context.AfterFunc(r.ctx, func() { stream.Close() })
			defer stop()
			for {
				entry, err := stream.Next()
				if err == nil {
					r.end.read(entry.Message)
					if pid == kernel {
						r.overLimit(entry.Message)
					}
				} else if !unreadable(err) {
					return
				}
			}
		}()
	}
	follow(func() (int, bool) { return kernel, true })
	follow(func() (int, bool) {
		processes, _ := apps.Processes(r.ctx, r.device)
		for _, process := range processes {
			if path.Base(process.Executable) == "runningboardd" {
				return int(process.PID), true
			}
		}
		return 0, false
	})
	go func() {
		opening.Wait()
		close(begun)
	}()
	return begun
}

// overLimit tells of memory over a limit that the process is not ended for.
func (r *Run) overLimit(message string) {
	said := memoryLimit.FindStringSubmatch(message)
	if said == nil || said[4] == "fatal" || said[1] != strconv.FormatUint(r.PID, 10) {
		return
	}
	r.log.add(KindState, "it uses more memory than its limit of "+said[3]+" MB, which it is not ended for", nil)
}

// endWait is how long the reason of an end is waited for: it is told within some milliseconds.
const endWait = 2 * time.Second

// loggedBack is how far back the device's log is looked at for the end of a process that just ended.
const loggedBack = 2 * time.Minute

// loggedReason finds the reason in the device's log, as when the connection was not there to hear it.
func (r *Run) loggedReason(ctx context.Context) (reason crashreports.Reason, memory string, found bool) {
	past, err := r.manager.Endings(ctx, EndingsQuery{Last: loggedBack, PID: uint32(r.PID), All: true})
	if err != nil || len(past.Endings) == 0 {
		return reason, "", false
	}
	last := past.Endings[len(past.Endings)-1]
	if last.Reason == nil {
		return reason, "", false
	}
	return *last.Reason, last.Memory, true
}

// crashSignals end a process that did wrong, and the device writes a report of each.
var crashSignals = regexp.MustCompile(`SIG(ABRT|SEGV|BUS|ILL|TRAP|FPE|SYS|QUIT)\b`)

// tellUnwritten adds that the device wrote no crash report, if its log says so. For the same process
// it need not be looked for any longer.
func (r *Run) tellUnwritten(ctx context.Context) bool {
	if r.end == nil || !crashSignals.MatchString(r.Status().Outcome) {
		return false
	}
	past, err := r.manager.Endings(ctx, EndingsQuery{Last: loggedBack, PID: uint32(r.PID), All: true})
	if err != nil || len(past.Endings) == 0 {
		return false
	}
	last := past.Endings[len(past.Endings)-1]
	if last.Unwritten == "" {
		return false
	}
	text := "the device wrote no crash report: " + unwrittenText(last.Unwritten)
	if len(last.Said) > 0 {
		text += "\nits libraries said: " + strings.Join(last.Said, "\n")
	}
	r.log.add(KindState, text, nil)
	return true
}

// tellWhy adds why the run's process ended, if somebody gave a reason, and answers whether there may be
// a crash report.
func (r *Run) tellWhy(ctx context.Context) (report bool) {
	if r.end == nil {
		return true
	}
	reason, memory, found := r.end.reason(ctx, uint32(r.PID), endWait)
	if !found {
		reason, memory, found = r.loggedReason(ctx)
	}
	if !found || reason.Namespace == crashreports.ReasonSignal || reason.Namespace == 0 {
		return true
	}
	text := "it was ended by " + reason.String()
	if memory != "" {
		text += "; " + memory
	}
	r.access.Lock()
	r.outcome = cmp.Or(r.outcome, "ended") + ": " + text
	r.access.Unlock()
	r.log.add(KindState, text, nil)
	return reason.Namespace != crashreports.ReasonJetsam && !reason.Expected()
}
