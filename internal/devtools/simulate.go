package devtools

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// framesCommand gives LLDB a command that answers the calls the main thread is in, the innermost first:
// each with the binary, its UUID, the address and where that is in the binary.
var framesCommand = []string{
	"script -l python -- exec(" + strconv.Quote(strings.Join([]string{
		"def swipt_frames(debugger, command, result, internal_dict):",
		"    target = debugger.GetSelectedTarget()",
		"    for frame in list(target.GetProcess().GetThreadAtIndex(0).frames)[:64]:",
		"        module = frame.GetModule()",
		"        if module.IsValid() and module.GetUUIDString():",
		"            start = module.GetObjectFileHeaderAddress().GetLoadAddress(target)",
		"            result.AppendMessage('%s %d %d %s' % (module.GetUUIDString(), frame.GetPC(), frame.GetPC() - start, module.GetFileSpec().GetFilename()))",
	}, "\n")) + ")",
	"command script add --overwrite --function swipt_frames swipt-frames",
}

var frameLine = regexp.MustCompile(`(?m)^([0-9A-Fa-f-]{36}) (\d+) (\d+) ([^"\\\r\n]+?)\r?$`)

// made begins an object of one of MetricKit's classes.
func made(class string) string { return `(id)[(id)[(id)objc_getClass("` + class + `") alloc] ` }

func madeNumber(kind, value string) string {
	return `(id)[(id)objc_getClass("NSNumber") numberWith` + kind + `:` + value + `]`
}

func madeMeasure(value, class, unit string) string {
	return made("NSMeasurement") + `initWithDoubleValue:(double)` + value + ` unit:(id)[(id)objc_getClass("` + class + `") ` + unit + `]]`
}

// simulatedKinds are the made up diagnostics: the key MetricKit has the kind under, and how one is made.
var simulatedKinds = [][2]string{
	{"crashDiagnostics", made("MXCrashDiagnostic") + `initWithMetaData:meta_ applicationVersion:version_ signpostData:none_ pid:pid_ terminationReason:@"Namespace SIGNAL, Code 6" applicationSpecificInfo:nil virtualMemoryRegionInfo:nil ` +
		`exceptionType:` + madeNumber("Int", "10") + ` exceptionCode:` + madeNumber("Int", "0") + ` exceptionReason:reason_ signal:` + madeNumber("Int", "6") + ` stackTrace:tree_]`},
	{"hangDiagnostics", made("MXHangDiagnostic") + `initWithMetaData:meta_ applicationVersion:version_ signpostData:none_ pid:pid_ callStack:tree_ hangDuration:` + madeMeasure("20", "NSUnitDuration", "seconds") + ` hangType:(long)1]`},
	{"cpuExceptionDiagnostics", made("MXCPUExceptionDiagnostic") + `initWithMetaData:meta_ applicationVersion:version_ signpostData:none_ pid:pid_ callStack:tree_ totalCpuTime:` +
		madeMeasure("81", "NSUnitDuration", "seconds") + ` totalSampledTime:` + madeMeasure("90", "NSUnitDuration", "seconds") + `]`},
	{"diskWriteExceptionDiagnostics", made("MXDiskWriteExceptionDiagnostic") + `initWithMetaData:meta_ applicationVersion:version_ signpostData:none_ pid:pid_ totalWritesCaused:` +
		madeMeasure("2000", "NSUnitInformationStorage", "megabytes") + ` stackTrace:tree_]`},
	{"appLaunchDiagnostics", made("MXAppLaunchDiagnostic") + `initWithMetaData:meta_ applicationVersion:version_ signpostData:none_ pid:pid_ callStack:tree_ launchDuration:` + madeMeasure("20", "NSUnitDuration", "seconds") + `]`},
}

// simulation has MetricKit deliver one diagnostic of each kind to whom the app has subscribed, with the
// calls its main thread is in, and answers their JSON as metricTake does. The words say that they are
// made up, where MetricKit has room for words.
func simulation(calls string) (string, error) {
	frames := frameLine.FindAllStringSubmatch(calls, -1)
	if len(frames) == 0 {
		return "", E.New("the main thread's calls are not known")
	}
	var out strings.Builder
	out.WriteString(`(void)dlopen("/System/Library/Frameworks/MetricKit.framework/MetricKit", 2); id frame_ = nil; id inside_ = nil; `)
	// The innermost call holds the one that made it, and so on.
	for index, frame := range slices.Backward(frames) {
		out.WriteString(`inside_ = frame_ ? (id)[(id)objc_getClass("NSArray") arrayWithObject:frame_] : (id)nil; frame_ = ` + made("MXCallStackFrame") +
			`initWithBinaryName:@"` + frame[4] + `" binaryUUID:` + made("NSUUID") + `initWithUUIDString:@"` + frame[1] + `"] address:` + madeNumber("UnsignedLongLong", frame[2]+"ULL") +
			` binaryOffset:` + madeNumber("UnsignedLongLong", frame[3]+"ULL") + ` sampleCount:` + madeNumber("Int", "1") + ` withDepth:(unsigned long)` + strconv.Itoa(index) + ` subFrameArray:inside_]; `)
	}
	out.WriteString(`id tree_ = ` + made("MXCallStackTree") + `initWithThreadArray:(id)[(id)objc_getClass("NSArray") arrayWithObject:` + made("MXCallStackThread") +
		`initWithTopCallStackFrames:(id)[(id)objc_getClass("NSArray") arrayWithObject:frame_] isAttributedThread:(BOOL)1]] aggregatedByProcess:(BOOL)0]; ` +
		`id bundle_ = (id)[(id)objc_getClass("NSBundle") mainBundle]; int pid_ = ((int (*)(void))getpid)(); ` +
		`id version_ = (id)[bundle_ objectForInfoDictionaryKey:@"CFBundleShortVersionString"]; if (!version_) version_ = @"1.0"; ` +
		`id build_ = (id)[bundle_ objectForInfoDictionaryKey:@"CFBundleVersion"]; if (!build_) build_ = @"1"; ` +
		`id meta_ = ` + made("MXMetaData") + `initWithRegionFormat:(id)[(id)[(id)objc_getClass("NSLocale") currentLocale] countryCode] osVersion:(id)[(id)[(id)objc_getClass("NSProcessInfo") processInfo] operatingSystemVersionString] ` +
		`deviceType:@"simulated" appBuildVersion:build_ platformArchitecture:@"arm64e" bundleID:(id)[bundle_ bundleIdentifier] pid:pid_ isTestFlightApp:(BOOL)0]; ` +
		`id none_ = (id)[(id)objc_getClass("NSArray") array]; ` +
		`id reason_ = ` + made("MXCrashDiagnosticObjectiveCExceptionReason") + `initWithComposedMessage:@"simulated by Swipt" formatString:@"simulated by %@" arguments:none_ type:@"SimulatedException" className:@"NSException" exceptionName:@"SimulatedException"]; ` +
		`id all_ = (id)[(id)objc_getClass("NSMutableDictionary") dictionary]; `)
	for _, kind := range simulatedKinds {
		out.WriteString(`(void)[all_ setObject:(id)[(id)objc_getClass("NSArray") arrayWithObject:` + kind[1] + `] forKey:@"` + kind[0] + `"]; `)
	}
	out.WriteString(`id now_ = (id)[(id)objc_getClass("NSDate") date]; id payload_ = ` + made("MXDiagnosticPayload") + `initWithStartDate:now_ endDate:now_ diagnostics:all_]; ` +
		`(void)[` + metricManager + ` deliverDiagnosticPayload:(id)[(id)objc_getClass("NSArray") arrayWithObject:payload_]]; ` +
		`id data_ = (id)[payload_ JSONRepresentation]; (void)[data_ retain]; ` + tellNumbers("data_", "(const void *)[data_ bytes]", "(unsigned long)[data_ length]"))
	return out.String(), nil
}

// SimulateDiagnostics has MetricKit deliver made up diagnostics to an app under LLDB: see Run.Simulate.
func (m *Manager) SimulateDiagnostics(ctx context.Context, bundle string) (data []byte, subscribers int, err error) {
	run := m.underLLDB(bundle)
	if run == nil {
		return nil, 0, E.New("start ", bundle, " with debug_lldb or in an editor first, and let it go on until it has subscribed to MetricKit")
	}
	return run.Simulate(ctx)
}

// Simulate has MetricKit deliver made up diagnostics to the app, as Xcode's Simulate MetricKit Payloads
// does, to try what the app does with them. It answers their JSON and how many the app has subscribed.
func (r *Run) Simulate(ctx context.Context) (data []byte, subscribers int, err error) {
	c, release, err := r.lend(ctx, false)
	if err != nil {
		return nil, 0, err
	}
	defer release()
	for _, command := range framesCommand {
		if _, err = c.ask(ctx, command); err != nil {
			return nil, 0, err
		}
	}
	calls, err := c.ask(ctx, "swipt-frames")
	if err != nil {
		return nil, 0, err
	}
	expression, err := simulation(calls)
	if err != nil {
		return nil, 0, err
	}
	if data, err = c.metricData(ctx, expression); err != nil {
		return nil, 0, E.Cause(err, "have MetricKit deliver diagnostics")
	}
	count, err := c.number(ctx, `unsigned long count_ = (unsigned long)[(id)[`+metricManager+` subscribers] count]; `+tellNumbers("count_"))
	return data, int(count), err
}
