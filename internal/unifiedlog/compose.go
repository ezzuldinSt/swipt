package unifiedlog

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

const (
	missingData = "<decode: missing data>"
	privateData = "<private>"
)

// conversion is a place in a format for a value: %{public}-10.3lld.
type conversion struct {
	// types are what is in the braces, less who may see it.
	types                          []string
	left, zero, plus, space, sharp bool
	width, precision               int
	// widthAsked and precisionAsked tell that a value gives them; without a precision it is -1.
	widthAsked, precisionAsked bool
	length                     string
	verb                       byte
}

// parseConversion reads one after its percent sign and answers what follows it.
func parseConversion(format string) (c conversion, rest string, ok bool) {
	c.precision = -1
	if strings.HasPrefix(format, "{") {
		end := strings.IndexByte(format, '}')
		if end < 0 {
			return c, format, false
		}
		for part := range strings.SplitSeq(format[1:end], ",") {
			switch part = strings.TrimSpace(part); part {
			case "", "public", "private", "sensitive", "auto":
			default:
				c.types = append(c.types, part)
			}
		}
		format = format[end+1:]
	}
flags:
	for format != "" {
		switch format[0] {
		case '-':
			c.left = true
		case '0':
			c.zero = true
		case '+':
			c.plus = true
		case ' ':
			c.space = true
		case '#':
			c.sharp = true
		case '\'':
		default:
			break flags
		}
		format = format[1:]
	}
	number := func() (int, bool) {
		if strings.HasPrefix(format, "*") {
			format = format[1:]
			return 0, true
		}
		end := 0
		for end < len(format) && format[end] >= '0' && format[end] <= '9' {
			end++
		}
		value, _ := strconv.Atoi(format[:end])
		format = format[end:]
		return min(value, 1<<16), false
	}
	c.width, c.widthAsked = number()
	if strings.HasPrefix(format, ".") {
		format = format[1:]
		c.precision, c.precisionAsked = number()
	}
	end := 0
	for end < len(format) && strings.IndexByte("hljqtzL", format[end]) >= 0 {
		end++
	}
	c.length, format = format[:end], format[end:]
	if format == "" {
		return c, format, false
	}
	c.verb = format[0]
	return c, format[1:], true
}

// compose fills a format with values, as the device does when it shows an entry. Times are written as
// in a zone. What comes of each kind of value is what an iPhone18,2, iOS 27.0.1, made of the same.
func compose(format string, values []item, zone *time.Location) string {
	var out strings.Builder
	next := func() (item, bool) {
		if len(values) == 0 {
			return item{}, false
		}
		value := values[0]
		values = values[1:]
		return value, true
	}
	for format != "" {
		before, after, found := strings.Cut(format, "%")
		out.WriteString(before)
		if !found {
			break
		}
		if strings.HasPrefix(after, "%") {
			out.WriteByte('%')
			format = after[1:]
			continue
		}
		c, rest, ok := parseConversion(after)
		if !ok {
			out.WriteString("%" + after)
			break
		}
		format = rest
		if c.verb == 'm' && (len(values) == 0 || values[0].kind>>4 != itemErrno && values[0].kind>>4 != itemScalar) {
			out.WriteString(missingData)
			continue
		}
		mask := ""
		if len(values) > 0 && values[0].kind>>4 == itemMask {
			value, _ := next()
			mask = text(value.data)
		}
		if c.widthAsked {
			if value, is := next(); is {
				if c.width = int(value.signed()); c.width < 0 {
					c.left, c.width = true, -c.width
				}
				c.width = min(c.width, 1<<16)
			}
		}
		if c.precisionAsked && len(values) > 1 && values[0].kind>>4 == itemScalar {
			value, _ := next()
			c.precision = int(value.signed())
		}
		if len(values) > 0 && values[0].kind>>4 == itemCount {
			value, _ := next()
			c.precision = int(value.signed())
		}
		value, is := next()
		if !is {
			out.WriteString(missingData)
			continue
		}
		shown, whole := c.show(value, mask, zone)
		if !whole {
			shown = c.pad(shown)
		}
		out.WriteString(shown)
	}
	return out.String()
}

func (c *conversion) pad(text string) string {
	missing := c.width - len([]rune(text))
	if missing <= 0 {
		return text
	}
	if c.left {
		return text + strings.Repeat(" ", missing)
	}
	return strings.Repeat(" ", missing) + text
}

// signed is the number that a value is.
func (v item) signed() int64 {
	switch len(v.data) {
	case 1:
		return int64(int8(v.data[0]))
	case 2:
		return int64(int16(binary.LittleEndian.Uint16(v.data)))
	case 4:
		return int64(int32(binary.LittleEndian.Uint32(v.data)))
	case 8, 16:
		return int64(binary.LittleEndian.Uint64(v.data))
	}
	return 0
}

func (v item) unsigned() uint64 {
	switch len(v.data) {
	case 1:
		return uint64(v.data[0])
	case 2:
		return uint64(binary.LittleEndian.Uint16(v.data))
	case 4:
		return uint64(binary.LittleEndian.Uint32(v.data))
	case 8, 16:
		return binary.LittleEndian.Uint64(v.data)
	}
	return 0
}

// show writes a value. What stands for one that the log does not have, and what is written by its
// type, is whole: it is not brought to the width that the format asks for.
func (c *conversion) show(value item, mask string, zone *time.Location) (text string, whole bool) {
	kind := value.kind >> 4
	if kind == itemHash || mask != "" && !value.withheld && kind != itemScalar {
		if len(value.data) == 0 {
			return "<mask.hash: (null)>", true
		}
		return "<mask.hash: '" + base64.StdEncoding.EncodeToString(value.data) + "'>", true
	}
	if value.withheld {
		return privateData, true
	}
	for _, name := range c.types {
		if text, known := decoded(name, value, zone); known {
			return text, true
		}
	}
	return c.plain(value), false
}

// plain writes a value as printf does, without its padding.
func (c *conversion) plain(value item) string {
	switch c.verb {
	case 'd', 'i', 'D':
		number := value.signed()
		switch c.length {
		case "hh":
			number = int64(int8(number))
		case "h":
			number = int64(int16(number))
		}
		sign := ""
		magnitude := uint64(number)
		switch {
		case number < 0:
			sign, magnitude = "-", -magnitude
		case c.plus:
			sign = "+"
		case c.space:
			sign = " "
		}
		return c.digits(sign, strconv.FormatUint(magnitude, 10))
	case 'u', 'U', 'x', 'X', 'o', 'O':
		number := value.unsigned()
		switch c.length {
		case "hh":
			number = uint64(uint8(number))
		case "h":
			number = uint64(uint16(number))
		}
		base, prefix := 10, ""
		switch c.verb {
		case 'x':
			base, prefix = 16, "0x"
		case 'X':
			base, prefix = 16, "0X"
		case 'o', 'O':
			base, prefix = 8, "0"
		}
		if !c.sharp || number == 0 {
			prefix = ""
		}
		digits := strconv.FormatUint(number, base)
		if c.verb == 'X' {
			digits = strings.ToUpper(digits)
		}
		return c.digits(prefix, digits)
	case 'p':
		return "0x" + strconv.FormatUint(value.unsigned(), 16)
	case 'c', 'C':
		if letter := rune(value.unsigned() & math.MaxInt32); letter != 0 {
			return string(letter)
		}
		return ""
	case 'm':
		return errorText(int(value.signed()))
	case 'a', 'A', 'e', 'E', 'f', 'F', 'g', 'G':
		return c.float(value)
	case 's', 'S', '@':
		return c.words(value)
	case 'P':
		data := value.data
		if c.precision >= 0 && c.precision < len(data) {
			data = data[:c.precision]
		}
		return fmt.Sprintf("'% X'", data)
	}
	return missingData
}

func (c *conversion) words(value item) string {
	kind := value.kind >> 4
	if kind == itemScalar && len(value.data) == 8 {
		// An object that was no text is told by where it was.
		return "0x" + strconv.FormatUint(value.unsigned(), 16)
	}
	if len(value.data) == 0 {
		if c.verb == '@' || kind == itemObject {
			return "(null)"
		}
		return ""
	}
	if kind == itemWide {
		units := make([]uint16, len(value.data)/2)
		for index := range units {
			units[index] = binary.LittleEndian.Uint16(value.data[2*index:])
		}
		return strings.TrimRight(string(utf16.Decode(units)), "\x00")
	}
	words := text(value.data)
	if c.precision >= 0 && c.precision < len(words) && c.verb != '@' {
		words = words[:c.precision]
	}
	return strings.ToValidUTF8(words, "\uFFFD")
}

// digits puts a whole number together as printf does.
func (c *conversion) digits(sign, digits string) string {
	if c.precision == 0 && digits == "0" {
		digits = ""
	}
	least := c.precision
	if c.precision < 0 && c.zero && !c.left {
		least = c.width - len(sign)
	}
	if missing := least - len(digits); missing > 0 {
		digits = strings.Repeat("0", missing) + digits
	}
	return sign + digits
}

func (c *conversion) float(value item) string {
	number := math.Float64frombits(value.unsigned())
	if len(value.data) == 4 {
		number = float64(math.Float32frombits(uint32(value.unsigned())))
	}
	sign := ""
	switch {
	case math.Signbit(number) && !math.IsNaN(number):
		sign, number = "-", -number
	case c.plus:
		sign = "+"
	case c.space:
		sign = " "
	}
	upper := c.verb < 'a'
	lower := c.verb | 0x20
	var digits string
	switch {
	case math.IsInf(number, 0):
		digits = "inf"
	case math.IsNaN(number):
		digits = "nan"
	default:
		precision := c.precision
		if precision < 0 && lower != 'a' {
			precision = 6
		}
		if lower == 'g' && precision == 0 {
			precision = 1
		}
		if lower == 'a' {
			lower = 'x'
		}
		digits = strconv.FormatFloat(number, lower, precision, 64)
		if lower == 'g' {
			// The C library changes to an exponent from the precision on, and has two digits of it.
			digits = general(number, precision, c.sharp)
		}
		if c.zero && !c.left {
			if missing := c.width - len(sign) - len(digits); missing > 0 {
				digits = strings.Repeat("0", missing) + digits
			}
		}
	}
	if upper {
		digits = strings.ToUpper(digits)
	}
	return sign + digits
}

// general is %g: the shorter of the two ways to write a number, without zeros at its end.
func general(number float64, precision int, zeros bool) string {
	exponent := 0
	if number != 0 {
		text := strconv.FormatFloat(number, 'e', precision-1, 64)
		exponent, _ = strconv.Atoi(text[strings.IndexByte(text, 'e')+1:])
	}
	trim := func(text string) string {
		if zeros || !strings.Contains(text, ".") {
			return text
		}
		return strings.TrimRight(strings.TrimRight(text, "0"), ".")
	}
	if exponent < -4 || exponent >= precision {
		text := strconv.FormatFloat(number, 'e', precision-1, 64)
		at := strings.IndexByte(text, 'e')
		return trim(text[:at]) + text[at:]
	}
	return trim(strconv.FormatFloat(number, 'f', precision-1-exponent, 64))
}

// decoded writes a value as the type that its format names, those of os_log(3) and a few that the
// frameworks use.
func decoded(name string, value item, zone *time.Location) (string, bool) {
	if text, known := named(name, value); known {
		return text, true
	}
	data := value.data
	scalar := value.kind>>4 == itemScalar && len(data) <= 8
	if scalar {
		switch name {
		case "BOOL":
			if value.unsigned() != 0 {
				return "YES", true
			}
			return "NO", true
		case "bool":
			return strconv.FormatBool(value.unsigned() != 0), true
		case "darwin.errno", "errno":
			number := int(value.signed())
			text := errorText(number)
			if number == 0 {
				text = "Success"
			}
			return "[" + strconv.Itoa(number) + ": " + text + "]", true
		case "mach.errno":
			number := uint32(value.unsigned())
			if number == 0 {
				return "[0: " + kernelText(0) + "]", true
			}
			return fmt.Sprintf("[0x%x: %s]", number, kernelText(number)), true
		case "darwin.signal":
			number := int(value.signed())
			if number > 0 && number < len(signals) {
				what, _, _ := strings.Cut(signals[number][1], ":")
				return "[" + strings.ToLower(signals[number][0]) + ": " + what + "]", true
			}
			return "[" + strconv.Itoa(number) + ": Unknown signal]", true
		case "darwin.mode":
			return modeText(uint32(value.unsigned())), true
		case "time_t":
			return time.Unix(value.signed(), 0).In(zone).Format("2006-01-02 15:04:05-0700"), true
		case "bytes":
			return amount(value.unsigned(), 1000, "B"), true
		case "iec-bytes":
			return amount(value.unsigned(), 1024, "B"), true
		case "bitrate":
			return amount(value.unsigned(), 1000, "bps"), true
		case "iec-bitrate":
			return amount(value.unsigned(), 1024, "bps"), true
		case "network:in_addr":
			var address [4]byte
			binary.LittleEndian.PutUint32(address[:], uint32(value.unsigned()))
			return netip.AddrFrom4(address).String(), true
		}
		return "", false
	}
	switch name {
	case "uuid_t":
		if len(data) == 16 {
			return UUID(data).String(), true
		}
	case "network:in6_addr":
		if len(data) == 16 {
			return netip.AddrFrom16([16]byte(data)).String(), true
		}
	case "network:in_addr":
		if len(data) == 4 {
			return netip.AddrFrom4([4]byte(data)).String(), true
		}
	case "network:sockaddr":
		return socketAddress(data)
	case "timeval":
		if len(data) == 16 {
			return time.Unix(int64(binary.LittleEndian.Uint64(data)), int64(binary.LittleEndian.Uint32(data[8:]))*1000).In(zone).Format("2006-01-02 15:04:05.000000-0700"), true
		}
	case "timespec":
		if len(data) == 16 {
			return time.Unix(int64(binary.LittleEndian.Uint64(data)), int64(binary.LittleEndian.Uint64(data[8:]))).In(zone).Format("2006-01-02 15:04:05.000000000-0700"), true
		}
	}
	return "", false
}

// socketAddress reads a sockaddr of Darwin's: its length, its family, then what that has.
func socketAddress(data []byte) (string, bool) {
	if len(data) < 2 {
		return "", false
	}
	const families, ipv4, ipv6 = 0, 2, 30
	switch data[1] {
	case families:
		return "<sockaddr unspecified>", true
	case ipv4:
		if len(data) >= 8 {
			text := netip.AddrFrom4([4]byte(data[4:8])).String()
			if port := binary.BigEndian.Uint16(data[2:]); port != 0 {
				text += ":" + strconv.Itoa(int(port))
			}
			return text, true
		}
	case ipv6:
		if len(data) >= 24 {
			text := netip.AddrFrom16([16]byte(data[8:24])).String()
			if len(data) >= 28 {
				// The device writes the name of the interface, which the log does not tell.
				if scope := binary.LittleEndian.Uint32(data[24:]); scope != 0 {
					text += "%" + strconv.FormatUint(uint64(scope), 10)
				}
			}
			if port := binary.BigEndian.Uint16(data[2:]); port != 0 {
				text += "." + strconv.Itoa(int(port))
			}
			return text, true
		}
	}
	return "", false
}

// amount writes a number of bytes or bits a second with the prefix that keeps it short: two places
// after the point, of which only what fits into four letters is shown.
func amount(number uint64, step float64, unit string) string {
	prefixes := []string{"", "k", "M", "G", "T", "P", "E"}
	if step == 1024 {
		prefixes = []string{"", "Ki", "Mi", "Gi", "Ti", "Pi", "Ei"}
	}
	value, index := float64(number), 0
	for value >= 1000 && index < len(prefixes)-1 {
		value /= step
		index++
	}
	text := strconv.FormatFloat(value, 'f', 2, 64)
	if len(text) > 4 {
		text = text[:4]
	}
	if strings.Contains(text, ".") {
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	}
	return text + " " + prefixes[index] + unit
}

func modeText(mode uint32) string {
	kinds := map[uint32]byte{0o010: 'p', 0o020: 'c', 0o040: 'd', 0o060: 'b', 0o100: '-', 0o120: 'l', 0o140: 's', 0o160: 'w'}
	kind, known := kinds[mode>>9&0o170]
	if !known {
		kind = '?'
	}
	out := []byte{kind}
	for index, letter := range []byte("rwxrwxrwx") {
		if mode>>(8-index)&1 == 0 {
			letter = '-'
		}
		out = append(out, letter)
	}
	for index, special := range []byte("sst") {
		if mode>>(11-index)&1 == 0 {
			continue
		}
		at := 3 + 3*index
		if out[at] == '-' {
			special -= 'a' - 'A'
		}
		out[at] = special
	}
	return string(out)
}

func errorText(number int) string {
	if number >= 0 && number < len(errorTexts) {
		return errorTexts[number]
	}
	return fmt.Sprint("Unknown error: ", number)
}

// kernelText is what mach_error_string answers for the codes of the kernel and of its messages.
func kernelText(code uint32) string {
	if code < uint32(len(kernelTexts)) {
		return "(os/kern) " + kernelTexts[code]
	}
	if text := messageTexts[code]; text != "" {
		return text
	}
	return "unknown error code"
}

var (
	kernelTexts = [...]string{
		"successful", "invalid address", "protection failure", "no space available", "invalid argument", "failure", "resource shortage",
		"not receiver", "no access", "memory failure", "memory error", "already in set", "not in set", "name exists", "aborted", "invalid name",
		"invalid task", "invalid right", "invalid value", "urefs overflow", "invalid capability", "right exists", "invalid host", "memory present",
	}
	messageTexts = map[uint32]string{
		0x10000002: "(ipc/send) invalid data", 0x10000003: "(ipc/send) invalid destination port", 0x10000004: "(ipc/send) timed out",
		0x10000007: "(ipc/send) interrupted", 0x10000009: "(ipc/send) invalid reply port", 0x1000000a: "(ipc/send) invalid port right",
		0x10004002: "(ipc/rcv) invalid name", 0x10004003: "(ipc/rcv) timed out", 0x10004005: "(ipc/rcv) interrupted", 0x10004009: "(ipc/rcv) port died",
	}
)

// stateText writes what a process told of its state.
func stateText(kind uint32, library, decoder string, data []byte) string {
	switch kind {
	case 1:
		return ": a property list of " + strconv.Itoa(len(data)) + " bytes"
	case 2:
		return ": a protocol buffer of " + strconv.Itoa(len(data)) + " bytes"
	}
	return ": " + library + " " + decoder + ", " + strconv.Itoa(len(data)) + " bytes"
}

// signals are Darwin's, by their numbers, as <signal.h> and strsignal name them.
var signals = [...][2]string{
	{},
	{"SIGHUP", "Hangup: 1"},
	{"SIGINT", "Interrupt: 2"},
	{"SIGQUIT", "Quit: 3"},
	{"SIGILL", "Illegal instruction: 4"},
	{"SIGTRAP", "Trace/BPT trap: 5"},
	{"SIGABRT", "Abort trap: 6"},
	{"SIGEMT", "EMT trap: 7"},
	{"SIGFPE", "Floating point exception: 8"},
	{"SIGKILL", "Killed: 9"},
	{"SIGBUS", "Bus error: 10"},
	{"SIGSEGV", "Segmentation fault: 11"},
	{"SIGSYS", "Bad system call: 12"},
	{"SIGPIPE", "Broken pipe: 13"},
	{"SIGALRM", "Alarm clock: 14"},
	{"SIGTERM", "Terminated: 15"},
	{"SIGURG", "Urgent I/O condition: 16"},
	{"SIGSTOP", "Suspended (signal): 17"},
	{"SIGTSTP", "Suspended: 18"},
	{"SIGCONT", "Continued: 19"},
	{"SIGCHLD", "Child exited: 20"},
	{"SIGTTIN", "Stopped (tty input): 21"},
	{"SIGTTOU", "Stopped (tty output): 22"},
	{"SIGIO", "I/O possible: 23"},
	{"SIGXCPU", "Cputime limit exceeded: 24"},
	{"SIGXFSZ", "Filesize limit exceeded: 25"},
	{"SIGVTALRM", "Virtual timer expired: 26"},
	{"SIGPROF", "Profiling timer expired: 27"},
	{"SIGWINCH", "Window size changes: 28"},
	{"SIGINFO", "Information request: 29"},
	{"SIGUSR1", "User defined signal 1: 30"},
	{"SIGUSR2", "User defined signal 2: 31"},
}

// errorTexts are what Darwin's strerror answers, by number.
var errorTexts = [...]string{
	"Undefined error: 0", "Operation not permitted", "No such file or directory", "No such process", "Interrupted system call",
	"Input/output error", "Device not configured", "Argument list too long", "Exec format error", "Bad file descriptor",
	"No child processes", "Resource deadlock avoided", "Cannot allocate memory", "Permission denied", "Bad address",
	"Block device required", "Resource busy", "File exists", "Cross-device link", "Operation not supported by device",
	"Not a directory", "Is a directory", "Invalid argument", "Too many open files in system", "Too many open files",
	"Inappropriate ioctl for device", "Text file busy", "File too large", "No space left on device", "Illegal seek",
	"Read-only file system", "Too many links", "Broken pipe", "Numerical argument out of domain", "Result too large",
	"Resource temporarily unavailable", "Operation now in progress", "Operation already in progress", "Socket operation on non-socket",
	"Destination address required", "Message too long", "Protocol wrong type for socket", "Protocol not available",
	"Protocol not supported", "Socket type not supported", "Operation not supported", "Protocol family not supported",
	"Address family not supported by protocol family", "Address already in use", "Can't assign requested address", "Network is down",
	"Network is unreachable", "Network dropped connection on reset", "Software caused connection abort", "Connection reset by peer",
	"No buffer space available", "Socket is already connected", "Socket is not connected", "Can't send after socket shutdown",
	"Too many references: can't splice", "Operation timed out", "Connection refused", "Too many levels of symbolic links",
	"File name too long", "Host is down", "No route to host", "Directory not empty", "Too many processes", "Too many users",
	"Disc quota exceeded", "Stale NFS file handle", "Too many levels of remote in path", "RPC struct is bad", "RPC version wrong",
	"RPC prog. not avail", "Program version wrong", "Bad procedure for program", "No locks available", "Function not implemented",
	"Inappropriate file type or format", "Authentication error", "Need authenticator", "Device power is off", "Device error",
	"Value too large to be stored in data type", "Bad executable (or shared library)", "Bad CPU type in executable",
	"Shared library version mismatch", "Malformed Mach-o file", "Operation canceled", "Identifier removed",
	"No message of desired type", "Illegal byte sequence", "Attribute not found", "Bad message", "EMULTIHOP (Reserved)",
	"No message available on STREAM", "ENOLINK (Reserved)", "No STR resources", "Not a STREAM", "Protocol error",
	"STREAM ioctl timeout", "Operation not supported on socket", "Policy not found", "State not recoverable", "Previous owner died",
	"Interface output queue is full", "Capabilities insufficient",
}
