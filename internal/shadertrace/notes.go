package shadertrace

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// Stage is what a shader works for.
type Stage string

const (
	Vertex   Stage = "vertex"
	Fragment Stage = "fragment"
	Kernel   Stage = "kernel"
	// Object and Mesh are what a draw call of meshes has in place of a vertex function: the first
	// decides how many meshes there are, and the second makes them.
	Object Stage = "object"
	Mesh   Stage = "mesh"
)

// Want is which run of a shader is to tell.
type Want struct {
	Stage Stage
	// Function is the shader's name.
	Function string
	// At is a vertex, its instance and its patch, or a thread's position in the grid. Of a
	// fragment shader the drawing is kept to one pixel instead.
	At [3]int
	// Within is where in its patch a vertex is, as its number says nothing to the shader.
	Within [3]float32
	// Object is the object function whose group Of, a position in its grid, has the mesh.
	Object string
	Of     [3]int
}

// noteKind is what a note tells of.
type noteKind int

const (
	noteEnter noteKind = iota
	noteLeave
	noteReach
	noteValue
	noteParameter
	noteReturn
	// noteMembers stands for what has a struct tell its members.
	noteMembers
)

// note is something put into the source.
type note struct {
	kind noteKind
	// name is what has the value, as the source says it, and line where it is set.
	name     string
	line     int
	function string
	// at is the line the note is put into, which is a statement's last.
	at int
}

// key names a note, also in the source with other notes left out.
func (n note) key() string { return fmt.Sprint(n.kind, n.line, n.at, n.name) }

// Program is a shader's source with notes.
type Program struct {
	// Text is what the compiler is given.
	Text string
	// Partly tells what is left out of the trace, if anything.
	Partly    string
	source    string
	want      Want
	main      string
	notes     []note
	members   []string
	functions []*function
	// skip are the notes the compiler does not take.
	skip map[string]bool
}

// insert is a text to put in, in place of so many bytes.
type insert struct {
	at, cut int
	text    string
}

type function struct {
	name string
	// from is its first token, and the others are its brackets.
	from, open, close, begin, end int
	stage                         Stage
	returns                       []token
	constant, wanted              bool
	// lines are the first and the last of it.
	lines [2]int
}

type member struct {
	name   string
	shape  shape
	length string
}

// shape is a type as far as it matters here.
type shape struct {
	base     string
	pointer  bool
	template bool
}

type writer struct {
	text   string
	tokens []token
	pair   []int

	inserts []insert
	program *Program
	structs map[string]bool
	enums   map[string]bool
	generic map[string]bool
	aliases map[string]shape
	// late are the structs that say how deep a pixel is or what of it is covered.
	late      map[string]bool
	functions []*function
	// depth is how many namespaces what is gone through is in.
	depth int
	// current is the function whose body is gone through, and gate what its notes depend on.
	current *function
	gate    string
}

// Instrument puts notes into a source.
func Instrument(source string, want Want) (*Program, error) {
	return instrument(source, want, make(map[string]bool))
}

func instrument(source string, want Want, skip map[string]bool) (*Program, error) {
	w := &writer{
		text: source, program: &Program{source: source, want: want, skip: skip},
		structs: make(map[string]bool), enums: make(map[string]bool), generic: map[string]bool{"auto": true, "decltype": true}, aliases: make(map[string]shape), late: make(map[string]bool),
	}
	var err error
	if w.tokens, err = tokenize(source); err != nil {
		return nil, err
	}
	if w.pair, err = pairs(w.tokens); err != nil {
		return nil, err
	}
	w.scan(0, len(w.tokens)-1, false)
	name := plain(want.Function)
	index := slices.IndexFunc(w.functions, func(f *function) bool { return f.name == name && f.stage == want.Stage })
	if index < 0 {
		return nil, E.New("the source has no ", string(want.Stage), " function ", want.Function)
	}
	main := w.functions[index]
	w.program.main = main.name
	w.reach(main)
	if err = w.choose(main); err != nil {
		return nil, err
	}
	for _, each := range w.functions {
		if !each.wanted || each.constant || each != main && w.gate != "" {
			continue
		}
		w.program.functions = append(w.program.functions, each)
		if err = w.follow(each, each == main); err != nil {
			return nil, err
		}
	}
	slices.SortStableFunc(w.inserts, func(a, b insert) int { return a.at - b.at })
	var text strings.Builder
	text.WriteString(prelude + "#line 1\n")
	at := 0
	for _, each := range w.inserts {
		text.WriteString(source[at:each.at] + each.text)
		at = each.at + each.cut
	}
	text.WriteString(source[at:])
	w.program.Text = text.String()
	return w.program, nil
}

var compileError = regexp.MustCompile(`program_source:(\d+):\d+: (?:fatal )?error: ([^\n]*)`)

// Errors shortens what the compiler says to its errors, each with its line, as many as one reads.
func Errors(message string) string {
	const most = 8
	var lines []string
	found := compileError.FindAllStringSubmatch(message, -1)
	for _, match := range found {
		if line := "line " + match[1] + ": " + match[2]; !slices.Contains(lines, line) {
			lines = append(lines, line)
		}
	}
	switch {
	case len(lines) == 0:
		return message
	case len(lines) > most:
		return strings.Join(lines[:most], "\n") + "\nand " + strconv.Itoa(len(lines)-most) + " more errors"
	}
	return strings.Join(lines, "\n")
}

// Most is the program's text for a room of so many notes.
func (p *Program) Most(notes int) string {
	return strings.ReplaceAll(p.Text, "SWIPT_MOST", strconv.Itoa(notes)+"u")
}

// Without answers the program without the notes that the compiler does not take, by what it says.
// It is false when there is none of them where the errors are.
func (p *Program) Without(message string) (*Program, bool) {
	skip := maps.Clone(p.skip)
	found := false
	for _, match := range compileError.FindAllStringSubmatch(message, -1) {
		line, _ := strconv.Atoi(match[1])
		for _, each := range p.notes {
			if each.at == line && !skip[each.key()] && each.kind != noteEnter && each.kind != noteLeave {
				skip[each.key()], found = true, true
			}
		}
	}
	if !found {
		return nil, false
	}
	again, err := instrument(p.source, p.want, skip)
	return again, err == nil
}

func (w *writer) is(index int, texts ...string) bool {
	return index >= 0 && index < len(w.tokens) && slices.Contains(texts, w.tokens[index].text) && w.tokens[index].kind != kindText
}

func (w *writer) isWord(index int) bool {
	return index >= 0 && index < len(w.tokens) && w.tokens[index].kind == kindWord
}

// angle answers where template arguments that begin with < end, or false if they are none.
func (w *writer) angle(index int) (int, bool) {
	depth := 0
	for at := index; at < len(w.tokens); at++ {
		switch token := w.tokens[at]; {
		case token.kind == kindEnd:
			return 0, false
		case token.kind == kindWord, token.kind == kindNumber, token.text == ",", token.text == "::", token.text == "*", token.text == "&", token.text == "...", token.text == "=":
		case token.text == "<":
			depth++
		case token.text == ">":
			depth--
		case token.text == ">>":
			depth -= 2
		default:
			return 0, false
		}
		if depth <= 0 {
			return at + 1, depth == 0
		}
	}
	return 0, false
}

// scan goes through what is outside of functions.
func (w *writer) scan(from, to int, template bool) {
	for index := from; index < to; {
		token := w.tokens[index]
		wasTemplate := template
		template = false
		switch {
		case token.text == ";" || token.kind == kindEnd:
			index++
			continue
		case token.text == "namespace":
			for index < to && !w.is(index, "{", ";") {
				index++
			}
			if w.is(index, "{") {
				w.depth++
				w.scan(index+1, w.pair[index], false)
				w.depth--
				index = w.pair[index]
			}
			index++
			continue
		case token.text == "template" && w.is(index+1, "<"):
			end, valid := w.angle(index + 1)
			if !valid {
				index++
				continue
			}
			for at := index + 2; at < end; at++ {
				if w.is(at, "typename", "class") && w.isWord(at+1) {
					w.generic[w.tokens[at+1].text] = true
				}
			}
			index, template = end, true
			continue
		}
		index = w.declared(index, to, wasTemplate)
	}
}

// declared takes a declaration outside of functions, or a function, and answers what comes next.
func (w *writer) declared(from, to int, template bool) int {
	brackets, assigned := -1, false
	for at := from; at < to; at++ {
		switch {
		case w.is(at, ";"):
			w.named(from, at)
			return at + 1
		case w.is(at, "="):
			assigned = true
		case w.is(at, "("):
			if w.isWord(at-1) && !w.is(at-1, "alignas", "__attribute__", "decltype") && !assigned {
				brackets = at
			}
			at = w.pair[at]
		case w.is(at, "["):
			at = w.pair[at]
		case w.is(at, "{"):
			if brackets >= 0 && !assigned {
				w.defined(from, brackets, at)
				return w.pair[at] + 1
			}
			if !assigned && !template {
				w.structure(from, at)
			}
			at = w.pair[at]
		}
	}
	return to
}

// named takes another name for a type.
func (w *writer) named(from, end int) {
	switch {
	case w.is(from, "using") && w.is(from+2, "="):
		if shape, _, valid := w.typeAt(from + 3); valid {
			w.aliases[w.tokens[from+1].text] = shape
		}
	case w.is(from, "typedef") && w.isWord(end-1):
		name := w.tokens[end-1].text
		if at := from + 1; w.is(at, "struct", "enum") {
			for at < end && !w.is(at, "{") {
				at++
			}
			if at < end {
				return
			}
		}
		if shape, _, valid := w.typeAt(from + 1); valid {
			w.aliases[name] = shape
		}
	}
}

// structure takes a struct whose members begin at a bracket, or an enum.
func (w *writer) structure(from, open int) {
	end := w.pair[open] + 1
	name := ""
	first := from
	if w.is(first, "typedef") {
		first++
		if w.isWord(end) {
			name = w.tokens[end].text
		}
	}
	isEnum := w.is(first, "enum")
	if !isEnum && !w.is(first, "struct", "class") {
		return
	}
	for at := first + 1; at < open && !w.is(at, ":"); at++ {
		if w.is(at, "[", "(") {
			at = w.pair[at]
		} else if w.isWord(at) && !w.is(at, "class", "struct", "alignas", "final") && name == "" {
			name = w.tokens[at].text
		}
	}
	for !w.is(end, ";") {
		if end >= len(w.tokens)-1 {
			return
		}
		end++
	}
	if name == "" {
		return
	}
	if isEnum {
		w.enums[name] = true
		return
	}
	w.late[name] = w.has(open, w.pair[open], "depth", "stencil", "sample_mask")
	members := w.membersOf(open)
	w.structs[name] = true
	if _, wanted := w.add(note{kind: noteMembers, name: name, line: w.tokens[end].line, at: w.tokens[end].line}); !wanted {
		delete(w.structs, name)
		return
	}
	var text strings.Builder
	if w.depth > 0 {
		text.WriteString(" using ::swiptTell;")
	}
	text.WriteString(" inline void swiptTell(uint swiptId, ulong swiptPath, " + name + " swiptThis) {")
	for _, member := range members {
		value := "swiptThis." + member.name
		w.program.members = append(w.program.members, member.name)
		path := "(swiptPath << 16 | " + strconv.Itoa(len(w.program.members)) + ")"
		if member.length != "" {
			fmt.Fprintf(&text, " for (uint swiptAt = 0; swiptAt < %d && swiptAt < uint(%s); swiptAt++) swiptTell(swiptId, %s << 16 | %d | swiptAt, %s);", elementsMost, member.length, path, elementMark, w.shown(member.shape, value+"[swiptAt]"))
			continue
		}
		text.WriteString(" swiptTell(swiptId, " + path + ", " + w.shown(member.shape, value) + ");")
	}
	text.WriteString(" }")
	w.put(w.tokens[end].to, text.String())
}

// membersOf are the members of a struct whose values can be told.
func (w *writer) membersOf(open int) []member {
	var members []member
	for at := open + 1; at < w.pair[open]; {
		if w.is(at+1, ":") && w.is(at, "public", "private", "protected") {
			// What is private is not to be read from outside.
			if !w.is(at, "public") {
				return members
			}
			at += 2
			continue
		}
		end, method, assigned := at, false, false
		for !w.is(end, ";") && end < w.pair[open] {
			assigned = assigned || w.is(end, "=")
			if w.is(end, "(") && !w.is(end-1, "alignas") && !assigned {
				method = true
			}
			if w.is(end, "(", "[", "{") {
				end = w.pair[end]
				if method && w.is(end, "}") {
					break
				}
			}
			end++
		}
		if !method {
			for _, each := range w.declarators(at, end) {
				if w.shown(each.shape, "x") != "" {
					members = append(members, member{each.name, each.shape, each.length})
				}
			}
		}
		at = end + 1
	}
	return members
}

// defined takes a function.
func (w *writer) defined(from, open, begin int) {
	if w.is(open-2, "operator") || w.is(open-1, "operator") {
		return
	}
	for at := w.pair[open] + 1; at < begin; at++ {
		if w.is(at, "[") {
			at = w.pair[at]
		} else if !w.is(at, "const") {
			return
		}
	}
	f := &function{name: w.tokens[open-1].text, from: from, open: open, close: w.pair[open], begin: begin, end: w.pair[begin]}
	for at := from; at < open-1; at++ {
		token := w.tokens[at]
		switch {
		case token.text == "[":
			for inside := at; inside < w.pair[at]; inside++ {
				if w.is(inside, "vertex", "fragment", "kernel", "object", "mesh") {
					f.stage = Stage(w.tokens[inside].text)
				}
			}
			at = w.pair[at]
		case w.is(at, "vertex", "fragment", "kernel"):
			f.stage = Stage(token.text)
		case token.text == "constexpr":
			f.constant = true
		case w.is(at, "static", "inline"), token.text == "METAL_FUNC":
		default:
			f.returns = append(f.returns, token)
		}
	}
	f.lines = [2]int{w.tokens[from].line, w.tokens[f.end].line}
	w.functions = append(w.functions, f)
}

// reach marks the functions that one calls, and those that they call.
func (w *writer) reach(f *function) {
	if f.wanted {
		return
	}
	f.wanted = true
	for at := f.begin; at < f.end; at++ {
		if !w.isWord(at) || !w.is(at+1, "(", "<") {
			continue
		}
		for _, other := range w.functions {
			if other.name == w.tokens[at].text {
				w.reach(other)
			}
		}
	}
}

var (
	numeric  = regexp.MustCompile(`^(packed_|simd_|vector_|matrix_)?(float|half|bfloat|int|uint|short|ushort|char|uchar|bool|long|ulong)([234](x[234])?)?$|^(u?int(8|16|32|64)_t|size_t|ptrdiff_t)$`)
	spaces   = []string{"const", "constant", "device", "thread", "threadgroup", "threadgroup_imageblock", "ray_data", "object_data", "volatile", "static", "constexpr", "inline", "coherent", "restrict"}
	notTypes = []string{"return", "else", "case", "default", "new", "delete", "goto", "throw", "sizeof", "this", "true", "false", "operator"}
)

// typeAt reads a type, and answers what comes behind it.
func (w *writer) typeAt(index int) (found shape, next int, valid bool) {
	for w.is(index, spaces...) || w.is(index, "struct", "enum", "typename") {
		index++
	}
	token := w.tokens[index]
	if token.kind != kindWord || slices.Contains(notTypes, token.text) {
		return shape{}, 0, false
	}
	found.base = token.text
	index++
	if token.text == "unsigned" || token.text == "signed" {
		found.base = map[string]string{"unsigned": "uint", "signed": "int"}[token.text]
		if w.is(index, "int", "short", "char", "long") {
			index++
		}
	}
	for w.is(index, "::") && w.isWord(index+1) {
		found.base = w.tokens[index+1].text
		index += 2
	}
	if w.is(index, "<") {
		end, isTemplate := w.angle(index)
		if !isTemplate {
			return shape{}, 0, false
		}
		found.template = true
		index = end
	}
	if token.text == "decltype" && w.is(index, "(") {
		index = w.pair[index] + 1
	}
	for w.is(index, spaces...) || w.is(index, "*", "&", "&&") {
		found.pointer = found.pointer || w.is(index, "*")
		index++
	}
	return found, index, true
}

type declarator struct {
	name, length string
	shape        shape
	set          bool
}

// declarators are the names a declaration declares, none if it is another statement.
func (w *writer) declarators(from, end int) []declarator {
	shape, at, valid := w.typeAt(from)
	if !valid || !w.isWord(at) || !w.is(at+1, "=", ";", ",", "(", "{", "[", ":") {
		return nil
	}
	var all []declarator
	for at < end {
		one := declarator{shape: shape}
		for w.is(at, "*", "&") || w.is(at, spaces...) {
			one.shape.pointer = one.shape.pointer || w.is(at, "*")
			at++
		}
		if !w.isWord(at) {
			break
		}
		one.name = w.tokens[at].text
		at++
		for w.is(at, "[") {
			inside := w.text[w.tokens[at].to:w.tokens[w.pair[at]].from]
			switch {
			case w.is(at+1, "["):
				// An attribute.
			case one.length == "" && inside != "":
				one.length = inside
			default:
				// More than one dimension, or a length that is not told.
				one.shape = shapeless
			}
			at = w.pair[at] + 1
		}
		one.set = !w.is(at, ",") && at < end
		for at < end && !w.is(at, ",") {
			if w.is(at, "(", "[", "{") {
				at = w.pair[at]
			} else if w.is(at, "<") {
				if next, isTemplate := w.angle(at); isTemplate && w.is(next, "(", "{", "::") {
					at = next - 1
				}
			}
			at++
		}
		all = append(all, one)
		at++
	}
	return all
}

// shapeless is a type whose values are not told.
var shapeless = shape{base: "void", pointer: true}

// elementsMost is how many of an array's elements are told, and elementMark tells one's place from
// a member's number.
const (
	elementsMost = 16
	elementMark  = 1 << 15
)

// shown answers how a value of a type is given to a note, and nothing if it cannot be.
func (w *writer) shown(of shape, value string) string {
	for range 8 {
		alias, known := w.aliases[of.base]
		if !known {
			break
		}
		alias.pointer = alias.pointer || of.pointer
		of = alias
	}
	switch {
	case of.pointer:
		return ""
	case w.enums[of.base]:
		return "int(" + value + ")"
	case numeric.MatchString(of.base), w.generic[of.base], w.structs[of.base] && !of.template, of.base == "vec", of.base == "matrix":
		return value
	}
	return ""
}

// add keeps a note and answers its number, and whether it is to be put in.
func (w *writer) add(one note) (int, bool) {
	if w.current != nil {
		one.function = w.current.name
	}
	w.program.notes = append(w.program.notes, one)
	return len(w.program.notes) - 1, !w.program.skip[one.key()]
}

func (w *writer) put(at int, text string) { w.inserts = append(w.inserts, insert{at: at, text: text}) }

// noted answers a note's text. Token says where it is put, and line what it is about.
func (w *writer) noted(kind noteKind, name, value string, line, token int) string {
	index, wanted := w.add(note{kind: kind, name: name, line: line, at: w.tokens[token].line})
	if !wanted {
		return ""
	}
	call := map[noteKind]string{noteEnter: "swiptEnter", noteLeave: "swiptLeave", noteReach: "swiptReach", noteValue: "swiptTell", noteParameter: "swiptTell", noteReturn: "swiptTell"}[kind]
	if value == "" {
		return " " + w.gate + call + "(" + strconv.Itoa(index) + ");"
	}
	return " " + w.gate + call + "(" + strconv.Itoa(index) + ", 0, " + value + ");"
}

// values answers the notes for declared names that have a value.
func (w *writer) values(names []declarator, line, token int) string {
	var text strings.Builder
	for _, one := range names {
		value := w.shown(one.shape, one.name)
		if !one.set || value == "" {
			continue
		}
		if one.length == "" {
			text.WriteString(w.noted(noteValue, one.name, value, line, token))
			continue
		}
		if index, wanted := w.add(note{kind: noteValue, name: one.name, line: line, at: w.tokens[token].line}); wanted {
			fmt.Fprintf(&text, " %sfor (uint swiptAt = 0; swiptAt < %d && swiptAt < uint(%s); swiptAt++) swiptTell(%d, %d | swiptAt, %s);", w.gate, elementsMost, one.length, index, elementMark, w.shown(one.shape, one.name+"[swiptAt]"))
		}
	}
	return text.String()
}

// parameter is one of a function's.
type parameter struct {
	from, end int
	declarator
	attributes []string
}

func (w *writer) parameters(f *function) []parameter {
	var all []parameter
	for at := f.open + 1; at < f.close; at++ {
		one := parameter{from: at}
		for at < f.close && !w.is(at, ",") {
			switch {
			case w.is(at, "[") && w.is(at+1, "["):
				for inside := at + 2; inside < w.pair[at]; inside++ {
					if w.isWord(inside) {
						one.attributes = append(one.attributes, w.tokens[inside].text)
					}
				}
				at = w.pair[at]
			case w.is(at, "(", "[", "{"):
				at = w.pair[at]
			case w.is(at, "<"):
				if next, isTemplate := w.angle(at); isTemplate {
					at = next - 1
				}
			}
			at++
		}
		one.end = at
		// The name is behind the type, and may be left out.
		if shape, next, valid := w.typeAt(one.from); valid && next < one.end && w.isWord(next) {
			one.declarator = declarator{name: w.tokens[next].text, shape: shape, set: true}
			if w.is(next+1, "[") && !w.is(next+2, "[") {
				one.shape = shapeless
			}
		}
		all = append(all, one)
	}
	return all
}

// inputs answers what gives the name of a parameter of a shader that has an attribute. A shader
// without one is given it, of the type that is said.
func (w *writer) inputs(f *function) func(attribute, shape string) string {
	parameters := w.parameters(f)
	none, more := len(parameters) == 0, false
	return func(attribute, shape string) string {
		for _, one := range parameters {
			if slices.Contains(one.attributes, attribute) && one.name != "" {
				return one.name
			}
		}
		name := "swipt_" + attribute
		text := shape + " " + name + " [[" + attribute + "]]"
		switch {
		case !none:
			text += ", "
		case more:
			text = ", " + text
		}
		more = true
		w.put(w.tokens[f.open].to, text)
		parameters = append(parameters, parameter{declarator: declarator{name: name, shape: shapeless}, attributes: []string{attribute}})
		return name
	}
}

// elsewhere is the condition that a shader works for another place in a grid.
func (w *writer) elsewhere(f *function, given func(attribute, shape string) string, attribute string, at [3]int) string {
	// All that is told of threads has as many dimensions.
	size := 3
	for _, one := range w.parameters(f) {
		if slices.ContainsFunc(one.attributes, func(name string) bool {
			return strings.Contains(name, "_in_grid") || strings.Contains(name, "threads_per_") || name == "threadgroups_per_grid" || name == "thread_position_in_threadgroup"
		}) {
			if one.shape.base == "uint" || one.shape.base == "ushort" {
				size = 1
			} else if strings.HasSuffix(one.shape.base, "2") {
				size = 2
			}
		}
	}
	if size == 1 {
		return fmt.Sprintf("uint(%s) != %du", given(attribute, "uint"), at[0])
	}
	shape := "uint" + strconv.Itoa(size)
	numbers := []string{strconv.Itoa(at[0]), strconv.Itoa(at[1]), strconv.Itoa(at[2])}
	return "metal::any(" + shape + "(" + given(attribute, shape) + ") != " + shape + "(" + strings.Join(numbers[:size], ", ") + "))"
}

// alone has only one of the object functions' groups have meshes, as a mesh function does not know
// whose it works for. It is false when the object function is not in the source.
func (w *writer) alone() bool {
	want := w.program.want
	index := slices.IndexFunc(w.functions, func(f *function) bool { return f.name == plain(want.Object) && f.stage == Object })
	if index < 0 {
		return want.Object == ""
	}
	f := w.functions[index]
	w.put(w.tokens[f.begin].to, " if ("+w.elsewhere(f, w.inputs(f), "threadgroup_position_in_grid", want.Of)+") return;")
	return true
}

// plain is a function's name without the namespaces it is in.
func plain(name string) string { return name[strings.LastIndex(name, ":")+1:] }

// choose has only the wanted run of a shader tell.
func (w *writer) choose(main *function) error {
	given, at := w.inputs(main), w.program.want.At
	var other string
	switch stage := w.program.want.Stage; stage {
	case Fragment:
		// The three others of a pixel's square are there for how a value changes from one to the
		// next, and go all the way.
		other = "!SWIPT_HELPS"
		w.early(main)
	case Vertex:
		if w.has(main.from, main.open, "patch") {
			// A patch's vertices have no numbers: they are known by where in it they are.
			within, shape := w.program.want.Within, "float3"
			spot := fmt.Sprintf("float3(%g, %g, %g)", within[0], within[1], within[2])
			if w.has(main.from, main.open, "quad") {
				shape, spot = "float2", fmt.Sprintf("float2(%g, %g)", within[0], within[1])
			}
			other = fmt.Sprintf("uint(%s) != %du || uint(%s) != %du || metal::any(metal::abs(%s(%s) - %s) > 4e-6)", given("patch_id", "uint"), at[2], given("instance_id", "uint"), at[1], shape, given("position_in_patch", shape), spot)
			break
		}
		other = fmt.Sprintf("uint(%s) != %du || uint(%s) != %du", given("vertex_id", "uint"), at[0], given("instance_id", "uint"), at[1])
	case Kernel, Object, Mesh:
		other = w.elsewhere(main, given, "thread_position_in_grid", at)
		alone := stage != Mesh || w.alone()
		if !alone {
			w.program.Partly = "it is also followed for the meshes of other objects, as the object function is made from another source"
		}
		if w.waits() {
			if !alone {
				return E.New("the threads of ", w.program.want.Function, " wait for each other, and which of them are of one object cannot be told, as the object function is made from another source")
			}
			// The threads wait for each other, so all have to run.
			w.gate = "if (!(" + other + ")) "
			w.program.Partly = "the functions that the " + string(stage) + " calls are not followed, as its threads wait for each other"
			if stage != Kernel {
				w.program.Partly = strings.Replace(w.program.Partly, "calls", "function calls", 1)
			}
			return nil
		}
	default:
		return E.New("a shader for ", string(stage), " is not followed")
	}
	nothing := "return;"
	if returns := join(main.returns); returns != "void" {
		nothing = "{ " + returns + " swiptNothing = {}; return swiptNothing; }"
	}
	if w.program.want.Stage == Fragment {
		other += " && swiptOther()"
	} else {
		other += " || swiptOther()"
	}
	w.put(w.tokens[main.begin].to, " if ("+other+") "+nothing)
	return nil
}

// early has the GPU look at the depth before it runs a fragment function. It does so by itself
// with the app's, but not with one that writes notes: that would tell of pixels which something
// nearer hides. A function that has a say in it has to run first.
func (w *writer) early(main *function) {
	late := w.has(main.close, main.begin, "depth", "stencil", "sample_mask")
	for _, one := range main.returns {
		late = late || w.late[one.text]
	}
	for _, f := range w.functions {
		late = late || f.wanted && w.has(f.begin, f.end, "discard_fragment")
	}
	switch {
	case w.has(main.from, main.open, "early_fragment_tests"):
	case late:
		w.program.Partly = "it is also followed where something nearer hides it, as it has a say in what is covered"
	default:
		w.put(w.tokens[main.from].from, "[[early_fragment_tests]] ")
	}
}

// has tells whether one of the words is between two tokens.
func (w *writer) has(from, to int, words ...string) bool {
	for at := from; at < to; at++ {
		if w.isWord(at) && slices.Contains(words, w.tokens[at].text) {
			return true
		}
	}
	return false
}

// waits tells whether the threads of what is followed wait for each other.
func (w *writer) waits() bool {
	for _, f := range w.functions {
		for at := f.begin; f.wanted && at < f.end; at++ {
			if w.isWord(at) && strings.HasSuffix(w.tokens[at].text, "_barrier") {
				return true
			}
		}
	}
	return false
}

func join(tokens []token) string {
	words := make([]string, len(tokens))
	for index, token := range tokens {
		words[index] = token.text
	}
	return strings.Join(words, " ")
}

// follow puts notes into a function.
func (w *writer) follow(f *function, main bool) error {
	w.current = f
	defer func() { w.current = nil }()
	line := w.tokens[f.open-1].line
	var text strings.Builder
	text.WriteString(w.noted(noteEnter, f.name, "", line, f.begin))
	for _, one := range w.parameters(f) {
		if value := w.shown(one.shape, one.name); one.name != "" && value != "" {
			text.WriteString(w.noted(noteParameter, one.name, value, line, f.begin))
		}
	}
	w.put(w.tokens[f.begin].to, text.String())
	if err := w.block(f.begin); err != nil {
		return err
	}
	if join(f.returns) == "void" {
		w.put(w.tokens[f.end].from, w.noted(noteLeave, f.name, "", w.tokens[f.end].line, f.end)+" ")
	}
	return nil
}

func (w *writer) block(open int) error {
	for at := open + 1; at < w.pair[open]; {
		next, err := w.statement(at)
		if err != nil {
			return err
		}
		at = next
	}
	return nil
}

// wrapped takes a statement that belongs to another, as an if's, and puts brackets around it if it
// has none. First is what it begins with.
func (w *writer) wrapped(at int, first string) (int, error) {
	if w.is(at, "{") {
		w.put(w.tokens[at].to, first)
		return w.pair[at] + 1, w.block(at)
	}
	w.put(w.tokens[at].from, "{"+first+" ")
	next, err := w.statement(at)
	if err == nil {
		w.put(w.tokens[next-1].to, " }")
	}
	return next, err
}

// ends answers the semicolon a statement ends with.
func (w *writer) ends(at int) (int, error) {
	for from := at; at < w.current.end; at++ {
		switch {
		case w.is(at, ";"):
			return at, nil
		case w.is(at, "(", "[", "{"):
			at = w.pair[at]
		case w.is(at, "}"):
			return 0, E.New("line ", w.tokens[from].line, ": the statement does not end")
		}
	}
	return 0, E.New("line ", w.tokens[at].line, ": the function ends in a statement")
}

var assignments = []string{"=", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "<<=", ">>="}

func (w *writer) statement(at int) (next int, err error) {
	line := w.tokens[at].line
	bracket := func(at int) error {
		if !w.is(at, "(") {
			return E.New("line ", w.tokens[at].line, ": a condition is missing")
		}
		return nil
	}
	switch {
	case w.is(at, "{"):
		return w.pair[at] + 1, w.block(at)
	case w.is(at, ";"):
		return at + 1, nil
	case w.is(at, "if"):
		condition := at + 1
		if w.is(condition, "constexpr") {
			condition++
		}
		if err = bracket(condition); err != nil {
			return 0, err
		}
		w.before(at, w.noted(noteReach, "", "", line, at))
		if next, err = w.wrapped(w.pair[condition]+1, ""); err == nil && w.is(next, "else") {
			next, err = w.wrapped(next+1, "")
		}
		return next, err
	case w.is(at, "for"):
		if err = bracket(at + 1); err != nil {
			return 0, err
		}
		names, first := []declarator(nil), at+2
		for end := first; end < w.pair[at+1]; end++ {
			if w.is(end, ";") {
				names = w.declarators(first, end)
				break
			}
			if w.is(end, "(", "[", "{") {
				end = w.pair[end]
			}
		}
		notes := w.values(names, line, w.pair[at+1])
		if notes == "" {
			notes = w.noted(noteReach, "", "", line, w.pair[at+1])
		}
		return w.wrapped(w.pair[at+1]+1, w.turn(w.pair[at+1]+1, notes))
	case w.is(at, "while", "switch"):
		if err = bracket(at + 1); err != nil {
			return 0, err
		}
		w.before(at, w.noted(noteReach, "", "", line, at))
		body, first := w.pair[at+1]+1, ""
		if w.is(at, "while") {
			first = w.turn(body, "")
		}
		return w.wrapped(body, first)
	case w.is(at, "do"):
		if next, err = w.wrapped(at+1, w.turn(at+1, "")); err != nil {
			return 0, err
		}
		if next, err = w.ends(next); err != nil {
			return 0, err
		}
		return next + 1, nil
	case w.is(at, "case", "default") && !w.is(at+1, "::"):
		for end := at + 1; end < w.current.end; end++ {
			if w.is(end, ":") {
				return end + 1, nil
			}
			if w.is(end, "(", "[", "{") {
				end = w.pair[end]
			}
		}
		return 0, E.New("line ", line, ": a case does not end")
	}
	end, err := w.ends(at)
	if err != nil {
		return 0, err
	}
	switch {
	case w.is(at, "return"):
		w.returned(at, end)
		return end + 1, nil
	case w.is(at, "break", "continue"), strings.HasPrefix(w.tokens[at].text, "discard_"):
		w.before(at, w.noted(noteReach, "", "", line, at))
		return end + 1, nil
	case w.is(at, "struct", "enum", "using", "typedef", "static_assert"):
		return end + 1, nil
	}
	if names := w.declarators(at, end); names != nil {
		w.put(w.tokens[end].to, w.values(names, line, end))
		return end + 1, nil
	}
	name := ""
	for index := at; index < end; index++ {
		if w.is(index, assignments...) {
			name = w.place(at, index)
			break
		}
		if w.is(index, "(", "[", "{") {
			index = w.pair[index]
		}
	}
	if w.is(at, "++", "--") {
		name = w.place(at+1, end)
	} else if w.is(end-1, "++", "--") {
		name = w.place(at, end-1)
	}
	if name == "" {
		w.put(w.tokens[end].to, w.noted(noteReach, "", "", line, end))
	} else {
		w.put(w.tokens[end].to, w.noted(noteValue, name, name, line, end))
	}
	return end + 1, nil
}

// turn answers what a turn of a loop begins with: the notes, and that it ends where nothing more
// can be told. A body without anything to tell has a note for that. Threads that wait for each
// other have to go the same way, so their loops stay.
func (w *writer) turn(body int, notes string) string {
	if notes == "" && (w.is(body, ";") || w.is(body, "{") && w.pair[body] == body+1) {
		notes = w.noted(noteReach, "", "", w.tokens[body].line, body)
	}
	if w.gate != "" {
		return notes
	}
	return " if (swiptFull()) break;" + notes
}

// before puts a note before a statement, for which a statement that stands alone has brackets.
func (w *writer) before(at int, text string) {
	if text != "" {
		w.put(w.tokens[at].from, strings.TrimSpace(text)+" ")
	}
}

// place answers what is assigned to, if looking at it once more changes nothing.
func (w *writer) place(from, end int) string {
	if from >= end {
		return ""
	}
	for at := from; at < end; at++ {
		if token := w.tokens[at]; token.kind == kindSign && !w.is(at, ".", "->", "[", "]", "+", "-", "*", "::", "/", "%", "&", "<<", ">>") {
			return ""
		}
	}
	return w.text[w.tokens[from].from:w.tokens[end-1].to]
}

// returned has a return tell its value.
func (w *writer) returned(at, end int) {
	line := w.tokens[at].line
	f := w.current
	if at+1 == end {
		w.before(at, "{"+w.noted(noteReach, "", "", line, at)+w.noted(noteLeave, f.name, "", line, at))
		w.put(w.tokens[end].to, " }")
		return
	}
	// The value is kept first, as making it may call other functions.
	var found shape
	for index := f.from; index < f.open-1; index++ {
		if len(f.returns) > 0 && w.tokens[index].from == f.returns[0].from {
			found, _, _ = w.typeAt(index)
			break
		}
	}
	w.inserts = append(w.inserts, insert{w.tokens[at].from, len("return"), "{ " + join(f.returns) + " swiptReturned = "})
	text := ""
	if value := w.shown(found, "swiptReturned"); value != "" {
		text = w.noted(noteReturn, "return", value, line, end)
	}
	if text == "" {
		text = w.noted(noteReach, "", "", line, end)
	}
	w.put(w.tokens[end].to, text+w.noted(noteLeave, f.name, "", line, end)+" return swiptReturned; }")
}
