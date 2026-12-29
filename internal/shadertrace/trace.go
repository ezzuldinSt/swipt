package shadertrace

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// Value is what a variable, or a part of one, is.
type Value struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// Step is a point a shader came to.
type Step struct {
	// Run tells which of the shader's runs it is of, from 1.
	Run int `json:"run"`
	// Line is the one of the source, and Function the function it is in, which Depth others
	// called.
	Line     int    `json:"line"`
	Function string `json:"function"`
	Depth    int    `json:"depth"`
	// Values are what was set there. That of a return is called return.
	Values []Value `json:"values,omitempty"`
	// Enters tells that a function begins, whose parameters the values are.
	Enters bool `json:"enters,omitempty"`
}

// Trace is what a shader did.
type Trace struct {
	Stage    Stage
	Function string
	Steps    []Step
	// Runs is how often the shader ran for what was asked: a call may draw a pixel over. Earlier
	// are more runs before them, which are not told.
	Runs, Earlier int
	// Cut tells that there was more than there is room for.
	Cut bool
	// Partly tells what is left out.
	Partly string

	source []string
	// parts are the first and last lines of the functions that were followed.
	parts [][2]int
}

// Read reads what the notes of a program told.
func (p *Program) Read(text string) (*Trace, error) {
	trace := &Trace{Stage: p.want.Stage, Function: p.want.Function, Partly: p.Partly}
	for line := range strings.Lines(p.source) {
		trace.source = append(trace.source, strings.TrimRight(line, "\r\n"))
	}
	for _, one := range p.functions {
		trace.parts = append(trace.parts, one.lines)
	}
	depth, last := 0, -1
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if line == "cut" {
			// What follows is another run.
			trace.Cut = true
			depth, last = 0, -1
			continue
		}
		fields := strings.Fields(line)
		if fields[0] == "earlier" && len(fields) == 2 {
			earlier, err := strconv.Atoi(fields[1])
			if err != nil {
				return nil, E.New("the shader told ", line)
			}
			trace.Earlier = earlier
			continue
		}
		number, err := strconv.Atoi(fields[0][1:])
		if err != nil || number < 0 || number >= len(p.notes) {
			return nil, E.New("the shader told ", line)
		}
		note := p.notes[number]
		if line[0] == 'l' {
			depth--
			last = -1
			continue
		}
		step := Step{Line: note.line, Function: note.function, Depth: max(depth-1, 0)}
		switch line[0] {
		case 'e':
			// No function calls the shader itself.
			if depth <= 0 || note.function == p.main {
				depth = 0
				trace.Runs++
			}
			depth++
			step.Depth, step.Enters = depth-1, true
		case 'r':
		case 'v':
			value, err := p.value(note, fields)
			if err != nil {
				return nil, err
			}
			// The parts of one value are a step together, and so are a function's parameters with
			// its beginning.
			if count := len(trace.Steps); count > 0 {
				before := &trace.Steps[count-1]
				known := slices.ContainsFunc(before.Values, func(other Value) bool { return other.Name == value.Name })
				if !known && (last == number || note.kind == noteParameter && before.Enters && before.Function == note.function) {
					before.Values = append(before.Values, value)
					last = number
					continue
				}
			}
			step.Values = []Value{value}
		default:
			continue
		}
		last = number
		step.Run = max(trace.Runs, 1)
		trace.Steps = append(trace.Steps, step)
	}
	return trace, nil
}

// The numbers the prelude has for types.
const (
	markFloat = iota + 1
	markInt
	markUint
	markBool
	markLong
	markUlong
)

func (p *Program) value(of note, fields []string) (Value, error) {
	broken := E.New("the shader told ", strings.Join(fields, " "))
	if len(fields) != 7 {
		return Value{}, broken
	}
	path, err := strconv.ParseUint(fields[1], 16, 64)
	if err != nil {
		return Value{}, broken
	}
	mark, err := strconv.Atoi(fields[2])
	if err != nil {
		return Value{}, broken
	}
	var bits [4]uint32
	for index := range bits {
		number, err := strconv.ParseUint(fields[3+index], 16, 32)
		if err != nil {
			return Value{}, broken
		}
		bits[index] = uint32(number)
	}
	value := Value{Name: of.name}
	var parts []string
	for ; path != 0; path >>= 16 {
		switch code := int(path & 0xffff); {
		case code&elementMark != 0:
			parts = append(parts, "["+strconv.Itoa(code&^elementMark)+"]")
		case code <= len(p.members):
			parts = append(parts, "."+p.members[code-1])
		}
	}
	slices.Reverse(parts)
	value.Name += strings.Join(parts, "")
	words := make([]string, min(mark%8, 4))
	for index := range words {
		switch mark / 8 {
		case markFloat:
			words[index] = strconv.FormatFloat(float64(math.Float32frombits(bits[index])), 'g', -1, 32)
			if len(words[index]) > 9 {
				words[index] = strconv.FormatFloat(float64(math.Float32frombits(bits[index])), 'g', 6, 32)
			}
		case markInt:
			words[index] = strconv.Itoa(int(int32(bits[index])))
		case markUint:
			words[index] = strconv.FormatUint(uint64(bits[index]), 10)
		case markBool:
			words[index] = strconv.FormatBool(bits[index] != 0)
		case markLong:
			words[index] = strconv.FormatInt(int64(uint64(bits[1])<<32|uint64(bits[0])), 10)
		case markUlong:
			words[index] = strconv.FormatUint(uint64(bits[1])<<32|uint64(bits[0]), 10)
		default:
			return Value{}, broken
		}
	}
	value.Text = strings.Join(words, " ")
	return value, nil
}

// SourceLine is a line of the source with what it did.
type SourceLine struct {
	Number int    `json:"number"`
	Text   string `json:"text"`
	// Times is how often it was come to.
	Times int `json:"times,omitempty"`
	// Values are what it set, each name once: of several times the first and the last.
	Values []Value `json:"values,omitempty"`
}

// Source is all of the source, a line each.
func (t *Trace) Source() []string { return t.source }

// StepsOf are the steps of one of the runs.
func (t *Trace) StepsOf(run int) []Step {
	var steps []Step
	for _, step := range t.Steps {
		if step.Run == run {
			steps = append(steps, step)
		}
	}
	return steps
}

// Lines are the source's lines with what they did in one of the runs: those of the functions that
// were followed.
func (t *Trace) Lines(run int) []SourceLine {
	type told struct {
		name  string
		texts []string
	}
	values, times := make(map[int][]*told), make(map[int]int)
	for _, step := range t.StepsOf(run) {
		times[step.Line]++
		for _, value := range step.Values {
			index := slices.IndexFunc(values[step.Line], func(one *told) bool { return one.name == value.Name })
			if index < 0 {
				index = len(values[step.Line])
				values[step.Line] = append(values[step.Line], &told{name: value.Name})
			}
			one := values[step.Line][index]
			one.texts = append(one.texts, value.Text)
		}
	}
	var lines []SourceLine
	for index, text := range t.source {
		number := index + 1
		if !slices.ContainsFunc(t.parts, func(part [2]int) bool { return part[0] <= number && number <= part[1] }) {
			continue
		}
		line := SourceLine{Number: number, Text: text, Times: times[number]}
		for _, one := range values[number] {
			texts := one.texts
			said := strings.Join(texts, " → ")
			if len(texts) > 4 {
				said = fmt.Sprintf("%s → %s → … → %s (%d times)", texts[0], texts[1], texts[len(texts)-1], len(texts))
			}
			line.Values = append(line.Values, Value{one.name, said})
		}
		lines = append(lines, line)
	}
	return lines
}

// Head tells how much there is.
func (t *Trace) Head() string {
	text := t.Function + " ran " + strconv.Itoa(t.Runs) + " times"
	switch t.Runs {
	case 0:
		return t.Function + " did not run"
	case 1:
		text = t.Function + " ran once"
	}
	if t.Earlier > 0 {
		text = t.Function + " ran " + strconv.Itoa(t.Earlier+t.Runs) + " times, of which these are the last " + strconv.Itoa(t.Runs)
	}
	text += ", " + strconv.Itoa(len(t.Steps)) + " steps"
	if about := t.About(); about != "" {
		text += "; " + about
	}
	return text
}

// About tells what of the shader is not told, or otherwise than in the app.
func (t *Trace) About() string {
	var parts []string
	if t.Cut {
		parts = append(parts, "there was no room for what came after them")
	}
	if t.Partly != "" {
		parts = append(parts, t.Partly)
	}
	return strings.Join(parts, "; ")
}

// valuesMost is how long what is told beside a line may be.
const valuesMost = 600

// Text tells the source with the values of one of the runs beside the lines, and with steps so
// many of its steps too. Without a run it is the last, whose color stays.
func (t *Trace) Text(run, steps int) string {
	var text strings.Builder
	text.WriteString(t.Head())
	if t.Runs == 0 {
		return text.String()
	}
	if run < 1 || run > t.Runs {
		run = t.Runs
	}
	if t.Runs > 1 {
		fmt.Fprintf(&text, "\nrun %d of %d:", run, t.Runs)
	}
	last := 0
	for _, line := range t.Lines(run) {
		if last > 0 && line.Number > last+1 {
			text.WriteString("\n     …")
		}
		last = line.Number
		mark := " "
		if line.Times > 0 {
			mark = "•"
		}
		fmt.Fprintf(&text, "\n%4d %s %s", line.Number, mark, strings.ReplaceAll(line.Text, "\t", "    "))
		said := make([]string, len(line.Values))
		for index, value := range line.Values {
			said[index] = value.Name + " = " + value.Text
		}
		if beside := strings.Join(said, "; "); len(beside) > valuesMost {
			text.WriteString("    // " + strings.ToValidUTF8(beside[:valuesMost], "") + " …")
		} else if beside != "" {
			text.WriteString("    // " + beside)
		}
	}
	if steps > 0 {
		text.WriteString("\n\nstep by step:")
		all := t.StepsOf(run)
		for index, step := range all[:min(steps, len(all))] {
			fmt.Fprintf(&text, "\n%4d %sline %d", index+1, strings.Repeat("  ", step.Depth), step.Line)
			if step.Enters {
				text.WriteString(" " + step.Function + "()")
			}
			for _, value := range step.Values {
				text.WriteString("  " + value.Name + " = " + value.Text)
			}
		}
		if len(all) > steps {
			fmt.Fprintf(&text, "\n… %d more", len(all)-steps)
		}
	}
	return text.String()
}
