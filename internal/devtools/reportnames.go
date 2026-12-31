package devtools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/crashreports"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
	"github.com/swipt-automation/swipt/internal/debugger"
)

// The device leaves the functions of a report of too much use of the processor or the disk, of a hang
// or of a fault to who reads it, and Xcode names them from its copy of all the system's libraries. Here
// the names of a library are kept from when an app was debugged, so a report has others too. Those are
// read when they are asked for: an app is held at its start for it, as every process has all of the
// libraries in its memory.

// Lacking are the places of a report that nothing here names, by the UUID of the binary or the cache.
type Lacking map[string][]uint64

// cacheImagesName is the file that keeps what libraries a shared cache has.
const cacheImagesName = "cache.json"

// namesWait is how long the names of a report's libraries may take.
const namesWait = 5 * time.Minute

// ReportWith writes a report as Report does, or as ReportFile does if it is a file's, and answers what
// of it has no name here.
func (m *Manager) ReportWith(data []byte, file bool, options crashreports.ReadOptions) (text string, lacking Lacking, err error) {
	lacking = make(Lacking)
	options.Names = m.reportNames()
	options.Names.Lacks = func(uuid string, offset uint64) {
		if !slices.Contains(lacking[uuid], offset) {
			lacking[uuid] = append(lacking[uuid], offset)
		}
	}
	if file {
		text, err = crashreports.ReadableFile(data, options)
	} else {
		text, err = crashreports.Readable(data, options)
	}
	return text, lacking, err
}

// libraries are those of a cache's libraries that hold such places.
func (l Lacking) libraries(cache string, images []debugger.CacheImage) []debugger.CacheImage {
	var found []debugger.CacheImage
	offsets := l[cache]
	for _, image := range images {
		_, named := l[image.UUID]
		if named || slices.ContainsFunc(offsets, func(offset uint64) bool { return offset >= image.Offset && offset-image.Offset < image.Size }) {
			found = append(found, image)
		}
	}
	return found
}

// LackingText tells how many of the system's libraries have no names here, if any may be named: which
// are the system's is known once an app was held for its names.
func (m *Manager) LackingText(lacking Lacking) string {
	if len(lacking) == 0 || m.SystemSymbols == "" {
		return ""
	}
	known, count := false, 0
	files, _ := filepath.Glob(filepath.Join(m.SystemSymbols, "*", cacheImagesName))
	for _, file := range files {
		var images []debugger.CacheImage
		if data, err := os.ReadFile(file); err == nil && json.Unmarshal(data, &images) == nil {
			known = true
			cache := filepath.Base(filepath.Dir(file))
			kept := debugger.OpenLibraries(m.SystemSymbols, cache)
			for _, image := range lacking.libraries(cache, images) {
				// Of what the device itself has no name there is none to be had.
				if !kept.Complete(image.Path) {
					count++
				}
			}
		}
	}
	switch {
	case !known:
		return "Functions of the system's libraries may be among those without a name (???)"
	case count == 0:
		return ""
	case count == 1:
		return "A library of the system's has functions without a name here (???)"
	}
	return strconv.Itoa(count) + " libraries of the system's have functions without a name here (???)"
}

// FetchNames reads the names of the system's libraries that a report lacks from the device, and keeps
// them. An app that is signed for development is held at its start for it, and ended. It answers how
// many libraries have names now.
func (m *Manager) FetchNames(ctx context.Context, bundle string, lacking Lacking, progress func(string)) (libraries int, err error) {
	if m.SystemSymbols == "" {
		return 0, E.New("no folder keeps the system's symbols")
	}
	if bundle == "" {
		return 0, E.New("name an app that is signed for development")
	}
	if runs := m.earlier(bundle); len(runs) > 0 {
		return 0, E.New(bundle, " runs already, as run ", runs[0].ID, ", and would be ended for it: end that first, or name another app")
	}
	if progress == nil {
		progress = func(string) {}
	}
	ctx, cancel := context.WithTimeout(ctx, namesWait)
	defer cancel()
	progress("launching " + bundle)
	run, err := m.Start(ctx, StartOptions{Bundle: bundle, LogLevel: LogLevelNone, WithoutDiagnostics: true, suspended: true})
	if err != nil {
		return 0, E.Cause(err, "start ", bundle, " to read names from it")
	}
	defer func() {
		_ = run.Stop(context.WithoutCancel(ctx))
		run.close()
		m.forget(run)
	}()
	raw, err := m.dialDebugserver(ctx, run)
	if err != nil {
		return 0, err
	}
	client, err := debugserver.Connect(ctx, debugserver.NewConn(raw))
	if err != nil {
		raw.Close()
		return 0, err
	}
	defer client.Close()
	stop, err := client.Attach(ctx, run.PID)
	if err != nil {
		return 0, E.Cause(err, "attach to process ", run.PID)
	}
	session, err := debugger.New(ctx, client, m.Symbols, stop)
	if err != nil {
		return 0, err
	}
	session.SetSystemSymbols(m.SystemSymbols)
	// Only a process that has begun can map the file that has the names.
	event, reached, err := session.RunToEntry(ctx)
	if err != nil {
		return 0, err
	}
	if !reached {
		return 0, E.New("the process ", event.Text(), " before its main function")
	}
	cache, images, err := session.CacheImages(ctx)
	if err != nil {
		return 0, err
	}
	if data, err := json.Marshal(images); err == nil {
		folder := filepath.Join(m.SystemSymbols, cache)
		if err = os.MkdirAll(folder, 0o755); err == nil {
			_ = os.WriteFile(filepath.Join(folder, cacheImagesName), data, 0o644)
		}
	}
	kept, err := session.Libraries(ctx, true)
	if err != nil {
		return 0, err
	}
	defer kept.Close()
	wanted := slices.DeleteFunc(lacking.libraries(cache, images), func(image debugger.CacheImage) bool { return kept.Complete(image.Path) })
	if len(wanted) == 0 {
		return 0, nil
	}
	sort.Slice(wanted, func(i, j int) bool { return wanted[i].Path < wanted[j].Path })
	kept.Progress = func(done, total int) {
		progress("reading the names of the system's libraries: " + strconv.Itoa(done) + " of " + strconv.Itoa(total))
	}
	m.rememberCache(deviceKey(run), kept.UUID())
	if err = kept.PrepareNames(ctx, client, wanted); err != nil {
		return 0, E.Cause(err, "read the names of the system's libraries")
	}
	m.reportNames()
	m.kept.Forget()
	return len(wanted), nil
}

// NamedReport writes a report as ReportWith does. If the names of the system's libraries are missing it
// tells so, or has them read with the app that is named for it.
func (m *Manager) NamedReport(ctx context.Context, data []byte, file bool, options crashreports.ReadOptions, bundle string) (text, note string, err error) {
	text, lacking, err := m.ReportWith(data, file, options)
	if err != nil {
		return "", "", err
	}
	if bundle == "" {
		return text, m.LackingText(lacking), nil
	}
	if len(lacking) == 0 {
		return text, "", nil
	}
	count, err := m.FetchNames(ctx, bundle, lacking, nil)
	if err != nil {
		// The report is there all the same.
		return text, "the missing names could not be read: " + strings.TrimSpace(err.Error()), nil
	}
	if count == 0 {
		return text, "", nil
	}
	text, _, err = m.ReportWith(data, file, options)
	return text, "", err
}
