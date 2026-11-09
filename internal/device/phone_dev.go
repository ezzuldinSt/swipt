package device

import (
	"context"

	"github.com/swipt-automation/swipt/internal/coredevice"
)

// UseDevice holds the device's connection for work that outlasts a call, such as a run of
// an app with its output and a debugger on it: the context it answers ends when the
// connection drops or ctx does, and release lets the connection go.
func (p *Phone) UseDevice(ctx context.Context) (device *coredevice.Device, connection context.Context, release func(), err error) {
	c, operation, done, err := p.begin(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	return c.device, operation, done, nil
}
