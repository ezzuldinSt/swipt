package device

import (
	"context"
	"errors"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
	"github.com/swipt-automation/swipt/internal/coredevice/ostrace"
)

// LogFilter picks the entries Logs emits. Every field left empty matches.
type LogFilter struct {
	// Process is the name of a process's executable, or the bundle ID of an
	// installed app, whose processes all match.
	Process string
	// PID filters on the device itself, which then sends nothing else.
	PID int
	// Subsystem and Category are the os_log ones; an NSLog line has none.
	Subsystem string
	Category  string
	// Least, when set, is the least severe level emitted.
	Least *ostrace.Level
}

func (f *LogFilter) matches(entry ostrace.Entry, appPath string) bool {
	if f.PID > 0 && int(entry.PID) != f.PID {
		return false
	}
	if f.Process != "" && !strings.EqualFold(entry.Process, f.Process) && (appPath == "" || !strings.HasPrefix(entry.Executable, appPath+"/")) {
		return false
	}
	if f.Subsystem != "" && !strings.EqualFold(entry.Subsystem, f.Subsystem) {
		return false
	}
	if f.Category != "" && !strings.EqualFold(entry.Category, f.Category) {
		return false
	}
	return f.Least == nil || entry.Level.Rank() >= f.Least.Rank()
}

// Logs streams the device's unified log to emit until ctx ends, going on
// over a new connection when the device's drops. It returns ctx's error, or
// the one that ended the stream while the device stayed connected.
func (p *Phone) Logs(ctx context.Context, filter LogFilter, emit func(ostrace.Entry)) error {
	for {
		c, operation, done, err := p.begin(ctx)
		if err != nil {
			return err
		}
		err = c.streamLogs(operation, filter, emit)
		dropped := operation.Err() != nil
		done()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !dropped {
			return err
		}
	}
}

func (c *conn) streamLogs(ctx context.Context, filter LogFilter, emit func(ostrace.Entry)) error {
	var appPath string
	if strings.Contains(filter.Process, ".") {
		list, err := apps.List(ctx, c.device)
		if err != nil && ctx.Err() == nil {
			c.logger.Debug(E.Cause(err, "resolve the app ", filter.Process, " for the log stream"))
		}
		for _, app := range list {
			if strings.EqualFold(app.BundleID, filter.Process) {
				appPath = app.Path
			}
		}
	}
	pid := ostrace.AllProcesses
	if filter.PID > 0 {
		pid = filter.PID
	}
	stream, err := ostrace.Start(ctx, c.device, pid)
	if err != nil {
		return err
	}
	defer stream.Close()
	defer context.AfterFunc(ctx, func() { stream.Close() })()
	for {
		entry, err := stream.Next()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// A record that cannot be read was taken off the stream whole: the next one
			// follows it, and one odd record must not end the log.
			if _, unreadable := errors.AsType[*ostrace.ParseError](err); unreadable {
				continue
			}
			return E.Cause(err, "read the log stream")
		}
		if filter.matches(entry, appPath) {
			emit(entry)
		}
	}
}
