// Package instproxy installs and removes apps through
// com.apple.mobile.installation_proxy.
package instproxy

import (
	"context"
	"fmt"
	"net"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/rsd"
)

const (
	// Service is the lockdown service's name, and RemoteService the name RSD
	// lists it under.
	Service       = "com.apple.mobile.installation_proxy"
	RemoteService = "com.apple.mobile.installation_proxy.shim.remote"

	// StagingDirectory is where com.apple.afc lets a package be uploaded for
	// the proxy to install (pymobiledevice3 776d601,
	// pymobiledevice3/services/installation_proxy.py:19, 312-320).
	StagingDirectory = "PublicStaging"

	statusComplete = "Complete"
)

// Progress is a status message of a command: its stage, such as
// CreatingStagingDirectory or VerifyingApplication, and how far it is
// (pymobiledevice3 776d601, pymobiledevice3/services/installation_proxy.py:80-105).
type Progress struct {
	Status  string
	Percent int
}

// An Error is a command's failure as the proxy reports it, such as
// ApplicationVerificationFailed with what the device checked.
type Error struct {
	Name        string
	Description string
}

func (e *Error) Error() string {
	if e.Description == "" {
		return "instproxy: " + e.Name
	}
	return "instproxy: " + e.Name + ": " + e.Description
}

// Run sends a command and reads its status messages until Status is Complete
// or Error is set (go-ios 6910f3b, ios/installationproxy/installationproxy.go:111,
// 169-173), reporting each stage to progress.
func Run(ctx context.Context, conn *rsd.PlistConn, command map[string]any, progress func(Progress)) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer func() {
		if !stop() {
			err = ctx.Err()
		}
	}()
	if err = conn.Send(command); err != nil {
		return err
	}
	last := Progress{Percent: -1}
	for {
		reply, err := conn.Receive()
		if err != nil {
			return err
		}
		if failure, failed := reply["Error"]; failed {
			description, _ := reply["ErrorDescription"].(string)
			return &Error{Name: fmt.Sprint(failure), Description: description}
		}
		status, _ := reply["Status"].(string)
		if status == statusComplete {
			return nil
		}
		current := Progress{Status: status, Percent: last.Percent}
		switch percent := reply["PercentComplete"].(type) {
		case uint64:
			current.Percent = int(percent)
		case int64:
			current.Percent = int(percent)
		case float64:
			current.Percent = int(percent)
		}
		if progress != nil && (status != "" || current.Percent >= 0) && current != last {
			progress(current)
		}
		last = current
	}
}

// Install installs the package staged at packagePath, a path under the AFC
// root, as a developer build (pymobiledevice3 776d601,
// pymobiledevice3/services/installation_proxy.py:308-309, 350-358).
func Install(ctx context.Context, conn *rsd.PlistConn, packagePath string, progress func(Progress)) error {
	err := Run(ctx, conn, map[string]any{
		"Command":       "Install",
		"PackagePath":   packagePath,
		"ClientOptions": map[string]any{"PackageType": "Developer"},
	}, progress)
	if err != nil {
		return E.Cause(err, "install ", packagePath)
	}
	return nil
}

// Uninstall removes the app (pymobiledevice3 776d601,
// pymobiledevice3/services/installation_proxy.py:183-203).
func Uninstall(ctx context.Context, conn *rsd.PlistConn, bundleID string, progress func(Progress)) error {
	err := Run(ctx, conn, map[string]any{
		"Command":               "Uninstall",
		"ApplicationIdentifier": bundleID,
		"ClientOptions":         map[string]any{},
	}, progress)
	if err != nil {
		return E.Cause(err, "uninstall ", bundleID)
	}
	return nil
}

// InstallStaged installs a staged package over a plain lockdown connection,
// for a guest's setup.
func InstallStaged(conn net.Conn, packagePath string) error {
	return Install(context.Background(), rsd.NewPlistConn(conn), packagePath, nil)
}
