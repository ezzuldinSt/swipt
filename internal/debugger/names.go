package debugger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/swipt-automation/swipt/internal/symbols"
)

// LibraryNames names addresses in the system's libraries from the stand-ins that Libraries wrote as
// apps were debugged, for a report that tells no names: the device leaves those of the CPU, disk and
// fault reports to who reads them. A library is known by its UUID, so what an older iOS had stays of
// use for the reports of then.
type LibraryNames struct {
	folder string

	access sync.Mutex
	caches map[string]*cachedLibraries
	tables map[string]*symbols.Table
}

// cachedLibraries are the stand-ins of one shared cache.
type cachedLibraries struct {
	files map[string]libraryFile
	// inOrder are the UUIDs in the order of where their code is.
	inOrder []string
}

// libraryFile is a stand-in, and where its library's code is in the cache as the cache's file has it.
type libraryFile struct {
	Path string `json:"path"`
	File string `json:"file"`
	Text uint64 `json:"text"`
	Size uint64 `json:"size"`
}

// identitiesName is the file beside the stand-ins that keeps which has which UUID.
const identitiesName = "identities.json"

// NewLibraryNames reads the stand-ins in the folder of the system's symbols.
func NewLibraryNames(folder string) *LibraryNames {
	return &LibraryNames{folder: folder, caches: make(map[string]*cachedLibraries), tables: make(map[string]*symbols.Table)}
}

// Table answers a library's symbols by its UUID.
func (n *LibraryNames) Table(uuid string) (*symbols.Table, bool) {
	if n == nil || n.folder == "" {
		return nil, false
	}
	uuid = strings.ToUpper(uuid)
	n.access.Lock()
	defer n.access.Unlock()
	if table, known := n.tables[uuid]; known {
		return table, table != nil
	}
	entries, _ := os.ReadDir(n.folder)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if file, found := n.cache(entry.Name()).files[uuid]; found {
			table := openStandIn(filepath.Join(LibrariesFolder(n.folder, entry.Name()), filepath.FromSlash(file.File)))
			n.tables[uuid] = table
			return table, table != nil
		}
	}
	return nil, false
}

// Path answers where on the device a library is, by its UUID, if its names were kept.
func (n *LibraryNames) Path(uuid string) string {
	if n == nil || n.folder == "" {
		return ""
	}
	uuid = strings.ToUpper(uuid)
	n.access.Lock()
	defer n.access.Unlock()
	entries, _ := os.ReadDir(n.folder)
	for _, entry := range entries {
		if entry.IsDir() {
			if file, found := n.cache(entry.Name()).files[uuid]; found {
				return file.Path
			}
		}
	}
	return ""
}

// InCache finds the library that an offset from the start of a shared cache is in.
func (n *LibraryNames) InCache(cacheUUID string, offset uint64) (uuid, path string, inLibrary uint64, found bool) {
	if n == nil || n.folder == "" {
		return "", "", 0, false
	}
	n.access.Lock()
	defer n.access.Unlock()
	libraries := n.cache(strings.ToUpper(cacheUUID))
	// The cache's file begins at the address its first library's segment is after.
	address := offset + sharedRegionStart
	index := sort.Search(len(libraries.inOrder), func(i int) bool { return libraries.files[libraries.inOrder[i]].Text > address }) - 1
	if index < 0 {
		return "", "", 0, false
	}
	uuid = libraries.inOrder[index]
	file := libraries.files[uuid]
	return uuid, file.Path, address - file.Text, address < file.Text+file.Size
}

// sharedRegionStart is where the shared cache is mapped before it is slid, on arm64 iOS
// (SHARED_REGION_BASE_ARM64 of mach/shared_region.h).
const sharedRegionStart = 0x180000000

func (n *LibraryNames) cache(uuid string) *cachedLibraries {
	if known := n.caches[uuid]; known != nil {
		return known
	}
	cache := &cachedLibraries{files: make(map[string]libraryFile)}
	n.caches[uuid] = cache
	root := LibrariesFolder(n.folder, uuid)
	kept := OpenLibraries(n.folder, uuid)
	path := filepath.Join(root, identitiesName)
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &cache.files)
	}
	if len(cache.files) < kept.Len() {
		known := make(map[string]bool, len(cache.files))
		for _, file := range cache.files {
			known[file.File] = true
		}
		for library, entry := range kept.index.Libraries {
			if known[entry.File] {
				continue
			}
			if uuid, file, read := identify(filepath.Join(root, filepath.FromSlash(entry.File))); read {
				file.Path, file.File = library, entry.File
				cache.files[uuid] = file
			}
		}
		if data, err := json.Marshal(cache.files); err == nil && len(cache.files) > 0 {
			_ = os.WriteFile(path, data, 0o644)
		}
	}
	for uuid := range cache.files {
		cache.inOrder = append(cache.inOrder, uuid)
	}
	sort.Slice(cache.inOrder, func(i, j int) bool { return cache.files[cache.inOrder[i]].Text < cache.files[cache.inOrder[j]].Text })
	return cache
}

func identify(path string) (uuid string, file libraryFile, read bool) {
	opened, err := os.Open(path)
	if err != nil {
		return "", libraryFile{}, false
	}
	defer opened.Close()
	binary, err := symbols.OpenBinary(opened)
	if err != nil || binary.UUID == "" {
		return "", libraryFile{}, false
	}
	for _, segment := range binary.Segments {
		if segment.Name == "__TEXT" {
			file.Text, file.Size = segment.Address, segment.Size
		}
	}
	return strings.ToUpper(binary.UUID), file, true
}

// openStandIn reads the symbols of a stand-in with all their names, so that its file can be closed:
// thousands of them may be asked for.
func openStandIn(path string) *symbols.Table {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	binary, err := symbols.OpenBinary(file)
	if err != nil {
		return nil
	}
	table, err := symbols.NewTable(binary, true)
	if err != nil {
		return nil
	}
	return table
}
