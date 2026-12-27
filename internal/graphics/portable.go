//go:build !darwin || !cgo

package graphics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	goimage "image"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/automation"
	"github.com/swipt-automation/swipt/internal/device"
	"github.com/swipt-automation/swipt/internal/graphics/feed"
	"github.com/swipt-automation/swipt/internal/graphics/raster"
	"github.com/swipt-automation/swipt/internal/graphics/recognize"
	"github.com/swipt-automation/swipt/internal/jsc"
)

// Without the Objective-C engine, the calls run on internal/graphics/raster
// and internal/graphics/recognize, and the screen is read from the live feed
// of internal/graphics/feed, or with screenshots where it has no decoder.
type Graphics struct {
	options Options
	feed    *feed.Feed
	// shots keeps the newest screenshot while the feed proves it exact.
	shots   *shotCache
	access  sync.Mutex
	engines map[uint64]*engine
}

// engine keeps the prepared calls and the results of one JavaScript context
// until it takes them, like SWEngine.m, and the recordings it started, which
// stop when it closes.
type engine struct {
	access     sync.Mutex
	next       int64
	prepared   map[int64]*prepared
	objects    map[int64]any
	recordings map[*recordingSession]struct{}
	notes      map[string]bool
	closed     bool
}

type prepared struct {
	method    string
	arguments json.RawMessage
	objects   []any
}

// release gives up the holds the call took on its images.
func (p *prepared) release() {
	for _, object := range p.objects {
		if image, isImage := object.(*raster.Image); isImage {
			image.Release()
		}
	}
}

// The time between screenshots while a script watches the screen.
const watchInterval = 100 * time.Millisecond

var errEnded = &raster.Error{Name: raster.NameAbort, Message: "the JavaScript session ended"}

// bridge turns the Go functions into the native.graphics of SWNative.m: a
// failure the Go side answers becomes the TypeError, RangeError or
// DOMException of its name (SWJavaScriptFail), and a result object becomes a
// handle whose properties and methods are those of SWHandles.m.
const bridge = `(native => {
	const hosts = new WeakMap();
	const raise = ({ name, message }) => {
		if (name === "TypeError" || name === "RangeError") {
			return new globalThis[name](message);
		}
		if (typeof globalThis.DOMException === "function") {
			return new globalThis.DOMException(message, name);
		}
		return Object.assign(new Error(message), { name });
	};
	const check = result => {
		if (result !== null && typeof result === "object" && !hosts.has(result) && result.failure !== undefined) {
			throw raise(result.failure);
		}
		return result;
	};
	const adopt = host => {
		if (host === null || host === undefined) {
			return null;
		}
		const call = (name, ...args) => check(native.op(name, host, ...args));
		let facade;
		switch (call("kind")) {
		case "image": {
			const info = call("info");
			const derive = (name, ...args) => adopt(call(name, ...args));
			facade = {
				width: info.width, height: info.height, scale: info.scale, frame: info.frame,
				time: info.time ?? NaN, timestamp: info.timestamp ?? NaN,
				pixelWidth: info.pixelWidth, pixelHeight: info.pixelHeight,
				crop: (x, y, width, height) => derive("crop", x, y, width, height),
				resize: (width, height) => derive("resize", width, height),
				rotate: degrees => derive("rotate", degrees),
				grayscale: () => derive("grayscale"),
				threshold: level => derive("threshold", level),
				mask: (...range) => derive("mask", ...range),
				invert: () => derive("invert"),
				dilate: radius => derive("dilate", radius),
				erode: radius => derive("erode", radius),
				annotate: (...marks) => derive("annotate", ...marks),
				showBytes: () => call("showBytes"),
			};
			break;
		}
		case "text":
			facade = { boundingBox: (line, candidate, start, end) => call("boundingBox", line, candidate, start, end) };
			break;
		case "recording": {
			const info = call("info");
			facade = { path: info.path, start: info.start };
			break;
		}
		case "video":
			facade = { info: call("info"), frame: time => adopt(call("frame", time)) };
			break;
		default:
			return null;
		}
		hosts.set(Object.freeze(facade), host);
		return facade;
	};
	return Object.freeze({
		prepare: (method, args, objects) => check(native.prepare(method, args, Array.from(objects, it => hosts.get(it) ?? it))),
		take: id => adopt(check(native.take(id))),
		bytes: id => check(native.bytes(id)),
	});
})`

func New(options Options) *Graphics {
	g := &Graphics{options: options, engines: make(map[uint64]*engine)}
	if options.Connection != nil {
		if err := feed.Available(); err != nil {
			options.Logger.Info("reading the screen with screenshots: ", err)
		} else {
			g.feed = feed.New(options.Connection, options.Logger)
			phone := options.Connection.Phone()
			g.shots = newShotCache(phone.Capture, phone.LastInput)
			g.feed.AddFrameListener(func(frame *feed.Frame) { g.shots.frame(feedShotFrame{frame: frame}) })
		}
	}
	return g
}

// Prewarm opens the live feed in the background, or keeps it open longer, so
// the screen calls of a script that starts find it streaming.
func (g *Graphics) Prewarm() {
	if g.feed != nil {
		g.feed.Prewarm()
	}
}

// Acting tells the graphics that a script's action on the device starts, and answers what
// tells them it ended: the cached screenshot may be stale after it.
func (g *Graphics) Acting() func() {
	if g.shots == nil {
		return func() {}
	}
	return g.shots.act()
}

// Feed answers the screen's live feed, or nil where the screen is read with screenshots.
func (g *Graphics) Feed() *feed.Feed {
	return g.feed
}

// Frames takes the live feed for a viewer outside the scripts, where the screen is streamed.
func (g *Graphics) Frames(ctx context.Context) (*feed.Lease, error) {
	if g.feed == nil {
		return nil, E.New("the screen is not streamed here; it is read with screenshots")
	}
	return g.feed.Acquire(ctx)
}

// lease takes the live feed for a screen call, or nothing to read the screen
// with screenshots.
func (g *Graphics) lease(ctx context.Context) *feed.Lease {
	if g.feed == nil {
		return nil
	}
	lease, err := g.feed.Acquire(ctx)
	if err != nil {
		g.options.Logger.Debug(E.Cause(err, "open the screen feed, falling back to screenshots"))
		return nil
	}
	return lease
}

func (g *Graphics) Install(js *jsc.Context, native jsc.Value, id uint64) {
	e := &engine{prepared: make(map[int64]*prepared), objects: make(map[int64]any), recordings: make(map[*recordingSession]struct{})}
	g.access.Lock()
	g.engines[id] = e
	g.access.Unlock()
	factory, err := js.Evaluate(bridge, "graphics.js")
	if err != nil {
		g.options.Logger.Error(E.Cause(err, "install graphics"))
		return
	}
	defer factory.Release()
	functions := js.NewObject()
	defer functions.Release()
	functions.SetFunction("prepare", e.prepare)
	functions.SetFunction("take", func(arguments []jsc.Value) (any, error) {
		return e.take(js, arguments)
	})
	functions.SetFunction("bytes", e.bytes)
	functions.SetFunction("op", func(arguments []jsc.Value) (any, error) {
		return e.op(js, arguments)
	})
	graphics, err := factory.Call(functions)
	if err != nil {
		g.options.Logger.Error(E.Cause(err, "install graphics"))
		return
	}
	native.Set("graphics", graphics)
	graphics.Release()
}

func (g *Graphics) Uninstall(_ *jsc.Context, id uint64) {
	g.access.Lock()
	e := g.engines[id]
	delete(g.engines, id)
	g.access.Unlock()
	if e != nil {
		e.close()
	}
}

func (g *Graphics) engine(id uint64) *engine {
	g.access.Lock()
	defer g.access.Unlock()
	return g.engines[id]
}

func (g *Graphics) Run(id uint64, callID int64, call *automation.GraphicsCall) (json.RawMessage, error) {
	e := g.engine(id)
	var it *prepared
	if e != nil {
		it = e.takePrepared(callID)
	}
	if it == nil {
		return nil, failureOf(errEnded)
	}
	ctx := call.Context()
	type outcome struct {
		value any
		err   error
	}
	done := make(chan outcome, 1)
	kept := &keptObjects{engine: e}
	go func() {
		// A panic in a call would end the process, as nothing else recovers on this goroutine.
		value, err := jsc.Guard(func() (any, error) { return g.execute(ctx, e, it, call, kept) })
		if fault, isFault := errors.AsType[*jsc.Fault](err); isFault {
			err = &raster.Error{Name: raster.NameError, Message: "graphics: internal error: " + fmt.Sprint(fault.Value)}
		}
		it.release()
		done <- outcome{value, err}
	}()
	var result outcome
	select {
	case result = <-done:
	case <-ctx.Done():
		// The call ends later, and what it answers then reaches no one: an image it kept for
		// the script stayed for the session, and a recording it began kept recording.
		go func() {
			<-done
			kept.drop()
		}()
		return nil, failureOf(&raster.Error{Name: raster.NameAbort, Message: "the operation was aborted"})
	}
	if result.err != nil {
		kept.drop()
		return nil, failureOf(result.err)
	}
	data, err := json.Marshal(result.value)
	if err != nil {
		return nil, failureOf(E.New("graphics: the result does not pass through JSON"))
	}
	return data, nil
}

func (g *Graphics) execute(ctx context.Context, e *engine, it *prepared, call *automation.GraphicsCall, kept *keptObjects) (any, error) {
	env := environment{engine: e, call: call, shots: g.shots, kept: kept}
	if strings.HasPrefix(it.method, "screen.") {
		if env.lease = g.lease(ctx); env.lease != nil {
			defer env.lease.Release()
		}
	}
	switch it.method {
	case "screen.get":
		image, err := env.screen(ctx)
		if err != nil {
			return nil, err
		}
		return raster.ImageResult{Image: env.Keep(image)}, nil
	case "text":
		image, options, err := textCall(it)
		if err != nil {
			return nil, err
		}
		var text *recognize.Text
		err = recognizing(ctx, image, func(source recognize.Image) (err error) {
			text, err = env.readText(ctx, source, options)
			return err
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"lines": text.Lines, "text": env.Keep(text)}, nil
	case "barcodes":
		image, isImage := firstImage(it)
		if !isImage {
			return nil, &raster.Error{Name: raster.NameType, Message: "graphics: argument 1 of barcodes is not an Image"}
		}
		var found any
		err := recognizing(ctx, image, func(source recognize.Image) (err error) {
			found, err = recognize.ReadBarcodes(ctx, source)
			return err
		})
		return found, err
	}
	if call, isVideo := videoCalls[it.method]; isVideo {
		arguments, err := raster.ParseArguments(it.arguments)
		if err != nil {
			return nil, err
		}
		return call(g, ctx, env, it, arguments)
	}
	return raster.Run(ctx, it.method, it.arguments, it.objects, env)
}

func (g *Graphics) Watch(id uint64, callID int64, call *automation.GraphicsCall, publish func(any)) error {
	e := g.engine(id)
	var it *prepared
	if e != nil {
		it = e.takePrepared(callID)
	}
	if it == nil {
		return failureOf(errEnded)
	}
	defer it.release()
	if it.method != "screen.watch" {
		return failureOf(&raster.Error{Name: raster.NameType, Message: "graphics: there is no stream " + it.method})
	}
	ctx := call.Context()
	env := environment{engine: e, call: call, lease: g.lease(ctx)}
	if env.lease != nil {
		defer env.lease.Release()
	}
	var previous int64
	defer func() {
		if previous != 0 {
			e.drop(previous)
		}
	}()
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for {
		var image *raster.Image
		var err error
		if env.lease != nil {
			image, err = env.lease.Next(ctx, time.Now().Add(watchInterval))
		} else {
			image, err = env.screen(ctx)
		}
		if err != nil {
			return failureOf(err)
		}
		if image == nil {
			continue
		}
		identifier := e.keep(image)
		if previous != 0 {
			e.drop(previous)
		}
		previous = identifier
		publish(json.RawMessage(strconv.FormatInt(identifier, 10)))
		if env.lease != nil {
			continue
		}
		select {
		case <-ctx.Done():
			return failureOf(&raster.Error{Name: raster.NameAbort, Message: "the operation was aborted"})
		case <-ticker.C:
		}
	}
}

func (e *engine) prepare(arguments []jsc.Value) (any, error) {
	if len(arguments) != 3 {
		return failure(raster.NameType, "graphics: prepare takes 3 arguments"), nil
	}
	method, err := arguments[0].ToString()
	if err != nil {
		return nil, err
	}
	data, err := arguments[1].ToString()
	if err != nil {
		return nil, err
	}
	length, err := arguments[2].Get("length")
	if err != nil {
		return nil, err
	}
	count := int(length.Number())
	length.Release()
	objects := make([]any, 0, count)
	for index := range count {
		item, err := arguments[2].Get(strconv.Itoa(index))
		if err != nil {
			return nil, err
		}
		if bytes, isBytes := item.Bytes(); isBytes {
			objects = append(objects, bytes)
		} else if payload, isHost := item.HostObject(); isHost {
			// The call holds its images, which the script may let go before the call ends.
			if image, isImage := payload.(*raster.Image); isImage {
				image.Hold()
			}
			objects = append(objects, payload)
		} else {
			item.Release()
			return failure(raster.NameType, "graphics: argument ", index+1, " of ", method, " is not an Image, a Recording, a Video or a Uint8Array"), nil
		}
		item.Release()
	}
	e.access.Lock()
	defer e.access.Unlock()
	e.next++
	e.prepared[e.next] = &prepared{method: method, arguments: json.RawMessage(data), objects: objects}
	return e.next, nil
}

func (e *engine) take(js *jsc.Context, arguments []jsc.Value) (any, error) {
	if len(arguments) != 1 {
		return nil, nil
	}
	object := e.object(int64(arguments[0].Number()))
	switch it := object.(type) {
	case *raster.Image:
		// As SWNative.m reports a node's cost when it hands an image to JavaScript. The handle
		// releases the image once the script lets it go, so a frame's picture goes back to the
		// feed's pool at once.
		js.ReportExternalCost(int64(it.EstimatedBytes()))
		return js.NewHostObject(it.Own(), it.Release), nil
	case *recognize.Text, *videoModel:
		return js.NewHostObject(object, nil), nil
	case *recordingSession:
		// A recording whose handle goes without being stopped stops itself (SWHandles.m dealloc).
		return js.NewHostObject(object, it.abandon), nil
	}
	return nil, nil
}

func (e *engine) bytes(arguments []jsc.Value) (any, error) {
	if len(arguments) != 1 {
		return nil, nil
	}
	if data, isBytes := e.object(int64(arguments[0].Number())).([]byte); isBytes {
		return jsc.Bytes(data), nil
	}
	return nil, nil
}

// op runs a synchronous method of a handle (SWHandles.m).
func (e *engine) op(js *jsc.Context, arguments []jsc.Value) (any, error) {
	if len(arguments) < 2 {
		return failure(raster.NameType, "graphics: a handle method takes a name and a handle"), nil
	}
	name, err := arguments[0].ToString()
	if err != nil {
		return nil, err
	}
	payload, _ := arguments[1].HostObject()
	numbers := make([]float64, len(arguments)-2)
	for index, argument := range arguments[2:] {
		numbers[index] = argument.Number()
	}
	integer := func(index int) int {
		if index >= len(numbers) || math.IsNaN(numbers[index]) {
			return 0
		}
		return int(numbers[index])
	}
	number := func(index int) float64 {
		if index >= len(numbers) {
			return math.NaN()
		}
		return numbers[index]
	}
	handle := func(image *raster.Image) any {
		js.ReportExternalCost(int64(image.EstimatedBytes()))
		return js.NewHostObject(image.Own(), image.Release)
	}
	switch it := payload.(type) {
	case *raster.Image:
		switch name {
		case "kind":
			return "image", nil
		case "info":
			return map[string]any{
				"width": rounded(it.Width()), "height": rounded(it.Height()), "scale": rounded(it.Scale()),
				"frame": it.Frame(), "time": finite(it.Time()), "timestamp": finite(it.Timestamp()),
				"pixelWidth": it.PixelWidth(), "pixelHeight": it.PixelHeight(),
			}, nil
		case "crop":
			cropped, err := it.Crop(raster.Rect{number(0), number(1), number(2), number(3)})
			if err != nil {
				return failureObject(err), nil
			}
			if cropped == nil {
				return nil, nil
			}
			return handle(cropped), nil
		case "resize":
			return handle(it.Resize(integer(0), integer(1))), nil
		case "rotate":
			return handle(it.Rotate(number(0))), nil
		case "grayscale":
			return handle(it.Grayscale()), nil
		case "threshold":
			return handle(it.Threshold(integer(0))), nil
		case "mask":
			return handle(it.Mask([3]int{integer(0), integer(1), integer(2)}, [3]int{integer(3), integer(4), integer(5)})), nil
		case "invert":
			return handle(it.Invert()), nil
		case "dilate":
			return handle(it.Dilate(integer(0))), nil
		case "erode":
			return handle(it.Erode(integer(0))), nil
		case "annotate":
			// Five numbers a mark: its frame in the image's space, and its number.
			marks := make([]raster.Mark, 0, len(numbers)/5)
			for at := 0; at+5 <= len(numbers); at += 5 {
				marks = append(marks, raster.Mark{Frame: raster.Rect{number(at), number(at + 1), number(at + 2), number(at + 3)}, Number: integer(at + 4)})
			}
			return handle(it.Annotate(marks)), nil
		case "showBytes":
			data, err := it.ShowBytes(context.Background())
			if err != nil {
				return failureObject(err), nil
			}
			return jsc.Bytes(data), nil
		}
	case *recognize.Text:
		switch name {
		case "kind":
			return "text", nil
		case "boundingBox":
			box := it.BoundingBox(integer(0), integer(1), integer(2), integer(3))
			if box == nil {
				return nil, nil
			}
			return box, nil
		}
	case *recordingSession:
		switch name {
		case "kind":
			return "recording", nil
		case "info":
			return map[string]any{"path": it.path, "start": it.Start()}, nil
		}
	case *videoModel:
		switch name {
		case "kind":
			return "video", nil
		case "info":
			return it.infoJSON(), nil
		case "frame":
			return handle(it.nodeAt(number(0))), nil
		}
	default:
		if name == "kind" {
			return "", nil
		}
	}
	return failure(raster.NameType, "graphics: there is no handle method ", name), nil
}

func (e *engine) takePrepared(id int64) *prepared {
	e.access.Lock()
	defer e.access.Unlock()
	it := e.prepared[id]
	delete(e.prepared, id)
	return it
}

func (e *engine) keep(object any) int64 {
	e.access.Lock()
	e.next++
	identifier, accepted := e.next, !e.closed
	if accepted {
		e.objects[identifier] = object
	}
	e.access.Unlock()
	if session, isRecording := object.(*recordingSession); isRecording && !accepted {
		session.abandon()
	}
	if image, isImage := object.(*raster.Image); isImage && !accepted {
		image.Release()
	}
	return identifier
}

// firstNote tells whether the engine has not had the note before.
func (e *engine) firstNote(note string) bool {
	e.access.Lock()
	defer e.access.Unlock()
	if e.notes[note] {
		return false
	}
	if e.notes == nil {
		e.notes = make(map[string]bool)
	}
	e.notes[note] = true
	return true
}

// addRecording remembers a recording, to stop it if it is still going when the engine closes.
func (e *engine) addRecording(session *recordingSession) {
	e.access.Lock()
	closed := e.closed
	if !closed {
		e.recordings[session] = struct{}{}
	}
	e.access.Unlock()
	if closed {
		session.abandon()
	}
}

func (e *engine) object(id int64) any {
	e.access.Lock()
	defer e.access.Unlock()
	object := e.objects[id]
	delete(e.objects, id)
	return object
}

// drop lets go of a result the script did not take.
func (e *engine) drop(id int64) {
	if image, isImage := e.object(id).(*raster.Image); isImage {
		image.Release()
	}
}

func (e *engine) close() {
	e.access.Lock()
	e.closed = true
	clear(e.prepared)
	for _, object := range e.objects {
		if image, isImage := object.(*raster.Image); isImage {
			defer image.Release()
		}
	}
	clear(e.objects)
	recordings := e.recordings
	e.recordings = make(map[*recordingSession]struct{})
	e.access.Unlock()
	for session := range recordings {
		session.abandon()
	}
}

// environment gives raster.Run what SWGoBridge.m gives the Objective-C calls.
type environment struct {
	engine *engine
	call   *automation.GraphicsCall
	lease  *feed.Lease
	shots  *shotCache
	kept   *keptObjects
}

// keptObjects are the objects one call keeps for the script it answers. They belong to the
// call until the script has its answer, and are let go when it gets none.
type keptObjects struct {
	engine *engine
	access sync.Mutex
	ids    []int64
}

func (k *keptObjects) keep(object any) int64 {
	id := k.engine.keep(object)
	k.access.Lock()
	k.ids = append(k.ids, id)
	k.access.Unlock()
	return id
}

func (k *keptObjects) drop() {
	k.access.Lock()
	ids := k.ids
	k.ids = nil
	k.access.Unlock()
	for _, id := range ids {
		switch object := k.engine.object(id).(type) {
		case *raster.Image:
			object.Release()
		case *recordingSession:
			object.abandon()
		}
	}
}

// Feed makes raster.Run read the screen calls from the live feed.
func (v environment) Feed() raster.Feed {
	if v.lease == nil {
		return nil
	}
	return v.lease
}

func (v environment) Keep(object any) int64 {
	if v.kept != nil {
		return v.kept.keep(object)
	}
	return v.engine.keep(object)
}

func (v environment) Authorize(path string, write bool) error {
	return v.call.Authorize(path, write)
}

// Screenshot takes the screenshot call's PNG, from the cache when the live feed proves it exact.
func (v environment) Screenshot(ctx context.Context) ([]byte, float64, error) {
	if v.shots == nil {
		return v.call.Screenshot()
	}
	return v.shots.screenshot(ctx, func(context.Context) ([]byte, float64, error) { return v.call.Screenshot() })
}

// LastInput makes screen waits right after input give the screen time to answer it.
func (v environment) LastInput() time.Time {
	return v.call.LastInput()
}

func (v environment) Tracing() bool {
	return v.call.Tracing()
}

func (v environment) Trace(started time.Time, name, detail string, duration time.Duration) {
	v.call.Trace(started, name, detail, duration)
}

// RecognizeText reads the text targets of screen.find.
func (v environment) RecognizeText(ctx context.Context, frame *raster.Image, arguments json.RawMessage) (raster.Text, error) {
	var options recognize.TextOptions
	if err := json.Unmarshal(arguments, &options); err != nil {
		return nil, E.Cause(err, "graphics: decode the text options")
	}
	var text *recognize.Text
	err := recognizing(ctx, frame, func(source recognize.Image) (err error) {
		text, err = v.readText(ctx, source, options)
		return err
	})
	if err != nil {
		return nil, err
	}
	return recognized{text}, nil
}

// readText reads text in the languages asked for, or else in the device's, as Vision does on the
// device, telling the script once a session when Windows has to read in another language.
func (v environment) readText(ctx context.Context, source recognize.Image, options recognize.TextOptions) (*recognize.Text, error) {
	if len(options.Languages) == 0 {
		options.Device = v.call.Language()
	}
	text, err := recognize.ReadText(ctx, source, options)
	if err == nil && text.Note != "" && v.engine.firstNote(text.Note) {
		v.call.Warn("graphics: " + text.Note)
	}
	return text, err
}

type recognized struct {
	text *recognize.Text
}

func (r recognized) Lines() []raster.TextLine {
	lines := make([]raster.TextLine, len(r.text.Lines))
	for index, line := range r.text.Lines {
		lines[index] = raster.TextLine{Text: line.Text, Confidence: line.Confidence, Frame: raster.Rect(line.Frame)}
	}
	return lines
}

func (r recognized) BoundingBox(line, candidate, start, end int) (raster.Rect, bool, error) {
	box := r.text.BoundingBox(line, candidate, start, end)
	if box == nil {
		return raster.Rect{}, false, nil
	}
	return raster.Rect(box.Frame), true, nil
}

// screen reads the screen as an image stamped with the time it arrived.
func (v environment) screen(ctx context.Context) (*raster.Image, error) {
	if v.lease != nil {
		return v.lease.Latest(ctx)
	}
	data, scale, err := v.call.Screenshot()
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return raster.Decode(data, scale, raster.NowMilliseconds())
}

func firstImage(it *prepared) (*raster.Image, bool) {
	if len(it.objects) == 0 {
		return nil, false
	}
	image, isImage := it.objects[0].(*raster.Image)
	return image, isImage
}

func textCall(it *prepared) (*raster.Image, recognize.TextOptions, error) {
	var options recognize.TextOptions
	image, isImage := firstImage(it)
	if !isImage {
		return nil, options, &raster.Error{Name: raster.NameType, Message: "graphics: argument 1 of text is not an Image"}
	}
	if len(it.arguments) > 0 {
		if err := json.Unmarshal(it.arguments, &options); err != nil {
			return nil, options, &raster.Error{Name: raster.NameType, Message: "graphics: decode the arguments: " + err.Error()}
		}
	}
	return image, options, nil
}

// recognizing lends read the image's pixels for a recognizer, which keeps nothing of them: a
// frame of the live feed makes them into a buffer it takes back afterwards rather than keep
// 15 MB of RGBA with the script's image.
func recognizing(ctx context.Context, image *raster.Image, read func(recognize.Image) error) error {
	return image.UsePixels(ctx, func(pixels goimage.Image) error {
		return read(recognize.Image{
			Pixels: pixels, Scale: image.Scale(), Frame: image.Frame(),
			Place:  func(x, y float64) [2]float64 { return image.ToSpace(raster.Point{x, y}) },
			Region: func(rect [4]float64) (goimage.Rectangle, error) { return image.PixelRect(rect) },
		})
	})
}

func failure(name string, message ...any) map[string]any {
	return map[string]any{"failure": &raster.Error{Name: name, Message: E.New(message...).Error()}}
}

func failureObject(err error) map[string]any {
	return map[string]any{"failure": named(err)}
}

// named gives an error the name and message the JavaScript sees.
func named(err error) *raster.Error {
	var rasterError *raster.Error
	var recognizeError *recognize.Error
	var unsupported *raster.UnsupportedError
	switch {
	case errors.As(err, &rasterError):
		return rasterError
	case errors.As(err, &recognizeError):
		return &raster.Error{Name: recognizeError.Name, Message: recognizeError.Message}
	case errors.As(err, &unsupported):
		return &raster.Error{Name: unsupported.Name(), Message: unsupported.Error()}
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return &raster.Error{Name: raster.NameAbort, Message: "the operation was aborted"}
	}
	if failure, isFailure := errors.AsType[*automation.Failure](err); isFailure {
		return &raster.Error{Name: failure.Name, Message: failure.Message}
	}
	// What the device answers is named as in any other call: a screenshot of a device that
	// is gone was a plain Error where device.info() threw an UnavailableError.
	return &raster.Error{Name: automation.NameOf(err), Message: err.Error()}
}

func init() {
	// A script's regular expression is JavaScript's; the selectors' translator writes it as
	// one of Go's, or refuses what Go cannot match.
	raster.CompilePattern = device.CompileScript
}

func failureOf(err error) error {
	it := named(err)
	return &automation.Failure{Name: it.Name, Message: it.Message}
}

// rounded is SWRounded: two decimals.
func rounded(value float64) float64 {
	return math.Round(value*100) / 100
}

// finite is a number JSON can carry: the bridge reads null as NaN.
func finite(value float64) any {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}
	return value
}
