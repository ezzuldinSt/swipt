package lockdown

import (
	"context"
	"net"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	"github.com/swipt-automation/swipt/internal/coredevice/rsd"
)

// HeartbeatService is how a device tells that a host on the network is still there: it sends
// Marco about every 10 s, and the host answers Polo.
//
// The services lockdownd starts for a host on the network register with heartbeatd, which ends
// them at once when it has no heartbeat of that host. Lockdown answers all the same: sessions
// and StartService succeed, and CoreDeviceProxy and installation_proxy hang up in the
// millisecond heartbeatd logs "Invalidating service watcher". With a heartbeat held on a
// connection of its own they stay, for as long as it goes on.
//
// A device keeps one heartbeat per host, by the pair record, whichever program holds it. A new
// one replaces the one before ("Replacing old hostWatcher"), and what was started under that
// ends 4 to 10 s later. A heartbeat of a host that left counts until its next beat is due.
// Apple Mobile Device Service holds one for a device it lists on the network (iPhone18,2, iOS
// 27.0.1 24A446 on Wi-Fi, by the device's own log).
const HeartbeatService = "com.apple.mobile.heartbeat"

const (
	heartbeatPatience = 8 * time.Second
	// heartbeatSilence is how long the device may send nothing before the connection counts
	// as dead. Its beats came 10.7 s apart.
	heartbeatSilence = 35 * time.Second
)

// A Heartbeat answers a device's beats until it is closed or the device ends it.
type Heartbeat struct {
	conn  net.Conn
	beats *rsd.PlistConn
	done  chan struct{}
	err   error
	close sync.Once
}

// StartHeartbeat begins this host's heartbeat in place of any other program's, and returns
// once the first beat is answered, after which the device keeps what it starts for this host.
func StartHeartbeat(ctx context.Context, record *PairRecord, dial Dialer, logger logger.ContextLogger) (*Heartbeat, error) {
	conn, err := DialService(ctx, record, dial, HeartbeatService, logger)
	if err != nil {
		return nil, err
	}
	h := &Heartbeat{conn: conn, beats: rsd.NewPlistConn(conn), done: make(chan struct{})}
	end := context.AfterFunc(ctx, func() { conn.Close() })
	err = h.answer(heartbeatPatience)
	if !end() && err == nil {
		err = context.Cause(ctx)
	}
	if err != nil {
		conn.Close()
		return nil, E.Cause(err, "answer the device's heartbeat")
	}
	go h.run()
	return h, nil
}

func (h *Heartbeat) answer(patience time.Duration) error {
	// A connection that takes no deadline is closed, of which the read tells the reason.
	_ = h.conn.SetDeadline(time.Now().Add(patience))
	if _, err := h.beats.Receive(); err != nil {
		return err
	}
	return h.beats.Send(map[string]any{"Command": "Polo"})
}

func (h *Heartbeat) run() {
	defer close(h.done)
	defer h.conn.Close()
	for {
		if h.err = h.answer(heartbeatSilence); h.err != nil {
			return
		}
	}
}

// Done is closed when the heartbeat ended, and Err tells why then: io.EOF when the device ended
// it, as it does when another program of this host begins one.
func (h *Heartbeat) Done() <-chan struct{} {
	return h.done
}

func (h *Heartbeat) Err() error {
	<-h.done
	return h.err
}

func (h *Heartbeat) Close() {
	h.close.Do(func() { h.conn.Close() })
	<-h.done
}
