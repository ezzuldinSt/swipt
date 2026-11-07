//go:build !darwin || !cgo

package computer

import (
	"context"
	"net/http"

	"github.com/swipt-automation/swipt/internal/device"
	"github.com/swipt-automation/swipt/internal/graphics"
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
		Input:  phone,
		Token:  token,
		Logger: logger,
	})
}
