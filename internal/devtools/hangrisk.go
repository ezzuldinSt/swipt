package devtools

import (
	"encoding/hex"
	"encoding/json"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
	"github.com/swipt-automation/swipt/internal/unifiedlog"
)

// What the Thread Performance Checker finds comes in the device's log alone: an app that gives out its
// log leaves it out. An entry's text is what Xcode reads,
//
//	__delegate_identifier__:Performance Diagnostics__:::____message__:{"message":"…","antipattern trigger":"usleep",…}'C9 B3 …'
//
// or the message alone, and then the calls that led there: of each the UUID of its binary and how far
// in it is, as twenty bytes (libRPAC.dylib of iOS 27.0.1).
const (
	riskMark = "____message__:"

	callSize = 16 + 4
)

type hangRisk struct {
	text  string
	calls []crashreports.Call
}

func parseHangRisk(message string) hangRisk {
	text := message
	var calls []crashreports.Call
	if at := strings.LastIndexByte(strings.TrimSuffix(text, "'"), '\''); at >= 0 && strings.HasSuffix(text, "'") {
		if data, err := hex.DecodeString(strings.ReplaceAll(text[at+1:len(text)-1], " ", "")); err == nil {
			text = text[:at]
			for ; len(data) >= callSize; data = data[callSize:] {
				uuid := hex.EncodeToString(data[:16])
				if strings.Trim(uuid, "0") == "" {
					break
				}
				uuid = strings.ToUpper(uuid[:8] + "-" + uuid[8:12] + "-" + uuid[12:16] + "-" + uuid[16:20] + "-" + uuid[20:])
				calls = append(calls, crashreports.Call{UUID: uuid, Offset: uint64(data[16]) | uint64(data[17])<<8 | uint64(data[18])<<16 | uint64(data[19])<<24})
			}
		}
	}
	if _, body, found := strings.Cut(text, riskMark); found {
		var told struct {
			Message string `json:"message"`
			Trigger string `json:"antipattern trigger"`
		}
		if json.Unmarshal([]byte(body), &told) == nil && told.Message != "" {
			text = told.Message
			if told.Trigger != "" && !strings.Contains(text, told.Trigger) {
				text += " (" + told.Trigger + ")"
			}
		}
	}
	return hangRisk{text, calls}
}

// isHangRisk tells what the checker logged from all else.
func isHangRisk(subsystem, image string) bool {
	return subsystem == runtimeIssues && path.Base(image) == path.Base(hangRiskLibrary)
}

// IssueText is the text of an entry of the log as it is shown: that of what the checker of hang risks
// found with the stack under it, any other as it is.
func (m *Manager) IssueText(subsystem, image, message string) string {
	if !isHangRisk(subsystem, image) {
		return message
	}
	text, _ := m.hangRisk(message)
	return text
}

// hangRisk makes of a finding what is shown, and answers the place in the source of the innermost call
// that a build on this computer has.
func (m *Manager) hangRisk(message string) (string, crashreports.Place) {
	var place crashreports.Place
	risk := parseHangRisk(message)
	var out strings.Builder
	out.WriteString(risk.text)
	for index, call := range m.reportNames().Stack(risk.calls) {
		out.WriteString("\n  " + strconv.Itoa(index) + "  " + call.Text(m.libraryName(call.UUID)))
		if call.Local && call.File != "" && place.File == "" {
			place = call.Place
		}
	}
	return out.String(), place
}

// noteImages keeps what the binaries of a process are called.
func (m *Manager) noteImages(images []debugserver.Image) {
	for _, image := range images {
		if image.UUID != "" && image.Path != "" {
			m.binaries.Store(strings.ToUpper(image.UUID), image.Name())
		}
	}
}

// libraryName is what a binary is called, by its UUID: one of a build on this computer, one that has
// logged something or was seen in a debugged process, or a library of the system.
func (m *Manager) libraryName(uuid string) string {
	uuid = strings.ToUpper(uuid)
	for _, build := range m.Symbols.Builds() {
		if strings.EqualFold(build.UUID, uuid) {
			return build.Name
		}
	}
	if name, seen := m.binaries.Load(uuid); seen {
		return name.(string)
	}
	m.reportNames()
	if where := m.kept.Path(uuid); where != "" {
		return path.Base(where)
	}
	m.listed.Do(func() {
		if m.Logs != "" {
			m.system = unifiedlog.CacheLibraries(filepath.Join(m.Logs, textsFolder))
		}
	})
	if where := m.system[uuid]; where != "" {
		return path.Base(where)
	}
	if m.Logs != "" {
		if where := unifiedlog.BinaryPath(filepath.Join(m.Logs, textsFolder), uuid); where != "" {
			m.binaries.Store(uuid, path.Base(where))
			return path.Base(where)
		}
	}
	return ""
}

// isHang tells whether an entry says that the app's main thread did not answer for a while, which iOS
// notes in the app's own log and Xcode shows: "Hang detected: 1.50s (debugger attached, not reporting)".
// Without a debugger it notes each twice, and the second time what it does about it.
func isHang(subsystem, message string) bool {
	return subsystem == "com.apple.hangtracer" && strings.HasPrefix(message, "Hang detected: ") && !strings.HasSuffix(message, "(always-on hang reporting)")
}
