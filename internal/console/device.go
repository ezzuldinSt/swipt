package console

import (
	"context"
	_ "embed"
	"html/template"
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

type reportsAnswer struct {
	Reports []reportLine `json:"reports"`
	Error   string       `json:"error,omitempty"`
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
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
}

func (c *console) serveDevice(w http.ResponseWriter, r *http.Request, name string) {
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
	case "reports":
		answer := reportsAnswer{Reports: []reportLine{}}
		reports, err := c.options.Developer.Reports(ctx)
		if err != nil {
			answer.Error = err.Error()
		}
		for _, report := range reports {
			answer.Reports = append(answer.Reports, reportLineOf(report))
		}
		writeJSON(w, http.StatusOK, answer)
	case "report":
		query := r.URL.Query()
		text, err := c.options.Developer.ReportText(ctx, query.Get("name"), crashreports.ReadOptions{Short: query.Get("full") == "", Process: query.Get("process")})
		answer := reportAnswer{Text: text}
		if err != nil {
			answer.Error = err.Error()
		}
		writeJSON(w, http.StatusOK, answer)
	default:
		http.NotFound(w, r)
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
