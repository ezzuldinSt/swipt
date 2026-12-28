package devtools

import (
	"encoding/json"
	"strings"

	"github.com/swipt-automation/swipt/internal/lldb"
)

// worded has an answer tell Swift's optionals as Xcode does. LLDB's adapter puts a value and
// its summary one after the other, which for an optional are the case it is in and what it
// holds: `none nil`, `some "text"`, `2 2`. And it lets a nil be opened, to show errors.
func worded(command string, answer *lldb.Message) *lldb.Message {
	if len(answer.Body) == 0 || command != "variables" && command != "evaluate" && command != "setVariable" && command != "setExpression" {
		return answer
	}
	var body map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(answer.Body)))
	// References and addresses are kept digit by digit.
	decoder.UseNumber()
	if decoder.Decode(&body) != nil {
		return answer
	}
	changed := false
	reword := func(variable map[string]any, key string) {
		kind, _ := variable["type"].(string)
		value, _ := variable[key].(string)
		if !strings.HasSuffix(kind, "?") {
			return
		}
		better := optionalWording(value)
		if better == "nil" {
			if reference, given := variable["variablesReference"].(json.Number); given && reference != "0" {
				variable["variablesReference"] = 0
				for _, count := range []string{"namedVariables", "indexedVariables"} {
					delete(variable, count)
				}
				changed = true
			}
		}
		if better != value {
			variable[key] = better
			changed = true
		}
	}
	switch command {
	case "variables":
		list, _ := body["variables"].([]any)
		for _, entry := range list {
			if variable, fits := entry.(map[string]any); fits {
				reword(variable, "value")
			}
		}
	case "evaluate":
		reword(body, "result")
	default:
		reword(body, "value")
	}
	if !changed {
		return answer
	}
	data, err := json.Marshal(body)
	if err != nil {
		return answer
	}
	reworded := *answer
	reworded.Body = data
	return &reworded
}

// optionalWording is an optional's value without the case it is in.
func optionalWording(value string) string {
	switch value {
	case "none", "none nil", "nil nil":
		return "nil"
	}
	if inner, found := strings.CutPrefix(value, "some "); found && inner != "" {
		return inner
	}
	// The value and a summary that says the same.
	if half := len(value) / 2; len(value) > 2 && len(value)%2 == 1 && value[half] == ' ' && value[:half] == value[half+1:] {
		return value[:half]
	}
	return value
}
