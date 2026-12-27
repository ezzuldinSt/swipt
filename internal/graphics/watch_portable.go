//go:build !darwin || !cgo

package graphics

import (
	"context"
	"encoding/json"
	"image"
	"math"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/automation"
	"github.com/swipt-automation/swipt/internal/device"
	"github.com/swipt-automation/swipt/internal/graphics/raster"
)

const (
	// The status bar's clock and indicators change on their own; a change
	// counts only below this band. The status bar of an iPhone with the
	// Dynamic Island is 54 pt tall (iPhone18,2, iOS 27.0.1 24A446).
	statusBand = 54.0
	// A change at the target counts this far around it, where a control's
	// pressed look spreads past its frame.
	targetMargin = 8.0
	// A change counts once it still shows this long after it first does: a
	// press highlight, or the bounce of a Home Screen icon tapped on its label,
	// goes back sooner, while a pushed view or a launch stays.
	persistHold = 350 * time.Millisecond
	// A change of at most ignoredSpots spots, each changing no more than an
	// ignoreSize square of points and spanning no more than spotSpan times
	// that, is no effect: the Clock icon's second hand ticked inside the
	// target of a tap on its label, which opened nothing (iPhone18,2, iOS
	// 27.0.1 24A446), as a caret blinks and the time's digits change. These
	// are the values of waitForStable's ignoreSize; changed pixels within
	// spotGap points join one spot.
	ignoreSize   = 12.0
	ignoredSpots = 4
	spotSpan     = 4.0
	spotGap      = 4.0
	// Pixels that changed on their own between the marks, as an animation
	// in the target does, do not count after the next mark; a change between
	// marks over more than this share of the screen was a scroll or a
	// transition rather than such an animation, and is no baseline.
	baselineShare = 0.25
)

var _ automation.ScreenWatcher = (*Graphics)(nil)

// WatchScreen holds the live feed for an action that tells what it changed,
// waiting for its first frame.
func (g *Graphics) WatchScreen(ctx context.Context) (automation.ScreenWatch, error) {
	if g.feed == nil {
		return nil, E.New("the screen has no live feed here")
	}
	lease, err := g.feed.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return watchFeed(ctx, lease, lease.Release)
}

func watchFeed(ctx context.Context, frames raster.Feed, release func()) (*screenWatch, error) {
	reference, err := frames.Latest(ctx)
	if err != nil {
		release()
		return nil, err
	}
	watch := &screenWatch{frames: frames, release: release, reference: reference}
	_, watch.timed = watch.captured(reference)
	return watch, nil
}

// screenWatch compares the frames of a lease with the one marked last,
// leaving out the pixels that changed on their own before the mark. It
// releases every frame it takes: a frame on the GPU holds the decoder's
// Direct3D device, which stays with all its memory until the last frame goes.
type screenWatch struct {
	frames    raster.Feed
	release   func()
	reference *raster.Image
	// earlier is the frame before the reference, from the watch's start or
	// the mark before, which the baseline compares the reference with.
	earlier *raster.Image
	// timed tells that the feed told when the device captured the reference.
	timed    bool
	baseline []bool
}

func (w *screenWatch) Mark(ctx context.Context) error {
	frame, err := w.frames.Latest(ctx)
	if err != nil {
		return err
	}
	if w.earlier != nil {
		w.earlier.Release()
	}
	w.earlier, w.reference = w.reference, frame
	_, w.timed = w.captured(frame)
	return nil
}

// Close releases the frames the watch holds and its lease.
func (w *screenWatch) Close() {
	for _, frame := range []*raster.Image{w.earlier, w.reference} {
		if frame != nil {
			frame.Release()
		}
	}
	w.earlier, w.reference = nil, nil
	w.release()
}

// screenPlane compares gray planes of the screen below the status band.
type screenPlane struct {
	comparison *raster.Comparison
	area       raster.Rect
	width      int
	height     int
	// points is the size of a plane pixel in points.
	points float64
	cell   int
}

func newScreenPlane(reference *raster.Image) (*screenPlane, error) {
	screen := reference.Frame()
	area := raster.Rect{screen[0], screen[1] + statusBand, screen[2], screen[3] - statusBand}
	comparison, err := raster.NewComparison(reference, &area, raster.DefaultDifferenceThreshold)
	if err != nil {
		return nil, err
	}
	plane := &screenPlane{comparison: comparison, area: area}
	return plane, nil
}

func (p *screenPlane) of(ctx context.Context, frame *raster.Image) (*image.Gray, error) {
	gray, err := p.comparison.Plane(ctx, frame)
	if err != nil {
		return nil, err
	}
	if p.width == 0 {
		p.width, p.height = gray.Rect.Dx(), gray.Rect.Dy()
		p.points = p.area[2] / float64(p.width)
		p.cell = max(int(math.Round(spotGap/p.points)), 1)
	}
	return gray, nil
}

// spot is a patch of changed pixels, in points.
type spot struct {
	frame  device.Rect
	pixels int
}

// changes lists the spots where after differs from before, leaving out the
// pixels skip marks.
func (p *screenPlane) changes(before, after *image.Gray, skip []bool) []spot {
	if before.Rect != after.Rect || before.Rect.Dx() != p.width || before.Rect.Dy() != p.height {
		return []spot{{frame: device.Rect{X: p.area[0], Y: p.area[1], Width: p.area[2], Height: p.area[3]}, pixels: p.width * p.height}}
	}
	// A mask of another size, one kept from before the screen turned, marks nothing here.
	if len(skip) != p.width*p.height {
		skip = nil
	}
	columns, rows := (p.width+p.cell-1)/p.cell, (p.height+p.cell-1)/p.cell
	counts := make([]int, columns*rows)
	total := 0
	for y := range p.height {
		first, second := before.Pix[y*before.Stride:], after.Pix[y*after.Stride:]
		for x := range p.width {
			if skip != nil && skip[y*p.width+x] {
				continue
			}
			difference := int(first[x]) - int(second[x])
			if difference >= raster.DefaultDifferenceThreshold || -difference >= raster.DefaultDifferenceThreshold {
				counts[(y/p.cell)*columns+x/p.cell]++
				total++
			}
		}
	}
	// As raster's change counting: fewer changed pixels than this are none.
	if total < max(4, p.width*p.height/5000) {
		return nil
	}
	seen := make([]bool, len(counts))
	var out []spot
	var stack []int
	for start, count := range counts {
		if count == 0 || seen[start] {
			continue
		}
		left, right, top, bottom, pixels := columns, -1, rows, -1, 0
		seen[start] = true
		stack = append(stack[:0], start)
		for len(stack) > 0 {
			at := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			x, y := at%columns, at/columns
			left, right, top, bottom = min(left, x), max(right, x), min(top, y), max(bottom, y)
			pixels += counts[at]
			// Cells up to two apart join, across one without a change.
			for ny := max(y-2, 0); ny <= min(y+2, rows-1); ny++ {
				for nx := max(x-2, 0); nx <= min(x+2, columns-1); nx++ {
					if next := ny*columns + nx; counts[next] != 0 && !seen[next] {
						seen[next] = true
						stack = append(stack, next)
					}
				}
			}
		}
		size := float64(p.cell) * p.points
		out = append(out, spot{pixels: pixels, frame: device.Rect{
			X: p.area[0] + float64(left)*size, Y: p.area[1] + float64(top)*size,
			Width: float64(right-left+1) * size, Height: float64(bottom-top+1) * size,
		}})
	}
	return out
}

// small tells whether a spot is too small to be an effect.
func (p *screenPlane) small(it spot) bool {
	area := float64(it.pixels) * p.points * p.points
	return area <= ignoreSize*ignoreSize && max(it.frame.Width, it.frame.Height) <= spotSpan*ignoreSize+float64(p.cell)*p.points
}

// where tells where spots show an effect: "target" when one that counts
// overlaps target, "elsewhere" when those that count lie away from it, and ""
// when none counts, which a few small spots do not.
func (p *screenPlane) where(spots []spot, target device.Rect) string {
	counted := spots
	if len(spots) <= ignoredSpots {
		counted = nil
		for _, it := range spots {
			if !p.small(it) {
				counted = append(counted, it)
			}
		}
	}
	if len(counted) == 0 {
		return ""
	}
	for _, it := range counted {
		if !it.frame.Intersect(target).Empty() {
			return automationTarget
		}
	}
	return automationElsewhere
}

// baselineOf marks the pixels that changed between the frame before the
// reference and the reference, grown by a cell, unless they cover more than
// baselineShare of the screen.
func (p *screenPlane) baselineOf(before, after *image.Gray) []bool {
	if before.Rect != after.Rect || before.Rect.Dx() != p.width || before.Rect.Dy() != p.height {
		return nil
	}
	out := make([]bool, p.width*p.height)
	changed := 0
	for y := range p.height {
		first, second := before.Pix[y*before.Stride:], after.Pix[y*after.Stride:]
		for x := range p.width {
			difference := int(first[x]) - int(second[x])
			if difference < raster.DefaultDifferenceThreshold && -difference < raster.DefaultDifferenceThreshold {
				continue
			}
			changed++
			for ny := max(y-p.cell, 0); ny <= min(y+p.cell, p.height-1); ny++ {
				for nx := max(x-p.cell, 0); nx <= min(x+p.cell, p.width-1); nx++ {
					out[ny*p.width+nx] = true
				}
			}
		}
	}
	if changed == 0 || float64(changed) > baselineShare*float64(p.width*p.height) {
		return nil
	}
	return out
}

// captured is when the device captured the frame the feed answered last, on the PC's clock in
// milliseconds since the epoch, and whether the feed knew it; it falls back on the frame's
// arrival.
func (w *screenWatch) captured(frame *raster.Image) (float64, bool) {
	if timed, ok := w.frames.(capturedTeller); ok {
		if at := timed.Captured(); !math.IsNaN(at) {
			return at, true
		}
	}
	if at := frame.Timestamp(); !math.IsNaN(at) {
		return at, false
	}
	return milliseconds(time.Now()), false
}

// capturedTeller is a feed that tells when the device captured the frame it answered last
// (feed.Lease.Captured).
type capturedTeller interface {
	Captured() float64
}

func milliseconds(at time.Time) float64 {
	return float64(at.UnixMicro()) / 1000
}

func since(at float64, from time.Time) time.Duration {
	return max(time.Duration((at-milliseconds(from))*float64(time.Millisecond)), 0)
}

// Change answers where the frames the device captured after the touch changed from the screen
// before it, once the change has held for persistHold of capture time. The frames are ordered
// by when the device captured them, not by when they came, so a change the device showed
// before the touch that came after it, as the end of a list's load did over a jittery Wi-Fi
// link, moves the screen before the touch instead of counting. A change that goes back is
// transient; changes of a few small spots, and pixels that changed on their own before the
// touch, do not count. When no frame captured after the window, or after the change held,
// comes by the window and the stall allowance, the answer is unknown, not "nothing".
func (w *screenWatch) Change(ctx context.Context, query automation.ChangeQuery) (automation.ScreenChange, error) {
	plane, err := newScreenPlane(w.reference)
	if err != nil {
		return automation.ScreenChange{}, err
	}
	before, err := plane.of(ctx, w.reference)
	if err != nil {
		return automation.ScreenChange{}, err
	}
	if w.earlier != nil {
		if earlier, err := plane.of(ctx, w.earlier); err == nil {
			w.addBaseline(plane.baselineOf(earlier, before))
		}
		w.earlier.Release()
		w.earlier = nil
	}
	reach := device.Rect{X: query.Target.X - targetMargin, Y: query.Target.Y - targetMargin, Width: query.Target.Width + 2*targetMargin, Height: query.Target.Height + 2*targetMargin}
	classify := func(frame *raster.Image) (string, error) {
		after, err := plane.of(ctx, frame)
		if err != nil {
			return "", err
		}
		return plane.where(plane.changes(before, after, w.baseline), reach), nil
	}
	shown := milliseconds(query.Touched.Add(query.Lead))
	windowEnd := milliseconds(query.Touched.Add(query.Window))
	deadline := query.Touched.Add(query.Window + query.Stall)
	result := automation.ScreenChange{ByArrival: !w.timed}
	var judge float64
	for {
		frame, err := w.frames.Next(ctx, deadline)
		if err != nil {
			return result, err
		}
		if frame == nil {
			result.Where = automation.ChangeUnknown
			return result, nil
		}
		at, known := w.captured(frame)
		result.ByArrival = result.ByArrival || !known
		if at < shown {
			// The device captured it before the touch could show: it is the screen before the
			// touch, and what changed on its own since the last such frame joins the baseline.
			if judge == 0 {
				if current, err := plane.of(ctx, frame); err == nil {
					w.addBaseline(plane.baselineOf(before, current))
					before = current
				}
				w.reference.Release()
				w.reference = frame
			} else {
				frame.Release()
			}
			continue
		}
		if judge == 0 {
			where, err := classify(frame)
			if err != nil {
				frame.Release()
				return result, err
			}
			if where == "" {
				frame.Release()
				if at >= windowEnd {
					return result, nil
				}
				continue
			}
			result.After, judge = since(at, query.Touched), at+float64(persistHold.Milliseconds())
			frame.Release()
			continue
		}
		if at < judge {
			frame.Release()
			continue
		}
		where, err := classify(frame)
		frame.Release()
		if err != nil {
			return result, err
		}
		if where == "" {
			where = automation.ChangeTransient
		}
		result.Where = where
		return result, nil
	}
}

func (w *screenWatch) addBaseline(fresh []bool) {
	if fresh == nil {
		return
	}
	if len(w.baseline) != len(fresh) {
		w.baseline = fresh
		return
	}
	for index, on := range fresh {
		w.baseline[index] = w.baseline[index] || on
	}
}

// Settle waits, for up to limit, until the region and then the whole screen have not changed
// for quiet, by waitForStable's rule.
func (w *screenWatch) Settle(ctx context.Context, region device.Rect, quiet, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for _, area := range []*raster.Rect{{region.X, region.Y, region.Width, region.Height}, nil} {
		left := time.Until(deadline)
		if left <= 0 {
			return nil
		}
		arguments := map[string]any{"durationMs": quiet.Milliseconds(), "timeoutMs": left.Milliseconds()}
		if area != nil {
			if region.Empty() {
				continue
			}
			arguments["region"] = area
		}
		encoded, _ := json.Marshal(arguments)
		if _, err := raster.Run(ctx, "screen.waitForStable", encoded, nil, settleEnv{frames: w.frames}); err != nil {
			return err
		}
	}
	return nil
}

// settleEnv gives a wait the watch's feed and drops the frame it answers.
type settleEnv struct {
	frames raster.Feed
}

func (e settleEnv) Feed() raster.Feed { return e.frames }

func (settleEnv) Keep(object any) int64 {
	if image, ok := object.(*raster.Image); ok {
		image.Release()
	}
	return 0
}

func (settleEnv) Authorize(string, bool) error {
	return E.New("graphics: a settling wait reads no files")
}

func (settleEnv) Screenshot(context.Context) ([]byte, float64, error) {
	return nil, 0, E.New("graphics: a settling wait takes no screenshots")
}

func (settleEnv) Tracing() bool { return false }

func (settleEnv) Trace(time.Time, string, string, time.Duration) {}

const (
	automationTarget    = "target"
	automationElsewhere = "elsewhere"
)
