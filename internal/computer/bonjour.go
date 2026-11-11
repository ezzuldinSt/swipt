package computer

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/dnssd"
)

// An iPhone on Wi-Fi advertises _apple-mobdev2._tcp as
// "a2:b4:c6:d8:e0:f2@fe80::a0b4:c6ff:fed8:e0f2-supportsRP-26", its Wi-Fi MAC
// address first, the one its usbmuxd pair record holds as WiFiMACAddress.
// Windows answered the browse in 4 ms and the resolve in 105 ms, with an IPv4
// address that answered lockdown and a link-local IPv6 one that did not
// (iPhone18,2, iOS 27.0.1 24A446 as a hotspot).
//
// The address in the name is the one the phone uses on the network it is on,
// which differs from network to network when it keeps a private one for
// each, while the pair record keeps the address of the network it was paired
// on: the record held a2:b4:c6:d8:e0:f2 while lockdown told a2:b4:c6:d8:e0:f4
// on another network (the same phone). An instance the record's address does
// not name may therefore be the device still.
const (
	mobileDeviceService = "_apple-mobdev2._tcp.local"
	bonjourPatience     = 3 * time.Second
	// bonjourOthers is how many instances that the pair record's address does
	// not name are resolved, each of which costs a connection to tell apart.
	bonjourOthers = 6
)

// lookupBonjour finds where the device may answer, by Bonjour (bonjourCandidates).
func lookupBonjour(ctx context.Context, mac string) ([]netip.Addr, bool, error) {
	return bonjourCandidates(ctx, mac, dnssd.Browse, dnssd.Resolve)
}

// bonjourCandidates answers the address of the _apple-mobdev2._tcp instance a
// Wi-Fi MAC address names, which is the device's: named then holds. When no
// instance bears that name it answers the addresses of the instances there
// are, the device among them or not, which the pair record tells apart.
func bonjourCandidates(ctx context.Context, mac string,
	browse func(ctx context.Context, service string, found func(name string)) error,
	resolve func(ctx context.Context, name string) (dnssd.Instance, error),
) (addresses []netip.Addr, named bool, err error) {
	browsing, cancel := context.WithTimeout(ctx, bonjourPatience)
	defer cancel()
	prefix := strings.ToLower(mac) + "@"
	var instance string
	var others []string
	err = browse(browsing, mobileDeviceService, func(found string) {
		switch {
		case instance != "":
		case mac != "" && strings.HasPrefix(strings.ToLower(found), prefix):
			instance = found
			cancel()
		case !slices.Contains(others, found) && len(others) < bonjourOthers:
			others = append(others, found)
		}
	})
	if err != nil {
		return nil, false, err
	}
	names := others
	if instance != "" {
		names, named = []string{instance}, true
	}
	if len(names) == 0 {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, false, E.New("no ", mobileDeviceService, " instance answered within ", bonjourPatience,
			": no iPhone or iPad announces itself on this computer's networks, as when the device sleeps, is on another network, or behind an access point that passes no Bonjour")
	}
	var failures []error
	for _, name := range names {
		resolving, cancelResolve := context.WithTimeout(ctx, bonjourPatience)
		instance, err := resolve(resolving, name)
		cancelResolve()
		if err != nil {
			failures = append(failures, E.Cause(err, "resolve ", name))
			continue
		}
		address := preferredAddress(instance.Addresses)
		if !address.IsValid() {
			failures = append(failures, E.New(name, " resolved to no address"))
			continue
		}
		if !slices.Contains(addresses, address) {
			addresses = append(addresses, address)
		}
	}
	if len(addresses) == 0 {
		return nil, false, E.Errors(failures...)
	}
	return addresses, named, nil
}

// preferredAddress takes IPv4 before IPv6, and a link-local IPv6 address last.
func preferredAddress(addresses []netip.Addr) netip.Addr {
	rank := func(address netip.Addr) int {
		switch {
		case address.Unmap().Is4():
			return 0
		case !address.IsLinkLocalUnicast():
			return 1
		}
		return 2
	}
	var best netip.Addr
	for _, address := range addresses {
		if !address.IsValid() || address.IsUnspecified() || address.IsLoopback() {
			continue
		}
		if !best.IsValid() || rank(address) < rank(best) {
			best = address.Unmap()
		}
	}
	return best
}
