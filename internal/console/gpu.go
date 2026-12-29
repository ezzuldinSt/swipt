package console

import (
	"context"
	_ "embed"
	"html/template"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/devtools"
	"github.com/swipt-automation/swipt/internal/gputrace"
	"github.com/swipt-automation/swipt/internal/shadertrace"
)

// The GPU page shows a capture as Xcode's Metal debugger does: the command buffers with their
// passes and calls, how each call is set up, and the buffers, textures and shaders it uses.

//go:embed gpu.html
var gpuSource string

var gpuPage = template.Must(template.New("gpu").Parse(gpuSource))

// GPUPath is where the page is served.
const GPUPath = Path + "/gpu/"

const (
	// gpuLinesMost is how many lines of a capture the page is given.
	gpuLinesMost   = 20000
	gpuSecondsMost = 10
	gpuFramesMost  = 60
	// gpuSourceMost is how large a shader's source may be, and gpuStepsMost how many of its steps
	// the page is given.
	gpuSourceMost = 4 << 20
	gpuStepsMost  = 20000
	// gpuPrimitivesMost is how many points, lines or triangles of a draw call the page is given.
	gpuPrimitivesMost = 20000
)

type gpuAnswer struct {
	// Captures are the names of the saved ones, the newest first, and Name the one told of.
	Captures []string           `json:"captures,omitempty"`
	Name     string             `json:"name,omitempty"`
	Head     string             `json:"head,omitempty"`
	Lines    []gputrace.Line    `json:"lines,omitempty"`
	Objects  []gputrace.Line    `json:"objects,omitempty"`
	Sections []gputrace.Section `json:"sections,omitempty"`
	// Replayed is what targets held at a point of a replay, and Times how long the passes took.
	Replayed []gpuReplayed `json:"replayed,omitempty"`
	Times    []gpuTime     `json:"times,omitempty"`
	// Pixels are the steps that changed a pixel, which Head tells of.
	Pixels []gputrace.PixelLine `json:"pixels,omitempty"`
	// Costs are what the calls of a pass cost, which Head tells of.
	Costs []gpuCost `json:"costs,omitempty"`
	// Geometry is what the vertex function of a draw call makes.
	Geometry *gpuGeometry `json:"geometry,omitempty"`
	// Shader is a function with its source, and what it did where it was followed.
	Shader *gpuShader `json:"shader,omitempty"`
	Error  string     `json:"error,omitempty"`
}

type gpuReplayed struct {
	Text string `json:"text"`
	// Picture is a PNG, in base64. It may be smaller than the texture, which is Width × Height.
	Picture []byte `json:"picture,omitempty"`
	Width   uint64 `json:"width,omitempty"`
	Height  uint64 `json:"height,omitempty"`
	// Target is which of what the call changes it is.
	Target int `json:"target"`
}

// gpuGeometry is what a draw call's vertex function makes, and Picture what the call draws into
// with the lines of it over it.
type gpuGeometry struct {
	Size   int                    `json:"size"`
	Fields []gputrace.VertexField `json:"fields"`
	// Each are what a mesh function gives for a primitive, and Stage is that of the function that
	// makes the vertices.
	Each       []gputrace.VertexField `json:"each,omitempty"`
	Stage      string                 `json:"stage"`
	Vertices   []gpuVertex            `json:"vertices"`
	Primitives []gputrace.Primitive   `json:"primitives"`
	All        int                    `json:"all"`
	Picture    []byte                 `json:"picture"`
}

// gpuVertex has no place if that is no number, which JSON cannot tell.
type gpuVertex struct {
	Number   uint32 `json:"number"`
	Instance uint32 `json:"instance"`
	Of       string `json:"of,omitempty"`
	// At is the run that makes it.
	At     []int     `json:"at"`
	Place  []float64 `json:"place,omitempty"`
	Values []string  `json:"values"`
}

func geometryOf(g *gputrace.Geometry, picture []byte) *gpuGeometry {
	told := &gpuGeometry{Size: g.Size, Fields: g.Fields, Each: g.Each, Primitives: g.Primitives[:min(len(g.Primitives), gpuPrimitivesMost)], All: len(g.Primitives), Picture: picture}
	// The vertices are in the order they are come to.
	last := -1
	for _, primitive := range told.Primitives {
		last = max(last, slices.Max(primitive.Vertices))
	}
	for index := range last + 1 {
		vertex := &g.Vertices[index]
		stage, at, of := g.Run(vertex)
		told.Stage = stage
		one := gpuVertex{Number: vertex.Number, Instance: vertex.Instance, Of: vertex.Of, At: append(at[:], of[:]...), Values: g.Values(vertex)}
		if !slices.ContainsFunc(vertex.Place[:], func(part float64) bool { return math.IsNaN(part) || math.IsInf(part, 0) }) {
			one.Place = vertex.Place[:]
		}
		told.Vertices = append(told.Vertices, one)
	}
	return told
}

// gpuShader is a shader of a call: its source, and the steps of its runs where it was followed.
type gpuShader struct {
	Stage    string `json:"stage"`
	Function string `json:"function"`
	// Stages are those of the call, and Takes the numbers that choose a run.
	Stages  []string           `json:"stages,omitempty"`
	Takes   []string           `json:"takes,omitempty"`
	Source  []string           `json:"source"`
	Runs    int                `json:"runs"`
	Earlier int                `json:"earlier,omitempty"`
	About   string             `json:"about,omitempty"`
	Steps   []shadertrace.Step `json:"steps,omitempty"`
}

// gpuCost is a call and how long it took, in nanoseconds and in words.
type gpuCost struct {
	gputrace.Line
	Took  int64  `json:"took"`
	Words string `json:"words"`
}

// gpuTime is a pass: when it began and how long it took, in nanoseconds, its pixels apart.
type gpuTime struct {
	// Pass is its first call, and Buffer which command buffer it is of, from 0.
	Pass          int    `json:"pass"`
	Buffer        int    `json:"buffer"`
	Text          string `json:"text"`
	Begin         int64  `json:"begin"`
	Length        int64  `json:"length"`
	FragmentBegin int64  `json:"fragmentBegin,omitempty"`
	Fragment      int64  `json:"fragment,omitempty"`
}

// gpuReplayWithin is how long a replay may take: the captured app may have to be started first.
const gpuReplayWithin = 5 * time.Minute

// replayGPU answers a replay up to a call, or what became of a pixel, or the times of the passes
// or of the calls of one.
func (c *console) replayGPU(r *http.Request, name string) (gpuAnswer, error) {
	query := r.URL.Query()
	capture, err := c.options.Developer.Capture(query.Get("capture"))
	if err != nil {
		return gpuAnswer{}, err
	}
	var targets []gputrace.Target
	calls := 0
	index := 0
	if name != "times" {
		if index, err = strconv.Atoi(query.Get("index")); err != nil {
			return gpuAnswer{}, err
		}
	}
	if name == "replay" || name == "pixel" {
		if targets, calls, err = capture.ReplayAt(index, query.Get("before") != "", query.Get("object")); err != nil {
			return gpuAnswer{}, err
		}
	}
	want := devtools.ShaderRun{Call: index, Stage: query.Get("stage")}
	if name == "shader" || name == "draw" {
		source, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, gpuSourceMost))
		if err != nil {
			return gpuAnswer{}, err
		}
		want.Source = string(source)
	}
	if name == "geometry" {
		if _, err = capture.Drawing(index); err != nil {
			return gpuAnswer{}, err
		}
	}
	if name == "shader" {
		for place, given := range strings.FieldsFunc(query.Get("at"), func(letter rune) bool { return letter == ',' }) {
			number, err := strconv.Atoi(given)
			if err != nil || place >= len(want.At)+len(want.Of) {
				return gpuAnswer{}, E.New("at is not ", query.Get("at"))
			}
			if place < len(want.At) {
				want.At[place] = number
			} else {
				want.Of[place-len(want.At)] = number
			}
		}
		if _, err = capture.CheckShader(want); err != nil {
			return gpuAnswer{}, err
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), gpuReplayWithin)
	defer cancel()
	run, _, err := c.options.Developer.Replayer(ctx, capture, "", nil)
	if err != nil {
		return gpuAnswer{}, err
	}
	var answer gpuAnswer
	if name == "pixel" {
		var place [3]int
		for index, part := range []string{"target", "x", "y"} {
			if place[index], err = strconv.Atoi(query.Get(part)); err != nil {
				return gpuAnswer{}, err
			}
		}
		if place[0] < 0 || place[0] >= len(targets) {
			return gpuAnswer{}, E.New("the call has ", len(targets), " targets")
		}
		history, err := run.ReplayPixel(ctx, capture, targets[place[0]], place[1], place[2], nil)
		if err != nil {
			return gpuAnswer{}, err
		}
		return gpuAnswer{Head: history.Head(), Pixels: history.Lines(capture.Trace)}, nil
	}
	if name == "geometry" {
		geometry, picture, err := run.ReplayGeometry(ctx, capture, index)
		if err != nil {
			return gpuAnswer{}, err
		}
		return gpuAnswer{Head: geometry.Head(), Geometry: geometryOf(geometry, picture)}, nil
	}
	if name == "shader" {
		trace, err := run.TraceShader(ctx, capture, want, nil)
		if err != nil {
			return gpuAnswer{}, err
		}
		return gpuAnswer{Head: trace.Head(), Shader: &gpuShader{Stage: string(trace.Stage), Function: trace.Function, Source: trace.Source(), Runs: trace.Runs, Earlier: trace.Earlier, About: trace.About(), Steps: trace.Steps[:min(len(trace.Steps), gpuStepsMost)]}}, nil
	}
	if name == "costs" {
		costs, err := run.ReplayCosts(ctx, capture, index, nil)
		if err != nil {
			return gpuAnswer{}, err
		}
		answer.Head = costs.Head()
		for _, cost := range costs.Calls {
			answer.Costs = append(answer.Costs, gpuCost{Line: capture.Trace.CallLine(cost.Call), Took: int64(cost.Total), Words: cost.Text()})
		}
		return answer, nil
	}
	if name == "times" {
		times, err := run.ReplayTimes(ctx, capture)
		if err != nil {
			return gpuAnswer{}, err
		}
		buffers := make(map[*gputrace.CommandBuffer]int)
		for _, pass := range times {
			buffer, known := buffers[pass.Encoder.Buffer]
			if !known {
				buffer = len(buffers)
				buffers[pass.Encoder.Buffer] = buffer
			}
			one := gpuTime{Pass: pass.First(), Buffer: buffer, Text: pass.Text(), Begin: int64(pass.Begin), Length: int64(pass.Total), FragmentBegin: int64(pass.FragmentBegin), Fragment: int64(pass.Fragment)}
			if pass.Vertex > 0 || pass.Fragment > 0 {
				one.Length = int64(pass.Vertex)
			}
			answer.Times = append(answer.Times, one)
		}
		return answer, nil
	}
	var replayed []gputrace.Replayed
	if name == "draw" {
		replayed, err = run.ReplayShader(ctx, capture, want)
	} else {
		replayed, err = run.ReplayTargets(ctx, capture, targets, calls)
	}
	if err != nil {
		return gpuAnswer{}, err
	}
	for index := range replayed {
		one := gpuReplayed{Text: replayed[index].Text()}
		if replayed[index].Width > 0 {
			if one.Picture, err = replayed[index].PNG(); err != nil {
				one.Text += ": " + err.Error()
			}
			one.Width, one.Height = capture.Trace.Size(replayed[index].Target)
			one.Target = slices.Index(targets, replayed[index].Target)
		}
		answer.Replayed = append(answer.Replayed, one)
	}
	return answer, nil
}

// serveGPU answers the page and what it asks for.
func (c *console) serveGPU(w http.ResponseWriter, r *http.Request, name string) {
	if name == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; frame-ancestors 'none'")
		_ = gpuPage.Execute(w, struct{ Token, Base string }{c.options.Token, GPUPath})
		return
	}
	query := r.URL.Query()
	fail := func(err error) { writeJSON(w, http.StatusOK, gpuAnswer{Error: err.Error()}) }
	if slices.Contains([]string{"take", "replay", "times", "pixel", "costs", "shader", "draw", "geometry"}, name) {
		// It holds the app still for some seconds: only the page itself may ask for it.
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "a capture is made and replayed with POST", http.StatusMethodNotAllowed)
			return
		}
		if !sameOrigin(r) {
			http.Error(w, "a capture is made and replayed by the console's own page", http.StatusForbidden)
			return
		}
		if name != "take" {
			answer, err := c.replayGPU(r, name)
			if err != nil {
				fail(err)
				return
			}
			writeJSON(w, http.StatusOK, answer)
			return
		}
		run, err := c.options.Developer.Run(query.Get("run"))
		if err != nil {
			fail(err)
			return
		}
		frames, _ := strconv.Atoi(query.Get("frames"))
		seconds, _ := strconv.ParseFloat(query.Get("seconds"), 64)
		ctx, cancel := context.WithTimeout(r.Context(), commandWithin)
		defer cancel()
		capture, err := run.CaptureGPU(ctx, devtools.GPUOptions{Frames: min(max(frames, 0), gpuFramesMost), Time: time.Duration(min(max(seconds, 0), gpuSecondsMost) * float64(time.Second))})
		if err != nil {
			fail(err)
			return
		}
		writeJSON(w, http.StatusOK, gpuAnswer{Name: capture.Trace.Title()})
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "this is read with GET", http.StatusMethodNotAllowed)
		return
	}
	if name == "list" {
		names, err := c.options.Developer.CaptureNames()
		if err != nil {
			fail(err)
			return
		}
		writeJSON(w, http.StatusOK, gpuAnswer{Captures: names})
		return
	}
	capture, err := c.options.Developer.Capture(query.Get("capture"))
	if err != nil {
		fail(err)
		return
	}
	trace := capture.Trace
	switch name {
	case "calls":
		lines := trace.Lines(query.Get("all") != "")
		writeJSON(w, http.StatusOK, gpuAnswer{Name: trace.Title(), Head: trace.Head(), Lines: lines[:min(len(lines), gpuLinesMost)], Objects: trace.Resources("")})
	case "source":
		index, err := strconv.Atoi(query.Get("index"))
		if err != nil || index < 0 || index >= len(trace.Calls) {
			http.NotFound(w, r)
			return
		}
		shader, err := trace.Shader(trace.Calls[index], query.Get("stage"))
		if err != nil {
			fail(err)
			return
		}
		writeJSON(w, http.StatusOK, gpuAnswer{Shader: &gpuShader{Stage: shader.Stage, Function: shader.Function, Stages: trace.Stages(trace.Calls[index]), Takes: shader.Takes, Source: strings.Split(strings.ReplaceAll(shader.Source, "\r\n", "\n"), "\n")}})
	case "call":
		index, err := strconv.Atoi(query.Get("index"))
		if err != nil || index < 0 || index >= len(trace.Calls) {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, gpuAnswer{Sections: trace.DescribeCall(trace.Calls[index])})
	case "object", "picture":
		object, err := trace.Named(query.Get("address"))
		if err != nil {
			fail(err)
			return
		}
		if name == "object" {
			writeJSON(w, http.StatusOK, gpuAnswer{Sections: trace.DescribeObject(object)})
			return
		}
		for _, contents := range object.Contents {
			if contents.Name != query.Get("contents") {
				continue
			}
			picture, err := trace.PNG(object, contents)
			if err != nil {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(picture)
			return
		}
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

// ofGPU answers the part of a path behind the page's.
func ofGPU(path string) (string, bool) {
	name, found := strings.CutPrefix(path+"/", GPUPath)
	return strings.TrimSuffix(name, "/"), found
}
