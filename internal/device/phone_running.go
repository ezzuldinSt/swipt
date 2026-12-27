package device

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
)

// RunningApp is an installed app that has a process, and the processes of its bundle: its own
// first, then those of its extensions.
type RunningApp struct {
	BundleID string
	Name     string
	PIDs     []uint64
}

// bundlePath writes a path the way both the app list and the process list can be compared:
// /var is a link to /private/var, and either may name it.
func bundlePath(path string) string {
	path = strings.TrimSuffix(path, "/")
	if rest, found := strings.CutPrefix(path, "/private/var/"); found {
		return "/var/" + rest
	}
	return path
}

// runningApps matches the processes to the apps whose bundle holds their executable. A
// process in an app nested in another's bundle, as a watch app is, counts for the innermost.
func runningApps(list []apps.App, processes []apps.Process) []RunningApp {
	type owner struct {
		path string
		app  apps.App
	}
	owners := make([]owner, 0, len(list))
	for _, app := range list {
		if app.BundleID == "" || app.Path == "" {
			continue
		}
		owners = append(owners, owner{path: bundlePath(app.Path) + "/", app: app})
	}
	// The longest bundle path first, so that a nested bundle claims its processes.
	slices.SortStableFunc(owners, func(a, b owner) int { return len(b.path) - len(a.path) })
	found := make(map[string]*RunningApp)
	var order []string
	for _, process := range processes {
		if process.Executable == "" || process.PID == 0 {
			continue
		}
		executable := bundlePath(process.Executable)
		for _, candidate := range owners {
			rest, inside := strings.CutPrefix(executable, candidate.path)
			if !inside {
				continue
			}
			running := found[candidate.app.BundleID]
			if running == nil {
				running = &RunningApp{BundleID: candidate.app.BundleID, Name: candidate.app.Name}
				found[candidate.app.BundleID] = running
				order = append(order, candidate.app.BundleID)
			}
			// The app's own executable lies directly in its bundle, its extensions' deeper.
			if strings.Contains(rest, "/") {
				running.PIDs = append(running.PIDs, process.PID)
			} else {
				running.PIDs = append([]uint64{process.PID}, running.PIDs...)
			}
			break
		}
	}
	slices.Sort(order)
	result := make([]RunningApp, len(order))
	for index, bundleID := range order {
		result[index] = *found[bundleID]
	}
	return result
}

func (p *Phone) running(ctx context.Context, c *conn) ([]RunningApp, []apps.App, error) {
	list, err := apps.List(ctx, c.device)
	if err != nil {
		return nil, nil, err
	}
	processes, err := apps.Processes(ctx, c.device)
	if err != nil {
		return nil, nil, err
	}
	return runningApps(list, processes), list, nil
}

// RunningApps lists the installed apps that have a process, in the order of their bundle IDs.
// An app the system suspended in the background still has its process, and is listed.
func (p *Phone) RunningApps(ctx context.Context) ([]RunningApp, error) {
	c, ctx, done, err := p.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	running, _, err := p.running(ctx, c)
	return running, err
}

// Terminate ends an app's processes and those of its extensions, as swiping it out of the app
// switcher does, waits until they are gone, and answers whether it was running. SpringBoard is refused: ending it
// restarts the Home Screen under every other caller.
func (p *Phone) Terminate(ctx context.Context, bundleID string) (bool, error) {
	if bundleID == springboardBundleID {
		return false, E.Extend(ErrInvalid, "SpringBoard is not an app to terminate")
	}
	c, ctx, done, err := p.begin(ctx)
	if err != nil {
		return false, err
	}
	defer done()
	defer c.tree.act()()
	running, list, err := p.running(ctx, c)
	if err != nil {
		return false, err
	}
	index := slices.IndexFunc(running, func(app RunningApp) bool { return app.BundleID == bundleID })
	if index < 0 {
		if !slices.ContainsFunc(list, func(app apps.App) bool { return app.BundleID == bundleID }) {
			return false, E.Extend(ErrNotFound, "no app with the bundle ID ", strconv.Quote(bundleID), " is listed")
		}
		return false, nil
	}
	pids := running[index].PIDs
	var failed error
	for _, pid := range pids {
		// An extension may end with its app before its turn comes: what counts is who is left.
		if err = apps.Kill(ctx, c.device, pid); err != nil {
			failed = err
		}
	}
	c.events.publish(Event{Kind: EventInput})
	c.front.acted()
	ended, err := awaitExit(ctx, pids, terminatePatience, func(ctx context.Context) ([]apps.Process, error) {
		return apps.Processes(ctx, c.device)
	})
	if err == nil && !ended {
		err = failed
	}
	return true, err
}

// terminatePatience is how long an app may take to end once killed. An app launched while it
// still did failed with CoreDeviceError 10004, "It may have already terminated" (iPhone18,2,
// iOS 27.0.1 24A446).
const (
	terminatePatience = 3 * time.Second
	terminatePoll     = 50 * time.Millisecond
)

// awaitExit waits until none of the processes is left, and tells whether that came to be.
func awaitExit(ctx context.Context, pids []uint64, patience time.Duration, list func(ctx context.Context) ([]apps.Process, error)) (bool, error) {
	for deadline := time.Now().Add(patience); ; {
		processes, err := list(ctx)
		if err != nil {
			return false, err
		}
		if !slices.ContainsFunc(processes, func(it apps.Process) bool { return slices.Contains(pids, it.PID) }) {
			return true, nil
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-time.After(terminatePoll):
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}
