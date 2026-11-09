package api

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/afc"
	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
	"github.com/swipt-automation/swipt/internal/coredevice/housearrest"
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

type crashReportReadInput struct {
	Name       string `json:"name" jsonschema:"The report's file name, as crash_reports lists it"`
	Raw        bool   `json:"raw,omitempty" jsonschema:"Answer the .ips text as the device wrote it: a JSON header line, then the JSON body"`
	AllThreads bool   `json:"allThreads,omitempty" jsonschema:"Write every thread's stack, not only the crashed thread's"`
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
		Description: "Read a crash report as a crash log: the exception, the termination, and the crashed thread's stack with each frame named by the device's symbols or, for builds registered with the symbols tool, by this computer's, with file and line. A report that is not a crash, and raw, answer the .ips text",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.crashReport)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_files",
		Title:       "List an app's files",
		Description: "List a directory in an installed app's sandbox container on the device: its Documents, Library and tmp. The whole container opens for an app the device can debug (a development build); with documents set, the Documents directory alone opens, which an App Store app with file sharing on allows too",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.appFiles)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_file",
		Title:       "Read an app's file",
		Description: "Read a file in an installed app's sandbox container on the device, as text when it is UTF-8 and as base64 otherwise",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.appFile)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "install_app",
		Title:       "Install a build",
		Description: "Install an .ipa from this computer on the device, as a development build signed for it; an installed app is replaced, keeping its data",
	}, s.installApp)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "uninstall_app",
		Title:       "Uninstall an app",
		Description: "Remove an app and its data from the device",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(true)},
	}, s.uninstallApp)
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

func (s *Server) crashReport(ctx context.Context, _ *mcp.CallToolRequest, input crashReportReadInput) (*mcp.CallToolResult, any, error) {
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
	if !input.Raw {
		if text, rendered := s.renderCrash(data, input.AllThreads); rendered {
			return textResult(text), nil, nil
		}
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

type appFilesInput struct {
	BundleID  string `json:"bundleId" jsonschema:"The app's bundle ID"`
	Path      string `json:"path,omitempty" jsonschema:"A directory in the container, such as Documents or Library/Caches (default: the container itself)"`
	Documents bool   `json:"documents,omitempty" jsonschema:"Open the Documents directory alone, which an App Store app with file sharing on allows; path is then within Documents"`
}

type appFileInput struct {
	BundleID  string `json:"bundleId" jsonschema:"The app's bundle ID"`
	Path      string `json:"path" jsonschema:"The file's path in the container, such as Documents/notes.txt"`
	Documents bool   `json:"documents,omitempty" jsonschema:"Open the Documents directory alone, which an App Store app with file sharing on allows; path is then within Documents"`
}

// appFileLongest bounds what app_file answers as base64.
const appFileLongest = 1 << 20

var bundleIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// containerPath cleans a path given to the container tools.
func containerPath(documents bool, name string) (string, error) {
	cleaned := path.Clean("/" + strings.ReplaceAll(name, `\`, "/"))
	if strings.Contains(cleaned, "/../") || strings.HasSuffix(cleaned, "/..") {
		return "", E.New("the path ", strconv.Quote(name), " leaves the container")
	}
	if documents {
		return path.Join(housearrest.DocumentsRoot, cleaned), nil
	}
	return cleaned, nil
}

func (s *Server) appFiles(ctx context.Context, _ *mcp.CallToolRequest, input appFilesInput) (*mcp.CallToolResult, any, error) {
	phone, err := s.phone()
	if err != nil {
		return nil, nil, err
	}
	if !bundleIDPattern.MatchString(input.BundleID) {
		return nil, nil, E.New(strconv.Quote(input.BundleID), " is not a bundle ID")
	}
	directory, err := containerPath(input.Documents, input.Path)
	if err != nil {
		return nil, nil, err
	}
	var lines []string
	err = phone.Container(ctx, input.BundleID, input.Documents, func(files *afc.Client) error {
		names, err := files.ReadDirectory(directory)
		if err != nil {
			return err
		}
		for _, name := range names {
			info, err := files.Stat(path.Join(directory, name))
			switch {
			case err != nil:
				lines = append(lines, fmt.Sprintf("%-12s %-20s %s", "?", "", name))
			case info.Directory:
				lines = append(lines, fmt.Sprintf("%-12s %-20s %s/", "directory", info.Modified.Format("2006-01-02 15:04:05"), name))
			default:
				lines = append(lines, fmt.Sprintf("%-12d %-20s %s", info.Size, info.Modified.Format("2006-01-02 15:04:05"), name))
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, containerToolError(input.Documents, err)
	}
	if len(lines) == 0 {
		return textResult(directory + " is empty"), nil, nil
	}
	return textResult(directory + ":\n" + strings.Join(lines, "\n")), nil, nil
}

func (s *Server) appFile(ctx context.Context, _ *mcp.CallToolRequest, input appFileInput) (*mcp.CallToolResult, any, error) {
	phone, err := s.phone()
	if err != nil {
		return nil, nil, err
	}
	if !bundleIDPattern.MatchString(input.BundleID) {
		return nil, nil, E.New(strconv.Quote(input.BundleID), " is not a bundle ID")
	}
	if input.Path == "" {
		return nil, nil, E.New("path is required")
	}
	file, err := containerPath(input.Documents, input.Path)
	if err != nil {
		return nil, nil, err
	}
	var data []byte
	err = phone.Container(ctx, input.BundleID, input.Documents, func(files *afc.Client) error {
		data, err = files.ReadFile(file)
		return err
	})
	if err != nil {
		return nil, nil, containerToolError(input.Documents, err)
	}
	if utf8.Valid(data) {
		return textResult(string(data)), nil, nil
	}
	if len(data) > appFileLongest {
		return nil, nil, E.New(file, " holds ", len(data), " bytes of binary data; copy it with js to a directory on this computer instead")
	}
	return textResult(fmt.Sprintf("%s: %d bytes of binary data, base64:\n%s", file, len(data), base64.StdEncoding.EncodeToString(data))), nil, nil
}

func containerToolError(documents bool, err error) error {
	if errors.Is(err, housearrest.ErrRefused) && !documents {
		return E.Cause(err, "the device opens the whole container of an app it can debug; set documents to open its Documents, which an app with file sharing on allows")
	}
	return err
}

type installAppInput struct {
	Path string `json:"path" jsonschema:"The .ipa's path on this computer"`
}

type uninstallAppInput struct {
	BundleID string `json:"bundleId" jsonschema:"The app's bundle ID"`
}

// reportProgress sends a request's progress notifications when it asked for
// them.
func reportProgress(ctx context.Context, req *mcp.CallToolRequest) func(progress device.InstallProgress) {
	token := req.Params.GetProgressToken()
	if token == nil {
		return func(device.InstallProgress) {}
	}
	return func(progress device.InstallProgress) {
		_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
			ProgressToken: token, Progress: float64(max(progress.Percent, 0)), Total: 100, Message: progress.Stage,
		})
	}
}

func (s *Server) installApp(ctx context.Context, req *mcp.CallToolRequest, input installAppInput) (*mcp.CallToolResult, any, error) {
	phone, err := s.phone()
	if err != nil {
		return nil, nil, err
	}
	if input.Path == "" {
		return nil, nil, E.New("path is required")
	}
	file, err := os.Open(input.Path)
	if err != nil {
		return nil, nil, err
	}
	stat, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if stat.IsDir() {
		_ = file.Close()
		return nil, nil, E.New(input.Path, " is a directory; install an .ipa")
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		defer file.Close()
		info, err := phone.Install(ctx, file, stat.Size(), reportProgress(ctx, req))
		if err != nil {
			return nil, nil, err
		}
		text := fmt.Sprintf("installed %s: %s %s (%s)", info.BundleID, info.Name, info.Version, info.Build)
		// The build's binaries are registered, so its crashes and stacks are named; a dSYM
		// beside the archive adds files and lines.
		if s.options.Developer != nil {
			added, _ := s.options.Developer.Symbols.Add(input.Path)
			for _, sibling := range debugSiblings(input.Path) {
				more, _ := s.options.Developer.Symbols.Add(sibling)
				added = append(added, more...)
			}
			if len(added) > 0 {
				text += fmt.Sprintf("\nsymbols of %d builds registered", len(added))
			}
		}
		return textResult(text), nil, nil
	})
}

func (s *Server) uninstallApp(ctx context.Context, req *mcp.CallToolRequest, input uninstallAppInput) (*mcp.CallToolResult, any, error) {
	phone, err := s.phone()
	if err != nil {
		return nil, nil, err
	}
	if !bundleIDPattern.MatchString(input.BundleID) {
		return nil, nil, E.New(strconv.Quote(input.BundleID), " is not a bundle ID")
	}
	return mcp.StartTaskFor(ctx, req, func(ctx context.Context, _ *mcp.ServerTask) (*mcp.CallToolResult, any, error) {
		if err := phone.Uninstall(ctx, input.BundleID, reportProgress(ctx, req)); err != nil {
			return nil, nil, err
		}
		return textResult("uninstalled " + input.BundleID), nil, nil
	})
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
