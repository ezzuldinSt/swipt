package devtools

import (
	"context"
	"net"
	"strconv"
	"sync"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
)

// LLDBBridge is a loopback port of this computer that leads to a debugserver holding a
// process of the device, for LLDB to connect to with
// `process connect --plugin gdb-remote connect://127.0.0.1:PORT`.
type LLDBBridge struct {
	Port   int
	PID    uint64
	Bundle string
	// Run is the run whose process the bridge holds, when the bridge launched it.
	Run *Run

	bridge  *debugserver.Bridge
	cancel  context.CancelFunc
	release func()
	once    sync.Once
}

// BridgeOptions names the process an outside debugger gets.
type BridgeOptions struct {
	// Bundle is the app, and PID a running process of it or of anything else that allows a
	// debugger.
	Bundle string
	PID    uint64
	// Launch starts the app stopped at its first instruction, with its output gathered in
	// a run; without it the bridge attaches to the running process.
	Launch      bool
	Arguments   []string
	Environment map[string]string
}

// OpenLLDB attaches a debugserver to a process and opens a port to it. The attach happens
// before the debugger connects: LLDB's builds for Windows wait forever on a debugserver
// that holds no process yet, and go on at once with one that holds a stopped process
// (LLDB 21.1.6 of the Swift 6.4.1 toolchain against debugserver 1700.2, iOS 27.0.1).
func (m *Manager) OpenLLDB(ctx context.Context, options BridgeOptions) (*LLDBBridge, error) {
	result := &LLDBBridge{PID: options.PID, Bundle: options.Bundle}
	device := (*Run)(nil)
	switch {
	case options.Launch:
		run, err := m.Start(ctx, StartOptions{Bundle: options.Bundle, Arguments: options.Arguments, Environment: options.Environment, suspended: true})
		if err != nil {
			return nil, err
		}
		result.Run, result.PID, device = run, run.PID, run
	default:
		run, err := m.newRun(options.Bundle)
		if err != nil {
			return nil, err
		}
		// The run is only the hold on the device here; it is not listed.
		m.forget(run)
		device = run
		if result.PID == 0 {
			if options.Bundle == "" {
				run.close()
				return nil, E.New("name a bundle identifier or a process identifier")
			}
			if result.PID, err = processOf(ctx, run, options.Bundle); err != nil {
				run.close()
				return nil, err
			}
		}
	}
	fail := func(err error) (*LLDBBridge, error) {
		if result.Run != nil {
			_ = result.Run.Stop(context.WithoutCancel(ctx))
		} else {
			device.close()
		}
		return nil, err
	}
	raw, err := debugserver.DialProxy(ctx, device.device)
	if err != nil {
		return fail(err)
	}
	// With acknowledgements still on, so the debugger's own first packets find debugserver
	// as a new connection does.
	conn := debugserver.NewConn(raw)
	if _, err = conn.Request(ctx, "vAttach;"+strconv.FormatUint(result.PID, 16)); err != nil {
		raw.Close()
		return fail(E.Cause(err, "attach to process ", result.PID))
	}
	prepared := conn.Release()
	var taken sync.Once
	bridge, err := debugserver.Listen(func(context.Context) (net.Conn, error) {
		var out net.Conn
		taken.Do(func() { out = prepared })
		if out == nil {
			return nil, E.New("the debug session was used; open a new one")
		}
		return out, nil
	})
	if err != nil {
		prepared.Close()
		return fail(err)
	}
	serve, cancel := context.WithCancel(device.ctx)
	result.bridge, result.cancel, result.Port = bridge, cancel, bridge.Port()
	if result.Run == nil {
		result.release = device.close
	}
	go func() {
		_ = bridge.Serve(serve)
		// A debugger that never connected leaves the attached process stopped: closing
		// debugserver's connection lets it go on.
		taken.Do(func() { prepared.Close() })
	}()
	m.access.Lock()
	m.bridges = append(m.bridges, result)
	m.access.Unlock()
	return result, nil
}

// Commands are what to type in LLDB to take the process over.
func (b *LLDBBridge) Commands() []string {
	return []string{
		"platform select remote-ios",
		"process connect --plugin gdb-remote connect://127.0.0.1:" + strconv.Itoa(b.Port),
	}
}

// Close ends the bridge; the process goes on without a debugger.
func (b *LLDBBridge) Close() {
	b.once.Do(func() {
		b.cancel()
		_ = b.bridge.Close()
		if b.release != nil {
			b.release()
		}
	})
}

// CloseBridges ends every bridge.
func (m *Manager) CloseBridges() int {
	m.access.Lock()
	bridges := m.bridges
	m.bridges = nil
	m.access.Unlock()
	for _, bridge := range bridges {
		bridge.Close()
	}
	return len(bridges)
}
