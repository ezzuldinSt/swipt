package devtools

import (
	"context"
	"slices"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/afc"
	"github.com/swipt-automation/swipt/internal/gputrace"
)

// fetchReached asks for a picture of what a call reaches: see swiptReplayFetch.
const fetchReached = 4

// ReplayGeometry has the vertex function of a draw call run once more on the device and answers
// where it puts the vertices, what becomes of each point, line or triangle, and the picture the
// call draws into with their lines over it.
func (r *Run) ReplayGeometry(ctx context.Context, capture *GPUCapture, index int) (geometry *gputrace.Geometry, picture []byte, err error) {
	d, err := capture.Drawing(index)
	if err != nil {
		return nil, nil, err
	}
	call := capture.Trace.Calls[index]
	after := uint64(index) + 1
	err = r.replaying(ctx, capture, func(c *gpuCapture, _ *afc.Client) error {
		request, wanted, err := d.IndirectRequest()
		if err != nil {
			return err
		}
		if wanted {
			data, err := c.fetch(ctx, [][10]uint64{request})
			if err != nil {
				return err
			}
			numbers, err := gputrace.ReadAnswers(data)
			if err != nil || len(numbers) == 0 {
				return E.Errors(err, E.New("the engine does not answer how much call #", index, " draws"))
			}
			if err = d.Indirect(numbers[0].Data); err != nil {
				return err
			}
		}
		// All in one go: for each the engine plays the capture up to the call.
		var requests [][10]uint64
		if request, wanted, err = d.IndicesRequest(); err != nil {
			return err
		} else if wanted {
			requests = append(requests, request)
		}
		before := len(requests)
		requests = append(requests, d.VerticesRequest(after), [10]uint64{fetchReached, 0, after, 1}, [10]uint64{fetchReached, 0, after})
		targets := capture.Trace.Targets(call)
		for _, target := range targets {
			if request, err = capture.Trace.ReplayRequest(target, index+1, replayPicture); err != nil {
				return err
			}
			requests = append(requests, request)
		}
		asked := requests
		var apart []gputrace.Answer
		if call.Metal4() {
			// The engine crashes when one batch has both pictures of a call of Metal 4.
			lines := before + 2
			data, err := c.fetch(ctx, requests[lines:lines+1])
			if err != nil {
				return err
			}
			if apart, err = gputrace.ReadAnswers(data); err != nil {
				return err
			}
			asked = slices.Delete(slices.Clone(requests), lines, lines+1)
		}
		data, err := c.fetch(ctx, asked)
		if err != nil {
			return err
		}
		answers, err := gputrace.ReadAnswers(data)
		if err != nil {
			return err
		}
		if len(asked) < len(requests) && len(answers) >= before+2 {
			answers = slices.Insert(answers, before+2, apart...)
		}
		if len(answers) < before+3 {
			return E.New("the engine answers only ", len(answers), " of ", len(requests), " questions about the vertices of call #", index)
		}
		var indices []byte
		if before > 0 {
			indices = answers[0].Data
		}
		answers = answers[before:]
		if geometry, err = capture.Trace.ReadGeometry(d, answers[0].Data, indices); err != nil {
			return err
		}
		reached, err := answers[1].Mask()
		if err != nil {
			return err
		}
		geometry.Reach(reached)
		lines, err := answers[2].Mask()
		if err != nil {
			return err
		}
		replayed, err := gputrace.ReplayedOf(answers[3:], targets)
		if err != nil {
			return err
		}
		picture, err = gputrace.LinesOver(replayed, lines)
		return err
	})
	return geometry, picture, err
}

// Drawing answers how a call of the capture takes its vertices, or what is in the way of looking
// at them.
func (c *GPUCapture) Drawing(index int) (*gputrace.Drawing, error) {
	call, err := c.call(index)
	if err != nil {
		return nil, err
	}
	return c.Trace.Drawing(call)
}
