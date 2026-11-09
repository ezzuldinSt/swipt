// Package crashreports reads the device's crash reports: the .ips files of
// its CrashReporter directory, which com.apple.crashreportcopymobile vends
// over AFC once com.apple.crashreportmover has moved pending reports there.
package crashreports

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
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
	Timestamp    string `json:"timestamp"`
	BugType      string `json:"bug_type"`
	OSVersion    string `json:"os_version"`
	AppVersion   string `json:"app_version"`
	BuildVersion string `json:"build_version"`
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

// List summarizes the reports in the directory, newest first.
func List(files *afc.Client) ([]Report, error) {
	names, err := files.ReadDirectory("/")
	if err != nil {
		return nil, E.Cause(err, "crashreports: list")
	}
	reports := make([]Report, 0, len(names))
	for _, name := range names {
		if !strings.HasSuffix(name, Extension) {
			continue
		}
		head, err := files.ReadHead("/"+name, headLength)
		if err != nil {
			if afc.IsNotFound(err) {
				continue
			}
			return nil, E.Cause(err, "crashreports: read ", name)
		}
		report, err := ParseReport(name, head)
		if err != nil {
			report = Report{Name: name, Process: processOfName(name)}
		}
		reports = append(reports, report)
	}
	slicesSortReports(reports)
	return reports, nil
}

func slicesSortReports(reports []Report) {
	for index := 1; index < len(reports); index++ {
		for at := index; at > 0 && after(reports[at], reports[at-1]); at-- {
			reports[at], reports[at-1] = reports[at-1], reports[at]
		}
	}
}

func after(a, b Report) bool {
	if !a.Date.Equal(b.Date) {
		return a.Date.After(b.Date)
	}
	return a.Name > b.Name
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

// Describe spells a report on one line.
func Describe(report Report) string {
	var text strings.Builder
	text.WriteString(report.Name)
	if !report.Date.IsZero() {
		// Reports of one device carry different offsets, so the offset shows
		// why a later hour can sort below an earlier one.
		text.WriteString("  " + report.Date.Format("2006-01-02 15:04:05 -0700"))
	}
	text.WriteString("  " + report.Process)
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
