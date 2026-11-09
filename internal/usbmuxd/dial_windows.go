package usbmuxd

import (
	"context"
	"net"
	"time"
)

// Apple Mobile Device Service, installed with iTunes or Apple Devices, serves
// usbmuxd on this port of the loopback interface.
const serviceAddress = "127.0.0.1:27015"

// Apple Devices starts the service with the user's session, and until then
// the port refuses connections: after a boot of Windows 11 26300 it listened
// 56 s after the tasks that run at logon had started (Apple Devices, iPhone18,2
// paired, 2026-11-09).
const startPatience = 2 * time.Minute

func dial(ctx context.Context) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", serviceAddress)
}
