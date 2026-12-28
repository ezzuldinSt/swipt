package instruments

import (
	"context"
	"net"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/dtx"
)

// The services behind the gauges Xcode shows of a running app (iPhone18,2, iOS 27.0.1,
// 2026-12-28). None of them needs a debugger or an app signed for development.
const (
	systemMonitorService = "com.apple.instruments.server.services.sysmontap"
	graphicsService      = "com.apple.instruments.server.services.graphics.opengl"
	energyService        = "com.apple.xcode.debug-gauge-data-providers.Energy"
	networkService       = "com.apple.xcode.debug-gauge-data-providers.NetworkStatistics"

	systemMonitorChannel = 1
	graphicsChannel      = 2
	energyChannel        = 3
	networkChannel       = 4

	// gaugesKept is how many readings wait for a slow reader before the oldest is dropped.
	gaugesKept = 16
	// gaugeAnswer bounds how long one of the services may take to answer.
	gaugeAnswer = 10 * time.Second
)

// Reading is what the gauges show of a process at a moment.
type Reading struct {
	At time.Time `json:"at"`
	// CPU is the processor time used, in percent of one core: two busy cores are 200.
	CPU float64 `json:"cpu"`
	// Memory is the footprint the system counts against the app's limit, in bytes.
	Memory  uint64 `json:"memory"`
	Threads uint64 `json:"threads"`
	// DiskRead, DiskWritten, Received and Sent are bytes since the process started, or for
	// the network since the gauges did.
	DiskRead    uint64 `json:"diskRead"`
	DiskWritten uint64 `json:"diskWritten"`
	Received    uint64 `json:"received"`
	Sent        uint64 `json:"sent"`
	// Energy is the system's estimate of the energy used, without a unit, and what it is
	// made of.
	Energy Energy `json:"energy"`
	// GPU is how busy the graphics processor is in percent, and Frames how many the screen
	// was drawn in a second: both of everything on the device, not of the process alone.
	GPU    float64 `json:"gpu"`
	Frames float64 `json:"frames"`
	// Cores are the processor cores of the device.
	Cores uint64 `json:"cores"`
}

// Energy is the system's estimate of what a process costs the battery.
type Energy struct {
	Total    float64 `json:"total"`
	CPU      float64 `json:"cpu"`
	GPU      float64 `json:"gpu"`
	Network  float64 `json:"network"`
	Location float64 `json:"location"`
	Display  float64 `json:"display"`
	State    float64 `json:"state"`
	// Thermal is the device's thermal state: 0 nominal, 1 fair, 2 serious, 3 critical.
	Thermal float64 `json:"thermal"`
}

// processAttributes are what the system monitor tells of each process, in this order.
var processAttributes = []string{"pid", "cpuUsage", "physFootprint", "threadCount", "diskBytesRead", "diskBytesWritten"}

// Gauges reads what a process uses, once each interval, until it is closed.
type Gauges struct {
	conn     *dtx.Conn
	pid      uint64
	readings chan Reading
	sampled  chan struct{}
	cancel   context.CancelFunc

	access  sync.Mutex
	current Reading
	met     bool
}

// DialGauges starts the gauges for a process. ctx bounds the start, and owner their life.
func DialGauges(ctx, owner context.Context, device *coredevice.Device, pid uint64, interval time.Duration) (*Gauges, error) {
	conn, err := device.DialService(ctx, serviceName)
	if err != nil {
		return nil, E.Cause(err, "instruments: connect")
	}
	return newGauges(ctx, owner, conn, pid, interval)
}

func newGauges(ctx, owner context.Context, conn net.Conn, pid uint64, interval time.Duration) (*Gauges, error) {
	owner, cancel := context.WithCancel(owner)
	g := &Gauges{pid: pid, readings: make(chan Reading, gaugesKept), sampled: make(chan struct{}, 1), cancel: cancel}
	var err error
	if g.conn, err = dtx.NewConn(owner, conn, g.receive); err != nil {
		cancel()
		conn.Close()
		return nil, E.Cause(err, "instruments: initialize DTX")
	}
	if err = g.start(ctx, interval); err != nil {
		g.Close()
		return nil, err
	}
	go g.gather(owner)
	return g, nil
}

func (g *Gauges) start(ctx context.Context, interval time.Duration) error {
	err := g.conn.Notify(ctx, 0, "_notifyOfPublishedCapabilities:", map[string]any{
		"com.apple.private.DTXBlockCompression": int64(0), "com.apple.private.DTXConnection": int64(1),
	})
	if err != nil {
		return E.Cause(err, "instruments: announce capabilities")
	}
	for _, channel := range []struct {
		code int32
		name string
	}{{systemMonitorChannel, systemMonitorService}, {graphicsChannel, graphicsService}, {energyChannel, energyService}, {networkChannel, networkService}} {
		if _, err = g.conn.Invoke(ctx, 0, "_requestChannelWithCode:identifier:", dtx.Int32(channel.code), channel.name); err != nil {
			return E.Cause(err, "instruments: open ", channel.name)
		}
	}
	if _, err = g.conn.Invoke(ctx, systemMonitorChannel, "setConfig:", map[string]any{
		"ur": interval.Milliseconds(), "bm": int64(0), "procAttrs": processAttributes, "sysAttrs": []string{"physMemSize"},
		"cpuUsage": true, "physFootprint": true, "sampleInterval": interval.Nanoseconds(),
	}); err != nil {
		return E.Cause(err, "instruments: configure the system monitor")
	}
	if _, err = g.conn.Invoke(ctx, systemMonitorChannel, "start"); err != nil {
		return E.Cause(err, "instruments: start the system monitor")
	}
	for _, channel := range []int32{energyChannel, networkChannel} {
		if err = g.conn.Notify(ctx, channel, "startSamplingForPIDs:", []int64{int64(g.pid)}); err != nil {
			return E.Cause(err, "instruments: start a gauge")
		}
	}
	if _, err = g.conn.Invoke(ctx, graphicsChannel, "startSamplingAtTimeInterval:", 0.0); err != nil {
		return E.Cause(err, "instruments: start the graphics gauge")
	}
	return nil
}

// receive takes what the system monitor and the graphics service send by themselves.
func (g *Gauges) receive(event dtx.Event) (any, bool) {
	g.access.Lock()
	defer g.access.Unlock()
	switch payload := event.Payload.(type) {
	case map[string]any:
		if frames, isGraphics := number(payload["CoreAnimationFramesPerSecond"]); isGraphics {
			g.current.Frames = frames
			g.current.GPU, _ = number(payload["Device Utilization %"])
		}
	case []any:
		for _, sample := range payload {
			fields, _ := sample.(map[string]any)
			if cores, ok := number(fields["CPUCount"]); ok {
				g.current.Cores = uint64(cores)
			}
			processes, _ := fields["Processes"].(map[any]any)
			if processes == nil {
				continue
			}
			// A process that did as before is left out.
			for _, key := range []any{g.pid, int64(g.pid)} {
				if values, ok := processes[key].([]any); ok && len(values) == len(processAttributes) {
					g.take(values)
				}
			}
			if g.met {
				g.current.At = time.Now()
				select {
				case g.sampled <- struct{}{}:
				default:
				}
			}
		}
	}
	return nil, true
}

func (g *Gauges) take(values []any) {
	g.met = true
	// The first sample has nothing to compare the processor time with.
	g.current.CPU, _ = number(values[1])
	for index, into := range map[int]*uint64{2: &g.current.Memory, 3: &g.current.Threads, 4: &g.current.DiskRead, 5: &g.current.DiskWritten} {
		if value, ok := number(values[index]); ok {
			*into = uint64(value)
		}
	}
}

// gather asks the gauges that only answer after each sample of the system monitor.
func (g *Gauges) gather(ctx context.Context) {
	defer close(g.readings)
	first := true
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.conn.Done():
			return
		case <-g.sampled:
		}
		energy, err := g.ask(ctx, energyChannel)
		if err != nil {
			return
		}
		network, err := g.ask(ctx, networkChannel)
		if err != nil {
			return
		}
		g.access.Lock()
		if energy != nil {
			for name, into := range map[string]*float64{
				"energy.cost": &g.current.Energy.Total, "energy.cpu.cost": &g.current.Energy.CPU, "energy.gpu.cost": &g.current.Energy.GPU,
				"energy.networking.cost": &g.current.Energy.Network, "energy.location.cost": &g.current.Energy.Location,
				"energy.display.cost": &g.current.Energy.Display, "energy.appstate.cost": &g.current.Energy.State, "energy.thermalstate.cost": &g.current.Energy.Thermal,
			} {
				*into, _ = number(energy[name])
			}
		}
		if network != nil {
			received, _ := number(network["net.rx.bytes"])
			sent, _ := number(network["net.tx.bytes"])
			g.current.Received, g.current.Sent = uint64(received), uint64(sent)
		}
		reading := g.current
		g.access.Unlock()
		if first {
			first = false
			continue
		}
		for sent := false; !sent; {
			select {
			case g.readings <- reading:
				sent = true
			default:
				select {
				case <-g.readings:
				default:
				}
			}
		}
	}
}

// ask reads a gauge of Xcode's: what it tells of the process, or nil when it has nothing yet.
func (g *Gauges) ask(ctx context.Context, channel int32) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, gaugeAnswer)
	defer cancel()
	value, err := g.conn.Invoke(ctx, channel, "sampleAttributes:forPIDs:", map[string]any{}, []int64{int64(g.pid)})
	if err != nil {
		return nil, err
	}
	processes, _ := value.(map[any]any)
	for _, key := range []any{g.pid, int64(g.pid)} {
		if fields, ok := processes[key].(map[string]any); ok {
			return fields, nil
		}
	}
	return nil, nil
}

// Readings are the gauges' readings as they come; the channel is closed when they end.
func (g *Gauges) Readings() <-chan Reading {
	return g.readings
}

func (g *Gauges) Err() error {
	return g.conn.Err()
}

func (g *Gauges) Close() error {
	g.cancel()
	return g.conn.Close()
}

// number reads a number of an archive, whichever way it was written.
func number(value any) (float64, bool) {
	switch value := value.(type) {
	case float64:
		return value, true
	case float32:
		return float64(value), true
	case int64:
		return float64(value), true
	case uint64:
		return float64(value), true
	}
	return 0, false
}
