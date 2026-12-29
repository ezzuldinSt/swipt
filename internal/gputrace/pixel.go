package gputrace

import (
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// PixelStep is a point of a capture at which a pixel is looked at.
type PixelStep struct {
	// Calls is how many of the capture's calls are made by then.
	Calls int
	// Call is what may have changed the pixel since the step before. Without one it is Encoder's
	// pass that began, which loads or clears its targets, or with Ends its end.
	Call    *Call
	Encoder *Encoder
	Ends    bool
}

// PixelTarget answers the texture a pixel is looked for in: the first target of a call, or what
// the capture's last pass for the screen draws into.
func (t *Trace) PixelTarget(call *Call) (Target, error) {
	if call != nil {
		for _, target := range t.Targets(call) {
			if target.Object.Class == "MTLTexture" {
				return target, nil
			}
		}
		return Target{}, E.New("call #", call.Index, " draws into no texture: choose a draw call, or name a texture")
	}
	for _, buffer := range slices.Backward(t.Buffers) {
		for _, encoder := range slices.Backward(buffer.Encoders) {
			if !buffer.Presents || encoder.Pass == nil {
				continue
			}
			if color, set := encoder.Pass.Colors[0]; set && color.Texture != nil && color.Texture.number != 0 {
				if color.Resolve != nil && color.Resolve.number != 0 {
					return Target{Name: "color 0", Object: color.Resolve}, nil
				}
				return Target{Name: "color 0", Object: color.Texture, Level: color.Level, Slice: color.Slice, Depth: color.Plane}, nil
			}
		}
	}
	return Target{}, E.New("the capture shows nothing on the screen: give a call or a texture")
}

// PixelSteps are the points of a capture at which a texture may have changed, in the order they
// come. The first is before all of them.
func (t *Trace) PixelSteps(target Target) []PixelStep {
	var steps []PixelStep
	first := -1
	for _, buffer := range t.Buffers {
		for _, encoder := range buffer.Encoders {
			if len(encoder.Calls) == 0 {
				continue
			}
			end := encoder.Calls[len(encoder.Calls)-1].Index + 1
			before := len(steps)
			if encoder.Pass != nil {
				draws, resolves := encoder.Pass.into(target)
				if draws != nil {
					begin := PixelStep{Calls: end, Encoder: encoder}
					for _, call := range encoder.Calls {
						if work(call.Function) == workNone {
							continue
						}
						if begin.Calls == end {
							begin.Calls = call.Index
							steps = append(steps, begin)
						}
						steps = append(steps, PixelStep{Calls: call.Index + 1, Call: call, Encoder: encoder})
					}
					if begin.Calls == end {
						steps = append(steps, begin)
					}
				}
				if resolves {
					steps = append(steps, PixelStep{Calls: end, Encoder: encoder, Ends: true})
				}
			} else {
				for _, call := range encoder.Calls {
					if work(call.Function) == workNone {
						continue
					}
					if slices.ContainsFunc(t.Targets(call), func(other Target) bool {
						return other.Object == target.Object && other.Level == target.Level && other.Slice == target.Slice
					}) {
						steps = append(steps, PixelStep{Calls: call.Index + 1, Call: call, Encoder: encoder})
					}
				}
			}
			if len(steps) == before {
				continue
			}
			begins := encoder.Calls[0].Index
			if made := encoder.Object.Made; made != nil {
				begins = min(begins, made.Index)
			}
			if first < 0 || begins < first {
				first = begins
			}
		}
	}
	if len(steps) == 0 {
		return nil
	}
	slices.SortStableFunc(steps, func(a, b PixelStep) int { return a.Calls - b.Calls })
	return append([]PixelStep{{Calls: first}}, steps...)
}

// into answers which of a pass's attachments a target is, if any, and whether samples are
// resolved into it.
func (p *Pass) into(target Target) (draws *Attachment, resolves bool) {
	look := func(attachment *Attachment) {
		if attachment == nil {
			return
		}
		if attachment.Texture == target.Object && attachment.Level == target.Level && attachment.Slice == target.Slice && attachment.Plane == target.Depth {
			draws = attachment
		}
		if attachment.Resolve == target.Object && attachment.Resolve != nil {
			resolves = true
		}
	}
	for _, color := range p.Colors {
		look(&color)
	}
	if target.Stencil {
		look(p.Stencil)
	} else {
		look(p.Depth)
	}
	return draws, resolves
}

// PixelRequest is what is asked of the helper in the app: a ReplayRequest, where in what the
// engine answers the pixel is, and how many bytes it takes. A compressed texture's is its block.
func (t *Trace) PixelRequest(target Target, x, y int) (request [10]uint64, column, row, size int, err error) {
	if target.Object == nil || target.Object.Class != "MTLTexture" {
		return request, 0, 0, 0, E.New("a pixel is looked for in a texture")
	}
	if request, err = t.ReplayRequest(target, 0, 0); err != nil {
		return request, 0, 0, 0, err
	}
	if width, height := int(request[7]), int(request[8]); x < 0 || y < 0 || x >= width || y >= height {
		return request, 0, 0, 0, E.New(target.Object.Title(), " is ", width, " × ", height, ": it has no pixel ", x, ", ", y)
	}
	format := plane(t.format(target.Object), target.Stencil)
	how, known := blockOf(format)
	if !known {
		return request, 0, 0, 0, E.New("textures of the format ", format, " are not shown")
	}
	return request, x / how.width, y / how.height, how.size, nil
}

// plane is the format of a texture's depth or its stencil, as the engine answers it.
func plane(format string, stencil bool) string {
	switch {
	case stencil:
		return "Stencil8"
	case strings.HasPrefix(format, "Depth32Float"):
		return "Depth32Float"
	}
	return format
}

// Pixel is what a pixel is: its red, green, blue and alpha, or as many of them as there are.
type Pixel struct {
	Values []float64 `json:"-"`
	// Text is the same in words, as one may be no number or endless.
	Text string `json:"text"`
	// Color is how a screen shows it, as in #8040ff.
	Color string `json:"color"`
}

// PixelChange is a step that changed a pixel.
type PixelChange struct {
	Step          PixelStep
	Before, After Pixel
}

// PixelHistory is what became of a pixel in a capture.
type PixelHistory struct {
	Target Target
	X, Y   int
	Format string
	// First is what it was before the first step, and Known tells whether that was answered.
	First Pixel
	Known bool
	// Changes are the steps that changed it, out of Steps in all.
	Changes []PixelChange
	Steps   int
	// Earlier is how many steps before these were not looked at.
	Earlier int
}

// ReadPixels reads what the helper answered for steps: a line for each with how many calls were
// made, the number of the format and the bytes, or a - and what went wrong.
func (h *PixelHistory) ReadPixels(text string, steps []PixelStep) error {
	bytesBefore := ""
	last, found := Pixel{}, false
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) != len(steps) {
		return E.New("the pixel was looked at ", len(lines), " times, not ", len(steps))
	}
	h.Steps = len(steps) - 1
	for index, line := range lines {
		words := strings.SplitN(strings.TrimSpace(line), " ", 3)
		if len(words) != 3 || words[0] != strconv.Itoa(steps[index].Calls) {
			return E.New("the helper answered ", line)
		}
		if words[1] == "-" {
			// Before its first pass a texture may not be there yet: a picture for the screen is
			// handed out in the middle of a frame.
			if index == 0 {
				continue
			}
			return E.New("after ", words[0], " calls: ", words[2])
		}
		number, err := strconv.ParseUint(words[1], 10, 64)
		if err != nil {
			return err
		}
		format := pixelFormat(number)
		how, known := blockOf(format)
		data, err := hex.DecodeString(words[2])
		if err != nil || !known || len(data) != how.size {
			return E.New("the engine answered ", len(data), " bytes of ", format)
		}
		if found && words[2] == bytesBefore {
			continue
		}
		pixels := make([][4]float64, how.width*how.height)
		how.decode(data, pixels)
		now := pixelOf(pixels[h.Y%how.height*how.width+h.X%how.width], format)
		h.Format = format
		if found {
			h.Changes = append(h.Changes, PixelChange{Step: steps[index], Before: last, After: now})
		} else if index == 0 {
			h.First, h.Known = now, true
		} else {
			h.Changes = append(h.Changes, PixelChange{Step: steps[index], After: now})
		}
		last, found, bytesBefore = now, true, words[2]
	}
	return nil
}

func pixelOf(values [4]float64, format string) Pixel {
	seen := shown(values)
	pixel := Pixel{Values: values[:], Color: fmt.Sprintf("#%02x%02x%02x", seen.R, seen.G, seen.B)}
	switch count := channelsOf(format); {
	case format == "Stencil8":
		pixel.Values = []float64{values[0] * 255}
	case count < 3:
		pixel.Values = values[:count]
	}
	words := make([]string, len(pixel.Values))
	for index, value := range pixel.Values {
		words[index] = strconv.FormatFloat(value, 'g', 4, 64)
	}
	pixel.Text = strings.Join(words, " ")
	return pixel
}

// channelsOf is how many channels a format has, or 4 where it has three, which are shown with
// an alpha of 1.
func channelsOf(format string) int {
	switch {
	case strings.HasPrefix(format, "Depth"), strings.HasPrefix(format, "Stencil"), strings.HasPrefix(format, "A8"), strings.HasPrefix(format, "BC4"), strings.Contains(format, "_R11"):
		return 1
	case strings.HasPrefix(format, "BC5"), strings.Contains(format, "_RG11"):
		return 2
	case strings.HasPrefix(format, "RGB"), strings.HasPrefix(format, "RG11"):
		return 4
	case strings.HasPrefix(format, "RG"):
		return 2
	case strings.HasPrefix(format, "R"):
		return 1
	}
	return 4
}

// Head tells which pixel it is and how often it was changed.
func (h *PixelHistory) Head() string {
	text := fmt.Sprintf("pixel %d, %d of %s", h.X, h.Y, h.Target.Object.Title())
	if h.Format != "" {
		text += ", " + h.Format
	}
	text += fmt.Sprintf(": changed by %d of the %s that may", len(h.Changes), plural(h.Steps, "step", "steps"))
	if h.Earlier > 0 {
		text += fmt.Sprintf("; %d before them were not looked at", h.Earlier)
	}
	return text
}

// PixelLine is a step of a pixel's history, with what the pixel is after it.
type PixelLine struct {
	Line
	Pixel Pixel `json:"pixel"`
}

// Lines tells a pixel's history, one step after another.
func (h *PixelHistory) Lines(t *Trace) []PixelLine {
	var lines []PixelLine
	if h.Known {
		lines = append(lines, PixelLine{Line{Text: "before"}, h.First})
	}
	for _, change := range h.Changes {
		step := change.Step
		var line Line
		if step.Call != nil {
			line = t.line(0, step.Call)
		} else {
			first := step.Encoder.first()
			line = Line{Text: step.Encoder.title() + " ends and resolves its samples", Call: &first}
			if !step.Ends {
				line.Text = step.Encoder.title() + " begins"
				if attachment, _ := step.Encoder.Pass.into(h.Target); attachment != nil {
					line.Text += ": " + named(loadActions, attachment.Load)
				}
			}
		}
		lines = append(lines, PixelLine{line, change.After})
	}
	return lines
}

// Text tells all of a pixel's history.
func (h *PixelHistory) Text(t *Trace) string {
	var text strings.Builder
	text.WriteString(h.Head())
	for _, line := range h.Lines(t) {
		text.WriteString("\n" + line.text() + "\n    " + line.Pixel.Text + "  " + line.Pixel.Color)
	}
	return text.String()
}
