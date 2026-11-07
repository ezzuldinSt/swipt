// Package housearrest reaches an installed app's sandbox container through
// com.apple.mobile.house_arrest, which vends it over AFC.
package housearrest

import (
	"context"
	"fmt"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/afc"
	"github.com/swipt-automation/swipt/internal/coredevice/rsd"
)

// Service is the lockdown service as RSD lists it; lockdownd names it
// com.apple.mobile.house_arrest (pymobiledevice3 776d601,
// pymobiledevice3/services/house_arrest.py:34-35).
const Service = "com.apple.mobile.house_arrest.shim.remote"

// The commands and their reply follow pymobiledevice3 776d601,
// pymobiledevice3/services/house_arrest.py:10-14, 71-88: VendContainer vends
// the whole container, which the device allows for an app it can debug, and
// VendDocuments its Documents directory, which an app with file sharing on
// allows; the reply is Status Complete, or Error.
const (
	commandContainer = "VendContainer"
	commandDocuments = "VendDocuments"

	errorNotInstalled = "ApplicationLookupFailed"

	// DocumentsRoot is where VendDocuments puts the Documents directory.
	DocumentsRoot = "/Documents"
)

var (
	ErrNotInstalled = E.New("housearrest: no such app is installed")
	// ErrRefused is the device declining to vend a container, which it does for
	// an App Store app's whole container.
	ErrRefused = E.New("housearrest: the device refused to open the container")
)

// Open vends the container of the app, or its Documents directory alone, and
// answers an AFC client of it; Close ends the vend.
func Open(ctx context.Context, device *coredevice.Device, bundleID string, documentsOnly bool) (*afc.Client, error) {
	conn, err := device.DialShim(ctx, Service)
	if err != nil {
		return nil, E.Cause(err, "housearrest: connect")
	}
	if err = vend(ctx, conn, bundleID, documentsOnly); err != nil {
		conn.Close()
		return nil, err
	}
	return afc.New(conn.Conn()), nil
}

func vend(ctx context.Context, conn *rsd.PlistConn, bundleID string, documentsOnly bool) error {
	command := commandContainer
	if documentsOnly {
		command = commandDocuments
	}
	reply, err := conn.Request(ctx, map[string]any{"Command": command, "Identifier": bundleID})
	if err != nil {
		return E.Cause(err, "housearrest: ", command, " ", bundleID)
	}
	if failure, failed := reply["Error"]; failed {
		message := fmt.Sprint(failure)
		if message == errorNotInstalled {
			return E.Cause(ErrNotInstalled, bundleID)
		}
		return E.Cause(ErrRefused, strings.TrimSuffix(command, "Vend"), " of ", bundleID, ": ", message)
	}
	if reply["Status"] != "Complete" {
		return E.New("housearrest: unexpected reply to ", command, ": ", fmt.Sprint(reply))
	}
	return nil
}
