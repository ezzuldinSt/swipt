//go:build !windows

package usbmuxd

import (
	"context"
	"net"
)

const socketPath = "/var/run/usbmuxd"

// launchd holds the socket on macOS, and elsewhere udev starts usbmuxd when a
// device is plugged in: no service is about to come up that waiting would help.
const startPatience = 0

func dial(ctx context.Context) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", socketPath)
}
