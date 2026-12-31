package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
	"github.com/swipt-automation/swipt/internal/coredevice/ostrace"
	"github.com/swipt-automation/swipt/internal/device"
	"github.com/swipt-automation/swipt/internal/devtools"

	"github.com/nekohasekai/go-sdk/mcp"
)

const (
	// beforeCrash is how far back the log of a crash goes, and afterCrash how much after it: what the
	// process logged last has the time of the crash itself.
	beforeCrash = 30 * time.Second
	afterCrash  = 2 * time.Second

	// reportsCount is how many reports a list has.
	reportsCount = 100
)

func (s *Server) logs(ctx context.Context, req *mcp.CallToolRequest, input logsInput) (*mcp.CallToolResult, any, error) {
	if input.PID < 0 || input.Count < 0 {
		return nil, nil, E.New("pid and count must be positive")
	}
	if input.Count == 0 {
		input.Count = logsCount
	}
	var least *ostrace.Level
	if input.Level != "" {
		level, known := ostrace.ParseLevel(input.Level)
		if !known {
			return nil, nil, E.New("unknown level ", strconv.Quote(input.Level), "; the levels are debug, info, default, error and fault")
		}
		least = &level
	}
	if input.Last != "" || input.Since != "" || input.Crash != "" {
		return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
			text, err := s.pastLog(ctx, input, least)
			if err != nil {
				return nil, nil, err
			}
			return textResult(text), nil, nil
		})
	}
	if input.Until != "" || input.Save != "" || input.Activities || input.Signposts {
		return nil, nil, E.New("until, save, activities and signposts are for the past log: give last or since with them")
	}
	phone, err := s.phone()
	if err != nil {
		return nil, nil, err
	}
	filter := device.LogFilter{Process: input.Process, Subsystem: input.Subsystem, Category: input.Category, PID: input.PID, Least: least}
	duration := logsDuration
	if input.DurationMs != 0 {
		if input.DurationMs < 0 || input.DurationMs > float64(logsLongest/time.Millisecond) {
			return nil, nil, E.New("durationMs must be between 1 and ", logsLongest/time.Millisecond)
		}
		duration = time.Duration(input.DurationMs * float64(time.Millisecond))
	}
	contains := strings.ToLower(input.Contains)
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		ctx, cancel := context.WithTimeout(ctx, duration)
		defer cancel()
		defer context.AfterFunc(s.ctx, cancel)()
		var access sync.Mutex
		var lines []string
		err := phone.Logs(ctx, filter, func(entry ostrace.Entry) {
			if contains != "" && !strings.Contains(strings.ToLower(entry.Message), contains) {
				return
			}
			access.Lock()
			defer access.Unlock()
			if len(lines) >= input.Count {
				return
			}
			lines = append(lines, s.logEntryText(entry, input.Details))
			if len(lines) >= input.Count {
				cancel()
			}
		})
		access.Lock()
		defer access.Unlock()
		if err != nil && ctx.Err() == nil {
			return nil, nil, err
		}
		if len(lines) == 0 {
			return textResult("no entries in " + duration.String()), nil, nil
		}
		return textResult(newestLines(lines)), nil, nil
	})
}

// newestLines puts lines together, the last ones if they are more than an answer may hold.
func newestLines(lines []string) string {
	size, from := 0, len(lines)
	for from > 0 && size+len(lines[from-1])+1 <= outputBytes {
		from--
		size += len(lines[from]) + 1
	}
	if from == len(lines) && from > 0 {
		// One entry that is longer than all may be.
		from--
		return strings.ToValidUTF8(lines[from][:outputBytes], "") + "…"
	}
	text := strings.Join(lines[from:], "\n")
	if from > 0 {
		text = fmt.Sprintf("… %d earlier entries left out: filter them, or ask for a shorter time\n", from) + text
	}
	return text
}

// logEntryText writes an entry of the live log in a line, with where in the source it was logged if a
// build on this computer tells.
func (s *Server) logEntryText(entry ostrace.Entry, details bool) string {
	var line strings.Builder
	line.WriteString(entry.Time.Format("15:04:05.000000") + " " + entry.Process + "[" + strconv.FormatUint(uint64(entry.PID), 10))
	if details {
		line.WriteString(":0x" + strconv.FormatUint(entry.Thread, 16))
	}
	line.WriteString("] <" + entry.Level.String() + ">")
	if entry.Subsystem != "" || entry.Category != "" {
		fmt.Fprintf(&line, " [%s:%s]", entry.Subsystem, entry.Category)
	}
	message := entry.Message
	if s.options.Developer != nil {
		message = s.options.Developer.IssueText(entry.Subsystem, entry.Image, message)
	}
	line.WriteString(" " + strings.ReplaceAll(message, "\n", "\n    "))
	if details {
		if entry.Activity != 0 {
			line.WriteString("  {activity " + strconv.FormatUint(entry.Activity, 10) + "}")
		}
		if entry.Image != "" && entry.Image != entry.Executable {
			line.WriteString("  (" + filepath.Base(filepath.FromSlash(entry.Image)) + ")")
		}
	}
	if s.options.Developer != nil {
		if place := s.options.Developer.LogPlace(entry.ImageUUID.String(), uint64(entry.ImageOffset)); place != "" {
			line.WriteString("  (" + place + ")")
		}
	}
	return line.String()
}

// pastLog answers what was logged before now.
func (s *Server) pastLog(ctx context.Context, input logsInput, least *ostrace.Level) (string, error) {
	developer, err := s.developer()
	if err != nil {
		return "", err
	}
	query := devtools.LogQuery{
		Process: input.Process, PID: input.PID, Subsystem: input.Subsystem, Category: input.Category, Contains: input.Contains, Least: least,
		Activities: input.Activities, Signposts: input.Signposts, Count: input.Count,
	}
	if input.Last != "" {
		if query.Last, err = parseSpan(input.Last); err != nil {
			return "", err
		}
	}
	about := ""
	switch {
	case input.Crash != "":
		if input.Since != "" || input.Until != "" {
			return "", E.New("crash tells the time itself: last says how far before it to begin")
		}
		report, err := s.reportNamed(ctx, input.Crash)
		if err != nil {
			return "", err
		}
		if report.Date.IsZero() {
			return "", E.New(input.Crash, " does not tell when it was")
		}
		if query.Last == 0 {
			query.Last = beforeCrash
		}
		query.Since, query.Until, query.Last = report.Date.Add(-query.Last), report.Date.Add(afterCrash), 0
		if query.PID == 0 && query.Process == "" {
			if query.PID = report.PID; query.PID == 0 {
				query.Process = report.Process
			}
		}
		about = "before " + input.Crash
	case input.Since != "":
		now, err := developer.DeviceTime(ctx)
		if err != nil {
			return "", err
		}
		if query.Since, err = parseMoment(input.Since, now); err != nil {
			return "", err
		}
		if input.Until != "" {
			if query.Until, err = parseMoment(input.Until, now); err != nil {
				return "", err
			}
			if !query.Until.After(query.Since) {
				return "", E.New("until is not after since")
			}
		}
		query.Last = 0
	}
	if input.Save != "" {
		since := query.Since
		if query.Last > 0 {
			now, err := developer.DeviceTime(ctx)
			if err != nil {
				return "", err
			}
			since = now.Add(-query.Last)
		}
		size, err := developer.SaveLog(ctx, since, input.Save)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("saved the log since %s, %d MB, in %s", since.Format("2006-01-02 15:04:05 -0700"), size>>20, input.Save), nil
	}
	past, err := developer.PastLog(ctx, query)
	if err != nil {
		return "", err
	}
	entries, reaches := past.Entries, ""
	if !past.From.IsZero() {
		reaches = "the device has its log since " + past.From.Format("2006-01-02 15:04:05") + "; of before that, it keeps only some errors and faults"
	}
	if len(entries) == 0 {
		return strings.TrimSpace("no such entries "+about) + "; on the device it is " + past.Now.Format("2006-01-02 15:04:05") + strings.TrimSuffix("\n"+reaches, "\n"), nil
	}
	lines := make([]string, 0, len(entries)+1)
	if reaches != "" && len(entries) < query.Count {
		lines = append(lines, "("+reaches+")")
	}
	if past.Unread != nil {
		lines = append(lines, "(a part of the log could not be read: "+past.Unread.Error()+")")
	}
	day := ""
	for index := range entries {
		if date := entries[index].Time.Format("2006-01-02 -0700"); date != day {
			day = date
			lines = append(lines, "— "+date)
		}
		lines = append(lines, developer.PastLogText(&entries[index], input.Details))
	}
	if len(entries) == query.Count {
		lines[0] = "… only the newest " + strconv.Itoa(query.Count) + " entries; count asks for more\n" + lines[0]
	}
	return newestLines(lines), nil
}

// listReports lists the device's reports, and readReport reads one.
func (s *Server) listReports(ctx context.Context) ([]crashreports.Report, error) {
	if s.options.Developer != nil {
		return s.options.Developer.Reports(ctx)
	}
	phone, err := s.phone()
	if err != nil {
		return nil, err
	}
	return phone.CrashReports(ctx)
}

func (s *Server) readReport(ctx context.Context, name string) ([]byte, error) {
	if s.options.Developer != nil {
		return s.options.Developer.ReadReport(ctx, name)
	}
	phone, err := s.phone()
	if err != nil {
		return nil, err
	}
	return phone.CrashReport(ctx, name)
}

// reportNamed finds a report in the device's list.
func (s *Server) reportNamed(ctx context.Context, name string) (crashreports.Report, error) {
	reports, err := s.listReports(ctx)
	if err != nil {
		return crashreports.Report{}, err
	}
	for _, report := range reports {
		if report.Name == name {
			return report, nil
		}
	}
	return crashreports.Report{}, E.New("no report ", strconv.Quote(name), "; crash_reports lists them")
}

// parseSpan reads a length of time: 90s, 5m, 2h, 1d or 1h30m.
func parseSpan(text string) (time.Duration, error) {
	if days, found := strings.CutSuffix(text, "d"); found {
		if count, err := strconv.ParseFloat(days, 64); err == nil && count > 0 {
			return time.Duration(count * 24 * float64(time.Hour)), nil
		}
	}
	span, err := time.ParseDuration(text)
	if err != nil || span <= 0 {
		return 0, E.New(strconv.Quote(text), " is no length of time; write 30s, 5m or 2h")
	}
	return span, nil
}

// parseMoment reads a time as it is on the device. One without a day is the last such time before now.
func parseMoment(text string, now time.Time) (time.Time, error) {
	if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return at, nil
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04:05", "2006-01-02"} {
		if at, err := time.ParseInLocation(layout, text, now.Location()); err == nil {
			return at, nil
		}
	}
	for _, layout := range []string{"15:04:05", "15:04"} {
		if at, err := time.ParseInLocation(layout, text, now.Location()); err == nil {
			at = time.Date(now.Year(), now.Month(), now.Day(), at.Hour(), at.Minute(), at.Second(), at.Nanosecond(), now.Location())
			if at.After(now) {
				at = at.AddDate(0, 0, -1)
			}
			return at, nil
		}
	}
	return time.Time{}, E.New(strconv.Quote(text), " is no time; write 14:05, 14:05:30, 2026-11-09 14:05 or RFC 3339")
}

// exitsBack is how far back endings are looked for unless told otherwise.
const exitsBack = 2 * time.Hour

func (s *Server) appExits(ctx context.Context, _ *mcp.CallToolRequest, input appExitsInput) (*mcp.CallToolResult, any, error) {
	if input.Count < 0 {
		return nil, nil, E.New("count must be positive")
	}
	developer, err := s.developer()
	if err != nil {
		return nil, nil, err
	}
	query := devtools.EndingsQuery{Last: exitsBack, Process: input.Process, PID: input.PID, All: input.All}
	switch {
	case input.Last != "" && input.Since != "":
		return nil, nil, E.New("name either last or since")
	case input.Last != "":
		if query.Last, err = parseSpan(input.Last); err != nil {
			return nil, nil, err
		}
	case input.Since != "":
		now, err := developer.DeviceTime(ctx)
		if err != nil {
			return nil, nil, err
		}
		query.Last = 0
		if query.Since, err = parseMoment(input.Since, now); err != nil {
			return nil, nil, err
		}
	}
	found, err := developer.Endings(ctx, query)
	if err != nil {
		return nil, nil, err
	}
	var lines []string
	if !found.From.IsZero() {
		lines = append(lines, "(the device has its log since "+found.From.Format("2006-01-02 15:04:05")+")")
	}
	if found.Unread != nil {
		lines = append(lines, "(a part of the log could not be read: "+found.Unread.Error()+")")
	}
	endings := found.Endings
	if len(endings) == 0 {
		return textResult(strings.Join(append(lines, "none ended in that time; on the device it is "+found.Now.Format("2006-01-02 15:04:05")), "\n")), nil, nil
	}
	if input.Count == 0 {
		input.Count = reportsCount
	}
	if left := len(endings) - input.Count; left > 0 {
		lines = append(lines, fmt.Sprintf("… %d earlier left out: name a process, or ask for more with count", left))
		endings = endings[left:]
	}
	for index := range endings {
		lines = append(lines, endings[index].Text())
	}
	return textResult(strings.Join(lines, "\n")), nil, nil
}

func (s *Server) appDiagnostics(ctx context.Context, _ *mcp.CallToolRequest, input appDiagnosticsInput) (*mcp.CallToolResult, any, error) {
	developer, err := s.developer()
	if err != nil {
		return nil, nil, err
	}
	if input.Simulate {
		data, subscribers, err := developer.SimulateDiagnostics(ctx, input.BundleID)
		if err != nil {
			return nil, nil, err
		}
		text, err := developer.ReportFile(data, crashreports.ReadOptions{Short: !input.Full})
		if err != nil {
			return nil, nil, err
		}
		to := fmt.Sprintf("Delivered to the app's subscribers, %d of them. ", subscribers)
		if subscribers == 0 {
			to = "The app has not subscribed to MetricKit (MXMetricManager's addSubscriber), so nobody took these. "
		}
		return textResult(to + "These are made up:\n" + text), nil, nil
	}
	data, file, err := developer.Diagnostics(ctx, input.BundleID, nil)
	if err != nil {
		return nil, nil, err
	}
	if len(data) == 0 {
		return textResult("MetricKit has delivered nothing. An app that asks for the first time becomes known to it by that: what happens from now on is delivered, a crash at the next start"), nil, nil
	}
	options := crashreports.ReadOptions{Short: !input.Full}
	if input.PID != 0 {
		options.Process = strconv.FormatUint(uint64(input.PID), 10)
	}
	text, err := developer.ReportFile(data, options)
	if err != nil {
		return nil, nil, err
	}
	if len(text) > outputBytes {
		text = strings.ToValidUTF8(text[:outputBytes], "") + "\n… more is in the file"
	}
	if file != "" {
		text = "saved as " + file + "\n" + text
	}
	return textResult(text), nil, nil
}

func (s *Server) crashReports(ctx context.Context, _ *mcp.CallToolRequest, input crashReportsInput) (*mcp.CallToolResult, any, error) {
	if input.Count < 0 {
		return nil, nil, E.New("count must be positive")
	}
	all, err := s.listReports(ctx)
	if err != nil {
		return nil, nil, err
	}
	var reports []crashreports.Report
	for _, report := range all {
		if input.Process != "" && !strings.EqualFold(report.Process, input.Process) && !strings.EqualFold(report.BundleID, input.Process) {
			continue
		}
		if input.Kind != "" && !strings.EqualFold(crashreports.KindName(report.BugType), input.Kind) && report.BugType != input.Kind {
			continue
		}
		reports = append(reports, report)
	}
	if len(reports) == 0 {
		return textResult("no such reports; the device has " + strconv.Itoa(len(all))), nil, nil
	}
	if input.Count == 0 {
		input.Count = reportsCount
	}
	var lines []string
	if input.Group {
		for _, group := range crashreports.Groups(reports) {
			line := strconv.Itoa(len(group)) + "×  " + crashreports.Describe(group[0])
			if len(group) > 1 {
				line += "  since " + group[len(group)-1].Date.Format("2006-01-02 15:04")
			}
			lines = append(lines, line)
		}
	} else {
		for _, report := range reports {
			lines = append(lines, crashreports.Describe(report))
		}
	}
	if left := len(lines) - input.Count; left > 0 {
		lines = append(lines[:input.Count], fmt.Sprintf("… and %d more: name a kind or a process, or ask for more with count", left))
	}
	if full := crashreports.Full(all); len(full) > 0 {
		lines = append(lines, "The device has so many crash reports of "+strings.Join(full, ", ")+" that it hardly writes more: they come again once old ones are deleted, which only the user decides. Until then app_diagnostics may have a crash")
	}
	return textResult(strings.Join(lines, "\n")), nil, nil
}

// reportFileMost is how large a report's file may be: those of hangs have the stacks of all processes.
const reportFileMost = 64 << 20

// readReportFile reads a report of this computer's. A folder, as the .xccrashpoint of Xcode's Organizer
// is, has to have one alone.
func readReportFile(path string) (data []byte, from string, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, "", err
	}
	if info.IsDir() {
		var found []string
		_ = filepath.WalkDir(path, func(name string, entry os.DirEntry, err error) error {
			if err != nil || len(found) > reportsCount {
				return filepath.SkipAll
			}
			switch strings.ToLower(filepath.Ext(name)) {
			case ".ips", ".crash":
				if entry.Type().IsRegular() {
					found = append(found, name)
				}
			}
			return nil
		})
		switch len(found) {
		case 0:
			return nil, "", E.New("no .ips or .crash file is in ", path)
		case 1:
			path = found[0]
		default:
			return nil, "", E.New("several reports are there; name one of them:\n", strings.Join(found, "\n"))
		}
		if info, err = os.Stat(path); err != nil {
			return nil, "", err
		}
	}
	if !info.Mode().IsRegular() || info.Size() > reportFileMost {
		return nil, "", E.New(path, " is no report: it has ", info.Size()>>20, " MB")
	}
	data, err = os.ReadFile(path)
	return data, path, err
}

func (s *Server) crashReport(ctx context.Context, _ *mcp.CallToolRequest, input crashReportReadInput) (*mcp.CallToolResult, any, error) {
	if (input.Name == "") == (input.File == "") {
		return nil, nil, E.New("name either a report of the device's or a file")
	}
	if input.File != "" && input.Raw {
		return nil, nil, E.New("raw is for the device's reports: the file is on this computer already")
	}
	var data []byte
	var err error
	if input.File != "" {
		var from string
		if data, from, err = readReportFile(input.File); err != nil {
			return nil, nil, err
		}
		input.Name = filepath.Base(from)
	} else {
		if err = crashreports.CheckName(input.Name); err != nil {
			return nil, nil, err
		}
		if data, err = s.readReport(ctx, input.Name); err != nil {
			return nil, nil, err
		}
	}
	text, note := string(data), ""
	options := crashreports.ReadOptions{Process: input.Process, Short: !input.Full && input.Save == ""}
	if input.File != "" {
		developer, err := s.developer()
		if err != nil {
			return nil, nil, err
		}
		if text, note, err = developer.NamedReport(ctx, data, true, options, input.NamesFrom); err != nil {
			return nil, nil, err
		}
	} else if !input.Raw && s.options.Developer != nil {
		written, missing, err := s.options.Developer.NamedReport(ctx, data, false, options, input.NamesFrom)
		if err != nil && ctx.Err() != nil {
			return nil, nil, err
		}
		if err == nil {
			text, note = written, missing
		}
	}
	if note != "" && input.NamesFrom == "" {
		note += ": ask again with namesFrom, the bundle ID of an app signed for development, to have them read from the device"
	}
	if note != "" {
		note += "\n"
	}
	if input.Save != "" {
		if _, err := os.Stat(input.Save); err == nil {
			return nil, nil, E.New(input.Save, " is there already")
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		if err = os.WriteFile(input.Save, []byte(text), 0o600); err != nil {
			return nil, nil, err
		}
		return textResult(note + "saved " + input.Name + " as " + input.Save), nil, nil
	}
	if len(text) > outputBytes {
		cut := strings.ToValidUTF8(text[:outputBytes], "")
		text = cut + fmt.Sprintf("\n… %d KB more: save it to a file, or name a process", (len(text)-len(cut))>>10)
	}
	return textResult(note + text), nil, nil
}
