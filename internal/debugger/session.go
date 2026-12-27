// Package debugger debugs a process on the device through its debugserver: it names the
// addresses of a stopped process with the symbols of this computer's builds and of the images
// in the process's memory, walks its threads' stacks, sets breakpoints by function, method or
// source line, steps by line and calls functions in it. It is a debugger for an agent or a
// page to drive, with no LLDB.
package debugger

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
	"github.com/swipt-automation/swipt/internal/symbols"
)

// Session is one process under the debugger. Its methods are called one at a time while
// the process is stopped; Interrupt alone may be called while it runs.
type Session struct {
	client *debugserver.Client
	// store finds the builds on this computer by their UUID, with their debug information.
	store *symbols.Store
	// Output receives what the process writes to its standard streams through debugserver,
	// which a process launched by it does.
	Output func(data []byte)

	access sync.Mutex
	pid    uint64
	// images is the process's loaded images sorted by address, read again when an address
	// is in none of them; tables are their symbols by load address.
	images []debugserver.Image
	tables map[uint64]*imageTable
	// reading is the context of the call that uses a table now, which the table's reads of
	// the process's memory run under.
	reading context.Context
	// imagesInfo is where the dynamic linker keeps its list of images in the process, and
	// imagesKey the list's count and address when the images were read: a stop after which
	// they differ has loaded or unloaded a library. imagesChecked tells that the list was
	// compared since the last stop.
	imagesInfo    uint64
	imagesKey     [16]byte
	imagesChecked bool
	stop          debugserver.StopEvent
	ended         bool

	breakpoints map[int]*Breakpoint
	nextID      int
	// sites counts the breakpoints at each address debugserver holds one for.
	sites map[uint64]int
	// returnTrap is a breakpoint the session keeps for calls to return to.
	returnTrap uint64
	calls      callState
	// interrupted tells that Interrupt asked for the stop under way.
	interrupted bool
	// interruptPending is set from Interrupt until the stop it asked for arrives.
	interruptPending bool
	// recovering is set while a call into the process is in flight that the process did not
	// stop for: it is closed once the process stopped and the thread's registers are back.
	recovering chan struct{}
	// cache names the local symbols of the system's libraries.
	cache cacheState
}

// imageTable is the symbols of a loaded image.
type imageTable struct {
	image debugserver.Image
	table *symbols.Table
	// local tells that the symbols come from a build on this computer.
	local bool
	err   error
}

// New starts a session on a debugserver that holds a stopped process: one it launched or
// attached to, whose stop event is given.
func New(ctx context.Context, client *debugserver.Client, store *symbols.Store, stop debugserver.StopEvent) (*Session, error) {
	s := &Session{client: client, store: store, tables: make(map[uint64]*imageTable), breakpoints: make(map[int]*Breakpoint), sites: make(map[uint64]int), stop: stop}
	info, err := client.ProcessInfo(ctx)
	if err != nil {
		return nil, err
	}
	s.pid = info.PID
	return s, nil
}

// PID is the process's identifier.
func (s *Session) PID() uint64 {
	return s.pid
}

// Client is the debugserver connection, for what the session does not wrap.
func (s *Session) Client() *debugserver.Client {
	return s.client
}

// Ended tells whether the process has exited or was let go.
func (s *Session) Ended() bool {
	s.access.Lock()
	defer s.access.Unlock()
	return s.ended
}

// LastStop is the event of the process's last stop.
func (s *Session) LastStop() debugserver.StopEvent {
	s.access.Lock()
	defer s.access.Unlock()
	return s.stop
}

// loadImages reads the process's images.
func (s *Session) loadImages(ctx context.Context) error {
	images, err := s.client.Images(ctx)
	if err != nil {
		return E.Cause(err, "read the process's images")
	}
	sort.SliceStable(images, func(i, j int) bool { return images[i].LoadAddress < images[j].LoadAddress })
	s.images = images
	s.imagesKey, _ = s.imageListKey(ctx)
	s.imagesChecked = true
	return nil
}

// imageListKey reads the count and the address of the dynamic linker's image list: the
// second and third fields of dyld_all_image_infos, after its version (mach-o/dyld_images.h),
// which debugserver locates with qShlibInfoAddr.
func (s *Session) imageListKey(ctx context.Context) (key [16]byte, ok bool) {
	if s.imagesInfo == 0 {
		reply, err := s.client.Conn().Request(ctx, "qShlibInfoAddr")
		if err != nil {
			return key, false
		}
		address, err := strconv.ParseUint(reply, 16, 64)
		if err != nil || address == 0 {
			return key, false
		}
		s.imagesInfo = address
	}
	data, err := s.client.ReadMemory(ctx, s.imagesInfo, 16)
	if err != nil || len(data) < 16 {
		return key, false
	}
	copy(key[:], data)
	return key, true
}

// Images lists the process's loaded images, sorted by address. After a stop the list is
// read again when the dynamic linker's own list changed.
func (s *Session) Images(ctx context.Context) ([]debugserver.Image, error) {
	if s.images != nil && !s.imagesChecked {
		s.imagesChecked = true
		if key, ok := s.imageListKey(ctx); !ok || key != s.imagesKey {
			s.images = nil
		}
	}
	if s.images == nil {
		if err := s.loadImages(ctx); err != nil {
			return nil, err
		}
	}
	return s.images, nil
}

// imageAt finds the image an address is in. The list is read again once when it is in none,
// since the process may have loaded a library since.
func (s *Session) imageAt(ctx context.Context, address uint64) (*debugserver.Image, bool) {
	for attempt := range 2 {
		if attempt == 1 {
			s.images = nil
		}
		if _, err := s.Images(ctx); err != nil {
			return nil, false
		}
		// The image with the greatest load address at or below the address is the only
		// candidate whose __TEXT can hold it; other segments of the shared cache's
		// libraries lie apart, so those are checked one by one.
		index := sort.Search(len(s.images), func(i int) bool { return s.images[i].LoadAddress > address })
		if index > 0 {
			candidate := &s.images[index-1]
			if _, end := candidate.TextRange(); address < end {
				return candidate, true
			}
		}
		for index := range s.images {
			if s.images[index].Contains(address) {
				return &s.images[index], true
			}
		}
	}
	return nil, false
}

// mainImage is the process's executable: the image whose file type is one, which is the
// first debugserver lists.
func (s *Session) mainImage(ctx context.Context) (*debugserver.Image, error) {
	images, err := s.Images(ctx)
	if err != nil {
		return nil, err
	}
	for index := range images {
		if strings.Contains(images[index].Path, ".app/") && !strings.Contains(images[index].Path, ".framework/") && !strings.HasSuffix(images[index].Path, ".dylib") {
			return &images[index], nil
		}
	}
	if len(images) == 0 {
		return nil, E.New("the process has no images")
	}
	return &images[0], nil
}

// tableOf answers an image's symbols: those of the build on this computer with the image's
// UUID when the store has it, else the ones in the process's memory, read as they are asked for.
func (s *Session) tableOf(ctx context.Context, image *debugserver.Image) (*imageTable, error) {
	// A table reads its names from the process as they are asked for, long after the call
	// that made it has ended: it reads under the context of the call that uses it.
	s.reading = ctx
	if cached, found := s.tables[image.LoadAddress]; found {
		return cached, cached.err
	}
	entry := &imageTable{image: *image}
	s.tables[image.LoadAddress] = entry
	if s.store != nil {
		if table, found := s.store.Table(image.UUID); found {
			entry.table, entry.local = table, true
			return entry, nil
		}
	}
	binary, err := symbols.OpenMemory(func(address uint64, length int) ([]byte, error) {
		return s.client.ReadMemory(s.reading, address, length)
	}, image.LoadAddress)
	if err == nil {
		entry.table, err = symbols.NewTable(binary, false)
	}
	if err != nil {
		entry.err = E.Cause(err, "read the symbols of ", image.Name())
	}
	return entry, entry.err
}

// Frame is one frame of a thread's stack, or an address named.
type Frame struct {
	Index   int
	Address uint64
	// Image is the name of the binary the address is in.
	Image string
	// Function is the function's name, empty when the binary does not name it, and Offset
	// the address's distance from the function's start.
	Function string
	Offset   uint64
	// File and Line are the source line, when the build's debug information is on this computer.
	File string
	Line int
	// FrameAddress is the frame's frame pointer, which its variables are found from.
	FrameAddress uint64
}

// Text writes the frame as a debugger's backtrace line does.
func (f Frame) Text() string {
	var text strings.Builder
	text.WriteString("0x" + strconv.FormatUint(f.Address, 16) + " " + f.Image + "`")
	if f.Function != "" {
		text.WriteString(f.Function)
	} else {
		text.WriteString("???")
	}
	if f.Offset != 0 && f.Line == 0 {
		text.WriteString(" + " + strconv.FormatUint(f.Offset, 10))
	}
	if f.Line != 0 {
		text.WriteString(" at " + shortPath(f.File) + ":" + strconv.Itoa(f.Line))
	}
	return text.String()
}

// shortPath keeps a path's last two components, enough to tell a source file.
func shortPath(file string) string {
	file = strings.ReplaceAll(file, `\`, "/")
	parts := strings.Split(file, "/")
	if len(parts) > 2 {
		parts = parts[len(parts)-2:]
	}
	return strings.Join(parts, "/")
}

// Symbolicate names an address of the process. lookup tells that the address is a return
// address, so the instruction before it, the call, is the one named.
func (s *Session) Symbolicate(ctx context.Context, address uint64, returnAddress bool) Frame {
	frame := Frame{Address: address}
	image, found := s.imageAt(ctx, address)
	if !found {
		return frame
	}
	frame.Image = image.Name()
	entry, err := s.tableOf(ctx, image)
	if err != nil || entry.table == nil {
		return frame
	}
	fileAddress := address - image.Slide()
	lookup := fileAddress
	if returnAddress && lookup > 0 {
		lookup--
	}
	function, named := entry.table.Lookup(lookup)
	if named {
		frame.Function, frame.Offset = function.Name, fileAddress-function.Start
	}
	if !entry.local && function.Name == "" {
		// A library of the shared cache keeps the names of its local symbols apart.
		if name, start, found := s.systemName(ctx, image, lookup); found && (!named || start >= function.Start) {
			frame.Function, frame.Offset = name, fileAddress-start
		}
	}
	if debug := entry.table.Debug; debug != nil {
		if name, start, ok := debug.FunctionName(lookup); ok && name != "" {
			frame.Function, frame.Offset = name, fileAddress-start
		}
		if location, ok := debug.Line(lookup); ok {
			frame.File, frame.Line = location.File, location.Line
		}
	}
	return frame
}
