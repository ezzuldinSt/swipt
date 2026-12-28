package devtools

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/instruments"
	"github.com/swipt-automation/swipt/internal/memgraph"
)

// An app's memory is shown as Xcode's memory graph debugger and leaks do. The device scans
// the process from outside, so it needs no debugger and works under any.

// memoryWait bounds a scan: seconds for most apps, and longer for a large heap over Wi-Fi.
const memoryWait = 5 * time.Minute

type memory struct {
	access sync.Mutex
	graph  *memgraph.Graph
	leaks  *memgraph.Graph
	// graphFile and leaksFile are the graphs as the device wrote them, for a file Xcode opens.
	graphFile, leaksFile []byte
	graphTaken           time.Time
}

// TakeMemory scans the memory of the run's process and keeps the graph.
func (r *Run) TakeMemory(ctx context.Context) (*memgraph.Graph, error) {
	graph, _, err := r.takeMemory(ctx, false)
	return graph, err
}

// TakeLeaks looks for memory of the run's process that nothing refers to, and keeps the
// graph of it.
func (r *Run) TakeLeaks(ctx context.Context) (*memgraph.Graph, error) {
	graph, _, err := r.takeMemory(ctx, true)
	return graph, err
}

func (r *Run) takeMemory(ctx context.Context, leaked bool) (*memgraph.Graph, []byte, error) {
	if r.Ended() {
		return nil, nil, E.New("the process of run ", r.ID, " has ended")
	}
	if r.PID == 0 {
		return nil, nil, E.New("run ", r.ID, " has no process yet")
	}
	ctx, cancel := context.WithTimeout(ctx, memoryWait)
	defer cancel()
	// One scan at a time: each holds the process still.
	r.memory.access.Lock()
	defer r.memory.access.Unlock()
	data, err := instruments.MemoryGraph(ctx, r.device, r.PID, leaked)
	if err != nil {
		return nil, nil, E.Cause(err, "the device could not look into the app's memory, which it does for apps signed for development")
	}
	graph, err := memgraph.Parse(data)
	if err != nil {
		return nil, nil, err
	}
	if leaked {
		r.memory.leaks, r.memory.leaksFile = graph, data
	} else {
		r.memory.graph, r.memory.graphFile, r.memory.graphTaken = graph, data, time.Now()
	}
	return graph, data, nil
}

// Memory answers the graph taken last and when it was, if one was.
func (r *Run) Memory() (*memgraph.Graph, time.Time, bool) {
	r.memory.access.Lock()
	defer r.memory.access.Unlock()
	return r.memory.graph, r.memory.graphTaken, r.memory.graph != nil
}

// SaveMemory writes the graph taken last, or the one of leaks, into the folder of graphs, and
// answers the file, which Xcode opens and the leaks tool of a Mac reads.
func (r *Run) SaveMemory(leaked bool) (string, error) {
	data, taken := r.MemoryFile(leaked)
	if !taken {
		return "", E.New("no memory graph was taken yet")
	}
	if r.manager.Graphs == "" {
		return "", E.New("the server has no folder for memory graphs")
	}
	if err := os.MkdirAll(r.manager.Graphs, 0o755); err != nil {
		return "", err
	}
	name := fileNameOf(r.Bundle)
	if leaked {
		name += "-leaks"
	}
	file := filepath.Join(r.manager.Graphs, name+"-"+time.Now().Format("20060102-150405")+".memgraph")
	return file, os.WriteFile(file, data, 0o600)
}

// MemoryFile answers the graph taken last, or the one of leaks, as a .memgraph file.
func (r *Run) MemoryFile(leaked bool) ([]byte, bool) {
	r.memory.access.Lock()
	defer r.memory.access.Unlock()
	if leaked {
		return r.memory.leaksFile, r.memory.leaksFile != nil
	}
	return r.memory.graphFile, r.memory.graphFile != nil
}
