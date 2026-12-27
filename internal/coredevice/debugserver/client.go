package debugserver

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	E "github.com/sagernet/sing/common/exceptions"
)

// Client drives one debugserver: one process at most, launched or attached to.
type Client struct {
	conn *Conn
	Host HostInfo
	// addressMask clears the bits of a pointer above the addressing bits, where arm64e keeps
	// its pointer authentication code.
	addressMask uint64
	// resuming tells that the packet which resumes the process is sent and its stop awaited.
	resuming atomic.Bool
	// interrupting is held to write an interrupt and to end a resume, so that a resume knows
	// whether one was sent while it was awaited, which interruptSent tells.
	interrupting  sync.Mutex
	interruptSent bool
}

// HostInfo is what qHostInfo tells of the device.
type HostInfo struct {
	CPUType        uint32
	CPUSubtype     uint32
	OSType         string
	OSVersion      string
	PointerSize    int
	PageSize       int
	AddressingBits int
}

// ProcessInfo is what qProcessInfo tells of the process under the debugger.
type ProcessInfo struct {
	PID        uint64
	ParentPID  uint64
	CPUType    uint32
	CPUSubtype uint32
}

// Connect starts a session on a connection to debugserver: no acknowledgements, error
// messages in `E` replies, the thread suffix on register packets and the thread list in stop
// replies, as LLDB asks for (GDBRemoteCommunicationClient::HandshakeWithServer and
// ProcessGDBRemote::ConnectToDebugserver; the order below is the one LLDB 21 sends).
func Connect(ctx context.Context, conn *Conn) (*Client, error) {
	c := &Client{conn: conn}
	if err := conn.StartNoAckMode(ctx); err != nil {
		return nil, err
	}
	for _, packet := range []string{"QThreadSuffixSupported", "QListThreadsInStopReply", "QEnableErrorStrings"} {
		if err := conn.expectOK(ctx, packet); err != nil {
			return nil, err
		}
	}
	reply, err := conn.Request(ctx, "qHostInfo")
	if err != nil {
		return nil, err
	}
	c.Host = parseHostInfo(reply)
	c.addressMask = ^uint64(0)
	if bits := c.Host.AddressingBits; bits > 0 && bits < 64 {
		c.addressMask = 1<<bits - 1
	}
	return c, nil
}

func parseHostInfo(reply string) HostInfo {
	all := fields(reply)
	number := func(key string, base int) uint64 {
		value, _ := strconv.ParseUint(firstField(all, key), base, 64)
		return value
	}
	return HostInfo{
		CPUType: uint32(number("cputype", 10)), CPUSubtype: uint32(number("cpusubtype", 10)),
		OSType: firstField(all, "ostype"), OSVersion: firstField(all, "os_version"),
		PointerSize: int(number("ptrsize", 10)), PageSize: int(number("vm-page-size", 10)),
		AddressingBits: int(number("addressing_bits", 10)),
	}
}

// Conn is the connection the client speaks on.
func (c *Client) Conn() *Conn {
	return c.conn
}

// Close ends the connection to debugserver.
func (c *Client) Close() error {
	return c.conn.Close()
}

// StripPointer clears a pointer's authentication code.
func (c *Client) StripPointer(pointer uint64) uint64 {
	return pointer & c.addressMask
}

// ProcessInfo asks for the process under the debugger; with none, debugserver answers an error.
func (c *Client) ProcessInfo(ctx context.Context) (ProcessInfo, error) {
	reply, err := c.conn.Request(ctx, "qProcessInfo")
	if err != nil {
		return ProcessInfo{}, err
	}
	all := fields(reply)
	number := func(key string) uint64 {
		value, _ := strconv.ParseUint(firstField(all, key), 16, 64)
		return value
	}
	return ProcessInfo{PID: number("pid"), ParentPID: number("parent-pid"), CPUType: uint32(number("cputype")), CPUSubtype: uint32(number("cpusubtype"))}, nil
}

// LaunchOptions is how a process starts under the debugger.
type LaunchOptions struct {
	// Path is what to launch on the device. For an app it is the bundle's directory, such as
	// /private/var/containers/Bundle/Application/<UUID>/Name.app: debugserver launches a path
	// that ends in .app through the system's app launcher, waiting for the debugger, and
	// anything else with posix_spawn (debugserver.cpp, the launch flavor chosen from argv[0]).
	// The process's standard output and error then come as output while it runs.
	Path        string
	Arguments   []string
	Environment map[string]string
	// DisableASLR loads the process at its preferred addresses, as Xcode does.
	DisableASLR bool
}

// Launch starts a process stopped at its first instruction: the environment, then the `A`
// packet with the path and the arguments in hex, then qLaunchSuccess, as LLDB's
// GDBRemoteCommunicationClient::LaunchProcess does. Resume starts it running.
func (c *Client) Launch(ctx context.Context, options LaunchOptions) (StopEvent, error) {
	// The process ends with the connection, as a run from an IDE does.
	if err := c.conn.expectOK(ctx, "QSetDetachOnError:0"); err != nil {
		return StopEvent{}, err
	}
	if options.DisableASLR {
		if err := c.conn.expectOK(ctx, "QSetDisableASLR:1"); err != nil {
			return StopEvent{}, err
		}
	}
	for name, value := range options.Environment {
		if err := c.conn.expectOK(ctx, "QEnvironmentHexEncoded:"+hex.EncodeToString([]byte(name+"="+value))); err != nil {
			return StopEvent{}, err
		}
	}
	var packet strings.Builder
	packet.WriteByte('A')
	for index, argument := range append([]string{options.Path}, options.Arguments...) {
		if index > 0 {
			packet.WriteByte(',')
		}
		encoded := hex.EncodeToString([]byte(argument))
		packet.WriteString(strconv.Itoa(len(encoded)) + "," + strconv.Itoa(index) + "," + encoded)
	}
	if err := c.conn.expectOK(ctx, packet.String()); err != nil {
		return StopEvent{}, err
	}
	reply, err := c.conn.Request(ctx, "qLaunchSuccess")
	if err != nil {
		return StopEvent{}, err
	}
	if reply != "OK" {
		// Older debugservers answer E and the reason as text.
		return StopEvent{}, E.New("debugserver: the launch failed: ", strings.TrimPrefix(reply, "E"))
	}
	// The first stop after a launch is not announced; `?` asks for it.
	return c.StopReason(ctx)
}

// Attach attaches to a running process, which stops. The process goes on when the
// connection drops.
func (c *Client) Attach(ctx context.Context, pid uint64) (StopEvent, error) {
	if err := c.conn.expectOK(ctx, "QSetDetachOnError:1"); err != nil {
		return StopEvent{}, err
	}
	reply, err := c.conn.Request(ctx, "vAttach;"+strconv.FormatUint(pid, 16))
	if err != nil {
		return StopEvent{}, err
	}
	return parseStopReply(reply)
}

// StopReason asks why the process is stopped.
func (c *Client) StopReason(ctx context.Context) (StopEvent, error) {
	reply, err := c.conn.Request(ctx, "?")
	if err != nil {
		return StopEvent{}, err
	}
	return parseStopReply(reply)
}

// Detach lets the process go on without the debugger.
func (c *Client) Detach(ctx context.Context) error {
	return c.conn.expectOK(ctx, "D")
}

// Kill ends the process.
func (c *Client) Kill(ctx context.Context) error {
	reply, err := c.conn.Request(ctx, "k")
	if err != nil {
		return err
	}
	if event, err := parseStopReply(reply); err == nil && event.Kind == StopStopped {
		return E.New("debugserver: the process stopped instead of ending")
	}
	return nil
}

// ReadMemory reads up to length bytes at an address; it answers fewer when the end of the
// range is not readable, and an error when its start is not.
func (c *Client) ReadMemory(ctx context.Context, address uint64, length int) ([]byte, error) {
	if length <= 0 {
		return nil, nil
	}
	out := make([]byte, 0, length)
	for len(out) < length {
		// The `x` reply is binary, so a chunk fits debugserver's packets whatever it holds.
		// A long read asks for several chunks at once, so it waits for the device once for
		// them all.
		var requests []string
		var chunks []int
		for at := len(out); at < length && len(requests) < memoryBatch; at += memoryChunk {
			chunk := min(length-at, memoryChunk)
			requests = append(requests, "x"+strconv.FormatUint(address+uint64(at), 16)+","+strconv.FormatInt(int64(chunk), 16))
			chunks = append(chunks, chunk)
		}
		var replies []string
		var err error
		if len(requests) == 1 || c.conn.acknowledged {
			requests, chunks = requests[:1], chunks[:1]
			var reply string
			if reply, err = c.conn.Request(ctx, requests[0]); err == nil {
				replies = []string{reply}
			}
		} else if replies, err = c.conn.Batch(ctx, requests); err == nil {
			for index, reply := range replies {
				if failure := replyError(requests[index], reply); failure != nil {
					replies, err = replies[:index], failure
					break
				}
			}
		}
		for index, reply := range replies {
			out = append(out, reply...)
			if len(reply) < chunks[index] {
				return out, nil
			}
		}
		if err != nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
	}
	return out, nil
}

const (
	// memoryChunk is the most one memory read asks for, under debugserver's PacketSize of
	// 0x20000 even when every byte is escaped.
	memoryChunk = 0xf000
	// memoryBatch is how many chunks a long read asks for at once.
	memoryBatch = 8
)

// WriteMemory writes bytes at an address.
func (c *Client) WriteMemory(ctx context.Context, address uint64, data []byte) error {
	for len(data) > 0 {
		chunk := data[:min(len(data), 0x4000)]
		if err := c.conn.expectOK(ctx, "M"+strconv.FormatUint(address, 16)+","+strconv.FormatInt(int64(len(chunk)), 16)+":"+hex.EncodeToString(chunk)); err != nil {
			return err
		}
		address += uint64(len(chunk))
		data = data[len(chunk):]
	}
	return nil
}

// ReadPointer reads a pointer and clears its authentication code.
func (c *Client) ReadPointer(ctx context.Context, address uint64) (uint64, error) {
	data, err := c.ReadMemory(ctx, address, 8)
	if err != nil {
		return 0, err
	}
	if len(data) < 8 {
		return 0, E.New("debugserver: ", len(data), " bytes at ", strconv.FormatUint(address, 16))
	}
	return c.StripPointer(binary.LittleEndian.Uint64(data)), nil
}

// ReadCString reads a NUL-terminated string of at most limit bytes.
func (c *Client) ReadCString(ctx context.Context, address uint64, limit int) (string, error) {
	var out []byte
	for len(out) < limit {
		// Reads stop at a page end, past which the memory may not be mapped.
		chunk := min(limit-len(out), 256)
		data, err := c.ReadMemory(ctx, address+uint64(len(out)), chunk)
		if err != nil {
			if len(out) > 0 {
				break
			}
			return "", err
		}
		if end := strings.IndexByte(string(data), 0); end >= 0 {
			return string(append(out, data[:end]...)), nil
		}
		out = append(out, data...)
		if len(data) < chunk {
			break
		}
	}
	return string(out), nil
}

// The AArch64 software breakpoint is 4 bytes, `brk #0` (debugserver's DNBArchMachARM64
// g_arm_breakpoint_opcode); debugserver writes it and restores the instruction when the
// breakpoint goes.
const breakpointKind = 4

// SetBreakpoint puts a software breakpoint at an address.
func (c *Client) SetBreakpoint(ctx context.Context, address uint64) error {
	return c.conn.expectOK(ctx, "Z0,"+strconv.FormatUint(address, 16)+","+strconv.Itoa(breakpointKind))
}

// RemoveBreakpoint takes a software breakpoint away.
func (c *Client) RemoveBreakpoint(ctx context.Context, address uint64) error {
	return c.conn.expectOK(ctx, "z0,"+strconv.FormatUint(address, 16)+","+strconv.Itoa(breakpointKind))
}

// requestJSON sends a packet whose reply is JSON and decodes it.
func (c *Client) requestJSON(ctx context.Context, packet string, out any) error {
	reply, err := c.conn.Request(ctx, packet)
	if err != nil {
		return err
	}
	if err = json.Unmarshal([]byte(reply), out); err != nil {
		return E.Cause(err, "debugserver: read the reply to ", requestName(packet))
	}
	return nil
}
