// Package shadertrace has a Metal shader tell what it does. Into the source of a shader it puts
// notes, which write down every value that is set and every line that is reached, and of what they
// tell on the GPU it makes the steps the shader went, as a debugger shows them. Lines stay
// where they are, so that what the compiler says of the source with the notes holds for it
// without them too.
package shadertrace

import (
	"slices"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

type kind int

const (
	kindEnd kind = iota
	kindWord
	kindNumber
	kindText
	kindSign
)

// token is a word or sign of a source. Comments and what is for the preprocessor are left out.
type token struct {
	kind     kind
	text     string
	from, to int
	line     int
}

var signs = []string{"<<=", ">>=", "...", "->", "++", "--", "<<", ">>", "<=", ">=", "==", "!=", "&&", "||", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "::"}

func isLetter(letter byte) bool {
	return letter == '_' || letter >= 'a' && letter <= 'z' || letter >= 'A' && letter <= 'Z' || letter >= 0x80
}

func isDigit(letter byte) bool { return letter >= '0' && letter <= '9' }

func tokenize(source string) ([]token, error) {
	var tokens []token
	line, fresh := 1, true
	for at := 0; at < len(source); {
		letter, rest := source[at], source[at:]
		length, what := 1, kindSign
		switch {
		case letter == '\n':
			line++
			fresh = true
			at++
			continue
		case letter == ' ' || letter == '\t' || letter == '\r' || letter == '\f' || letter == '\v' || letter == '\\' && len(rest) > 1 && (rest[1] == '\n' || rest[1] == '\r'):
			at++
			continue
		case strings.HasPrefix(rest, "//"):
			if length = strings.IndexByte(rest, '\n'); length < 0 {
				length = len(rest)
			}
			at += length
			continue
		case strings.HasPrefix(rest, "/*"):
			end := strings.Index(rest[2:], "*/")
			if end < 0 {
				return nil, E.New("line ", line, ": a comment does not end")
			}
			line += strings.Count(rest[:end+4], "\n")
			at += end + 4
			continue
		case letter == '#' && fresh:
			for length = 0; length < len(rest) && rest[length] != '\n'; length++ {
				if rest[length] == '\\' && length+1 < len(rest) {
					if strings.HasPrefix(rest[length+1:], "\r\n") {
						length++
					}
					if length++; rest[length] == '\n' {
						line++
					}
				}
			}
			at += length
			continue
		case isLetter(letter):
			what = kindWord
			for length < len(rest) && (isLetter(rest[length]) || isDigit(rest[length])) {
				length++
			}
		case isDigit(letter) || letter == '.' && len(rest) > 1 && isDigit(rest[1]):
			what = kindNumber
			for length < len(rest) && (isLetter(rest[length]) || isDigit(rest[length]) || rest[length] == '.' ||
				(rest[length] == '+' || rest[length] == '-') && strings.IndexByte("eEpP", rest[length-1]) >= 0 && !strings.HasPrefix(rest, "0x")) {
				length++
			}
		case letter == '"' || letter == '\'':
			what = kindText
			for ; length < len(rest) && rest[length] != letter; length++ {
				if rest[length] == '\\' {
					length++
				}
				if length >= len(rest) || rest[length] == '\n' {
					return nil, E.New("line ", line, ": a string does not end")
				}
			}
			if length++; length > len(rest) {
				return nil, E.New("line ", line, ": a string does not end")
			}
		default:
			if index := slices.IndexFunc(signs, func(sign string) bool { return strings.HasPrefix(rest, sign) }); index >= 0 {
				length = len(signs[index])
			}
		}
		fresh = false
		tokens = append(tokens, token{what, rest[:length], at, at + length, line})
		at += length
	}
	return append(tokens, token{kindEnd, "", len(source), len(source), line}), nil
}

// pairs answers for each bracket where the one is that goes with it.
func pairs(tokens []token) ([]int, error) {
	pair := make([]int, len(tokens))
	var open []int
	for index, token := range tokens {
		pair[index] = index
		if token.kind != kindSign {
			continue
		}
		switch token.text {
		case "(", "[", "{":
			open = append(open, index)
		case ")", "]", "}":
			if len(open) == 0 || strings.Index("([{", tokens[open[len(open)-1]].text) != strings.Index(")]}", token.text) {
				return nil, E.New("line ", token.line, ": the brackets do not go together, as with a function that begins in two ways behind an #if")
			}
			last := open[len(open)-1]
			open = open[:len(open)-1]
			pair[index], pair[last] = last, index
		}
	}
	if len(open) > 0 {
		return nil, E.New("line ", tokens[open[len(open)-1]].line, ": a bracket is not closed")
	}
	return pair, nil
}
