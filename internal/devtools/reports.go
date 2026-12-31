package devtools

import (
	"context"
	"path/filepath"

	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
	"github.com/swipt-automation/swipt/internal/debugger"
	"github.com/swipt-automation/swipt/internal/lldb"
	"github.com/swipt-automation/swipt/internal/symbols"
)

// reportNames are what names the frames of reports, made when a report is first read.
func (m *Manager) reportNames() crashreports.Names {
	m.named.Do(func() {
		var folders []string
		if tools, err := lldb.Find(); err == nil {
			folders = append(folders, filepath.Dir(tools.Adapter))
		}
		demangler := symbols.NewDemangler(folders...)
		libraries := debugger.NewLibraryNames(m.SystemSymbols)
		m.kept = libraries
		m.names = crashreports.Names{Build: m.Symbols.Table, System: libraries.Table, InCache: libraries.InCache, Demangle: demangler.Names}
	})
	return m.names
}

// Report writes a report of the device's as Xcode shows it: a crash, a hang, too much use of the
// processor or the disk, memory that ran out, a panic. Its frames are named with the builds on this
// computer, what the device said, and what is kept of the system's libraries.
func (m *Manager) Report(data []byte, options crashreports.ReadOptions) (string, error) {
	options.Names = m.reportNames()
	return crashreports.Readable(data, options)
}

// ReportFile writes a report that is in a file of this computer, from this device or another: a .ips
// or .crash file, or what MetricKit gave an app as JSON.
func (m *Manager) ReportFile(data []byte, options crashreports.ReadOptions) (string, error) {
	options.Names = m.reportNames()
	return crashreports.ReadableFile(data, options)
}

// Reports lists the device's reports, the newest first.
func (m *Manager) Reports(ctx context.Context) ([]crashreports.Report, error) {
	return m.host.CrashReports(ctx)
}

// ReadReport reads one of the device's reports.
func (m *Manager) ReadReport(ctx context.Context, name string) ([]byte, error) {
	if err := crashreports.CheckName(name); err != nil {
		return nil, err
	}
	return m.host.CrashReport(ctx, name)
}

// ReportText reads one of the device's reports and writes it as Xcode shows it.
func (m *Manager) ReportText(ctx context.Context, name string, options crashreports.ReadOptions) (string, error) {
	data, err := m.ReadReport(ctx, name)
	if err != nil {
		return "", err
	}
	return m.Report(data, options)
}
