// Package crashreports reads the device's crash reports: the .ips files of
// its CrashReporter directory, which com.apple.crashreportcopymobile vends
// over AFC once com.apple.crashreportmover has moved pending reports there.
package crashreports

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/afc"
)

// The services as RSD lists them; lockdownd names them without the suffix
// (pymobiledevice3 776d601, pymobiledevice3/services/crash_reports.py:47-51).
const (
	MoverService = "com.apple.crashreportmover.shim.remote"
	CopyService  = "com.apple.crashreportcopymobile.shim.remote"

	// Extension is that of a report; the directory also holds other
	// diagnostics.
	Extension = ".ips"

	// headLength is how much of a report List reads for its summary: the
	// header line and the body's fields before its threads.
	headLength = 32 << 10
)

// Flush asks crashreportmover to move pending reports into the directory. The
// service writes "ping" once done (pymobiledevice3 776d601,
// pymobiledevice3/services/crash_reports.py:270-282; libimobiledevice
// c6f89de, tools/idevicecrashreport.c:235-262).
func Flush(ctx context.Context, device *coredevice.Device) error {
	conn, err := device.DialShim(ctx, MoverService)
	if err != nil {
		return E.Cause(err, "crashreports: connect to the mover")
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	var ack [4]byte
	if _, err = io.ReadFull(conn.Conn(), ack[:]); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return E.Cause(err, "crashreports: wait for the mover")
	}
	if string(ack[:]) != "ping" {
		return E.New("crashreports: the mover answered ", strconv.Quote(string(ack[:])))
	}
	return nil
}

// Open vends the crash reports directory over AFC.
func Open(ctx context.Context, device *coredevice.Device) (*afc.Client, error) {
	conn, err := device.DialShim(ctx, CopyService)
	if err != nil {
		return nil, E.Cause(err, "crashreports: connect")
	}
	return afc.New(conn.Conn()), nil
}

// Report summarizes a .ips file.
type Report struct {
	// Name is the file's name.
	Name string
	// Process is the name of the process that crashed.
	Process  string
	BundleID string
	Date     time.Time
	// BugType is Apple's kind of report: 309 for a crash, 298 for a jetsam
	// event.
	BugType    string
	OSVersion  string
	AppVersion string
	PID        int
	// Exception is the Mach exception and signal, such as "EXC_CRASH
	// (SIGABRT)", with its subtype when there is one.
	Exception string
	// Termination says why the process ended, such as "Abort trap: 6".
	Termination string
}

// CheckName requires a report's name to be a plain file name.
func CheckName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return E.New("crashreports: ", strconv.Quote(name), " is not a report's name")
	}
	return nil
}

// A .ips file holds a JSON header line, then a JSON body (Apple TN2151
// successor "Examining the fields in a crash report"): the header carries the
// app's name, bundle ID, version and the time; the body carries the process,
// exception and termination before its threads (iPhone18,2, iOS 27.0.1
// 24A446).
type header struct {
	Name         string `json:"name"`
	AppName      string `json:"app_name"`
	BundleID     string `json:"bundleID"`
	Incident     string `json:"incident_id"`
	Timestamp    string `json:"timestamp"`
	BugType      string `json:"bug_type"`
	OSVersion    string `json:"os_version"`
	AppVersion   string `json:"app_version"`
	BuildVersion string `json:"build_version"`
	Simulated    int    `json:"is_simulated"`
}

type exception struct {
	Type    string `json:"type"`
	Signal  string `json:"signal"`
	Subtype string `json:"subtype"`
	Codes   string `json:"codes"`
}

type termination struct {
	Namespace string   `json:"namespace"`
	Code      int64    `json:"code"`
	Indicator string   `json:"indicator"`
	Reasons   []string `json:"reasons"`
}

// A report is named after its process and time, as Example-2026-11-07-101112.ips
// or SFA-sos.json-2026-11-07-175300.000.ips.
var namedAt = regexp.MustCompile(`-\d{4}-\d{2}-\d{2}-\d{6}(\.\d+)?$`)

func processOfName(name string) string {
	return namedAt.ReplaceAllString(strings.TrimSuffix(name, Extension), "")
}

var timestampLayouts = []string{"2006-01-02 15:04:05.00 -0700", "2006-01-02 15:04:05.000 -0700", "2006-01-02 15:04:05 -0700"}

// ParseReport summarizes a report from its text, or from the start of it:
// the body's fields are read up to where the text ends.
func ParseReport(name string, data []byte) (Report, error) {
	report := Report{Name: name}
	line, body, _ := bytes.Cut(data, []byte("\n"))
	var head header
	if err := json.Unmarshal(line, &head); err != nil {
		return report, E.Cause(err, "crashreports: read the header of ", name)
	}
	report.Process = head.Name
	if report.Process == "" {
		report.Process = head.AppName
	}
	if report.Process == "" {
		report.Process = processOfName(name)
	}
	report.BundleID = head.BundleID
	report.BugType = head.BugType
	report.OSVersion = head.OSVersion
	report.AppVersion = head.AppVersion
	if head.AppVersion != "" && head.BuildVersion != "" && head.BuildVersion != head.AppVersion {
		report.AppVersion += " (" + head.BuildVersion + ")"
	}
	for _, layout := range timestampLayouts {
		if at, err := time.Parse(layout, head.Timestamp); err == nil {
			report.Date = at
			break
		}
	}
	report.readBody(body)
	return report, nil
}

// readBody takes the fields it knows from the body's top level, until the
// text ends or runs out.
func (r *Report) readBody(body []byte) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return
		}
		key, _ := token.(string)
		switch key {
		case "procName":
			var value string
			if decoder.Decode(&value) == nil && r.Process == "" {
				r.Process = value
			}
		case "pid":
			var value int
			if decoder.Decode(&value) == nil {
				r.PID = value
			}
		case "exception":
			var value exception
			if decoder.Decode(&value) == nil {
				r.Exception = value.String()
			}
		case "termination":
			var value termination
			if decoder.Decode(&value) == nil {
				r.Termination = value.String()
			}
		case "panicString":
			var value string
			if decoder.Decode(&value) == nil {
				what, process, pid := panicked(value)
				r.Exception, r.PID = what, pid
				if process != "" {
					r.Process = process
				}
			}
			return
		case "threads", "usedImages":
			return
		default:
			var skipped json.RawMessage
			if decoder.Decode(&skipped) != nil {
				return
			}
		}
	}
}

func (e exception) String() string {
	text := e.Type
	if e.Signal != "" {
		text += " (" + e.Signal + ")"
	}
	if e.Subtype != "" {
		text += ": " + e.Subtype
	}
	return text
}

func (t termination) String() string {
	var parts []string
	if t.Namespace != "" {
		parts = append(parts, t.Namespace+" "+strconv.FormatInt(t.Code, 10))
	}
	detail := t.Indicator
	if detail == "" {
		detail = strings.Join(t.Reasons, "; ")
	}
	if detail != "" {
		parts = append(parts, detail)
	}
	return strings.Join(parts, ": ")
}

const (
	// listConnections is how many connections read reports at a time: each takes four exchanges with
	// the device, so 232 of them took 22 s one after another over Wi-Fi.
	listConnections = 6
	// listAlone is how many are read on one connection, as more would cost more to open.
	listAlone = 8
)

// Folder is the directory of reports as List reads it: an *afc.Client.
type Folder interface {
	ReadDirectory(path string) ([]string, error)
	ReadHead(path string, limit int) ([]byte, error)
	Close() error
}

// Lister lists the reports of a device. It remembers what it read of them, as a report does not
// change once it is there.
type Lister struct {
	access sync.Mutex
	known  map[string]Report
}

// List summarizes the reports in the directory, newest first. open vends the directory once more.
func (l *Lister) List(files Folder, open func() (Folder, error)) ([]Report, error) {
	all, err := files.ReadDirectory("/")
	if err != nil {
		return nil, E.Cause(err, "crashreports: list")
	}
	l.access.Lock()
	defer l.access.Unlock()
	known := make(map[string]Report, len(all))
	var unread []string
	for _, name := range all {
		if !strings.HasSuffix(name, Extension) {
			continue
		}
		if report, is := l.known[name]; is {
			known[name] = report
		} else {
			unread = append(unread, name)
		}
	}
	// What was removed is forgotten.
	l.known = known
	read, err := readHeads(files, open, unread)
	reports := make([]Report, 0, len(known)+len(read))
	for _, report := range known {
		reports = append(reports, report)
	}
	for _, one := range read {
		if one.whole {
			known[one.report.Name] = one.report
		}
		reports = append(reports, one.report)
	}
	if err != nil {
		return nil, err
	}
	sortReports(reports)
	return reports, nil
}

type readReport struct {
	report Report
	// whole tells that its header could be read.
	whole bool
}

// readHeads summarizes the reports of these names, those that are still there.
func readHeads(files Folder, open func() (Folder, error), names []string) (read []readReport, err error) {
	var access sync.Mutex
	var next int
	var failure error
	work := func(files Folder) {
		for {
			access.Lock()
			if next >= len(names) || failure != nil {
				access.Unlock()
				return
			}
			name := names[next]
			next++
			access.Unlock()
			head, err := files.ReadHead("/"+name, headLength)
			if err != nil {
				if afc.IsNotFound(err) {
					continue
				}
				access.Lock()
				failure = E.Cause(err, "crashreports: read ", name)
				access.Unlock()
				return
			}
			report, err := ParseReport(name, head)
			if err != nil {
				report = Report{Name: name, Process: processOfName(name)}
			}
			access.Lock()
			read = append(read, readReport{report, err == nil})
			access.Unlock()
		}
	}
	var workers sync.WaitGroup
	if len(names) > listAlone && open != nil {
		for range listConnections - 1 {
			workers.Go(func() {
				// Without another connection the first one reads them all.
				if more, err := open(); err == nil {
					work(more)
					_ = more.Close()
				}
			})
		}
	}
	work(files)
	workers.Wait()
	return read, failure
}

// sortReports puts the newest first.
func sortReports(reports []Report) {
	slices.SortStableFunc(reports, func(a, b Report) int { return cmp.Or(b.Date.Compare(a.Date), strings.Compare(b.Name, a.Name)) })
}

// Read answers a report's text.
func Read(files *afc.Client, name string) ([]byte, error) {
	if err := CheckName(name); err != nil {
		return nil, err
	}
	data, err := files.ReadFile("/" + name)
	if err != nil {
		return nil, E.Cause(err, "crashreports: read ", name)
	}
	return data, nil
}

// Remove deletes a report.
func Remove(files *afc.Client, name string) error {
	if err := CheckName(name); err != nil {
		return err
	}
	if err := files.Remove("/" + name); err != nil {
		return E.Cause(err, "crashreports: remove ", name)
	}
	return nil
}

// Group is reports that tell of the same, the newest first.
type Group []Report

// Groups puts reports together that are of one kind, process, exception and end, the most frequent
// first, as Xcode's Organizer does with those of many devices.
func Groups(reports []Report) []Group {
	at := make(map[[5]string]int)
	var groups []Group
	for _, report := range reports {
		// Where in memory it happened differs each time.
		what := addresses.ReplaceAllString(report.Exception, "0x")
		key := [5]string{report.BugType, report.Process, report.AppVersion, what, report.Termination}
		index, known := at[key]
		if !known {
			index = len(groups)
			at[key] = index
			groups = append(groups, nil)
		}
		groups[index] = append(groups[index], report)
	}
	slices.SortStableFunc(groups, func(a, b Group) int { return len(b) - len(a) })
	return groups
}

var addresses = regexp.MustCompile(`0x[0-9a-fA-F]+`)

// Describe spells a report on one line.
func Describe(report Report) string {
	var text strings.Builder
	text.WriteString(report.Name)
	if !report.Date.IsZero() {
		// Reports of one device carry different offsets, so the offset shows
		// why a later hour can sort below an earlier one.
		text.WriteString("  " + report.Date.Format("2006-01-02 15:04:05 -0700"))
	}
	kind := KindName(report.BugType)
	if kind == "" {
		kind = strings.TrimSpace("report " + report.BugType)
	}
	text.WriteString("  " + kind + "  " + report.Process)
	if report.PID != 0 {
		fmt.Fprintf(&text, "[%d]", report.PID)
	}
	if report.BundleID != "" {
		text.WriteString(" " + report.BundleID)
	}
	if report.AppVersion != "" {
		text.WriteString(" " + report.AppVersion)
	}
	if report.Exception != "" {
		text.WriteString("  " + report.Exception)
	}
	if report.Termination != "" {
		text.WriteString("  " + report.Termination)
	}
	return text.String()
}

// crashesKept is how many crash reports of one process the device keeps. With that many there it writes
// another only now and then, picked at random; else "Log limit exceeded" (iOS 27.0.1).
const crashesKept = 25

// Full names the processes of which the device has so many crash reports that it hardly writes more.
func Full(reports []Report) []string {
	counts := make(map[string]int)
	for _, report := range reports {
		if report.BugType == KindCrash {
			counts[report.Process]++
		}
	}
	var full []string
	for process, count := range counts {
		if count >= crashesKept {
			full = append(full, process)
		}
	}
	slices.Sort(full)
	return full
}
