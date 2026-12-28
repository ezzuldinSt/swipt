package lldb

import (
	"slices"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// LLDB's own commands reach past the process: they run Python and shell commands on this
// computer, start programs on it and write files. CheckCommand lets through the ones that
// look at and drive the process of the device, for a client that is trusted with the device
// and not with this computer; whoever sits at an editor here has all of LLDB.

// commandRule is what may follow a command.
type commandRule struct {
	// subcommands are the ones allowed, none meaning that the command takes none or that
	// every one is.
	subcommands []string
	// refused are the long options not allowed, and refusedShort their letters.
	refused      []string
	refusedShort string
	// commands are the options whose value is an LLDB command itself, which is checked too.
	commands      []string
	commandsShort string
}

var expressionRule = commandRule{}

var commandRules = map[string]commandRule{
	"b": {}, "tbreak": {}, "_regexp-break": {},
	"breakpoint": {
		subcommands: []string{"set", "modify", "list", "delete", "enable", "disable", "clear", "name"},
		refused:     []string{"script-class", "structured-data-key", "structured-data-value", "language-exception"}, refusedShort: "Pkv",
		commands: []string{"command"}, commandsShort: "C",
	},
	"watchpoint": {subcommands: []string{"set", "modify", "list", "delete", "enable", "disable", "ignore"}},
	"continue":   {}, "next": {}, "step": {}, "nexti": {}, "stepi": {}, "finish": {}, "up": {}, "down": {}, "bt": {}, "jump": {}, "kill": {}, "detach": {},
	"thread": {
		subcommands: []string{"backtrace", "continue", "exception", "info", "jump", "list", "return", "select", "siginfo", "step-in", "step-inst", "step-inst-over", "step-out", "step-over", "until"},
		refused:     []string{"script-class", "python-class", "structured-data-key", "structured-data-value"}, refusedShort: "Ckv",
	},
	"frame":      {subcommands: []string{"info", "select", "variable", "diagnose"}},
	"process":    {subcommands: []string{"status", "continue", "interrupt", "signal", "detach", "kill"}},
	"expression": expressionRule, "print": expressionRule, "po": expressionRule, "call": expressionRule, "p": expressionRule, "dwim-print": expressionRule,
	"v": {}, "vo": {}, "var": {},
	"memory": {
		subcommands: []string{"read", "find", "region", "write", "history", "tag"},
		refused:     []string{"outfile", "binary", "append-outfile", "infile"}, refusedShort: "ob",
	},
	"x":           {refused: []string{"outfile", "binary", "append-outfile"}, refusedShort: "ob"},
	"register":    {subcommands: []string{"read", "write", "info"}},
	"disassemble": {}, "image": {subcommands: []string{"lookup", "list"}},
	"source":   {subcommands: []string{"info", "list"}},
	"language": {subcommands: []string{"objc", "swift", "cplusplus"}},
	"type":     {subcommands: []string{"lookup"}},
	"settings": {subcommands: []string{"show", "list"}},
	"target":   {subcommands: []string{"variable", "list"}},
	"help":     {}, "apropos": {}, "version": {},
}

// commandAliases are the short names LLDB gives its commands.
var commandAliases = map[string]string{
	"br": "breakpoint", "bre": "breakpoint", "break": "breakpoint", "tb": "tbreak", "wa": "watchpoint", "watch": "watchpoint", "c": "continue", "cont": "continue",
	"n": "next", "s": "step", "sif": "step", "ni": "nexti", "si": "stepi", "t": "thread", "th": "thread", "f": "frame", "fr": "frame", "fin": "finish",
	"pr": "process", "proc": "process", "e": "expression", "ex": "expression", "exp": "expression", "expr": "expression", "parray": "expression", "poarray": "expression",
	"me": "memory", "mem": "memory", "re": "register", "reg": "register", "di": "disassemble", "dis": "disassemble", "disas": "disassemble", "disassem": "disassemble",
	"im": "image", "so": "source", "l": "source", "list": "source", "k": "kill", "j": "jump", "h": "help", "ta": "target", "la": "language", "ty": "type",
	"se": "settings", "set": "settings",
}

// CheckCommand answers why an LLDB command is not let through, or nil.
func CheckCommand(command string) error {
	if strings.ContainsAny(command, "\n\r\x00") {
		return E.New("one LLDB command at a time")
	}
	words, err := splitCommand(command)
	if err != nil {
		return err
	}
	if len(words) == 0 {
		return E.New("an empty LLDB command")
	}
	// `x/8gx` and `p/x` carry their format on the name.
	name, _, _ := strings.Cut(words[0], "/")
	alias := name
	if full, isAlias := commandAliases[name]; isAlias {
		name = full
	}
	rule, known := commandRules[name]
	if !known {
		return E.New("the LLDB command ", strconv.Quote(words[0]), " is not available here: it may reach this computer rather than the device. Those that are: ", strings.Join(commandNames(), ", "))
	}
	words = words[1:]
	if alias == "l" || alias == "list" {
		return nil
	}
	if len(rule.subcommands) > 0 {
		if len(words) == 0 {
			return nil
		}
		// LLDB takes any beginning of a subcommand's name that fits one alone. The full name
		// is asked for here, so that what is meant is what was checked.
		if !slices.Contains(rule.subcommands, words[0]) {
			return E.New("\"", name, " ", words[0], "\" is not available here; ", name, " takes ", strings.Join(rule.subcommands, ", "), ", written in full")
		}
		words = words[1:]
	}
	// An expression's own text is the process's, whatever it looks like.
	if len(rule.refused)+len(rule.commands) == 0 {
		return nil
	}
	for index := 0; index < len(words); index++ {
		word := words[index]
		if word == "--" {
			break
		}
		next := func(value string, inline bool) (string, error) {
			if inline {
				return value, nil
			}
			if index+1 >= len(words) {
				return "", E.New("the option ", word, " needs a value")
			}
			return words[index+1], nil
		}
		switch {
		case strings.HasPrefix(word, "--"):
			option, value, inline := strings.Cut(word[2:], "=")
			if matchesOption(rule.refused, option) {
				return E.New("the option --", option, " is not available here")
			}
			if matchesOption(rule.commands, option) {
				if value, err = next(value, inline); err == nil {
					err = CheckCommand(value)
				}
				if err != nil {
					return err
				}
			}
		case len(word) > 1 && word[0] == '-' && !isDigit(word[1]):
			for at := 1; at < len(word); at++ {
				if strings.IndexByte(rule.refusedShort, word[at]) >= 0 {
					return E.New("the option -", string(word[at]), " is not available here")
				}
				if strings.IndexByte(rule.commandsShort, word[at]) >= 0 {
					value, err := next(word[at+1:], at+1 < len(word))
					if err == nil {
						err = CheckCommand(value)
					}
					if err != nil {
						return err
					}
					break
				}
			}
		}
	}
	return nil
}

func commandNames() []string {
	var names []string
	for name := range commandRules {
		if !strings.HasPrefix(name, "_") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// matchesOption tells whether a long option, which may be given by its beginning, is or may
// be one of names.
func matchesOption(names []string, option string) bool {
	return option != "" && slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, option) })
}

// splitCommand splits a command into words as LLDB does: at spaces outside quotes, with a
// backslash taking the next character as it is.
func splitCommand(command string) ([]string, error) {
	// A backtick has LLDB evaluate what is in it, which is an expression of the process.
	var words []string
	var word strings.Builder
	quote, started := byte(0), false
	for index := 0; index < len(command); index++ {
		b := command[index]
		switch {
		case b == '\\' && quote != '\'' && index+1 < len(command):
			index++
			word.WriteByte(command[index])
			started = true
		case quote != 0:
			if b == quote {
				quote = 0
			} else {
				word.WriteByte(b)
			}
		case b == '"' || b == '\'' || b == '`':
			quote, started = b, true
		case b == ' ' || b == '\t':
			if started {
				words = append(words, word.String())
				word.Reset()
				started = false
			}
		default:
			word.WriteByte(b)
			started = true
		}
	}
	if started {
		words = append(words, word.String())
	}
	return words, nil
}
