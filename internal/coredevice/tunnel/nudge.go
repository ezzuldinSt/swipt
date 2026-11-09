package tunnel

import (
	"bytes"
	"encoding/binary"
	"sync"
	"sync/atomic"
	"time"
)

const (
	protocolTCP     = 6
	protocolICMPv6  = 58
	tcpHeaderLength = 20

	tcpFlagSyn = 0x02
	tcpFlagRst = 0x04
	tcpFlagAck = 0x10

	tcpOptionEnd = 0
	tcpOptionNop = 1
	tcpOptionMSS = 2

	icmpv6EchoRequest = 128
	icmpv6EchoReply   = 129
	icmpv6EchoLength  = 8
)

// While this side sends, the device's end of a tunnel now and then stops
// forwarding in both directions: its TCP acknowledgements, stamped when the
// device made them, arrive up to seconds later, and the segments sent
// meanwhile are acknowledged only then. In packets of 6000 bytes or more it
// happened within a few of them and lasted until something else was sent:
// retransmitting the segment did not end it, so a single AFC write of 200 KB
// or more never finished, while a request on another connection, or one small
// packet, ended it some 50 ms later. In packets of up to 4096 bytes it
// happened a few times in 20 MB and ended by itself after 0.5-3 s. The
// tunnel's outer connection had delivered everything meanwhile, with nothing
// in flight, and the stall was the same reached straight at the device's
// address, with and without an acknowledgement for every outer segment, and
// through usbmuxd. The device's log showed its own TCP holding the
// connection on the tunnel's interface, and afcd waiting for the rest of the
// write (iPhone18,2, iOS 27.0.1 24A446 on Wi-Fi; TestDeviceUpload and
// TestDeviceUploadLog show it, and carry the numbers).
//
// Two things keep it short. This side sends the device packets of at most
// maxSendPacket bytes, by lowering the segment size the device offers in its
// SYN; the device's own packets keep the tunnel's MTU. And when the device
// has not acknowledged more than owedEnough bytes and stays silent for
// nudgeAfter, this side sends it an echo request by itself, again every
// nudgeEvery, half as often after each nudgeBurst of them. With both, 20 MB
// went up at 1.6-2.5 MB/s over an access point that carries about 2.5, with
// the nudges alone at 2.1, and with the short packets alone at 0.6-1.4.
const (
	maxSendPacket = 4096
	sendMSS       = maxSendPacket - ipv6HeaderLength - tcpHeaderLength

	owedEnough = 2048
	// A flow this side has sent nothing on for owedFor is taken to have ended.
	owedFor = 10 * time.Second

	nudgeAfter   = 30 * time.Millisecond
	nudgeEvery   = 60 * time.Millisecond
	nudgeBurst   = 8
	nudgeLongest = time.Second

	// nudgeIdentifier marks the echo requests of this file, and their replies.
	nudgeIdentifier = 0x5377
)

// clampMSS lowers the maximum segment size a SYN offers to sendMSS, so that
// this side's network stack sends no longer segments on that connection.
func clampMSS(packet []byte) {
	if len(packet) < ipv6HeaderLength+tcpHeaderLength || packet[6] != protocolTCP {
		return
	}
	tcp := packet[ipv6HeaderLength:]
	if tcp[13]&tcpFlagSyn == 0 {
		return
	}
	offset := int(tcp[12]>>4) * 4
	if offset < tcpHeaderLength || offset > len(tcp) {
		return
	}
	for options := tcp[tcpHeaderLength:offset]; len(options) > 0; {
		switch kind := options[0]; {
		case kind == tcpOptionEnd:
			return
		case kind == tcpOptionNop:
			options = options[1:]
			continue
		case len(options) < 2 || int(options[1]) < 2 || int(options[1]) > len(options):
			return
		case kind == tcpOptionMSS && options[1] == 4:
			offered := binary.BigEndian.Uint16(options[2:])
			if offered <= sendMSS {
				return
			}
			binary.BigEndian.PutUint16(options[2:], sendMSS)
			// RFC 1624 updates a checksum for one changed 16-bit word.
			sum := uint32(^binary.BigEndian.Uint16(tcp[16:])) + uint32(^offered) + sendMSS
			sum = sum&0xffff + sum>>16
			sum = sum&0xffff + sum>>16
			binary.BigEndian.PutUint16(tcp[16:], ^uint16(sum))
			return
		}
		options = options[options[1]:]
	}
}

// owed is the data this side sent on one TCP flow that the device has yet to
// acknowledge: the sequence numbers it runs between.
type owed struct {
	from, to uint32
	// sent is when this side last sent data on the flow, and over since when
	// more than owedEnough bytes have been owed.
	sent, over time.Time
}

type nudger struct {
	access sync.Mutex
	// flows is keyed by this side's port and the device's.
	flows map[uint32]owed
	// active is the length of flows, for the paths that skip the lock.
	active atomic.Int32
	// heard is when a packet last arrived that was not the reply to a nudge,
	// in nanoseconds since the Unix epoch.
	heard atomic.Int64
	// wake is signalled when flows gets its first entry.
	wake chan struct{}
}

// segment reads the TCP header of an IPv6 packet without extension headers.
func segment(packet []byte) (ports uint32, sequence, acknowledged uint32, flags byte, payload int, ok bool) {
	if len(packet) < ipv6HeaderLength+tcpHeaderLength || packet[6] != protocolTCP {
		return 0, 0, 0, 0, 0, false
	}
	tcp := packet[ipv6HeaderLength:]
	offset := int(tcp[12]>>4) * 4
	if offset < tcpHeaderLength || offset > len(tcp) {
		return 0, 0, 0, 0, 0, false
	}
	return binary.BigEndian.Uint32(tcp[0:]), binary.BigEndian.Uint32(tcp[4:]), binary.BigEndian.Uint32(tcp[8:]), tcp[13], len(tcp) - offset, true
}

// sent notes the data an outbound packet carries. A SYN or RST starts or
// ends a connection, which owes nothing then.
func (n *nudger) sent(packet []byte, now time.Time) {
	ports, sequence, _, flags, payload, isTCP := segment(packet)
	if !isTCP || (payload == 0 && flags&(tcpFlagSyn|tcpFlagRst) == 0) {
		return
	}
	n.access.Lock()
	defer n.access.Unlock()
	if flags&(tcpFlagSyn|tcpFlagRst) != 0 {
		n.forget(ports)
		return
	}
	end := sequence + uint32(payload)
	flow, known := n.flows[ports]
	switch {
	case !known:
		flow = owed{from: sequence, to: end}
	case int32(end-flow.to) > 0:
		flow.to = end
	}
	flow.sent = now
	if flow.over.IsZero() && flow.to-flow.from > owedEnough {
		flow.over = now
	}
	if n.flows == nil {
		n.flows = make(map[uint32]owed)
	}
	n.flows[ports] = flow
	n.active.Store(int32(len(n.flows)))
	if !known && len(n.flows) == 1 {
		select {
		case n.wake <- struct{}{}:
		default:
		}
	}
}

// received notes what an inbound packet acknowledges.
func (n *nudger) received(packet []byte) {
	if n.active.Load() == 0 {
		return
	}
	ports, _, acknowledged, flags, _, isTCP := segment(packet)
	if !isTCP || flags&(tcpFlagAck|tcpFlagSyn|tcpFlagRst) == 0 {
		return
	}
	ports = ports<<16 | ports>>16
	n.access.Lock()
	defer n.access.Unlock()
	flow, known := n.flows[ports]
	switch {
	case !known:
	case flags&(tcpFlagSyn|tcpFlagRst) != 0 || int32(acknowledged-flow.to) >= 0:
		n.forget(ports)
	case int32(acknowledged-flow.from) > 0:
		flow.from = acknowledged
		if flow.to-flow.from <= owedEnough {
			flow.over = time.Time{}
		}
		n.flows[ports] = flow
	}
}

func (n *nudger) forget(ports uint32) {
	delete(n.flows, ports)
	n.active.Store(int32(len(n.flows)))
}

// owes answers whether the device has data to acknowledge on any flow, and
// since when on one of them it has been more than owedEnough; the time is
// zero when on none.
func (n *nudger) owes(now time.Time) (any bool, over time.Time) {
	n.access.Lock()
	defer n.access.Unlock()
	for ports, flow := range n.flows {
		if now.Sub(flow.sent) > owedFor {
			n.forget(ports)
			continue
		}
		if !flow.over.IsZero() && (over.IsZero() || flow.over.Before(over)) {
			over = flow.over
		}
	}
	return len(n.flows) > 0, over
}

// nudge builds an echo request from the tunnel's client to its server.
func (t *Tunnel) nudge(sequence uint16) []byte {
	packet := make([]byte, ipv6HeaderLength+icmpv6EchoLength)
	packet[0] = 0x60
	binary.BigEndian.PutUint16(packet[4:], icmpv6EchoLength)
	packet[6] = protocolICMPv6
	packet[7] = 64
	server := t.parameters.ServerAddress.As16()
	copy(packet[8:24], t.clientAddress[:])
	copy(packet[24:40], server[:])
	echo := packet[ipv6HeaderLength:]
	echo[0] = icmpv6EchoRequest
	binary.BigEndian.PutUint16(echo[4:], nudgeIdentifier)
	binary.BigEndian.PutUint16(echo[6:], sequence)
	// RFC 4443 section 2.3 sums the pseudo-header of RFC 8200 section 8.1,
	// the addresses, the length and the next header, with the message.
	sum := uint32(icmpv6EchoLength + protocolICMPv6)
	for offset := 8; offset < len(packet); offset += 2 {
		sum += uint32(binary.BigEndian.Uint16(packet[offset:]))
	}
	sum = sum&0xffff + sum>>16
	sum = sum&0xffff + sum>>16
	binary.BigEndian.PutUint16(echo[2:], ^uint16(sum))
	return packet
}

// nudgeReply reports whether an inbound packet answers a nudge.
func (t *Tunnel) nudgeReply(packet []byte) bool {
	if len(packet) != ipv6HeaderLength+icmpv6EchoLength || packet[6] != protocolICMPv6 {
		return false
	}
	echo := packet[ipv6HeaderLength:]
	return echo[0] == icmpv6EchoReply && binary.BigEndian.Uint16(echo[4:]) == nudgeIdentifier &&
		bytes.Equal(packet[24:40], t.clientAddress[:])
}

// nudgeLoop sends the nudges, see maxSendPacket.
func (t *Tunnel) nudgeLoop() {
	n := &t.nudges
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	var sequence uint16
	for {
		select {
		case <-t.done:
			return
		case <-n.wake:
		}
		// nudged is when the last nudge went out, and count how many did
		// since a packet last arrived.
		var nudged time.Time
		count := 0
		for {
			now := time.Now()
			owing, over := n.owes(now)
			if !owing {
				break
			}
			due := now.Add(nudgeAfter)
			if !over.IsZero() {
				heard := time.Unix(0, n.heard.Load())
				if heard.After(nudged) {
					count = 0
				}
				if count == 0 {
					if heard.Before(over) {
						heard = over
					}
					due = heard.Add(nudgeAfter)
				} else {
					due = nudged.Add(min(nudgeEvery<<min(count/nudgeBurst, 8), nudgeLongest))
				}
			}
			if wait := due.Sub(now); wait > 0 {
				timer.Reset(wait)
				select {
				case <-t.done:
					return
				case <-timer.C:
				}
				continue
			}
			sequence++
			packet := t.nudge(sequence)
			if observe := observer.Load(); observe != nil {
				(*observe)(false, packet)
			}
			if !t.write(packet) {
				return
			}
			nudged = time.Now()
			count++
		}
	}
}
