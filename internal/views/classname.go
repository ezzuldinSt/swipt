package views

import (
	"strconv"
	"strings"
)

// ClassName writes the runtime's name of a class as Swift does: _TtC5MyApp8CartView is
// MyApp.CartView. What a class of a generic type is made of is left out: SwiftUI's go on for
// lines.
func ClassName(name string) string {
	rest, isSwift := strings.CutPrefix(name, "_Tt")
	if !isSwift {
		return name
	}
	generic := strings.HasPrefix(rest, "G")
	rest = strings.TrimPrefix(rest, "G")
	// One letter for each type of the nesting, innermost first, then the module and the
	// types' names, outermost first.
	depth := len(rest) - len(strings.TrimLeft(rest, "CVO"))
	if depth == 0 {
		return name
	}
	rest = rest[depth:]
	var parts []string
	take := func() bool {
		if rest != "" && rest[0] == 'P' {
			// A private type is told apart by its file.
			end := strings.IndexFunc(rest[1:], func(r rune) bool { return r < '0' || r > '9' })
			length, err := strconv.Atoi(rest[1 : max(end, 0)+1])
			if err != nil || 1+end+length > len(rest) {
				return false
			}
			rest = rest[1+end+length:]
		}
		end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
		if end <= 0 {
			return false
		}
		length, err := strconv.Atoi(rest[:end])
		if err != nil || end+length > len(rest) {
			return false
		}
		parts = append(parts, rest[end:end+length])
		rest = rest[end+length:]
		return true
	}
	if known, isKnown := strings.CutPrefix(rest, "s"); isKnown {
		// The standard library's module has no name of its own.
		rest = known
		parts = append(parts, "Swift")
		depth--
	} else if !take() {
		return name
	} else {
		depth--
	}
	for ; depth >= 0; depth-- {
		if !take() {
			return name
		}
	}
	text := strings.Join(parts, ".")
	if generic {
		text += "<…>"
	}
	return text
}
