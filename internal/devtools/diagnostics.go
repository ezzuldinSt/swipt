package devtools

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

// diagnosticsFolder is the folder beside the symbols that MetricKit's diagnostics are saved in.
const diagnosticsFolder = "Diagnostics"

// What MetricKit has of an app it gives to that app alone, once it asks to be told: its crashes, also
// those of which the device wrote no report as it has too many, its hangs and other faults. So the app
// is made to ask. These are written for LLDB, which has no headers.
const (
	metricManager = `(id)[(id)objc_getClass("MXMetricManager") sharedManager]`
	// metricAsk has the app ask, with an object that takes nothing, and answers that.
	metricAsk = `(void)dlopen("/System/Library/Frameworks/MetricKit.framework/MetricKit", 2); id asker_ = (id)[(id)objc_getClass("NSObject") new]; ` +
		`(void)[` + metricManager + ` addSubscriber:asker_]; `
	metricCount = `unsigned long count_ = (unsigned long)[(id)[` + metricManager + ` pastDiagnosticPayloads] count]; `

	// metricTurn is how long the app goes on at a time for the delivery, and metricWait how long in all.
	metricTurn = time.Second
	metricWait = 10 * time.Second
	// metricMost is how much one delivery may be: a crash is some 10 KB, and the first delivery to an
	// app was 2.9 MB.
	metricMost = 128 << 20
)

// tellNumbers answers numbers as text. The function is cast to one that takes any number of arguments,
// which LLDB does not know of a method of Objective-C and passes them wrong.
func tellNumbers(numbers ...string) string {
	return `char *told_ = (char *)[(id)[(id)objc_getClass("NSMutableData") dataWithLength:(unsigned long)128] mutableBytes]; ` +
		`(void)((int (*)(char *, unsigned long, const char *, ...))snprintf)(told_, 128, "` + strings.TrimSpace(strings.Repeat("%lu ", len(numbers))) + `", (unsigned long)` + strings.Join(numbers, ", (unsigned long)") + `); (const char *)told_`
}

// metricTake answers where the JSON of a delivery is, and how long; it is kept until metricGive.
func metricTake(index int) string {
	return `id data_ = (id)[(id)[(id)[` + metricManager + ` pastDiagnosticPayloads] objectAtIndex:(unsigned long)` + strconv.Itoa(index) + `] JSONRepresentation]; ` +
		`(void)[data_ retain]; ` + tellNumbers("data_", "(const void *)[data_ bytes]", "(unsigned long)[data_ length]")
}

func metricGive(data uint64) string {
	return `(void)[(id)` + strconv.FormatUint(data, 10) + ` release]; (const char *)""`
}

func metricStop(asker uint64) string {
	return `(void)[` + metricManager + ` removeSubscriber:(id)` + strconv.FormatUint(asker, 10) + `]; (void)[(id)` + strconv.FormatUint(asker, 10) + ` release]; (const char *)""`
}

// Diagnostics asks an app that is signed for development for what MetricKit has of it, as JSON, and
// saves that on this computer: each is delivered once. The app is one under LLDB, or is started for it
// and ended. Without any the data is empty.
func (m *Manager) Diagnostics(ctx context.Context, bundle string, progress func(string)) (data []byte, file string, err error) {
	if bundle == "" {
		return nil, "", E.New("name the app's bundle identifier")
	}
	started := false
	run := m.underLLDB(bundle)
	if run == nil {
		if run, err = m.StartLLDB(ctx, LLDBOptions{Bundle: bundle, Launch: true, LogLevel: LogLevelNone, Progress: progress}); err != nil {
			return nil, "", E.Cause(err, "start ", bundle, " to ask it for its diagnostics")
		}
		started = true
		defer func() { _ = run.Stop(context.WithoutCancel(ctx)) }()
	}
	if data, err = run.diagnostics(ctx, started); err != nil || len(data) == 0 {
		return nil, "", err
	}
	return m.saveDiagnostics(bundle, data)
}

// underLLDB is the last run of an app that LLDB debugs, or nil.
func (m *Manager) underLLDB(bundle string) (run *Run) {
	for _, it := range m.Runs() {
		if _, err := it.LLDB(); err == nil && strings.EqualFold(it.Bundle, bundle) {
			run = it
		}
	}
	return run
}

func (m *Manager) saveDiagnostics(bundle string, data []byte) (_ []byte, file string, err error) {
	if m.Diagnosed == "" {
		return data, "", nil
	}
	if err = os.MkdirAll(m.Diagnosed, 0o755); err != nil {
		return data, "", err
	}
	file = filepath.Join(m.Diagnosed, fileNameOf(bundle)+"-"+time.Now().Format("20060102-150405")+".json")
	return data, file, os.WriteFile(file, data, 0o600)
}

func (r *Run) diagnostics(ctx context.Context, started bool) ([]byte, error) {
	c, release, err := r.lend(ctx, started)
	if err != nil {
		return nil, err
	}
	defer release()
	if !started && !c.ran {
		return nil, E.New("the app stands in the debugger, and MetricKit delivers only while it runs: let it go on first")
	}
	number := func(expression string) (uint64, error) { return c.number(ctx, expression) }
	asker, err := number(metricAsk + tellNumbers("asker_"))
	if err != nil {
		return nil, E.Cause(err, "have the app ask MetricKit")
	}
	defer func() { _, _ = c.text(context.WithoutCancel(ctx), metricStop(asker)) }()
	var count uint64
	for waited := time.Duration(0); waited < metricWait; waited += metricTurn {
		if err = c.pass(ctx, metricTurn); err != nil {
			return nil, err
		}
		if c.elsewhere {
			return nil, E.New("the app stopped at a breakpoint of yours meanwhile: let it go on and try again")
		}
		now, err := number(metricCount + tellNumbers("count_"))
		if err != nil {
			return nil, E.Cause(err, "ask what MetricKit has delivered")
		}
		// More may come right after the first.
		if now > 0 && now == count {
			break
		}
		count = now
	}
	var payloads [][]byte
	for index := range int(count) {
		payload, err := c.metricData(ctx, metricTake(index))
		if err != nil {
			return nil, E.Cause(err, "take what MetricKit has delivered")
		}
		payloads = append(payloads, payload)
	}
	return joinPayloads(payloads), nil
}

// number answers the number an expression writes.
func (c *gpuCapture) number(ctx context.Context, expression string) (uint64, error) {
	text, err := c.text(ctx, expression)
	if err != nil {
		return 0, err
	}
	value, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return 0, E.New("the app answered ", strconv.Quote(text))
	}
	return value, nil
}

// metricData reads what an expression answers as metricTake does, and gives it back.
func (c *gpuCapture) metricData(ctx context.Context, expression string) ([]byte, error) {
	text, err := c.text(ctx, expression)
	if err != nil {
		return nil, err
	}
	var object, address, length uint64
	if parts := strings.Fields(text); len(parts) == 3 {
		object, _ = strconv.ParseUint(parts[0], 10, 64)
		address, _ = strconv.ParseUint(parts[1], 10, 64)
		length, _ = strconv.ParseUint(parts[2], 10, 64)
	}
	if address == 0 || length == 0 || length > metricMost {
		return nil, E.New("the app answered ", strconv.Quote(text))
	}
	defer func() { _, _ = c.text(context.WithoutCancel(ctx), metricGive(object)) }()
	return readMemory(ctx, c.adapter, address, int(length))
}

// joinPayloads makes one JSON of several.
func joinPayloads(payloads [][]byte) []byte {
	if len(payloads) < 2 {
		return bytes.Join(payloads, nil)
	}
	return append(append([]byte("["), bytes.Join(payloads, []byte(",\n"))...), ']')
}

// lend readies the run's app to be called: between two turns of its main thread's loop if it runs, or
// if turn is set in any case, and where it stands otherwise. release leaves it as it was.
func (r *Run) lend(ctx context.Context, turn bool) (c *gpuCapture, release func(), err error) {
	l, err := r.LLDB()
	if err != nil {
		return nil, nil, err
	}
	if !l.capturing.TryLock() {
		return nil, nil, E.New("a capture is being made or replayed")
	}
	c = &gpuCapture{l: l, adapter: l.current()}
	running, letGo, err := c.borrow(ctx)
	if err != nil {
		l.capturing.Unlock()
		return nil, nil, err
	}
	c.ran = running
	release = letGo
	if running || turn {
		err = c.settle(ctx)
	} else if now, _ := c.adapter.State(); now.Stop != nil {
		release = func() {
			_, _ = c.ask(ctx, "thread select -t "+strconv.FormatInt(now.Stop.Thread, 10))
			letGo()
		}
	}
	done := release
	release = func() {
		done()
		l.capturing.Unlock()
	}
	if err == nil {
		_, err = c.ask(ctx, "thread select 1")
	}
	for _, command := range textCommand {
		if err == nil {
			_, err = c.ask(ctx, command)
		}
	}
	if err != nil {
		release()
		return nil, nil, err
	}
	return c, release, nil
}
