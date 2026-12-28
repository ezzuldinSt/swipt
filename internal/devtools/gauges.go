package devtools

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/instruments"
)

// The gauges tell what an app uses as it runs, as the ones in Xcode's debug navigator do:
// processor, memory, energy, disk, network, and the device's graphics. The device measures
// them beside the app, which is neither stopped nor slowed, with or without a debugger.

const (
	gaugeInterval = time.Second
	// gaugesKept is how many readings are kept of a run: half an hour.
	gaugesKept = 1800
	// gaugesUnread is how long the gauges go on when nobody reads them.
	gaugesUnread = 2 * time.Minute
	// gaugesStart bounds how long the device may take to start them.
	gaugesStart = 20 * time.Second
)

// Reading is what the gauges show at a moment.
type Reading = instruments.Reading

// gauges are the readings of a run.
type gauges struct {
	access   sync.Mutex
	readings []Reading
	// source is what reads them now, or nil, and read when somebody last did.
	source *instruments.Gauges
	read   time.Time
	// changed is closed at the next reading, or at the end.
	changed chan struct{}
	failure error
}

// Gauges answers the readings of the run after a moment, waiting for one when there is none
// yet. The first call starts the gauges, which end when nobody has asked for a while.
func (r *Run) Gauges(ctx context.Context, since time.Time, wait time.Duration) ([]Reading, error) {
	deadline := time.Now().Add(wait)
	for {
		if err := r.startGauges(ctx); err != nil {
			return nil, err
		}
		g := &r.gauges
		g.access.Lock()
		g.read = time.Now()
		from, _ := slices.BinarySearchFunc(g.readings, since, func(reading Reading, since time.Time) int {
			if reading.At.After(since) {
				return 1
			}
			return -1
		})
		readings, changed, failure, running := slices.Clone(g.readings[from:]), g.changed, g.failure, g.source != nil
		g.access.Unlock()
		if len(readings) > 0 || time.Now().After(deadline) {
			return readings, nil
		}
		if !running {
			if failure == nil {
				failure = E.New("the process of run ", r.ID, " has ended")
			}
			return nil, failure
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		case <-time.After(time.Until(deadline)):
		}
	}
}

func (r *Run) startGauges(ctx context.Context) error {
	g := &r.gauges
	g.access.Lock()
	defer g.access.Unlock()
	if g.source != nil || r.Ended() {
		return nil
	}
	if r.PID == 0 {
		return E.New("run ", r.ID, " has no process yet")
	}
	ctx, cancel := context.WithTimeout(ctx, gaugesStart)
	defer cancel()
	source, err := instruments.DialGauges(ctx, r.ctx, r.device, r.PID, gaugeInterval)
	if err != nil {
		return E.Cause(err, "read the gauges")
	}
	g.source, g.read, g.changed, g.failure = source, time.Now(), make(chan struct{}), nil
	go g.follow(source)
	return nil
}

func (g *gauges) follow(source *instruments.Gauges) {
	defer source.Close()
	for reading := range source.Readings() {
		g.access.Lock()
		g.readings = append(g.readings, reading)
		if excess := len(g.readings) - gaugesKept; excess > 0 {
			g.readings = slices.Delete(g.readings, 0, excess)
		}
		close(g.changed)
		g.changed = make(chan struct{})
		unread := time.Since(g.read) > gaugesUnread
		g.access.Unlock()
		if unread {
			break
		}
	}
	g.access.Lock()
	g.source, g.failure = nil, source.Err()
	close(g.changed)
	g.access.Unlock()
}

// GaugesText tells readings in words: what each gauge shows, and how it moved over them.
func GaugesText(readings []Reading, each bool) string {
	if len(readings) == 0 {
		return "no reading yet"
	}
	first, last := readings[0], readings[len(readings)-1]
	span := last.At.Sub(first.At).Seconds()
	var text strings.Builder
	line := func(name, value, more string) {
		fmt.Fprintf(&text, "%-9s %-12s %s\n", name, value, more)
	}
	over := func(value func(Reading) float64, unit func(float64) string) string {
		least, most, sum := value(first), value(first), 0.0
		for _, reading := range readings {
			least, most, sum = min(least, value(reading)), max(most, value(reading)), sum+value(reading)
		}
		return "average " + unit(sum/float64(len(readings))) + ", from " + unit(least) + " to " + unit(most)
	}
	percent := func(value float64) string { return fmt.Sprintf("%.1f %%", value) }
	whole := func(value float64) string { return fmt.Sprintf("%.0f", value) }
	bytes := func(value float64) string { return Bytes(uint64(value)) }
	// rate is how much a count of bytes grew in a second.
	rate := func(from, to uint64) string {
		if span <= 0 || to < from {
			return ""
		}
		return Bytes(uint64(float64(to-from)/span)) + "/s"
	}
	fmt.Fprintf(&text, "%d readings over %.0f s; the first column is the last of them\n", len(readings), span)
	line("CPU", percent(last.CPU), over(func(r Reading) float64 { return r.CPU }, percent)+fmt.Sprintf("; 100 %% is one of %d cores", last.Cores))
	line("Memory", Bytes(last.Memory), over(func(r Reading) float64 { return float64(r.Memory) }, bytes))
	line("Threads", whole(float64(last.Threads)), "")
	line("Energy", whole(last.Energy.Total), fmt.Sprintf("the system's estimate: processor %.0f, graphics %.0f, network %.0f, location %.0f, display %.0f", last.Energy.CPU, last.Energy.GPU, last.Energy.Network, last.Energy.Location, last.Energy.Display))
	line("Disk", Bytes(last.DiskRead+last.DiskWritten), "read "+Bytes(last.DiskRead)+" "+rate(first.DiskRead, last.DiskRead)+", written "+Bytes(last.DiskWritten)+" "+rate(first.DiskWritten, last.DiskWritten))
	line("Network", Bytes(last.Received+last.Sent), "received "+Bytes(last.Received)+" "+rate(first.Received, last.Received)+", sent "+Bytes(last.Sent)+" "+rate(first.Sent, last.Sent))
	line("GPU", percent(last.GPU), over(func(r Reading) float64 { return r.GPU }, percent)+"; of the whole device")
	line("Frames", whole(last.Frames)+"/s", over(func(r Reading) float64 { return r.Frames }, whole)+"; of the whole screen, 0 while nothing moves")
	line("Heat", thermalState(last.Energy.Thermal), "")
	if each {
		fmt.Fprintf(&text, "\n%-12s %8s %10s %7s %7s %6s %6s\n", "time", "CPU %", "memory", "threads", "energy", "GPU %", "frames")
		for _, reading := range readings {
			fmt.Fprintf(&text, "%-12s %8.1f %10s %7d %7.0f %6.0f %6.0f\n", reading.At.Format("15:04:05.0"), reading.CPU, Bytes(reading.Memory), reading.Threads, reading.Energy.Total, reading.GPU, reading.Frames)
		}
	}
	return strings.TrimRight(text.String(), "\n")
}

func thermalState(state float64) string {
	names := []string{"nominal", "fair", "serious", "critical"}
	if index := int(state); index >= 0 && index < len(names) {
		return names[index]
	}
	return "unknown"
}

// Bytes writes a size as people do.
func Bytes(size uint64) string {
	const unit = 1000
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	value, name := float64(size)/unit, "kB"
	for _, next := range []string{"MB", "GB", "TB"} {
		if value < unit {
			break
		}
		value, name = value/unit, next
	}
	return fmt.Sprintf("%.1f %s", value, name)
}
