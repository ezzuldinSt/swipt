package automation

import (
	"context"
	"os"
	"strconv"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/device"
)

type installProgress struct {
	Stage   string `json:"stage"`
	Percent int    `json:"percent"`
}

func installProgressOf(progress device.InstallProgress) installProgress {
	return installProgress{Stage: progress.Stage, Percent: progress.Percent}
}

// watchInstall installs the build at a file location, publishing its progress
// and then the installed app.
func (e *engine) watchInstall(ctx context.Context, call *operation, publish func(any, error), ended func(error)) error {
	var kind, name string
	if err := call.decode(2, &kind, &name); err != nil {
		return err
	}
	phone, err := call.phone()
	if err != nil {
		return err
	}
	at, err := e.fileLocation(ctx, kind, name)
	if err != nil {
		return err
	}
	defer at.root.Close()
	opened, err := at.root.open(at.name)
	if err != nil {
		return err
	}
	file, local := opened.(*os.File)
	if !local {
		_ = opened.Close()
		return E.Cause1(ErrInvalid, E.New("the build must be a file on this computer"))
	}
	stat, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return err
	}
	go func() {
		defer file.Close()
		info, err := phone.Install(ctx, file, stat.Size(), func(progress device.InstallProgress) {
			publish(installProgressOf(progress), nil)
		})
		if err != nil {
			ended(err)
			return
		}
		publish(map[string]any{"installed": appInfo{BundleID: info.BundleID, Name: info.Name, Version: info.Version, Build: info.Build}}, nil)
	}()
	return nil
}

// watchUninstall removes an app, publishing its progress and then done.
func (e *engine) watchUninstall(ctx context.Context, call *operation, publish func(any, error), ended func(error)) error {
	var bundleID string
	if err := call.decode(1, &bundleID); err != nil {
		return err
	}
	if !bundleIDPattern.MatchString(bundleID) {
		return E.Cause1(ErrInvalid, E.New(strconv.Quote(bundleID), " is not a bundle ID"))
	}
	phone, err := call.phone()
	if err != nil {
		return err
	}
	go func() {
		err := phone.Uninstall(ctx, bundleID, func(progress device.InstallProgress) {
			publish(installProgressOf(progress), nil)
		})
		if err != nil {
			ended(err)
			return
		}
		publish(map[string]any{"done": true}, nil)
	}()
	return nil
}
