package computer

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/lockdown"
	"github.com/swipt-automation/swipt/internal/device"
	"github.com/swipt-automation/swipt/internal/log"
	"github.com/swipt-automation/swipt/internal/usbmuxd"
)

// RelayVariable, set to 1, keeps a device on Wi-Fi behind usbmuxd's relay.
const RelayVariable = "SWIPT_WIFI_RELAY"

// SingleTunnelVariable, set to 1, keeps the display stream and screenshots in
// the tunnel of every other request instead of a second one (see
// coredevice.Device.Bulk).
const SingleTunnelVariable = "SWIPT_SINGLE_TUNNEL"

const (
	// A direct connection answered lockdown and opened the tunnel in
	// 0.5-0.6 s, while an idle phone answered pings in up to 128 ms
	// (iPhone18,2, iOS 27.0.1 24A446 on Wi-Fi).
	directDialTimeout = 3 * time.Second
	directPatience    = 8 * time.Second
	// relayPatience is how long a connection through usbmuxd may take to open. It is Apple's
	// to keep up and slower over Wi-Fi, but one that hangs must not stop the next attempt.
	relayPatience = 45 * time.Second
	// After a direct connection to an address fails, connections go through
	// the relay for this long before trying that address again.
	directRetry = 2 * time.Minute
)

// usbmuxd notices a device that left the network; a direct connection learns
// of it from keepalives, here within about 15 s of silence.
var directKeepAlive = net.KeepAliveConfig{Enable: true, Idle: 5 * time.Second, Interval: 2 * time.Second, Count: 5}

// router connects to a device listed by usbmuxd. A Network device is reached
// straight at the address usbmuxd lists, with usbmuxd's pair record, instead
// of through Apple Mobile Device Service's relay: a round trip took 11-13 ms
// that way instead of 20-25 ms, and a screenshot 2.1-3.1 s instead of
// 2.7-4.8 s (iPhone18,2, iOS 27.0.1 24A446 on Wi-Fi). It falls back to the
// relay when that fails, and moves to a new address when usbmuxd lists one.
// While usbmuxd does not list the device, whose pair record it still reads,
// it is reached at the address it answered at last, the ones Bonjour finds
// for it, and the ones that answer lockdown in the network it was in, which
// the pair record tells from another device's; the address reached also
// serves the next start. A direct connection answers the device's heartbeat
// itself (lockdown.HeartbeatService) unless another program does, as usbmuxd
// does only while it lists the device. A device connected by USB has the address usbmuxd
// lists for it on the network remembered, for when the cable is out.
type router struct {
	udid   string
	name   string
	relay  bool
	bulk   bool
	logger log.ContextLogger
	known  *knownDevices

	list       func(ctx context.Context) ([]usbmuxd.Device, error)
	pairRecord func(ctx context.Context, udid string) (*lockdown.PairRecord, error)
	open       func(ctx context.Context, options coredevice.LockdownOptions) (*coredevice.Device, error)
	dialDirect func(ctx context.Context, address netip.AddrPort) (net.Conn, error)
	dialRelay  func(id uint64) lockdown.Dialer
	lookup     func(ctx context.Context, mac string) ([]netip.Addr, bool, error)
	scan       func(ctx context.Context, last netip.Addr) []netip.Addr
	now        func() time.Time
	// shared leaves the heartbeat to a server that runs beside a test.
	shared bool

	access   sync.Mutex
	address  netip.Addr
	failed   netip.Addr
	failedAt time.Time
	// last is the last direct connection, whose end tells how the next is made.
	last *coredevice.Device
	// scannedAt is when the network the device was in was last asked for it.
	scannedAt time.Time
}

// dialLogger is where dialDirect reports a connection it could not tune.
var dialLogger atomic.Pointer[log.ContextLogger]

func newRouter(udid, name string, relay bool, known *knownDevices, logger log.ContextLogger) *router {
	dialLogger.Store(&logger)
	r := &router{
		udid:       udid,
		name:       name,
		relay:      relay,
		bulk:       !relayForced(false, os.Getenv(SingleTunnelVariable)),
		logger:     logger,
		known:      known,
		list:       usbmuxd.ListDevices,
		pairRecord: readPairRecord,
		open:       coredevice.ConnectLockdown,
		dialDirect: dialDirect,
		dialRelay:  dialer,
		lookup:     lookupBonjour,
		scan:       scanNear,
		now:        time.Now,
	}
	if device, found := known.find(udid); found {
		r.address = device.address()
	}
	return r
}

func dialDirect(ctx context.Context, address netip.AddrPort) (net.Conn, error) {
	dialer := net.Dialer{Timeout: directDialTimeout, KeepAliveConfig: directKeepAlive}
	conn, err := dialer.DialContext(ctx, "tcp", address.String())
	if err == nil {
		if ackErr := acknowledgeEach(conn); ackErr != nil {
			if logger := dialLogger.Load(); logger != nil {
				(*logger).Warn("the connection to ", address, " keeps delaying acknowledgements: ", ackErr)
			}
		}
	}
	return conn, err
}

func readPairRecord(ctx context.Context, udid string) (*lockdown.PairRecord, error) {
	data, err := usbmuxd.ReadPairRecord(ctx, udid)
	if err != nil {
		return nil, E.Cause(err, "read the pair record")
	}
	record, err := lockdown.ParsePairRecord(data)
	if err != nil {
		return nil, err
	}
	record.UDID = udid
	return record, nil
}

func (r *router) find(ctx context.Context) (usbmuxd.Device, error) {
	found, _, err := r.findBoth(ctx)
	return found, err
}

// findBoth answers the device as usbmuxd lists it, by USB when it lists it
// both ways, and the address it lists for it on the network, if any.
func (r *router) findBoth(ctx context.Context) (found usbmuxd.Device, network netip.Addr, err error) {
	devices, err := r.list(ctx)
	if err != nil {
		return usbmuxd.Device{}, netip.Addr{}, err
	}
	found = common.Find(preferUSB(devices), func(it usbmuxd.Device) bool { return it.UDID == r.udid })
	network = common.Find(devices, func(it usbmuxd.Device) bool {
		return it.UDID == r.udid && it.Connection != connectionUSB && it.Address.IsValid()
	}).Address
	return found, network, nil
}

var errNotConnected = E.New("the device is not connected to ", thisComputer)

func (r *router) connect(ctx context.Context) (*coredevice.Device, error) {
	found, network, err := r.findBoth(ctx)
	if err != nil {
		return nil, err
	}
	listed := found.ID != 0
	if !listed && r.relay {
		return nil, &device.Error{Problem: device.ProblemNoTunnel, Err: errNotConnected}
	}
	record, err := r.pairRecord(ctx, r.udid)
	if err != nil {
		if !listed {
			return nil, &device.Error{Problem: device.ProblemNoTunnel, Err: E.Cause(err, errNotConnected)}
		}
		return nil, err
	}
	// Bonjour is asked alongside the address known, for an unlisted device.
	var bonjour func() ([]netip.Addr, error)
	if !listed {
		bonjour = r.lookupAhead(ctx, record.WiFiMACAddress)
	}
	var failures []error
	tried := make(map[netip.Addr]bool)
	direct := func(address netip.Addr) *coredevice.Device {
		tried[address] = true
		connected, err := r.connectDirect(ctx, address, record, listed)
		if err == nil {
			r.reached(address)
			return connected
		}
		// It is the device all the same, which the next attempt finds here at once: only a
		// connection told where it was, so one that kept failing went on waiting for the
		// address of before, and came by this one every scanEvery.
		itself := errors.Is(err, coredevice.ErrTunnelRefused)
		r.access.Lock()
		r.failed, r.failedAt = address, r.now()
		if itself {
			r.address = address
		}
		r.access.Unlock()
		if itself {
			r.remember(knownDevice{UDID: r.udid, Name: r.name, Address: address.String()})
		}
		failures = append(failures, E.Cause(err, "connect to the device at ", address))
		return nil
	}
	if address := r.directAddress(found); address.IsValid() {
		if connected := direct(address); connected != nil {
			return connected, nil
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if bonjour != nil {
		addresses, err := bonjour()
		if err != nil {
			failures = append(failures, E.Cause(err, "find the device by Bonjour"))
		}
		for _, address := range addresses {
			if tried[address] {
				continue
			}
			r.logger.Info("Bonjour found a device at ", address)
			if connected := direct(address); connected != nil {
				return connected, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
	}
	if !listed {
		for _, address := range r.scanNear(ctx) {
			if tried[address] {
				continue
			}
			r.logger.Info("a device answers lockdown at ", address, ", in the network the device was in")
			if connected := direct(address); connected != nil {
				return connected, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		failures = append([]error{E.New(errNotConnected, ", and usbmuxd does not list it")}, failures...)
		return nil, &device.Error{Problem: device.ProblemNoTunnel, Err: E.Errors(failures...)}
	}
	if len(failures) > 0 {
		r.logger.Info(E.Errors(failures...), "; connecting through usbmuxd instead")
	}
	r.logger.Debug("connecting through ", found.Connection, " as usbmuxd device ", found.ID)
	opening, opened := context.WithTimeout(ctx, relayPatience)
	connected, err := r.open(opening, coredevice.LockdownOptions{Record: record, Dial: r.dialRelay(found.ID), Logger: r.logger, Bulk: r.bulk})
	opened()
	if err != nil && ctx.Err() == nil && errors.Is(opening.Err(), context.DeadlineExceeded) {
		err = E.Cause(err, "no connection through usbmuxd within ", relayPatience)
	}
	if err == nil {
		known := knownDevice{UDID: r.udid, Name: r.name, Connected: r.now()}
		// Connected by USB, the device is listed on the network too when it is on
		// one: that address is where it answers once the cable is out, whether
		// usbmuxd goes on listing it or not.
		if found.Connection == connectionUSB && network.IsValid() {
			known.Address = network.String()
			r.access.Lock()
			r.address = network
			r.access.Unlock()
		}
		r.remember(known)
	}
	return connected, err
}

func (r *router) lookupAhead(ctx context.Context, mac string) func() ([]netip.Addr, error) {
	done := make(chan struct{})
	var addresses []netip.Addr
	var err error
	go func() {
		defer close(done)
		addresses, _, err = r.lookup(ctx, mac)
	}()
	return func() ([]netip.Addr, error) {
		<-done
		return addresses, err
	}
}

// scanNear asks the network the device answered in last who listens for
// lockdown (scanNear), at most every scanEvery.
func (r *router) scanNear(ctx context.Context) []netip.Addr {
	if r.scan == nil {
		return nil
	}
	r.access.Lock()
	last := r.address
	due := last.IsValid() && (r.scannedAt.IsZero() || r.now().Sub(r.scannedAt) >= scanEvery)
	if due {
		r.scannedAt = r.now()
	}
	r.access.Unlock()
	if !due || r.known.elsewhere(r.udid, last) {
		return nil
	}
	return r.scan(ctx, last)
}

func (r *router) reached(address netip.Addr) {
	r.access.Lock()
	r.address = address
	r.access.Unlock()
	r.remember(knownDevice{UDID: r.udid, Name: r.name, Address: address.String(), Connected: r.now()})
}

func (r *router) remember(device knownDevice) {
	if err := r.known.remember(device); err != nil {
		r.logger.Debug("remember the device: ", err)
	}
}

// directAddress is where to reach the device straight away, if anywhere: the
// address usbmuxd lists for it on the network, unless a connection there
// failed lately, or, while usbmuxd lists it on neither USB nor the network,
// the address it answered at last.
func (r *router) directAddress(found usbmuxd.Device) netip.Addr {
	if r.relay || found.Connection == connectionUSB {
		return netip.Addr{}
	}
	r.access.Lock()
	defer r.access.Unlock()
	switch {
	case found.Address.IsValid():
		r.address = found.Address
	case found.ID != 0:
		return netip.Addr{}
	default:
		return r.address
	}
	if r.address == r.failed && r.now().Sub(r.failedAt) < directRetry {
		return netip.Addr{}
	}
	return r.address
}

func (r *router) connectDirect(ctx context.Context, address netip.Addr, record *lockdown.PairRecord, listed bool) (*coredevice.Device, error) {
	r.logger.Debug("connecting straight to ", address)
	ctx, cancel := context.WithTimeout(ctx, directPatience)
	defer cancel()
	dial := func(ctx context.Context, port uint16) (net.Conn, error) {
		return r.dialDirect(ctx, netip.AddrPortFrom(address, port))
	}
	connected, err := r.open(ctx, coredevice.LockdownOptions{Record: record, Dial: dial, Logger: r.logger, Bulk: r.bulk, Heartbeat: r.heartbeat(listed)})
	if err == nil {
		r.access.Lock()
		r.last = connected
		r.access.Unlock()
	}
	if err != nil && errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		err = E.Cause(err, "no answer within ", directPatience)
	}
	return connected, err
}

// heartbeat is whose heartbeat a direct connection goes by. usbmuxd holds one for a device it
// lists, and a program that took the last connection's place holds one too: replacing theirs
// would end what they have open, and they ours in turn.
func (r *router) heartbeat(listed bool) coredevice.HeartbeatMode {
	r.access.Lock()
	last := r.last
	r.access.Unlock()
	if r.shared || listed || last != nil && errors.Is(last.Err(), coredevice.ErrHeartbeatEnded) && errors.Is(last.Err(), io.EOF) {
		return coredevice.HeartbeatIfRefused
	}
	return coredevice.HeartbeatFirst
}

// moved reports whether a new connection would reach the device another way
// than the direct one to remote: by USB, or at another address.
func (r *router) moved(ctx context.Context, remote netip.AddrPort) bool {
	if !remote.IsValid() || remote.Addr().Unmap().IsLoopback() || r.relay {
		return false
	}
	found, err := r.find(ctx)
	if err != nil || found.ID == 0 {
		return false
	}
	if found.Connection == connectionUSB {
		r.logger.Info("the device is connected by USB now")
		return true
	}
	if found.Address.IsValid() && found.Address.WithZone("") != remote.Addr().Unmap().WithZone("") {
		r.logger.Info("the device moved from ", remote.Addr(), " to ", found.Address)
		return true
	}
	return false
}

func relayForced(option bool, value string) bool {
	if option {
		return true
	}
	forced, _ := strconv.ParseBool(value)
	return forced
}
