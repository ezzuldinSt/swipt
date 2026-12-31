package crashreports

import (
	"encoding/json"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// Crash is a crash report's body: the process, why it ended and its threads' stacks, as the device's
// ReportCrash wrote them. The keys are those Apple describes in "Interpreting the JSON format of a
// crash report", and others that iOS 27.0.1 writes (iPhone18,2, 24A446).
type Crash struct {
	head header

	Incident      string         `json:"incident"`
	ReporterKey   string         `json:"crashReporterKey"`
	Process       string         `json:"procName"`
	Path          string         `json:"procPath"`
	PID           int            `json:"pid"`
	Role          string         `json:"procRole"`
	Parent        string         `json:"parentProc"`
	ParentPID     int            `json:"parentPid"`
	Responsible   string         `json:"responsibleProc"`
	ResponsibleID int            `json:"responsiblePid"`
	Version       int            `json:"version"`
	Coalition     string         `json:"coalitionName"`
	CoalitionID   int            `json:"coalitionID"`
	Captured      string         `json:"captureTime"`
	Launched      string         `json:"procLaunch"`
	Model         string         `json:"modelCode"`
	CPU           string         `json:"cpuType"`
	Translated    bool           `json:"translated"`
	Baseband      string         `json:"basebandVersion"`
	Bundle        bundleInfo     `json:"bundleInfo"`
	Store         storeInfo      `json:"storeInfo"`
	OS            osVersion      `json:"osVersion"`
	Exception     CrashException `json:"exception"`
	Termination   CrashEnd       `json:"termination"`
	IsCorpse      any            `json:"isCorpse"`
	IsNonFatal    any            `json:"isNonFatal"`
	IsSimulated   any            `json:"isSimulated"`
	IsBeta        any            `json:"isBeta"`
	// Faulting is the index of the thread that crashed.
	Faulting *int          `json:"faultingThread"`
	Threads  []CrashThread `json:"threads"`
	Images   []CrashImage  `json:"usedImages"`
	Cache    *CrashImage   `json:"sharedCache"`
	// Information is what libraries said as the process died: an abort message, a Swift fatal error's
	// text, an uncaught exception's reason; by library.
	Information    map[string][]string `json:"asi"`
	Signatures     []string            `json:"asiSignatures"`
	InfoBacktraces []string            `json:"asiBacktraces"`
	// LastException is the stack of the Objective-C exception that was not caught.
	LastException []CrashFrame `json:"lastExceptionBacktrace"`
	Triage        string       `json:"ktriageinfo"`
	Region        string       `json:"vmRegionInfo"`
	OldRegion     string       `json:"vmregioninfo"`
	VMSummary     string       `json:"vmSummary"`
	Notes         []string     `json:"reportNotes"`
}

type bundleInfo struct {
	Identifier string `json:"CFBundleIdentifier"`
	Version    string `json:"CFBundleShortVersionString"`
	Build      string `json:"CFBundleVersion"`
	StoreTools string `json:"DTAppStoreToolsBuild"`
}

type storeInfo struct {
	Variant string `json:"applicationVariant"`
	Vendor  string `json:"deviceIdentifierForVendor"`
}

type osVersion struct {
	Train   string `json:"train"`
	Build   string `json:"build"`
	Release string `json:"releaseType"`
}

// CrashException is the Mach exception that ended the process.
type CrashException struct {
	Type    string   `json:"type"`
	Signal  string   `json:"signal"`
	Codes   string   `json:"codes"`
	Raw     []uint64 `json:"rawCodes"`
	Subtype string   `json:"subtype"`
	Message string   `json:"message"`
}

// CrashEnd is the reason the system gives for ending the process.
type CrashEnd struct {
	Namespace string   `json:"namespace"`
	Code      uint64   `json:"code"`
	Indicator string   `json:"indicator"`
	ByProcess string   `json:"byProc"`
	ByPID     int      `json:"byPid"`
	Reasons   []string `json:"reasons"`
	Details   []string `json:"details"`
}

// CrashThread is a thread's stack.
type CrashThread struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Queue     string `json:"queue"`
	Triggered bool   `json:"triggered"`
	// Length is how many frames the stack had, where the report left some out.
	Length int          `json:"originalLength"`
	State  *ThreadState `json:"threadState"`
	Frames []CrashFrame `json:"frames"`
}

// ThreadState are a thread's registers as it crashed.
type ThreadState struct {
	Flavor string     `json:"flavor"`
	X      []Register `json:"x"`
	FP     Register   `json:"fp"`
	LR     Register   `json:"lr"`
	SP     Register   `json:"sp"`
	PC     Register   `json:"pc"`
	CPSR   Register   `json:"cpsr"`
	FAR    Register   `json:"far"`
	ESR    Register   `json:"esr"`
}

// Register is a register, with what the device found its value to be.
type Register struct {
	Value          uint64 `json:"value"`
	Description    string `json:"description"`
	Symbol         string `json:"symbol"`
	SymbolLocation uint64 `json:"symbolLocation"`
	Selector       string `json:"objc-selector"`
}

// CrashFrame is a frame: an offset in one of the images, which the device named when it could.
type CrashFrame struct {
	Image          int    `json:"imageIndex"`
	Offset         uint64 `json:"imageOffset"`
	Symbol         string `json:"symbol"`
	SymbolLocation uint64 `json:"symbolLocation"`
	// File and Line are a source line the device itself knew, which it rarely does.
	File    string `json:"sourceFile"`
	Line    int    `json:"sourceLine"`
	Inlined bool   `json:"inline"`
}

// CrashImage is a binary the process had loaded.
type CrashImage struct {
	Name string `json:"name"`
	Path string `json:"path"`
	UUID string `json:"uuid"`
	Base uint64 `json:"base"`
	Size uint64 `json:"size"`
	Arch string `json:"arch"`
	// Source tells what it is: P a binary, S the shared cache as a whole, A none.
	Source string `json:"source"`
}

// ParseCrash reads a crash report. A report of another kind, such as a jetsam event, has no threads
// and is answered with an error.
func ParseCrash(data []byte) (*Crash, error) {
	head, body, err := splitReport(data)
	if err != nil {
		return nil, err
	}
	crash := Crash{head: head}
	if err := json.Unmarshal(body, &crash); err != nil {
		return nil, E.Cause(err, "crashreports: read the report's body")
	}
	if len(crash.Threads) == 0 {
		return nil, E.New("crashreports: the report has no threads; it is not a crash")
	}
	return &crash, nil
}

// crashed is the index of the thread that crashed, or -1.
func (c *Crash) crashed() int {
	for index, thread := range c.Threads {
		if thread.Triggered {
			return index
		}
	}
	if c.Faulting != nil && *c.Faulting >= 0 && *c.Faulting < len(c.Threads) {
		return *c.Faulting
	}
	return -1
}

// Frame is a frame with its names. One address is several frames where functions were inlined, each
// with a number of its own, as in Apple's reports.
type Frame struct {
	Image   string
	Address uint64
	// ImageBase is where the image is, and ImageOffset how far in it the address is.
	ImageBase, ImageOffset uint64
	Place
	// Missing tells that it is the app's own, and that nothing on this computer names it.
	Missing bool
	// index is the frame's number, and from that of the report's frame it was made of.
	index, from int
}

// frames names stacks: with the names of the builds on this computer, which add the source lines,
// else with the device's, else with those of the system's libraries.
func (c *Crash) frames(names Names, stacks ...[]CrashFrame) [][]Frame {
	out := make([][]Frame, len(stacks))
	for which, stack := range stacks {
		for index, frame := range stack {
			named := Frame{from: index, Image: "???", ImageOffset: frame.Offset}
			var image CrashImage
			if frame.Image >= 0 && frame.Image < len(c.Images) {
				image = c.Images[frame.Image]
				named.Address, named.ImageBase = image.Base+frame.Offset, image.Base
				if image.Name != "" {
					named.Image = image.Name
				}
			}
			// The first frame of the thread that crashed was at its address; the others return there.
			places := names.at(image.UUID, frame.Offset, index > 0)
			if len(places) == 0 && image.Source == "S" && names.InCache != nil {
				if uuid, path, inside, found := names.InCache(image.UUID, frame.Offset); found {
					named.Image, named.ImageOffset, named.ImageBase = baseName(path), inside, named.Address-inside
					places = names.at(uuid, inside, index > 0)
				}
			}
			if own := len(places) > 0 && places[0].Local; !own && frame.Symbol != "" {
				places = []Place{{Function: frame.Symbol, Offset: frame.SymbolLocation, File: frame.File, Line: frame.Line, Inlined: frame.Inlined}}
			}
			if len(places) == 0 {
				names.lacks(image.UUID, frame.Offset)
				places = []Place{{}}
			}
			named.Missing = !places[0].Local && ofApp(image.Path)
			for _, place := range places {
				named.Place, named.index = place, len(out[which])
				out[which] = append(out[which], named)
			}
		}
	}
	var all []*Place
	for which := range out {
		for index := range out[which] {
			if out[which][index].Function != "" {
				all = append(all, &out[which][index].Place)
			}
		}
	}
	names.demangle(all)
	return out
}

// ofApp tells whether an image is part of the app, not of the system, by its path.
func ofApp(path string) bool {
	return strings.Contains(path, "/Bundle/Application/") || strings.Contains(path, "/Containers/")
}
