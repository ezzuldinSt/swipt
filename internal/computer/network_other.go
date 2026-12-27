//go:build !windows

package computer

import "net/netip"

// networkOf names no network here, which knownDevices.elsewhere takes for the same one.
func networkOf(netip.Addr) string {
	return ""
}
