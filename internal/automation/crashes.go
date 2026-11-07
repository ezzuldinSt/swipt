package automation

import (
	"context"
	"strconv"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
)

type crashReport struct {
	Name        string `json:"name"`
	Process     string `json:"process"`
	BundleID    string `json:"bundleId,omitempty"`
	Date        int64  `json:"date"`
	BugType     string `json:"bugType,omitempty"`
	OS          string `json:"os,omitempty"`
	Version     string `json:"version,omitempty"`
	PID         int    `json:"pid,omitempty"`
	Exception   string `json:"exception,omitempty"`
	Termination string `json:"termination,omitempty"`
}

func crashReportOf(report crashreports.Report) crashReport {
	out := crashReport{
		Name: report.Name, Process: report.Process, BundleID: report.BundleID, BugType: report.BugType,
		OS: report.OSVersion, Version: report.AppVersion, PID: report.PID, Exception: report.Exception, Termination: report.Termination,
	}
	if !report.Date.IsZero() {
		out.Date = report.Date.UnixMilli()
	}
	return out
}

func deviceCrashReports(ctx context.Context, call *operation) (any, error) {
	if err := call.decode(0); err != nil {
		return nil, err
	}
	phone, err := call.phone()
	if err != nil {
		return nil, err
	}
	reports, err := phone.CrashReports(ctx)
	if err != nil {
		return nil, err
	}
	return common.Map(reports, crashReportOf), nil
}

func crashReportName(call *operation) (string, error) {
	var name string
	if err := call.decode(1, &name); err != nil {
		return "", err
	}
	if err := crashreports.CheckName(name); err != nil {
		return "", E.Cause1(ErrInvalid, E.New(strconv.Quote(name), " is not a crash report's name"))
	}
	return name, nil
}

func deviceCrashReport(ctx context.Context, call *operation) (any, error) {
	name, err := crashReportName(call)
	if err != nil {
		return nil, err
	}
	phone, err := call.phone()
	if err != nil {
		return nil, err
	}
	data, err := phone.CrashReport(ctx, name)
	if err != nil {
		return nil, err
	}
	return string(data), nil
}

func deviceDeleteCrashReport(ctx context.Context, call *operation) (any, error) {
	name, err := crashReportName(call)
	if err != nil {
		return nil, err
	}
	phone, err := call.phone()
	if err != nil {
		return nil, err
	}
	return nil, phone.RemoveCrashReport(ctx, name)
}
