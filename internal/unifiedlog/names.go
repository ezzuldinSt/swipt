package unifiedlog

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// named writes a value as a type that a part of the system has for its own entries: the resolver's
// and the location service's. The texts are those the device made of the same entries as they came
// (iPhone18,2, iOS 27.0.1); a type whose text was not seen is left as the number it is.
func named(name string, value item) (string, bool) {
	library, kind, found := strings.Cut(name, ":")
	if !found {
		return "", false
	}
	scalar := value.kind>>4 == itemScalar && len(value.data) <= 8
	switch {
	case library == "location" && kind == "escape_only" && !scalar:
		return quoted(strings.ToValidUTF8(text(value.data), "\uFFFD")), true
	case library == "mdns" && scalar:
		return resolverValue(kind, value.unsigned())
	case library == "mdnsresponder" && !scalar:
		switch data := value.data; {
		case kind == "mac_addr" && len(data) == 6:
			return net.HardwareAddr(data).String(), true
		case kind == "domain_name":
			return domainName(data)
		case kind == "ip_addr" && len(data) == 20:
			// What kind of address it is comes first, 4 or 6.
			switch binary.LittleEndian.Uint32(data) {
			case 4:
				return netip.AddrFrom4([4]byte(data[4:8])).String(), true
			case 6:
				return netip.AddrFrom16([16]byte(data[4:20])).String(), true
			}
		}
	}
	return "", false
}

// quoted writes a text as it stands in JSON.
func quoted(text string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, letter := range text {
		switch letter {
		case '"', '\\', '/':
			out.WriteByte('\\')
			out.WriteRune(letter)
		case '\n':
			out.WriteString(`\n`)
		case '\t':
			out.WriteString(`\t`)
		case '\r':
			out.WriteString(`\r`)
		default:
			if letter < ' ' {
				fmt.Fprintf(&out, `\u%04x`, letter)
				continue
			}
			out.WriteRune(letter)
		}
	}
	out.WriteByte('"')
	return out.String()
}

func resolverValue(kind string, value uint64) (string, bool) {
	hash := func(what string) (string, bool) {
		if value == 0 {
			return "<" + what + ">", true
		}
		return "<" + what + ":" + base64.RawStdEncoding.EncodeToString(binary.BigEndian.AppendUint32(nil, uint32(value))) + ">", true
	}
	choice := func(yes, no string) (string, bool) {
		if value != 0 {
			return yes, true
		}
		return no, true
	}
	switch kind {
	case "yesno":
		return choice("yes", "no")
	case "addrmv":
		return choice("add", "rmv")
	case "acceptable":
		return choice("acceptable", "unacceptable")
	case "dn_hash":
		return hash("dn")
	case "s_hash":
		return hash("s")
	case "protocol":
		if value == 1 {
			return "UDP", true
		}
	case "nreason":
		if value == 3 {
			return "query-suppressed", true
		}
	case "rrtype":
		if name := recordTypes[value]; name != "" {
			return name, true
		}
		return "TYPE" + strconv.FormatUint(value, 10), true
	case "gaiopts":
		if value == 8 {
			return "0x8 {use-failover}", true
		}
	case "dns.counts":
		return fmt.Sprintf("%d/%d/%d/%d", value>>48, value>>32&0xffff, value>>16&0xffff, value&0xffff), true
	case "dns.idflags":
		id, flags := value>>16&0xffff, value&0xffff
		parts := []string{"Q/", "R/"}[flags>>15&1]
		if code := flags >> 11 & 0xf; code == 0 {
			parts += "Query"
		} else {
			parts += "OPCODE" + strconv.FormatUint(code, 10)
		}
		told := []string{parts}
		for index, name := range []string{"AA", "TC", "RD", "RA", "", "AD", "CD"} {
			if name != "" && flags&(0x0400>>index) != 0 {
				told = append(told, name)
			}
		}
		if code := int(flags & 0xf); code < len(answerCodes) {
			told = append(told, answerCodes[code])
		} else {
			told = append(told, "RCODE"+strconv.Itoa(code))
		}
		return fmt.Sprintf("id: 0x%04X (%d), flags: 0x%04X (%s)", id, id, flags, strings.Join(told, ", ")), true
	}
	return "", false
}

var (
	recordTypes = map[uint64]string{
		1: "A", 2: "NS", 5: "CNAME", 6: "SOA", 12: "PTR", 13: "HINFO", 15: "MX", 16: "TXT", 28: "AAAA", 33: "SRV", 41: "OPT", 43: "DS",
		46: "RRSIG", 47: "NSEC", 48: "DNSKEY", 50: "NSEC3", 64: "SVCB", 65: "HTTPS", 255: "ANY",
	}
	answerCodes = []string{"NoError", "FormErr", "ServFail", "NXDomain", "NotImp", "Refused"}
)

// domainName reads a name as the resolver keeps it: each label after its length.
func domainName(data []byte) (string, bool) {
	var out strings.Builder
	for len(data) > 0 {
		length := int(data[0])
		if length == 0 {
			if out.Len() == 0 {
				return ".", true
			}
			return out.String(), true
		}
		if length > 63 || length >= len(data) {
			return "", false
		}
		out.Write(data[1 : 1+length])
		out.WriteByte('.')
		data = data[1+length:]
	}
	return "", false
}
