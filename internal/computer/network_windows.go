package computer

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procSendARP = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("SendARP")

// networkLimit is how long the router may take to tell its hardware address, which is at hand
// for a network in use; a router that does not answer is asked for some seconds.
const networkLimit = time.Second

// networkOf names the network an IPv4 address is in, one this computer is on, by the hardware
// address of its router; it answers nothing when that cannot be told.
func networkOf(address netip.Addr) string {
	address = address.Unmap().WithZone("")
	if !address.Is4() {
		return ""
	}
	router := routerOf(address)
	if !router.IsValid() {
		return ""
	}
	found := make(chan string, 1)
	go func() { found <- hardwareAddress(router) }()
	select {
	case name := <-found:
		return name
	case <-time.After(networkLimit):
		return ""
	}
}

// routerOf finds the router of the adapter that has an address in the network of address.
func routerOf(address netip.Addr) netip.Addr {
	const flags = windows.GAA_FLAG_INCLUDE_GATEWAYS | windows.GAA_FLAG_SKIP_ANYCAST | windows.GAA_FLAG_SKIP_MULTICAST | windows.GAA_FLAG_SKIP_DNS_SERVER
	size := uint32(16 << 10)
	for range 4 {
		// Of words, so that the structures in it are aligned.
		buffer := make([]uint64, (size+7)/8)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buffer[0]))
		err := windows.GetAdaptersAddresses(windows.AF_INET, flags, 0, first, &size)
		if errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) {
			continue
		}
		if err != nil {
			return netip.Addr{}
		}
		network := netip.PrefixFrom(address, scanBits).Masked()
		for adapter := first; adapter != nil; adapter = adapter.Next {
			inside := false
			for unicast := adapter.FirstUnicastAddress; unicast != nil; unicast = unicast.Next {
				if own, ok := netip.AddrFromSlice(unicast.Address.IP()); ok && network.Contains(own.Unmap()) {
					inside = true
				}
			}
			if !inside {
				continue
			}
			for gateway := adapter.FirstGatewayAddress; gateway != nil; gateway = gateway.Next {
				if router, ok := netip.AddrFromSlice(gateway.Address.IP()); ok && router.Unmap().Is4() {
					return router.Unmap()
				}
			}
		}
		return netip.Addr{}
	}
	return netip.Addr{}
}

// hardwareAddress asks a neighbour on the network for its hardware address, which Windows
// answers from its cache when it has it.
func hardwareAddress(address netip.Addr) string {
	raw := address.As4()
	var hardware [8]byte
	length := uint32(len(hardware))
	result, _, _ := procSendARP.Call(uintptr(binary.LittleEndian.Uint32(raw[:])), 0, uintptr(unsafe.Pointer(&hardware[0])), uintptr(unsafe.Pointer(&length)))
	if result != 0 || length < 6 || int(length) > len(hardware) {
		return ""
	}
	return net.HardwareAddr(hardware[:length]).String()
}
