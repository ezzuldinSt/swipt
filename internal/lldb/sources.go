package lldb

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Mapping tells LLDB that the sources a build names under From are under To on this computer.
type Mapping struct {
	From, To string
}

const (
	// sourceFilesMost bounds the files of this computer looked at for a build's sources.
	sourceFilesMost = 200000
	sourceDepthMost = 24
)

// foldersWithoutSources are left out of the search: what tools write or fetch, by name.
var foldersWithoutSources = map[string]bool{
	".git": true, ".hg": true, ".svn": true, "node_modules": true, "DerivedData": true, ".gradle": true, ".dart_tool": true, "xcuserdata": true,
}

func isSource(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".swift", ".m", ".mm", ".c", ".cc", ".cpp", ".cxx", ".h", ".hpp", ".metal", ".s", ".rs", ".go", ".kt":
		return true
	}
	return false
}

// MapSources finds the folders of this computer that hold the sources of a build made
// elsewhere, as on a Mac or by a build service: files are the paths the build's debug
// information names, and roots the folders to look in. A file here stands for the one of the
// build whose path ends in the most of the same folders; the parts before those are paired,
// and of the pairs that disagree the one most files speak for is taken. The longest folder
// comes first, as LLDB takes the first that fits.
func MapSources(files, roots []string) []Mapping {
	wanted := make(map[string][]string)
	for _, file := range files {
		file = strings.ReplaceAll(file, `\`, "/")
		if !isSource(file) {
			continue
		}
		if _, err := os.Stat(filepath.FromSlash(file)); err == nil {
			continue
		}
		name := strings.ToLower(path.Base(file))
		wanted[name] = append(wanted[name], file)
	}
	if len(wanted) == 0 {
		return nil
	}
	here := make(map[string][]string)
	looked := 0
	for _, root := range roots {
		root, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		depth := strings.Count(filepath.ToSlash(root), "/")
		_ = filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				return fs.SkipDir
			}
			if entry.IsDir() {
				if file != root && foldersWithoutSources[entry.Name()] || strings.Count(filepath.ToSlash(file), "/")-depth > sourceDepthMost {
					return fs.SkipDir
				}
				return nil
			}
			if looked++; looked > sourceFilesMost {
				return fs.SkipAll
			}
			if name := strings.ToLower(entry.Name()); len(wanted[name]) > 0 {
				here[name] = append(here[name], filepath.ToSlash(file))
			}
			return nil
		})
	}
	votes := make(map[string]map[string]int)
	for name, builds := range wanted {
		for _, build := range builds {
			best, bestShared, tied := "", 0, false
			for _, candidate := range here[name] {
				switch shared := sharedEnd(build, candidate); {
				case shared > bestShared:
					best, bestShared, tied = candidate, shared, false
				case shared == bestShared:
					tied = true
				}
			}
			// Two files of the name that fit alike tell nothing.
			if best == "" || tied {
				continue
			}
			from, to := withoutEnd(build, bestShared), withoutEnd(best, bestShared)
			if from == "" || to == "" {
				continue
			}
			if votes[from] == nil {
				votes[from] = make(map[string]int)
			}
			votes[from][to]++
		}
	}
	var out []Mapping
	for from, choices := range votes {
		best, most := "", 0
		for to, count := range choices {
			if count > most || count == most && to < best {
				best, most = to, count
			}
		}
		out = append(out, Mapping{From: from, To: best})
	}
	// Shorter ones first, to leave out what they already say of the folders below them.
	slices.SortFunc(out, func(a, b Mapping) int {
		if len(a.From) != len(b.From) {
			return len(a.From) - len(b.From)
		}
		return strings.Compare(a.From, b.From)
	})
	kept := out[:0]
	for _, mapping := range out {
		implied := false
		for _, other := range slices.Backward(kept) {
			if rest, below := strings.CutPrefix(mapping.From, strings.TrimSuffix(other.From, "/")+"/"); below {
				implied = strings.EqualFold(strings.TrimSuffix(other.To, "/")+"/"+rest, mapping.To)
				break
			}
		}
		if !implied {
			kept = append(kept, mapping)
		}
	}
	slices.Reverse(kept)
	return kept
}

// sharedEnd counts the folders and the name two paths end in alike.
func sharedEnd(a, b string) int {
	left, right := strings.Split(a, "/"), strings.Split(b, "/")
	shared := 0
	for shared < len(left) && shared < len(right) && strings.EqualFold(left[len(left)-1-shared], right[len(right)-1-shared]) {
		shared++
	}
	return shared
}

// withoutEnd is a path less its last parts.
func withoutEnd(file string, parts int) string {
	for range parts {
		end := strings.LastIndexByte(file, '/')
		if end < 0 {
			return ""
		}
		file = file[:end]
	}
	if strings.HasSuffix(file, ":") {
		file += "/"
	}
	return file
}
