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
	"time"
	"unicode/utf8"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/afc"
	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
	"github.com/swipt-automation/swipt/internal/coredevice/housearrest"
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
	Contains   string  `json:"contains,omitempty" jsonschema:"Only entries whose text contains this, without regard to case"`
	Last       string  `json:"last,omitempty" jsonschema:"Read what was logged before now, this far back: 30s, 5m, 2h. The device keeps some hours; debug messages it does not keep"`
	Since      string  `json:"since,omitempty" jsonschema:"Read what was logged from this time on, by the device's clock: 14:05, 14:05:30, 2026-11-09 14:05 or RFC 3339"`
	Until      string  `json:"until,omitempty" jsonschema:"With since: only what was logged up to this time"`
	Crash      string  `json:"crash,omitempty" jsonschema:"Read what the process of this crash report logged before it crashed, by the name crash_reports lists; last sets how far back (default 30s)"`
	Activities bool    `json:"activities,omitempty" jsonschema:"Of the past log: the activities that were begun, too"`
	Signposts  bool    `json:"signposts,omitempty" jsonschema:"Of the past log: the signposts, too"`
	Details    bool    `json:"details,omitempty" jsonschema:"Tell each entry's thread, activity and library too"`
	Save       string  `json:"save,omitempty" jsonschema:"With last or since: save the whole log from then on as this .logarchive folder on this computer, for Console or Instruments on a Mac, in place of answering entries"`
	DurationMs float64 `json:"durationMs,omitempty" jsonschema:"Without last, since or crash: how long to listen, in milliseconds (default 5000, at most 120000)"`
	Count      int     `json:"count,omitempty" jsonschema:"At most this many entries (default 500): the first when listening, the newest of the past log"`
}

type appExitsInput struct {
	Process string `json:"process,omitempty" jsonschema:"Only this app's bundle ID, or a part of it; for another process what launchd calls it, such as com.apple.searchd"`
	PID     uint32 `json:"pid,omitempty" jsonschema:"Only this process ID"`
	Last    string `json:"last,omitempty" jsonschema:"How far back to look: 30m, 2h, 1d (default 2h)"`
	Since   string `json:"since,omitempty" jsonschema:"In place of last: from this time on, by the device's clock: 14:05, 2026-11-09 14:05 or RFC 3339"`
	All     bool   `json:"all,omitempty" jsonschema:"Also the services, extensions and system processes that ended as they should; without it all apps, and of the rest only what went wrong"`
	Count   int    `json:"count,omitempty" jsonschema:"At most this many, the newest (default 100)"`
}

type appDiagnosticsInput struct {
	BundleID string `json:"bundleId" jsonschema:"The app's bundle ID"`
	PID      uint32 `json:"pid,omitempty" jsonschema:"Only what is of this process ID, as app_exits tells it"`
	Full     bool   `json:"full,omitempty" jsonschema:"Write out all of them; without it the last few"`
	Simulate bool   `json:"simulate,omitempty" jsonschema:"Have MetricKit deliver made up ones to the app, which runs under LLDB, to try its code that takes them"`
}

type crashReportsInput struct {
	Process string `json:"process,omitempty" jsonschema:"Only the reports of this process or bundle ID"`
	Kind    string `json:"kind,omitempty" jsonschema:"Only this kind: crash, fault (the process went on), memory (ended as memory ran short), stackshot (a hang), cpu, disk, gpu, panic, restart; all when left out"`
	Group   bool   `json:"group,omitempty" jsonschema:"Put the reports that tell of the same together, the most frequent first"`
	Count   int    `json:"count,omitempty" jsonschema:"At most this many, the newest (default 100)"`
}

type crashReportInput struct {
	Name string `json:"name" jsonschema:"The report's file name, as crash_reports lists it"`
}

type crashReportReadInput struct {
	Name    string `json:"name,omitempty" jsonschema:"The report's file name, as crash_reports lists it"`
	File    string `json:"file,omitempty" jsonschema:"In place of name: the path of a report on this computer, from any device: a .ips or .crash file (also of TestFlight or App Store Connect), an .xccrashpoint folder, or the JSON of a MetricKit diagnostic"`
	Full    bool   `json:"full,omitempty" jsonschema:"Write all of it, as Xcode shows it: every thread's stack, the registers and the binaries; without it the crashed thread's stack alone"`
	Process string `json:"process,omitempty" jsonschema:"In a report of many processes, as a stackshot or a memory report is, the one to write out: its name or ID"`
	Raw     bool   `json:"raw,omitempty" jsonschema:"Answer the .ips text as the device wrote it: a JSON header line, then the JSON body"`
	Save    string `json:"save,omitempty" jsonschema:"Save all of it to this file on this computer, .crash for a crash, in place of answering it"`
	// NamesFrom is asked for by the answer.
	NamesFrom string `json:"namesFrom,omitempty" jsonschema:"The bundle ID of an app signed for development, to read the names of the system's functions with that the report lacks (???): it is started, held at its first instruction and ended, for up to a minute or two. The names are kept for later reports"`
}

func (s *Server) addDeviceTools(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "logs",
		Title:       "Read the device's log",
		Description: "Read the unified log (os_log, Logger, NSLog) of the device or of one process: by listening for a while, or, with last, since or crash, what was logged before now, as Console and the log command do. The first look at the past takes longer, as the texts of the system's entries are fetched once",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.logs)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "crash_reports",
		Title:       "List the device's crash reports",
		Description: "List the reports on the device, newest first: crashes, hangs, memory that ran out, too much use of the processor or the disk, panics. Each with its name, kind, time, process, bundle ID, version, exception and termination",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.crashReports)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "crash_report",
		Title:       "Read a crash report",
		Description: "Read a report as Xcode shows it, with what its codes mean before it: the exception, the termination, what the libraries said, and the stacks with every frame named: by the device, by the names of the system's libraries kept here, and, with file and line and the functions that were inlined, by the builds registered with the symbols tool. Reports of hangs, memory, processor and disk use and panics are written out too. With file it reads one that is on this computer, from TestFlight, App Store Connect, a user or MetricKit, and names it the same way. When it says that functions of the system's have no name here, ask again with namesFrom",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.crashReport)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_exits",
		Title:       "Tell why apps ended",
		Description: "Tell which apps ended and why, from the device's log, though nobody listened: exited, crashed (with its report, or why the device wrote none, which app_diagnostics may have), ended by the user in the app switcher, for its memory (with what it used and its limit), by the watchdog, for holding on to background time, and what else the system ends an app for. An app that is gone without a crash report is found here",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.appExits)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_diagnostics",
		Title:       "Ask an app for what MetricKit has of it",
		Description: "Ask an app that is signed for development for the diagnostics MetricKit has of it: its crashes with their stacks, also those of which the device wrote no report as it has too many, its hangs and too much use of the processor or the disk. Named and explained as crash_report does. Unless the app runs under LLDB already it is started for it, in front, and ended, which takes up to a minute. MetricKit delivers each once, and only to an app that has asked before: they are saved on this computer, for crash_report with file. An app that uses MetricKit itself, and is started by Swipt for this, may miss what is delivered then. With simulate MetricKit delivers one made up crash, hang, processor, disk and launch diagnostic to the app's own subscribers, as Xcode's Simulate MetricKit Payloads does: for that the app runs under LLDB (debug_lldb) and has subscribed",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false)},
	}, s.appDiagnostics)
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
