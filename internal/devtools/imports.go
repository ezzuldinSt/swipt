package devtools

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/lldb"
)

// The Swift modules of an SDK are compiled the first time, SwiftUI's in more than a minute.
// An expression that imports one before it is ready waits for it: LLDB would compile the
// module by itself, which it cannot do for all of them, and tell of errors in Apple's files.

var (
	importOf = regexp.MustCompile(`(?:^|[;\s])import\s+(?:(?:struct|class|enum|protocol|typealias|func|var|let)\s+)?([A-Za-z_]\w*)`)
	// onlyImports matches a command, or an expression alone, that imports and does no more:
	// such a one can be given again.
	onlyImports = regexp.MustCompile("^`?\\s*(?:(?:e|ex|exp|expr|expression|p|po|print|call)\\b[^;]*?\\s)?(?:import\\s+(?:(?:struct|class|enum|protocol|typealias|func|var|let)\\s+)?[\\w.]+\\s*;?\\s*)+$")
)

// importsOf are the modules an expression imports.
func importsOf(expression string) []string {
	var names []string
	for _, match := range importOf.FindAllStringSubmatch(expression, -1) {
		if !slices.Contains(names, match[1]) {
			names = append(names, match[1])
		}
	}
	return names
}

// unready are the modules an expression imports that are not compiled yet.
func (l *LLDB) unready(expression string) []string {
	if !strings.Contains(expression, "import") {
		return nil
	}
	l.access.Lock()
	modules := l.modules
	l.access.Unlock()
	if modules == nil {
		return nil
	}
	return slices.DeleteFunc(importsOf(expression), func(name string) bool { return !modules.Pending(name) })
}

// ready waits until modules are compiled. They are for all sessions, so the work goes on when
// the one that waits gives up.
func (l *LLDB) ready(ctx context.Context, names []string) error {
	l.access.Lock()
	modules := l.modules
	l.access.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, name := range names {
			// Why one does not compile is told by the expression that imports it.
			_ = modules.Prepare(l.manager.ctx, name)
		}
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return E.New("the Swift module ", strings.Join(names, " and "), " of the iOS SDK is still being compiled, which it is once: give the command again in a minute")
	}
}

// remember keeps an expression that imported modules, to be given to an LLDB that takes over.
func (l *LLDB) remember(expression string) {
	if !onlyImports.MatchString(expression) {
		return
	}
	l.access.Lock()
	defer l.access.Unlock()
	if !slices.Contains(l.imports, expression) {
		l.imports = append(l.imports, expression)
	}
}

// evaluate passes an editor's expression on, once what it imports is ready.
func (l *LLDB) evaluate(arguments json.RawMessage, answer func(*lldb.Message)) error {
	var request struct {
		Expression string `json:"expression"`
	}
	_ = json.Unmarshal(arguments, &request)
	noted := func(message *lldb.Message) {
		if message.Failure() == nil && !strings.HasPrefix(strings.TrimSpace(evaluated(message.Body)), "error:") {
			l.remember(request.Expression)
		}
		answer(message)
	}
	names := l.unready(request.Expression)
	if len(names) == 0 {
		return l.current().Forward("evaluate", arguments, noted)
	}
	go func() {
		l.tell(lldb.Event("output", map[string]any{"category": "console", "output": "Compiling the Swift module " + strings.Join(names, " and ") + " of the iOS SDK, which is done once…\n"}))
		err := l.ready(l.run.ctx, names)
		if err == nil {
			err = l.current().Forward("evaluate", arguments, noted)
		}
		if err != nil {
			answer(lldb.Respond(&lldb.Message{Command: "evaluate"}, nil, err))
		}
	}()
	return nil
}

// opaqueCrash is how LLDB's compiler ends when an expression's value has an opaque type, as
// the body of a SwiftUI view does: it stores the value under another type than it has.
const opaqueCrash = "Unhandled reference storage type"

// asAny is an expression that crashed LLDB for the type of its value, with that value as Any.
func asAny(command, reason string) (string, bool) {
	before, expression, found := strings.Cut(command, "-- ")
	if !found || !strings.Contains(reason, opaqueCrash) {
		return "", false
	}
	// The value is the one of the last statement.
	depth, last, quoted := 0, 0, false
	for at := 0; at < len(expression); at++ {
		switch letter := expression[at]; {
		case letter == '\\':
			at++
		case letter == '"':
			quoted = !quoted
		case quoted:
		case letter == '(' || letter == '[' || letter == '{':
			depth++
		case letter == ')' || letter == ']' || letter == '}':
			depth--
		case (letter == ';' || letter == '\n') && depth == 0 && strings.TrimSpace(expression[at+1:]) != "":
			last = at + 1
		}
	}
	value := strings.TrimRight(strings.TrimSpace(expression[last:]), "; \n")
	word, _, _ := strings.Cut(value, " ")
	if value == "" || strings.HasSuffix(value, " as Any") || slices.Contains([]string{"let", "var", "func", "struct", "class", "enum", "extension", "import", "return", "if", "for", "while", "switch", "do", "guard"}, word) {
		return "", false
	}
	return before + "-- " + expression[:last] + " (" + value + ") as Any", true
}
