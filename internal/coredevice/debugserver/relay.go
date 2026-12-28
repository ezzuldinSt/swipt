package debugserver

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

// Relay stands between a debugger of this computer, such as LLDB, and a debugserver that
// already holds a process. LLDB is written for a debugserver a cable away: it does one thing
// at a time and waits for each, and over Wi-Fi each of those is a round trip, some fifteen of
// them for a breakpoint whose condition does not hold. The relay spares it most:
//
//   - What was read before is answered here for as long as it cannot have changed: code and
//     symbols for the whole session, everything else until the process runs. What is lacking
//     is read in larger blocks.
//   - What a debugger does without a doubt of its outcome is answered at once and sent on
//     behind the scenes: a write to memory it allocated itself, a register, a breakpoint put
//     back where one was before. Should one fail after all, the session ends with its error.
//   - What it asks for after every stop is asked for as the stop comes in, before it asks.
//
// The acknowledgements of the protocol are the debugger's own, which connects as to a new
// debugserver: the relay answers them, and speaks to the device without.
type Relay struct {
	// Tap, when set before Serve, sees each packet: toDevice tells the direction, and kept
	// that the relay answered it from what it had.
	Tap func(toDevice, kept bool, packet string)
	// Verify, when set before Serve, is told of each read the relay answers otherwise than the
	// device does: every one is made of the device too then, and compared.
	Verify func(packet, answered, device string)
	// Loading, when set before Serve, is told of images of the process before the debugger
	// is, which waits meanwhile: what is prepared of them on this computer is there when the
	// debugger looks for it. The process may be read through the relay for it.
	Loading func(process Process, images []Image)
	// Blocks, when set before Serve, answers the blocks kept of a shared cache, by the cache's
	// identifier and address: what the debugger reads of its code is then read from the
	// device once, and what it reads of its read-only data once until the device starts anew,
	// when the pointers in it are others and the cache is at another address.
	Blocks func(cacheUUID string, base uint64) (code, data *Blocks)

	device       net.Conn
	deviceReader *bufio.Reader
	answers      chan relayRead

	asked, waited, kept atomic.Int64

	// outstanding are the requests sent whose replies have not come, in the order they will:
	// each is given its reply.
	outstanding []func(reply string) error
	// constant holds blocks of memory that never change, and passing the ones and the replies
	// that hold until the process runs. A block or a reply that is on its way is there as nil
	// and as pending.
	constant map[uint64][]byte
	passing  map[uint64][]byte
	replies  map[string]string
	pending  map[string]bool
	// regions are the replies about regions of memory that outlast a run of the process.
	regions map[string]string
	// fixed are the ranges of memory that never change while the process lives, sorted, and
	// lasting the ones among them that are the same in every process: a region of the shared
	// cache that is only read may hold pointers, which are not.
	fixed, lasting []addressRange
	// cache is where the process's shared cache is, once it is told, and code and data what is
	// kept of it.
	cache addressRange
	// mapped are the regions of it whose permissions are known.
	mapped      []addressRange
	cacheLooked bool
	code, data  *Blocks
	// owned are the ranges the debugger allocated in the process.
	owned []addressRange
	// used are the blocks of those the debugger read at the last stop: it reads them again at
	// the next, as the result of a breakpoint's condition.
	used map[uint64]bool
	// proven are the addresses that took a breakpoint before.
	proven map[string]bool
	// running tells that the process was let go and has not stopped, and stepping that it
	// only makes a step.
	running, stepping bool
	// interrupted tells that the device was asked to stop it since.
	interrupted bool
	// keepMemory tells that the step under way changes no memory.
	keepMemory bool
	// pc is where the thread that stopped last is, and thread which it is.
	pc     uint64
	thread string
	// manyThreads tells that the debugger looks at the other threads after steps too, and
	// habits are the registers of the thread that stopped it asked for since the last stop:
	// they are asked for with the next one.
	manyThreads bool
	habits      map[string]bool
	// cacheInfo is the reply about the shared cache, which is one for the process's life.
	cacheInfo string
	// inserted are the breakpoints and watchpoints in the process, as they were asked for,
	// and saved the registers a debugger put aside to call a function: what one that is gone
	// has left there.
	inserted map[string]bool
	saved    []savedRegisters

	reading sync.Once
	closing sync.Once
	over    chan struct{}
}

type savedRegisters struct {
	id, thread string
}

// ErrDebuggerGone is how a session ends that its debugger ended: the relay still holds the
// process, for Renew and another session or for Close.
var ErrDebuggerGone = E.New("the debugger is gone")

type addressRange struct {
	start, end uint64
}

const (
	// relayConstantBlock and relayPassingBlock are how much a read of the two kinds of memory
	// takes at once: memory that changes is read within a page, past which nothing may be
	// mapped, and what never changes mostly in a row, as a symbol table is.
	relayConstantBlock = 0x8000
	relayPassingBlock  = 0x1000
	// relayReadMost is the longest read the relay answers from its blocks; a longer one, as
	// of a whole symbol table, goes to the device as it is.
	relayReadMost = 0x4000
	// relayConstantMost bounds the memory taken for what never changes.
	relayConstantMost = 2048
	// relayZeroMost is the largest allocation whose content, zeros, is known without reading.
	relayZeroMost = 0x10000
	// relayRegistersMost is how many registers are asked for at the start: the ones of a
	// device's debugserver are fewer, and it answers an error for the rest.
	relayRegistersMost = 176
	// relayFixedMost is relayReadMost for memory that never changes.
	relayFixedMost = 0x80000
)

// NewRelay takes over the connection of a client that holds a stopped process. The client
// must not be used after it.
func NewRelay(client *Client) *Relay {
	conn := client.conn.Release()
	return &Relay{
		device: conn, deviceReader: bufio.NewReaderSize(conn, 256<<10), answers: make(chan relayRead),
		constant: make(map[uint64][]byte), passing: make(map[uint64][]byte), replies: make(map[string]string), pending: make(map[string]bool),
		regions: make(map[string]string), proven: make(map[string]bool), used: make(map[uint64]bool),
		inserted: make(map[string]bool), habits: make(map[string]bool), over: make(chan struct{}),
	}
}

// AddFixed tells the relay of images whose code and symbols never change while the process
// lives.
func (r *Relay) AddFixed(images []Image) {
	for _, image := range images {
		slide := image.Slide()
		for _, segment := range image.Segments {
			if segment.Name == "__TEXT" || segment.Name == "__LINKEDIT" {
				it := addressRange{segment.VMAddress + slide, segment.VMAddress + slide + segment.VMSize}
				r.fixed = append(r.fixed, it)
				r.lasting = append(r.lasting, it)
			}
		}
	}
	r.fixed, r.lasting = joinRanges(r.fixed), joinRanges(r.lasting)
}

// joinRanges sorts ranges and makes one of those that meet, as the libraries of the shared
// cache share one __LINKEDIT.
func joinRanges(ranges []addressRange) []addressRange {
	slices.SortFunc(ranges, func(a, b addressRange) int { return cmp.Compare(a.start, b.start) })
	joined := ranges[:0]
	for _, it := range ranges {
		if last := len(joined) - 1; last >= 0 && it.start <= joined[last].end {
			joined[last].end = max(joined[last].end, it.end)
			continue
		}
		joined = append(joined, it)
	}
	return joined
}

// inRanges tells whether one of sorted ranges that do not meet holds all of another.
func inRanges(ranges []addressRange, start, end uint64) bool {
	index, _ := slices.BinarySearchFunc(ranges, start, func(it addressRange, address uint64) int {
		if it.end <= address {
			return -1
		}
		return 1
	})
	return index < len(ranges) && start >= ranges[index].start && end <= ranges[index].end
}

// Counts tells how many requests went to the device, for how many of them the debugger
// waited, and how many were answered here.
func (r *Relay) Counts() (asked, waited, kept int64) {
	return r.asked.Load(), r.waited.Load(), r.kept.Load()
}

// Close ends the connection to the device, which lets the process go on without a debugger.
func (r *Relay) Close() error {
	r.closing.Do(func() { close(r.over) })
	return r.device.Close()
}

// read takes the device's packets for as long as the relay holds it.
func (r *Relay) read() {
	for {
		payload, _, err := readPacket(r.deviceReader, false)
		select {
		case r.answers <- relayRead{packet: string(payload), err: err}:
		case <-r.over:
			return
		}
		if err != nil {
			return
		}
	}
}

// renewWait is how long a process that runs may take to stop for another debugger.
const renewWait = 10 * time.Second

// Renew readies the process for another debugger after one that ended in the middle of its
// work: it is stopped, a function that was being called in it is left, and its breakpoints
// are taken out.
func (r *Relay) Renew() error {
	if r.running {
		if err := r.interrupt(); err != nil {
			return err
		}
		late := time.NewTimer(renewWait)
		defer late.Stop()
		for r.running {
			select {
			case answer := <-r.answers:
				forward, err := r.take(answer)
				if err != nil {
					return err
				}
				if forward && isStopPacket(answer.packet) {
					r.running = false
					if answer.packet[0] == 'W' || answer.packet[0] == 'X' {
						return E.New("the process has ended")
					}
					if err = r.pastStrayStop(); err != nil {
						return err
					}
				}
			case <-late.C:
				return E.New("the process does not stop")
			}
		}
	}
	if err := r.until(func() bool { return len(r.outstanding) == 0 }); err != nil {
		return err
	}
	r.keepMemory, r.stepping = false, false
	r.forget()
	for _, it := range slices.Backward(r.saved) {
		if _, err := r.ask("QRestoreRegisterState:" + it.id + it.thread); err != nil {
			return err
		}
	}
	r.saved = nil
	for point := range r.inserted {
		if _, err := r.ask("z" + point); err != nil {
			return err
		}
	}
	clear(r.inserted)
	clear(r.used)
	return nil
}

// noteBreakpoint keeps which breakpoints are in the process.
func (r *Relay) noteBreakpoint(packet, reply string) {
	switch {
	case reply != "OK" || len(packet) < 2:
	case packet[0] == 'Z':
		r.inserted[packet[1:]] = true
		if place, software := strings.CutPrefix(packet, "Z0,"); software {
			r.proven[place] = true
		}
	case packet[0] == 'z':
		delete(r.inserted, packet[1:])
	}
}

// breakpointRequests are the requests in a jMultiBreakpoint packet. The packet is as LLDB
// sent it, with the braces of its JSON escaped.
func breakpointRequests(packet string) []string {
	_, text, _ := strings.Cut(packet, ":")
	var asked struct {
		Requests []string `json:"breakpoint_requests"`
	}
	if json.Unmarshal([]byte(strings.ReplaceAll(text, "}]", "}")), &asked) != nil {
		return nil
	}
	return asked.Requests
}

// noteBreakpoints is noteBreakpoint for several asked for in one packet.
func (r *Relay) noteBreakpoints(packet, reply string) {
	requests := breakpointRequests(packet)
	var answered struct {
		Results []string `json:"results"`
	}
	if json.Unmarshal([]byte(reply), &answered) != nil || len(requests) != len(answered.Results) {
		return
	}
	for index, request := range requests {
		r.noteBreakpoint(request, answered.Results[index])
	}
}

// multiBreakpoint answers a request for several breakpoints at once without waiting, when
// each was in its place before.
func (r *Relay) multiBreakpoint(packet string) (reply string, known bool, err error) {
	requests := breakpointRequests(packet)
	if len(requests) == 0 {
		return "", false, nil
	}
	results := make([]string, len(requests))
	for index, request := range requests {
		if len(request) < 3 || request[1:3] != "0," || !r.proven[request[3:]] {
			return "", false, nil
		}
		results[index] = "OK"
	}
	data, err := json.Marshal(map[string][]string{"results": results})
	if err != nil {
		return "", false, err
	}
	reply = string(data)
	r.noteBreakpoints(packet, reply)
	return reply, true, r.send(packet, func(answer string) error {
		var answered struct {
			Results []string `json:"results"`
		}
		if json.Unmarshal([]byte(answer), &answered) != nil || slices.ContainsFunc(answered.Results, func(result string) bool { return result != "OK" }) {
			return E.New("debugserver: the breakpoints were answered ", truncate(answer, 80), " after they were taken for set")
		}
		return nil
	})
}

const (
	// habitsMost bounds the registers asked for ahead.
	habitsMost         = 8
	sharedCacheRequest = "jGetSharedCacheInfo:{}"
)

// noteSaved keeps which registers are put aside.
func (r *Relay) noteSaved(packet, reply string) {
	if rest, saves := strings.CutPrefix(packet, "QSaveRegisterState"); saves {
		if _, err := strconv.ParseUint(reply, 10, 32); err == nil {
			r.saved = append(r.saved, savedRegisters{id: reply, thread: rest})
		}
		return
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(packet, "QRestoreRegisterState:"), ";")
	r.saved = slices.DeleteFunc(r.saved, func(it savedRegisters) bool { return it.id == id })
}

type relayRead struct {
	packet    string
	interrupt bool
	err       error
}

// Serve passes one debugger's session on until either side ends it: with ErrDebuggerGone
// when it was the debugger, and else with the process let go.
func (r *Relay) Serve(local net.Conn) (err error) {
	defer local.Close()
	defer func() {
		if !errors.Is(err, ErrDebuggerGone) {
			r.Close()
		}
	}()
	if tcp, isTCP := local.(*net.TCPConn); isTCP {
		_ = tcp.SetNoDelay(true)
	}
	debugger := &relayDebugger{conn: local, reader: bufio.NewReaderSize(local, 64<<10), acknowledged: true}
	requests := make(chan relayRead)
	over := make(chan struct{})
	defer close(over)
	go func() {
		for {
			request := debugger.next()
			select {
			case requests <- request:
			case <-over:
				return
			}
			if request.err != nil {
				return
			}
		}
	}()
	r.reading.Do(func() { go r.read() })
	if err := r.begin(); err != nil {
		return relayEnd(err)
	}
	for {
		select {
		case request := <-requests:
			if request.err != nil {
				return ErrDebuggerGone
			}
			if request.interrupt {
				if err := r.interrupt(); err != nil {
					return relayEnd(err)
				}
				continue
			}
			reply, answered, err := r.answer(request.packet, debugger)
			if err == nil && answered && r.Verify != nil && isVerified(request.packet) {
				err = r.verify(request.packet, reply)
			}
			if err != nil {
				return relayEnd(err)
			}
			if answered {
				if debugger.send(reply) != nil {
					return ErrDebuggerGone
				}
			}
		case answer := <-r.answers:
			forward, err := r.take(answer)
			if err != nil {
				return relayEnd(err)
			}
			if !forward {
				continue
			}
			if isStopPacket(answer.packet) {
				r.running = false
				if !r.keepMemory {
					r.forget()
				}
				r.keepMemory = false
				if err = r.pastStrayStop(); err != nil {
					return relayEnd(err)
				}
				if err = r.expect(answer.packet); err != nil {
					return relayEnd(err)
				}
			}
			if debugger.send(answer.packet) != nil {
				return ErrDebuggerGone
			}
		}
	}
}

// interrupt stops the process, unless it has stopped already and the debugger is about to read
// so: debugserver would answer with that stop once more.
func (r *Relay) interrupt() error {
	if !r.running {
		return nil
	}
	r.interrupted = true
	_, err := r.device.Write([]byte{interruptByte})
	return err
}

// pastStrayStop keeps a second stop reply from the debugger and from the requests made here,
// each of which would take it for its answer, and the answer of the one before from then on.
// It comes when the process stopped by itself just before an interrupt reached debugserver.
// LLDB knows, and waits for it, but for 100 ms at the most, which a slow network takes for
// one answer. The device answers in order, so a request whose answer cannot be a stop tells
// when it cannot come any more. Client.Resume does the same.
func (r *Relay) pastStrayStop() error {
	if !r.interrupted {
		return nil
	}
	r.interrupted = false
	var answered func(reply string) error
	answered = func(reply string) error {
		if isStopPacket(reply) {
			r.outstanding = slices.Insert(r.outstanding, 0, answered)
		}
		return nil
	}
	return r.send("qC", answered)
}

// isVerified tells the reads whose answers must be the device's to the byte: of memory and
// registers. What is told of threads and regions holds counts that change by themselves.
func isVerified(packet string) bool {
	return strings.HasPrefix(packet, "x") || strings.HasPrefix(packet, "m") || strings.HasPrefix(packet, "MultiMemRead:") || strings.HasPrefix(packet, "p") && len(packet) > 1 && isHex(packet[1])
}

// verify makes a read of the device that was answered here. Nobody waits for it: the device
// answers in the order it is asked, so the read is of the same moment.
func (r *Relay) verify(packet, answered string) error {
	return r.send(packet, func(device string) error {
		if device != answered {
			r.Verify(packet, answered, device)
		}
		return nil
	})
}

// begin asks for what a debugger asks first of a process held already, all of it at once.
// LLDB without an XML parser, as its builds for Windows are, asks for the registers' names one
// by one, some hundred and sixty of them.
func (r *Relay) begin() error {
	for _, packet := range []string{
		"qHostInfo", "vCont?", "qVAttachOrWaitSupported", "qProcessInfo", "?", "qOffsets", "qStructuredDataPlugins", "qShlibInfoAddr",
		"jGetLoadedDynamicLibrariesInfos:", "jGetSharedCacheInfo:", "jThreadExtendedInfo:", "qWatchpointSupportInfo:",
	} {
		if err := r.prefetch(packet); err != nil {
			return err
		}
	}
	for number := range relayRegistersMost {
		if err := r.prefetch("qRegisterInfo" + strconv.FormatInt(int64(number), 16)); err != nil {
			return err
		}
	}
	return nil
}

// Ask sends a request of the relay's own, while the debugger waits for an answer.
func (r *Relay) Ask(_ context.Context, packet string) (string, error) {
	reply, err := r.ask(packet)
	if err == nil {
		err = replyError(packet, reply)
	}
	return reply, err
}

// ReadMany reads several ranges of memory for the relay's own use, as Client.ReadMany does.
func (r *Relay) ReadMany(ctx context.Context, ranges []MemoryRange) ([][]byte, error) {
	out := make([][]byte, len(ranges))
	short := make([]bool, len(ranges))
	left, bytes := 0, 0
	for index, it := range ranges {
		for at := 0; at < it.Length; at += memoryChunk {
			length := min(it.Length-at, memoryChunk)
			if left >= manyInFlight || bytes >= manyBytes {
				if err := r.until(func() bool { return left < manyInFlight/2 && bytes < manyBytes/2 }); err != nil {
					return nil, err
				}
			}
			packet := "x" + strconv.FormatUint(it.Address+uint64(at), 16) + "," + strconv.FormatInt(int64(length), 16)
			left++
			bytes += length
			if err := r.send(packet, func(reply string) error {
				left--
				bytes -= length
				if short[index] || !succeeded(packet, reply) {
					short[index] = true
					return nil
				}
				out[index] = append(out[index], reply...)
				short[index] = len(reply) < length
				return nil
			}); err != nil {
				return nil, err
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return out, r.until(func() bool { return left == 0 })
}

// take gives a packet of the device to the request it replies to; forward tells one that
// replies to none of ours, as what the process prints and its stop do.
func (r *Relay) take(answer relayRead) (forward bool, err error) {
	if answer.err != nil {
		return false, answer.err
	}
	r.note(false, false, answer.packet)
	if len(r.outstanding) == 0 {
		return true, nil
	}
	give := r.outstanding[0]
	r.outstanding = r.outstanding[1:]
	return false, give(answer.packet)
}

// send sends a request, whose reply is given to give when it comes.
func (r *Relay) send(packet string, give func(reply string) error) error {
	r.note(true, false, packet)
	r.asked.Add(1)
	r.outstanding = append(r.outstanding, give)
	_, err := r.device.Write(framePacket(packet))
	return err
}

// until takes the device's packets until a condition holds.
func (r *Relay) until(done func() bool) error {
	for !done() {
		if _, err := r.take(<-r.answers); err != nil {
			return err
		}
	}
	return nil
}

// ask sends a request and waits for its reply.
func (r *Relay) ask(packet string) (reply string, err error) {
	came := false
	r.waited.Add(1)
	if err = r.send(packet, func(text string) error {
		reply, came = text, true
		return nil
	}); err != nil {
		return "", err
	}
	return reply, r.until(func() bool { return came })
}

// post sends a request that is taken to succeed.
func (r *Relay) post(packet string) error {
	return r.send(packet, func(reply string) error {
		if reply != "OK" {
			return E.New("debugserver: ", requestName(packet), " answered ", truncate(reply, 80), " after it was taken for done")
		}
		return nil
	})
}

// prefetch sends a request that only reads, whose reply is kept for when it is asked for.
func (r *Relay) prefetch(packet string) error {
	if _, known := r.replies[packet]; known || r.pending[packet] {
		return nil
	}
	r.pending[packet] = true
	return r.send(packet, func(reply string) error {
		if r.pending[packet] {
			delete(r.pending, packet)
			r.replies[packet] = reply
		}
		return nil
	})
}

// prefetchBlock is prefetch for a block of memory that may change.
func (r *Relay) prefetchBlock(start uint64) error {
	packet := blockRequest(start, relayPassingBlock)
	if r.pending[packet] || r.passing[start] != nil {
		return nil
	}
	r.pending[packet] = true
	return r.send(packet, func(reply string) error {
		if r.pending[packet] {
			delete(r.pending, packet)
			if len(reply) == relayPassingBlock {
				r.passing[start] = []byte(reply)
			}
		}
		return nil
	})
}

// prefetchConstant is prefetch for a block of memory that never changes.
func (r *Relay) prefetchConstant(start uint64) error {
	packet := blockRequest(start, relayConstantBlock)
	if r.pending[packet] || r.constant[start] != nil || !r.isFixed(start, start+relayConstantBlock) || r.keptBlock(start) != nil {
		return nil
	}
	r.pending[packet] = true
	return r.send(packet, func(reply string) error {
		delete(r.pending, packet)
		if len(reply) == relayConstantBlock {
			r.holdConstant(start, []byte(reply))
		}
		return nil
	})
}

func (r *Relay) holdConstant(start uint64, data []byte) {
	if len(r.constant) >= relayConstantMost {
		clear(r.constant)
	}
	r.constant[start] = data
	r.keepBlock(start, data)
}

func blockRequest(start uint64, length int) string {
	return "x" + strconv.FormatUint(start, 16) + "," + strconv.FormatInt(int64(length), 16)
}

// expect asks for what the debugger will want of a stop.
func (r *Relay) expect(stop string) error {
	if stop[0] != 'T' {
		return nil
	}
	all := fields(stop[3:])
	register := func(number string) uint64 {
		data, err := hex.DecodeString(firstField(all, number))
		if err != nil || len(data) != 8 {
			return 0
		}
		return binary.LittleEndian.Uint64(data)
	}
	r.pc, r.thread = register("20"), firstField(all, "thread")
	if stack := register("1f"); stack != 0 {
		if err := r.prefetchBlock(stack &^ (relayPassingBlock - 1)); err != nil {
			return err
		}
	}
	for register := range r.habits {
		if err := r.prefetch(register + ";thread:" + r.thread + ";"); err != nil {
			return err
		}
	}
	clear(r.habits)
	if r.stepping {
		if r.manyThreads {
			return r.prefetchThreads()
		}
		return nil
	}
	for start := range r.used {
		if err := r.prefetchBlock(start); err != nil {
			return err
		}
	}
	clear(r.used)
	if _, told := all["jstopinfo"]; !told {
		// The other threads are asked for one by one then.
		for thread := range strings.SplitSeq(firstField(all, "threads"), ",") {
			if thread != "" && thread != firstField(all, "thread") {
				if err := r.prefetch("qThreadStopInfo" + thread); err != nil {
					return err
				}
			}
		}
	}
	return r.prefetchThreads()
}

// prefetchThreads asks for what is told of all threads at once, and keeps the registers in it
// as the replies they would have: LLDB asks for the stack and the frame of each thread at a
// stop, one by one.
func (r *Relay) prefetchThreads() error {
	const packet = "jThreadsInfo"
	if _, known := r.replies[packet]; known || r.pending[packet] {
		return nil
	}
	r.pending[packet] = true
	return r.send(packet, func(reply string) error {
		if !r.pending[packet] {
			return nil
		}
		delete(r.pending, packet)
		r.replies[packet] = reply
		var threads []struct {
			ID        uint64            `json:"tid"`
			Registers map[string]string `json:"registers"`
		}
		if !readsAs(reply, &threads) {
			return nil
		}
		for _, thread := range threads {
			for name, value := range thread.Registers {
				number, err := strconv.ParseUint(name, 10, 16)
				if err != nil {
					continue
				}
				request := "p" + strconv.FormatUint(number, 16) + threadSuffix(thread.ID)
				if _, known := r.replies[request]; !known {
					r.replies[request] = value
				}
			}
		}
		return nil
	})
}

// readsAs reads a reply in JSON, or tells that it is none: an older debugserver answers some
// requests with nothing.
func readsAs(reply string, into any) bool {
	return json.Unmarshal([]byte(reply), into) == nil
}

func succeeded(packet, reply string) bool {
	return replyError(packet, reply) == nil
}

func relayEnd(err error) error {
	if errors.Is(err, io.EOF) || strings.Contains(err.Error(), net.ErrClosed.Error()) {
		return nil
	}
	return err
}

func isStopPacket(packet string) bool {
	if len(packet) < 3 || !isHex(packet[1]) || !isHex(packet[2]) {
		return false
	}
	switch packet[0] {
	case 'T', 'S', 'W', 'X':
		return true
	}
	return false
}

func (r *Relay) note(toDevice, kept bool, packet string) {
	if r.Tap != nil {
		r.Tap(toDevice, kept, packet)
	}
}

// forget drops what was true of the stopped process.
func (r *Relay) forget() {
	clear(r.passing)
	clear(r.replies)
	clear(r.pending)
}

// forgetReplies drops what was answered but memory: a register was written.
func (r *Relay) forgetReplies() {
	clear(r.replies)
	for packet := range r.pending {
		if packet[0] != 'x' {
			delete(r.pending, packet)
		}
	}
}

// mayStore tells whether the instruction at an address may write memory, which all but the
// loads and stores and the system's instructions do not. One that was not read may.
func (r *Relay) mayStore(address uint64) bool {
	block := r.constant[address&^(relayConstantBlock-1)]
	if block == nil || address%4 != 0 {
		return true
	}
	word := binary.LittleEndian.Uint32(block[address&(relayConstantBlock-1):])
	return word>>25&5 == 4 || word>>24 == 0xd4 || word>>24 == 0xd5
}

func (r *Relay) isOwned(start, end uint64) bool {
	return slices.ContainsFunc(r.owned, func(it addressRange) bool { return start >= it.start && end <= it.end })
}

// answer answers a request of the debugger: from what the relay holds, or from the device.
// answered is false for one whose answer comes later, as the process stops.
func (r *Relay) answer(packet string, debugger *relayDebugger) (reply string, answered bool, err error) {
	kept := func(reply string) (string, bool, error) {
		r.note(true, true, packet)
		r.kept.Add(1)
		return reply, true, nil
	}
	switch {
	case packet == "QThreadSuffixSupported", packet == "QListThreadsInStopReply", packet == "QEnableErrorStrings":
		// The client the connection was taken from has turned them on.
		return kept("OK")
	case packet == "QStartNoAckMode":
		// The debugger acknowledges this reply still, and sends nothing before it has it.
		debugger.setAcknowledged(false)
		return "OK", true, nil
	case r.running || resumes(packet):
		r.note(true, false, packet)
		r.asked.Add(1)
		r.running, r.stepping = true, strings.HasPrefix(packet, "vCont;s") || strings.HasPrefix(packet, "s")
		if strings.HasPrefix(packet, "vCont;s:") && strings.Count(packet, ";") == 1 && !r.mayStore(r.pc) {
			// One thread makes one step while the others stay where they are.
			r.keepMemory = true
			r.forgetReplies()
		} else {
			r.forget()
		}
		_, err = r.device.Write(framePacket(packet))
		return "", false, err
	case strings.HasPrefix(packet, "x"), strings.HasPrefix(packet, "m"):
		data, known, err := r.memory(packet)
		if err != nil {
			return "", false, err
		}
		if !known {
			reply, err = r.ask(packet)
			return reply, true, err
		}
		if packet[0] == 'm' {
			return hex.EncodeToString(data), true, nil
		}
		return string(data), true, nil
	case strings.HasPrefix(packet, "MultiMemRead:"):
		reply, known, err := r.memories(packet)
		if err == nil && !known {
			reply, err = r.ask(packet)
		}
		return reply, true, err
	case strings.HasPrefix(packet, "M"):
		return r.write(packet)
	case strings.HasPrefix(packet, "P"), strings.HasPrefix(packet, "QRestoreRegisterState"):
		r.forgetReplies()
		if packet[0] == 'Q' {
			r.noteSaved(packet, "OK")
		}
		return "OK", true, r.post(packet)
	case strings.HasPrefix(packet, "QSaveRegisterState"):
		// Reading a thread's registers to put them back changes none.
		if reply, err = r.ask(packet); err == nil {
			r.noteSaved(packet, reply)
		}
		return reply, true, err
	case strings.HasPrefix(packet, "Z0,") && r.proven[packet[3:]], strings.HasPrefix(packet, "z0,") && r.proven[packet[3:]]:
		r.noteBreakpoint(packet, "OK")
		return "OK", true, r.post(packet)
	case strings.HasPrefix(packet, "Z"), strings.HasPrefix(packet, "z"):
		// A breakpoint is not seen in the memory read, and a watchpoint not at all.
		if reply, err = r.ask(packet); err == nil {
			r.noteBreakpoint(packet, reply)
		}
		return reply, true, err
	case strings.HasPrefix(packet, "qMemoryRegionInfo:"):
		if reply, known := r.regions[packet]; known {
			return kept(reply)
		}
	case strings.HasPrefix(packet, "_M"):
		if reply, err = r.ask(packet); err == nil {
			r.allocated(packet, reply)
		}
		return reply, true, err
	}
	if packet == sharedCacheRequest && r.cacheInfo != "" {
		return kept(r.cacheInfo)
	}
	if strings.HasPrefix(packet, "jMultiBreakpoint:") {
		if reply, known, err := r.multiBreakpoint(packet); known {
			return reply, true, err
		}
	}
	reads := onlyReads(packet)
	if register, thread, ofThread := strings.Cut(packet, ";thread:"); ofThread && packet[0] == 'p' && strings.TrimSuffix(thread, ";") == r.thread && len(r.habits) < habitsMost {
		r.habits[register] = true
	}
	if register, thread, ofThread := strings.Cut(packet, ";thread:"); ofThread && packet[0] == 'p' && (register == "p1f" || register == "p1d") {
		other := strings.TrimSuffix(thread, ";") != r.thread
		r.manyThreads = r.manyThreads || other
		if _, known := r.replies[packet]; !known && (other || r.pending["jThreadsInfo"]) {
			// All threads take as long as one.
			if err = r.prefetchThreads(); err != nil {
				return "", false, err
			}
			if err = r.until(func() bool { return !r.pending["jThreadsInfo"] }); err != nil {
				return "", false, err
			}
		}
	}
	if reads {
		if r.pending[packet] {
			if err = r.until(func() bool { return !r.pending[packet] }); err != nil {
				return "", false, err
			}
		}
		if reply, known := r.replies[packet]; known {
			return kept(reply)
		}
	}
	reply, err = r.ask(packet)
	if err != nil {
		return "", false, err
	}
	switch {
	case strings.HasPrefix(packet, "qSupported"):
		// Compressed replies could not be read here, and the debugger must not ask for them.
		reply = withoutFeature(reply, "SupportedCompressions=")
	case strings.HasPrefix(packet, "jGetLoadedDynamicLibrariesInfos"):
		r.learn(reply)
	case strings.HasPrefix(packet, "qMemoryRegionInfo:"):
		r.keepRegion(packet, reply)
	case strings.HasPrefix(packet, "jMultiBreakpoint:"):
		r.noteBreakpoints(packet, reply)
	case packet == sharedCacheRequest && r.cacheLooked && len(reply) > 2:
		r.cacheInfo = reply
	}
	if reads {
		r.replies[packet] = reply
	} else {
		r.forget()
	}
	return reply, true, nil
}

// allocated notes memory the debugger allocated in the process, which is filled with zeros.
func (r *Relay) allocated(packet, reply string) {
	address, err := strconv.ParseUint(reply, 16, 64)
	size, _, _ := strings.Cut(packet[2:], ",")
	length, sizeErr := strconv.ParseUint(size, 16, 32)
	if err != nil || sizeErr != nil || address == 0 {
		return
	}
	r.owned = append(r.owned, addressRange{address, address + length})
	if address%relayPassingBlock == 0 && length <= relayZeroMost {
		for start := address; start+relayPassingBlock <= address+length; start += relayPassingBlock {
			r.passing[start] = make([]byte, relayPassingBlock)
		}
	}
	clear(r.regions)
	clear(r.replies)
}

// keepRegion keeps what is told of a region for longer than a stop when the process does not
// change it as it runs: an image's code, a stack, and what the debugger allocated.
func (r *Relay) keepRegion(packet, reply string) {
	all := fields(reply)
	start, startErr := strconv.ParseUint(firstField(all, "start"), 16, 64)
	size, sizeErr := strconv.ParseUint(firstField(all, "size"), 16, 64)
	if startErr != nil || sizeErr != nil || firstField(all, "permissions") == "" {
		return
	}
	address, _ := strconv.ParseUint(packet[len("qMemoryRegionInfo:"):], 16, 64)
	if r.isFixed(address, address+1) || r.isOwned(address, address+1) || strings.Contains(firstField(all, "type"), "stack") && size > 0 && address >= start {
		r.regions[packet] = reply
	}
}

// write writes memory: not at all where the bytes are there already, and without waiting
// where the debugger allocated the memory itself.
func (r *Relay) write(packet string) (reply string, answered bool, err error) {
	at, rest, _ := strings.Cut(packet[1:], ",")
	size, text, _ := strings.Cut(rest, ":")
	address, addressErr := strconv.ParseUint(at, 16, 64)
	length, lengthErr := strconv.ParseUint(size, 16, 32)
	data, dataErr := hex.DecodeString(text)
	if addressErr != nil || lengthErr != nil || dataErr != nil || uint64(len(data)) != length {
		reply, err = r.ask(packet)
		r.forget()
		return reply, true, err
	}
	same := length > 0
	for start := address &^ (relayPassingBlock - 1); start < address+length; start += relayPassingBlock {
		held := r.passing[start]
		if held == nil {
			// One on its way was read before the write and would be out of date.
			delete(r.pending, blockRequest(start, relayPassingBlock))
			same = false
			continue
		}
		low, high := max(start, address), min(start+relayPassingBlock, address+length)
		part := data[low-address : high-address]
		same = same && string(held[low-start:high-start]) == string(part)
		copy(held[low-start:], part)
	}
	for start := address &^ (relayConstantBlock - 1); start < address+length; start += relayConstantBlock {
		delete(r.constant, start)
	}
	if same {
		r.note(true, true, packet)
		r.kept.Add(1)
		return "OK", true, nil
	}
	if r.isOwned(address, address+length) {
		return "OK", true, r.post(packet)
	}
	if reply, err = r.ask(packet); reply != "OK" {
		r.forget()
	}
	return reply, true, err
}

// learn takes the images a reply lists.
func (r *Relay) learn(reply string) {
	var raw jsonImages
	if json.Unmarshal([]byte(reply), &raw) == nil && len(raw.Images) > 0 {
		images := raw.images()
		if len(images[0].Segments) == 0 {
			// Only their addresses are told, and more is asked for next.
			return
		}
		if err := r.findCache(images); err != nil {
			return
		}
		r.AddFixed(images)
		if r.Loading != nil {
			r.Loading(r, images)
		}
	}
}

func withoutFeature(reply, name string) string {
	features := strings.Split(reply, ";")
	return strings.Join(slices.DeleteFunc(features, func(feature string) bool { return strings.HasPrefix(feature, name) }), ";")
}

// resumes tells the packets that let the process run, which are answered when it stops.
func resumes(packet string) bool {
	switch packet[:min(len(packet), 1)] {
	case "c", "C", "s", "S":
		return true
	}
	return strings.HasPrefix(packet, "vCont;") || strings.HasPrefix(packet, "vAttach")
}

// onlyReads tells the packets that change nothing in the process or debugserver and answer
// the same until the process runs.
func onlyReads(packet string) bool {
	switch {
	case packet == "?", packet == "vCont?", strings.HasPrefix(packet, "p"), strings.HasPrefix(packet, "jThreadsInfo"), strings.HasPrefix(packet, "jGet"),
		strings.HasPrefix(packet, "jThreadExtendedInfo"):
		return true
	case strings.HasPrefix(packet, "qLaunchSuccess"), strings.HasPrefix(packet, "qSymbol"), strings.HasPrefix(packet, "qEcho"):
		return false
	}
	return strings.HasPrefix(packet, "q")
}

func (r *Relay) isFixed(start, end uint64) bool {
	return inRanges(r.fixed, start, end)
}

// findCache asks where the process's shared cache is, once it has libraries.
func (r *Relay) findCache(images []Image) error {
	if r.cacheLooked || len(images) < 3 {
		return nil
	}
	reply, err := r.ask(sharedCacheRequest)
	if err != nil {
		return err
	}
	var info struct {
		Base uint64 `json:"shared_cache_base_address"`
		UUID string `json:"shared_cache_uuid"`
		Size uint64 `json:"shared_cache_size"`
	}
	if !readsAs(reply, &info) || info.Base == 0 || info.Size == 0 {
		return nil
	}
	r.cacheLooked = true
	r.cache = addressRange{info.Base, info.Base + info.Size}
	if r.Blocks != nil && info.UUID != "" && info.Base%relayConstantBlock == 0 {
		r.code, r.data = r.Blocks(info.UUID, info.Base)
	}
	return nil
}

// keeper is what keeps a block of the shared cache that never changes.
func (r *Relay) keeper(start uint64) *Blocks {
	switch {
	case start < r.cache.start || start >= r.cache.end:
		return nil
	case inRanges(r.lasting, start, start+relayConstantBlock):
		return r.code
	}
	return r.data
}

// keptBlock answers a block of the shared cache from what is kept of it.
func (r *Relay) keptBlock(start uint64) []byte {
	if keeper := r.keeper(start); keeper != nil {
		return keeper.load(start - r.cache.start)
	}
	return nil
}

func (r *Relay) keepBlock(start uint64, data []byte) {
	if keeper := r.keeper(start); keeper != nil {
		keeper.store(start-r.cache.start, data)
	}
}

// findRegion asks once what may be done with the region of the shared cache an address is in:
// one that cannot be written never changes. The libraries a process has loaded are only some
// of the cache's, so what lies between two of them is told by nothing else.
func (r *Relay) findRegion(address uint64) error {
	if address < r.cache.start || address >= r.cache.end || inRanges(r.mapped, address, address+1) {
		return nil
	}
	packet := "qMemoryRegionInfo:" + strconv.FormatUint(address, 16)
	reply, err := r.ask(packet)
	if err != nil {
		return err
	}
	all := fields(reply)
	start, startErr := strconv.ParseUint(firstField(all, "start"), 16, 64)
	size, sizeErr := strconv.ParseUint(firstField(all, "size"), 16, 64)
	if startErr != nil || sizeErr != nil || address < start || address-start >= size {
		// Not asked for again.
		start, size = address&^(relayConstantBlock-1), relayConstantBlock
	}
	region := addressRange{max(start, r.cache.start), min(start+size, r.cache.end)}
	r.mapped = joinRanges(append(r.mapped, region))
	permissions := firstField(all, "permissions")
	if permissions == "" || strings.Contains(permissions, "w") {
		return nil
	}
	r.fixed = joinRanges(append(r.fixed, region))
	if strings.Contains(permissions, "x") {
		r.lasting = joinRanges(append(r.lasting, region))
	}
	return nil
}

// blockOf is the block an address is in.
func (r *Relay) blockOf(address uint64) (start uint64, constant bool) {
	if start = address &^ (relayConstantBlock - 1); r.isFixed(start, start+relayConstantBlock) {
		return start, true
	}
	return address &^ (relayPassingBlock - 1), false
}

// gather has the blocks that hold ranges of memory, asking for all it lacks at once.
func (r *Relay) gather(ranges []addressRange) error {
	before := len(r.outstanding)
	var wanted []string
	for _, it := range ranges {
		for next := it.start; next < it.end; {
			if err := r.findRegion(next); err != nil {
				return err
			}
			start, constant := r.blockOf(next)
			if !constant {
				if r.passing[start] == nil {
					wanted = append(wanted, blockRequest(start, relayPassingBlock))
					if err := r.prefetchBlock(start); err != nil {
						return err
					}
				}
				if r.isOwned(start, start+1) {
					r.used[start] = true
				}
				next = start + relayPassingBlock
				continue
			}
			next = start + relayConstantBlock
			if r.constant[start] != nil {
				continue
			}
			if kept := r.keptBlock(start); kept != nil {
				r.constant[start] = kept
				continue
			}
			wanted = append(wanted, blockRequest(start, relayConstantBlock))
			if err := r.prefetchConstant(start); err != nil {
				return err
			}
			if next >= it.end {
				// Tables are read from their start to their end: the block after is on its
				// way by the time it is wanted.
				if err := r.prefetchConstant(next); err != nil {
					return err
				}
			}
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	if len(r.outstanding) > before {
		r.waited.Add(1)
	}
	return r.until(func() bool {
		return !slices.ContainsFunc(wanted, func(request string) bool { return r.pending[request] })
	})
}

// collect answers a range from the blocks held, or false when one is lacking.
func (r *Relay) collect(it addressRange) ([]byte, bool) {
	data := make([]byte, 0, it.end-it.start)
	for next := it.start; next < it.end; {
		start, constant := r.blockOf(next)
		held := r.passing[start]
		if constant {
			held = r.constant[start]
		}
		if held == nil {
			return nil, false
		}
		data = append(data, held[next-start:min(uint64(len(held)), it.end-start)]...)
		next = start + uint64(len(held))
	}
	return data, true
}

// readable tells whether a range is one the relay answers from blocks.
func (r *Relay) readable(it addressRange) bool {
	length := it.end - it.start
	return it.end > it.start && (length <= relayReadMost || length <= relayFixedMost && r.isFixed(it.start, it.end))
}

// memory answers a read of memory from the blocks held, reading the ones it lacks. known is
// false for a read the device has to answer itself: a long one, one that ends where nothing is
// mapped, or one that failed.
func (r *Relay) memory(packet string) (data []byte, known bool, err error) {
	ranges := parseRanges(packet[1:])
	if len(ranges) != 1 {
		return nil, false, nil
	}
	if err = r.findRegion(ranges[0].start); err != nil {
		return nil, false, err
	}
	if !r.readable(ranges[0]) {
		return nil, false, nil
	}
	waited := r.waited.Load()
	if err = r.gather(ranges); err != nil {
		return nil, false, err
	}
	if data, known = r.collect(ranges[0]); known && r.waited.Load() == waited {
		r.note(true, true, packet)
		r.kept.Add(1)
	}
	return data, known, nil
}

// memories answers a MultiMemRead, several short reads in one: the lengths read, and after a
// semicolon all the bytes.
func (r *Relay) memories(packet string) (reply string, known bool, err error) {
	text, isRanges := strings.CutPrefix(strings.TrimRight(packet, ";"), "MultiMemRead:ranges:")
	ranges := parseRanges(text)
	if !isRanges || len(ranges) == 0 || slices.ContainsFunc(ranges, func(it addressRange) bool { return !r.readable(it) }) {
		return "", false, nil
	}
	waited := r.waited.Load()
	if err = r.gather(ranges); err != nil {
		return "", false, err
	}
	var lengths, data strings.Builder
	for index, it := range ranges {
		part, held := r.collect(it)
		if !held {
			return "", false, nil
		}
		if index > 0 {
			lengths.WriteByte(',')
		}
		lengths.WriteString(strconv.FormatInt(int64(len(part)), 16))
		data.Write(part)
	}
	if r.waited.Load() == waited {
		r.note(true, true, packet)
		r.kept.Add(1)
	}
	return lengths.String() + ";" + data.String(), true, nil
}

// parseRanges reads addresses and lengths, in turns and in hexadecimal.
func parseRanges(text string) []addressRange {
	parts := strings.Split(text, ",")
	if len(parts)%2 != 0 {
		return nil
	}
	out := make([]addressRange, 0, len(parts)/2)
	for ; len(parts) > 0; parts = parts[2:] {
		address, addressErr := strconv.ParseUint(strings.TrimPrefix(parts[0], "0x"), 16, 64)
		length, lengthErr := strconv.ParseUint(strings.TrimPrefix(parts[1], "0x"), 16, 32)
		if addressErr != nil || lengthErr != nil || address+length < address {
			return nil
		}
		out = append(out, addressRange{address, address + length})
	}
	return out
}

// relayDebugger is the debugger's side of a relay.
type relayDebugger struct {
	conn   net.Conn
	reader *bufio.Reader

	access       sync.Mutex
	acknowledged bool
}

func (d *relayDebugger) setAcknowledged(on bool) {
	d.access.Lock()
	d.acknowledged = on
	d.access.Unlock()
}

func (d *relayDebugger) send(packet string) error {
	_, err := d.conn.Write(appendPacket(nil, []byte(packet)))
	return err
}

// next reads the debugger's next packet or interrupt.
func (d *relayDebugger) next() relayRead {
	for {
		first, err := d.reader.ReadByte()
		if err != nil {
			return relayRead{err: err}
		}
		switch first {
		case interruptByte:
			return relayRead{interrupt: true}
		case packetStart:
			// A request ends at the first `#`, as debugserver reads it, and goes on as it is:
			// LLDB sends the empty arguments of jGetSharedCacheInfo, `{}`, without escaping
			// them, and taken for an escape the brace swallowed the end of the packet.
			payload, err := d.reader.ReadString(packetEnd)
			if err != nil {
				return relayRead{err: err}
			}
			payload = payload[:len(payload)-1]
			if _, err = d.reader.Discard(2); err != nil {
				return relayRead{err: err}
			}
			d.access.Lock()
			acknowledged := d.acknowledged
			d.access.Unlock()
			if acknowledged {
				if _, err = d.conn.Write([]byte{acknowledge}); err != nil {
					return relayRead{err: err}
				}
			}
			return relayRead{packet: payload}
		}
	}
}

// framePacket frames a request whose bytes are escaped already.
func framePacket(payload string) []byte {
	sum := byte(0)
	for index := range len(payload) {
		sum += payload[index]
	}
	out := make([]byte, 0, len(payload)+4)
	out = append(append(append(out, packetStart), payload...), packetEnd)
	return append(out, hexDigits[sum>>4], hexDigits[sum&0xf])
}
