package device

import (
	"context"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/afc"
	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
)

// crashReports runs use on the vended crash reports directory. A missing
// report is ErrNotFound.
func (p *Phone) crashReports(ctx context.Context, flush bool, use func(files *afc.Client, open func() (crashreports.Folder, error)) error) error {
	c, ctx, done, err := p.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	if flush {
		// The mover only hurries reports along; the directory lists without it.
		if err = crashreports.Flush(ctx, c.device); err != nil && ctx.Err() == nil {
			c.logger.Debug(E.Cause(err, "flush the crash reports"))
		}
	}
	open := func() (*afc.Client, error) {
		files, err := crashreports.Open(ctx, c.device)
		if err == nil {
			context.AfterFunc(ctx, func() { files.Close() })
		}
		return files, err
	}
	files, err := open()
	if err != nil {
		return err
	}
	defer files.Close()
	err = use(files, func() (crashreports.Folder, error) { return open() })
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if afc.IsNotFound(err) {
		return E.Cause1(ErrNotFound, err)
	}
	return err
}

// CrashReports lists the device's crash reports, newest first, after asking
// the device to move pending ones into the directory.
func (p *Phone) CrashReports(ctx context.Context) (reports []crashreports.Report, err error) {
	err = p.crashReports(ctx, true, func(files *afc.Client, open func() (crashreports.Folder, error)) error {
		reports, err = p.reports.List(files, open)
		return err
	})
	return reports, err
}

// CrashReport reads a report's text.
func (p *Phone) CrashReport(ctx context.Context, name string) (data []byte, err error) {
	err = p.crashReports(ctx, false, func(files *afc.Client, _ func() (crashreports.Folder, error)) error {
		data, err = crashreports.Read(files, name)
		return err
	})
	return data, err
}

// RemoveCrashReport deletes a report.
func (p *Phone) RemoveCrashReport(ctx context.Context, name string) error {
	return p.crashReports(ctx, false, func(files *afc.Client, _ func() (crashreports.Folder, error)) error {
		return crashreports.Remove(files, name)
	})
}
