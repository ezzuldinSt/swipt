//go:build !darwin || !cgo

package computer

import (
	"context"
	"net/http"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/device"
	"github.com/swipt-automation/swipt/internal/graphics"
	"github.com/swipt-automation/swipt/internal/graphics/feed"
	"github.com/swipt-automation/swipt/internal/log"
	"github.com/swipt-automation/swipt/internal/viewer"
)

// newViewer serves the live view of the screen from the graphics' feed, acting on the phone.
func newViewer(screens *graphics.Graphics, phone *device.Phone, token string, logger log.ContextLogger) http.Handler {
	return viewer.New(viewer.Options{
		Frames: func(ctx context.Context) (viewer.Lease, error) {
			lease, err := screens.Frames(ctx)
			if err != nil {
				return nil, err
			}
			return lease, nil
		},
		Units: func(ctx context.Context) (viewer.UnitStream, error) {
			screen := screens.Feed()
			if screen == nil {
				return nil, E.New("the screen is not streamed here; it is read with screenshots")
			}
			lease, err := screen.Acquire(ctx)
			if err != nil {
				return nil, err
			}
			return &unitStream{feed: screen, lease: lease}, nil
		},
		Input:  phoneInput{phone},
		Token:  token,
		Logger: logger,
	})
}

// unitStream holds the feed open for a viewer that decodes the stream itself.
type unitStream struct {
	feed  *feed.Feed
	lease *feed.Lease
}

func (s *unitStream) Geometry() feed.Geometry {
	return s.lease.Geometry()
}

func (s *unitStream) Listen(listener func(*feed.AccessUnit)) func() {
	identifier := s.feed.AddUnitListener(listener)
	return func() { s.feed.RemoveListener(identifier) }
}

func (s *unitStream) Ended() <-chan struct{} {
	return s.lease.Ended()
}

func (s *unitStream) RequestKeyFrame() {
	s.lease.RequestKeyFrame()
}

func (s *unitStream) Release() {
	s.lease.Release()
}

type phoneInput struct {
	phone *device.Phone
}

func (p phoneInput) Press(ctx context.Context, at device.Point) viewer.Finger {
	return p.phone.Press(ctx, at)
}

func (p phoneInput) Button(ctx context.Context, name string) error {
	return p.phone.Button(ctx, name)
}
