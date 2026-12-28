package instruments

import (
	"context"
	"net"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/dtx"
)

// The service behind the Leaks instrument has a helper on the device scan a process's memory
// from outside, and answers its graph as Xcode's .memgraph files hold it. Its
// requestGraph:options: takes the process as a plain number: one of 32 bits is a process, and
// a larger one names a graph kept from an earlier request (DVTInstrumentsFoundation,
// -[DTLeaksService requestGraph:options:] at 0x26ba2ea9c, iPhone18,2, iOS 27.0.1).
const (
	leaksService = "com.apple.instruments.server.services.remoteleaks"
	leaksChannel = 1
	// graphMost bounds a graph, which comes in one message: 4 MB for an app with 160,000
	// blocks.
	graphMost = 512 << 20

	optionLeakedOnly = "LeakedGraphOnly"
	optionLeakCount  = "LeakedCount"
	answerGraph      = "SerializedGraph"
)

// MemoryGraph answers the memory graph of a process, which must be of an app signed for
// development, as the contents of a .memgraph file: of its whole memory, or with leaked of
// what nothing in it refers to any more. The process stands still for the scan, some seconds.
func MemoryGraph(ctx context.Context, device *coredevice.Device, pid uint64, leaked bool) ([]byte, error) {
	conn, err := device.DialService(ctx, serviceName)
	if err != nil {
		return nil, E.Cause(err, "instruments: connect")
	}
	return memoryGraph(ctx, conn, pid, leaked)
}

func memoryGraph(ctx context.Context, conn net.Conn, pid uint64, leaked bool) ([]byte, error) {
	owner, cancel := context.WithCancel(ctx)
	defer cancel()
	service, err := dtx.NewConnLarge(owner, conn, func(dtx.Event) (any, bool) { return nil, true }, graphMost)
	if err != nil {
		conn.Close()
		return nil, E.Cause(err, "instruments: initialize DTX")
	}
	defer service.Close()
	err = service.Notify(ctx, 0, "_notifyOfPublishedCapabilities:", map[string]any{
		"com.apple.private.DTXBlockCompression": int64(0), "com.apple.private.DTXConnection": int64(1),
	})
	if err != nil {
		return nil, E.Cause(err, "instruments: announce capabilities")
	}
	if _, err = service.Invoke(ctx, 0, "_requestChannelWithCode:identifier:", dtx.Int32(leaksChannel), leaksService); err != nil {
		return nil, E.Cause(err, "instruments: open ", leaksService)
	}
	options := map[string]any{}
	if leaked {
		options[optionLeakedOnly], options[optionLeakCount] = true, true
	}
	answer, err := service.Invoke(ctx, leaksChannel, "requestGraph:options:", dtx.Int64(pid), options)
	if err != nil {
		return nil, E.Cause(err, "instruments: take the memory graph of process ", pid)
	}
	fields, _ := answer.(map[string]any)
	graph, _ := fields[answerGraph].([]byte)
	if len(graph) == 0 {
		return nil, E.New("instruments: the device answered no memory graph of process ", pid)
	}
	return graph, nil
}
