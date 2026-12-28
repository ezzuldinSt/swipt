package symbols

import (
	"archive/zip"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/sharedfile"
)

// Store knows the builds on this computer by their UUID: for each, the binary with its
// symbols and the file with its debug information, which a dSYM bundle holds apart. A
// debugger and a crash report name a build's addresses with them.
type Store struct {
	// directory keeps the index and the binaries taken out of archives; empty keeps nothing.
	directory string

	access  sync.Mutex
	builds  map[string]*Build
	tables  map[string]*Table
	changed bool
}

// Build is where a build's files are.
type Build struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
	// Binary is the linked binary and Debug the file with its DWARF sections: the same file
	// when the binary carries them, the file inside a dSYM bundle otherwise.
	Binary string    `json:"binary,omitempty"`
	Debug  string    `json:"debug,omitempty"`
	Added  time.Time `json:"added"`
}

const (
	indexName = "index.json"
	// scanLimit bounds the files one Add looks at, and scanDepth how deep it walks.
	scanLimit = 20000
	scanDepth = 12
)

// NewStore opens the store kept in a directory, or one in memory for an empty directory.
func NewStore(directory string) *Store {
	s := &Store{directory: directory, builds: make(map[string]*Build), tables: make(map[string]*Table)}
	if directory == "" {
		return s
	}
	data, err := os.ReadFile(filepath.Join(directory, indexName))
	if err != nil {
		return s
	}
	var builds []*Build
	if json.Unmarshal(data, &builds) == nil {
		for _, build := range builds {
			if build.UUID != "" {
				s.builds[build.UUID] = build
			}
		}
	}
	return s
}

func (s *Store) saveLocked() {
	if s.directory == "" || !s.changed {
		return
	}
	builds := make([]*Build, 0, len(s.builds))
	for _, build := range s.builds {
		builds = append(builds, build)
	}
	sort.Slice(builds, func(i, j int) bool { return builds[i].Added.After(builds[j].Added) })
	data, err := json.MarshalIndent(builds, "", "  ")
	if err != nil {
		return
	}
	if os.MkdirAll(s.directory, 0o755) != nil {
		return
	}
	temporary := filepath.Join(s.directory, indexName+".new")
	if os.WriteFile(temporary, data, 0o644) == nil && os.Rename(temporary, filepath.Join(s.directory, indexName)) == nil {
		s.changed = false
	}
}

// Builds lists the builds the store knows, newest first.
func (s *Store) Builds() []Build {
	s.access.Lock()
	defer s.access.Unlock()
	builds := make([]Build, 0, len(s.builds))
	for _, build := range s.builds {
		builds = append(builds, *build)
	}
	sort.Slice(builds, func(i, j int) bool { return builds[i].Added.After(builds[j].Added) })
	return builds
}

// Has tells whether the store knows a build.
func (s *Store) Has(uuid string) bool {
	s.access.Lock()
	defer s.access.Unlock()
	_, found := s.builds[strings.ToUpper(uuid)]
	return found
}

// Add registers the builds at a path: a Mach-O binary, a dSYM bundle, an app bundle, an
// .ipa or .zip archive, or a directory holding any of them, such as a build folder. It
// answers the builds it found.
func (s *Store) Add(path string) ([]Build, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	var found []Build
	note := func(build Build) { found = append(found, build) }
	switch {
	case info.IsDir():
		err = s.addDirectory(path, note)
	case isArchive(path):
		err = s.addArchive(path, note)
	default:
		var added bool
		if added, err = s.addFile(path, note); err == nil && !added {
			err = E.New(path, " is not a Mach-O binary")
		}
	}
	s.access.Lock()
	s.saveLocked()
	s.access.Unlock()
	if err != nil {
		return found, err
	}
	if len(found) == 0 {
		return nil, E.New("no Mach-O binary or dSYM found at ", path)
	}
	return found, nil
}

func isArchive(path string) bool {
	extension := strings.ToLower(filepath.Ext(path))
	return extension == ".ipa" || extension == ".zip"
}

func (s *Store) addDirectory(root string, note func(Build)) error {
	seen := 0
	rootDepth := strings.Count(filepath.Clean(root), string(filepath.Separator))
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		// A folder that cannot be read is passed over.
		if walkErr != nil {
			return fs.SkipDir
		}
		if entry.IsDir() {
			name := entry.Name()
			if name == ".git" || name == "node_modules" || strings.Count(path, string(filepath.Separator))-rootDepth > scanDepth {
				return filepath.SkipDir
			}
			return nil
		}
		if seen++; seen > scanLimit {
			return filepath.SkipAll
		}
		if isArchive(path) {
			_ = s.addArchive(path, note)
			return nil
		}
		if !mayBeBinary(path, entry) {
			return nil
		}
		_, _ = s.addFile(path, note)
		return nil
	})
}

// mayBeBinary skips the files whose names tell they are no Mach-O binary, so a build
// folder's sources and resources are not opened one by one.
func mayBeBinary(path string, entry fs.DirEntry) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case "", ".dylib", ".o", ".dwarf", ".so", ".bundle":
		return true
	}
	// A dSYM's DWARF file is named after the binary, which may have an extension.
	return strings.Contains(filepath.ToSlash(path), ".dSYM/Contents/Resources/DWARF/")
}

// Refresh looks again at the files of the builds the store knows, for the ones built anew at
// the same place since: a build has another identifier each time.
func (s *Store) Refresh() {
	paths := make(map[string]bool)
	for _, build := range s.Builds() {
		for _, path := range []string{build.Binary, build.Debug} {
			// What the store itself took out of an archive does not change.
			if path != "" && (s.directory == "" || !strings.HasPrefix(path, s.directory)) {
				paths[path] = true
			}
		}
	}
	for path := range paths {
		_, _ = s.addFile(path, func(Build) {})
	}
	s.access.Lock()
	defer s.access.Unlock()
	s.saveLocked()
}

// addFile registers one Mach-O file, as a binary, as debug information or as both.
func (s *Store) addFile(path string, note func(Build)) (bool, error) {
	file, err := sharedfile.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close()
	var magic [4]byte
	if _, err = io.ReadFull(file, magic[:]); err != nil {
		return false, nil
	}
	if !isMachO(magic) {
		return false, nil
	}
	binary, err := OpenBinary(file)
	if err != nil || binary.UUID == "" {
		return false, nil
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = path
	}
	hasDebug := binary.Section("__DWARF", "__debug_info") != nil
	// The file inside a dSYM bundle has the symbol table but no code; a linked binary has both.
	hasCode := binary.FileType != fileTypeDSYM
	s.record(binary.UUID, filepath.Base(path), absolute, hasCode, hasDebug, note)
	return true, nil
}

const fileTypeDSYM = 0xa

func isMachO(magic [4]byte) bool {
	switch string(magic[:]) {
	case "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe", "\xca\xfe\xba\xbf":
		return true
	}
	return false
}

func (s *Store) record(uuid, name, path string, binary, debug bool, note func(Build)) {
	s.access.Lock()
	defer s.access.Unlock()
	build, known := s.builds[uuid]
	if !known {
		build = &Build{UUID: uuid, Name: name, Added: time.Now()}
		s.builds[uuid] = build
	}
	if binary && build.Binary != path {
		build.Binary, build.Name = path, name
		s.changed = true
	}
	if debug && build.Debug != path {
		build.Debug = path
		s.changed = true
	}
	if !known {
		s.changed = true
	}
	delete(s.tables, uuid)
	note(*build)
}

// addArchive registers the binaries inside an .ipa or .zip: each Mach-O file is taken out
// into the store's directory under its UUID, since the archive may go.
func (s *Store) addArchive(path string, note func(Build)) error {
	if s.directory == "" {
		return E.New("a store in memory keeps no binaries of archives")
	}
	archive, err := zip.OpenReader(path)
	if err != nil {
		return E.Cause(err, "open ", path)
	}
	defer archive.Close()
	for _, entry := range archive.File {
		if entry.FileInfo().IsDir() || entry.UncompressedSize64 < 4096 || entry.UncompressedSize64 > 2<<30 {
			continue
		}
		name := filepath.Base(entry.Name)
		switch strings.ToLower(filepath.Ext(name)) {
		case "", ".dylib":
		default:
			if !strings.Contains(entry.Name, ".dSYM/Contents/Resources/DWARF/") {
				continue
			}
		}
		if err = s.extract(entry, name, note); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) extract(entry *zip.File, name string, note func(Build)) error {
	reader, err := entry.Open()
	if err != nil {
		return nil
	}
	defer reader.Close()
	var magic [4]byte
	if _, err = io.ReadFull(reader, magic[:]); err != nil || !isMachO(magic) {
		return nil
	}
	if err = os.MkdirAll(s.directory, 0o755); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(s.directory, "extract-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	_, err = temporary.Write(magic[:])
	if err == nil {
		_, err = io.Copy(temporary, reader)
	}
	if err != nil {
		temporary.Close()
		return E.Cause(err, "take ", entry.Name, " out of the archive")
	}
	binary, err := OpenBinary(temporary)
	temporary.Close()
	if err != nil || binary.UUID == "" {
		return nil
	}
	hasDebug, hasCode := binary.Section("__DWARF", "__debug_info") != nil, binary.FileType != fileTypeDSYM
	directory := filepath.Join(s.directory, binary.UUID)
	if err = os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	kept := filepath.Join(directory, name)
	if !hasCode {
		kept += ".dwarf"
	}
	_ = os.Remove(kept)
	if err = os.Rename(temporary.Name(), kept); err != nil {
		// Windows does not replace a file that is open, as the one kept from before is once
		// its symbols were used. When it is the same build at the same size, it is what was
		// to be put there.
		if !sameBuild(kept, temporary.Name(), binary.UUID) {
			return err
		}
	}
	s.record(binary.UUID, name, kept, hasCode, hasDebug, note)
	return nil
}

// Table opens the symbols of a build the store knows, with its debug information; it keeps
// them for the next call.
func (s *Store) Table(uuid string) (*Table, bool) {
	uuid = strings.ToUpper(uuid)
	s.access.Lock()
	defer s.access.Unlock()
	if table, found := s.tables[uuid]; found {
		return table, table != nil
	}
	build, known := s.builds[uuid]
	if !known {
		return nil, false
	}
	table := openBuild(build)
	// A build whose files are gone is remembered as missing until it is added again.
	s.tables[uuid] = table
	return table, table != nil
}

func openBuild(build *Build) *Table {
	// The files stay open for the table's life: the debug information is read as it is asked for.
	var table *Table
	path := build.Binary
	if path == "" {
		path = build.Debug
	}
	if path != "" {
		if binary := openFile(path, build.UUID); binary != nil {
			table, _ = NewTable(binary, true)
		}
	}
	if table == nil {
		return nil
	}
	if build.Debug != "" {
		if binary := openFile(build.Debug, build.UUID); binary != nil {
			if debug, err := OpenDebug(binary); err == nil {
				table.Debug = debug
			}
		}
	}
	return table
}

// sameBuild tells whether two files are of one size and the first is of the build.
func sameBuild(kept, fresh, uuid string) bool {
	have, err := os.Stat(kept)
	if err != nil {
		return false
	}
	want, err := os.Stat(fresh)
	if err != nil || have.Size() != want.Size() {
		return false
	}
	file, err := sharedfile.Open(kept)
	if err != nil {
		return false
	}
	defer file.Close()
	binary, err := OpenBinary(file)
	return err == nil && binary.UUID == uuid
}

func openFile(path, uuid string) *Binary {
	file, err := sharedfile.Open(path)
	if err != nil {
		return nil
	}
	binary, err := OpenBinary(file)
	if err != nil || binary.UUID != uuid {
		file.Close()
		return nil
	}
	return binary
}
