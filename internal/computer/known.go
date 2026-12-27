package computer

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// knownFile names, in the data directory, the devices this computer reached,
// with the address each answered at last, so that a device on Wi-Fi is
// reached again while usbmuxd does not list it: Apple Mobile Device Service
// stopped listing an iPhone18,2 on Wi-Fi for 30 and 45 minutes, while it
// answered pings and advertised _apple-mobdev2._tcp (iOS 27.0.1 24A446).
const knownFile = "devices.json"

type knownDevice struct {
	UDID      string    `json:"udid"`
	Name      string    `json:"name,omitempty"`
	Address   string    `json:"address,omitempty"`
	Connected time.Time `json:"connected"`
	// Scanned is when the network the device answered in was last asked for it
	// address by address (scanNear), which is done seldom.
	Scanned time.Time `json:"scanned,omitzero"`
	// Network names the network Address is in, by its router's hardware address
	// (networkOf); empty when that could not be told.
	Network string `json:"network,omitempty"`
}

func (d knownDevice) address() netip.Addr {
	address, _ := netip.ParseAddr(d.Address)
	return address
}

type knownDevices struct {
	path   string
	access sync.Mutex
	// network names the network of an address this computer is on (networkOf); nil names none.
	network func(address netip.Addr) string
}

// elsewhere tells whether this computer is on another network than the one the device was
// last at an address in. Networks number their addresses alike, 192.168.1.0/24 above all, so
// the address alone does not tell the home network from a café's, which is not to be asked
// address by address. A network that cannot be told apart counts as the same.
func (k *knownDevices) elsewhere(udid string, last netip.Addr) bool {
	if k == nil || k.network == nil || !last.IsValid() {
		return false
	}
	known, found := k.find(udid)
	if !found || known.Network == "" {
		return false
	}
	current := k.network(last)
	return current != "" && !strings.EqualFold(current, known.Network)
}

// newKnownDevices keeps the devices in directory; without one, it keeps none.
func newKnownDevices(directory string) *knownDevices {
	if directory == "" {
		return &knownDevices{}
	}
	return &knownDevices{path: filepath.Join(directory, knownFile), network: networkOf}
}

type knownFileContent struct {
	Devices []knownDevice `json:"devices"`
}

func (k *knownDevices) load() []knownDevice {
	if k == nil || k.path == "" {
		return nil
	}
	data, err := os.ReadFile(k.path)
	if err != nil {
		return nil
	}
	var content knownFileContent
	if json.Unmarshal(data, &content) != nil {
		return nil
	}
	return slices.DeleteFunc(content.Devices, func(it knownDevice) bool { return it.UDID == "" })
}

func (k *knownDevices) all() []knownDevice {
	if k == nil {
		return nil
	}
	k.access.Lock()
	defer k.access.Unlock()
	return k.load()
}

func (k *knownDevices) find(udid string) (knownDevice, bool) {
	for _, known := range k.all() {
		if strings.EqualFold(known.UDID, udid) {
			return known, true
		}
	}
	return knownDevice{}, false
}

// remember records a device reached now, keeping what was known before of
// what it brings none of.
func (k *knownDevices) remember(device knownDevice) error {
	if k == nil || k.path == "" || device.UDID == "" {
		return nil
	}
	if address := device.address(); address.IsValid() && device.Network == "" && k.network != nil {
		device.Network = k.network(address)
	}
	k.access.Lock()
	defer k.access.Unlock()
	devices := k.load()
	index := slices.IndexFunc(devices, func(it knownDevice) bool { return strings.EqualFold(it.UDID, device.UDID) })
	if index >= 0 {
		previous := devices[index]
		if device.Name == "" {
			device.Name = previous.Name
		}
		if device.Address == "" {
			device.Address, device.Network = previous.Address, previous.Network
		}
		if device.Connected.IsZero() {
			device.Connected = previous.Connected
		}
		if device.Scanned.IsZero() {
			device.Scanned = previous.Scanned
		}
		devices[index] = device
	} else {
		devices = append(devices, device)
	}
	data, err := json.MarshalIndent(knownFileContent{Devices: devices}, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(k.path), 0o755); err != nil {
		return err
	}
	temporary := k.path + ".tmp"
	if err = os.WriteFile(temporary, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err = os.Rename(temporary, k.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		os.Remove(temporary)
		return err
	}
	return nil
}
