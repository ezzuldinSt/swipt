package automation

import (
	"context"
	"math"
	"strconv"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/ostrace"
	"github.com/swipt-automation/swipt/internal/device"
)

type logOptions struct {
	Process   string   `json:"process"`
	PID       *float64 `json:"pid"`
	Subsystem string   `json:"subsystem"`
	Category  string   `json:"category"`
	Level     string   `json:"level"`
}

func (o *logOptions) filter() (device.LogFilter, error) {
	filter := device.LogFilter{Process: o.Process, Subsystem: o.Subsystem, Category: o.Category}
	if o.PID != nil {
		if *o.PID < 1 || *o.PID != math.Trunc(*o.PID) {
			return filter, E.Cause1(ErrInvalid, E.New("pid must be a positive integer"))
		}
		filter.PID = int(*o.PID)
	}
	if o.Level != "" {
		level, known := ostrace.ParseLevel(o.Level)
		if !known {
			return filter, E.Cause1(ErrInvalid, E.New("unknown level ", strconv.Quote(o.Level), "; the levels are debug, info, default, error and fault"))
		}
		filter.Least = &level
	}
	return filter, nil
}

type logEntry struct {
	Time      int64  `json:"time"`
	PID       uint32 `json:"pid"`
	Process   string `json:"process"`
	Level     string `json:"level"`
	Subsystem string `json:"subsystem,omitempty"`
	Category  string `json:"category,omitempty"`
	Message   string `json:"message"`
}

func logEntryOf(entry ostrace.Entry) logEntry {
	return logEntry{
		Time: entry.Time.UnixMilli(), PID: entry.PID, Process: entry.Process, Level: entry.Level.String(),
		Subsystem: entry.Subsystem, Category: entry.Category, Message: entry.Message,
	}
}

func (e *engine) watchLogs(ctx context.Context, call *operation, publish func(any, error), ended func(error)) error {
	var options logOptions
	if err := call.decode(0, &strict{&options}); err != nil {
		return err
	}
	filter, err := options.filter()
	if err != nil {
		return err
	}
	phone, err := call.phone()
	if err != nil {
		return err
	}
	go func() {
		ended(phone.Logs(ctx, filter, func(entry ostrace.Entry) { publish(logEntryOf(entry), nil) }))
	}()
	return nil
}
