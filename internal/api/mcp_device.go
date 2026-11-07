package api

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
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

func (s *Server) addDeviceTools(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "logs",
		Title:       "Read the device's log",
		Description: "Collect the unified log (NSLog and os_log lines) of the device, or of one process, for a while",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.logs)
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
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "no entries in " + duration.String()}}}, nil, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Join(lines, "\n")}}}, nil, nil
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
