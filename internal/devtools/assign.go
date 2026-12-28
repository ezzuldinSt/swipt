package devtools

import (
	"encoding/json"
	"regexp"
	"strings"
	"sync"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/lldb"
)

// assignments has an editor change values that LLDB's adapter cannot: it writes numbers into
// memory, where Swift's Int is a structure already and a text is much more. The assignment is
// evaluated instead, as Swift: for that it is remembered what an editor was shown where.
type assignments struct {
	access sync.Mutex
	// listed are the scopes and variables that have others, by the reference those are asked
	// for with, and values how to say each variable in an expression, by the one it is under.
	listed map[json.Number]listed
	values map[json.Number]map[string]string
}

type listed struct {
	frame json.Number
	// path says the variable in an expression, and is empty for a scope; kind is its type.
	path, kind string
	scope      bool
}

// scopes notes the frame an answer's scopes are of.
func (a *assignments) scopes(arguments, body json.RawMessage) {
	var asked struct {
		FrameID json.Number `json:"frameId"`
	}
	var told struct {
		Scopes []struct {
			Reference json.Number `json:"variablesReference"`
		} `json:"scopes"`
	}
	if json.Unmarshal(arguments, &asked) != nil || json.Unmarshal(body, &told) != nil {
		return
	}
	a.access.Lock()
	defer a.access.Unlock()
	if a.listed == nil {
		a.listed, a.values = make(map[json.Number]listed), make(map[json.Number]map[string]string)
	}
	for _, scope := range told.Scopes {
		a.listed[scope.Reference] = listed{frame: asked.FrameID, scope: true}
	}
}

// variables notes how to say the variables an answer lists.
func (a *assignments) variables(arguments, body json.RawMessage) {
	var asked struct {
		Reference json.Number `json:"variablesReference"`
	}
	var told struct {
		Variables []struct {
			Name         string      `json:"name"`
			EvaluateName string      `json:"evaluateName"`
			Type         string      `json:"type"`
			Reference    json.Number `json:"variablesReference"`
		} `json:"variables"`
	}
	if json.Unmarshal(arguments, &asked) != nil || json.Unmarshal(body, &told) != nil {
		return
	}
	a.access.Lock()
	defer a.access.Unlock()
	under, known := a.listed[asked.Reference]
	if !known {
		return
	}
	values := a.values[asked.Reference]
	if values == nil {
		values = make(map[string]string)
		a.values[asked.Reference] = values
	}
	for _, variable := range told.Variables {
		path := under.of(variable.Name, variable.EvaluateName, variable.Type)
		values[variable.Name] = path
		if variable.Reference != "" && variable.Reference != "0" {
			a.listed[variable.Reference] = listed{frame: under.frame, path: path, kind: variable.Type}
		}
	}
}

var (
	propertyName = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}_]*$`)
	elementName  = regexp.MustCompile(`^\[\d+\]$`)
)

// lazyStorage is before the name of a lazy property in what a class keeps of it.
const lazyStorage = "$__lazy_storage_$_"

// of answers how to say a variable listed under this one, or nothing where it cannot be said.
func (l listed) of(name, adapters, kind string) string {
	name = strings.TrimPrefix(name, lazyStorage)
	switch {
	case l.scope:
		if propertyName.MatchString(name) {
			return name
		}
		return ""
	case l.path == "":
		return ""
	case elementName.MatchString(name):
		// An element of an array; one of a dictionary or a set is found by what it is.
		if strings.HasPrefix(l.kind, "[") && !strings.Contains(l.kind, " : ") {
			return l.path + name
		}
		return ""
	case name == kind:
		// What a class has from the one it descends from.
		return l.path
	case strings.HasPrefix(adapters, l.path+"."):
		return adapters
	case propertyName.MatchString(name):
		return l.path + "." + name
	}
	return ""
}

// forget is for when the process goes on: the references are given anew then.
func (a *assignments) forget() {
	a.access.Lock()
	defer a.access.Unlock()
	a.listed, a.values = nil, nil
}

// expression answers what a setVariable request changes, to what, and in which frame.
func (a *assignments) expression(arguments json.RawMessage) (path, value string, frame json.Number, known bool) {
	var asked struct {
		Reference json.Number `json:"variablesReference"`
		Name      string      `json:"name"`
		Value     string      `json:"value"`
	}
	if json.Unmarshal(arguments, &asked) != nil {
		return "", "", "", false
	}
	a.access.Lock()
	defer a.access.Unlock()
	under := a.listed[asked.Reference]
	path, noted := a.values[asked.Reference][asked.Name]
	if !noted {
		path = under.of(asked.Name, "", "")
	}
	return path, asked.Value, under.frame, path != "" && asked.Value != ""
}

// assign evaluates an assignment the adapter refused, and answers with the value there is
// then, or with what the adapter or the assignment complained of.
func (e *editor) assign(l *LLDB, message, refusal *lldb.Message) {
	name, value, frame, known := e.assignments.expression(message.Arguments)
	if !known {
		e.answer(message, refusal)
		return
	}
	evaluate := func(expression, context string) (json.RawMessage, error) {
		body, err := l.current().Request(e.ctx, "evaluate", map[string]any{"expression": expression, "frameId": frame, "context": context})
		return body, err
	}
	body, err := evaluate("`expression -l swift -- "+name+" = "+value, "repl")
	if err == nil {
		if output := strings.TrimSpace(evaluated(body)); strings.HasPrefix(output, "error:") {
			_, reason, _ := strings.Cut(firstLine(output), "error:")
			// The place in the expression LLDB made of it says nothing to a reader.
			if _, after, found := strings.Cut(reason, "<EXPR>:"); found {
				if _, after, found = strings.Cut(after, ": "); found {
					reason = after
				}
			}
			err = E.New(strings.TrimSpace(reason))
		}
	}
	if err != nil {
		e.send(lldb.Respond(message, nil, err))
		return
	}
	body, err = evaluate(name, "variables")
	if err != nil {
		e.send(lldb.Respond(message, nil, err))
		return
	}
	var now map[string]any
	if json.Unmarshal(body, &now) != nil {
		now = make(map[string]any)
	}
	now["value"] = now["result"]
	delete(now, "result")
	answer := lldb.Respond(message, now, nil)
	e.answer(message, answer)
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}
