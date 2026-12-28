package console

import (
	"context"
	_ "embed"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/swipt-automation/swipt/internal/memgraph"
)

// The memory page shows an app's memory as Xcode's memory graph debugger does: its heap by
// classes, the objects of each, and of one what keeps it alive and what it refers to; and
// what is leaked.

//go:embed memory.html
var memorySource string

var memoryPage = template.Must(template.New("memory").Parse(memorySource))

// MemoryPath is where the page is served.
const MemoryPath = Path + "/memory/"

const (
	instancesMost  = 2000
	referencesMost = 300
)

type memoryAnswer struct {
	Title   string                `json:"title,omitempty"`
	Taken   string                `json:"taken,omitempty"`
	Classes []memgraph.ClassCount `json:"classes,omitempty"`
	Leaks   []memgraph.LeakLine   `json:"leaks,omitempty"`
	Error   string                `json:"error,omitempty"`
}

type instance struct {
	Address string `json:"address"`
	Size    uint64 `json:"size"`
}

type instancesAnswer struct {
	Count     int        `json:"count"`
	Instances []instance `json:"instances"`
	Error     string     `json:"error,omitempty"`
}

type objectAnswerOfMemory struct {
	Object *memgraph.Object `json:"object,omitempty"`
	Error  string           `json:"error,omitempty"`
}

// serveMemory answers the page and what it asks for.
func (c *console) serveMemory(w http.ResponseWriter, r *http.Request, name string) {
	if name == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
		_ = memoryPage.Execute(w, struct{ Token, Base string }{c.options.Token, MemoryPath})
		return
	}
	taking := name == "take" || name == "leaks"
	if taking {
		// It holds the app still for some seconds: only the page itself may ask for it.
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "the memory is taken with POST", http.StatusMethodNotAllowed)
			return
		}
		if !sameOrigin(r) {
			http.Error(w, "the memory is taken by the console's own page", http.StatusForbidden)
			return
		}
	} else if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "this is read with GET", http.StatusMethodNotAllowed)
		return
	}
	run, err := c.options.Developer.Run(r.URL.Query().Get("run"))
	if err != nil {
		writeJSON(w, http.StatusOK, memoryAnswer{Error: err.Error()})
		return
	}
	if taking {
		ctx, cancel := context.WithTimeout(r.Context(), commandWithin)
		defer cancel()
		if name == "leaks" {
			graph, err := run.TakeLeaks(ctx)
			if err != nil {
				writeJSON(w, http.StatusOK, memoryAnswer{Error: err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, memoryAnswer{Title: graph.Title(), Leaks: graph.LeakLines()})
			return
		}
		if _, err = run.TakeMemory(ctx); err != nil {
			writeJSON(w, http.StatusOK, memoryAnswer{Error: err.Error()})
			return
		}
	}
	if name == "file" {
		data, taken := run.MemoryFile(r.URL.Query().Get("leaks") != "")
		if !taken {
			http.Error(w, "the memory was not read yet", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="run`+run.ID+`.memgraph"`)
		_, _ = w.Write(data)
		return
	}
	graph, taken, found := run.Memory()
	if !found {
		writeJSON(w, http.StatusOK, memoryAnswer{Error: "the memory was not read yet"})
		return
	}
	switch name {
	case "take", "heap":
		writeJSON(w, http.StatusOK, memoryAnswer{Title: graph.Title(), Taken: taken.Format(time.RFC3339), Classes: graph.Heap()})
	case "instances":
		answer := instancesAnswer{Instances: []instance{}}
		found := graph.Instances(r.URL.Query().Get("class"))
		answer.Count = len(found)
		for _, index := range found[:min(len(found), instancesMost)] {
			node := graph.Nodes[index]
			answer.Instances = append(answer.Instances, instance{Address: "0x" + strconv.FormatUint(node.Address, 16), Size: node.Size})
		}
		writeJSON(w, http.StatusOK, answer)
	case "object":
		address, err := strconv.ParseUint(strings.TrimPrefix(r.URL.Query().Get("address"), "0x"), 16, 64)
		index, found := graph.Find(address)
		if err != nil || !found {
			writeJSON(w, http.StatusOK, objectAnswerOfMemory{Error: "nothing was there when the memory was read"})
			return
		}
		object := graph.Describe(index, referencesMost)
		writeJSON(w, http.StatusOK, objectAnswerOfMemory{Object: &object})
	default:
		http.NotFound(w, r)
	}
}
