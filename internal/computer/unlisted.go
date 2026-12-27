package computer

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/lockdown"
	"github.com/swipt-automation/swipt/internal/log"
)

// chooseReachable chooses the device as chooseDevice does or, when usbmuxd
// lists none that fits, a device on Wi-Fi this computer reached before, or
// the one given by UDID, that answers at the address it had, at one Bonjour
// finds for it, or at one in the network it was in (reachUnlisted). A forced
// relay needs usbmuxd's listing.
func chooseReachable(ctx context.Context, given string, known *knownDevices, relay bool, logger log.ContextLogger) (pairedDevice, error) {
	paired, err := chooseDevice(ctx, given)
	if err == nil {
		if rememberErr := known.remember(knownDevice{UDID: paired.UDID, Name: paired.Name, Connected: time.Now()}); rememberErr != nil {
			logger.Debug("remember the device: ", rememberErr)
		}
		return paired, nil
	}
	if relay || !errors.Is(err, ErrDeviceNotListed) {
		return paired, err
	}
	for _, candidate := range unlistedCandidates(given, known.all()) {
		reached, reachErr := reachUnlisted(ctx, candidate, known, reachDirectly)
		if reachErr == nil {
			logger.Info("usbmuxd does not list ", reached.Name, " (", reached.UDID, "), which answers on the network")
			return reached, nil
		}
		if ctx.Err() != nil {
			return pairedDevice{}, ctx.Err()
		}
		logger.Info("usbmuxd does not list ", candidate.UDID, ", and it does not answer on the network: ", reachErr)
	}
	return pairedDevice{}, err
}

var udidPattern = regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{16}$|^[0-9A-Fa-f]{40}$`)

// unlistedCandidates are the devices given names, by UDID or name, among
// those reached before, or by its UDID alone; with none given, the only one
// reached before.
func unlistedCandidates(given string, known []knownDevice) []knownDevice {
	if given == "" {
		if len(known) == 1 {
			return known
		}
		return nil
	}
	var out []knownDevice
	for _, device := range known {
		if strings.EqualFold(device.UDID, given) || device.Name != "" && (strings.EqualFold(device.Name, given) || strings.EqualFold(label(device.Name), label(given))) {
			out = append(out, device)
		}
	}
	if len(out) == 0 && udidPattern.MatchString(given) {
		out = append(out, knownDevice{UDID: given})
	}
	return out
}

// unlistedReach is how a device usbmuxd does not list is looked for.
type unlistedReach struct {
	record func(ctx context.Context, udid string) (*lockdown.PairRecord, error)
	// name reads the name of the device that answers lockdown at an address.
	name func(ctx context.Context, address netip.Addr) (string, error)
	// lookup finds the device by Bonjour (lookupBonjour), and scan in the
	// network it answered in last (scanNear).
	lookup func(ctx context.Context, mac string) (addresses []netip.Addr, named bool, err error)
	scan   func(ctx context.Context, last netip.Addr) []netip.Addr
	now    func() time.Time
}

var reachDirectly = unlistedReach{record: readPairRecord, name: nameAt, lookup: lookupBonjour, scan: scanNear, now: time.Now}

func nameAt(ctx context.Context, address netip.Addr) (string, error) {
	asking, cancel := context.WithTimeout(ctx, directPatience)
	defer cancel()
	dial := func(ctx context.Context, port uint16) (net.Conn, error) {
		return dialDirect(ctx, netip.AddrPortFrom(address, port))
	}
	value, err := lockdown.GetValue(asking, dial, "DeviceName")
	if err != nil {
		return "", err
	}
	name, _ := value.(string)
	return name, nil
}

// reachUnlisted reads a device's pair record, which usbmuxd answers for a
// device it does not list, and its name over lockdown at the address it had,
// the ones Bonjour finds for it, or the ones that answer lockdown in the
// network it was in. The address it answers at is then remembered.
//
// Before a session, lockdown tells a device's name over Wi-Fi and refuses its
// identifier (GetProhibited for UniqueDeviceID, iPhone18,2, iOS 27.0.1), so
// an address that may be another device's counts only when the device there
// bears the name this one had. The session, made with the pair record when
// the device is connected to, is what proves it.
func reachUnlisted(ctx context.Context, candidate knownDevice, known *knownDevices, reach unlistedReach) (pairedDevice, error) {
	record, err := reach.record(ctx, candidate.UDID)
	if err != nil {
		return pairedDevice{}, err
	}
	var failures []error
	tried := make(map[netip.Addr]bool)
	try := func(address netip.Addr, itsOwn bool) (pairedDevice, bool) {
		if tried[address] {
			return pairedDevice{}, false
		}
		tried[address] = true
		name, err := reach.name(ctx, address)
		if err != nil {
			failures = append(failures, E.Cause(err, address))
			return pairedDevice{}, false
		}
		if !itsOwn && name != candidate.Name {
			failures = append(failures, E.New(address, " is another device, ", strconv.Quote(name)))
			return pairedDevice{}, false
		}
		if name == "" {
			name = candidate.Name
		}
		_ = known.remember(knownDevice{UDID: candidate.UDID, Name: name, Address: address.String(), Connected: reach.now()})
		return pairedDevice{UDID: candidate.UDID, Name: name}, true
	}
	// The address it had may have gone to another device since.
	last := candidate.address()
	if last.IsValid() {
		if reached, ok := try(last, candidate.Name == ""); ok {
			return reached, nil
		}
	}
	addresses, named, err := reach.lookup(ctx, record.WiFiMACAddress)
	if err != nil {
		failures = append(failures, err)
	}
	for _, address := range addresses {
		if !named && candidate.Name == "" {
			break
		}
		if reached, ok := try(address, named); ok {
			return reached, nil
		}
	}
	if candidate.Name != "" && reach.scan != nil && reach.now().Sub(candidate.Scanned) >= scanEvery && !known.elsewhere(candidate.UDID, last) {
		_ = known.remember(knownDevice{UDID: candidate.UDID, Scanned: reach.now()})
		for _, address := range reach.scan(ctx, last) {
			if reached, ok := try(address, false); ok {
				return reached, nil
			}
		}
	}
	return pairedDevice{}, E.Errors(failures...)
}
