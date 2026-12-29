package devtools

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/afc"
	"github.com/swipt-automation/swipt/internal/gputrace"
	"github.com/swipt-automation/swipt/internal/shadertrace"
)

// Xcode debugs a shader by running it on the device once more, changed so that it writes down
// what it does. Swipt does the same with what the replaying engine offers: it takes another
// source for a library of the capture. In that source notes are put, which write into a buffer
// what is done, and the call is played for one pixel, one vertex or one thread.

// ShaderRun is what is to be looked at.
type ShaderRun struct {
	// Call is a draw call or a dispatch, and Stage which of its functions: vertex, fragment,
	// object, mesh or kernel. When left out it is the fragment function or the kernel.
	Call  int
	Stage string
	// At is a pixel, a vertex with its instance and its patch, or a thread's position in the
	// grid. Of a mesh Of is the object whose it is, by its position in the grid.
	At, Of [3]int
	// within is where in its patch a vertex is.
	within [3]float32
	// Source is used in place of the one the app made its library from.
	Source string
}

const (
	// shaderTries is how often a source is compiled without the notes that did not compile.
	shaderTries = 12
	shaderFile  = "swipt-shader.metal"
	shaderOwn   = "swipt-shader-own.metal"
	sourceMost  = 4 << 20
	// notesMost is how many notes a shader may write. It writes them in one go, and an A19 Pro
	// gives up a shader that takes it 15 ms: with 10,000 it does not, with 20,000 it does. A
	// slower GPU is asked for a quarter then, down to notesLeast.
	notesMost  = 8000
	notesLeast = 400
)

// shader answers the function of a call, with the source that is used for it.
func (c *GPUCapture) shader(want ShaderRun) (*gputrace.Shader, *gputrace.Call, error) {
	call, err := c.call(want.Call)
	if err != nil {
		return nil, nil, err
	}
	shader, err := c.Trace.Shader(call, want.Stage)
	if err != nil {
		return nil, nil, err
	}
	if want.Source != "" {
		shader.Source = want.Source
	}
	if shader.Source == "" {
		return nil, nil, E.New("the capture does not have the source of ", shader.Function, ", as the app came with its shaders compiled: give the .metal file it was made from")
	}
	return shader, call, nil
}

// CheckShader tells what is in the way of looking at a shader, before an app is started for it.
func (c *GPUCapture) CheckShader(want ShaderRun) (*gputrace.Shader, error) {
	shader, call, err := c.shader(want)
	if err != nil {
		return nil, err
	}
	if shader.Stage == "fragment" {
		for _, target := range c.Trace.Targets(call) {
			if width, height := c.Trace.Size(target); width > 0 && (want.At[0] < 0 || want.At[1] < 0 || uint64(want.At[0]) >= width || uint64(want.At[1]) >= height) {
				return nil, E.New("the call draws into ", width, " × ", height, " pixels: there is no ", want.At[0], ", ", want.At[1])
			}
		}
	} else if min(want.At[0], want.At[1], want.At[2], want.Of[0], want.Of[1], want.Of[2]) < 0 {
		return nil, E.New("a vertex or a thread has no negative number")
	}
	_, err = shadertrace.Instrument(shader.Source, c.wanted(shader, want))
	return shader, err
}

func (c *GPUCapture) wanted(shader *gputrace.Shader, want ShaderRun) shadertrace.Want {
	one := shadertrace.Want{Stage: shadertrace.Stage(shader.Stage), Function: shader.Function, At: want.At, Of: want.Of, Within: want.within}
	if one.Stage == shadertrace.Mesh {
		one.Object = c.Trace.ObjectOf(c.Trace.Calls[want.Call])
	}
	return one
}

// stageBits are how Metal has the stages of drawing.
var stageBits = map[string]int{"vertex": 1, "fragment": 2, "object": 8, "mesh": 16}

// TraceShader has a shader of a capture run once more on the device and tell all it does.
func (r *Run) TraceShader(ctx context.Context, capture *GPUCapture, want ShaderRun, progress func(string)) (*shadertrace.Trace, error) {
	shader, err := capture.CheckShader(want)
	if err != nil {
		return nil, err
	}
	request, found := capture.Trace.CallRequest(capture.Trace.Calls[want.Call], want.Call+1)
	if !found {
		return nil, E.New("the capture has nothing to replay it by: no texture or buffer that was there before")
	}
	if d, err := capture.Drawing(want.Call); err == nil && d.Patches() && shader.Stage == "vertex" {
		// Only the GPU knows where a patch's vertices are.
		if progress != nil {
			progress("looking where in its patch the vertex is")
		}
		geometry, _, err := r.ReplayGeometry(ctx, capture, want.Call)
		if err != nil {
			return nil, err
		}
		var found bool
		if want.within, found = geometry.Within(want.At); !found {
			return nil, E.New("patch ", want.At[2], " of instance ", want.At[1], " has no vertex ", want.At[0])
		}
	}
	program, err := shadertrace.Instrument(shader.Source, capture.wanted(shader, want))
	if err != nil {
		return nil, err
	}
	var trace *shadertrace.Trace
	err = r.withShader(ctx, capture, shader, want, func(c *gpuCapture, compile func(source string, listens bool) error) error {
		most := notesMost
		for try := 1; ; try++ {
			err := compile(program.Most(most), true)
			if err == nil {
				var text string
				text, err = c.replayed(ctx, swiptNumbers("swiptWanted_", request)+"(const char *)swiptReplayTrace(swiptWanted_, "+strconv.Itoa(want.Call)+", "+strconv.Itoa(want.At[0])+", "+strconv.Itoa(want.At[1])+", "+strconv.Itoa(stageBits[shader.Stage])+", "+strconv.Itoa(most)+")")
				if errors.Is(err, errGPULost) && most/4 >= notesLeast {
					most /= 4
					if progress != nil {
						progress("the GPU gives the shader up as it takes too long: following fewer steps of it")
					}
					continue
				}
				if err != nil {
					return err
				}
				if _, failure, failed := strings.Cut("\n"+text, "\nerror "); failed {
					return E.New(failure)
				}
				trace, err = program.Read(text)
				return err
			}
			if errors.Is(err, errGPULost) {
				return err
			}
			fewer, possible := program.Without(err.Error())
			if !possible || try == shaderTries {
				return E.New("the shader does not compile so that it tells what it does:\n", shadertrace.Errors(err.Error()))
			}
			if progress != nil {
				progress("some values cannot be told: compiling the shader without them")
			}
			program = fewer
		}
	})
	return trace, err
}

// ReplayShader shows what a call draws or writes with another source for its shader.
func (r *Run) ReplayShader(ctx context.Context, capture *GPUCapture, want ShaderRun) ([]gputrace.Replayed, error) {
	shader, call, err := capture.shader(want)
	if err != nil {
		return nil, err
	}
	targets := capture.Trace.Targets(call)
	if len(targets) == 0 {
		return nil, E.New("call #", want.Call, " changes nothing the capture tells of")
	}
	var replayed []gputrace.Replayed
	err = r.withShader(ctx, capture, shader, want, func(c *gpuCapture, compile func(source string, listens bool) error) error {
		if err := compile(shader.Source, false); err != nil {
			return E.New("the shader does not compile:\n", shadertrace.Errors(err.Error()))
		}
		replayed, err = c.targets(ctx, capture, targets, want.Call+1)
		return err
	})
	return replayed, err
}

// withShader lets something be done with other sources for a library of a capture, and puts the
// app's own back.
func (r *Run) withShader(ctx context.Context, capture *GPUCapture, shader *gputrace.Shader, want ShaderRun, do func(c *gpuCapture, compile func(source string, listens bool) error) error) error {
	return r.replaying(ctx, capture, func(c *gpuCapture, files *afc.Client) (err error) {
		file, ownFile := path.Join(c.l.replay.temporary, shaderFile), ""
		remote, err := inContainer(file)
		if err != nil {
			return err
		}
		defer func() { _ = files.Remove(remote) }()
		own, known := capture.Trace.Source(shader.Library)
		if known {
			ownFile = path.Join(c.l.replay.temporary, shaderOwn)
			remoteOwn, err := inContainer(ownFile)
			if err != nil {
				return err
			}
			if err = files.WriteFile(remoteOwn, []byte(own)); err != nil {
				return err
			}
			defer func() { _ = files.Remove(remoteOwn) }()
		}
		compile := func(source string, listens bool) error {
			if c.l.replay.folder == "" {
				if err := c.open(ctx, capture.Folder, c.l.remotes[capture.Folder]); err != nil {
					return err
				}
			}
			if err := files.WriteFile(remote, []byte(source)); err != nil {
				return err
			}
			return c.replay(ctx, "(const char *)swiptReplayUpdate("+strconv.FormatUint(shader.Number, 10)+", "+strconv.Itoa(want.Call)+", "+strconv.Quote(file)+", "+strconv.Quote(ownFile)+", "+strconv.FormatBool(listens)+")")
		}
		defer func() {
			// What the app itself draws is not touched by this, but later replays are. A library
			// without a source comes back with the capture.
			if c.l.replay.folder == "" {
				return
			}
			if !known || compile(own, false) != nil {
				c.l.replay.folder = ""
			}
		}()
		return do(c, compile)
	})
}

var localInclude = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*(?:include|import)[ \t]+"([^"\n]+)"[^\n]*$`)

// ShaderSource reads a .metal file of this computer, with the files of the project it includes put
// in, since the device does not have them.
func ShaderSource(file string) (string, error) { return shaderSource(file, make(map[string]bool), 0) }

func shaderSource(file string, known map[string]bool, depth int) (string, error) {
	absolute, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return "", err
	}
	if info.IsDir() || info.Size() > sourceMost || depth > 32 {
		return "", E.New(file, " is no shader's source")
	}
	// Once is enough for a header: those of shaders are guarded.
	if known[strings.ToLower(absolute)] {
		return "", nil
	}
	known[strings.ToLower(absolute)] = true
	data, err := os.ReadFile(absolute)
	if err != nil {
		return "", err
	}
	source, failure := string(data), error(nil)
	source = localInclude.ReplaceAllStringFunc(source, func(line string) string {
		name := localInclude.FindStringSubmatch(line)[1]
		included, err := shaderSource(filepath.Join(filepath.Dir(absolute), filepath.FromSlash(name)), known, depth+1)
		if err != nil {
			if failure == nil {
				failure = E.Cause(err, "include ", name)
			}
			return line
		}
		return included
	})
	return source, failure
}
