package lldb

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

// Host runs lldb-dap for one session after another in one process. LLDB takes some twenty
// seconds to open and index the thousand libraries of an app, and keeps them for as long as
// its process lives: the next session has them at once, which is what running an app again
// after each change waits for. They take a gigabyte or more, so the process is let go some
// time after its last session.
type Host struct {
	access   sync.Mutex
	process  *hostProcess
	sessions int
	idle     *time.Timer
}

// hostProcess is an lldb-dap that serves sessions on a loopback port.
type hostProcess struct {
	tool    Toolchain
	command *exec.Cmd
	address string
	gone    chan struct{}

	access     sync.Mutex
	complaints []byte
}

const (
	// keptFor is how long the process is kept after its last session.
	keptFor = 10 * time.Minute
	// listenWait is how long lldb-dap may take to listen.
	listenWait = 20 * time.Second
	// complaintsMost is how much of what it writes to its standard error is kept.
	complaintsMost = 64 << 10
	listeningFor   = "connection://"
)

// Open starts a session.
func (h *Host) Open() (*Adapter, Toolchain, error) {
	tool, err := Find()
	if err != nil {
		return nil, tool, err
	}
	h.access.Lock()
	defer h.access.Unlock()
	if h.idle != nil {
		h.idle.Stop()
		h.idle = nil
	}
	if h.process != nil {
		select {
		case <-h.process.gone:
			h.process = nil
		default:
			if h.process.tool != tool && h.sessions == 0 {
				h.process.kill()
				h.process = nil
			}
		}
	}
	for attempt := 0; ; attempt++ {
		if h.process == nil {
			if h.process, err = startProcess(tool); err != nil {
				return nil, tool, err
			}
			h.sessions = 0
		}
		process := h.process
		conn, err := net.DialTimeout("tcp", process.address, listenWait)
		if err != nil {
			process.kill()
			h.process = nil
			if attempt > 0 {
				return nil, tool, E.Cause(err, "connect to lldb-dap")
			}
			continue
		}
		h.sessions++
		var once sync.Once
		return newAdapter(conn, func() string {
			once.Do(func() { h.leave(process) })
			return process.complaint()
		}, process.kill), tool, nil
	}
}

// leave notes that a session is over.
func (h *Host) leave(process *hostProcess) {
	h.access.Lock()
	defer h.access.Unlock()
	if h.process != process {
		return
	}
	if h.sessions--; h.sessions > 0 {
		return
	}
	h.idle = time.AfterFunc(keptFor, func() {
		h.access.Lock()
		defer h.access.Unlock()
		if h.process == process && h.sessions == 0 {
			process.kill()
			h.process = nil
		}
	})
}

// Close ends the process, with the sessions in it.
func (h *Host) Close() {
	h.access.Lock()
	process := h.process
	h.process = nil
	if h.idle != nil {
		h.idle.Stop()
	}
	h.access.Unlock()
	if process != nil {
		process.kill()
	}
}

func startProcess(tool Toolchain) (*hostProcess, error) {
	p := &hostProcess{tool: tool, gone: make(chan struct{})}
	p.command = exec.Command(tool.Adapter, "--connection", "listen://127.0.0.1:0")
	// On Windows LLDB looks along the whole PATH for a component of Visual Studio's for each
	// library it loads, a thousand for an app, to read debug information no library of an
	// iPhone has. With a reader of its own chosen for that it does not.
	p.command.Env = append(tool.environment(os.Environ()), "LLDB_USE_NATIVE_PDB_READER=1")
	hideWindow(p.command)
	output, err := p.command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p.command.Stderr = p
	if err = p.command.Start(); err != nil {
		return nil, E.Cause(err, "start ", tool.Adapter)
	}
	endWithUs(p.command)
	listening := make(chan string, 1)
	go func() {
		// It says where it listens first, and must not be held up by what it says later.
		lines := bufio.NewScanner(output)
		for lines.Scan() {
			// "Listening for: connection://[127.0.0.1]:51818"
			if _, address, found := strings.Cut(lines.Text(), listeningFor); found {
				select {
				case listening <- strings.NewReplacer("[", "", "]", "").Replace(strings.TrimSpace(address)):
				default:
				}
			}
		}
		_ = p.command.Wait()
		close(p.gone)
	}()
	select {
	case p.address = <-listening:
		return p, nil
	case <-p.gone:
		return nil, E.New("lldb-dap ended as it started: ", p.complaint())
	case <-time.After(listenWait):
		p.kill()
		return nil, E.New("lldb-dap does not listen: ", p.complaint())
	}
}

func (p *hostProcess) kill() {
	_ = p.command.Process.Kill()
	<-p.gone
}

func (p *hostProcess) Write(data []byte) (int, error) {
	p.access.Lock()
	defer p.access.Unlock()
	p.complaints = append(p.complaints, data...)
	if extra := len(p.complaints) - complaintsMost; extra > 0 {
		p.complaints = append(p.complaints[:0], p.complaints[extra:]...)
	}
	return len(data), nil
}

func (p *hostProcess) complaint() string {
	p.access.Lock()
	defer p.access.Unlock()
	return crashReason(string(p.complaints))
}

// crashReason is what is worth telling of what LLDB wrote as it ended: the lines before the
// stack of a crash, which names none of its functions.
func crashReason(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for index, line := range lines {
		if strings.HasPrefix(line, "Exception Code:") || strings.HasPrefix(line, "PLEASE submit a bug report") || strings.HasPrefix(strings.TrimSpace(line), "#0 0x") {
			lines = lines[:index]
			break
		}
	}
	if extra := len(lines) - reasonLines; extra > 0 {
		lines = lines[extra:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// reasonLines is how many lines of a crash's own words are told.
const reasonLines = 6
