package gputrace

import (
	"slices"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// Shader is a function that a call has the GPU run.
type Shader struct {
	// Stage is vertex, fragment, object, mesh or kernel.
	Stage    string
	Function string
	// Library is what the function is of, and Number what the replaying engine knows it by.
	Library *Object
	Number  uint64
	// Source is what the library was made from, where the capture has that: one that was compiled
	// before the app ran has none.
	Source string
	// Takes are the numbers that say which of its runs is meant.
	Takes []string
}

// Stages are those a call has a function for that can be told, in their order.
func (t *Trace) Stages(call *Call) []string {
	switch work(call.Function) {
	case workDispatch:
		return []string{"kernel"}
	case workDraw:
		if !strings.HasPrefix(call.Method(), "drawMesh") {
			return []string{"vertex", "fragment"}
		}
		if _, name := t.function(t.pipeline(call), "object"); name != "" {
			return []string{"object", "mesh", "fragment"}
		}
		return []string{"mesh", "fragment"}
	}
	return nil
}

// pipeline is the one a call goes by.
func (t *Trace) pipeline(call *Call) (pipeline *Object) {
	for _, set := range t.State(call) {
		if strings.HasSuffix(set.Method(), "PipelineState") && len(set.Arguments) > 0 {
			pipeline = set.Arguments[0].Object
		}
	}
	return pipeline
}

// ObjectOf answers the object function that a mesh function of a call works with, if it has one.
func (t *Trace) ObjectOf(call *Call) string {
	_, name := t.function(t.pipeline(call), "object")
	return name
}

// Shader answers the function that a call has the GPU run in a stage. Without a stage it is the
// fragment function of a draw call, and a dispatch's kernel.
func (t *Trace) Shader(call *Call, stage string) (*Shader, error) {
	kind := work(call.Function)
	switch {
	case kind == workDraw && (stage == "" || slices.Contains(t.Stages(call), stage)), kind == workDispatch && (stage == "" || stage == "kernel"):
	case kind == workDraw || kind == workDispatch:
		return nil, E.New("call #", call.Index, " has no ", stage, " function: it has ", strings.Join(t.Stages(call), " and "))
	default:
		return nil, E.New("call #", call.Index, " runs no shader: choose a draw call or a dispatch")
	}
	pipeline := t.pipeline(call)
	if pipeline == nil || pipeline.Made == nil {
		return nil, E.New("the capture does not tell the pipeline of call #", call.Index)
	}
	if kind == workDispatch {
		stage = "kernel"
	} else if stage == "" {
		stage = "fragment"
	}
	library, name := t.function(pipeline, stage)
	if library == nil {
		return nil, E.New("the capture does not tell the ", stage, " function of call #", call.Index)
	}
	shader := &Shader{Stage: stage, Function: name, Library: library, Number: library.number}
	if shader.Function == "" || shader.Number == 0 {
		return nil, E.New("the capture does not tell how the ", stage, " function of call #", strconv.Itoa(call.Index), " was made")
	}
	shader.Source, _ = t.Source(shader.Library)
	switch stage {
	case "fragment":
		shader.Takes = []string{"the pixel's x", "its y"}
	case "vertex":
		shader.Takes = []string{"the vertex's number", "its instance"}
		if d, err := t.Drawing(call); err == nil && d.Patches() {
			shader.Takes = append(shader.Takes, "its patch")
		}
	default:
		shader.Takes = []string{"the thread's x in the grid", "its y", "its z"}
		if stage == "mesh" && t.ObjectOf(call) != "" {
			shader.Takes = append(shader.Takes, "the x of the mesh's object in the grid", "its y", "its z")
		}
	}
	return shader, nil
}
