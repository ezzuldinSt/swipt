//go:build darwin && cgo

package computer

import (
	"net/http"

	"github.com/swipt-automation/swipt/internal/device"
	"github.com/swipt-automation/swipt/internal/graphics"
	"github.com/swipt-automation/swipt/internal/log"
)

// newViewer has no live view to serve: on macOS the graphics read the screen without the
// portable feed.
func newViewer(*graphics.Graphics, *device.Phone, string, log.ContextLogger) http.Handler {
	return nil
}
