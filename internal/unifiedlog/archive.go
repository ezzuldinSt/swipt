// Package unifiedlog reads Apple's unified log as a device keeps it: a log archive, as `log collect`
// makes, which holds what was logged before anybody listened. Console and the log command are what
// reads it on a Mac.
package unifiedlog

import (
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"path"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

// Kind is what an entry is.
type Kind uint8

const (
	KindActivity Kind = 0x02
	KindTrace    Kind = 0x03
	KindLog      Kind = 0x04
	KindSignpost Kind = 0x06
	// KindLoss tells that entries were lost, as too many came at once.
	KindLoss Kind = 0x07
	// KindState is a process's state as the archive was made.
	KindState Kind = 0xf0
)

func (k Kind) String() string {
	switch k {
	case KindActivity:
		return "activity"
	case KindTrace:
		return "trace"
	case KindLog:
		return "log"
	case KindSignpost:
		return "signpost"
	case KindLoss:
		return "loss"
	case KindState:
		return "state"
	}
	return "unknown"
}

// Level is an entry's os_log type, or what a signpost or an activity marks.
type Level uint8

const (
	LevelDefault Level = 0x00
	LevelInfo    Level = 0x01
	LevelDebug   Level = 0x02
	LevelError   Level = 0x10
	LevelFault   Level = 0x11

	// activitySwitched is of an activity that is gone on with, not made.
	activitySwitched = 0x03
)

// Frame is a place in the code: a binary and how far from its start.
type Frame struct {
	UUID   UUID
	Path   string
	Offset uint64
}

// Signpost is what a signpost marks.
type Signpost struct {
	ID   uint64
	Name string
	// Phase is begin, end or event, and Scope thread, process or system.
	Phase, Scope string
}

// Entry is one entry of the log.
type Entry struct {
	Time     time.Time
	Kind     Kind
	Level    Level
	PID, UID uint32
	Thread   uint64
	// Activity is the activity it was logged in, and Parent the one an activity was made in.
	Activity, Parent uint64
	// Process is the path of the process's executable.
	Process     string
	ProcessUUID UUID
	// Image is the path of the binary that logged, and ImageOffset where in it.
	Image       string
	ImageUUID   UUID
	ImageOffset uint64
	Subsystem   string
	Category    string
	// Format is what Message was made of.
	Format, Message string
	Signpost        Signpost
	Backtrace       []Frame
	// Lost is how many entries were lost.
	Lost uint64
}

// Name is the name of the process's executable.
func (e *Entry) Name() string {
	if e.Process == "" {
		return ""
	}
	return path.Base(e.Process)
}

// Archive is a log archive. Several goroutines may read it.
type Archive struct {
	files  fs.FS
	clocks map[UUID]*clock

	// access guards the texts, which are read as they are asked for.
	access sync.Mutex
	texts  map[UUID]*texts
	caches map[UUID]*cacheTexts
}

type content struct {
	data    []byte
	private int
}

// fileMost bounds a file of an archive: the strings of the shared cache take some 200 MB.
const fileMost = 1 << 30

// OpenArchive opens a log archive, the folder that ends in .logarchive.
func OpenArchive(files fs.FS) (*Archive, error) {
	a := &Archive{files: files, clocks: make(map[UUID]*clock), texts: make(map[UUID]*texts), caches: make(map[UUID]*cacheTexts)}
	names, err := fs.Glob(files, "timesync/*.timesync")
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		data, err := a.read(name)
		if err != nil {
			return nil, err
		}
		if err = parseClocks(data, a.clocks); err != nil {
			return nil, E.Cause(err, name)
		}
	}
	for _, one := range a.clocks {
		sort.SliceStable(one.points, func(i, j int) bool { return one.points[i].ticks < one.points[j].ticks })
	}
	if len(a.traces()) == 0 {
		return nil, E.New("unifiedlog: not a log archive: it has no trace files")
	}
	return a, nil
}

func (a *Archive) read(name string) ([]byte, error) {
	info, err := fs.Stat(a.files, name)
	if err != nil {
		return nil, err
	}
	if info.Size() > fileMost {
		return nil, E.New("unifiedlog: ", name, " has ", info.Size(), " bytes")
	}
	return fs.ReadFile(a.files, name)
}

// traces are the names of the files that hold entries.
func (a *Archive) traces() []string {
	var names []string
	_ = fs.WalkDir(a.files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(name, ".tracev3") {
			names = append(names, name)
		}
		return nil
	})
	return names
}

// From is since when the archive has entries: when the oldest of its files was begun. The device keeps
// errors and faults longer, in files of their own.
func (a *Archive) From() time.Time {
	var from time.Time
	for _, persisted := range []bool{true, false} {
		for _, name := range a.traces() {
			if persisted && !strings.HasPrefix(name, "Persist/") {
				continue
			}
			opened, err := a.files.Open(name)
			if err != nil {
				continue
			}
			var head [headMost]byte
			read, _ := io.ReadFull(opened, head[:])
			_ = opened.Close()
			if read < 16 || binary.LittleEndian.Uint32(head[:]) != chunkHeader {
				continue
			}
			f := &file{archive: a}
			if size := binary.LittleEndian.Uint64(head[8:]); size > uint64(read-16) || f.header(head[16:16+size]) != nil {
				continue
			}
			if from.IsZero() || f.began.Before(from) {
				from = f.began
			}
		}
		if !from.IsZero() {
			break
		}
	}
	return from
}

// headMost is more than the header of a file takes.
const headMost = 1024

// Query picks entries.
type Query struct {
	// Since and Until bound the time, when they are not zero.
	Since, Until time.Time
	// PID is a process, when it is not 0.
	PID uint32
	// Match decides on an entry; nil takes all. It is asked by several goroutines at once.
	Match func(*Entry) bool
	// Last keeps only so many of the newest, when it is not 0.
	Last int
	// States takes in what processes told of their state as the archive was made.
	States bool
}

// spanWanted tells whether a part of a file may have entries that are asked for.
func (q *Query) spanWanted(f *file, s span, slack time.Duration) bool {
	if f.clock == nil {
		return true
	}
	from, _ := f.clock.at(s.from)
	to, _ := f.clock.at(s.to)
	return (q.Since.IsZero() || to+int64(slack) >= q.Since.UnixNano()) && (q.Until.IsZero() || from-int64(slack) <= q.Until.UnixNano())
}

const (
	// clockSlack is how far a part's time may be off, as the clock may have been set within it, and
	// oversizeSlack how far from an entry what was too long for it is looked for.
	clockSlack    = 2 * time.Second
	oversizeSlack = time.Minute
)

// Read answers the entries that are asked for, in the order of their time. An error is of a part that
// could not be read; the rest is there.
func (a *Archive) Read(query Query) (entries []Entry, err error) {
	names := a.traces()
	found, failures := make([][]Entry, len(names)), make([]error, len(names))
	contents := a.oversize(names, &query)
	eachOf(len(names), func(index int) { found[index], failures[index] = a.readTrace(names[index], &query, contents) })
	for _, part := range found {
		entries = append(entries, part...)
	}
	return newest(entries, query.Last), errors.Join(failures...)
}

// eachOf calls a function for each of so many, several at once.
func eachOf(count int, call func(index int)) {
	next := make(chan int)
	var working sync.WaitGroup
	for range min(count, max(2, runtime.NumCPU()/2)) {
		working.Go(func() {
			for index := range next {
				call(index)
			}
		})
	}
	for index := range count {
		next <- index
	}
	close(next)
	working.Wait()
}

// newest sorts entries by their time and keeps so many of the last, or all for 0.
func newest(entries []Entry, last int) []Entry {
	sortEntries(entries)
	if last > 0 && len(entries) > last {
		return append(entries[:0], entries[len(entries)-last:]...)
	}
	return entries
}

func (a *Archive) readTrace(name string, query *Query, contents map[oversized]content) (entries []Entry, err error) {
	data, err := a.read(name)
	if err != nil {
		return nil, err
	}
	var failures []error
	f := &file{archive: a, contents: contents}
	take := func(one *raw) bool {
		if entry, wanted := f.finish(one, query); wanted {
			entries = append(entries, entry)
			if query.Last > 0 && len(entries) >= 2*query.Last+1024 {
				entries = newest(entries, query.Last)
			}
		}
		return true
	}
	err = f.walk(data, func(s span) bool { return query.spanWanted(f, s, clockSlack) }, func(tag uint32, chunk []byte) error {
		if f.clock == nil {
			return E.New("unifiedlog: entries before the file's header")
		}
		var one *raw
		var err error
		switch tag {
		case chunkFirehose:
			_, err = f.firehose(chunk, take)
		case chunkSimpleDump:
			one, err = f.simple(chunk)
		case chunkStateDump:
			if query.States {
				one, err = f.state(chunk)
			}
		}
		if err == nil && one != nil {
			take(one)
		}
		if err != nil {
			failures = append(failures, E.Cause(err, name))
		}
		return nil
	})
	if err != nil {
		failures = append(failures, E.Cause(err, name))
	}
	return newest(entries, query.Last), errors.Join(failures...)
}

// oversize collects what was too long for its entry, which may be in another file.
func (a *Archive) oversize(names []string, query *Query) map[oversized]content {
	all := make(map[oversized]content)
	var access sync.Mutex
	eachOf(len(names), func(index int) {
		data, err := a.read(names[index])
		if err != nil {
			return
		}
		f := &file{archive: a}
		_ = f.walk(data, func(s span) bool { return query.spanWanted(f, s, oversizeSlack) }, func(tag uint32, chunk []byte) error {
			if tag == chunkOversize {
				if key, data, private, err := f.oversize(chunk); err == nil {
					access.Lock()
					all[key] = content{data, private}
					access.Unlock()
				}
			}
			return nil
		})
	})
	return all
}

func sortEntries(entries []Entry) {
	slices.SortStableFunc(entries, func(a, b Entry) int { return a.Time.Compare(b.Time) })
}

// finish looks up what an entry refers to, if it is wanted.
func (f *file) finish(one *raw, query *Query) (entry Entry, wanted bool) {
	e := &one.Entry
	nanoseconds, zone := f.clock.at(one.ticks)
	e.Time = time.Unix(0, nanoseconds).In(time.FixedZone("", -int(zone)*60))
	if !query.Since.IsZero() && e.Time.Before(query.Since) || !query.Until.IsZero() && e.Time.After(query.Until) {
		return entry, false
	}
	var cache *cacheTexts
	if by := one.process; by != nil {
		e.PID, e.UID, e.ProcessUUID = by.pid, by.euid, by.main
		if query.PID != 0 && e.PID != query.PID {
			return entry, false
		}
		if known := f.archive.textsOf(by.main); known != nil {
			e.Process = known.path
		}
		if names, known := by.subsystems[one.subsystem]; known && one.subsystem != 0 {
			e.Subsystem, e.Category = names[0], names[1]
		}
	} else if query.PID != 0 {
		return entry, false
	}
	if one.whole {
		if known := f.archive.textsOf(e.ImageUUID); known != nil {
			e.Image = known.path
		}
		return *e, query.Match == nil || query.Match(e)
	}
	lookup := func(uint64) (string, bool) { return "", false }
	switch one.flags & flagStrings {
	case stringsOfCache, stringsOfLargeCache:
		if one.process == nil {
			break
		}
		if cache = f.archive.cacheOf(one.process.cache); cache == nil {
			break
		}
		lookup = cache.at
		if image, found := cache.image(one.pc); found {
			e.Image, e.ImageUUID, e.ImageOffset = image.path, image.uuid, one.pc-image.text
		}
	default:
		id, offset := one.image, one.pc
		switch one.flags & flagStrings {
		case stringsOfMain:
			id = e.ProcessUUID
		case stringsAbsolute:
			if one.process != nil {
				for _, image := range one.process.images {
					if one.pc >= image.base && one.pc < image.base+image.size {
						id, offset = image.uuid, one.pc-image.base
						break
					}
				}
			}
		}
		e.ImageUUID, e.ImageOffset = id, offset
		if known := f.archive.textsOf(id); known != nil {
			e.Image, lookup = known.path, known.at
		}
	}
	if one.oversize != 0 {
		if whole, found := f.contents[oversized{one.owner, f.boot, one.oversize}]; found {
			r := reader{data: whole.data[:len(whole.data)-whole.private]}
			var private []byte
			if whole.private > 0 {
				private = whole.data[len(whole.data)-whole.private:]
			}
			one.items, e.Backtrace = items(&r, private, one.flags&flagBacktrace != 0)
		} else {
			e.Message = "<the text was too long, and the log has lost it>"
		}
	}
	// A signpost may have no text of its own: its format is there, and empty. An activity that is
	// gone on with has none at all.
	known := one.dynamic || one.Kind == KindActivity && one.format == 0
	if one.dynamic {
		e.Format = "%s"
	} else if found, is := lookup(one.format); is {
		e.Format, known = found, true
	}
	if one.Kind == KindSignpost {
		e.Signpost.Phase, e.Signpost.Scope = phaseOf(one.Level)
		e.Level = LevelDefault
		if one.name != 0 {
			e.Signpost.Name, _ = lookup(one.name)
		}
	}
	if e.Message == "" && one.Kind != KindLoss {
		if !known {
			e.Message = "<compose failure [the format is not in the archive]>"
		} else {
			e.Message = compose(e.Format, one.items, e.Time.Location())
		}
	}
	for index := range e.Backtrace {
		if known := f.archive.textsOf(e.Backtrace[index].UUID); known != nil {
			e.Backtrace[index].Path = known.path
		} else if cache != nil {
			for _, image := range cache.images {
				if image.uuid == e.Backtrace[index].UUID {
					e.Backtrace[index].Path = image.path
					break
				}
			}
		}
	}
	return *e, query.Match == nil || query.Match(e)
}

func phaseOf(level Level) (phase, scope string) {
	switch level & 0x3f {
	case 0:
		phase = "event"
	case 1:
		phase = "begin"
	case 2:
		phase = "end"
	}
	switch level >> 6 {
	case 1:
		scope = "thread"
	case 2:
		scope = "process"
	case 3:
		scope = "system"
	}
	return phase, scope
}
