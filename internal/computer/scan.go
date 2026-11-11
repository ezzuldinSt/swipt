package computer

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/swipt-automation/swipt/internal/coredevice/lockdown"
)

// A device on Wi-Fi is found by Bonjour, which usbmuxd relies on too. An
// access point that passes no multicast between its clients and the rest of
// the network, as a range extender that stands in for its clients with its
// own MAC address does, leaves the device answering at its address and found
// by nobody: an iPhone18,2 behind one answered pings and lockdown at
// 192.0.2.11 while no instance of any Bonjour service reached the computer
// and usbmuxd did not list it (iOS 27.0.1 24A446). Its address is all there
// is to go by then, and the lease that gave it changes.
//
// So the network the device answered in last is asked, address by address,
// who listens for lockdown, which an iPhone or iPad that shows itself on
// Wi-Fi does. The pair record tells the device from another that answers.
// Only that one network is asked, when this computer is on it, and seldom:
// other networks are other people's.
const (
	// scanEvery is how often the network is asked while the device is away.
	scanEvery = 2 * time.Minute
	// A device in reach accepts within tens of milliseconds; an address nobody
	// has takes the whole wait.
	scanDialTimeout = 500 * time.Millisecond
	scanParallel    = 64
	// scanBits is the size of the network asked: the 254 addresses around the
	// one the device had.
	scanBits = 24
	// scanFound bounds the answers taken, each of which costs a connection.
	scanFound = 8
)

// scanNear lists the addresses that listen for lockdown in the network the
// device answered in last, the last address first when it still does. It
// lists none when the device was not reached at a private IPv4 address or
// this computer is not on that network.
func scanNear(ctx context.Context, last netip.Addr) []netip.Addr {
	return scanNetwork(ctx, last, ownAddresses(), listensForLockdown)
}

func scanNetwork(ctx context.Context, last netip.Addr, own []netip.Addr, listens func(ctx context.Context, address netip.Addr) bool) []netip.Addr {
	last = last.Unmap().WithZone("")
	if !last.Is4() || !last.IsPrivate() {
		return nil
	}
	network := netip.PrefixFrom(last, scanBits).Masked()
	if !slices.ContainsFunc(own, network.Contains) {
		return nil
	}
	var access sync.Mutex
	var found []netip.Addr
	var group sync.WaitGroup
	slots := make(chan struct{}, scanParallel)
	base := network.Addr().As4()
	// The first and the last address of the network are nobody's.
	for host := 1; host < 1<<(32-scanBits)-1 && ctx.Err() == nil; host++ {
		address := netip.AddrFrom4([4]byte{base[0], base[1], base[2], byte(host)})
		if slices.Contains(own, address) {
			continue
		}
		slots <- struct{}{}
		group.Go(func() {
			defer func() { <-slots }()
			if listens(ctx, address) {
				access.Lock()
				found = append(found, address)
				access.Unlock()
			}
		})
	}
	group.Wait()
	slices.SortFunc(found, func(a, b netip.Addr) int {
		switch {
		case a == last:
			return -1
		case b == last:
			return 1
		}
		return a.Compare(b)
	})
	if len(found) > scanFound {
		found = found[:scanFound]
	}
	return found
}

func listensForLockdown(ctx context.Context, address netip.Addr) bool {
	dialer := net.Dialer{Timeout: scanDialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", netip.AddrPortFrom(address, lockdown.Port).String())
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// ownAddresses are this computer's addresses on its networks.
func ownAddresses() []netip.Addr {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var own []netip.Addr
	for _, address := range addresses {
		network, isNetwork := address.(*net.IPNet)
		if !isNetwork {
			continue
		}
		if parsed, ok := netip.AddrFromSlice(network.IP); ok && !parsed.IsLoopback() {
			own = append(own, parsed.Unmap())
		}
	}
	return own
}
