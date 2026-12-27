package device

import (
	"context"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/afc"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
	"github.com/swipt-automation/swipt/internal/coredevice/instproxy"
)

// The device's file service as RSD lists it, whose root holds the staging
// directory the installation proxy reads packages from.
const afcService = "com.apple.afc.shim.remote"

// InstallProgress is a step of an installation: StageUploading while the
// package goes to the device, then the proxy's stages such as
// VerifyingApplication and InstallingApplication. Percent is -1 until the
// device says.
type InstallProgress struct {
	Stage   string
	Percent int
}

const StageUploading = "Uploading"

type countingReader struct {
	io.Reader
	read   int64
	size   int64
	report func(percent int)
	last   int
}

func (r *countingReader) Read(buffer []byte) (int, error) {
	n, err := r.Reader.Read(buffer)
	r.read += int64(n)
	if r.size > 0 {
		if percent := int(r.read * 100 / r.size); percent != r.last {
			r.last = percent
			r.report(percent)
		}
	}
	return n, err
}

// Install uploads an .ipa to the device's staging directory and installs it
// as a developer build, replacing the app when it is installed, and answers
// what the package says about the app. A package that is not an .ipa is
// ErrInvalid.
func (p *Phone) Install(ctx context.Context, archive io.ReaderAt, size int64, progress func(InstallProgress)) (instproxy.PackageInfo, error) {
	info, err := instproxy.ReadPackage(archive, size)
	if err != nil {
		return info, E.Cause1(ErrInvalid, err)
	}
	c, ctx, done, err := p.begin(ctx)
	if err != nil {
		return info, err
	}
	defer done()
	conn, err := c.device.DialShim(ctx, afcService)
	if err != nil {
		return info, E.Cause(err, "connect to the device's files")
	}
	files := afc.New(conn.Conn())
	defer files.Close()
	defer context.AfterFunc(ctx, func() { files.Close() })()
	if err = files.MakeDirectory(instproxy.StagingDirectory); err != nil {
		return info, E.Cause(err, "create the staging directory")
	}
	staged := path.Join(instproxy.StagingDirectory, info.BundleID+".ipa")
	if progress != nil {
		progress(InstallProgress{Stage: StageUploading, Percent: 0})
	}
	source := &countingReader{Reader: io.NewSectionReader(archive, 0, size), size: size, report: func(percent int) {
		if progress != nil {
			progress(InstallProgress{Stage: StageUploading, Percent: percent})
		}
	}}
	// Before the upload, which creates the file first: one cut short, as by a full device,
	// must not leave its part in the staging directory.
	defer func() { _ = files.Remove(staged) }()
	if err = files.Upload(staged, source); err != nil {
		if ctx.Err() != nil {
			return info, ctx.Err()
		}
		return info, E.Cause(err, "upload the package")
	}
	proxy, err := c.device.DialShim(ctx, instproxy.RemoteService)
	if err != nil {
		return info, E.Cause(err, "connect to the installation proxy")
	}
	defer proxy.Close()
	err = instproxy.Install(ctx, proxy, staged, func(step instproxy.Progress) {
		if progress != nil {
			progress(InstallProgress{Stage: step.Status, Percent: step.Percent})
		}
	})
	if err != nil {
		return info, err
	}
	c.logger.Info("installed ", info.BundleID, " ", info.Version, " (", info.Build, ")")
	return info, nil
}

// Uninstall removes an app through the installation proxy. The proxy
// reports success for an app that is not installed, so one is ErrNotFound.
func (p *Phone) Uninstall(ctx context.Context, bundleID string, progress func(InstallProgress)) error {
	c, ctx, done, err := p.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	installed, err := apps.List(ctx, c.device)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(installed, func(app apps.App) bool { return strings.EqualFold(app.BundleID, bundleID) }) {
		return E.Cause1(ErrNotFound, E.New("no app ", strconv.Quote(bundleID), " is installed"))
	}
	proxy, err := c.device.DialShim(ctx, instproxy.RemoteService)
	if err != nil {
		return E.Cause(err, "connect to the installation proxy")
	}
	defer proxy.Close()
	err = instproxy.Uninstall(ctx, proxy, bundleID, func(step instproxy.Progress) {
		if progress != nil {
			progress(InstallProgress{Stage: step.Status, Percent: step.Percent})
		}
	})
	if err != nil {
		return err
	}
	c.logger.Info("uninstalled ", bundleID)
	return nil
}
