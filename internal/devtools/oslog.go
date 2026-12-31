package devtools

import (
	"maps"
	"math"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// What Xcode has an app load so that its console shows the log: a library of iOS that writes every
// entry to the standard error, with what is known of it, in the order in which the app prints. The
// variables are those Xcode 15 and later launch an app with. Unlike the device's log it has the
// values that are private, as the app itself gives them out (iPhone18,2, iOS 27.0.1).
const (
	logRedirect       = "/usr/lib/libLogRedirect.dylib"
	logRedirectPrefix = "OS_LOG_DT_HOOK_PREFIX"
)

func logRedirection(prefix string) map[string]string {
	return map[string]string{
		// The levels: default, info and debug. Of Apple's own libraries only errors and faults come.
		"OS_LOG_DT_HOOK_MODE":              "0x07",
		"OS_LOG_TRANSLATE_PRINT_MODE":      "0x80",
		logRedirectPrefix:                  prefix,
		"OS_ACTIVITY_TOOLS_PRIVACY":        "YES",
		"OS_ACTIVITY_TOOLS_OVERSIZE":       "YES",
		"IDE_DISABLED_OS_ACTIVITY_DT_MODE": "1",
		// NSLog would write to the standard error as well.
		"CFLOG_FORCE_DISABLE_STDERR": "1",
	}
}

// Log is what is known of an entry of the unified log besides its text.
type Log struct {
	Subsystem string `json:"subsystem,omitempty"`
	Category  string `json:"category,omitempty"`
	// Library is the binary that logged, and Function, File and Line where in it, for a build whose
	// debug information this computer has.
	Library  string `json:"library,omitempty"`
	Function string `json:"function,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Thread   uint64 `json:"thread,omitempty"`
	Activity uint64 `json:"activity,omitempty"`
	// Logged is when it was logged, by the device's clock.
	Logged time.Time `json:"logged,omitzero"`
	// Issue tells that a framework found the app to do something wrong as it runs, which Xcode marks
	// in purple.
	Issue bool `json:"issue,omitempty"`
}

// runtimeIssues is the subsystem that frameworks tell of an app's mistakes with.
const runtimeIssues = "com.apple.runtime-issues"

// mainThreadChecker is the one of Xcode's checker for calls of UIKit on other threads.
const mainThreadChecker = "com.apple.MainThreadChecker"

// isIssue tells whether an entry is what Xcode shows as a runtime issue. Frameworks note things of
// lesser levels under the same subsystem.
func isIssue(subsystem, level string) bool {
	return (subsystem == runtimeIssues || subsystem == mainThreadChecker) && (level == "error" || level == "fault")
}

// source is the entry's subsystem and category in one.
func (l *Log) source() string {
	if l.Category == "" {
		return l.Subsystem
	}
	return l.Subsystem + ":" + l.Category
}

// Place writes where in the code an entry comes from, if it is known.
func (l *Log) Place() string {
	if l.File == "" {
		return ""
	}
	return path.Base(strings.ReplaceAll(l.File, `\`, "/")) + ":" + strconv.Itoa(l.Line)
}

// entryReader reads the lines an app prints and takes the entries of the log out of them. An entry
// is an empty line, which ends one that the app began, then
//
//	OSLOG-1234ABCD 7 80 L 1f {t:1798584706.409334,type:"Error",subsystem:"a.b",lines:3}<TAB>text
//
// and as many lines more as it says. A field is only there if it is not what it was for the entry
// before; null takes it away. Another letter than L is something the library says of itself.
type entryReader struct {
	prefix string
	// output is given what the app prints, and entry what it logs.
	output func(line string)
	entry  func(fields map[string]string, message string)

	fields map[string]string
	// blank tells that an empty line was read, which is the app's own if no entry follows.
	blank bool
	// missing is how many lines the entry in message is short of.
	missing int
	message strings.Builder
}

func newEntryReader(prefix string, output func(string), entry func(map[string]string, string)) *entryReader {
	return &entryReader{prefix: prefix, output: output, entry: entry, fields: make(map[string]string)}
}

func (r *entryReader) line(line string) {
	if r.missing > 0 {
		r.message.WriteString("\n" + line)
		if r.missing--; r.missing == 0 {
			r.finish()
		}
		return
	}
	if fields, message, found := r.header(line); found {
		r.blank = false
		if fields == nil {
			return
		}
		count, _ := strconv.Atoi(fields["lines"])
		delete(fields, "lines")
		// Only what an entry says of itself is not kept for the next.
		for name, value := range fields {
			if value == null {
				delete(r.fields, name)
			} else {
				r.fields[name] = value
			}
		}
		r.message.WriteString(message)
		if r.missing = max(0, count-1); r.missing == 0 {
			r.finish()
		}
		return
	}
	r.flush()
	if line == "" {
		r.blank = true
		return
	}
	r.output(line)
}

// flush gives out an empty line that was held back.
func (r *entryReader) flush() {
	if r.blank {
		r.blank = false
		r.output("")
	}
}

// open tells whether an entry is being read, so that what is there of a line is no line yet.
func (r *entryReader) open(partial string) bool {
	return r.missing > 0 || len(partial) < len(r.prefix) && strings.HasPrefix(r.prefix, partial) || strings.HasPrefix(partial, r.prefix)
}

func (r *entryReader) finish() {
	message := r.message.String()
	r.message.Reset()
	r.entry(maps.Clone(r.fields), message)
}

// header takes an entry's first line apart. Without fields it is none of the app's.
func (r *entryReader) header(line string) (fields map[string]string, message string, found bool) {
	rest, found := strings.CutPrefix(line, r.prefix+" ")
	if !found {
		return nil, "", false
	}
	// The mode, how it is written, what it is and its number.
	parts := strings.SplitN(rest, " ", 5)
	if len(parts) < 5 || !strings.HasPrefix(parts[4], "{") {
		return nil, "", false
	}
	fields, rest, ok := parseFields(parts[4])
	if !ok {
		return nil, "", false
	}
	if parts[2] != "L" {
		return nil, "", true
	}
	return fields, strings.TrimPrefix(rest, "\t"), true
}

// null stands for a value that is taken away.
const null = "\x00"

// parseFields reads {name:value,…}, whose values are numbers, null or texts in quotation marks, and
// answers what follows.
func parseFields(text string) (fields map[string]string, rest string, ok bool) {
	fields = make(map[string]string)
	text = strings.TrimPrefix(text, "{")
	for {
		if rest, end := strings.CutPrefix(text, "}"); end {
			return fields, rest, true
		}
		name, after, found := strings.Cut(text, ":")
		if !found {
			return nil, "", false
		}
		var value string
		if strings.HasPrefix(after, `"`) {
			if value, after, found = unquote(after[1:]); !found {
				return nil, "", false
			}
		} else {
			end := strings.IndexAny(after, ",}")
			if end < 0 {
				return nil, "", false
			}
			if value, after = after[:end], after[end:]; value == "null" {
				value = null
			}
		}
		fields[name] = value
		text = strings.TrimPrefix(after, ",")
	}
}

// unquote reads a text up to its quotation mark. What would end it is written \u0022.
func unquote(text string) (value, rest string, ok bool) {
	var out strings.Builder
	for {
		at := strings.IndexAny(text, `"\`)
		if at < 0 {
			return "", "", false
		}
		out.WriteString(text[:at])
		if text[at] == '"' {
			return out.String(), text[at+1:], true
		}
		text = text[at+1:]
		if len(text) >= 5 && text[0] == 'u' {
			if code, err := strconv.ParseUint(text[1:5], 16, 16); err == nil {
				out.WriteRune(rune(code))
				text = text[5:]
				continue
			}
		}
		if text == "" {
			return "", "", false
		}
		// Another mark after a backslash stands for itself, but for those that C has.
		letter, size := utf8.DecodeRuneInString(text)
		switch letter {
		case 'n':
			letter = '\n'
		case 't':
			letter = '\t'
		case 'r':
			letter = '\r'
		}
		out.WriteRune(letter)
		text = text[size:]
	}
}

// logOf makes of the fields of an entry what is known of it, and answers its level, the binary it
// comes from and where in it.
func logOf(fields map[string]string) (log *Log, level, uuid string, offset uint64) {
	number := func(name string) uint64 {
		value, _ := strconv.ParseUint(fields[name], 0, 64)
		return value
	}
	log = &Log{Subsystem: fields["subsystem"], Category: fields["category"], Thread: number("tid"), Activity: number("aid")}
	if image := fields["imgPath"]; image != "" {
		log.Library = path.Base(image)
	}
	if seconds, err := strconv.ParseFloat(fields["t"], 64); err == nil {
		whole, part := math.Modf(seconds)
		log.Logged = time.Unix(int64(whole), int64(math.Round(part*1e6))*1000)
	}
	level = strings.ToLower(fields["type"])
	if level == "" {
		level = "default"
	}
	log.Issue = isIssue(log.Subsystem, level)
	return log, level, fields["imgUUID"], number("offset")
}
