package crashreports

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Reason is why the system says a process ended: who saw to it, with a code of theirs.
type Reason struct {
	// Namespace is who, as XNU's bsd/sys/reason.h counts them, and Code what they mean by it.
	Namespace int
	Code      uint64
	// Explanation is what they said about it.
	Explanation string
}

// The namespaces that are looked at here.
const (
	ReasonJetsam       = 1
	ReasonSignal       = 2
	ReasonSpringBoard  = 10
	ReasonRunningBoard = 15
)

var reasonNamespaces = []string{
	1: "JETSAM", "SIGNAL", "CODESIGNING", "HANGTRACER", "TEST", "DYLD", "LIBXPC", "OBJC", "EXEC", "SPRINGBOARD", "TCC",
	"REPORTCRASH", "COREANIMATION", "AGGREGATED", "RUNNINGBOARD", "SKYWALK", "SETTINGS", "LIBSYSTEM", "FOUNDATION",
	"WATCHDOG", "METAL", "WATCHKIT", "GUARD", "ANALYTICS", "SANDBOX", "SECURITY", "ENDPOINTSECURITY", "PAC_EXCEPTION",
	"BLUETOOTH_CHIP", "PORT_SPACE", "WEBKIT", "BACKLIGHTSERVICES", "MEDIA", "ROSETTA", "LIBIGNITION", "BOOTMOUNT",
	38: "REALITYKIT", "AUDIO", "WAKEBOARD", "CORERC", "SELF_RESTRICT", "ARKIT", "CAMERA", "BACKBOARD", "POWEREXCEPTIONS", "SECINIT",
}

// reasonMeanings tells what the codes of the namespaces mean, as XNU's reason.h and kern_memorystatus.h
// and dyld's dyld_priv.h have them.
var reasonMeanings = map[string]map[uint64]string{
	"JETSAM": {
		1:  "the system took its memory",
		2:  "it used more memory than its high-water mark as memory ran short",
		3:  "the system had no more vnodes, which open files need",
		4:  "memory ran short, and it was the least needed: an app in the background goes first",
		5:  "the system read memory back from the disk without end",
		6:  "the system read files again and again, as memory was short",
		7:  "it used more memory than a process of its kind may",
		8:  "the disk was nearly full",
		9:  "it had nothing to do, and its memory was wanted",
		10: "the kernel's own memory ran out",
		11: "the system packed and unpacked memory without end, as it was short",
		12: "there was no more room for packed memory",
		13: "there was hardly room left to swap memory out",
		14: "memory had been short for some time, and it had nothing to do",
		15: "the system could not free memory fast enough",
		16: "its conclave used more memory than it may",
		17: "it had had nothing to do for a long time",
		// CPULIMIT
		100: "it used more of the processor than it may",
	},
	"CODESIGNING": {
		1: "its signature is not valid, or not for this device",
		2: "a page of memory that holds code was not as it was signed: code was changed or made without the right to",
		3: "another process that may not do so asked for its task port",
		4: "it was launched in a way, or from a place, that its signature does not allow",
	},
	"DYLD": {
		1:  "a library that it needs is not there: it is not embedded in the app, or not where it is looked for",
		2:  "a library that it needs is not for this kind of processor or system",
		3:  "a library that it needs is older than it asks for",
		4:  "a symbol that it needs is in none of its libraries: the app was built for another version of one",
		5:  "a library that it needs is not signed as it has to be",
		6:  "the sandbox does not let it read a library that it needs",
		7:  "a library that it needs is damaged",
		9:  "a library that it needs could not be loaded",
		10: "it looked a symbol up in a way that is forbidden",
	},
	"EXEC": {
		1:  "its executable is damaged",
		8:  "a rule of security does not allow it to run",
		10: "its executable could not be decrypted: it is not the App Store's for this Apple ID",
		14: "its executable is for another platform",
	},
	"TCC": {
		0: "it used something private, such as the camera or the photos, without telling why in its Info.plist",
	},
	"SPRINGBOARD": killCodes,
	"FRONTBOARD":  killCodes,
	"RUNNINGBOARD": {
		0x2182bad2: "it held on to an assertion, such as the time it asked for in the background, for too long. End each background task in time, also in its expiration handler",
		0xdead10cc: killCodes[0xdead10cc],
	},
}

// Name is who ended the process, as crash reports name them.
func (r Reason) Name() string {
	if r.Namespace > 0 && r.Namespace < len(reasonNamespaces) && reasonNamespaces[r.Namespace] != "" {
		return reasonNamespaces[r.Namespace]
	}
	return "namespace " + strconv.Itoa(r.Namespace)
}

// Meaning tells what the code says; nothing if that is not known.
func (r Reason) Meaning() string { return meaningOf(r.Name(), r.Code) }

func meaningOf(namespace string, code uint64) string {
	namespace = strings.ToUpper(namespace)
	if meaning := reasonMeanings[namespace][code]; meaning != "" {
		return meaning
	}
	// Others pass these codes on.
	if namespace != "JETSAM" && namespace != "SIGNAL" {
		return killCodes[code]
	}
	return ""
}

// Expected tells whether that is how the system keeps house, or what the user wanted: nothing is wrong
// with the process.
func (r Reason) Expected() bool {
	switch r.Namespace {
	case ReasonJetsam:
		return r.Code == 4 || r.Code == 9 || r.Code == 14 || r.Code == 17
	case ReasonSpringBoard, ReasonRunningBoard:
		return r.Code == 0 || r.Code == 0xdeadfa11
	}
	return false
}

// String writes a reason in a sentence without its end.
func (r Reason) String() string {
	text := r.Name()
	if r.Code != 0 {
		if r.Code < 1024 {
			text += " " + strconv.FormatUint(r.Code, 10)
		} else {
			text += fmt.Sprintf(" 0x%x", r.Code)
		}
	}
	if meaning := r.Meaning(); meaning != "" {
		text += ": " + meaning
	}
	if r.Explanation != "" {
		text += " (" + r.Explanation + ")"
	}
	return text
}

var contextFields = regexp.MustCompile(`\b(domain|code|explanation|reportType|maxTerminationResistance|attrs|exceptionCode):`)

// ParseTerminateContext reads why RunningBoard ends a process, as it writes it:
//
//	<RBSTerminateContext| domain:10 code:0xDEADFA11 explanation:killed from app switcher reportType:None …>
//
// What stands in lines of its own after the explanation is left out.
func ParseTerminateContext(text string) (reason Reason, found bool) {
	_, text, found = strings.Cut(text, "<RBSTerminateContext|")
	if !found {
		return Reason{}, false
	}
	reason.Namespace = ReasonRunningBoard
	places := contextFields.FindAllStringSubmatchIndex(text, -1)
	explained := false
	for index, place := range places {
		name, end := text[place[2]:place[3]], len(text)
		if index+1 < len(places) {
			end = places[index+1][0]
		}
		value := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text[place[1]:end]), ">"))
		switch {
		case name == "domain" && !explained:
			if number, err := strconv.Atoi(value); err == nil {
				reason.Namespace = number
			}
		case name == "code" && !explained:
			reason.Code, _ = strconv.ParseUint(value, 0, 64)
		case name == "explanation" && !explained:
			explained = true
			// What follows is a part of it if it only looks like a field.
			if at := strings.LastIndex(text, " reportType:"); at > place[1] {
				value = text[place[1]:at]
			}
			value, _, _ = strings.Cut(value, "\n")
			reason.Explanation = strings.TrimSpace(value)
		}
	}
	return reason, true
}
