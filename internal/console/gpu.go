package console

import (
	"context"
	_ "embed"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/swipt-automation/swipt/internal/devtools"
	"github.com/swipt-automation/swipt/internal/gputrace"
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
	Error    string        `json:"error,omitempty"`
}

type gpuReplayed struct {
	Text string `json:"text"`
	// Picture is a PNG, in base64.
	Picture []byte `json:"picture,omitempty"`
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

// replayGPU answers a replay up to a call, or the times of the passes.
func (c *console) replayGPU(r *http.Request, name string) (gpuAnswer, error) {
	query := r.URL.Query()
	capture, err := c.options.Developer.Capture(query.Get("capture"))
	if err != nil {
		return gpuAnswer{}, err
	}
	var targets []gputrace.Target
	calls := 0
	if name == "replay" {
		index, err := strconv.Atoi(query.Get("index"))
		if err != nil {
			return gpuAnswer{}, err
		}
		if targets, calls, err = capture.ReplayAt(index, query.Get("before") != "", query.Get("object")); err != nil {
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
	replayed, err := run.ReplayTargets(ctx, capture, targets, calls)
	if err != nil {
		return gpuAnswer{}, err
	}
	for index := range replayed {
		one := gpuReplayed{Text: replayed[index].Text()}
		if replayed[index].Width > 0 {
			if one.Picture, err = replayed[index].PNG(); err != nil {
				one.Text += ": " + err.Error()
			}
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
	if name == "take" || name == "replay" || name == "times" {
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
