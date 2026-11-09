package debugserver

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"strconv"

	E "github.com/sagernet/sing/common/exceptions"
)

// Register numbers on arm64, as debugserver's qRegisterInfo numbers them: x0 to x28, then
// fp, lr, sp, pc and cpsr (debugserver 1700.2: qRegisterInfo0 is x0 at offset 0, each 64 bits).
const (
	RegisterFP   = 29
	RegisterLR   = 30
	RegisterSP   = 31
	RegisterPC   = 32
	RegisterCPSR = 33
)

// RegisterInfo describes a register (qRegisterInfo).
type RegisterInfo struct {
	Name   string
	Number int
	Bits   int
	Offset int
	Set    string
}

// Registers is a thread's general registers: X[0..28], then the named ones.
type Registers struct {
	X    [29]uint64
	FP   uint64
	LR   uint64
	SP   uint64
	PC   uint64
	CPSR uint32
}

// Get answers a register by its number.
func (r *Registers) Get(number int) (uint64, bool) {
	switch {
	case number >= 0 && number < 29:
		return r.X[number], true
	case number == RegisterFP:
		return r.FP, true
	case number == RegisterLR:
		return r.LR, true
	case number == RegisterSP:
		return r.SP, true
	case number == RegisterPC:
		return r.PC, true
	case number == RegisterCPSR:
		return uint64(r.CPSR), true
	}
	return 0, false
}

func (r *Registers) set(number int, value uint64) {
	switch {
	case number >= 0 && number < 29:
		r.X[number] = value
	case number == RegisterFP:
		r.FP = value
	case number == RegisterLR:
		r.LR = value
	case number == RegisterSP:
		r.SP = value
	case number == RegisterPC:
		r.PC = value
	case number == RegisterCPSR:
		r.CPSR = uint32(value)
	}
}

func threadSuffix(thread uint64) string {
	return ";thread:" + strconv.FormatUint(thread, 16) + ";"
}

// ReadRegisters reads a thread's general registers in one request: qThreadStopInfo answers
// a stop reply for the thread, which carries every general register (debugserver 1700.2
// answers `g` with nothing, and its stop replies with registers 0 to 32).
func (c *Client) ReadRegisters(ctx context.Context, thread uint64) (Registers, error) {
	reply, err := c.conn.Request(ctx, "qThreadStopInfo"+strconv.FormatUint(thread, 16))
	if err != nil {
		return Registers{}, err
	}
	event, err := parseStopReply(reply)
	if err != nil {
		return Registers{}, err
	}
	if _, found := event.Registers[RegisterPC]; !found {
		return Registers{}, E.New("debugserver: the stop reply of thread ", thread, " carries no program counter")
	}
	return event.GeneralRegisters(), nil
}

// GeneralRegisters gathers the registers a stop reply carries.
func (e StopEvent) GeneralRegisters() Registers {
	var registers Registers
	for number, value := range e.Registers {
		registers.set(number, value)
	}
	return registers
}

// WriteRegister sets one of a thread's 64-bit registers.
func (c *Client) WriteRegister(ctx context.Context, thread uint64, number int, value uint64) error {
	var data [8]byte
	binary.LittleEndian.PutUint64(data[:], value)
	return c.conn.expectOK(ctx, "P"+strconv.FormatInt(int64(number), 16)+"="+hex.EncodeToString(data[:])+threadSuffix(thread))
}

// WriteRegisters sets several of a thread's 64-bit registers in one round trip.
func (c *Client) WriteRegisters(ctx context.Context, thread uint64, values map[int]uint64) error {
	packets := make([]string, 0, len(values))
	for number, value := range values {
		var data [8]byte
		binary.LittleEndian.PutUint64(data[:], value)
		packets = append(packets, "P"+strconv.FormatInt(int64(number), 16)+"="+hex.EncodeToString(data[:])+threadSuffix(thread))
	}
	replies, err := c.conn.Batch(ctx, packets)
	if err != nil {
		return err
	}
	for index, reply := range replies {
		if failure := replyError(packets[index], reply); failure != nil {
			return failure
		}
		if reply != "OK" {
			return E.New("debugserver: writing a register answered ", truncate(reply, 60))
		}
	}
	return nil
}

// SaveAndReadRegisters saves a thread's register state and reads its general registers as
// they are after the save, in one round trip: the save takes the thread out of a system
// call it waits in, which moves its registers.
func (c *Client) SaveAndReadRegisters(ctx context.Context, thread uint64) (handle string, registers Registers, err error) {
	packets := []string{"QSaveRegisterState" + threadSuffix(thread), "qThreadStopInfo" + strconv.FormatUint(thread, 16)}
	replies, err := c.conn.Batch(ctx, packets)
	if err != nil {
		return "", Registers{}, err
	}
	for index, reply := range replies {
		if failure := replyError(packets[index], reply); failure != nil {
			return "", Registers{}, failure
		}
	}
	event, err := parseStopReply(replies[1])
	if err != nil {
		return "", Registers{}, err
	}
	return replies[0], event.GeneralRegisters(), nil
}

// SaveRegisters has debugserver keep a thread's whole register state and answers its
// handle; RestoreRegisters puts it back, as around a function called in the process.
func (c *Client) SaveRegisters(ctx context.Context, thread uint64) (string, error) {
	return c.conn.Request(ctx, "QSaveRegisterState"+threadSuffix(thread))
}

func (c *Client) RestoreRegisters(ctx context.Context, thread uint64, handle string) error {
	return c.conn.expectOK(ctx, "QRestoreRegisterState:"+handle+threadSuffix(thread))
}

// Thread is a thread of the stopped process (jThreadsInfo).
type Thread struct {
	ID   uint64
	Name string
	// Queue is the dispatch queue the thread serves, when it serves one.
	Queue string
	// Exception and ExceptionData are set for a thread a Mach exception stopped; Signal for
	// one a signal stopped.
	Exception     uint64
	ExceptionData []uint64
	Signal        int
	Reason        string
	Registers     Registers
	// Memory is the stack memory debugserver sent with the thread: the frame records its
	// frame pointer chain starts with, by address.
	Memory map[uint64][]byte
}

type jsonThread struct {
	TID       uint64            `json:"tid"`
	Name      string            `json:"name"`
	Queue     string            `json:"qname"`
	Reason    string            `json:"reason"`
	Signal    int               `json:"signal"`
	METype    uint64            `json:"metype"`
	MEData    []uint64          `json:"medata"`
	Registers map[string]string `json:"registers"`
	Memory    []struct {
		Address uint64 `json:"address"`
		Bytes   string `json:"bytes"`
	} `json:"memory"`
}

// Threads lists the stopped process's threads with their registers, in one request.
func (c *Client) Threads(ctx context.Context) ([]Thread, error) {
	var raw []jsonThread
	if err := c.requestJSON(ctx, "jThreadsInfo", &raw); err != nil {
		return nil, err
	}
	threads := make([]Thread, 0, len(raw))
	for _, it := range raw {
		thread := Thread{ID: it.TID, Name: it.Name, Queue: it.Queue, Exception: it.METype, ExceptionData: it.MEData, Signal: it.Signal, Reason: it.Reason}
		for key, value := range it.Registers {
			number, err := strconv.Atoi(key)
			data, dataErr := hex.DecodeString(value)
			if err != nil || dataErr != nil {
				continue
			}
			switch len(data) {
			case 8:
				thread.Registers.set(number, binary.LittleEndian.Uint64(data))
			case 4:
				thread.Registers.set(number, uint64(binary.LittleEndian.Uint32(data)))
			}
		}
		for _, chunk := range it.Memory {
			if data, err := hex.DecodeString(chunk.Bytes); err == nil {
				if thread.Memory == nil {
					thread.Memory = make(map[uint64][]byte)
				}
				thread.Memory[chunk.Address] = data
			}
		}
		threads = append(threads, thread)
	}
	return threads, nil
}

// Event answers the thread's stop as a StopEvent, to describe it.
func (t Thread) Event() StopEvent {
	return StopEvent{Kind: StopStopped, Thread: t.ID, Signal: t.Signal, Exception: t.Exception, ExceptionData: t.ExceptionData}
}
