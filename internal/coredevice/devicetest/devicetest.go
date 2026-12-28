// Package devicetest connects tests to a device listed by usbmuxd, as the
// device tests of accessibility and tunnel do. A test that calls Connect runs
// only with SWIPT_DEVICE_NETWORK=1 set, and SWIPT_DEVICE_UDID picks the
// device when several are listed. SWIPT_DEVICE_ADDRESS, with the device's own
// identifier, reaches one usbmuxd does not list, as on a network that passes no
// Bonjour.
package devicetest

import (
	"context"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sagernet/sing/common/logger"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/lockdown"
	"github.com/swipt-automation/swipt/internal/usbmuxd"
)

// Connect opens a tunnel to the listed device, or skips the test when
// SWIPT_DEVICE_NETWORK is not 1.
func Connect(t *testing.T, ctx context.Context) *coredevice.Device {
	t.Helper()
	if os.Getenv("SWIPT_DEVICE_NETWORK") != "1" {
		t.Skip("set SWIPT_DEVICE_NETWORK=1 to run against a device listed by usbmuxd")
	}
	listed, err := usbmuxd.ListDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	udid := os.Getenv("SWIPT_DEVICE_UDID")
	if address, err := netip.ParseAddr(os.Getenv("SWIPT_DEVICE_ADDRESS")); err == nil && udid != "" {
		listed = []usbmuxd.Device{{UDID: udid, Address: address}}
	}
	listed = slices.DeleteFunc(listed, func(it usbmuxd.Device) bool { return udid != "" && !strings.EqualFold(it.UDID, udid) })
	if len(listed) == 0 {
		t.Fatal("no device listed")
	}
	found := listed[0]
	data, err := usbmuxd.ReadPairRecord(ctx, found.UDID)
	if err != nil {
		t.Fatal(err)
	}
	record, err := lockdown.ParsePairRecord(data)
	if err != nil {
		t.Fatal(err)
	}
	record.UDID = found.UDID
	options := coredevice.LockdownOptions{Address: found.Address, Record: record, Logger: logger.NOP()}
	if found.Address.IsValid() {
		options.Heartbeat = coredevice.HeartbeatIfRefused
	}
	if !found.Address.IsValid() {
		options.Dial = func(ctx context.Context, port uint16) (net.Conn, error) { return usbmuxd.Dial(ctx, found.ID, port) }
	}
	d, err := coredevice.ConnectLockdown(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}
