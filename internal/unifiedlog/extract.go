package unifiedlog

import (
	"archive/tar"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

const (
	// extractMost bounds an archive on this computer, and extractFiles its files: a device keeps
	// some 500 MB of log at most, and the texts of a few thousand binaries.
	extractMost  = 8 << 30
	extractFiles = 200_000

	// absentFile lists the binaries whose texts no archive has.
	absentFile = "absent"
)

// Extract writes a log archive that a device sent as a tar file into a folder: a .logarchive that
// Console and the log command of a Mac read as well. It answers how many bytes it holds.
func Extract(from io.Reader, folder string) (size int64, err error) {
	return extract(from, func(string) string { return folder }, nil)
}

// Collect is Extract for reading the archive here: the texts of the entries, which are most of what
// a device sends and the same until its system is updated, go into a folder of their own that is kept.
// The device sends them last, so that nothing more is read once those that are needed are there.
func Collect(from io.Reader, folder, texts string) (size int64, err error) {
	if err = os.MkdirAll(texts, 0o755); err != nil {
		return 0, err
	}
	var needed []string
	complete := false
	size, err = extract(from, func(name string) string {
		if isText(name) {
			return texts
		}
		return folder
	}, func(name string) (enough bool) {
		if !isText(name) || needed != nil {
			return false
		}
		// The first of the texts: the entries are all there.
		if needed, err = wantedTexts(os.DirFS(folder)); err != nil {
			needed = []string{}
			return false
		}
		complete = len(missingTexts(needed, texts)) == 0
		return complete
	})
	if err == nil && !complete && needed != nil {
		// What an archive that came whole does not have will not come with the next one either.
		if missing := missingTexts(needed, texts); len(missing) > 0 {
			err = remember(filepath.Join(texts, absentFile), missing)
		}
	}
	return size, err
}

// isText tells whether a file of an archive holds texts: those of a binary are in a folder named as
// its UUID begins, those of a shared cache in dsc.
func isText(name string) bool {
	first, rest, found := strings.Cut(name, "/")
	return found && rest != "" && (first == "dsc" || len(first) == 2 && strings.Trim(first, "0123456789ABCDEF") == "")
}

func missingTexts(needed []string, texts string) (missing []string) {
	absent := make(map[string]bool)
	if data, err := os.ReadFile(filepath.Join(texts, absentFile)); err == nil {
		for name := range strings.FieldsSeq(string(data)) {
			absent[name] = true
		}
	}
	for _, name := range needed {
		if absent[name] {
			continue
		}
		if _, err := os.Stat(filepath.Join(texts, filepath.FromSlash(name))); err != nil {
			missing = append(missing, name)
		}
	}
	return missing
}

func remember(file string, names []string) error {
	out, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = out.WriteString(strings.Join(names, "\n") + "\n")
	return errors.Join(err, out.Close())
}

// wantedTexts names the files that hold the texts of an archive's entries.
func wantedTexts(files fs.FS) ([]string, error) {
	a := &Archive{files: files}
	wanted := make(map[string]bool)
	for _, name := range a.traces() {
		data, err := a.read(name)
		if err != nil {
			return nil, err
		}
		err = eachChunk(data, func(tag uint32, chunk []byte) error {
			if tag != chunkCatalog {
				return nil
			}
			c, err := parseCatalog(chunk)
			if err != nil {
				return err
			}
			caches := make(map[UUID]bool)
			for _, one := range c.processes {
				caches[one.cache] = true
			}
			for _, id := range c.uuids {
				if caches[id] {
					wanted[cacheName(id)] = true
				} else {
					wanted[textName(id)] = true
				}
			}
			return nil
		})
		if err != nil {
			return nil, E.Cause(err, name)
		}
	}
	names := make([]string, 0, len(wanted))
	for name := range wanted {
		names = append(names, name)
	}
	return names, nil
}

// extract writes the files of a tar file into folders. Names that lead out of them are refused.
// enough is asked before each file whether what is there will do.
func extract(from io.Reader, folderOf func(name string) string, enough func(name string) bool) (size int64, err error) {
	roots := make(map[string]*os.Root)
	defer func() {
		for _, root := range roots {
			root.Close()
		}
	}()
	files := tar.NewReader(from)
	for count := 0; ; {
		file, err := files.Next()
		if errors.Is(err, io.EOF) {
			return size, nil
		}
		if err != nil {
			return size, E.Cause(err, "unifiedlog: read the archive")
		}
		name := path.Clean(strings.TrimPrefix(file.Name, "/"))
		// A file that begins with ._ holds the attributes a Mac keeps beside another one.
		if name == "." || file.Typeflag != tar.TypeReg || strings.HasPrefix(path.Base(name), "._") {
			continue
		}
		local := filepath.FromSlash(name)
		if !filepath.IsLocal(local) {
			return size, E.New("unifiedlog: the archive has a file named ", file.Name)
		}
		if count++; count > extractFiles || file.Size > extractMost-size {
			return size, E.New("unifiedlog: the archive is too large")
		}
		if enough != nil && enough(name) {
			return size, nil
		}
		folder := folderOf(name)
		root := roots[folder]
		if root == nil {
			if root, err = os.OpenRoot(folder); err != nil {
				return size, err
			}
			roots[folder] = root
		}
		written, err := place(root, local, files, file.Size)
		if err != nil {
			return size, E.Cause(err, "unifiedlog: write ", file.Name)
		}
		size += written
	}
}

// place writes a file in whole or not at all: one that is cut short would be taken for the texts.
func place(root *os.Root, name string, from io.Reader, size int64) (int64, error) {
	if known, err := root.Stat(name); err == nil && known.Size() == size {
		return 0, nil
	}
	if parent := filepath.Dir(name); parent != "." {
		if err := root.MkdirAll(parent, 0o755); err != nil {
			return 0, err
		}
	}
	partial := name + ".partial"
	out, err := root.Create(partial)
	if err != nil {
		return 0, err
	}
	written, err := io.Copy(out, from)
	if err = errors.Join(err, out.Close()); err == nil && written != size {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = root.Rename(partial, name)
	}
	if err != nil {
		_ = root.Remove(partial)
	}
	return written, err
}

// collected are an archive's files, of which the texts are in another folder.
type collected struct{ entries, texts fs.FS }

// Collected answers the files of an archive that Collect wrote, for OpenArchive.
func Collected(folder, texts string) fs.FS {
	return collected{os.DirFS(folder), os.DirFS(texts)}
}

func (c collected) Open(name string) (fs.File, error) {
	if isText(name) {
		return c.texts.Open(name)
	}
	return c.entries.Open(name)
}
