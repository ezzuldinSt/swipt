package devtools

import (
	"bytes"
	"context"
	"encoding/json"
	"hash/fnv"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/swipt-automation/swipt/internal/lldb"
)

// A frame without a source file, as every one of the system's is, is shown by its
// disassembly, as in Xcode. LLDB's adapter gives that a number to ask for it by, along with a
// path that names no file. An editor that knows only files opens an empty one there: for it
// the disassembly is written into a file, and a breakpoint set in that file goes to the
// instruction.

// wantsFiles tells an editor that takes a source for a file only, by the name it gives itself.
func wantsFiles(clientID string) bool {
	return clientID == "zed"
}

// disassemblyWait bounds how long an editor waits for a stack's disassembly: it is shown
// without what is not there by then.
const disassemblyWait = 10 * time.Second

type disassembly struct {
	access sync.Mutex
	// folder holds the files, from the first one on.
	folder string
	files  map[disassembled]string
	// from finds what a file shows, by its path as compare writes it.
	from map[string]disassembled
}

// disassembled is a disassembly: an LLDB that is started anew counts them anew.
type disassembled struct {
	by        *lldb.Adapter
	reference int64
}

func newDisassembly() *disassembly {
	return &disassembly{files: make(map[disassembled]string), from: make(map[string]disassembled)}
}

// comparable writes a path as an editor may write it too.
func comparable(file string) string {
	return strings.ToLower(filepath.ToSlash(filepath.Clean(file)))
}

// sources calls visit with every source in a message that has a number, in place.
func sources(value any, visit func(source map[string]any, reference int64)) {
	switch value := value.(type) {
	case map[string]any:
		if number, ok := value["sourceReference"].(json.Number); ok {
			if reference, err := number.Int64(); err == nil && reference > 0 {
				visit(value, reference)
			}
		}
		for _, within := range value {
			sources(within, visit)
		}
	case []any:
		for _, within := range value {
			sources(within, visit)
		}
	}
}

// decodeBody reads a message's body with its numbers as they are written: some are 64 bits.
func decodeBody(body json.RawMessage) (any, bool) {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	return value, decoder.Decode(&value) == nil
}

// show has the sources of a message lead to files: with fetch the ones that have none yet
// are written first.
func (d *disassembly) show(ctx context.Context, by *lldb.Adapter, message *lldb.Message, fetch bool) *lldb.Message {
	if !bytes.Contains(message.Body, []byte(`"sourceReference"`)) {
		return message
	}
	body, ok := decodeBody(message.Body)
	if !ok {
		return message
	}
	if fetch {
		names := make(map[int64]string)
		sources(body, func(source map[string]any, reference int64) {
			// The path is the library's with the function after it: "…/UIKitCore`-[UIView layout]".
			if names[reference], _ = source["path"].(string); !strings.Contains(names[reference], "`") {
				name, _ := source["name"].(string)
				names[reference] = "`" + name
			}
		})
		d.fetch(ctx, by, names)
	}
	d.access.Lock()
	sources(body, func(source map[string]any, reference int64) {
		if file := d.files[disassembled{by, reference}]; file != "" {
			source["path"] = file
		}
	})
	d.access.Unlock()
	data, err := json.Marshal(body)
	if err != nil {
		return message
	}
	shown := *message
	shown.Body = data
	return &shown
}

// fetch writes the disassemblies that have no file yet.
func (d *disassembly) fetch(ctx context.Context, by *lldb.Adapter, names map[int64]string) {
	ctx, cancel := context.WithTimeout(ctx, disassemblyWait)
	defer cancel()
	var wait sync.WaitGroup
	for reference, name := range names {
		key := disassembled{by, reference}
		d.access.Lock()
		have := d.files[key] != ""
		d.access.Unlock()
		if have {
			continue
		}
		wait.Go(func() {
			answer, err := by.Request(ctx, "source", map[string]any{"sourceReference": reference, "source": map[string]any{"sourceReference": reference}})
			if err != nil {
				return
			}
			var source struct {
				Content string `json:"content"`
			}
			if json.Unmarshal(answer, &source) == nil && source.Content != "" {
				d.write(key, name, source.Content)
			}
		})
	}
	wait.Wait()
}

func (d *disassembly) write(key disassembled, name, content string) {
	d.access.Lock()
	defer d.access.Unlock()
	if d.folder == "" {
		folder, err := os.MkdirTemp("", "swipt-disassembly-")
		if err != nil {
			return
		}
		d.folder = folder
	}
	library, function, _ := strings.Cut(name, "`")
	folder := filepath.Join(d.folder, fileName(path.Base(filepath.ToSlash(library))))
	if os.MkdirAll(folder, 0o755) != nil {
		return
	}
	file := filepath.Join(folder, fileName(function)+".s")
	if _, taken := d.from[comparable(file)]; taken {
		// Two functions of a name, or the same one of an LLDB that was started anew.
		file = filepath.Join(folder, fileName(function)+"-"+strconv.Itoa(len(d.from))+".s")
	}
	if os.WriteFile(file, []byte(content), 0o644) != nil {
		return
	}
	d.files[key], d.from[comparable(file)] = file, key
}

// fileName makes a file's name of a function's or a library's. A Swift function's can be
// thousands of characters long: it is cut then, and told apart by a number made of all of it.
func fileName(name string) string {
	const most = 80
	safe := strings.Map(func(letter rune) rune {
		if letter < ' ' || strings.ContainsRune(`<>:"/\|?*`, letter) {
			return '_'
		}
		return letter
	}, name)
	if runes := []rune(safe); len(runes) > most {
		sum := fnv.New32a()
		_, _ = sum.Write([]byte(name))
		safe = string(runes[:most]) + "-" + strconv.FormatUint(uint64(sum.Sum32()), 16)
	}
	safe = strings.Trim(safe, " .")
	if safe == "" {
		return "unnamed"
	}
	return safe
}

// asked has a request that names one of the files name the disassembly by its number. It
// tells whether it did: such a request means nothing to another LLDB.
func (d *disassembly) asked(by *lldb.Adapter, arguments json.RawMessage) (json.RawMessage, bool) {
	body, ok := decodeBody(arguments)
	if !ok {
		return arguments, false
	}
	fields, _ := body.(map[string]any)
	source, _ := fields["source"].(map[string]any)
	file, _ := source["path"].(string)
	if file == "" {
		return arguments, false
	}
	d.access.Lock()
	key, ours := d.from[comparable(file)]
	d.access.Unlock()
	if !ours || key.by != by {
		return arguments, false
	}
	delete(source, "path")
	source["sourceReference"] = key.reference
	data, err := json.Marshal(body)
	if err != nil {
		return arguments, false
	}
	return data, true
}

// close removes the files.
func (d *disassembly) close() {
	d.access.Lock()
	defer d.access.Unlock()
	if d.folder != "" {
		_ = os.RemoveAll(d.folder)
		d.folder = ""
	}
}
