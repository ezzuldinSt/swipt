// Package viewer serves a live view of the device's screen to a browser on this computer, and
// passes the clicks and drags made on it back to the device: a page, the screen as an MJPEG
// stream, and an input endpoint. It answers only requests addressed to a loopback host that
// carry its token, since any page open in a browser on this computer can reach 127.0.0.1.
package viewer

import (
	"bytes"
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"html/template"
	"image"
	"image/jpeg"
	"io"
	"math"
	"mime/multipart"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/swipt-automation/swipt/internal/device"
	"github.com/swipt-automation/swipt/internal/graphics/feed"
	"github.com/swipt-automation/swipt/internal/graphics/raster"
	"github.com/swipt-automation/swipt/internal/log"
)

// Path is where the viewer is served; the stream, the screen size and the input are under it.
const Path = "/viewer"

const (
	defaultFPS   = 20
	maximumFPS   = 30
	defaultScale = 1.5
	jpegQuality  = 75
	// frameWait bounds the wait for a new frame, so a still screen is sent again now and then
	// and a closed page is noticed.
	frameWait     = time.Second
	buttonTimeout = 15 * time.Second
)

// Lease is a hold on the live feed: the frames after the one last answered.
type Lease interface {
	Latest(ctx context.Context) (*raster.Image, error)
	Next(ctx context.Context, until time.Time) (*raster.Image, error)
	Release()
}

// Frames opens the live feed.
type Frames func(ctx context.Context) (Lease, error)

// UnitStream holds the screen's stream open and passes its access units on, for a page that
// decodes the stream itself.
type UnitStream interface {
	Geometry() feed.Geometry
	// Listen calls listener with every access unit on the feed's decoding goroutine, which it
	// must not hold up, until the answered function is called.
	Listen(listener func(*feed.AccessUnit)) func()
	// Ended is closed when the stream ends; no unit comes after it.
	Ended() <-chan struct{}
	RequestKeyFrame()
	Release()
}

// Units opens the screen's stream for a page.
type Units func(ctx context.Context) (UnitStream, error)

// Finger is a touch held on the screen (device.HeldTouch).
type Finger interface {
	Move(at device.Point)
	Lift(at device.Point)
	// Pressed is closed once the finger's first event went to the device, or the touch
	// failed before it; PressedAt then tells when.
	Pressed() <-chan struct{}
	PressedAt() time.Time
	Done() <-chan struct{}
	Err() error
}

// Input acts on the device.
type Input interface {
	// Press puts a finger down at once; its events go to the device in order as they come.
	Press(ctx context.Context, at device.Point) Finger
	Button(ctx context.Context, name string) error
}

type Options struct {
	// Frames gives the decoded frames, which a page that cannot decode the stream gets as JPEG.
	Frames Frames
	// Units gives the stream itself, which a page decodes with WebCodecs.
	Units Units
	Input Input
	// Token is what every request must carry, as its token query parameter.
	Token  string
	Logger log.ContextLogger
}

type viewer struct {
	options Options
}

// New answers the requests under Path.
func New(options Options) http.Handler {
	return &viewer{options: options}
}

//go:embed page.html
var pageSource string

var page = template.Must(template.New("page").Parse(pageSource))

func (v *viewer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !loopback(r.Host) {
		http.Error(w, "the viewer answers only on this computer's loopback address", http.StatusForbidden)
		return
	}
	if v.options.Token == "" || subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("token")), []byte(v.options.Token)) != 1 {
		http.Error(w, "the viewer needs its token", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch strings.TrimPrefix(r.URL.Path, Path) {
	case "", "/":
		v.page(w, r)
	case "/stream":
		v.stream(w, r)
	case "/screen":
		v.screen(w, r)
	case "/socket":
		v.socket(w, r)
	default:
		http.NotFound(w, r)
	}
}

// loopback holds for a Host header naming this computer's loopback address, which a page of
// another site cannot send even through a DNS name that resolves to 127.0.0.1.
func loopback(hostPort string) bool {
	host, _, err := net.SplitHostPort(hostPort)
	if err != nil {
		host = hostPort
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (v *viewer) page(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "the page is read with GET", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// The host is a loopback one (ServeHTTP), which the socket's address repeats.
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self' ws://"+r.Host+"; frame-ancestors 'none'")
	_ = page.Execute(w, struct{ Token, Base string }{v.options.Token, Path + "/"})
}

// screen answers the screen's size in points, which input coordinates use.
func (v *viewer) screen(w http.ResponseWriter, r *http.Request) {
	lease, err := v.options.Frames(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer lease.Release()
	frame, err := lease.Latest(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer frame.Release()
	writeJSON(w, http.StatusOK, map[string]float64{"width": frame.Width(), "height": frame.Height()})
}

// stream sends the screen as an MJPEG stream, which an img element shows as it arrives, at up
// to fps frames a second, scaled to scale pixels a point.
func (v *viewer) stream(w http.ResponseWriter, r *http.Request) {
	fps := queryNumber(r, "fps", defaultFPS, 1, maximumFPS)
	scale := queryNumber(r, "scale", defaultScale, 0.25, 3)
	ctx := r.Context()
	lease, err := v.options.Frames(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer lease.Release()
	boundary := multipart.NewWriter(io.Discard).Boundary()
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+boundary)
	w.WriteHeader(http.StatusOK)
	controller := http.NewResponseController(w)
	interval := time.Duration(float64(time.Second) / fps)
	var buffer bytes.Buffer
	_, err = io.WriteString(w, "--"+boundary+"\r\n")
	var frame *raster.Image
	if err == nil {
		frame, err = lease.Latest(ctx)
	}
	for err == nil && ctx.Err() == nil {
		if frame != nil {
			started := time.Now()
			buffer.Reset()
			err = encode(ctx, &buffer, frame, scale)
			frame.Release()
			if err != nil {
				break
			}
			if err = writePart(w, boundary, buffer.Bytes()); err != nil {
				break
			}
			if err = controller.Flush(); err != nil {
				break
			}
			if rest := interval - time.Since(started); rest > 0 {
				select {
				case <-ctx.Done():
				case <-time.After(rest):
				}
			}
		}
		frame, err = lease.Next(ctx, time.Now().Add(frameWait))
	}
	if frame != nil {
		frame.Release()
	}
	if err != nil && ctx.Err() == nil && !errors.Is(err, context.Canceled) && v.options.Logger != nil {
		v.options.Logger.Debug("viewer stream ended: ", err)
	}
}

func encode(ctx context.Context, w io.Writer, frame *raster.Image, scale float64) error {
	width := max(1, int(math.Round(frame.Width()*scale)))
	height := max(1, int(math.Round(frame.Height()*scale)))
	resized := frame
	if width != frame.PixelWidth() || height != frame.PixelHeight() {
		resized = frame.Resize(width, height)
		defer resized.Release()
	}
	return resized.UsePixels(ctx, func(pixels image.Image) error {
		return jpeg.Encode(w, pixels, &jpeg.Options{Quality: jpegQuality})
	})
}

// writePart writes a frame and the boundary after it at once, so that the browser shows the
// frame as soon as it arrives instead of when the next one begins.
func writePart(w io.Writer, boundary string, data []byte) error {
	header := "Content-Type: image/jpeg\r\nContent-Length: " + strconv.Itoa(len(data)) + "\r\n\r\n"
	if _, err := io.WriteString(w, header); err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\r\n--"+boundary+"\r\n")
	return err
}

func queryNumber(r *http.Request, name string, fallback, low, high float64) float64 {
	value, err := strconv.ParseFloat(r.URL.Query().Get(name), 64)
	if err != nil || math.IsNaN(value) {
		return fallback
	}
	return min(max(value, low), high)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
