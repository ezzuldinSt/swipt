package viewer

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/swipt-automation/swipt/internal/device"
	"github.com/swipt-automation/swipt/internal/graphics/clock"
	"github.com/swipt-automation/swipt/internal/graphics/feed"

	"github.com/coder/websocket"
)

// The socket carries the stream to the page as the device sent it, which the page decodes with
// WebCodecs, and the page's pointer and buttons back as they happen.
//
// A video message is binary: a header of sampleHeader bytes, big-endian, then the access unit
// as an Annex B byte stream.
//
//	0      kind, 1
//	1      flags: 1 keyframe, 2 a configuration follows the header, 4 the unit may change the
//	       picture (a unit that codes nothing repeats the picture before it)
//	2      quarter turns clockwise that make the picture upright
//	4..8   sequence number
//	8..16  arrival of the unit's first packet, in milliseconds since the epoch on the precise clock
//	16..24 when the unit was complete and passed on
//	24..32 when the message was written to the socket
//	32..36 the unit's RTP timestamp, the device's capture time at 24 kHz (feed's rtpClock)
//	36..40 reserved
//
// A configuration, before a keyframe whose codec or size changed, is a 16-bit length and the
// JSON of sampleConfig. Every other message is JSON text with its kind in "t".
const (
	sampleHeader    = 40
	sampleKind      = 1
	flagKey         = 1
	flagConfig      = 2
	flagChanged     = 4
	outgoing        = 64
	socketReadLimit = 4096
	// streamRetry is how long a socket whose stream did not open stays before it closes for
	// the page to try again, and writeLimit how long one message may take to send.
	streamRetry = 2 * time.Second
	writeLimit  = 10 * time.Second
	// endedNotice is how long the socket stays after its stream ended, for the page to be told.
	endedNotice = 200 * time.Millisecond
	// keyFrameGap is the least time between the keyframes a page asks the device for.
	keyFrameGap = 500 * time.Millisecond
)

type sampleConfig struct {
	Codec  string `json:"codec"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type outbound struct {
	kind   websocket.MessageType
	data   []byte
	sample bool
}

// command is a message from the page.
type command struct {
	T    string  `json:"t"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	Name string  `json:"name"`
	C    float64 `json:"c"`
	On   bool    `json:"on"`
}

var buttons = map[string]bool{"home": true, "power": true, "appSwitcher": true, "volumeUp": true, "volumeDown": true}

type socket struct {
	viewer *viewer
	conn   *websocket.Conn
	out    chan outbound
	units  UnitStream
	// video tells whether the page decodes the stream; restart makes the relay wait for a
	// keyframe again, and resend the configuration with it.
	video, restart, tiled atomic.Bool
	keyAsked              atomic.Int64
	// The relay and what the page was last configured with belong to the feed's decoding
	// goroutine, which calls unit.
	relay    feed.Relay
	config   sampleConfig
	sequence uint32
}

func (v *viewer) socket(w http.ResponseWriter, r *http.Request) {
	// Accept refuses an Origin other than the request's host, so another site's page cannot
	// open the socket even with the token.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(socketReadLimit)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	s := &socket{viewer: v, conn: conn, out: make(chan outbound, outgoing)}
	go s.write(ctx, cancel)
	if v.options.Units != nil {
		units, err := v.options.Units(ctx)
		if err != nil {
			s.send(ctx, map[string]any{"t": "error", "message": "the screen: " + err.Error()})
			// The page connects again when its socket closes, and that is how it gets the
			// stream once it opens: kept open, this socket had none for good, and the page
			// showed the error until it was loaded again.
			select {
			case <-time.After(streamRetry):
			case <-ctx.Done():
			}
			return
		} else {
			defer units.Release()
			s.units = units
			geometry := units.Geometry()
			scale := max(geometry.Scale, 1)
			s.send(ctx, map[string]any{
				"t": "screen", "width": float64(geometry.Width) / scale, "height": float64(geometry.Height) / scale,
				"pixelWidth": geometry.Width, "pixelHeight": geometry.Height,
			})
			defer units.Listen(s.unit)()
			// A stream that ends, as when the phone goes out of reach, sends nothing more,
			// and the page kept its last picture as if the screen stood still. The socket
			// closes with it: the page then connects again, and opens a stream again.
			go func() {
				select {
				case <-units.Ended():
					s.send(ctx, map[string]any{"t": "error", "message": "the screen's stream ended; connecting again"})
					select {
					case <-time.After(endedNotice):
					case <-ctx.Done():
					}
					cancel()
				case <-ctx.Done():
				}
			}()
		}
	}
	s.read(ctx)
}

// write sends the messages in order; a sample is stamped as it goes.
func (s *socket) write(ctx context.Context, cancel context.CancelFunc) {
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return
		case message := <-s.out:
			if message.sample {
				binary.BigEndian.PutUint64(message.data[24:], math.Float64bits(clock.Now()))
			}
			// A page that reads nothing, as one whose computer sleeps, is let go: its write
			// would wait without end, with the stream held open for it.
			writing, done := context.WithTimeout(ctx, writeLimit)
			err := s.conn.Write(writing, message.kind, message.data)
			done()
			if err != nil {
				return
			}
		}
	}
}

// send queues a JSON message, waiting while the queue is full.
func (s *socket) send(ctx context.Context, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		return
	}
	select {
	case s.out <- outbound{kind: websocket.MessageText, data: data}:
	case <-ctx.Done():
	}
}

// askKeyFrame asks the device for a keyframe, at most once a keyFrameGap.
func (s *socket) askKeyFrame() {
	now := time.Now().UnixNano()
	last := s.keyAsked.Load()
	if now-last < int64(keyFrameGap) || !s.keyAsked.CompareAndSwap(last, now) {
		return
	}
	s.units.RequestKeyFrame()
}

// unit passes an access unit on; it runs on the feed's decoding goroutine, so it never waits.
func (s *socket) unit(unit *feed.AccessUnit) {
	if !s.video.Load() {
		return
	}
	if s.restart.Swap(false) {
		s.relay.Restart()
		s.config = sampleConfig{}
	}
	sample, state := s.relay.Push(nil, unit)
	switch state {
	case feed.RelayTiled:
		if s.tiled.CompareAndSwap(false, true) {
			select {
			case s.out <- outbound{kind: websocket.MessageText, data: []byte(`{"t":"tiled"}`)}:
			default:
			}
		}
		return
	case feed.RelayWaiting:
		// A page that takes nothing gets no key frame either: asking for one twice a second
		// for as long as it stalls made every other viewer and the decoder pay for them.
		if len(s.out) < cap(s.out) {
			s.askKeyFrame()
		}
		return
	}
	complete := clock.Now()
	var config []byte
	if next := (sampleConfig{Codec: sample.Codec, Width: sample.Width, Height: sample.Height}); sample.Key && next != s.config {
		config, _ = json.Marshal(next)
		s.config = next
	}
	size := sampleHeader + len(sample.Data)
	if config != nil {
		size += 2 + len(config)
	}
	data := make([]byte, sampleHeader, size)
	data[0] = sampleKind
	if sample.Key {
		data[1] |= flagKey
	}
	if unit.Info.Changed() {
		data[1] |= flagChanged
	}
	data[2] = byte(sample.Turns)
	s.sequence++
	binary.BigEndian.PutUint32(data[4:], s.sequence)
	binary.BigEndian.PutUint64(data[8:], math.Float64bits(unit.Arrival))
	binary.BigEndian.PutUint64(data[16:], math.Float64bits(complete))
	binary.BigEndian.PutUint32(data[32:], unit.RTPTimestamp)
	if config != nil {
		data[1] |= flagConfig
		data = binary.BigEndian.AppendUint16(data, uint16(len(config)))
		data = append(data, config...)
	}
	data = append(data, sample.Data...)
	select {
	case s.out <- outbound{kind: websocket.MessageBinary, data: data, sample: true}:
	default:
		// The page fell behind: drop to the next keyframe rather than queue up delay.
		s.relay.Restart()
		s.config = sampleConfig{}
		s.askKeyFrame()
	}
}

// read acts on the page's messages until the socket closes. A finger held when it closes lifts.
func (s *socket) read(ctx context.Context) {
	var finger Finger
	var last device.Point
	defer func() {
		if finger != nil {
			finger.Lift(last)
		}
	}()
	for {
		kind, data, err := s.conn.Read(ctx)
		if err != nil {
			return
		}
		var it command
		if kind != websocket.MessageText || json.Unmarshal(data, &it) != nil {
			continue
		}
		at := device.Point{X: max(it.X, 0), Y: max(it.Y, 0)}
		switch it.T {
		case "ping":
			s.send(ctx, map[string]any{"t": "pong", "c": it.C, "s": clock.Now()})
		case "video":
			if s.units == nil {
				continue
			}
			s.video.Store(it.On)
			if it.On {
				s.restart.Store(true)
				s.askKeyFrame()
			}
		case "key":
			if s.units != nil {
				s.restart.Store(true)
				s.askKeyFrame()
			}
		case "down":
			if finger != nil {
				finger.Lift(last)
			}
			finger, last = s.viewer.options.Input.Press(ctx, at), at
			go s.watch(ctx, finger, time.Now())
		case "move":
			if finger != nil {
				finger.Move(at)
				last = at
			}
		case "up":
			if finger != nil {
				finger.Lift(at)
				finger = nil
			}
		case "button":
			if !buttons[it.Name] {
				continue
			}
			go func(name string) {
				buttonContext, cancel := context.WithTimeout(ctx, buttonTimeout)
				defer cancel()
				if err := s.viewer.options.Input.Button(buttonContext, name); err != nil && ctx.Err() == nil {
					s.send(ctx, map[string]any{"t": "error", "message": err.Error()})
				}
			}(it.Name)
		}
	}
}

// watch tells the page when its press reached the device, as the time from its message to the
// event going out, and when a touch failed, such as on a locked phone.
func (s *socket) watch(ctx context.Context, finger Finger, asked time.Time) {
	select {
	case <-finger.Pressed():
		if sent := finger.PressedAt(); !sent.IsZero() {
			s.send(ctx, map[string]any{"t": "pressed", "ms": float64(sent.Sub(asked)) / float64(time.Millisecond)})
		}
	case <-ctx.Done():
		return
	}
	select {
	case <-finger.Done():
	case <-ctx.Done():
		return
	}
	if err := finger.Err(); err != nil && ctx.Err() == nil {
		s.send(ctx, map[string]any{"t": "error", "message": err.Error()})
	}
}
