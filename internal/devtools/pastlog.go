package devtools

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
	"github.com/swipt-automation/swipt/internal/coredevice/ostrace"
	"github.com/swipt-automation/swipt/internal/unifiedlog"
)

// LogQuery asks for what the device logged before now.
type LogQuery struct {
	// Last is how far back to look from now; Since and Until bound the time instead, by the
	// device's clock.
	Last         time.Duration
	Since, Until time.Time
	// Process is the name of an executable or an installed app's bundle identifier.
	Process string
	PID     int
	// Subsystem and Category are those of the entries, and Contains is in their text.
	Subsystem, Category, Contains string
	// Least is the least severe level.
	Least *ostrace.Level
	// Activities and Signposts take in what marks these.
	Activities, Signposts bool
	// Count keeps only so many of the newest.
	Count int
	// match picks the entries instead of all but the time.
	match func(entry *unifiedlog.Entry) bool
}

// pastLog is the log as it was collected last. It stays for a moment, for further questions about
// the same time.
type pastLog struct {
	archive *unifiedlog.Archive
	folder  string
	// since is how far it reaches back, and at when it was collected, by the device's clock.
	since, at time.Time
	collected time.Time
}

const (
	// pastLogKept is how long a collected log answers questions about what was before it.
	pastLogKept = 2 * time.Minute
	// pastLogFresh is how old it may be for a question that reaches up to now.
	pastLogFresh = 10 * time.Second

	logsFolder  = "Logs"
	textsFolder = "Texts"
)

// logFolder is where logs are kept as they are read, and the texts of their entries.
func (m *Manager) logFolder() (string, error) {
	if m.Logs == "" {
		return "", E.New("no folder is set for logs")
	}
	return m.Logs, os.MkdirAll(m.Logs, 0o755)
}

// Past is what the device logged.
type Past struct {
	Entries []unifiedlog.Entry
	// Now is what time it was on the device.
	Now time.Time
	// From is since when the device has all it keeps, if that is later than what was asked for.
	From time.Time
	// Unread is why a part of the log could not be read.
	Unread error
}

// PastLog reads what the device logged before now, without anybody having listened. The device keeps
// some hours of it, less of what is of no matter; debug messages it only keeps where it is told to.
func (m *Manager) PastLog(ctx context.Context, query LogQuery) (*Past, error) {
	device, _, release, err := m.host.UseDevice(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	now, err := device.Time(ctx)
	if err != nil {
		return nil, err
	}
	if query.Last > 0 {
		query.Since = now.Add(-query.Last)
	}
	appPath := ""
	if strings.Contains(query.Process, ".") {
		installed, err := apps.List(ctx, device)
		if err != nil {
			return nil, err
		}
		for _, app := range installed {
			if strings.EqualFold(app.BundleID, query.Process) {
				appPath = app.Path
			}
		}
	}
	m.reading.Lock()
	defer m.reading.Unlock()
	kept := m.past
	reaches := kept != nil && !kept.since.After(query.Since) && time.Since(kept.collected) < pastLogKept
	if reaches && (query.Until.IsZero() || query.Until.After(kept.at)) {
		reaches = time.Since(kept.collected) < pastLogFresh
	}
	if !reaches {
		if kept, err = m.collectLog(ctx, query.Since, now, func(ctx context.Context, options ostrace.ArchiveOptions) (archiveStream, error) {
			return ostrace.Archive(ctx, device, options)
		}); err != nil {
			return nil, err
		}
	}
	past := &Past{Now: now}
	if past.Entries, past.Unread = kept.archive.Read(query.query(appPath)); past.Unread != nil && len(past.Entries) == 0 {
		return nil, past.Unread
	}
	for index := range past.Entries {
		entry := &past.Entries[index]
		entry.Message = m.IssueText(entry.Subsystem, entry.Image, entry.Message)
	}
	if from := kept.archive.From(); from.After(query.Since) {
		past.From = from.In(now.Location())
	}
	return past, nil
}

type archiveStream interface {
	Read([]byte) (int, error)
	Close() error
}

func (m *Manager) collectLog(ctx context.Context, since, now time.Time, open func(context.Context, ostrace.ArchiveOptions) (archiveStream, error)) (*pastLog, error) {
	m.forgetLog()
	logs, err := m.logFolder()
	if err != nil {
		return nil, err
	}
	folder, err := os.MkdirTemp(logs, "Collected-")
	if err != nil {
		return nil, err
	}
	kept := &pastLog{folder: folder, since: since, at: now, collected: time.Now()}
	texts := filepath.Join(logs, textsFolder)
	stream, err := open(ctx, ostrace.ArchiveOptions{Since: since})
	if err == nil {
		_, err = unifiedlog.Collect(stream, folder, texts)
		stream.Close()
	}
	if err == nil {
		kept.archive, err = unifiedlog.OpenArchive(unifiedlog.Collected(folder, texts))
	}
	if err != nil {
		return nil, errors.Join(E.Cause(err, "collect the device's log"), os.RemoveAll(folder))
	}
	m.past = kept
	return kept, nil
}

// forgetLog removes the log that was collected last: it holds what every app of the device wrote.
func (m *Manager) forgetLog() {
	if m.past != nil {
		_ = os.RemoveAll(m.past.folder)
		m.past = nil
	}
}

// forgetOldLogs removes what a server that was ended left of logs.
func forgetOldLogs(logs string) {
	left, _ := filepath.Glob(filepath.Join(logs, "Collected-*"))
	for _, folder := range left {
		_ = os.RemoveAll(folder)
	}
}

// SaveLog writes the device's log since a time into a new folder that ends in .logarchive, which
// Console, Instruments and the log command of a Mac read.
func (m *Manager) SaveLog(ctx context.Context, since time.Time, folder string) (size int64, err error) {
	if !strings.HasSuffix(strings.ToLower(folder), ".logarchive") {
		folder += ".logarchive"
	}
	if err = os.Mkdir(folder, 0o755); err != nil {
		return 0, err
	}
	device, _, release, err := m.host.UseDevice(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	stream, err := ostrace.Archive(ctx, device, ostrace.ArchiveOptions{Since: since})
	if err != nil {
		return 0, err
	}
	defer stream.Close()
	return unifiedlog.Extract(stream, folder)
}

// DeviceTime is what time it is on the device.
func (m *Manager) DeviceTime(ctx context.Context) (time.Time, error) {
	device, _, release, err := m.host.UseDevice(ctx)
	if err != nil {
		return time.Time{}, err
	}
	defer release()
	return device.Time(ctx)
}

func (q *LogQuery) query(appPath string) unifiedlog.Query {
	if q.match != nil {
		return unifiedlog.Query{Since: q.Since, Until: q.Until, Match: q.match}
	}
	contains := strings.ToLower(q.Contains)
	return unifiedlog.Query{Since: q.Since, Until: q.Until, PID: uint32(max(q.PID, 0)), Last: q.Count, Match: func(entry *unifiedlog.Entry) bool {
		switch entry.Kind {
		case unifiedlog.KindActivity:
			if !q.Activities {
				return false
			}
		case unifiedlog.KindSignpost:
			if !q.Signposts {
				return false
			}
		case unifiedlog.KindLog:
			if q.Least != nil && ostrace.Level(entry.Level).Rank() < q.Least.Rank() {
				return false
			}
		}
		if q.Process != "" && !strings.EqualFold(entry.Name(), q.Process) && (appPath == "" || !strings.HasPrefix(withoutPrivate(entry.Process), withoutPrivate(appPath)+"/")) {
			return false
		}
		if q.Subsystem != "" && !strings.EqualFold(entry.Subsystem, q.Subsystem) || q.Category != "" && !strings.EqualFold(entry.Category, q.Category) {
			return false
		}
		return contains == "" || strings.Contains(strings.ToLower(entry.Message), contains)
	}}
}

// withoutPrivate takes away what a path of an app may begin with or not.
func withoutPrivate(path string) string { return strings.TrimPrefix(path, "/private") }

// LogPlace tells where in the source of a build on this computer an entry was logged, by the binary
// and how far in it the call returns; nothing if it is none of those.
func (m *Manager) LogPlace(uuid string, offset uint64) string {
	places := crashreports.Names{Build: m.Symbols.Table}.At(uuid, offset, true)
	if len(places) == 0 || places[0].File == "" {
		return ""
	}
	return (&Log{File: places[0].File, Line: places[0].Line}).Place()
}

// PastLogText writes an entry in a line. With details it tells the thread, the activity, the binary and
// the place in the source too.
func (m *Manager) PastLogText(entry *unifiedlog.Entry, details bool) string {
	var out strings.Builder
	out.WriteString(entry.Time.Format("15:04:05.000000") + " " + cmp.Or(entry.Name(), "?") + "[" + strconv.FormatUint(uint64(entry.PID), 10))
	if details {
		out.WriteString(":0x" + strconv.FormatUint(entry.Thread, 16))
	}
	out.WriteString("] <" + kindText(entry) + ">")
	if entry.Subsystem != "" || entry.Category != "" {
		out.WriteString(" [" + entry.Subsystem + ":" + entry.Category + "]")
	}
	out.WriteString(" " + strings.ReplaceAll(entry.Message, "\n", "\n    "))
	if entry.Kind == unifiedlog.KindLoss {
		out.WriteString(" " + strconv.FormatUint(entry.Lost, 10) + " entries were lost")
	}
	if details {
		if entry.Activity != 0 {
			out.WriteString("  {activity " + strconv.FormatUint(entry.Activity, 10) + "}")
		}
		if entry.Image != "" && entry.Image != entry.Process {
			out.WriteString("  (" + filepath.Base(filepath.FromSlash(entry.Image)) + ")")
		}
	}
	if place := m.LogPlace(entry.ImageUUID.String(), entry.ImageOffset); place != "" {
		out.WriteString("  (" + place + ")")
	}
	return out.String()
}

func kindText(entry *unifiedlog.Entry) string {
	switch entry.Kind {
	case unifiedlog.KindLog:
		return ostrace.Level(entry.Level).String()
	case unifiedlog.KindSignpost:
		return strings.TrimSpace("signpost " + entry.Signpost.Phase + " " + entry.Signpost.Name)
	}
	return entry.Kind.String()
}
