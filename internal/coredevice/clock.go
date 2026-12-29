package coredevice

import (
	"context"
	"fmt"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/rsd"
)

// Time answers what time it is on the device, in its zone. It may differ from this computer's by
// hours, and what the device writes down is in its own.
func (d *Device) Time(ctx context.Context) (time.Time, error) {
	conn, err := d.DialShim(ctx, remoteLockdownService)
	if err != nil {
		return time.Time{}, err
	}
	defer conn.Close()
	now, err := lockdownNumber(ctx, conn, "TimeIntervalSince1970")
	if err != nil {
		return time.Time{}, E.Cause(err, "read the device's clock")
	}
	zone, err := lockdownNumber(ctx, conn, "TimeZoneOffsetFromUTC")
	if err != nil {
		return time.Time{}, E.Cause(err, "read the device's time zone")
	}
	return time.UnixMicro(int64(now * 1e6)).In(time.FixedZone("", int(zone))), nil
}

func lockdownNumber(ctx context.Context, conn *rsd.PlistConn, key string) (float64, error) {
	reply, err := conn.Request(ctx, map[string]any{"Label": checkinLabel, "ProtocolVersion": "2", "Request": "GetValue", "Key": key})
	if err != nil {
		return 0, err
	}
	if message, failed := reply["Error"]; failed {
		return 0, E.New(key, ": ", fmt.Sprint(message))
	}
	switch value := reply["Value"].(type) {
	case float64:
		return value, nil
	case float32:
		return float64(value), nil
	case uint64:
		return float64(value), nil
	case int64:
		return float64(value), nil
	}
	return 0, E.New(key, " is no number")
}
