// Package console serves the developer page to a browser on this computer: what the app
// being run prints and logs as it happens, how it ended, and the debugger held on it, with
// its stack, breakpoints and steps. Like the viewer, it answers only requests addressed to a
// loopback host that carry its token, since any page open in a browser on this computer can
// reach 127.0.0.1.
package console

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/instruments"
	"github.com/swipt-automation/swipt/internal/debugger"
	"github.com/swipt-automation/swipt/internal/devtools"
)

// Path is where the page is served; its state and its commands are under it.
const Path = "/console"

const (
	// waitLongest bounds how long a request for the state waits for something new, short of
	// what a browser lets a request stay open.
	waitLongest = 25 * time.Second
	// runPoll is how often a request that waits for a first run looks for one.
	runPoll = 250 * time.Millisecond
	// eventsMost is how many events one answer carries; a page far behind reads on at once.
	eventsMost = 2000
	// commandWithin bounds a command, and continueWait how long continuing waits for a stop
	// before it answers that the process runs.
	commandWithin = 2 * time.Minute
	continueWait  = 300 * time.Millisecond
	bodyMost      = 64 << 10
	stackFrames   = 48
)

type Options struct {
	Developer *devtools.Manager
	// Token is what every request must carry, as its token query parameter.
	Token string
}

type console struct {
	options Options
}

// New answers the requests under Path.
func New(options Options) http.Handler {
	return &console{options: options}
}

//go:embed page.html
var pageSource string

var page = template.Must(template.New("page").Parse(pageSource))

func (c *console) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !loopback(r.Host) {
		http.Error(w, "the console answers only on this computer's loopback address", http.StatusForbidden)
		return
	}
	if c.options.Token == "" || subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("token")), []byte(c.options.Token)) != 1 {
		http.Error(w, "the console needs its token", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if name, ofViews := strings.CutPrefix(r.URL.Path+"/", ViewsPath); ofViews {
		c.serveViews(w, r, strings.TrimSuffix(name, "/"))
		return
	}
	if name, ofDevice := strings.CutPrefix(r.URL.Path+"/", DevicePath); ofDevice {
		c.serveDevice(w, r, strings.TrimSuffix(name, "/"))
		return
	}
	if name, found := ofGPU(r.URL.Path); found {
		c.serveGPU(w, r, name)
		return
	}
	if name, ofMemory := strings.CutPrefix(r.URL.Path+"/", MemoryPath); ofMemory {
		c.serveMemory(w, r, strings.TrimSuffix(name, "/"))
		return
	}
	switch strings.TrimPrefix(r.URL.Path, Path) {
	case "", "/":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "the page is read with GET", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
		_ = page.Execute(w, struct {
			Token, Base string
			TextSizes   []string
		}{c.options.Token, Path + "/", devtools.TextSizes()})
	case "/state":
		c.state(w, r)
	case "/command":
		c.command(w, r)
	case "/gauges":
		c.gauges(w, r)
	case "/conditions":
		c.conditions(w, r)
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

// sameOrigin holds for a request a page of this server made, or one no page made: a
// browser names the page's origin with every request that changes something.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	return err == nil && strings.EqualFold(parsed.Host, r.Host)
}

// stateAnswer is the runs and, of one of them, the events after the ones the page has.
type stateAnswer struct {
	Runs []devtools.Status `json:"runs"`
	// Run is the run the events are of: the one asked for, or the newest.
	Run     *devtools.Status `json:"run,omitempty"`
	Events  []devtools.Event `json:"events"`
	Next    uint64           `json:"next"`
	Dropped uint64           `json:"dropped,omitempty"`
}

// state answers the runs and a run's new events, waiting for one when the page has them
// all. The page asks again as soon as it is answered, so it follows a run as it happens.
// run names the run, or is empty for the newest; of names the run the page's events are of,
// and since the last of them it has.
func (c *console) state(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	since, _ := strconv.ParseUint(query.Get("since"), 10, 64)
	wait := time.Duration(queryNumber(query.Get("wait"), 0, 0, float64(waitLongest/time.Millisecond))) * time.Millisecond
	deadline := time.Now().Add(wait)
	developer := c.options.Developer
	run, err := developer.Run(query.Get("run"))
	// With no run yet, the request waits for the first one.
	for err != nil && query.Get("run") == "" && time.Now().Before(deadline) && r.Context().Err() == nil {
		select {
		case <-r.Context().Done():
		case <-time.After(runPoll):
		}
		run, err = developer.Run("")
	}
	answer := stateAnswer{Events: []devtools.Event{}}
	if err == nil {
		if query.Get("of") != run.ID {
			// The page has another run's events, or none: this one is read from its start.
			since = 0
		}
		// A page that follows the newest run is answered when a newer one starts, too.
		ctx, cancel := context.WithCancel(r.Context())
		if query.Get("run") == "" {
			go func() {
				for ctx.Err() == nil {
					if newest, err := developer.Run(""); err == nil && newest != run {
						cancel()
						return
					}
					select {
					case <-ctx.Done():
					case <-time.After(runPoll):
					}
				}
			}()
		}
		events, next, dropped := run.Events(ctx, since, eventsMost, time.Until(deadline))
		cancel()
		if newest, err := developer.Run(query.Get("run")); err == nil && newest != run {
			// The newer run is read from its start.
			run = newest
			events, next, dropped = run.Events(r.Context(), 0, eventsMost, 0)
		}
		status := run.Status()
		answer.Run, answer.Events, answer.Next, answer.Dropped = &status, events, next, dropped
		if answer.Events == nil {
			answer.Events = []devtools.Event{}
		}
	}
	answer.Runs = []devtools.Status{}
	for _, each := range developer.Runs() {
		answer.Runs = append(answer.Runs, each.Status())
	}
	writeJSON(w, http.StatusOK, answer)
}

type gaugesAnswer struct {
	Run      string             `json:"run,omitempty"`
	Readings []devtools.Reading `json:"readings"`
	Error    string             `json:"error,omitempty"`
}

// gauges answers what a run used since the last reading the page has, waiting for the next.
func (c *console) gauges(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	run, err := c.options.Developer.Run(query.Get("run"))
	if err != nil {
		writeJSON(w, http.StatusOK, gaugesAnswer{Error: err.Error()})
		return
	}
	since, _ := time.Parse(time.RFC3339Nano, query.Get("since"))
	readings, err := run.Gauges(r.Context(), since, gaugesWait)
	answer := gaugesAnswer{Run: run.ID, Readings: readings}
	if err != nil {
		answer.Error = err.Error()
	}
	if answer.Readings == nil {
		answer.Readings = []devtools.Reading{}
	}
	writeJSON(w, http.StatusOK, answer)
}

// gaugesWait is how long a request for the gauges waits for a reading.
const gaugesWait = 10 * time.Second

type conditionsAnswer struct {
	Conditions []instruments.Condition `json:"conditions"`
	Error      string                  `json:"error,omitempty"`
}

// conditions answers what the device can act as if it were in, and what it is in.
func (c *console) conditions(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), commandWithin)
	defer cancel()
	conditions, err := c.options.Developer.DeviceConditions(ctx)
	answer := conditionsAnswer{Conditions: conditions}
	if err != nil {
		answer.Error = err.Error()
	}
	if answer.Conditions == nil {
		answer.Conditions = []instruments.Condition{}
	}
	writeJSON(w, http.StatusOK, answer)
}

// commandRequest is what the page asks the run or its debugger to do.
type commandRequest struct {
	Run     string `json:"run"`
	Command string `json:"command"`
	// Argument is the command's: a breakpoint, an expression, a kind of step, a bundle.
	Argument string `json:"argument"`
	// Debug, Arguments and Environment are a start's. The environment of an override is what
	// is changed of the app's appearance.
	Debug       bool              `json:"debug"`
	Arguments   []string          `json:"arguments"`
	Environment map[string]string `json:"environment"`
}

type commandAnswer struct {
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
}

func (c *console) command(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "a command is sent with POST", http.StatusMethodNotAllowed)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "a command comes from the console's own page", http.StatusForbidden)
		return
	}
	var request commandRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, bodyMost))
	if err == nil {
		err = json.Unmarshal(body, &request)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, commandAnswer{Error: "the command does not read: " + err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), commandWithin)
	defer cancel()
	text, err := c.run(ctx, request)
	if err != nil {
		writeJSON(w, http.StatusOK, commandAnswer{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, commandAnswer{Text: text})
}

// stopText writes a stop, or that the process runs.
func stopText(snapshot *debugger.Snapshot) string {
	if snapshot == nil {
		return "running"
	}
	return strings.TrimRight(snapshot.Text(), "\n")
}

func (c *console) run(ctx context.Context, request commandRequest) (string, error) {
	developer := c.options.Developer
	switch request.Command {
	case "start":
		if request.Argument == "" {
			return "", E.New("which app? give its bundle identifier")
		}
		run, err := developer.Start(ctx, devtools.StartOptions{
			Bundle: request.Argument, Debug: request.Debug, Arguments: request.Arguments, Environment: request.Environment,
		})
		if run == nil {
			return "", err
		}
		// A run that started without its debugger says so after its state.
		text := run.Status().Text()
		if err != nil {
			text += "\n" + err.Error()
		}
		return text, nil
	case "attach":
		if request.Argument == "" {
			return "", E.New("which app? give its bundle identifier")
		}
		run, err := developer.Attach(ctx, devtools.AttachOptions{Bundle: request.Argument})
		if err != nil {
			return "", err
		}
		return run.Status().Text(), nil
	case "condition":
		if request.Argument == "" {
			return "the device is as it was", developer.EndDeviceCondition(ctx)
		}
		condition, profile, err := developer.SetDeviceCondition(ctx, request.Argument)
		if err != nil {
			return "", err
		}
		return condition.Name + ": " + profile.Name, nil
	}
	run, err := developer.Run(request.Run)
	if err != nil {
		return "", err
	}
	switch request.Command {
	case "override":
		given := request.Environment
		return run.Override(ctx, devtools.Environment{Appearance: given["appearance"], TextSize: given["textSize"], Bold: given["boldText"], Contrast: given["contrast"], Direction: given["direction"]})
	case "stop":
		return "", run.Stop(ctx)
	case "detach":
		return "", run.Detach(ctx)
	case "pause":
		snapshot, err := run.Pause(ctx)
		return stopText(snapshot), err
	case "continue":
		snapshot, err := run.Continue(ctx, continueWait)
		return stopText(snapshot), err
	case "step":
		snapshot, err := run.Step(ctx, request.Argument, 0)
		return stopText(snapshot), err
	case "backtrace":
		snapshot, err := run.Backtrace(ctx, 0, stackFrames, true)
		return stopText(snapshot), err
	case "breakpoint":
		breakpoint, err := run.AddBreakpoint(ctx, request.Argument)
		if err != nil {
			return "", err
		}
		return "breakpoint " + strconv.Itoa(breakpoint.ID) + " set", nil
	case "unbreak":
		id, err := strconv.Atoi(request.Argument)
		if err != nil {
			return "", E.New("a breakpoint is removed by its number")
		}
		return "", run.RemoveBreakpoint(ctx, id)
	case "breakpoints":
		breakpoints, err := run.Breakpoints()
		if err != nil {
			return "", err
		}
		// One line each, its number first, which the page lists with a way to remove it.
		var lines []string
		for _, breakpoint := range breakpoints {
			line := strconv.Itoa(breakpoint.ID) + "\t" + breakpoint.Spec
			if breakpoint.Hits > 0 {
				line += "\t" + strconv.Itoa(breakpoint.Hits)
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "\n"), nil
	case "evaluate":
		return run.Evaluate(ctx, request.Argument, 0)
	case "variables":
		// Why a frame shows none is told where the variables would be.
		variables, err := run.Variables(ctx, 0, 0)
		text := ""
		if err != nil {
			text = err.Error()
		} else {
			text = variables.Text()
		}
		return text, nil
	}
	return "", E.New("the console has no command ", strconv.Quote(request.Command))
}

func queryNumber(text string, fallback, low, high float64) float64 {
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || value != value {
		return fallback
	}
	return min(max(value, low), high)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
