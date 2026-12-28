package devtools

import (
	"context"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/instruments"
)

// heldCondition is the condition the device is kept in. It lasts as long as the connection.
type heldCondition struct {
	conditions *instruments.Conditions
	device     *coredevice.Device
	release    func()
}

func (h *heldCondition) end() {
	h.conditions.Close()
	h.release()
}

// totalLoss is in the name of the network condition that lets nothing through.
const totalLoss = "100PctLoss"

// withConditions gives do the service for conditions, and keeps the connection to it if do
// says that a condition is active then.
func (m *Manager) withConditions(ctx context.Context, do func(held *heldCondition) (active bool, err error)) error {
	m.conditioning.Lock()
	defer m.conditioning.Unlock()
	held := m.condition
	if held != nil && held.conditions.Err() != nil {
		held.end()
		held, m.condition = nil, nil
	}
	if held == nil {
		device, connection, release, err := m.host.UseDevice(m.ctx)
		if err != nil {
			return err
		}
		conditions, err := instruments.DialConditions(ctx, connection, device)
		if err != nil {
			release()
			return err
		}
		held = &heldCondition{conditions, device, release}
	}
	active, err := do(held)
	// What is active stays so when the call failed: then it is not known.
	if active || err != nil && m.condition == held {
		m.condition = held
		return err
	}
	held.end()
	m.condition = nil
	return err
}

// DeviceConditions lists the conditions the device can act as if it were in: heat, slow networks.
func (m *Manager) DeviceConditions(ctx context.Context) (listed []instruments.Condition, err error) {
	err = m.withConditions(ctx, func(held *heldCondition) (bool, error) {
		listed, err = held.conditions.List(ctx)
		return m.condition != nil, err
	})
	return listed, err
}

// SetDeviceCondition puts the device in a condition, by its profile's identifier.
func (m *Manager) SetDeviceCondition(ctx context.Context, id string) (condition instruments.Condition, profile instruments.Profile, err error) {
	err = m.withConditions(ctx, func(held *heldCondition) (bool, error) {
		before := m.condition != nil
		listed, err := held.conditions.List(ctx)
		if err != nil {
			return before, err
		}
		var known []string
		for _, condition = range listed {
			for _, profile = range condition.Profiles {
				if !strings.EqualFold(profile.ID, id) {
					known = append(known, profile.ID)
					continue
				}
				if _, remote := held.device.TransportAddr(); strings.Contains(profile.ID, totalLoss) && !remote.Addr().Unmap().IsLoopback() {
					return before, E.New("the device is connected over Wi-Fi, which this would cut: connect it by cable first")
				}
				if err = held.conditions.Begin(ctx, condition.ID, profile.ID); err != nil {
					return before, E.Cause(err, "begin ", profile.ID)
				}
				return true, nil
			}
		}
		return before, E.New("the device has no condition ", id, "; it has ", strings.Join(known, ", "))
	})
	return condition, profile, err
}

// EndDeviceCondition puts the device back as it was.
func (m *Manager) EndDeviceCondition(ctx context.Context) error {
	return m.withConditions(ctx, func(held *heldCondition) (bool, error) {
		return false, held.conditions.End(ctx)
	})
}

func (m *Manager) forgetCondition() {
	m.conditioning.Lock()
	defer m.conditioning.Unlock()
	if m.condition != nil {
		m.condition.end()
		m.condition = nil
	}
}
