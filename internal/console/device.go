package console

import (
	"context"
	_ "embed"
	"errors"
	"html/template"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
	"github.com/swipt-automation/swipt/internal/coredevice/ostrace"
	"github.com/swipt-automation/swipt/internal/devtools"
	"github.com/swipt-automation/swipt/internal/unifiedlog"
)

// The device page shows what is of the device and not of a run: what it logged before now, as Console
// does, and its crash reports, as Xcode's window of devices does.

//go:embed device.html
var deviceSource string

var devicePage = template.Must(template.New("device").Parse(deviceSource))

// DevicePath is where the page is served.
const DevicePath = Path + "/device/"

const (
	// logEntriesMost is how many entries the page is given, the newest.
	logEntriesMost = 5000
	// logBackMost is how far back the page may look.
	logBackMost = 7 * 24 * time.Hour
	// logWithin bounds reading a log: the first time the texts of the system's entries are fetched.
	logWithin = 10 * time.Minute
)

type logAnswer struct {
	Entries []logEntry `json:"entries"`
	// Left tells that there were more, which came before these.
	Left bool   `json:"left,omitempty"`
	Now  string `json:"now,omitempty"`
	// From is since when the device has its log, if that is later than what was asked for.
	From string `json:"from,omitempty"`
	// Unread is why a part of it could not be read.
	Unread string `json:"unread,omitempty"`
	Error  string `json:"error,omitempty"`
}

type logEntry struct {
	Time      string `json:"time"`
	Kind      string `json:"kind"`
	Level     string `json:"level"`
	Process   string `json:"process"`
	PID       uint32 `json:"pid"`
	Thread    string `json:"thread,omitempty"`
	Activity  uint64 `json:"activity,omitempty"`
	Library   string `json:"library,omitempty"`
	Subsystem string `json:"subsystem,omitempty"`
	Category  string `json:"category,omitempty"`
	Text      string `json:"text"`
	Place     string `json:"place,omitempty"`
}

type endingsAnswer struct {
	Endings []endingLine `json:"endings"`
	Now     string       `json:"now,omitempty"`
	From    string       `json:"from,omitempty"`
	Unread  string       `json:"unread,omitempty"`
	Error   string       `json:"error,omitempty"`
}

type endingLine struct {
	Time    string `json:"time"`
	Process string `json:"process"`
	PID     uint32 `json:"pid"`
	App     bool   `json:"app,omitempty"`
	Why     string `json:"why"`
	// Wrong tells that it is one to look into.
	Wrong  bool   `json:"wrong,omitempty"`
	Ran    string `json:"ran"`
	Report string `json:"report,omitempty"`
	// Unwritten tells that the device wrote no report of a crash.
	Unwritten bool `json:"unwritten,omitempty"`
}

type reportsAnswer struct {
	Reports []reportLine `json:"reports"`
	// Full are the processes of which the device hardly writes more crash reports, as it has so many.
	Full  []string `json:"full,omitempty"`
	Error string   `json:"error,omitempty"`
}

type reportLine struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Process string `json:"process"`
	Version string `json:"version,omitempty"`
	Date    string `json:"date,omitempty"`
	What    string `json:"what,omitempty"`
}

type reportAnswer struct {
	Text string `json:"text,omitempty"`
	// Lacks tells that functions of the system's have no name here.
	Lacks string `json:"lacks,omitempty"`
	Error string `json:"error,omitempty"`
}

func (c *console) serveDevice(w http.ResponseWriter, r *http.Request, name string) {
	switch name {
	case "file":
		c.serveReportFile(w, r)
		return
	case "names":
		c.serveNamedReport(w, r)
		return
	case "diagnostics":
		c.serveDiagnostics(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "the device's page is read with GET", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), logWithin)
	defer cancel()
	switch name {
	case "":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
		_ = devicePage.Execute(w, struct{ Token, Base, Console string }{c.options.Token, DevicePath, Path + "/"})
	case "log":
		answer, err := c.pastLog(ctx, r)
		if err != nil {
			answer = logAnswer{Entries: []logEntry{}, Error: err.Error()}
		}
		writeJSON(w, http.StatusOK, answer)
	case "endings":
		answer := endingsAnswer{Endings: []endingLine{}}
		back := time.Duration(queryNumber(r.URL.Query().Get("last"), exitsBack.Seconds(), 1, logBackMost.Seconds()) * float64(time.Second))
		found, err := c.options.Developer.Endings(ctx, devtools.EndingsQuery{Last: back, All: r.URL.Query().Get("all") != ""})
		if err != nil {
			answer.Error = err.Error()
		} else {
			answer.fill(found)
		}
		writeJSON(w, http.StatusOK, answer)
	case "reports":
		answer := reportsAnswer{Reports: []reportLine{}}
		reports, err := c.options.Developer.Reports(ctx)
		if err != nil {
			answer.Error = err.Error()
		}
		for _, report := range reports {
			answer.Reports = append(answer.Reports, reportLineOf(report))
		}
		answer.Full = crashreports.Full(reports)
		writeJSON(w, http.StatusOK, answer)
	case "report":
		query := r.URL.Query()
		var answer reportAnswer
		data, err := c.options.Developer.ReadReport(ctx, query.Get("name"))
		if err == nil {
			answer.Text, answer.Lacks, err = c.options.Developer.NamedReport(ctx, data, false, reportOptions(r), "")
		}
		if err != nil {
			answer.Error = err.Error()
		}
		writeJSON(w, http.StatusOK, answer)
	default:
		http.NotFound(w, r)
	}
}

// reportFileMost is how large a report's file may be.
const reportFileMost = 64 << 20

// serveReportFile writes out a report that the page was given as a file.
func (c *console) serveReportFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "a file is sent with POST", http.StatusMethodNotAllowed)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "another page may not send files here", http.StatusForbidden)
		return
	}
	var answer reportAnswer
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, reportFileMost))
	if err == nil {
		answer.Text, answer.Lacks, err = c.options.Developer.NamedReport(r.Context(), data, true, reportOptions(r), "")
	}
	if err != nil {
		answer.Error = err.Error()
	}
	writeJSON(w, http.StatusOK, answer)
}

func reportOptions(r *http.Request) crashreports.ReadOptions {
	query := r.URL.Query()
	return crashreports.ReadOptions{Short: query.Get("full") == "", Process: query.Get("process")}
}

// serveNamedReport writes out a report of the device's, or the one that is sent, after the names it lacks
// were read from the device, for which an app is started.
func (c *console) serveNamedReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "names are read with POST", http.StatusMethodNotAllowed)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "another page may not have apps started here", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), namesWithin)
	defer cancel()
	var answer reportAnswer
	name, bundle := r.URL.Query().Get("name"), strings.TrimSpace(r.URL.Query().Get("bundle"))
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, reportFileMost))
	if err == nil && name != "" {
		data, err = c.options.Developer.ReadReport(ctx, name)
	}
	switch {
	case err != nil:
	case bundle == "":
		err = errors.New("name an app that is signed for development")
	default:
		answer.Text, answer.Lacks, err = c.options.Developer.NamedReport(ctx, data, name == "", reportOptions(r), bundle)
	}
	if err != nil {
		answer.Error = err.Error()
	}
	writeJSON(w, http.StatusOK, answer)
}

// namesWithin is how long the names of a report's libraries may take.
const namesWithin = 6 * time.Minute

// serveDiagnostics asks an app for what MetricKit has of it, for which the app is started.
func (c *console) serveDiagnostics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "an app is asked with POST", http.StatusMethodNotAllowed)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "another page may not have apps asked here", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), logWithin)
	defer cancel()
	query := r.URL.Query()
	var answer reportAnswer
	data, file, err := c.options.Developer.Diagnostics(ctx, query.Get("bundle"), nil)
	switch {
	case err != nil:
	case len(data) == 0:
		answer.Text = "MetricKit has delivered nothing. An app that asks for the first time becomes known to it by that: what happens from now on is delivered, a crash at the next start."
	default:
		answer.Text, err = c.options.Developer.ReportFile(data, crashreports.ReadOptions{Short: true, Process: query.Get("process")})
		if file != "" {
			answer.Text = "Saved as " + file + "\n" + answer.Text
		}
	}
	if err != nil {
		answer.Error = err.Error()
	}
	writeJSON(w, http.StatusOK, answer)
}

// exitsBack is how far back endings are looked for unless told otherwise.
const exitsBack = 2 * time.Hour

func (a *endingsAnswer) fill(found *devtools.Endings) {
	a.Now = found.Now.Format("2006-01-02 15:04:05")
	if !found.From.IsZero() {
		a.From = found.From.Format("2006-01-02 15:04:05")
	}
	if found.Unread != nil {
		a.Unread = found.Unread.Error()
	}
	// The newest come first, as the reports do.
	for _, ending := range slices.Backward(found.Endings) {
		a.Endings = append(a.Endings, endingLine{
			Time: ending.Time.Format("2006-01-02 15:04:05"), Process: ending.Label, PID: ending.PID, App: ending.App != "", Why: ending.Why(),
			Wrong: ending.Wrong(), Ran: ending.RanText(), Report: ending.Report, Unwritten: ending.Unwritten != "",
		})
	}
}

func reportLineOf(report crashreports.Report) reportLine {
	line := reportLine{Name: report.Name, Kind: crashreports.KindName(report.BugType), Process: report.Process, Version: report.AppVersion, What: report.Exception}
	if line.Kind == "" {
		line.Kind = "report " + report.BugType
	}
	if report.Termination != "" {
		line.What = strings.TrimPrefix(line.What+" · "+report.Termination, " · ")
	}
	if !report.Date.IsZero() {
		line.Date = report.Date.Format("2006-01-02 15:04:05")
	}
	return line
}

// pastLog answers the entries that a request asks for: of the last so many seconds, or of those before
// a report was written.
func (c *console) pastLog(ctx context.Context, r *http.Request) (answer logAnswer, err error) {
	asked := r.URL.Query()
	query := devtools.LogQuery{
		Process: asked.Get("process"), Subsystem: asked.Get("subsystem"), Contains: asked.Get("contains"),
		Activities: asked.Get("activities") != "", Signposts: asked.Get("signposts") != "", Count: logEntriesMost + 1,
	}
	if level := asked.Get("level"); level != "" {
		least, known := ostrace.ParseLevel(level)
		if !known {
			return answer, E.New("unknown level ", strconv.Quote(level))
		}
		query.Least = &least
	}
	back := time.Duration(queryNumber(asked.Get("last"), 60, 1, logBackMost.Seconds()) * float64(time.Second))
	if name := asked.Get("report"); name != "" {
		reports, err := c.options.Developer.Reports(ctx)
		if err != nil {
			return answer, err
		}
		at := slices.IndexFunc(reports, func(report crashreports.Report) bool { return report.Name == name })
		if at < 0 || reports[at].Date.IsZero() {
			return answer, E.New("no report ", strconv.Quote(name), " with a time")
		}
		query.Since, query.Until = reports[at].Date.Add(-back), reports[at].Date.Add(2*time.Second)
		if query.Process == "" {
			if query.PID = reports[at].PID; query.PID == 0 {
				query.Process = reports[at].Process
			}
		}
	} else if text := asked.Get("until"); text != "" {
		// A time is as the page was given it, which is the device's own.
		now, err := c.options.Developer.DeviceTime(ctx)
		if err != nil {
			return answer, err
		}
		until, err := time.ParseInLocation("2006-01-02 15:04:05", text, now.Location())
		if err != nil {
			return answer, E.New(strconv.Quote(text), " is no time")
		}
		query.Since, query.Until = until.Add(-back), until.Add(2*time.Second)
		query.PID = int(queryNumber(asked.Get("pid"), 0, 0, 1<<31-1))
	} else {
		query.Last = back
	}
	past, err := c.options.Developer.PastLog(ctx, query)
	if err != nil {
		return answer, err
	}
	entries := past.Entries
	if past.Unread != nil {
		answer.Unread = past.Unread.Error()
	}
	answer.Now = past.Now.Format("2006-01-02 15:04:05")
	if !past.From.IsZero() {
		answer.From = past.From.Format("2006-01-02 15:04:05")
	}
	if answer.Left = len(entries) > logEntriesMost; answer.Left {
		entries = entries[len(entries)-logEntriesMost:]
	}
	answer.Entries = make([]logEntry, 0, len(entries))
	for index := range entries {
		answer.Entries = append(answer.Entries, c.logEntryOf(&entries[index]))
	}
	return answer, nil
}

func (c *console) logEntryOf(entry *unifiedlog.Entry) logEntry {
	out := logEntry{
		Time: entry.Time.Format("2006-01-02 15:04:05.000000"), Kind: entry.Kind.String(), Process: entry.Name(), PID: entry.PID, Activity: entry.Activity,
		Subsystem: entry.Subsystem, Category: entry.Category, Text: entry.Message, Place: c.options.Developer.LogPlace(entry.ImageUUID.String(), entry.ImageOffset),
	}
	if entry.Thread != 0 {
		out.Thread = "0x" + strconv.FormatUint(entry.Thread, 16)
	}
	if entry.Image != "" {
		out.Library = path.Base(entry.Image)
	}
	switch entry.Kind {
	case unifiedlog.KindLog:
		out.Level = ostrace.Level(entry.Level).String()
	case unifiedlog.KindSignpost:
		out.Text = strings.TrimSpace(entry.Signpost.Phase + " " + entry.Signpost.Name + "  " + entry.Message)
	case unifiedlog.KindLoss:
		out.Text = strconv.FormatUint(entry.Lost, 10) + " entries were lost"
	}
	return out
}
