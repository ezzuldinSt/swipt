package api

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
	"github.com/swipt-automation/swipt/internal/coredevice/ostrace"
	"github.com/swipt-automation/swipt/internal/device"

	"github.com/nekohasekai/go-sdk/mcp"
)

// The tools that read an app's logs and crashes and move its files and
// builds, for development without Xcode. Each is a call on the device
// alone, with no JavaScript session.

const (
	logsDuration = 5 * time.Second
	logsLongest  = 2 * time.Minute
	logsCount    = 500
)

type logsInput struct {
	Process    string  `json:"process,omitempty" jsonschema:"Only this process: the name of its executable, or the bundle ID of an installed app"`
	PID        int     `json:"pid,omitempty" jsonschema:"Only this process ID"`
	Subsystem  string  `json:"subsystem,omitempty" jsonschema:"Only this os_log subsystem"`
	Category   string  `json:"category,omitempty" jsonschema:"Only this os_log category"`
	Level      string  `json:"level,omitempty" jsonschema:"The least severe level to include: debug (the default), info, default, error or fault"`
	DurationMs float64 `json:"durationMs,omitempty" jsonschema:"How long to collect, in milliseconds (default 5000, at most 120000)"`
	Count      int     `json:"count,omitempty" jsonschema:"Stop once this many entries arrived (default 500)"`
}

type crashReportsInput struct {
	Process string `json:"process,omitempty" jsonschema:"Only the reports of this process or bundle ID"`
}

type crashReportInput struct {
	Name string `json:"name" jsonschema:"The report's file name, as crash_reports lists it"`
}

func (s *Server) addDeviceTools(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "logs",
		Title:       "Read the device's log",
		Description: "Collect the unified log (NSLog and os_log lines) of the device, or of one process, for a while",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.logs)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "crash_reports",
		Title:       "List the device's crash reports",
		Description: "List the crash reports on the device, newest first: name, time, process, bundle ID, version, exception and termination",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.crashReports)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "crash_report",
		Title:       "Read a crash report",
		Description: "Read a crash report's .ips text: a JSON header line, then the JSON body with the threads",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.crashReport)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "delete_crash_report",
		Title:       "Delete a crash report",
		Description: "Delete a crash report from the device",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(true)},
	}, s.deleteCrashReport)
}

func (s *Server) crashReports(ctx context.Context, _ *mcp.CallToolRequest, input crashReportsInput) (*mcp.CallToolResult, any, error) {
	phone, err := s.phone()
	if err != nil {
		return nil, nil, err
	}
	reports, err := phone.CrashReports(ctx)
	if err != nil {
		return nil, nil, err
	}
	var lines []string
	for _, report := range reports {
		if input.Process != "" && !strings.EqualFold(report.Process, input.Process) && !strings.EqualFold(report.BundleID, input.Process) {
			continue
		}
		lines = append(lines, crashreports.Describe(report))
	}
	if len(lines) == 0 {
		return textResult("no crash reports"), nil, nil
	}
	return textResult(strings.Join(lines, "\n")), nil, nil
}

func (s *Server) crashReport(ctx context.Context, _ *mcp.CallToolRequest, input crashReportInput) (*mcp.CallToolResult, any, error) {
	phone, err := s.phone()
	if err != nil {
		return nil, nil, err
	}
	if err = crashreports.CheckName(input.Name); err != nil {
		return nil, nil, err
	}
	data, err := phone.CrashReport(ctx, input.Name)
	if err != nil {
		return nil, nil, err
	}
	return textResult(string(data)), nil, nil
}

func (s *Server) deleteCrashReport(ctx context.Context, _ *mcp.CallToolRequest, input crashReportInput) (*mcp.CallToolResult, any, error) {
	phone, err := s.phone()
	if err != nil {
		return nil, nil, err
	}
	if err = crashreports.CheckName(input.Name); err != nil {
		return nil, nil, err
	}
	if err = phone.RemoveCrashReport(ctx, input.Name); err != nil {
		return nil, nil, err
	}
	return textResult("deleted " + input.Name), nil, nil
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func (s *Server) phone() (*device.Phone, error) {
	if s.options.Device == nil {
		return nil, E.New("this server has no device")
	}
	return s.options.Device.Phone(), nil
}

func (s *Server) logs(ctx context.Context, req *mcp.CallToolRequest, input logsInput) (*mcp.CallToolResult, any, error) {
	phone, err := s.phone()
	if err != nil {
		return nil, nil, err
	}
	filter := device.LogFilter{Process: input.Process, Subsystem: input.Subsystem, Category: input.Category}
	if input.PID < 0 {
		return nil, nil, E.New("pid must be positive")
	}
	filter.PID = input.PID
	if input.Level != "" {
		level, known := ostrace.ParseLevel(input.Level)
		if !known {
			return nil, nil, E.New("unknown level ", strconv.Quote(input.Level), "; the levels are debug, info, default, error and fault")
		}
		filter.Least = &level
	}
	duration := logsDuration
	if input.DurationMs != 0 {
		if input.DurationMs < 0 || input.DurationMs > float64(logsLongest/time.Millisecond) {
			return nil, nil, E.New("durationMs must be between 1 and ", logsLongest/time.Millisecond)
		}
		duration = time.Duration(input.DurationMs * float64(time.Millisecond))
	}
	count := logsCount
	if input.Count != 0 {
		if input.Count < 0 {
			return nil, nil, E.New("count must be positive")
		}
		count = input.Count
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		ctx, cancel := context.WithTimeout(ctx, duration)
		defer cancel()
		defer context.AfterFunc(s.ctx, cancel)()
		var access sync.Mutex
		var lines []string
		err := phone.Logs(ctx, filter, func(entry ostrace.Entry) {
			access.Lock()
			defer access.Unlock()
			if len(lines) >= count {
				return
			}
			lines = append(lines, formatLogEntry(entry))
			if len(lines) >= count {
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
		return textResult(strings.Join(lines, "\n")), nil, nil
	})
}

func formatLogEntry(entry ostrace.Entry) string {
	var line strings.Builder
	line.WriteString(entry.Time.Format("15:04:05.000"))
	line.WriteString(" ")
	line.WriteString(entry.Process)
	line.WriteString("[")
	line.WriteString(strconv.FormatUint(uint64(entry.PID), 10))
	line.WriteString("] <")
	line.WriteString(entry.Level.String())
	line.WriteString(">")
	if entry.Subsystem != "" || entry.Category != "" {
		fmt.Fprintf(&line, " [%s:%s]", entry.Subsystem, entry.Category)
	}
	line.WriteString(" ")
	line.WriteString(strings.ReplaceAll(entry.Message, "\n", "\n    "))
	return line.String()
}
