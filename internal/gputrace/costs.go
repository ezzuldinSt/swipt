package gputrace

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

// CallCost is how long the GPU takes for one call when it is played on its own. Total is all of
// it, which for a draw call is what its vertices and its pixels take.
type CallCost struct {
	Call                    *Call
	Total, Vertex, Fragment time.Duration
}

// Text tells how long the call took.
func (c *CallCost) Text() string {
	pass := PassTime{Total: c.Total, Vertex: c.Vertex, Fragment: c.Fragment}
	return pass.Text()
}

// PassCosts are what the calls of a pass cost.
type PassCosts struct {
	Encoder *Encoder
	Calls   []CallCost
	// Left is how many more calls the pass has, which are not timed.
	Left   int
	rounds [][]CallCost
}

// CostsOf answers the pass a call is in, with the calls of it that are to be timed, at most so
// many.
func (t *Trace) CostsOf(call *Call, most int) (*PassCosts, error) {
	encoder, found := t.Encoder(call)
	if !found {
		return nil, E.New("call #", call.Index, " is in no pass: choose a draw call, a dispatch or a copy")
	}
	if encoder.kind() == "" {
		return nil, E.New("the calls of ", encoder.title(), " are not timed")
	}
	costs := &PassCosts{Encoder: encoder}
	for _, call := range encoder.Calls {
		if work(call.Function) != workNone {
			costs.Calls = append(costs.Calls, CallCost{Call: call})
		}
	}
	if len(costs.Calls) == 0 {
		return nil, E.New(encoder.title(), " has the GPU do nothing")
	}
	if len(costs.Calls) > most {
		costs.Left = len(costs.Calls) - most
		costs.Calls = costs.Calls[:most]
	}
	return costs, nil
}

// Points are how many of the capture's calls are made where the replay stops: right before the
// first of the calls, and right after each.
func (c *PassCosts) Points() []int {
	points := []int{c.Calls[0].Call.Index}
	for _, cost := range c.Calls {
		points = append(points, cost.Call.Index+1)
	}
	return points
}

// ReadRound reads what swiptReplayCosts tells of all points, once more. Of several rounds the
// median of each call is taken.
func (c *PassCosts) ReadRound(text string) error {
	round := slices.Clone(c.Calls)
	for index := range round {
		round[index] = CallCost{Call: round[index].Call}
	}
	timed := make(map[int]bool)
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if failure, failed := strings.CutPrefix(line, "error "); failed {
			return E.New(failure)
		}
		fields := strings.Fields(line)
		if len(fields) != 6 && len(fields) != 8 {
			continue
		}
		calls, err := strconv.Atoi(fields[0])
		if err != nil {
			return E.New("the times are not understood: ", line)
		}
		// What comes before the first call is all that leads to it.
		index := slices.IndexFunc(round, func(cost CallCost) bool { return cost.Call.Index+1 == calls })
		if index < 0 || fields[1] != c.Encoder.kind() {
			continue
		}
		pass, err := readTime(fields)
		if err != nil {
			return err
		}
		round[index].Total += pass.Total
		round[index].Vertex += pass.Vertex
		round[index].Fragment += pass.Fragment
		timed[index] = true
	}
	if len(timed) != len(round) {
		return E.New("the GPU told the times of ", len(timed), " of ", len(round), " calls")
	}
	c.rounds = append(c.rounds, round)
	for index := range c.Calls {
		each := make([]CallCost, len(c.rounds))
		for at := range c.rounds {
			each[at] = c.rounds[at][index]
		}
		slices.SortStableFunc(each, func(a, b CallCost) int { return cmp.Compare(a.Total, b.Total) })
		c.Calls[index] = each[len(each)/2]
	}
	return nil
}

// meant is what one has to know of the times.
func (c *PassCosts) meant() string {
	text := "each call on its own"
	if c.Encoder.Pass != nil {
		text += ", with loading and storing the targets, and with the pixels that a later call hides, which the GPU may leave out in the whole pass"
	}
	return text + "; compare them with each other, as the GPU's clock goes up and down"
}

// Head tells which pass it is and how its calls were timed.
func (c *PassCosts) Head() string {
	text := c.Encoder.Text() + " (" + c.meant() + ")"
	if c.Left > 0 {
		text += "; the last " + strconv.Itoa(c.Left) + " were not timed"
	}
	return text
}

// Text tells what the calls cost, each with its share of all.
func (c *PassCosts) Text(t *Trace) string {
	var all time.Duration
	for _, cost := range c.Calls {
		all += cost.Total
	}
	var text strings.Builder
	text.WriteString(c.Head())
	for _, cost := range c.Calls {
		line := t.line(0, cost.Call)
		share := ""
		if all > 0 {
			share = ", " + strconv.Itoa(int((cost.Total*100+all/2)/all)) + "%"
		}
		text.WriteString("\n" + line.text() + "\n    " + cost.Text() + share)
	}
	return text.String()
}
