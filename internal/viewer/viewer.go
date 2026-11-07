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
	frameWait = time.Second
	// The longest gesture taken from the page, and the most samples in it.
	gestureLimit  = 10 * time.Second
	sampleLimit   = 600
	requestLimit  = 64 << 10
	minimumGap    = 4 * time.Millisecond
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

// Input acts on the device.
type Input interface {
	Touch(ctx context.Context, fingers [][]device.TouchSample) error
	Button(ctx context.Context, name string) error
}

type Options struct {
	Frames Frames
	Input  Input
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
	case "/input":
		v.input(w, r)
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
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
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

// gesture is what the page sends: a finger's path in points, its times in milliseconds from
// its first sample, or a button.
type gesture struct {
	Kind    string       `json:"kind"`
	Samples [][3]float64 `json:"samples"`
	Button  string       `json:"button"`
}

var buttons = map[string]bool{"home": true, "power": true, "appSwitcher": true, "volumeUp": true, "volumeDown": true}

func (v *viewer) input(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "input is sent with POST", http.StatusMethodNotAllowed)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "input is JSON", http.StatusUnsupportedMediaType)
		return
	}
	var it gesture
	if err := json.NewDecoder(io.LimitReader(r.Body, requestLimit)).Decode(&it); err != nil {
		http.Error(w, "the input is not valid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	var err error
	switch it.Kind {
	case "touch":
		var fingers [][]device.TouchSample
		if fingers, err = touchPath(it.Samples); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		err = v.options.Input.Touch(r.Context(), fingers)
	case "button":
		if !buttons[it.Button] {
			http.Error(w, "unknown button "+strconv.Quote(it.Button), http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), buttonTimeout)
		defer cancel()
		err = v.options.Input.Button(ctx, it.Button)
	default:
		http.Error(w, "unknown input "+strconv.Quote(it.Kind), http.StatusBadRequest)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// touchPath turns the page's samples into one finger's path: times from 0, never going back,
// at least minimumGap apart, within gestureLimit; a path of one sample becomes a tap.
func touchPath(samples [][3]float64) ([][]device.TouchSample, error) {
	if len(samples) == 0 || len(samples) > sampleLimit {
		return nil, errors.New("a touch has 1 to " + strconv.Itoa(sampleLimit) + " samples")
	}
	path := make([]device.TouchSample, 0, len(samples)+1)
	start := samples[0][2]
	var last time.Duration
	for index, sample := range samples {
		for _, value := range sample {
			if math.IsNaN(value) || math.IsInf(value, 0) {
				return nil, errors.New("a touch sample is not a number")
			}
		}
		at := time.Duration((sample[2] - start) * float64(time.Millisecond))
		if index > 0 && at < last+minimumGap {
			at = last + minimumGap
		}
		if at > gestureLimit {
			return nil, errors.New("a touch lasts at most " + gestureLimit.String())
		}
		path = append(path, device.TouchSample{X: sample[0], Y: sample[1], T: at})
		last = at
	}
	if len(path) == 1 {
		path = append(path, device.TouchSample{X: path[0].X, Y: path[0].Y, T: 80 * time.Millisecond})
	}
	return [][]device.TouchSample{path}, nil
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
