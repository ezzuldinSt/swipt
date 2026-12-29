package apps

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/xpc"

	"github.com/google/uuid"
	"howett.net/plist"
)

const (
	serviceName      = "com.apple.coredevice.appservice"
	streamFeature    = "com.apple.coredevice.feature.streamapplist"
	launchFeature    = "com.apple.coredevice.feature.launchapplication"
	processesFeature = "com.apple.coredevice.feature.listprocesses"
	signalFeature    = "com.apple.coredevice.feature.sendsignaltoprocess"
	// terminationFeature holds its reply until the process ends.
	terminationFeature = "com.apple.coredevice.feature.monitorprocesstermination"

	errorCodeProcessUnknown = 10004
)

type App struct {
	BundleID      string
	Name          string
	Path          string
	Version       string
	BundleVersion string
}

// DDI 27B48 advertises both listapps and streamapplist on appservice (DDI
// 27B48 /Library/LaunchDaemons/com.apple.coredevice.dtappserviced.plist), and
// a DDI that offers streamapplist does not answer a non-streaming listapps
// request (pymobiledevice3 90b8d44,
// pymobiledevice3/remote/core_device/app_service.py:36-39). The input and the
// streaming side channel follow pymobiledevice3 90b8d44,
// pymobiledevice3/remote/core_device/app_service.py:41-54 and
// pymobiledevice3/remote/core_device/core_device_service.py:46-63, 95-135.
// An entry's version and bundleVersion carried CFBundleShortVersionString and
// CFBundleVersion, and some system apps had neither (iPhone18,2, iOS 27.2
// 24B115).
func List(ctx context.Context, device *coredevice.Device) ([]App, error) {
	conn, err := device.DialXPC(ctx, serviceName)
	if err != nil {
		return nil, E.Cause(err, "apps: list applications")
	}
	defer conn.Close()
	values, err := stream(ctx, conn, map[string]any{
		"includeAppClips":            false,
		"includeRemovableApps":       true,
		"includeHiddenApps":          false,
		"includeInternalApps":        false,
		"includeDefaultApps":         true,
		"requireContainerAccess":     false,
		"includeAppGroupIdentifiers": false,
		"includeContainerPaths":      false,
	})
	if err != nil {
		return nil, E.Cause(err, "apps: list applications")
	}
	result := make([]App, 0, len(values))
	for _, value := range values {
		entry, _ := value.(map[string]any)
		bundleID, hasBundleID := entry["bundleIdentifier"].(string)
		name, hasName := entry["name"].(string)
		if !hasBundleID || !hasName {
			return nil, E.New("apps: unexpected application entry: ", fmt.Sprint(value))
		}
		path, _ := entry["path"].(string)
		version, _ := entry["version"].(string)
		bundleVersion, _ := entry["bundleVersion"].(string)
		result = append(result, App{BundleID: bundleID, Name: name, Path: path, Version: version, BundleVersion: bundleVersion})
	}
	common.SortBy(result, func(app App) string { return strings.ToLower(app.Name) + "\x00" + app.BundleID })
	return result, nil
}

func stream(ctx context.Context, conn *xpc.Conn, input map[string]any) ([]any, error) {
	err := conn.SendContext(ctx, coredevice.FeatureRequest(uuid.NewString(), streamFeature, "", map[string]any{
		"actualInput": input,
		"streamProxy": map[string]any{"sideChannel": uuid.New()},
	}), true)
	if err != nil {
		return nil, err
	}
	var result []any
	for {
		message, err := conn.ReceiveMessage(ctx)
		if err != nil {
			return nil, err
		}
		if len(message.Body) == 0 {
			continue
		}
		status, ok := message.Body["CoreDevice.XPCMessageKey.sideChannelStatus"].(map[string]any)
		if !ok {
			if _, err = coredevice.FeatureOutput(streamFeature, message.Body); err != nil {
				return nil, err
			}
			return nil, E.New("missing stream status")
		}
		if failure, failed := status["receivedError"]; failed {
			return nil, E.New("stream failed: ", fmt.Sprint(failure))
		}
		if _, finished := status["finishStreaming"]; finished {
			return result, nil
		}
		pushing, _ := status["pushing"].(map[string]any)
		elements, ok := pushing["elements"].([]any)
		if !ok {
			return nil, E.New("unexpected stream status: ", fmt.Sprint(status))
		}
		result = append(result, elements...)
	}
}

// The request follows pymobiledevice3 90b8d44,
// pymobiledevice3/remote/core_device/app_service.py:57-84. LaunchOptions
// encodes payloadURL with the Encodable conformance of Foundation.URL (DDI
// 27B5028f CoreDeviceUtilities 0x396e18..0x396e50), which writes a keyed
// container of relative and an optional base (swift-foundation e577ad6,
// Sources/FoundationEssentials/URL/URL.swift:2048-2073).
//
// Launch answers the PID in the output's processToken, a token like those of
// the process list, or 0 when there is none; that token was not checked on a
// device.
func Launch(ctx context.Context, device *coredevice.Device, bundleID, payloadURL string, terminateExisting, animated bool) (uint64, error) {
	return LaunchWith(ctx, device, LaunchOptions{BundleID: bundleID, PayloadURL: payloadURL, TerminateExisting: terminateExisting, WithoutAnimation: !animated})
}

// LaunchOptions is how an app starts.
type LaunchOptions struct {
	BundleID   string
	PayloadURL string
	// Arguments follow the executable's path in the process's arguments, and Environment
	// is added to its environment.
	Arguments   []string
	Environment map[string]string
	// TerminateExisting ends a process of the app that runs already; without it a running
	// app comes to the front as it is, and keeps the standard streams it has.
	TerminateExisting bool
	WithoutAnimation  bool
	// StartStopped leaves the process stopped before its first instruction, for a debugger
	// to attach and resume it.
	StartStopped bool
	// Stdio, when set, receives the process's standard output and error and feeds its
	// standard input (OpenStdio).
	Stdio *Stdio
}

// LaunchWith starts an app and answers its process identifier.
func LaunchWith(ctx context.Context, device *coredevice.Device, launch LaunchOptions) (uint64, error) {
	open := map[string]any{}
	if launch.WithoutAnimation {
		// platformSpecificOptions reach FrontBoard as open options, and SpringBoard
		// switches without its zoom for this key (SpringBoardServices, iOS 27 24A446;
		// iPhone18,2, iOS 27.2 24B115).
		open["__LaunchWithoutAnimation"] = true
	}
	platformOptions, _ := plist.Marshal(open, plist.XMLFormat)
	arguments := make([]any, len(launch.Arguments))
	for index, argument := range launch.Arguments {
		arguments[index] = argument
	}
	environment := make(map[string]any, len(launch.Environment))
	for name, value := range launch.Environment {
		environment[name] = value
	}
	options := map[string]any{
		"arguments":                     arguments,
		"environmentVariables":          environment,
		"standardIOUsesPseudoterminals": true,
		"startStopped":                  launch.StartStopped,
		"terminateExisting":             launch.TerminateExisting,
		"user":                          map[string]any{"shortName": "mobile"},
		"platformSpecificOptions":       platformOptions,
	}
	if launch.PayloadURL != "" {
		options["payloadURL"] = map[string]any{"relative": launch.PayloadURL}
	}
	// The one socket's identifier names all three streams, as Xcode does (go-ios 63c0d57,
	// ios/appservice/appservice.go:93-98).
	standardIO := map[string]any{}
	if launch.Stdio != nil {
		standardIO = map[string]any{"standardInput": launch.Stdio.ID, "standardOutput": launch.Stdio.ID, "standardError": launch.Stdio.ID}
	}
	input := map[string]any{
		"applicationSpecifier": map[string]any{
			"bundleIdentifier": map[string]any{"_0": launch.BundleID},
		},
		"options":               options,
		"standardIOIdentifiers": standardIO,
	}
	var output map[string]any
	// A launch repeated on a new connection ends with the same app in front.
	err := device.Service(serviceName).Do(ctx, true, func(conn *xpc.Conn) error {
		var err error
		output, err = coredevice.InvokeFeature(ctx, conn, uuid.NewString(), launchFeature, "", input)
		// Relaunching an app whose previous process is still exiting fails with CoreDeviceError 10004, "The process
		// identifier of the launched application could not be determined" (iPhone18,2, iOS 27.2 24B115).
		if featureError, isFeatureError := errors.AsType[*coredevice.FeatureError](err); isFeatureError && launch.TerminateExisting && featureError.Code == errorCodeProcessUnknown {
			output, err = coredevice.InvokeFeature(ctx, conn, uuid.NewString(), launchFeature, "", input)
		}
		return err
	})
	if err != nil {
		return 0, E.Cause(err, "apps: launch ", launch.BundleID)
	}
	return launchedPID(output), nil
}

func launchedPID(output map[string]any) uint64 {
	token, _ := output["processToken"].(map[string]any)
	return processIdentifier(token["processIdentifier"])
}

func processIdentifier(value any) uint64 {
	switch pid := value.(type) {
	case int64:
		if pid > 0 {
			return uint64(pid)
		}
	case uint64:
		return pid
	}
	return 0
}

type Process struct {
	PID        uint64
	Executable string
}

// idevice reads processIdentifier and an optional executableURL from each
// process token (idevice d32c818, idevice/src/services/core_device/app_service.rs:70-76,
// 302-322).
func Processes(ctx context.Context, device *coredevice.Device) ([]Process, error) {
	output, err := device.Service(serviceName).Invoke(ctx, uuid.NewString(), processesFeature, "", map[string]any{})
	if err != nil {
		return nil, E.Cause(err, "apps: list processes")
	}
	tokens, ok := output["processTokens"].([]any)
	if !ok {
		return nil, E.New("apps: list processes: unexpected output: ", fmt.Sprint(output))
	}
	result := make([]Process, 0, len(tokens))
	for _, value := range tokens {
		token, _ := value.(map[string]any)
		var process Process
		switch pid := token["processIdentifier"].(type) {
		case int64:
			process.PID = uint64(pid)
		case uint64:
			process.PID = pid
		default:
			return nil, E.New("apps: unexpected process token: ", fmt.Sprint(value))
		}
		if executableURL, ok := token["executableURL"].(map[string]any); ok {
			relative, _ := executableURL["relative"].(string)
			parsed, err := url.Parse(relative)
			if err != nil {
				return nil, E.Cause(err, "apps: parse the executable URL of process ", process.PID)
			}
			process.Executable = parsed.Path
		}
		result = append(result, process)
	}
	return result, nil
}

// idevice sends the signal number with a process token holding only
// processIdentifier (idevice d32c818,
// idevice/src/services/core_device/app_service.rs:343-359).
func Kill(ctx context.Context, device *coredevice.Device, pid uint64) error {
	err := Signal(ctx, device, pid, signalKill)
	if featureError, isFeatureError := errors.AsType[*coredevice.FeatureError](err); isFeatureError && featureError.CausedBy("NSPOSIXErrorDomain", darwinNoSuchProcess) {
		return nil
	}
	return err
}

// The device speaks Darwin's numbers, whatever the host's are: Go's syscall.ESRCH is a
// made-up value on Windows, which no device answers.
const (
	signalKill          = 9
	darwinNoSuchProcess = 3
)

// Signal sends a process a Unix signal by its Darwin number.
func Signal(ctx context.Context, device *coredevice.Device, pid uint64, signal int) error {
	_, err := device.Service(serviceName).Invoke(ctx, uuid.NewString(), signalFeature, "", map[string]any{
		"process": map[string]any{"processIdentifier": int64(pid)},
		"signal":  int64(signal),
	})
	if err != nil {
		return E.Cause(err, "apps: send signal ", signal, " to process ", pid)
	}
	return nil
}

// Termination is how a process ended (monitorprocesstermination's status).
type Termination struct {
	ExitCode int
	// Signal is what ended it, 0 for a process that ended itself. The device tells it as
	// terminatingSignal, and then no exitCode (iPhone18,2, iOS 27.0.1).
	Signal int
	// Raw is the whole output the device answered.
	Raw map[string]any
}

// TerminationMonitor waits for a process's end on a connection of its own, which the wait
// would otherwise hold.
type TerminationMonitor struct {
	conn *xpc.Conn
	pid  uint64
}

// MonitorTermination asks the device to tell when a process has ended, and returns once
// the request is sent. The device holds its one reply until the process ends, and answers
// at once, with a status of 0, for a process that does not run (pymobiledevice3 eed1fde,
// pymobiledevice3/remote/core_device/app_service.py:184-187): a process that may end at
// once is therefore launched stopped, monitored, and resumed with Resume, or its status is
// lost (seen for an app that exits 0.1 s after its launch, iPhone18,2, iOS 27.0.1).
func MonitorTermination(ctx context.Context, device *coredevice.Device, pid uint64) (*TerminationMonitor, error) {
	conn, err := device.DialXPC(ctx, serviceName)
	if err != nil {
		return nil, E.Cause(err, "apps: wait for process ", pid)
	}
	err = conn.SendContext(ctx, coredevice.FeatureRequest(uuid.NewString(), terminationFeature, "", map[string]any{
		"processToken": map[string]any{"processIdentifier": int64(pid)},
	}), true)
	if err != nil {
		conn.Close()
		return nil, E.Cause(err, "apps: wait for process ", pid)
	}
	return &TerminationMonitor{conn: conn, pid: pid}, nil
}

// Wait answers once the process has ended.
func (m *TerminationMonitor) Wait(ctx context.Context) (Termination, error) {
	defer m.conn.Close()
	for {
		message, err := m.conn.ReceiveMessage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				err = context.Cause(ctx)
			}
			return Termination{}, E.Cause(err, "apps: wait for process ", m.pid)
		}
		if len(message.Body) == 0 {
			continue
		}
		output, err := coredevice.FeatureOutput(terminationFeature, message.Body)
		if err != nil {
			return Termination{}, E.Cause(err, "apps: wait for process ", m.pid)
		}
		status, _ := output["status"].(map[string]any)
		return Termination{ExitCode: number(status["exitCode"]), Signal: number(status["terminatingSignal"]), Raw: output}, nil
	}
}

func number(value any) int {
	switch value := value.(type) {
	case int64:
		return int(value)
	case uint64:
		return int(value)
	}
	return 0
}

// Close gives the wait up.
func (m *TerminationMonitor) Close() error {
	return m.conn.Close()
}

// WaitTermination answers once a process has ended (MonitorTermination).
func WaitTermination(ctx context.Context, device *coredevice.Device, pid uint64) (Termination, error) {
	monitor, err := MonitorTermination(ctx, device, pid)
	if err != nil {
		return Termination{}, err
	}
	return monitor.Wait(ctx)
}

// signalContinue is SIGCONT.
const signalContinue = 19

// Resume lets a process launched stopped go on (LaunchOptions.StartStopped).
func Resume(ctx context.Context, device *coredevice.Device, pid uint64) error {
	return Signal(ctx, device, pid, signalContinue)
}
