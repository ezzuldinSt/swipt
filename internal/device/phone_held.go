package device

import (
	"context"
	"math"
	"time"

	"github.com/swipt-automation/swipt/internal/coredevice/hid"
)

const (
	// heldTouchLimit is the longest a held touch stays down; past it the finger lifts.
	heldTouchLimit = time.Minute
	// A finger that lifts away from its last point goes there in steps of at most liftStep
	// points, one each touchFrame, and at most liftSteps of them. A drag made at once, a press,
	// one move and a lift within a frame, moves 320 points in one 20 ms step, which pages the
	// home screen in no try, while moves every 8 ms over 216 ms did (iPhone18,2, iOS 27.0.1).
	liftStep  = 40.0
	liftSteps = 6
)

// liftPath answers the moves that take a finger from its last point to where it lifts.
func liftPath(from, to Point) []Point {
	distance := math.Hypot(to.X-from.X, to.Y-from.Y)
	if distance == 0 {
		return nil
	}
	steps := min(max(int(math.Ceil(distance/liftStep)), 1), liftSteps)
	path := make([]Point, steps)
	for step := range steps {
		fraction := float64(step+1) / float64(steps)
		path[step] = Point{from.X + (to.X-from.X)*fraction, from.Y + (to.Y-from.Y)*fraction}
	}
	return path
}

// HeldTouch is a finger on the screen that its caller moves as it goes and lifts when done,
// such as a pointer dragged in the viewer: each event goes to the device as it comes, instead
// of a path played after the gesture ended. It holds the device's input until it lifts.
type HeldTouch struct {
	moves  chan Point
	lifted chan Point
	done   chan struct{}
	err    error
	// pressed is closed once the finger's first event went to the device, at pressedAt.
	pressed   chan struct{}
	pressedAt time.Time
}

// Pressed is closed once the finger's first event went to the device, or the touch failed
// before it; PressedAt then tells when.
func (t *HeldTouch) Pressed() <-chan struct{} {
	return t.pressed
}

func (t *HeldTouch) PressedAt() time.Time {
	return t.pressedAt
}

// Press puts a finger down at a point in the screen's points and answers at once; the events
// go to the device in the background, in order. The finger lifts at Lift, when ctx ends, or
// after a minute; Done closes then, and Err tells how it went.
func (p *Phone) Press(ctx context.Context, at Point) *HeldTouch {
	t := &HeldTouch{moves: make(chan Point, 1), lifted: make(chan Point, 1), done: make(chan struct{}), pressed: make(chan struct{})}
	stop := ctx.Done()
	// The finger must lift even when ctx ends, so the events go out under a context of their own.
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), heldTouchLimit+10*time.Second)
	go func() {
		defer close(t.done)
		defer t.markPressed()
		defer cancel()
		t.err = p.act(work, action{name: "press " + pointText(at), unlocked: true, touches: true, input: func(ctx context.Context, c *conn, geometry phoneGeometry) error {
			if err := geometry.check(at); err != nil {
				return err
			}
			return p.gesture(ctx, c, func(input *hid.Client) error {
				return t.hold(ctx, stop, geometry, input, at)
			})
		}})
	}()
	return t
}

func (t *HeldTouch) markPressed() {
	select {
	case <-t.pressed:
	default:
		close(t.pressed)
	}
}

// Move moves the finger; a point not yet sent is replaced by the newer one.
func (t *HeldTouch) Move(at Point) {
	select {
	case <-t.moves:
	default:
	}
	select {
	case t.moves <- at:
	default:
	}
}

// Lift lifts the finger at a point; later calls do nothing.
func (t *HeldTouch) Lift(at Point) {
	select {
	case t.lifted <- at:
	default:
	}
}

// Done is closed once the finger lifted or the touch failed.
func (t *HeldTouch) Done() <-chan struct{} {
	return t.done
}

// Err is how the touch ended, once Done is closed.
func (t *HeldTouch) Err() error {
	<-t.done
	return t.err
}

// hold sends the finger's events as they come. dtuhidd drops a position-only event within
// 16 ms of the last one (touchFrame), so a move waits out that gap, and a newer move replaces
// it meanwhile; the lift carries the last point, and is never dropped.
func (t *HeldTouch) hold(ctx context.Context, stop <-chan struct{}, geometry phoneGeometry, input *hid.Client, at Point) error {
	touch := func(point Point) []hid.Touch {
		return []hid.Touch{geometry.touch(point)}
	}
	if err := input.SetTouches(ctx, touch(at), geometry.edge(at)); err != nil {
		return err
	}
	sent, last := time.Now(), at
	t.pressedAt = sent
	t.markPressed()
	limit := time.NewTimer(heldTouchLimit)
	defer limit.Stop()
	gap := time.NewTimer(time.Hour)
	gap.Stop()
	defer gap.Stop()
	var pending *Point
	send := func() error {
		point := *pending
		pending = nil
		if err := input.SetTouches(ctx, touch(point), hid.EdgeNone); err != nil {
			return err
		}
		sent, last = time.Now(), point
		return nil
	}
	for {
		select {
		case point := <-t.moves:
			waiting := pending != nil
			pending = &point
			if waiting {
				continue
			}
			if wait := touchFrame - time.Since(sent); wait > 0 {
				gap.Reset(wait)
				continue
			}
			if err := send(); err != nil {
				return err
			}
		case <-gap.C:
			if pending != nil {
				if err := send(); err != nil {
					return err
				}
			}
		case point := <-t.lifted:
			// The finger reaches where it lifts before lifting, or the device sees a press and a
			// release with no movement between them, which is a tap where it went down.
			select {
			case <-t.moves:
			default:
			}
			pending = nil
			for _, step := range liftPath(last, point) {
				if err := sleep(ctx, touchFrame-time.Since(sent)); err != nil {
					return err
				}
				pending = &step
				if err := send(); err != nil {
					return err
				}
			}
			return input.LiftTouches(ctx, touch(point))
		case <-stop:
			return input.LiftTouches(ctx, touch(last))
		case <-limit.C:
			return input.LiftTouches(ctx, touch(last))
		}
	}
}
