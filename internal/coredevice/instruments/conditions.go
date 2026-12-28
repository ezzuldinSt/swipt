package instruments

import (
	"context"
	"net"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/dtx"
)

// What Xcode's Devices window calls device conditions: the device acts as if it were hot, or its
// network slow, until the condition is ended or the connection that asked for it is closed. One
// is active at a time. The calls are as pymobiledevice3 makes them (pymobiledevice3 cae0191,
// pymobiledevice3/services/dvt/instruments/condition_inducer.py).
const (
	conditionService = "com.apple.instruments.server.services.ConditionInducer"
	conditionChannel = 1
)

// Condition is a kind of condition, such as the thermal one, with the profiles there are of it.
type Condition struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Active   bool      `json:"active"`
	Profiles []Profile `json:"profiles"`
}

type Profile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Active      bool   `json:"active"`
}

// Conditions keeps the device in a condition for as long as it is open.
type Conditions struct{ conn *dtx.Conn }

// DialConditions connects to the service. ctx bounds the start, and owner the connection's life.
func DialConditions(ctx, owner context.Context, device *coredevice.Device) (*Conditions, error) {
	conn, err := device.DialService(ctx, serviceName)
	if err != nil {
		return nil, E.Cause(err, "instruments: connect")
	}
	return newConditions(ctx, owner, conn)
}

func newConditions(ctx, owner context.Context, conn net.Conn) (*Conditions, error) {
	service, err := dtx.NewConn(owner, conn, func(dtx.Event) (any, bool) { return nil, true })
	if err != nil {
		conn.Close()
		return nil, E.Cause(err, "instruments: initialize DTX")
	}
	err = service.Notify(ctx, 0, "_notifyOfPublishedCapabilities:", map[string]any{
		"com.apple.private.DTXBlockCompression": int64(0), "com.apple.private.DTXConnection": int64(1),
	})
	if err == nil {
		_, err = service.Invoke(ctx, 0, "_requestChannelWithCode:identifier:", dtx.Int32(conditionChannel), conditionService)
	}
	if err != nil {
		service.Close()
		return nil, E.Cause(err, "instruments: open ", conditionService)
	}
	return &Conditions{service}, nil
}

// List answers the conditions the device knows, and which is active.
func (c *Conditions) List(ctx context.Context) ([]Condition, error) {
	answer, err := c.conn.Invoke(ctx, conditionChannel, "availableConditionInducers")
	if err != nil {
		return nil, err
	}
	groups, valid := answer.([]any)
	if !valid {
		return nil, E.New("instruments: the device does not list its conditions")
	}
	text := func(values map[string]any, name string) string {
		value, _ := values[name].(string)
		return value
	}
	conditions := make([]Condition, 0, len(groups))
	for _, group := range groups {
		values, _ := group.(map[string]any)
		condition := Condition{ID: text(values, "identifier"), Name: text(values, "name")}
		if condition.ID == "" {
			continue
		}
		condition.Active, _ = values["isActive"].(bool)
		active := text(values, "activeProfile")
		profiles, _ := values["profiles"].([]any)
		for _, each := range profiles {
			values, _ := each.(map[string]any)
			profile := Profile{ID: text(values, "identifier"), Name: text(values, "name"), Description: text(values, "description")}
			if profile.ID == "" {
				continue
			}
			profile.Active = condition.Active && profile.ID == active
			condition.Profiles = append(condition.Profiles, profile)
		}
		conditions = append(conditions, condition)
	}
	return conditions, nil
}

// Begin puts the device in a condition, in place of the one before.
func (c *Conditions) Begin(ctx context.Context, condition, profile string) error {
	_, err := c.conn.Invoke(ctx, conditionChannel, "enableConditionWithIdentifier:profileIdentifier:", condition, profile)
	return err
}

// End puts the device back as it was.
func (c *Conditions) End(ctx context.Context) error {
	_, err := c.conn.Invoke(ctx, conditionChannel, "disableActiveCondition")
	return err
}

func (c *Conditions) Close() error { return c.conn.Close() }

func (c *Conditions) Err() error { return c.conn.Err() }
